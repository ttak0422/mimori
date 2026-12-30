package integration

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/state"
)

// Ledger is the single dispatch boundary for confirmed writes from the CLI.
// Store an opaque fingerprint instead of retaining comments and issue bodies.
// An unfinished entry blocks a second writer even if it chooses a fresh key.
type Ledger struct{ Root, Key string }
type Receipt struct {
	ID, Actor, Action, Target, Version, Status string
	Subject, Reason, External, Resolution      string `json:",omitempty"`
	Started, Updated                           int64
	Attempt                                    int
}
type intent struct {
	action, actor, target, version, subject, reason string
	payload                                         any
}

func (l Ledger) history(ctx context.Context, tx *journal.Tx, target string) ([]Receipt, error) {
	objects, err := tx.List("write")
	if err != nil {
		return nil, err
	}
	out := []Receipt{}
	for i := len(objects) - 1; i >= 0; i-- {
		var r Receipt
		if err = journal.Decode(objects[i].Body, &r); err != nil {
			return nil, err
		}
		if target == "" || strings.EqualFold(r.Target, target) {
			out = append(out, r)
		}
	}
	return out, nil
}
func (l Ledger) History(ctx context.Context, target string) ([]Receipt, error) {
	store, err := journal.Open(l.Root, "writes.db", false)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return l.history(ctx, store.Read(ctx, time.Now().UnixMilli()), target)
}

func (l Ledger) apply(ctx context.Context, q intent, send func() (string, error)) (string, error) {
	if l.Root == "" || q.actor == "" || q.target == "" || q.version == "" || q.action == "" || len(q.reason) > 500 || strings.IndexFunc(q.reason, unicode.IsControl) >= 0 {
		return "", errors.New("missing or invalid write identity")
	}
	s, err := journal.Open(l.Root, "writes.db", true)
	if err != nil {
		return "", err
	}
	defer s.Close()
	// Serialize the short handoff and any user-initiated reconciliation for
	// this destination. No database transaction spans a network operation.
	lock, err := state.Lock(filepath.Join(l.Root, "publish-"+journal.Hash(strings.ToLower(q.target))[:24]+".lock"))
	if err != nil {
		return "", errors.New("another write is active for this destination")
	}
	defer lock.Close()
	var r Receipt
	var replay bool
	key := l.Key
	if key == "" {
		key = "auto/" + journal.Hash(q.payload)
	}
	err = s.Update(ctx, time.Now().UnixMilli(), func(tx *journal.Tx) error {
		id, seen, err := tx.Reserve("write", key, q.payload, "write", journal.ID())
		if err != nil {
			return err
		}
		if seen {
			replay = true
			_, err = tx.Get("write", id, &r)
			return err
		}
		prev, err := l.history(ctx, tx, q.target)
		if err != nil {
			return err
		}
		r = Receipt{ID: id, Actor: q.actor, Action: q.action, Target: q.target, Version: q.version, Status: "dispatching", Started: tx.Now, Updated: tx.Now, Attempt: 1, Reason: redact(q.reason), Subject: q.subject}
		for _, old := range prev {
			if old.Status == "dispatching" || old.Status == "unconfirmed" {
				return fmt.Errorf("reconcile write %s at %s before publishing again", old.ID, old.Target)
			}
			if old.Action == q.action && old.Version == q.version && old.Subject == q.subject && old.Status == "completed" {
				r.Attempt++
			}
		}
		if q.action == "rerun" && r.Attempt > 3 {
			return errors.New("rerun limit reached for this job and revision")
		}
		return tx.Save(journal.Object{Kind: "write", ID: id, Status: r.Status}, r, "reserved")
	})
	if err != nil {
		return "", err
	}
	if replay {
		if r.Status == "completed" {
			return r.External, nil
		}
		return "", fmt.Errorf("write %s is %s. Verify the destination before using a new key", r.ID, r.Status)
	}
	external, callErr := send()
	r.Status = "unconfirmed"
	if callErr == nil && external != "" {
		r.Status, r.External = "completed", external
	}
	final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err = s.Update(final, time.Now().UnixMilli(), func(tx *journal.Tx) error {
		r.Updated = tx.Now
		return tx.Save(journal.Object{Kind: "write", ID: r.ID, Rev: 1, Status: r.Status}, r, r.Status)
	})
	if err != nil || r.Status != "completed" {
		return "", fmt.Errorf("write %s not confirmed. Inspect %s and reconcile the receipt", r.ID, r.Target)
	}
	return r.External, nil
}

func (l Ledger) Resolve(ctx context.Context, id, external, reason string, absent bool) (Receipt, error) {
	var r Receipt
	if len(reason) > 500 || strings.TrimSpace(reason) == "" || strings.IndexFunc(reason, unicode.IsControl) >= 0 || absent == (external != "") {
		return r, errors.New("record a reason and either an observed URL or explicit absence")
	}
	s, err := journal.Open(l.Root, "writes.db", true)
	if err != nil {
		return r, err
	}
	defer s.Close()
	o, err := s.Read(ctx, time.Now().UnixMilli()).Get("write", id, &r)
	if err != nil {
		return r, err
	}
	if r.Status != "dispatching" && r.Status != "unconfirmed" {
		return r, errors.New("write already settled")
	}
	lock, err := state.Lock(filepath.Join(l.Root, "publish-"+journal.Hash(strings.ToLower(r.Target))[:24]+".lock"))
	if err != nil {
		return r, errors.New("write still in progress")
	}
	defer lock.Close()
	r.Status = "absent"
	if !absent {
		u, err := url.Parse(external)
		target, _ := url.Parse(r.Target)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || target == nil || !strings.EqualFold(u.Host, target.Host) || len(external) > 2048 {
			return r, errors.New("expected a public record URL on the approved service")
		}
		r.External, r.Status = external, "completed"
	}
	r.Resolution = redact(reason)
	err = s.Update(ctx, time.Now().UnixMilli(), func(tx *journal.Tx) error {
		r.Updated = tx.Now
		o.Status = r.Status
		return tx.Save(o, r, "reconciled")
	})
	return r, err
}
