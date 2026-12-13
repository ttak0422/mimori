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
	"time"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

type Request struct {
	Op, Dir, Provider, ID, Run, Decision, Prompt, Cwd string
}
type Response struct {
	Threads         []Summary
	ID, Text, Error string
	Pending         []Approval
}
type Summary struct {
	ID, Title, Cwd, Native, Run, Activity string
	Updated                               int64
	Status                                turn.Status
	Pinned, Archived                      bool
}
type Approval struct{ ID, Text string }
type session struct {
	Summary
	text   string
	active *run
}
type manager struct {
	sync.Mutex
	file, provider, warning string
	threads                 map[string]*session
}
type run struct {
	*manager
	s         *session
	ctx       context.Context
	cancel    context.CancelFunc
	state     *turn.Turn
	key       turn.Key
	decisions map[string]chan bool
	prompts   map[string]string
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
	var rows []Summary
	if err = json.Unmarshal(b, &rows); err != nil {
		return nil, err
	}
	for _, s := range rows {
		if s.ID == "" || m.threads[s.ID] != nil {
			return nil, errors.New("invalid thread index")
		}
		if s.Run != "" {
			s.Run = ""
			s.Status = turn.Disconnected
		}
		m.threads[s.ID] = &session{Summary: s}
	}
	return m, nil
}

// Titles use the first 72 characters of the initial prompt. The index excludes
// chat transcripts, tool arguments and provider activity.
func (m *manager) save() error {
	rows := make([]Summary, 0, len(m.threads))
	for _, s := range m.threads {
		row := s.Summary
		row.Activity = ""
		rows = append(rows, row)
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
func (s *session) append(text string) {
	s.text += text
	if len(s.text) > 128<<10 {
		s.text = s.text[len(s.text)-(96<<10):]
		for len(s.text) > 0 && !utf8.RuneStart(s.text[0]) {
			s.text = s.text[1:]
		}
		s.text = "…\n" + s.text
	}
}
func (m *manager) handle(q Request) (out Response) {
	m.Lock()
	defer m.Unlock()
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
			if !filepath.IsAbs(q.Cwd) {
				return Response{Error: "absolute working directory required"}
			}
			st, err := os.Stat(q.Cwd)
			if err != nil || !st.IsDir() {
				return Response{Error: "working directory unavailable"}
			}
			title := []rune(strings.Join(strings.Fields(q.Prompt), " "))
			s = &session{Summary: Summary{ID: uid(), Cwd: q.Cwd, Title: string(title[:min(len(title), 72)])}}
		} else if s.active != nil || s.Archived {
			return Response{Error: "thread busy or archived"}
		}
		if q.ID != "" && s.Native == "" {
			return Response{Error: "no provider session to resume; create a new thread"}
		}
		prev := s.Summary
		k := turn.Key{Connection: uid(), Thread: s.ID, Turn: uid()}
		state, err := turn.Start(k)
		if err != nil {
			return Response{Error: err.Error()}
		}
		s.Run = k.Turn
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
		r := &run{manager: m, s: s, ctx: ctx, cancel: cancel, state: state, key: k, decisions: map[string]chan bool{}, prompts: map[string]string{}}
		s.active = r
		s.append("\nYou\n" + q.Prompt + "\n\n" + m.provider + "\n")
		go r.execute(q.Prompt)
	case "pin", "archive":
		if s == nil {
			return Response{Error: "select a thread"}
		}
		pinned, archived := s.Pinned, s.Archived
		if q.Op == "pin" {
			s.Pinned = !s.Pinned
		} else {
			if s.active != nil {
				return Response{Error: "stop the running thread before archiving"}
			}
			s.Archived = !s.Archived
		}
		if err := m.save(); err != nil {
			s.Pinned, s.Archived = pinned, archived
			return Response{Error: err.Error()}
		}
	case "stop", "allow", "deny":
		if s == nil || s.active == nil || q.Run != s.Run {
			return Response{Error: "turn has changed"}
		}
		r := s.active
		if q.Op == "stop" {
			if err := r.state.Stop(r.key); err != nil {
				return Response{Error: err.Error()}
			}
			s.Status = turn.Stopping
			s.Activity = "Stopping"
			r.cancel()
		} else {
			if err := r.state.Claim(r.key, q.Decision); err != nil {
				return Response{Error: err.Error()}
			}
			r.decisions[q.Decision] <- q.Op == "allow"
			delete(r.decisions, q.Decision)
			delete(r.prompts, q.Decision)
			s.Status = r.state.Snapshot().Status
		}
	default:
		return Response{Error: "unknown operation"}
	}
	out.Threads = make([]Summary, 0, len(m.threads))
	for _, t := range m.threads {
		out.Threads = append(out.Threads, t.Summary)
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
		if s.active != nil {
			for _, id := range s.active.state.Snapshot().Pending {
				out.Pending = append(out.Pending, Approval{id, s.active.prompts[id]})
			}
		}
	}
	out.Error = m.warning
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
	r.s.Activity = ""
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
func (r *run) ask(text string) (string, <-chan bool) {
	r.Lock()
	defer r.Unlock()
	id := uid()
	ch := make(chan bool, 1)
	if len(text) > 65536 || r.state.Request(r.key, id) != nil {
		ch <- false
		return "", ch
	}
	r.decisions[id] = ch
	r.prompts[id] = text
	r.s.Status = turn.Waiting
	return id, ch
}
func (r *run) expire(id string) {
	r.Lock()
	defer r.Unlock()
	if r.s.active == r && r.state.Claim(r.key, id) == nil {
		delete(r.prompts, id)
		delete(r.decisions, id)
		r.s.Status = r.state.Snapshot().Status
	}
}
