package flow

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/state"
)

type Hook struct{ Path string }

func (e *Engine) secretPath(route string) string {
	return filepath.Join(e.Root, "webhook-"+journal.Hash(route)+".key")
}
func (e *Engine) SetHook(ctx context.Context, id string, key []byte, revision int64) (Hook, error) {
	var route, old string
	if len(key) < 32 || len(key) > 1024 || bytes.ContainsAny(key, "\r\n") {
		return Hook{}, errors.New("supply a single secret of 32–1024 bytes on stdin")
	}
	route = journal.ID()
	if err := state.Replace(e.secretPath(route), key); err != nil {
		return Hook{}, err
	}
	err := e.write(ctx, func(tx *journal.Tx) error {
		var t timer
		o, err := tx.Get("schedule", id, &t)
		if err != nil || t.Timing.Kind != "webhook" || o.Rev != revision {
			return errors.New("webhook schedule unavailable or changed")
		}
		old, t.Route = t.Route, route
		return t.save(tx, o, "rotated")
	})
	if err != nil {
		_ = os.Remove(e.secretPath(route))
		return Hook{}, err
	}
	if old != "" {
		_ = os.Remove(e.secretPath(old))
	}
	return Hook{"/hooks/" + id + "/" + route}, nil
}

func (e *Engine) Receive(ctx context.Context, path, stamp, key, signature string, b []byte) (string, error) {
	parts := strings.Split(path, "/")
	ts, err := strconv.ParseInt(stamp, 10, 64)
	now := e.Now() / 1000
	denied := errors.New("unauthorized or invalid delivery")
	if err != nil || ts < now-300 || ts > now+300 || len(parts) != 4 || parts[0] != "" || parts[1] != "hooks" || !name.MatchString(parts[2]) || !name.MatchString(parts[3]) || !name.MatchString(key) || len(b) > 32768 || !json.Valid(b) {
		return "", denied
	}
	id, route := parts[2], parts[3]
	secret, err := state.ReadPrivate(e.secretPath(route), 1024)
	if err != nil {
		return "", denied
	}
	defer clear(secret)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(path + "\n" + stamp + "\n" + key + "\n"))
	mac.Write(b)
	expected, err := hex.DecodeString(signature)
	if err != nil || !hmac.Equal(mac.Sum(nil), expected) {
		return "", denied
	}
	if err = e.policy(false); err != nil {
		return "", denied
	}
	var outcome string
	err = e.write(ctx, func(tx *journal.Tx) error {
		var t timer
		o, err := tx.Get("schedule", id, &t)
		if err != nil || t.Route != route || t.Status != "enabled" || t.Timing.Kind != "webhook" {
			return denied
		}
		if !matches(Run{Input: b}, t.Filter) {
			outcome = "ignored"
			return nil
		}
		if tx.Now-t.Window >= 60000 {
			t.Window, t.Accepted = tx.Now, 0
		}
		if t.Accepted >= 60 {
			return errors.New("rate limited")
		}
		ticket, replay, err := tx.Reserve("hook:"+id, key, []byte(b), "delivery", journal.ID())
		if err != nil {
			return err
		}
		if replay {
			outcome = "duplicate"
			return nil
		}
		t.Accepted++
		n := len(t.Pending)
		if t.Coalesce > 0 {
			var bundle []json.RawMessage
			if n > 0 && t.Pending[n-1].Subject == "webhook" && t.Pending[n-1].Ready > tx.Now {
				if json.Unmarshal(t.Pending[n-1].Data, &bundle) != nil || len(bundle) >= 32 {
					return errors.New("aggregation limit reached")
				}
				joined := encoded(append(bundle, b))
				if len(joined) > 48000 {
					return errors.New("aggregation too large")
				}
				t.Pending[n-1].Data = joined
				outcome = "grouped"
				return t.save(tx, o, "grouped")
			}
			b = encoded([]json.RawMessage{b})
		}
		if n >= 32 {
			return errors.New("queue full")
		}
		p := t.event(tx.Now, ticket, "webhook", b)
		p.Ready += t.Coalesce
		if p.Ready >= p.Expires {
			return errors.New("retention shorter than aggregation window")
		}
		t.Pending = append(t.Pending, p)
		outcome = "accepted"
		return t.save(tx, o, "received")
	})
	return outcome, err
}

func (e *Engine) Handler() http.Handler { return e.receiver(nil) }
func (e *Engine) receiver(wake func(context.Context, string) (ServiceStatus, error)) http.Handler {
	limit := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || r.URL.RawQuery != "" || r.URL.EscapedPath() != r.URL.Path {
			w.WriteHeader(400)
			return
		}
		select {
		case limit <- struct{}{}:
			defer func() { <-limit }()
		default:
			w.WriteHeader(429)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32768))
		if err != nil {
			w.WriteHeader(413)
			return
		}
		res, err := e.Receive(r.Context(), r.URL.Path, r.Header.Get("X-Mimori-Timestamp"), r.Header.Get("X-Mimori-Delivery"), r.Header.Get("X-Mimori-Signature"), data)
		if err != nil {
			if err.Error() == "rate limited" {
				w.WriteHeader(429)
			} else {
				w.WriteHeader(403)
			}
			return
		}
		if wake != nil && res != "filtered" {
			if _, err = wake(r.Context(), e.Root); err != nil {
				// The delivery is durable. A retry with the same id wakes the owner.
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(202)
		_, _ = io.WriteString(w, res+"\n")
	})
}

// Remote ingress requires a separately configured TLS reverse proxy.
func (e *Engine) Listen(ctx context.Context, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("webhook receiver requires a loopback address")
	}
	srv := &http.Server{Addr: addr, Handler: e.receiver(Ensure), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	if err = srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
