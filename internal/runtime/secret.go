package runtime

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// A FIFO keeps even the crash case free of plaintext files. The model
// receives a path to supply as stdin, never a value or a readable log.
var secretTool = spec("mimori_request_secret", "Request one human-provided credential for an explicitly authorized operation. Explain the single purpose. The result is a single-reader stdin path. Never inspect, echo, store or log its contents. Do not add secrets to prompts.", "purpose")

type handoff struct {
	path  string
	until int64
}

func (r *run) requestSecret(purpose string, timeout time.Duration) (fields, error) {
	if len(purpose) > 512 || strings.TrimSpace(purpose) == "" || strings.IndexFunc(purpose, unicode.IsControl) >= 0 {
		return nil, errors.New("one short single-line secret purpose is required")
	}
	r.Lock()
	err := r.checkTool()
	denied := r.s.Plan || r.s.ReviewID != "" || r.delivery != nil
	r.Unlock()
	if err != nil || denied {
		return nil, errors.New("secret input unavailable")
	}
	ch := make(chan handoff, 1)
	until := time.Now().Add(timeout)
	p := &prompt{Approval: Approval{Secret: true, Text: purpose, Expires: until.UnixMilli()}, secret: ch}
	id := r.register(p)
	if id == "" {
		return nil, turn.ErrIdentity
	}
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case item := <-ch:
		if item.path == "" {
			return nil, errors.New("secret request declined or expired")
		}
		return fields{"path": item.path, "expires": item.until, "delivery": "stdin"}, nil
	case <-timer.C:
		r.expire(id)
		return nil, errors.New("secret request expired")
	case <-r.ctx.Done():
		return nil, r.ctx.Err()
	}
}

func (r *run) provideSecret(q Request) error {
	p := r.pending[q.Decision]
	if p == nil || !p.Secret || p.secret == nil || p.Expires <= time.Now().UnixMilli() || r.s.Plan || r.s.ReviewID != "" || r.s.Run != q.Run || r.s.active != r || r.ctx.Err() != nil {
		return turn.ErrIdentity
	}
	if err := r.checkTool(); err != nil {
		return err
	}
	if q.Prompt != "" || len(q.Answers) != 0 {
		return errors.New("only an isolated input stream is accepted")
	}
	data, err := base64.StdEncoding.DecodeString(q.Upload)
	if err != nil || len(data) < 1 || len(data) > 4096 {
		clear(data)
		return errors.New("expected 1–4096 bytes")
	}
	dir := filepath.Join(filepath.Dir(r.file), "secrets")
	if e := state.PrivateDir(dir, true); e != nil {
		clear(data)
		return e
	}
	path := filepath.Join(dir, uid())
	if e := syscall.Mkfifo(path, 0600); e != nil {
		clear(data)
		return errors.New("cannot prepare private input stream")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || info.Mode().Perm()&0077 != 0 || r.state.Claim(r.key, q.Decision) != nil {
		os.Remove(path)
		clear(data)
		return turn.ErrIdentity
	}
	until := time.Now().Add(2 * time.Minute)
	delete(r.pending, q.Decision)
	r.s.Status = r.state.Snapshot().Status
	r.reviewWaiting()
	r.signal()
	p.secret <- handoff{path: path, until: until.UnixMilli()}
	r.turns.Go(func() {
		defer clear(data)
		defer os.Remove(path)
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for time.Now().Before(until) {
			select {
			case <-r.ctx.Done():
				return
			case <-ticker.C:
			}
			fd, e := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
			if errors.Is(e, syscall.ENXIO) {
				continue
			}
			if e != nil {
				return
			}
			defer syscall.Close(fd)
			var st syscall.Stat_t
			original := info.Sys().(*syscall.Stat_t)
			if syscall.Fstat(fd, &st) != nil || st.Ino != original.Ino || st.Dev != original.Dev || os.Remove(path) != nil || r.ctx.Err() != nil {
				return
			}
			_, _ = syscall.Write(fd, data)
			return
		}
	})
	return nil
}
func (m *manager) clearStaleSecrets() {
	dir := filepath.Join(filepath.Dir(m.file), "secrets")
	if state.PrivateDir(dir, false) != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.Type()&os.ModeNamedPipe != 0 && len(entry.Name()) == 32 {
			os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
