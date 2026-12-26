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
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

type Request struct {
	Op, Dir, Provider, ID, Run, Decision, Prompt, Cwd string
	Title, PreviousTitle                              *string `json:",omitempty"`
	Model                                             *string `json:",omitempty"`
	PreviousModel                                     *string `json:",omitempty"`
	Effort, PreviousEffort                            *string `json:",omitempty"`
	Plan, PreviousPlan                                *bool   `json:",omitempty"`
	Answers                                           map[string][]string
	History                                           bool
	Value                                             *bool
}
type Response struct {
	Models                   []string            `json:",omitempty"`
	Efforts                  map[string][]string `json:",omitempty"`
	Threads                  []Summary
	ID, Text, Error, Warning string
	Draft                    string `json:",omitempty"`
	Pending                  []Approval
	Queue                    []QueuedPrompt `json:",omitempty"`
	Removed                  *QueuedPrompt  `json:",omitempty"`
}
type Summary struct {
	ID, Title, Cwd, Native, Run, Activity string
	ParentID                              string `json:",omitempty"`
	Plan                                  bool   `json:",omitempty"`
	Model                                 string `json:",omitempty"`
	ActualModel                           string `json:",omitempty"`
	Effort                                string `json:",omitempty"`
	Updated                               int64
	Status                                turn.Status
	Pinned, Archived, Unread              bool
	Result                                string
	Questions, Approvals                  int
	Queued                                int  `json:",omitempty"`
	CanSteer                              bool `json:",omitempty"`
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
	queue          []QueuedPrompt
	keep           bool
	active         *run
	claude         *claudeProcess
	codexModel     string
	codexEffort    string
	codexPlan      bool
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
	s        *session
	forkFrom string // Native parent, only for the first turn of a /btw thread.
	ctx      context.Context
	cancel   context.CancelFunc
	state    *turn.Turn
	key      turn.Key
	pending  map[string]*prompt
	steers   chan *steer
	steering *steer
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
		if s.ID == "" || m.threads[s.ID] != nil || (s.Model != "" && !validModel(s.Model)) ||
			(s.Effort != "" && (s.Model == "" || !validEffort(provider, s.Effort))) {
			return nil, errors.New("invalid thread index")
		}
		if s.Run != "" {
			s.Result, s.Unread = s.Run, true
			s.Run = ""
			s.Status = turn.Disconnected
		}
		m.threads[s.ID] = &session{Summary: s.Summary, cwdID: s.CwdID, text: s.Transcript, recorded: s.Transcript, codexPlan: s.Plan}
	}
	return m, nil
}

// Titles are public metadata even when transcript history is disabled.
// The index excludes pending prompts, answers and provider activity.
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
	s.appendText(text, s.keep)
}
func (s *session) appendText(text string, record bool) {
	s.text = bounded(s.text + text)
	if record {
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
	if s.cwdID == "" {
		s.cwdID = id
	}
	return nil
}

const titleLimit = 72

// Named sends use separate operations so an older daemon cannot silently
// publish the start of a prompt in place of an explicit title.
func (q Request) requestedTitle() (string, error) {
	if q.Op != "rename" && q.PreviousTitle != nil {
		return "", errors.New("previous title is only valid when renaming")
	}
	switch q.Op {
	case "send-named":
		if q.ID != "" {
			return "", errors.New("use rename to change an existing thread's title")
		}
	case "btw-named", "rename":
	default:
		if q.Title != nil {
			return "", errors.New("unexpected title")
		}
		return "", nil
	}
	if q.Title != nil && utf8.ValidString(*q.Title) && strings.IndexFunc(*q.Title, unicode.IsControl) < 0 &&
		!strings.ContainsAny(*q.Title, "\u2028\u2029") {
		if name := strings.TrimSpace(*q.Title); name != "" && utf8.RuneCountInString(name) <= titleLimit {
			return name, nil
		}
	}
	return "", fmt.Errorf("expected a single-line title of 1–%d characters", titleLimit)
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
	title, err := q.requestedTitle()
	if err != nil {
		return Response{Error: err.Error()}
	}
	switch q.Op {
	case "list":
	case "queue", "unqueue", "resume-queue", "steer", "steer-queued":
		if s == nil {
			return Response{Error: "select a thread"}
		}
		switch q.Op {
		case "queue":
			err = s.enqueue(q)
		case "steer", "steer-queued":
			err = s.steer(q)
		case "unqueue":
			if r := s.active; r != nil && r.steering != nil && r.steering.queued == q.Decision {
				return Response{Error: "message is being steered"}
			}
			out.Removed, err = s.removeQueued(q.Decision)
		case "resume-queue":
			if len(s.queue) == 0 || s.queue[0].ID != q.Decision {
				return Response{Error: "queue has changed"}
			}
			err = m.startNext(s)
		}
		if err != nil {
			return Response{Error: err.Error()}
		}
	case "send", "send-model", "send-effort", "send-mode", "send-named", "btw", "btw-mode", "btw-named":
		if q.Op == "send-effort" && q.Effort == nil {
			return Response{Error: "effort setting required"}
		}
		if (q.Op == "send-model" || q.Op == "send-effort") && (q.Model == nil || *q.Model == "") {
			return Response{Error: "model ID required"}
		}
		if err := q.checkPrompt(); err != nil {
			return Response{Error: err.Error()}
		}
		var forkFrom string
		fork := q.Op == "btw" || q.Op == "btw-mode" || q.Op == "btw-named"
		if s == nil || fork {
			if q.Provider != "codex" && q.Provider != "claude-code" {
				return Response{Error: "this connection is for existing threads only; choose a harness for a new thread"}
			}
			if title == "" {
				runes := []rune(strings.Join(strings.Fields(q.Prompt), " "))
				title = string(runes[:min(len(runes), titleLimit)])
			}
			next := &session{Summary: Summary{ID: uid(), Cwd: q.Cwd, Title: title}}
			if fork {
				// The parent can be running or waiting for a decision. Snapshot
				// its context without borrowing its process, turn or transcript.
				if s == nil || s.Archived || s.ParentID != "" || s.Native == "" {
					return Response{Error: "/btw requires an existing, unarchived main session"}
				}
				next.ParentID, forkFrom = s.ID, s.Native
				next.Cwd, next.cwdID = s.Cwd, s.cwdID
				next.Model, next.Effort, next.Plan = s.Model, s.Effort, s.Plan
				next.codexPlan = s.Plan
			}
			s = next
		} else if len(s.queue) > 0 {
			return Response{Error: "resume or clear the queue before sending"}
		}
		if err := m.start(s, q, forkFrom); err != nil {
			return Response{Error: err.Error()}
		}
	case "pin", "archive", "read", "rename":
		if s == nil {
			return Response{Error: "select a thread"}
		}
		prev := s.Summary
		switch q.Op {
		case "rename":
			if q.PreviousTitle == nil || *q.PreviousTitle != s.Title {
				return Response{Error: "thread title changed in another editor; refresh and try again"}
			}
			s.Title = title
		case "read":
			if s.Result == "" || s.Result != q.Run || s.Run != "" {
				return Response{Error: "result has changed"}
			}
			s.Unread = false
		case "pin":
			s.Pinned = !s.Pinned
			if q.Value != nil {
				s.Pinned = *q.Value
			}
		case "archive":
			if len(s.queue) != 0 {
				return Response{Error: "clear the queue before archiving"}
			}
			if s.active != nil {
				return Response{Error: "stop the running thread before archiving"}
			}
			s.Archived = !s.Archived
			if q.Value != nil {
				s.Archived = *q.Value
			}
		}
		if err := m.save(); err != nil {
			// A live provider may still be reading its launch settings.
			s.Title, s.Pinned, s.Archived, s.Unread = prev.Title, prev.Pinned, prev.Archived, prev.Unread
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
		row.Queued = len(t.queue)
		if t.active != nil {
			row.CanSteer = t.active.canSteer()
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
		out.Queue = slices.Clone(s.queue)
		if s.active != nil {
			for _, id := range s.active.state.Snapshot().Pending {
				out.Pending = append(out.Pending, s.active.pending[id].Approval)
			}
		}
	}
	out.Warning = m.warning
	return out
}

func (q Request) checkPrompt() error {
	if strings.TrimSpace(q.Prompt) == "" || len(q.Prompt) > 65536 {
		return errors.New("expected a prompt of 1–65536 bytes")
	}
	return nil
}

func (q Request) settings(current Summary) (Summary, error) {
	next := current
	var err error
	next.Model, next.Effort, err = q.modelChoice(current)
	if err != nil {
		return Summary{}, err
	}
	next.Plan, err = q.planChoice(current)
	return next, err
}

// start requires the manager lock. A queued send uses the same checks and
// durable run marker as an immediate send, before contacting the provider.
func (m *manager) start(s *session, q Request, forkFrom string) error {
	if s.active != nil || s.Archived {
		return errors.New("thread busy or archived")
	}
	creating := m.threads[s.ID] == nil
	if !creating && s.Native == "" {
		return errors.New("no provider session to resume; create a new thread")
	}
	next, err := q.settings(s.Summary)
	if err != nil {
		return err
	}
	if err := s.checkDirectory(); err != nil {
		return err
	}
	k := turn.Key{Connection: uid(), Thread: s.ID, Turn: uid()}
	state, err := turn.Start(k)
	if err != nil {
		return err
	}
	// A previous Codex turn may have been rerouted. A warm turn
	// requests the selected model again, without a thread/start reply.
	if s.Model != next.Model || q.Provider == "codex" && next.Model != "" {
		next.ActualModel = ""
	}
	next.Run = k.Turn
	next.Unread = false
	next.Status = turn.Running
	next.Updated = time.Now().UnixMilli()
	next.Activity = "Starting"
	prev := s.Summary
	s.Summary = next
	m.threads[s.ID] = s
	if err = m.save(); err != nil {
		if creating {
			delete(m.threads, s.ID)
		} else {
			s.Summary = prev
		}
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &run{manager: m, s: s, forkFrom: forkFrom, ctx: ctx, cancel: cancel, state: state, key: k, pending: make(map[string]*prompt)}
	s.active = r
	s.keep = q.History
	s.failedDraft = ""
	s.append("\nYou\n" + q.Prompt + "\n\n" + m.provider + "\n")
	m.turns.Go(func() { r.execute(q.Prompt) })
	return nil
}

func (r *run) execute(prompt string) {
	var status turn.Status
	var err error
	if r.provider == "codex" {
		status, err = r.codex(prompt)
	} else {
		status, err = r.claude(prompt)
	}
	r.finish(status, prompt, err)
}

func (r *run) finish(status turn.Status, prompt string, err error) {
	r.Lock()
	defer r.Unlock()
	stopped := r.ctx.Err() != nil
	r.cancel()
	// A completion can arrive before a steer receipt. Do not run a
	// potentially delivered message again as a normal follow-up.
	unconfirmed := r.steering != nil
	if unconfirmed {
		r.resolveSteer(errUnconfirmed)
		r.s.append("\n[Steer not confirmed. Check the conversation before retrying.]\n")
	}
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
	if r.s.Status == turn.Failed || (r.s.Status == turn.Disconnected && r.forkFrom != "" && r.s.Native == "") {
		r.s.failedDraft = prompt
	}
	r.s.Activity = ""
	r.s.Result, r.s.Unread = r.key.Turn, true
	r.s.Run = ""
	r.s.active = nil
	r.s.Updated = time.Now().UnixMilli()
	r.checkpoint()
	// A provider may report completion after a stop was accepted. In that
	// race the result stands, but the user's stop still pauses the queue.
	if !stopped && !unconfirmed && !r.closed && err == nil && r.s.Status == turn.Completed && r.warning == "" && len(r.s.queue) != 0 {
		if err := r.startNext(r.s); err != nil {
			r.s.append(fmt.Sprintf("\n[Queue paused: %v]\n", err))
		}
	}
}
func (r *run) sessionID(id string) error {
	r.Lock()
	defer r.Unlock()
	if id == "" || id == r.forkFrom || r.s.Native != "" && r.s.Native != id {
		return errors.New("provider session identity mismatch")
	}
	if r.s.Native == "" {
		for _, other := range r.threads {
			if other.Native == id {
				return errors.New("provider session already belongs to another thread")
			}
		}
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
