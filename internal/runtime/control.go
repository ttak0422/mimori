package runtime

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Options are available through the versioned "thread" operation. A v1
// daemon will reject the whole operation, even for an otherwise valid send.
// A scope only narrows the target of a request. Compare it inside the same
// lock used for the read or mutation, including on replay and after waiting.
type ThreadScope struct {
	Project, Directory, DirectoryID, Except string
}

func (p *ThreadScope) matches(s *session) bool {
	return p == nil || s != nil && p.DirectoryID != "" && s.cwdID == p.DirectoryID &&
		s.Cwd == p.Directory && s.Project == p.Project && s.ID != p.Except && s.ExternalGrant == "" &&
		s.TaskID == "" && s.ParentID == "" && s.ReviewID == "" && !s.Deleted && !s.Transferred && !s.changing
}

type Options struct {
	References                                                                  []Reference     `json:",omitempty"`
	Scope                                                                       *ThreadScope    `json:",omitempty"`
	MoveBranch                                                                  string          `json:",omitempty"`
	Move                                                                        *Conversation   `json:",omitempty"`
	ExternalGrant                                                               string          `json:",omitempty"`
	MaxTokens, GoalRevision                                                     int64           `json:",omitempty"`
	MaxTurns                                                                    int             `json:",omitempty"`
	ExpectedEpoch                                                               *int64          `json:",omitempty"`
	Cause, ExpectedHead                                                         string          `json:",omitempty"`
	Command                                                                     []string        `json:",omitempty"`
	Instance, Isolation, Branch, Workspace, Trust                               string          `json:",omitempty"`
	Remote                                                                      bool            `json:",omitempty"`
	Init                                                                        []string        `json:",omitempty"`
	Upload                                                                      string          `json:",omitempty"`
	Attachments                                                                 []string        `json:",omitempty"`
	Action, Token, Project, Origin, Target, Source, Query, Route, Group, Reason string          `json:",omitempty"`
	Schema                                                                      json.RawMessage `json:",omitempty"`
	Until, Expires, ResumeUntil, After                                          int64           `json:",omitempty"`
	Offset, Limit, Timeout                                                      int             `json:",omitempty"`
	Before                                                                      *string         `json:",omitempty"`
	Expected, Mode, Field, Role, Base                                           string          `json:",omitempty"`
	Settled, UntilOutput, Reverse, All, FirstNotify, NewSession, TrackChanges   bool            `json:",omitempty"`
}

type Details struct {
	Titles                                      []TitleChange     `json:",omitempty"`
	Transfer                                    *TransferView     `json:",omitempty"`
	Goal                                        *Goal             `json:",omitempty"`
	Task                                        fields            `json:",omitempty"`
	Figures                                     []Figure          `json:",omitempty"`
	Jobs                                        []Background      `json:",omitempty"`
	Snapshots                                   []string          `json:",omitempty"`
	QueueVersions                               map[string]string `json:",omitempty"`
	Files                                       []Attachment      `json:",omitempty"`
	RequestID                                   string            `json:",omitempty"`
	RunID, ResultRun, Route, Reason, Link, Next string            `json:",omitempty"`
	Status                                      turn.Status       `json:",omitempty"`
	Revision                                    int64             `json:",omitempty"`
	Timeout, Partial, Replayed                  bool              `json:",omitempty"`
	Records                                     []RunRecord       `json:",omitempty"`
	Output                                      *Contract         `json:",omitempty"`
}

func (m *manager) control(q Request) (out Response) {
	if q.Protocol != ProtocolVersion || q.Provider != m.provider {
		return Response{Error: "incompatible thread protocol or provider"}
	}
	if q.Action == "send-attachments" {
		if len(q.Attachments)+len(q.References) == 0 {
			return Response{Error: "expected one or more attachments"}
		}
		q.Action = "send"
	}
	if len(q.Attachments)+len(q.References) > 0 && !slices.Contains([]string{"send", "steer", "queue", "retry"}, q.Action) {
		return Response{Error: "attachments require a destination thread and a message operation"}
	}
	if q.Origin != "" || q.Action == "" {
		return Response{Error: "invalid caller-supplied operation or sender"}
	}
	if q.Cause != "" && (q.Action != "send" && q.Action != "launch" || !slices.Contains([]string{"workflow", "schedule", "watch", "goal", "remote", "remote-result", "external"}, q.Cause) || q.Token == "" || q.Route != "" && q.Route != "send") {
		return Response{Error: "invalid managed request"}
	}
	if q.ExternalGrant != "" && q.Cause != "remote" && q.Cause != "external" {
		return Response{Error: "invalid grant dispatch"}
	}
	if q.Cause != "" {
		q.Origin = q.Cause
	}
	if q.Action == "wait" {
		return m.wait(q)
	}
	if q.Action == "capabilities" {
		m.Lock()
		res := m.capabilities(q)
		m.Unlock()
		if q.All && res.Capabilities != nil && res.Capabilities.Unavailable == "" {
			res.Capabilities.discover(q.Cwd)
		}
		return res
	}
	switch q.Action {
	case "answer", "deny", "allow", "stop", "force-stop", "pin", "read-result", "archive", "resume-provider", "btw":
		q.Op = q.Action
		if q.Action == "force-stop" {
			q.Op = "stop"
		}
		if q.Action == "read-result" {
			q.Op = "read"
		}
		if q.Action == "btw" && q.Title != nil {
			q.Op = "btw-named"
		}
		return m.handle(q)
	}
	m.Lock()
	defer m.Unlock()
	if m.closed {
		return Response{Error: "daemon shutting down"}
	}
	if !readOnly(q) {
		m.sweep(time.Now().UnixMilli())
	}
	if q.Offset < 0 || q.Limit < 0 || q.Timeout < 0 || len(q.Token) > 256 {
		return Response{Error: "invalid thread options"}
	}
	if q.Token != "" {
		normalized := q
		normalized.Dir = "" // the manager is already bound to this state root
		q.fingerprint = digest(normalized)
		if replay, found := m.replay(q); found {
			return replay
		}
		if q.Action != "lookup" {
			if m.inflight == nil {
				m.inflight = map[string]chan struct{}{}
			}
			key := digest(q.Token)
			for m.inflight[key] != nil {
				wait := m.inflight[key]
				m.Unlock()
				select {
				case <-wait:
				case <-time.After(45 * time.Second):
					m.Lock()
					return Response{Error: "request still pending, use lookup"}
				}
				m.Lock()
				if replay, found := m.replay(q); found {
					return replay
				}
				if m.closed {
					return Response{Error: "shutting down"}
				}
			}
			m.inflight[key] = make(chan struct{})
			defer func() { close(m.inflight[key]); delete(m.inflight, key) }()
		}
	}
	if q.Action == "lookup" {
		if m.inflight[digest(q.Token)] != nil {
			return Response{Error: "request still pending"}
		}
		return Response{Error: "request not found"}
	}
	if q.ResumeUntil != 0 && (q.ResumeUntil <= time.Now().UnixMilli() || q.ResumeUntil > time.Now().Add(30*24*time.Hour).UnixMilli()) {
		return Response{Error: "resume consent must expire in the next 30 days"}
	}
	if q.Expires != 0 && (q.Expires <= time.Now().UnixMilli() || q.Expires > time.Now().Add(30*24*time.Hour).UnixMilli()) {
		return Response{Error: "expiry must be in the next 30 days"}
	}
	if q.Action == "list" || q.Action == "summary" || q.Action == "search" || q.Action == "children" {
		return m.search(q)
	}
	s := m.threads[q.ID]
	if q.Action == "launch" || q.Action == "branch" || q.Action == "transfer-receive" {
		if q.ID != "" {
			return Response{Error: "specify source for a branch; no destination ID is accepted"}
		}
		return m.launch(q)
	}
	if s == nil || s.Deleted || !q.Scope.matches(s) {
		return Response{Error: "thread not found"}
	}
	switch q.Action {
	case "transfer-inspect", "transfer-freeze", "transfer-commit", "transfer-abort":
		return m.transferControl(s, q)
	case "titles":
		out = m.view(s)
		out.Titles = slices.Clone(s.titles)
		return out
	case "goal-status":
		return m.goalResponse(s)
	case "read", "history", "result", "activities", "status", "questions", "queue-list", "queue-get":
		return m.readTask(q, s)
	case "background-list", "background-read", "background-start", "background-update", "background-stop":
		return m.backgroundControl(s, q)
	case "task":
		for _, v := range s.children {
			if v.ID != q.Decision {
				continue
			}
			child := m.threads[v.Child.Thread]
			if child == nil || child.Deleted {
				break
			}
			cleared := s.retiredTasks[v.ID] || child.retiredTasks[v.ID]
			task := v.result(!cleared)
			if cleared {
				task["cleared"] = true
			}
			task["current"] = child.TaskID == v.ID
			task["parentRun"] = v.Owner.Parent.Turn
			task["reference"] = m.provider + "/" + s.ID + "/" + v.ID
			if !cleared && v.ResultRun != "" && task["report"] == "" {
				if rec := child.record(v.ResultRun); rec != nil && rec.Task == v.ID && rec.Status == turn.Completed && !rec.Partial {
					addReport(task, rec.Answer)
				}
			}
			return Response{ID: s.ID, Protocol: ProtocolVersion, Details: Details{Task: task}}
		}
		return Response{Error: "delegation unavailable or belongs to a different parent"}
	case "artifact":
		return s.figure(q)
	case "snapshot-list", "diff":
		return m.locationAction(q, s)
	case "attachment-list":
		files, _ := s.attachment(q)
		out = m.view(s)
		out.Files = files
		return out
	}
	if s.changing {
		return Response{Error: "thread is being moved or restored"}
	}
	if s.Transferred {
		return Response{Error: "thread transferred; original is read-only"}
	}
	if q.After != 0 && q.After != m.revision {
		return Response{Error: "thread index changed; refresh before editing"}
	}
	if s.ReviewID != "" && q.Action != "purge" && q.Action != "delete" || s.TaskID != "" && s.review == nil {
		return Response{Error: "read-only delegate"}
	}
	q.Provider = s.driver(m.provider)
	switch q.Action {
	case "configure", "send", "queue", "steer", "retry", "import":
		if err := m.validateSelection(s, q); err != nil {
			return Response{Error: err.Error()}
		}
	}
	switch q.Action {
	case "goal-set", "goal-pause", "goal-resume", "goal-resume-limit", "goal-clear":
		return m.goalControl(s, q)
	case "discard-artifact":
		return s.figure(q)
	case "secret":
		if s.active == nil {
			return Response{Error: "no active secret request"}
		}
		if err := s.active.provideSecret(q); err != nil {
			return Response{Error: err.Error()}
		}
		return m.view(s)
	case "move", "checkpoint", "restore":
		return m.locationAction(q, s)
	case "prepare", "discard":
		files, err := s.attachment(q)
		if err != nil {
			return Response{Error: err.Error()}
		}
		out = m.view(s)
		out.Files = files
		return out
	case "send", "queue", "steer", "retry", "import":
		return m.sendControl(s, q)
	case "steer-queued":
		q.Op = "steer-queued"
		if err := s.steer(q); err != nil {
			return Response{Error: err.Error()}
		}
		out = m.view(s)
		out.Route = "steer"
		return out
	case "resume-queue":
		if err := m.resumeQueue(s, q); err != nil {
			return Response{Error: err.Error()}
		}
		return m.view(s)
	case "queue-edit", "queue-move", "unqueue":
		before := slices.Clone(s.queue)
		if err := s.queueChange(q); err != nil {
			return Response{Error: err.Error()}
		}
		if err := m.save(); err != nil {
			s.queue = before
			return Response{Error: err.Error()}
		}
		out = m.view(s)
		out.Queue = slices.Clone(s.queue)
		return out
	case "stop-tree":
		if q.Run == "" || q.Run != s.family.Turn || m.validateStopTree(s) != nil {
			return Response{Error: "expected the current root run"}
		}
		if s.active != nil {
			if err := s.active.stop(); err != nil {
				return Response{Error: err.Error()}
			}
		} else {
			s.WakeEpoch++
			s.OrganizeAfter, s.OrganizeRun = "", ""
			if len(s.queue) > 0 {
				s.NeedInput = true
				s.PausedReason = "queued work paused after family stop"
			}
			if s.goal != nil && s.goal.State == "continuing" {
				s.goal.change("paused", "stopped by user")
				if s.goalTimer != nil {
					s.goalTimer.Stop()
					s.goalTimer = nil
				}
			}
			m.stopChildren(s)
			m.stopFamilyJobs(s)
			m.checkpoint()
		}
		return m.view(s)
	case "organize", "rename", "regenerate-title":
		return m.organize(s, q)
	case "configure", "compact", "delete", "purge", "cancel-output", "rewind":
		return m.edit(s, q)
	}
	return Response{Error: "unknown thread operation"}
}

func (m *manager) launch(q Request) Response {
	reg, err := project.Read(m.stateRoot())
	if err != nil {
		return Response{Error: err.Error()}
	}
	if q.Action == "branch" {
		src := m.threads[q.Source]
		if src == nil || src.Deleted || src.changing || src.Transferred || src.ExternalGrant != "" || src.ReviewID != "" || src.TaskID != "" {
			return Response{Error: "a local stable source is required"}
		}
		if q.Project != "" && q.Project != src.Project || q.Cwd != "" && q.Cwd != src.Cwd {
			return Response{Error: "branch cannot change project"}
		}
		q.Project, q.Cwd = src.Project, src.Cwd
		if src.Plan {
			if q.Plan != nil && !*q.Plan {
				return Response{Error: "branch cannot lower plan restrictions"}
			}
			q.Plan = new(true)
		}
		if q.Run == "" {
			for _, e := range slices.Backward(src.runs) {
				if e.Status == turn.Completed && e.Ended != 0 && !e.Superseded && e.Saved && !e.Partial {
					q.Run = e.ID
					break
				}
			}
		}
		if _, err := excerpt(src, q.Run, q.Limit, true); err != nil {
			return Response{Error: err.Error()}
		}
	}
	conf, err := reg.Effective(q.Project)
	if err != nil {
		return Response{Error: err.Error()}
	}
	// A named instance determines its provider even when the settings omit
	// Target. Compare resolved providers before inheriting model options.
	preferred := value(conf.Target)
	if preferred == "" && value(conf.Instance) != "" {
		inst, err := reg.Instance(value(conf.Instance))
		if err != nil && q.Instance == "" && q.Target == "" {
			return Response{Error: err.Error()}
		}
		preferred = inst.Provider
	}
	preferred = cmp.Or(preferred, m.provider)
	if q.Instance == "" {
		q.Target = cmp.Or(q.Target, preferred)
		if q.Target == preferred {
			q.Instance = value(conf.Instance)
		}
	}
	if q.Instance != "" {
		sel, e := reg.Instance(q.Instance)
		if e != nil {
			return Response{Error: e.Error()}
		}
		if q.Target != "" && q.Target != sel.Provider {
			return Response{Error: "instance and driver mismatch"}
		}
		q.Target = sel.Provider
	}
	if q.Target == preferred {
		if q.Model == nil {
			q.Model = conf.Model
		}
		if q.Effort == nil && value(q.Model) == value(conf.Model) {
			q.Effort = conf.Effort
		}
	}
	if q.Plan == nil {
		q.Plan = conf.Plan
	}
	if q.Reviews == nil {
		q.Reviews = conf.Reviews
	}
	driver := cmp.Or(q.Target, m.provider)
	if !slices.Contains([]string{"codex", "claude-code"}, driver) || m.provider != "codex" && m.provider != "claude-code" {
		return Response{Error: "unsupported launch target"}
	}
	if q.Role != "" && q.Role != "review" {
		return Response{Error: "only standalone read-only review or a regular launch is supported"}
	}
	title := "New thread"
	if q.Title != nil {
		var err error
		title, err = (Request{Op: "rename", Title: q.Title}).requestedTitle()
		if err != nil {
			return Response{Error: err.Error()}
		}
	}
	id := uid()
	if q.Project != "" && q.Cwd == "" {
		p, e := reg.Find(q.Project)
		if e != nil || p.DefaultPath() == "" {
			return Response{Error: "select a project repository using cwd"}
		}
		q.Cwd = p.DefaultPath()
	}
	if q.Cwd == "" {
		q.Cwd = filepath.Join(m.stateRoot(), "scratch", id)
		if err := os.MkdirAll(q.Cwd, 0700); err != nil {
			return Response{Error: err.Error()}
		}
	}
	q.Provider = driver
	if q.Model != nil && *q.Model != "" {
		if !validModel(*q.Model) || q.Effort != nil && *q.Effort != "" && !validEffort(driver, *q.Effort) {
			return Response{Error: "invalid model or effort"}
		}
		m.Unlock()
		err := checkExplicitModel(driver, q.Cwd, *q.Model, cmp.Or(value(q.Effort), ""))
		m.Lock()
		if err != nil {
			return Response{Error: err.Error()}
		}
		if m.closed {
			return Response{Error: "shutting down"}
		}

	}
	summary, err := q.settings(Summary{ExternalGrant: q.ExternalGrant, ID: id, Title: title, Cwd: q.Cwd, Driver: driver, Instance: cmp.Or(q.Instance, driver), Project: q.Project, Role: q.Role, Reviews: q.Role == "" && (q.Reviews == nil || *q.Reviews), FirstNotify: q.FirstNotify, TrackChanges: q.TrackChanges, Group: q.Group, Status: "idle", WaitingStart: true, Updated: time.Now().UnixMilli()})
	if err != nil {
		return Response{Error: err.Error()}
	}
	if q.Project != "" {
		p, err := reg.Find(q.Project)
		if err != nil {
			return Response{Error: err.Error()}
		}
		summary.Registration = p.Registration
	}
	if q.Role == "review" {
		summary.ReviewID = "standalone"
	}
	if q.Action == "branch" {
		summary.LinkedFrom = q.Source + "/" + q.Run
		summary.ContextSource, summary.ContextRun, summary.ContextLimit = q.Source, q.Run, q.Limit
	}
	s := &session{Summary: summary}
	if err = s.checkDirectory(); err != nil {
		return Response{Error: err.Error()}
	}
	if _, err = m.authorize(summary, q.History || q.ResumeUntil != 0 || q.Expires != 0); err != nil {
		return Response{Error: err.Error()}
	}
	if q.Prompt != "" {
		if err = q.checkPrompt(); err != nil {
			return Response{Error: err.Error()}
		}
	}
	if len(q.Schema) > 0 {
		if err = validateSchema(q.Schema); err != nil {
			return Response{Error: err.Error()}
		}
	}
	if len(q.Attachments) > 0 || q.Upload != "" {
		return Response{Error: "prepare attachments on an idle thread before sending"}
	}
	if q.Prompt == "" && (len(q.Schema) > 0 || q.Role == "review") {
		return Response{Error: "a review or structured task needs an initial message"}
	}
	if err = m.place(s, q, reg); err != nil {
		return Response{Error: err.Error()}
	}
	if m.closed {
		return Response{Error: "shutting down"}
	}
	if fresh, err := project.Read(m.stateRoot()); err != nil || fresh.Revision != reg.Revision {
		return Response{Error: "project settings changed during launch"}
	}
	if q.Action == "branch" {
		if _, err := m.contextFor(s, q.Prompt); err != nil {
			return Response{Error: err.Error()}
		}
	}
	if _, err = m.authorize(s.Summary, q.History || q.ResumeUntil != 0 || q.Expires != 0); err != nil {
		return Response{Error: err.Error()}
	}
	if q.Action == "transfer-receive" {
		if err = m.receive(s, q); err != nil {
			return Response{Error: err.Error()}
		}
		m.threads[id] = s
		if err = m.save(); err != nil {
			delete(m.threads, id)
			return Response{Error: err.Error()}
		}
		res := m.view(s)
		res.Route, res.RequestID = "transfer", q.Expected
		return res
	}
	if q.Prompt == "" {
		if len(q.Schema) > 0 || q.Role == "review" {
			return Response{Error: "a review or structured task needs an initial message"}
		}
		if q.Token != "" {
			s.receipts = append(s.receipts, Receipt{Key: digest(q.Token), Fingerprint: q.fingerprint, Route: "idle"})
		}
		m.threads[id] = s
		if err = m.save(); err != nil {
			delete(m.threads, id)
			return Response{Error: err.Error()}
		}
		res := m.view(s)
		res.Route = "idle"
		return res
	}
	if err = q.checkPrompt(); err != nil {
		return Response{Error: err.Error()}
	}
	if err = m.start(s, q, ""); err != nil {
		return Response{Error: err.Error()}
	}
	res := m.view(s)
	res.Route = "send"
	return res
}

func value(p *string) string {
	if p != nil {
		return *p
	}
	return ""
}

// A dormant branch retains the source position, not a second copy of chat
// history. Recheck registration and retention at the first actual send.
func (m *manager) contextFor(s *session, prompt string) (string, error) {
	src := s
	if s.ContextSource != "" {
		src = m.threads[s.ContextSource]
		if src == nil || src.Deleted || src.Transferred || src.changing || src.ExternalGrant != "" || src.Project != s.Project || src.Registration != s.Registration || src.Plan && !s.Plan || s.cwdID != src.cwdID && (s.Repository == "" || s.Repository != src.Repository) {
			return "", errors.New("branch source changed or unavailable")
		}
		if _, err := m.authorize(src.Summary, true); err != nil {
			return "", err
		}
	}
	limit, err := contextBudget(prompt, s.ContextLimit)
	if err != nil {
		return "", err
	}
	return excerpt(src, s.ContextRun, limit, true)
}

func (m *manager) sendControl(s *session, q Request) Response {
	if q.Cause != "" {
		if s.ExternalGrant != q.ExternalGrant || q.ExpectedEpoch != nil && *q.ExpectedEpoch != s.WakeEpoch || q.Expected == "" || q.Expected != cmp.Or(s.Result, s.ID) || s.active != nil || len(s.queue) > 0 || s.awaitingReview() || s.NeedInput || s.Settled || s.TaskID != "" || s.ParentID != "" || q.Project != "" && q.Project != s.Project || q.Cwd != "" && q.Cwd != s.Cwd || s.Plan && q.Plan != nil && !*q.Plan {
			return Response{Error: "managed destination changed, busy or awaiting user input"}
		}
		q.Route = "send"
	}
	if s.Archived {
		return Response{Error: "unarchive this conversation before sending"}
	}
	if s.TaskID != "" && s.review != nil && s.review.Active() && q.Action != "steer" {
		return Response{Error: "answer, steer or stop the active delegation"}
	}
	if q.Action == "retry" {
		if q.Run == "" || q.Run != s.Result || s.active != nil {
			return Response{Error: "select the interrupted run to retry"}
		}
		e := s.record(q.Run)
		if e == nil || e.Status != turn.Interrupted && e.Status != turn.Failed && e.Status != turn.Disconnected {
			return Response{Error: "select a stopped or failed run"}
		}
		if q.Prompt == "" {
			q.Prompt = e.Input
		}
		q.Origin = "retry"
	}
	if q.Action == "import" {
		if s.active != nil || len(s.queue) > 0 || q.Route != "" && q.Route != "send" {
			return Response{Error: "import requires an idle destination"}
		}
		src := m.threads[q.Source]
		if src == nil || src == s || src.Deleted || src.changing || src.Transferred || src.ExternalGrant != "" || s.ExternalGrant != "" || s.Project != src.Project || s.Registration != src.Registration || s.cwdID != src.cwdID && (s.Repository == "" || s.Repository != src.Repository) || q.Run == "" {
			return Response{Error: "expected a related source in this project"}
		}
		marker := "import/" + q.Source + "/" + q.Run
		if imported(s, src, q.Run) {
			return Response{Error: "already imported"}
		}
		if _, err := m.authorize(src.Summary, true); err != nil {
			return Response{Error: err.Error()}
		}
		e := src.record(q.Run)
		if e == nil || e.Superseded || e.Status != turn.Completed || !e.Saved || e.Partial || e.Answer == "" {
			return Response{Error: "source has no complete saved answer"}
		}
		q.userText = cmp.Or(q.Prompt, continuePrompt)
		budget, err := contextBudget(q.userText, q.Limit)
		if err != nil {
			return Response{Error: err.Error()}
		}
		prior := publicLine(*e, budget, false)
		if prior == "" {
			return Response{Error: "import exceeds context budget"}
		}
		q.Prompt = q.userText + contextHeading + prior
		q.Origin = marker
		q.Run = ""
	}
	if q.Run != "" && q.Action != "retry" && q.Run != s.Run {
		return Response{Error: "target run changed"}
	}
	if _, err := m.authorize(s.Summary, q.History || q.ResumeUntil != 0 || q.Expires != 0); err != nil {
		return Response{Error: err.Error()}
	}
	plain := q.Prompt
	var err error
	q, err = m.withAttachments(s, q)
	if err != nil {
		return Response{Error: err.Error()}
	}
	route := q.Route
	if q.Action == "queue" || q.Action == "steer" {
		route = q.Action
	}
	if route == "" || route == "auto" {
		route = "send"
		if s.active != nil {
			route = "queue"
			if s.active.canSteer() && len(q.Schema) == 0 && q.Model == nil && q.Effort == nil && q.Plan == nil && q.Token == "" {
				route = "steer"
			}
		}
	}
	if route != "send" && len(q.Schema) != 0 {
		return Response{Error: "structured output needs a new run"}
	}
	if s.active != nil && q.Run == "" {
		q.Run = s.Run
	}
	var item string
	switch route {
	case "queue":
		if err = s.enqueue(q); err == nil {
			p := &s.queue[len(s.queue)-1]
			item = p.ID
			p.Payload = q.Prompt[len(plain):]
			p.Prompt = plain
			if q.Token != "" {
				s.receipts = append(s.receipts, Receipt{Key: digest(q.Token), Fingerprint: q.fingerprint, Route: route, Item: item, Run: p.RunID})
			}
			if err = m.save(); err != nil {
				s.queue = s.queue[:len(s.queue)-1]
				if q.Token != "" {
					s.receipts = s.receipts[:len(s.receipts)-1]
				}
			}
		}
	case "steer":
		q.Op = "steer"
		err = s.steer(q)
	case "send":
		if len(s.queue) > 0 {
			return Response{Error: "resolve the current queue first"}
		}
		err = m.start(s, q, "")
	default:
		err = errors.New("expected auto, steer, queue or send")
	}
	if err != nil {
		return Response{Error: err.Error()}
	}
	s.discard(q.Attachments)
	out := m.view(s)
	out.Route = route
	out.RequestID = item
	if route == "steer" {
		out.RunID = q.Run
		out.Reason = "acknowledged"
	}
	if route == "queue" {
		out.RunID = s.queue[len(s.queue)-1].RunID
		out.Reason = "queued"
	}
	return out
}

func (m *manager) edit(s *session, q Request) Response {
	if s.changing || s.active != nil || s.awaitingReview() || len(s.queue) > 0 {
		return Response{Error: "thread has active, queued or undelivered work"}
	}
	for _, b := range s.background {
		if !b.ended() && b.State != "unknown" && (q.Action == "delete" || q.Action == "purge" || q.Action == "rewind") {
			return Response{Error: "finish background jobs first"}
		}
	}
	old := *s
	switch q.Action {
	case "compact":
		if s.TaskID != "" || len(s.children) > 0 || s.output != nil && s.output.Submitted == "" {
			return Response{Error: "finish dependent work or branch first"}
		}
		if q.Run == "" {
			q.Run = s.Result
		}
		if q.Run != s.Result {
			return Response{Error: "select the latest result to compact"}
		}
		if _, err := excerpt(s, q.Run, q.Limit, true); err != nil {
			return Response{Error: err.Error()}
		}
		s.ContextSource, s.ContextRun, s.ContextLimit, s.WaitingStart, s.Native = "", q.Run, q.Limit, true, ""
		s.codexModel, s.codexEffort, s.codexPlan = "", "", false
	case "configure":
		if q.Target != "" && q.Target != q.Provider && !q.NewSession {
			return Response{Error: "a provider switch needs a new session"}
		}
		if q.NewSession {
			q.Provider = cmp.Or(q.Target, q.Provider)
			if q.Provider != "codex" && q.Provider != "claude-code" || s.TaskID != "" || len(s.children) > 0 {
				return Response{Error: "branch into a new thread to preserve delegation identities"}
			}
			s.Driver, s.Model, s.Effort, s.ActualModel, s.Native = q.Provider, "", "", "", ""
			s.Instance = cmp.Or(q.Instance, q.Provider)
			s.WaitingStart = true
			s.ContextSource, s.ContextRun = "", ""
			if q.Run != "" {
				if _, err := excerpt(s, q.Run, q.Limit, true); err != nil {
					*s = old
					return Response{Error: err.Error()}
				}
				s.ContextRun, s.ContextLimit = q.Run, q.Limit
			}
			s.codexModel, s.codexEffort, s.codexPlan = "", "", false
		}
		updated, err := q.settings(s.Summary)
		if err == nil {
			_, err = m.authorize(updated, false)
		}
		if err != nil {
			*s = old
			return Response{Error: err.Error()}
		}
		s.Summary = updated
	case "delete", "purge":
		if q.Expected == "" || q.Expected != cmp.Or(s.Result, s.ID) {
			return Response{Error: "confirm the latest result or idle thread ID"}
		}
		if err := s.retireTasks(); err != nil {
			return Response{Error: err.Error()}
		}
		if q.Action == "delete" {
			s.Deleted = true
			s.Archived = true
		}
		s.text, s.recorded = transcript{}, transcript{}
		s.failedDraft, s.report, s.reportRun = "", "", ""
		s.goal = nil
		s.Native, s.codexModel, s.codexEffort, s.codexPlan = "", "", "", false
		s.WaitingStart = !s.Deleted
		s.NeedInput, s.PausedReason = false, ""
		s.output, s.outputs, s.titles = nil, nil, nil
		s.ContextSource, s.ContextRun = "", ""
		s.outbox = nil
		s.attachments = nil
		s.figures = nil
		s.background = nil
		s.runs = append([]RunRecord{}, s.runs...)
		for i := range s.runs {
			e := &s.runs[i]
			e.Input, e.Answer, e.Failure, e.Activities, e.Saved, e.Partial = "", "", "", nil, false, true
		}
	case "cancel-output":
		if s.output == nil || s.output.Requested != q.Run || s.output.Submitted != "" {
			return Response{Error: "no matching open output"}
		}
		s.output = nil
	case "rewind":
		if q.Expected != s.Result || s.TaskID != "" || len(s.children) > 0 {
			return Response{Error: "only the confirmed tip of an independent session can be rewound"}
		}
		text, err := excerpt(s, q.Run, q.Limit, true)
		if err != nil {
			return Response{Error: err.Error()}
		}
		s.runs = slices.Clone(s.runs)
		for i := len(s.runs) - 1; i >= 0 && s.runs[i].ID != q.Run; i-- {
			s.runs[i].Superseded = true
		}
		s.ContextSource = ""
		s.text, s.recorded = transcript{restored: text}, transcript{restored: text}
		s.Native = ""
		s.WaitingStart = true
		s.output = nil
		s.ContextRun, s.ContextLimit = q.Run, q.Limit
		s.LinkedFrom = s.ID + "/" + q.Run
		s.Result = q.Run
		s.Status = turn.Completed
	}
	if s.Native != old.Native || s.Archived && !old.Archived || s.Settled && !old.Settled || s.Deleted || q.Action == "purge" {
		s.WakeEpoch++
	}
	if err := m.save(); err != nil {
		*s = old
		return Response{Error: err.Error()}
	}
	if s.goal == nil && s.goalTimer != nil {
		s.goalTimer.Stop()
		s.goalTimer = nil
	}
	if s.claude != nil && (s.Native != old.Native || s.Deleted || q.Action == "purge") {
		s.claude.retire()
		s.claude = nil
	}
	return m.view(s)
}

// Provider discovery can block for seconds. Never prevent an interrupt or
// read while checking a proposed model. A successful check is valid only
// for the exact destination and immutable settings that were examined.
func (m *manager) validateSelection(s *session, q Request) error {
	if q.Action != "configure" {
		if q.Target != "" && q.Target != q.Provider || q.Instance != "" && q.Instance != s.Instance {
			return errors.New("change the driver or instance with configure and a new session")
		}
	} else if !q.NewSession && (q.Target != "" && q.Target != q.Provider || q.Instance != "" && q.Instance != s.Instance) {
		return errors.New("a provider or instance switch needs a new session")
	}
	if q.Plan != nil && !*q.Plan && s.Plan && (s.ExternalGrant != "" || s.TaskID != "" || q.Cause != "" || q.Scope != nil) {
		return errors.New("cannot lower plan restrictions")
	}
	if q.Model == nil && q.Effort == nil {
		return nil
	}
	original := s.Summary
	selected := original
	if q.NewSession && q.Action == "configure" {
		q.Provider = cmp.Or(q.Target, q.Provider)
		selected.Driver = q.Provider
		selected.Instance = cmp.Or(q.Instance, q.Provider)
		selected.Model, selected.Effort = "", ""
	}
	next, err := q.settings(selected)
	if err != nil {
		return err
	}
	if _, err = m.authorize(next, q.History || q.ResumeUntil > 0 || q.Expires > 0); err != nil {
		return err
	}
	if next.Model == "" || next.Model == original.Model && next.Effort == original.Effort && next.Driver == original.Driver && next.Instance == original.Instance {
		return nil
	}
	if err = s.checkDirectory(); err != nil {
		return err
	}
	m.Unlock()
	err = checkExplicitModel(q.Provider, original.Cwd, next.Model, next.Effort)
	m.Lock()
	if err != nil {
		return err
	}
	if m.closed || m.threads[original.ID] != s || s.changing || !q.Scope.matches(s) || s.Cwd != original.Cwd || s.Driver != original.Driver || s.Project != original.Project || s.Instance != original.Instance || s.Plan != original.Plan || s.Model != original.Model || s.Effort != original.Effort || s.Run != original.Run || s.Result != original.Result || s.Deleted || s.Archived != original.Archived || s.Transferred || s.WakeEpoch != original.WakeEpoch || q.After != 0 && q.After != m.revision {
		return errors.New("thread changed during model discovery")
	}
	if err = s.checkDirectory(); err != nil {
		return err
	}
	_, err = m.authorize(next, q.History || q.ResumeUntil > 0 || q.Expires > 0)
	return err
}
