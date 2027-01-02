// Package runtime owns managed threads independently of the editor.
package runtime

import (
	"cmp"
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

	"github.com/ttak0422/mimori/v2/internal/orchestration"
	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

type Request struct {
	Options
	reservedRun, goalID, fingerprint, userText        string
	disconnected                                      <-chan struct{}
	Protocol                                          int `json:",omitempty"`
	Op, Dir, Provider, ID, Run, Decision, Prompt, Cwd string
	Title, PreviousTitle                              *string `json:",omitempty"`
	Model                                             *string `json:",omitempty"`
	PreviousModel                                     *string `json:",omitempty"`
	Effort, PreviousEffort                            *string `json:",omitempty"`
	Plan, PreviousPlan                                *bool   `json:",omitempty"`
	Answers                                           map[string][]string
	History                                           bool
	Reviews                                           *bool `json:",omitempty"`
	Value                                             *bool
}
type Response struct {
	Details
	Protocol                 int                 `json:",omitempty"`
	Capabilities             *Capability         `json:",omitempty"`
	Models                   []string            `json:",omitempty"`
	Efforts                  map[string][]string `json:",omitempty"`
	Threads                  []Summary
	ID, Text, Error, Warning string
	HistoryState             string `json:",omitempty"`
	Draft                    string `json:",omitempty"`
	Pending                  []Approval
	Queue                    []QueuedPrompt `json:",omitempty"`
	Removed                  *QueuedPrompt  `json:",omitempty"`
}
type Summary struct {
	Snoozed                                                                           bool   `json:",omitempty"`
	OrganizeAfter, OrganizeRun                                                        string `json:",omitempty"`
	PinOrder                                                                          int64  `json:",omitempty"`
	Registration                                                                      string `json:",omitempty"`
	TransferID, TransferTarget, TransferThread                                        string `json:",omitempty"`
	TransferPending                                                                   bool   `json:",omitempty"`
	ExternalGrant                                                                     string `json:",omitempty"`
	GoalState, GoalReason, GoalID                                                     string `json:",omitempty"`
	GoalTurns                                                                         int    `json:",omitempty"`
	GoalRevision                                                                      int64  `json:",omitempty"`
	WakeEpoch                                                                         int64  `json:",omitempty"`
	FamilyRun                                                                         string `json:",omitempty"`
	Background, WaitingJobs, NativeChildren                                           int    `json:",omitempty"`
	Instance, Repository, Checkout, Branch, Directory                                 string `json:",omitempty"`
	ContextSource, ContextRun, PausedReason                                           string `json:",omitempty"`
	ContextLimit                                                                      int    `json:",omitempty"`
	Group, WorkspaceID, LinkedFrom, FirstResult                                       string `json:",omitempty"`
	SnoozedUntil, SettledAt                                                           int64  `json:",omitempty"`
	Settled, WaitingStart, FirstNotify, Transferred, NeedInput, Deleted, TrackChanges bool   `json:",omitempty"`
	UsedTokens, ElapsedMS, Started, RetryAt                                           int64  `json:",omitempty"`
	ID, Title, Cwd, Native, Run, Activity                                             string
	TaskID, Driver, Role, Isolation, Base, Project                                    string `json:",omitempty"`
	Depth, ActiveChildren, PendingChildren, UnreadReports, UnknownChildren            int    `json:",omitempty"`
	ParentID                                                                          string `json:",omitempty"`
	Reviews                                                                           bool   `json:",omitempty"`
	ReviewID                                                                          string `json:",omitempty"`
	ReviewChild                                                                       string `json:",omitempty"`
	ReviewState                                                                       string `json:",omitempty"`
	ReviewDelivery                                                                    string `json:",omitempty"`
	Plan                                                                              bool   `json:",omitempty"`
	Model                                                                             string `json:",omitempty"`
	ActualModel                                                                       string `json:",omitempty"`
	Effort                                                                            string `json:",omitempty"`
	Updated                                                                           int64
	Status                                                                            turn.Status
	Pinned, Archived, Unread                                                          bool
	Result                                                                            string
	Questions, Approvals                                                              int
	Queued                                                                            int  `json:",omitempty"`
	CanSteer                                                                          bool `json:",omitempty"`
}

// The wire Summary never carries conversation text or retention settings.
type storedThread struct {
	CodexOutput  bool            `json:",omitempty"`
	RetiredTasks map[string]bool `json:",omitempty"`
	Titles       []TitleChange   `json:",omitempty"`
	Objective    *Goal           `json:",omitempty"`
	Jobs         []Background    `json:",omitempty"`
	Volatile     int             `json:",omitempty"`
	Manual       []string        `json:",omitempty"`
	Runs         []RunRecord     `json:",omitempty"`
	Receipts     []Receipt       `json:",omitempty"`
	Outbox       *Unsent         `json:",omitempty"`
	SavedQueue   []QueuedPrompt  `json:",omitempty"`
	Outputs      []Contract      `json:",omitempty"`
	Output       *Contract       `json:",omitempty"`
	Summary
	NoHistoryImport bool   `json:",omitempty"`
	CwdID           string `json:",omitempty"`
	Transcript      string `json:",omitempty"`
}
type session struct {
	retiredTasks map[string]bool
	titles       []TitleChange
	goal         *Goal
	goalTimer    *time.Timer
	figures      map[string]Figure
	previewing   bool
	background   map[string]*tracked
	manual       []string
	changing     bool
	attachments  map[string]Attachment
	runs         []RunRecord
	receipts     []Receipt
	outbox       *Unsent
	outputs      []Contract
	output       *Contract
	promoting    string
	Summary
	noHistoryImport bool
	historyState    string

	cwdID          string
	text, recorded transcript
	failedDraft    string
	queue          []QueuedPrompt
	keep           bool
	active         *run
	review         *review // Receipt for this child, independent from its own children.
	children       []*review
	family         turn.Key
	reportRun      string
	report         string
	claude         *claudeProcess
	codexModel     string
	codexEffort    string
	codexPlan      bool
	codexOutput    bool
}
type manager struct {
	application Application
	inflight    map[string]chan struct{}
	revision    int64
	legacy      []byte
	quotedBytes int
	retryAt     map[string]int64
	sync.Mutex
	file, provider, warning string
	threads                 map[string]*session
	ledger                  *orchestration.Coordinator
	reviewWarning           string
	codexServers            codexPool
	historyReads            map[*session]context.CancelFunc
	turns                   sync.WaitGroup
	event                   chan struct{}
	idleDuration            time.Duration
	closed                  bool
}

// Every waiter gets its own deadline. Replace the broadcast channel under
// the manager lock to avoid losing a transition between reading and waiting.
func (m *manager) changed() <-chan struct{} {
	if m.event == nil {
		m.event = make(chan struct{})
	}
	return m.event
}
func (m *manager) signal() {
	if m.event != nil {
		close(m.event)
		m.event = nil
	}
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
	m.signal()
	for _, cancel := range m.historyReads {
		cancel()
	}
	for _, s := range m.threads {
		if s.goalTimer != nil {
			s.goalTimer.Stop()
		}
		m.stopJobs(s, "")
		if s.active != nil {
			s.active.cancel()
		}
	}
	m.Unlock()
	m.codexServers.close()
	m.closeClaude()
	m.turns.Wait()
	if m.ledger != nil {
		m.ledger.Close()
	}
}

type run struct {
	delegatedReport  bool
	force            chan struct{}
	progress         map[string]string
	goalID, goalText string
	patches          []reviewTarget
	limited          bool
	contract         string
	schema           json.RawMessage
	limit            int
	tokens           int64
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
	delivery *review // First receipt of this continuation.
	batch    []*review
	report   string // Reviewer's last complete assistant message only.
}

func uid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func load(dir, provider string) (*manager, error) {
	return loadThreads(dir, provider, false)
}

func loadThreads(dir, provider string, recoverReviews bool) (*manager, error) {
	m := &manager{file: filepath.Join(dir, "threads.json"), provider: provider, threads: map[string]*session{}}
	index, legacy, err := readIndex(m.file, true)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	m.legacy = legacy
	m.revision, m.retryAt = index.Revision, index.RetryAt
	rows := index.Threads
	for _, s := range rows {
		if s.ID == "" || m.threads[s.ID] != nil || (s.Model != "" && !validModel(s.Model)) ||
			(s.Driver != "" && s.Driver != "codex" && s.Driver != "claude-code") || (s.Effort != "" && (s.Model == "" || !validEffort(cmp.Or(s.Driver, provider), s.Effort))) {
			return nil, errors.New("invalid thread index")
		}
		if s.Run != "" {
			s.Result, s.Unread = s.Run, true
			s.Run = ""
			s.Status = turn.Disconnected
			s.NeedInput = true
			s.PausedReason = "delivery uncertain after disconnection, inspect before retrying"
		}
		sess := &session{retiredTasks: s.RetiredTasks, titles: s.Titles, manual: s.Manual, outbox: s.Outbox, runs: s.Runs, receipts: s.Receipts, output: s.Output, outputs: s.Outputs,
			Summary: s.Summary, cwdID: s.CwdID, codexPlan: s.Plan, codexOutput: s.CodexOutput,
			noHistoryImport: s.NoHistoryImport,
			text:            transcript{restored: s.Transcript}, recorded: transcript{restored: s.Transcript},
		}
		sess.goal = s.Objective
		if sess.goal != nil {
			if !sess.expireGoal(time.Now().UnixMilli()) && (sess.goal.State == "running" || sess.goal.State == "continuing") {
				sess.goal.change("paused", "runtime restarted. Check the last result before resuming")
			}
		}
		if s.Status == turn.Disconnected {
			if rec := sess.record(s.Result); rec != nil && rec.Ended == 0 {
				rec.Status = turn.Disconnected
				rec.Ended = max(1, s.Updated)
				if rec.Phase == "accepted" {
					sess.PausedReason = "unsent, re-enter or use the original resume permission"
				}
			}
		}
		if len(s.Jobs) > 0 {
			sess.background = map[string]*tracked{}
		}
		for _, b := range s.Jobs {
			if !b.ended() {
				b.State = "unknown"
				b.Reason = "runtime restarted before confirmation"
				if b.Wait {
					sess.NeedInput = true
				}
			}
			sess.background[b.ID] = &tracked{Background: b}
		}
		if s.Volatile > 0 {
			sess.NeedInput = true
			sess.PausedReason = "unsaved queued input lost, enter it again"
		}
		for _, item := range s.SavedQueue {
			if item.Unconfirmed {
				sess.NeedInput = true
				sess.PausedReason = "correction delivery unconfirmed"
			}
			if item.Expires > time.Now().UnixMilli() {
				sess.queue = append(sess.queue, item)
			} else {
				sess.NeedInput = true
			}
		}
		sess.expireOutputs(time.Now().UnixMilli())
		if sess.output != nil && sess.output.Until <= time.Now().UnixMilli() {
			sess.output = sess.output.saved()
			if sess.output.Submitted == "" {
				sess.NeedInput = true
			}
		}
		m.threads[s.ID] = sess
	}
	m.restoreReviews(recoverReviews)
	return m, nil
}

// Titles are public metadata even when transcript history is disabled.
// The index excludes pending prompts, answers and provider activity.
func (m *manager) save() error {
	if len(m.legacy) > 0 {
		if err := backupLegacy(m.file, m.legacy); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(filepath.Dir(m.file), ".threads-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = m.writeIndex(f)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), m.file)
		if err == nil {
			m.legacy = nil
			m.revision++
			m.signal()
		}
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
	s.appendText(text, s.keep)
}
func (s *session) appendText(text string, record bool) {
	s.text.append(text)
	if record {
		s.recorded.append(text)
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
	id := directoryID(info)
	if s.cwdID != "" && s.cwdID != id {
		return errors.New("working directory changed; restore it or create a new thread")
	}
	if s.cwdID == "" {
		s.cwdID = id
	}
	return nil
}

func directoryID(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}

const titleLimit = 72

// Named sends use separate operations so an older daemon cannot silently
// publish the start of a prompt in place of an explicit title.
func (q Request) requestedTitle() (string, error) {
	if q.Op != "rename" && q.PreviousTitle != nil {
		return "", errors.New("previous title is only valid when renaming")
	}
	switch q.Op {
	case "send-reviews":
		if q.ID != "" || q.Reviews == nil {
			return "", errors.New("review settings require a new main thread")
		}
		if q.Title == nil {
			return "", nil
		}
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
	if q.Op == "thread" {
		return m.control(q)
	}
	m.Lock()
	defer m.Unlock()
	if m.closed {
		return Response{Error: "daemon shutting down"}
	}
	if q.Provider != m.provider {
		return Response{Error: "provider mismatch"}
	}
	if q.Protocol != 0 && q.Protocol != ProtocolVersion {
		return Response{Error: "incompatible protocol"}
	}
	out.Protocol = ProtocolVersion
	if q.Op == "capabilities" {
		return m.capabilities(q)
	}
	if q.Op == "resume-provider" {
		if q.Scope != nil || q.ExternalGrant != "" {
			return Response{Error: "only the local operator can resume a provider"}
		}
		key := providerKey(cmp.Or(q.Target, q.Provider), q.Instance)
		if q.ID != "" {
			s := m.threads[q.ID]
			if s == nil || s.Deleted || s.Transferred || providerKey(s.driver(m.provider), s.Instance) != key {
				return Response{Error: "provider selection changed"}
			}
		}
		prev, ok := m.retryAt[key]
		if q.Until != 0 && prev != q.Until {
			return Response{Error: "provider retry time changed"}
		}
		if !ok {
			return Response{Error: "instance is not paused"}
		}
		delete(m.retryAt, key)
		if err := m.save(); err != nil {
			m.retryAt[key] = prev
			return Response{Error: err.Error()}
		}
		return out
	}
	if q.Reviews != nil && q.Op != "send-reviews" {
		return Response{Error: "review settings require send-reviews"}
	}
	s := m.threads[q.ID]
	if q.ID != "" && (s == nil || !q.Scope.matches(s)) {
		return Response{Error: "thread not found"}
	}
	if s != nil && (s.Deleted || (s.changing || s.Transferred) && q.Op != "list") {
		return Response{Error: "read-only or deleted thread"}
	}
	if s != nil && (s.ReviewID != "" || s.TaskID != "" && (s.review == nil || s.review.Active())) {
		switch q.Op {
		case "list", "stop", "answer", "deny", "pin", "read", "archive", "rename":
		case "allow", "steer", "steer-queued":
			if s.ReviewID != "" {
				return Response{Error: "reviewers cannot accept approvals or steering"}
			}
		default:
			return Response{Error: "a reviewer only accepts answers and stop requests"}
		}
	}
	title, err := q.requestedTitle()
	if err != nil {
		return Response{Error: err.Error()}
	}
	switch q.Op {
	case "list":
	case "load-history":
		if s == nil || !q.History || q.Scope != nil || q.ExternalGrant != "" || q.Remote {
			return Response{Error: "history loading requires a local conversation"}
		}
		m.loadHistory(s, codexHistory)
	case "queue", "unqueue", "resume-queue", "steer", "steer-queued":
		if s == nil {
			return Response{Error: "select a thread"}
		}
		switch q.Op {
		case "queue":
			if q.Expires != 0 {
				return Response{Error: "retained queue requires the thread protocol"}
			}
			err = s.enqueue(q)
		case "steer", "steer-queued":
			err = s.steer(q)
		case "unqueue":
			if r := s.active; r != nil && r.steering != nil && r.steering.queued == q.Decision {
				return Response{Error: "message is being steered"}
			}
			prior := slices.Clone(s.queue)
			out.Removed, err = s.removeQueued(q.Decision)
			if err == nil && out.Removed.Expires != 0 {
				if err = m.save(); err != nil {
					s.queue = prior
				}
			}
		case "resume-queue":
			err = m.resumeQueue(s, q)
		}
		if err != nil {
			return Response{Error: err.Error()}
		}
	case "send", "send-reviews", "send-model", "send-effort", "send-mode", "send-named", "btw", "btw-mode", "btw-named":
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
			if q.Reviews != nil && *q.Reviews && m.reviewWarning != "" {
				return Response{Error: m.reviewWarning}
			}
			next := &session{Summary: Summary{ID: uid(), Cwd: q.Cwd, Title: title,
				Reviews: !fork && m.reviewWarning == "" && (q.Reviews == nil || *q.Reviews)}}
			if fork {
				// The parent can be running or waiting for a decision. Snapshot
				// its context without borrowing its process, turn or transcript.
				if s == nil || s.Archived || s.ParentID != "" || s.Native == "" || s.ExternalGrant != "" {
					return Response{Error: "/btw requires an existing, unarchived main session"}
				}
				next.ParentID, forkFrom = s.ID, s.Native
				next.Project, next.Registration, next.Instance, next.Driver = s.Project, s.Registration, s.Instance, s.Driver
				next.Repository, next.Directory, next.Checkout, next.Branch = s.Repository, s.Directory, s.Checkout, s.Branch
				q.Provider = s.driver(m.provider)
				next.Cwd, next.cwdID = s.Cwd, s.cwdID
				next.Model, next.Effort, next.Plan = s.Model, s.Effort, s.Plan
				next.codexPlan = s.Plan
			}
			s = next
		} else if m.historyReads[s] != nil {
			return Response{Error: "Codex history is loading. Draft retained. Send again when loading finishes."}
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
		prev, priorTitles := s.Summary, s.titles
		switch q.Op {
		case "rename":
			if q.PreviousTitle == nil || *q.PreviousTitle != s.Title {
				return Response{Error: "thread title changed in another editor; refresh and try again"}
			}
			s.rename(title, "manual", "")
		case "read":
			if s.Result == "" || s.Result != q.Run || s.Run != "" {
				return Response{Error: "result has changed"}
			}
			s.Unread = false
		case "pin":
			pin := !s.Pinned
			if q.Value != nil {
				pin = *q.Value
			}
			m.setPin(s, pin)
		case "archive":
			if len(s.queue) != 0 {
				return Response{Error: "clear the queue before archiving"}
			}
			if s.active != nil || s.awaitingReview() {
				return Response{Error: "stop the running thread before archiving"}
			}
			s.Archived = !s.Archived
			if q.Value != nil {
				s.Archived = *q.Value
			}
			if s.Archived {
				s.WakeEpoch++
			}
		}
		if err := m.save(); err != nil {
			// A live provider may still be reading its launch settings.
			s.PinOrder, s.titles = prev.PinOrder, priorTitles
			s.Title, s.Pinned, s.Archived, s.Unread, s.WakeEpoch = prev.Title, prev.Pinned, prev.Archived, prev.Unread, prev.WakeEpoch
			return Response{Error: err.Error()}
		}
	case "stop", "allow", "deny", "answer":
		if s == nil || s.active == nil || q.Run != s.Run {
			return Response{Error: "turn has changed"}
		}
		r := s.active
		if q.Op == "allow" || q.Op == "answer" {
			if _, err := m.authorize(s.Summary, s.keep); err != nil {
				return Response{Error: err.Error()}
			}
			if err := s.checkDirectory(); err != nil {
				return Response{Error: err.Error()}
			}
		}
		if q.Op == "stop" && q.Action == "force-stop" {
			if s.Status != turn.Stopping || r.force == nil {
				return Response{Error: "request a normal stop for this run first"}
			}
			select {
			case <-r.force:
			default:
				close(r.force)
			}
		} else if q.Op == "stop" {
			if err := r.stop(); err != nil {
				return Response{Error: err.Error()}
			}
		} else {
			if err := r.resolve(q); err != nil {
				return Response{Error: err.Error()}
			}
			s.Status = r.state.Snapshot().Status
		}
	default:
		return Response{Error: "unknown operation"}
	}
	// Sort pointers under the manager lock. Copy only the final public rows
	// for the socket writer, which runs after the lock is released.
	order := make([]*session, 0, len(m.threads))
	for _, t := range m.threads {
		if !t.Deleted && q.Scope.matches(t) {
			order = append(order, t)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if (a.Status == turn.Waiting) != (b.Status == turn.Waiting) {
			return a.Status == turn.Waiting
		}
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		if a.Pinned && a.PinOrder != b.PinOrder {
			return a.PinOrder < b.PinOrder
		}
		if a.Updated == b.Updated {
			return a.ID < b.ID
		}
		return a.Updated > b.Updated
	})
	out.Threads = m.summaries(order)
	if s != nil {
		out.ID = s.ID
		out.Text = s.text.String()
		if q.Scope == nil && s.canLoadHistory(m.provider) {
			out.HistoryState = cmp.Or(s.historyState, "available")
		}
		out.Figures = s.figureList("")
		out.Draft = s.failedDraft
		out.Queue = slices.Clone(s.queue)
		if len(out.Queue) > 0 {
			out.QueueVersions = map[string]string{}
			for _, item := range out.Queue {
				out.QueueVersions[item.ID] = digest(item)
			}
		}
		if s.active != nil {
			for _, id := range s.active.state.Snapshot().Pending {
				out.Pending = append(out.Pending, s.active.pending[id].Approval)
			}
		}
	}
	out.Warning = m.warning
	if m.reviewWarning != "" {
		out.Warning = strings.TrimSpace(out.Warning + " " + m.reviewWarning)
	}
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
	if pending, _ := s.waitingBackground(""); pending {
		return errors.New("a background job is awaited, release it before sending")
	}
	if s.awaitingReview() {
		return errors.New("finish or stop the current review before sending")
	}
	k := turn.Key{Connection: uid(), Thread: s.ID, Turn: q.reservedRun}
	if k.Turn == "" {
		k.Turn = uid()
	} else if s.record(k.Turn) != nil {
		return errors.New("queued run already admitted")
	}
	return m.startBound(s, q, forkFrom, k, nil)
}

func (m *manager) startBound(s *session, q Request, forkFrom string, k turn.Key, delivery *review) error {
	if s.changing || s.Transferred || s.Deleted || s.active != nil || s.Archived {
		return errors.New("thread busy or archived")
	}
	creating := m.threads[s.ID] == nil
	if !creating && !s.WaitingStart && s.Native == "" {
		return errors.New("no provider session to resume; create a new thread")
	}
	q.Provider = s.driver(m.provider)
	next, err := q.settings(s.Summary)
	if err != nil {
		return err
	}
	if err := s.checkDirectory(); err != nil {
		return err
	}
	policy, err := m.authorize(next, q.History)
	if err != nil {
		return err
	}
	if q.Cause != "" && q.Cause != "remote" && policy.DisableAutomation {
		return errors.New("automation disabled by policy")
	}
	goalID, err := s.goalFor(q, q.Provider, delivery)
	if err != nil {
		return err
	}
	if goalID != "" {
		if err = s.goalAllowed(q.Provider, policy); err != nil {
			return err
		}
		if next.Plan != s.goal.Plan || next.Model != s.Model || next.Effort != s.Effort {
			return errors.New("pause the goal before changing permissions or model")
		}
	}
	if q.NewSession {
		if q.Action != "send" || s.TaskID != "" || s.awaitingReview() || len(s.children) > 0 || s.ContextRun != "" || s.ReviewID != "" || s.ParentID != "" || len(s.queue) > 0 || s.output != nil && s.output.Submitted == "" || len(s.backgroundRows(false)) != 0 {
			return errors.New("new session requires an idle standalone conversation without dependent work")
		}
		next.Native, next.ActualModel = "", ""
	}
	if err = s.quota(policy); err != nil {
		return err
	}
	if k.Thread != s.ID {
		return turn.ErrIdentity
	}
	state, err := turn.Start(k)
	if err != nil {
		return err
	}
	// A previous Codex turn may have been rerouted. A warm turn
	// requests the selected model again, without a thread/start reply.
	if s.Model != next.Model || q.Provider == "codex" && next.Model != "" {
		next.ActualModel = ""
	}
	if len(q.Schema) > 0 {
		if s.output != nil && s.output.Submitted == "" && len(s.output.Schema) > 0 {
			return errors.New("finish or cancel the outstanding output request")
		}
		if err := validateSchema(q.Schema); err != nil {
			return err
		}
		if s.ReviewID != "" || q.Provider != "codex" && q.Provider != "claude-code" {
			return errors.New("output unsupported on this thread")
		}
	}
	if goalID != "" || len(q.Schema) != 0 || s.output != nil && s.output.Submitted == "" && len(s.output.Schema) != 0 {
		if q.Provider == "codex" && next.Native != "" && !s.codexOutput {
			return errors.New("structured output was not registered on this Codex session. Start a new session before requesting output")
		}
		reg, err := project.Read(m.stateRoot())
		if err != nil {
			return err
		}
		if err = reg.Check(next.Project, next.Instance, q.Provider, next.Model, outputTool.Name); err != nil {
			return err
		}
	}
	if q.ResumeUntil != 0 && (policy.DisableHistory || s.TaskID != "" || forkFrom != "" || s.ReviewID != "" || delivery != nil || q.ResumeUntil <= time.Now().UnixMilli()) {
		return errors.New("cannot retain this request for restart")
	}
	if s.ContextRun != "" {
		text, e := m.contextFor(s, q.Prompt)
		if e != nil {
			return e
		}
		if q.userText == "" {
			q.userText = cmp.Or(q.Prompt, continuePrompt)
		}
		q.Prompt = cmp.Or(q.Prompt, continuePrompt) + contextHeading + text
		if err = q.checkPrompt(); err != nil {
			return err
		}
		next.ContextSource, next.ContextRun = "", ""
	}
	next.PausedReason = ""
	next.Run = k.Turn
	next.WaitingStart = false
	next.NeedInput = false
	next.Snoozed, next.SnoozedUntil = false, 0
	if delivery == nil {
		next.OrganizeAfter, next.OrganizeRun = "", ""
	}
	next.Settled, next.SettledAt = false, 0
	next.Unread = false
	next.Status = turn.Running
	next.Updated = time.Now().UnixMilli()
	next.Activity = "Starting"
	next.Started = next.Updated
	next.ElapsedMS = 0
	prev := s.Summary
	s.Summary = next
	origin := cmp.Or(q.Origin, "user")
	if delivery != nil {
		origin = "delegation-result"
	} else if s.TaskID != "" && s.review != nil && s.review.Child == k {
		origin = "delegation"
	} else if forkFrom != "" {
		origin = "btw"
	}
	oldCount, oldReceipts, oldOutput := len(s.runs), len(s.receipts), s.output
	oldContracts := len(s.outputs)
	if len(q.Schema) > 0 {
		if oldOutput != nil && oldOutput.Submitted != "" {
			s.outputs = append(s.outputs, *oldOutput)
		}
		s.output = &Contract{Requested: k.Turn, Schema: q.Schema, Until: q.Expires}
	}
	oldGoal := s.goal
	if goalID != "" {
		g := s.goal.clone()
		g.change("running", "")
		g.Turns++
		g.Run, g.Verdict, g.RetryAt = k.Turn, "", 0
		s.goal = g
	} else if s.goal != nil && (s.goal.State == "continuing" || q.NewSession && s.goal.State == "armed") {
		s.goal = s.goal.clone()
		s.goal.change("paused", "conversation changed")
	}
	oldOutbox := s.outbox
	s.outbox = nil
	if q.ResumeUntil > 0 {
		s.outbox = &Unsent{Run: k.Turn, Prompt: q.Prompt, Saved: q.History, Until: q.ResumeUntil}
	}
	s.beginRecord(q, k, origin)
	// A later editor with history enabled must not import a private turn
	// from the provider after the daemon forgets its in-memory transcript.
	previousNoImport := s.noHistoryImport
	s.noHistoryImport = previousNoImport || !q.History
	m.threads[s.ID] = s
	if err = m.save(); err != nil {
		s.noHistoryImport = previousNoImport
		s.outbox, s.goal, s.outputs = oldOutbox, oldGoal, s.outputs[:oldContracts]
		s.runs, s.receipts, s.output = s.runs[:oldCount], s.receipts[:oldReceipts], oldOutput
		if creating {
			delete(m.threads, s.ID)
		} else {
			s.Summary = prev
		}
		return err
	}
	if q.NewSession {
		if s.claude != nil {
			s.claude.retire()
			s.claude = nil
		}
		s.codexModel, s.codexEffort, s.codexPlan = "", "", false
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if s.TaskID != "" {
		ctx, cancel = context.WithDeadline(context.Background(), s.deadline(policy))
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	r := &run{delegatedReport: s.TaskID != "" && s.review != nil && (s.review.Child == k || delivery != nil), force: make(chan struct{}), limit: policy.Tokens, manager: m, s: s, forkFrom: forkFrom, ctx: ctx, cancel: cancel, state: state, key: k, pending: make(map[string]*prompt), delivery: delivery}
	if goalID != "" {
		r.goalID, r.goalText = goalID, s.goal.Condition
		r.contract, r.schema = k.Turn, json.RawMessage(goalSchema)
	} else if s.output != nil && s.output.Submitted == "" && len(s.output.Schema) > 0 {
		r.contract, r.schema = s.output.Requested, s.output.Schema
	}
	if s.ReviewID != "" && s.review != nil && s.review.Targets != "" {
		_ = json.Unmarshal([]byte(s.review.Targets), &r.patches)
	}
	s.active = r
	m.signal()
	if delivery == nil {
		s.family = k
		s.report, s.reportRun = "", ""
	} else {
		r.batch = delivery.batch
	}
	s.keep = q.History
	s.failedDraft = ""
	if delivery != nil {
		s.append("\n[Review returned]\n\n" + r.driver() + "\n")
	} else if s.ReviewID != "" {
		s.append("\nReview request\n" + q.Prompt + "\n\n" + r.driver() + "\n")
	} else {
		s.append("\nYou\n" + cmp.Or(q.userText, q.Prompt) + "\n\n" + r.driver() + "\n")
	}
	m.turns.Go(func() { r.execute(q.Prompt) })
	return nil
}

func (r *run) execute(prompt string) {
	var status turn.Status
	var err error
	lease, err := r.prepareRun()
	if err == nil {
		err = r.dispatch()
	}
	if err != nil {
		if r.ctx.Err() != nil {
			status = turn.Interrupted
		} else {
			status = turn.Failed
		}
	} else if r.driver() == "codex" {
		status, err = r.codex(prompt)
	} else {
		status, err = r.claude(prompt)
	}
	if lease != nil {
		r.afterFiles()
		lease.Close()
	}
	r.finish(status, prompt, err)
}

func (r *run) finish(status turn.Status, prompt string, err error) {
	r.Lock()
	defer r.Unlock()
	stopped := r.ctx.Err() != nil
	if r.limited || errors.Is(r.ctx.Err(), context.DeadlineExceeded) {
		if !r.limited {
			r.s.PausedReason = "delegated run timed out"
		}
		err = errors.New(r.s.PausedReason)
		status = turn.Interrupted
	}
	r.cancel()
	// A completion can arrive before a steer receipt. Do not run a
	// potentially delivered message again as a normal follow-up.
	unconfirmed := r.steering != nil
	if unconfirmed {
		r.resolveSteer(errUnconfirmed)
		r.s.append("\n[Steer not confirmed. Check the conversation before retrying.]\n")
	}
	if r.s.ReviewID != "" && status == turn.Completed {
		if len(r.state.Snapshot().Pending) != 0 {
			status, err = turn.Disconnected, errors.New("review ended with an unanswered question")
		} else if strings.TrimSpace(r.report) == "" || len(r.report) > maxReviewResult {
			status, err = turn.Failed, errors.New("missing or oversized review report")
		}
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
	for id, f := range r.s.figures {
		if f.Run != r.key.Turn {
			continue
		}
		if !f.Attached || stopped || err != nil || r.s.Status != turn.Completed {
			r.s.removeFigure(id)
		} else {
			r.s.text.pinFigure(id)
		}
	}
	// A login or quota failure may arrive after send was accepted. Keep
	// the user's exact input for explicit editing, never automatic replay.
	if r.s.ReviewID == "" && r.s.TaskID == "" && r.delivery == nil && (r.s.Status == turn.Failed || (r.s.Status == turn.Disconnected && r.forkFrom != "" && r.s.Native == "")) {
		r.s.failedDraft = prompt
	}
	r.s.outbox = nil
	r.recordLimit(r, err)
	r.s.ElapsedMS = max(0, time.Now().UnixMilli()-r.s.Started)
	r.s.Activity = ""
	r.s.Result, r.s.Unread = r.key.Turn, true
	if r.s.FirstResult == "" {
		r.s.FirstResult = r.key.Turn
	}
	r.endRecord(err)
	r.finishGoal(stopped, err != nil || unconfirmed)
	r.s.Run = ""
	r.s.active = nil
	r.signal()
	r.s.Updated = time.Now().UnixMilli()
	if stopped || unconfirmed || err != nil || r.closed {
		r.s.OrganizeAfter, r.s.OrganizeRun = "", ""
	} else {
		r.s.finishOrganization()
	}
	r.checkpoint()
	if r.finishReview(stopped || unconfirmed || r.closed || err != nil || r.warning != "" || r.s.Status != turn.Completed) {
		return
	}
	// A provider may report completion after a stop was accepted. In that
	// race the result stands, but the user's stop still pauses the queue.
	if !stopped && !unconfirmed && !r.closed && err == nil && r.s.Status == turn.Completed && !r.s.NeedInput && r.warning == "" && len(r.s.queue) != 0 {
		if err := r.startNext(r.s); err != nil {
			r.s.append(fmt.Sprintf("\n[Queue paused: %v]\n", err))
		}
	}
}
func (r *run) sessionID(id string, codexOutput bool) error {
	r.Lock()
	defer r.Unlock()
	if id == "" || id == r.forkFrom || r.s.Native != "" && r.s.Native != id {
		return errors.New("provider session identity mismatch")
	}
	if rec := r.s.record(r.key.Turn); rec != nil {
		rec.Phase = "running"
	}
	if r.s.Native == "" {
		for _, other := range r.threads {
			if other.Native == id && other.driver(r.provider) == r.driver() {
				return errors.New("provider session already belongs to another thread")
			}
		}
		if r.s.review != nil && r.s.review.Child == r.key {
			if err := r.attachReviewer(id); err != nil {
				return err
			}
		}
		r.s.Native, r.s.codexOutput = id, codexOutput
		r.checkpoint()
		if r.warning != "" {
			return errors.New(r.warning)
		}
	}
	return nil
}
func (r *run) activity(text string) { r.Lock(); defer r.Unlock(); r.addActivityLocked(text) }
func (r *run) write(text string)    { r.Lock(); defer r.Unlock(); r.s.append(text) }
