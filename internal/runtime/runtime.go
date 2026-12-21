// Package runtime owns managed threads independently of the editor.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

type Request struct {
	Op, Dir, Provider, ID, Run, Decision, Prompt, Cwd string
	Answers                                           map[string][]string
	History                                           bool
	Value                                             *bool
}
type Response struct {
	Threads                  []Summary
	ID, Text, Error, Warning string
	Draft                    string `json:",omitempty"`
	Pending                  []Approval
}
type Summary struct {
	ID, Title, Cwd, Native, Run, Activity string
	Updated                               int64
	Status                                turn.Status
	Pinned, Archived, Unread              bool
	Result                                string
	Questions, Approvals                  int
}

// Only explicitly opted-in chat is written. The wire Summary never carries it.
type storedThread struct {
	Summary
	CwdID      string `json:",omitempty"`
	Transcript string `json:",omitempty"`
}
type session struct {
	Summary
	cwdID          string
	text, recorded string
	failedDraft    string
	keep           bool
	active         *run
	claude         *claudeProcess
}
type manager struct {
	sync.Mutex
	file, provider, warning string
	threads                 map[string]*session
	codexServers            codexPool
	turns                   sync.WaitGroup
	idleDuration            time.Duration
	closed                  bool
}

func (m *manager) idleTimeout() time.Duration {
	if m.idleDuration > 0 {
		return m.idleDuration
	}
	return 2 * time.Minute
}

func (m *manager) close() {
	m.Lock()
	m.closed = true
	for _, s := range m.threads {
		if s.active != nil {
			s.active.cancel()
		}
	}
	m.Unlock()
	m.codexServers.close()
	m.closeClaude()
	m.turns.Wait()
}

type run struct {
	*manager
	s       *session
	ctx     context.Context
	cancel  context.CancelFunc
	state   *turn.Turn
	key     turn.Key
	pending map[string]*prompt
}

func uid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func load(dir, provider string) (*manager, error) {
	m := &manager{file: filepath.Join(dir, "threads.json"), provider: provider, threads: map[string]*session{}}
	b, err := os.ReadFile(m.file)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []storedThread
	if err = json.Unmarshal(b, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New("expected a thread index array")
	}
	for _, s := range rows {
		if s.ID == "" || m.threads[s.ID] != nil {
			return nil, errors.New("invalid thread index")
		}
		if s.Run != "" {
			s.Result, s.Unread = s.Run, true
			s.Run = ""
			s.Status = turn.Disconnected
		}
		m.threads[s.ID] = &session{Summary: s.Summary, cwdID: s.CwdID, text: s.Transcript, recorded: s.Transcript}
	}
	return m, nil
}

// Titles use the first 72 characters of the initial prompt. The index excludes
// pending prompts, answers, provider activity and non-opted-in transcript text.
func (m *manager) save() error {
	rows := make([]storedThread, 0, len(m.threads))
	for _, s := range m.threads {
		row := s.Summary
		row.Activity = ""
		rows = append(rows, storedThread{Summary: row, CwdID: s.cwdID, Transcript: s.recorded})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(m.file), ".threads-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), m.file)
	}
	return err
}
func (m *manager) checkpoint() {
	m.warning = ""
	if err := m.save(); err != nil {
		m.warning = err.Error()
	}
}
func bounded(text string) string {
	if len(text) <= 128<<10 {
		return text
	}
	text = text[len(text)-(96<<10):]
	for len(text) > 0 && !utf8.RuneStart(text[0]) {
		text = text[1:]
	}
	return "…\n" + text
}

func (s *session) append(text string) {
	s.text = bounded(s.text + text)
	if s.keep {
		s.recorded = bounded(s.recorded + text)
	}
}

// Follow symlinks so the identity belongs to the actual execution directory.
// A legacy thread acquires its first identity when it is next resumed.
func (s *session) checkDirectory() error {
	if !filepath.IsAbs(s.Cwd) {
		return errors.New("absolute working directory required")
	}
	info, err := os.Stat(s.Cwd)
	if err != nil || !info.IsDir() {
		return errors.New("working directory unavailable")
	}
	stat := info.Sys().(*syscall.Stat_t)
	id := fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	if s.cwdID != "" && s.cwdID != id {
		return errors.New("working directory changed; restore it or create a new thread")
	}
	s.cwdID = id
	return nil
}

func (m *manager) handle(q Request) (out Response) {
	m.Lock()
	defer m.Unlock()
	if m.closed {
		return Response{Error: "daemon shutting down"}
	}
	if q.Provider != m.provider {
		return Response{Error: "provider mismatch"}
	}
	s := m.threads[q.ID]
	if q.ID != "" && s == nil {
		return Response{Error: "thread not found"}
	}
	switch q.Op {
	case "list":
	case "send":
		if strings.TrimSpace(q.Prompt) == "" || len(q.Prompt) > 65536 {
			return Response{Error: "expected a prompt of 1–65536 bytes"}
		}
		if s == nil {
			if q.Provider != "codex" && q.Provider != "claude-code" {
				return Response{Error: "this connection is for existing threads only; choose a harness for a new thread"}
			}
			title := []rune(strings.Join(strings.Fields(q.Prompt), " "))
			s = &session{Summary: Summary{ID: uid(), Cwd: q.Cwd, Title: string(title[:min(len(title), 72)])}}
		} else if s.active != nil || s.Archived {
			return Response{Error: "thread busy or archived"}
		}
		if q.ID != "" && s.Native == "" {
			return Response{Error: "no provider session to resume; create a new thread"}
		}
		if err := s.checkDirectory(); err != nil {
			return Response{Error: err.Error()}
		}
		prev := s.Summary
		k := turn.Key{Connection: uid(), Thread: s.ID, Turn: uid()}
		state, err := turn.Start(k)
		if err != nil {
			return Response{Error: err.Error()}
		}
		s.Run = k.Turn
		s.Unread = false
		s.Status = turn.Running
		s.Updated = time.Now().UnixMilli()
		s.Activity = "Starting"
		m.threads[s.ID] = s
		if err = m.save(); err != nil {
			if q.ID == "" {
				delete(m.threads, s.ID)
			} else {
				s.Summary = prev
			}
			return Response{Error: err.Error()}
		}
		ctx, cancel := context.WithCancel(context.Background())
		r := &run{manager: m, s: s, ctx: ctx, cancel: cancel, state: state, key: k, pending: make(map[string]*prompt)}
		s.active = r
		s.keep = q.History
		s.failedDraft = ""
		s.append("\nYou\n" + q.Prompt + "\n\n" + m.provider + "\n")
		m.turns.Go(func() { r.execute(q.Prompt) })
	case "pin", "archive", "read":
		if s == nil {
			return Response{Error: "select a thread"}
		}
		prev := s.Summary
		if q.Op == "read" {
			if s.Result == "" || s.Result != q.Run || s.Run != "" {
				return Response{Error: "result has changed"}
			}
			s.Unread = false
		} else if q.Op == "pin" {
			s.Pinned = !s.Pinned
			if q.Value != nil {
				s.Pinned = *q.Value
			}
		} else {
			if s.active != nil {
				return Response{Error: "stop the running thread before archiving"}
			}
			s.Archived = !s.Archived
			if q.Value != nil {
				s.Archived = *q.Value
			}
		}
		if err := m.save(); err != nil {
			s.Summary = prev
			return Response{Error: err.Error()}
		}
	case "stop", "allow", "deny", "answer":
		if s == nil || s.active == nil || q.Run != s.Run {
			return Response{Error: "turn has changed"}
		}
		r := s.active
		if q.Op == "allow" || q.Op == "answer" {
			if err := s.checkDirectory(); err != nil {
				return Response{Error: err.Error()}
			}
		}
		if q.Op == "stop" {
			if err := r.state.Stop(r.key); err != nil {
				return Response{Error: err.Error()}
			}
			s.Status = turn.Stopping
			s.Activity = "Stopping"
			r.cancel()
		} else {
			if err := r.resolve(q); err != nil {
				return Response{Error: err.Error()}
			}
			s.Status = r.state.Snapshot().Status
		}
	default:
		return Response{Error: "unknown operation"}
	}
	out.Threads = make([]Summary, 0, len(m.threads))
	for _, t := range m.threads {
		row := t.Summary
		if t.active != nil {
			for _, id := range t.active.state.Snapshot().Pending {
				if len(t.active.pending[id].Questions) > 0 {
					row.Questions++
				} else {
					row.Approvals++
				}
			}
		}
		out.Threads = append(out.Threads, row)
	}
	sort.Slice(out.Threads, func(i, j int) bool {
		a, b := out.Threads[i], out.Threads[j]
		if (a.Status == turn.Waiting) != (b.Status == turn.Waiting) {
			return a.Status == turn.Waiting
		}
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		if a.Updated == b.Updated {
			return a.ID < b.ID
		}
		return a.Updated > b.Updated
	})
	if s != nil {
		out.ID = s.ID
		out.Text = s.text
		out.Draft = s.failedDraft
		if s.active != nil {
			for _, id := range s.active.state.Snapshot().Pending {
				out.Pending = append(out.Pending, s.active.pending[id].Approval)
			}
		}
	}
	out.Warning = m.warning
	return out
}

func (r *run) execute(prompt string) {
	var status turn.Status
	var err error
	if r.provider == "codex" {
		status, err = r.codex(prompt)
	} else {
		status, err = r.claude(prompt)
	}
	r.Lock()
	defer r.Unlock()
	r.cancel()
	if err != nil {
		r.s.append(fmt.Sprintf("\n[%v]\n", err))
	}
	if status == turn.Disconnected {
		r.state.Disconnect(r.key)
	} else {
		r.state.Finish(r.key, status)
	}
	r.s.Status = r.state.Snapshot().Status
	// A login or quota failure may arrive after send was accepted. Keep
	// the user's exact input for explicit editing, never automatic replay.
	if r.s.Status == turn.Failed {
		r.s.failedDraft = prompt
	}
	r.s.Activity = ""
	r.s.Result, r.s.Unread = r.key.Turn, true
	r.s.Run = ""
	r.s.active = nil
	r.s.Updated = time.Now().UnixMilli()
	r.checkpoint()
}
func (r *run) sessionID(id string) error {
	r.Lock()
	defer r.Unlock()
	if id == "" || r.s.Native != "" && r.s.Native != id {
		return errors.New("provider session identity mismatch")
	}
	if r.s.Native == "" {
		r.s.Native = id
		r.checkpoint()
		if r.warning != "" {
			return errors.New(r.warning)
		}
	}
	return nil
}
func (r *run) activity(text string) { r.Lock(); defer r.Unlock(); r.s.Activity = text }
func (r *run) write(text string)    { r.Lock(); defer r.Unlock(); r.s.append(text) }
