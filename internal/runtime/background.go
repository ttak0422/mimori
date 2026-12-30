package runtime

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ttak0422/mimori/v2/internal/job"
	"github.com/ttak0422/mimori/v2/internal/turn"

	"github.com/ttak0422/mimori/v2/internal/workspace"
)

type Background struct {
	ID, Run, Connection, Kind, Title, State              string
	Native, NativeRun, ParentTool, Model, Reason, Report string `json:",omitempty"`
	Started, Updated                                     int64
	Wait, Partial, Saved                                 bool `json:",omitempty"`
}
type tracked struct {
	Background
	stop func() error
}

func (b Background) ended() bool {
	return slices.Contains([]string{"completed", "stopped", "failed"}, b.State)
}
func (s *session) waitingBackground(run string) (bool, bool) {
	pending, input := false, false
	for _, b := range s.background {
		if run != "" && b.Run != run || !b.Wait || b.ended() {
			continue
		}
		pending = true
		input = input || b.State == "input" || b.State == "unknown"
	}
	return pending, input
}
func (s *session) backgroundRows(saved bool) []Background {
	var rows []Background
	for _, b := range s.background {
		v := b.Background
		if !saved || !b.Saved {
			v.Report = ""
		}
		rows = append(rows, v)
	}
	slices.SortFunc(rows, func(a, b Background) int {
		if a.Updated == b.Updated {
			return strings.Compare(a.ID, b.ID)
		}
		return cmp.Compare(b.Updated, a.Updated)
	})
	return rows
}

func (m *manager) backgroundChanged(s *session) {
	m.signal()
	m.checkpoint()
	if s.active == nil && !m.closed {
		if pending, _ := s.waitingBackground(""); !pending {
			if !m.settle(s) && len(s.queue) > 0 && s.Status == turn.Completed && !s.NeedInput && m.warning == "" {
				if e := m.startNext(s); e != nil {
					s.PausedReason = "queue paused: " + e.Error()
				}
			}
		}
	}
}
func (m *manager) cancelBackground(s *session, b *tracked) error {
	if b.State == "stopping" {
		return nil
	}
	if b.ended() || b.stop == nil {
		return errors.New("no live handle for this job, inspect before retrying")
	}
	b.State = "stopping"
	b.Updated = time.Now().UnixMilli()
	stop := b.stop
	m.turns.Go(func() {
		if e := stop(); e != nil {
			m.Lock()
			defer m.Unlock()
			if b.State == "stopping" {
				b.State = "unknown"
				b.Reason = "stop not confirmed"
				m.backgroundChanged(s)
			}
		}
	})
	return nil
}
func (m *manager) stopFamilyJobs(s *session) {
	run := cmp.Or(s.family.Turn, s.Run)
	if run != "" {
		m.stopJobs(s, run)
	}
}
func (m *manager) stopJobs(s *session, run string) {
	for _, b := range s.background {
		if run != "" && b.Run != run && b.Run != s.Run {
			rec := s.record(b.Run)
			if rec == nil || rec.Family != run {
				continue
			}
		}
		if !b.ended() {
			if err := m.cancelBackground(s, b); err != nil {
				b.State = "unknown"
				b.Reason = "stop needs confirmation"
			}
		}
	}
}
func (m *manager) backgroundControl(s *session, q Request) Response {
	res := m.view(s)
	if q.Action == "background-list" {
		for _, b := range s.backgroundRows(false) {
			if q.Run == "" || b.Run == q.Run {
				res.Jobs = append(res.Jobs, b)
			}
		}
		return res
	}
	b := s.background[q.Decision]
	if q.Action == "background-read" {
		if b == nil || q.Run != "" && b.Run != q.Run {
			return Response{Error: "unknown job"}
		}
		res.Jobs = []Background{b.Background}
		return res
	}
	if s.Transferred || s.Deleted || s.changing || s.Archived || s.ReviewID != "" {
		return Response{Error: "background job unavailable"}
	}
	if q.Action == "background-start" {
		return m.startJob(s, q)
	}
	if b == nil || q.Run == "" || b.Run != q.Run {
		return Response{Error: "job or run changed"}
	}
	switch q.Action {
	case "background-stop":
		if err := m.cancelBackground(s, b); err != nil {
			return Response{Error: err.Error()}
		}
	case "background-update":
		if q.Value == nil && q.Mode == "" {
			return Response{Error: "choose wait, release or an input state"}
		}
		if q.Mode != "" && q.Mode != "input" && q.Mode != "running" || b.ended() || q.Mode != "" && (b.State == "unknown" || b.State == "stopping") {
			return Response{Error: "invalid job state"}
		}
		if q.Value != nil {
			b.Wait = *q.Value
		}
		if q.Mode != "" {
			b.State = q.Mode
		}
	default:
		return Response{Error: "unknown job action"}
	}
	m.backgroundChanged(s)
	res.Jobs = []Background{b.Background}
	return res
}

func (m *manager) startJob(s *session, q Request) Response {
	if s.Plan || s.TaskID != "" || len(q.Command) == 0 || q.Token == "" || q.Run == "" || q.Run != cmp.Or(s.Run, s.Result) || len(s.background) > 512 || q.Mode != "shell" && q.Mode != "monitor" {
		return Response{Error: "select the current writable run with a fresh token, command and shell or monitor mode"}
	}
	if _, e := m.authorize(s.Summary, q.History); e != nil {
		return Response{Error: e.Error()}
	}
	if err := s.checkDirectory(); err != nil {
		return Response{Error: err.Error()}
	}
	if q.Until <= time.Now().UnixMilli() || q.Until > time.Now().Add(24*time.Hour).UnixMilli() {
		return Response{Error: "a deadline within 24 hours is required"}
	}
	title := q.Mode
	if q.Title != nil {
		name, err := (Request{Op: "rename", Title: q.Title}).requestedTitle()
		if err != nil {
			return Response{Error: err.Error()}
		}
		title = name
	}
	count := 0
	for _, b := range s.background {
		if !b.ended() {
			count++
		}
	}
	if count >= 16 {
		return Response{Error: "background limit reached"}
	}
	now := time.Now().UnixMilli()
	ctx, cancel := context.WithDeadline(context.Background(), time.UnixMilli(q.Until))
	b := &tracked{Background: Background{ID: uid(), Run: q.Run, Kind: q.Mode, Title: title, State: "starting", Started: now, Updated: now, Wait: q.Value != nil && *q.Value, Saved: q.History}, stop: func() error { cancel(); return nil }}
	if s.background == nil {
		s.background = map[string]*tracked{}
	}
	s.background[b.ID] = b
	s.receipts = append(s.receipts, Receipt{Key: digest(q.Token), Fingerprint: q.fingerprint, Run: q.Run, Item: b.ID, Route: q.Mode})
	if err := m.save(); err != nil {
		cancel()
		delete(s.background, b.ID)
		s.receipts = s.receipts[:len(s.receipts)-1]
		return Response{Error: err.Error()}
	}
	path, identity, root := s.Cwd, cmp.Or(s.Directory, s.cwdID), m.stateRoot()
	m.turns.Go(func() {
		defer cancel()
		var result job.Result
		guard, err := workspace.Lease(root, identity, false)
		if err == nil {
			defer guard.Close()
			result, err = job.Run(ctx, path, q.Command, func() {
				m.Lock()
				defer m.Unlock()
				if b.State == "starting" {
					b.State = "running"
					b.Updated = time.Now().UnixMilli()
					m.checkpoint()
				}
			})
		}
		m.Lock()
		defer m.Unlock()
		switch {
		case result.Unconfirmed:
			b.State, b.Reason = "unknown", "could not confirm all processes stopped"
		case result.Stopped || ctx.Err() != nil:
			b.State = "stopped"
		case err != nil:
			b.State, b.Reason = "failed", err.Error()
		default:
			b.State = "completed"
		}
		b.stop = nil
		b.Report, b.Partial, b.Updated = result.Text, result.Truncated, time.Now().UnixMilli()
		m.backgroundChanged(s)
	})
	res := m.view(s)
	res.Jobs = []Background{b.Background}
	res.Route, res.RequestID = q.Mode, b.ID
	return res
}

// Native IDs are unique only inside a parent session and provider. A
// task-start acknowledgement is not evidence of completion.
type nativeEvent struct {
	Kind, Native, NativeRun, Tool, Title, State, Model, Report string
	Wait                                                       bool
}

func validChildID(v string) bool {
	return len(v) > 0 && len(v) <= 512 && strings.IndexFunc(v, unicode.IsControl) < 0
}
func (r *run) nativeEvent(e nativeEvent, stop func() error) {
	if !validChildID(e.Native) && !validChildID(e.Tool) {
		return
	}
	r.Lock()
	defer r.Unlock()
	s := r.s
	if r.closed || s.Deleted || s.Transferred {
		return
	}
	if s.background == nil {
		s.background = map[string]*tracked{}
	}
	var b *tracked
	for _, old := range s.background {
		if old.Kind != e.Kind {
			continue
		}
		if e.Native != "" && old.Native != "" {
			if e.Native == old.Native {
				b = old
				break
			}
		} else if old.Connection == r.key.Connection && e.Tool != "" && e.Tool == old.ParentTool {
			b = old
			break
		}
	}
	if b == nil {
		if r.s.active != r || len(s.background) >= 512 {
			return
		}
		b = &tracked{Background: Background{ID: uid(), Run: r.key.Turn, Connection: r.key.Connection, Kind: e.Kind, State: "running", Title: e.Kind, Wait: e.Wait, Started: time.Now().UnixMilli(), Saved: s.keep}}
		s.background[b.ID] = b
	} else if b.ended() || b.Connection != r.key.Connection && s.active != r {
		return
	}
	if b.Connection != r.key.Connection {
		// A new confirmed binding can adopt a live child after reconnect.
		if b.State != "unknown" || e.Native == "" || e.Native != b.Native {
			return
		}
		b.Connection = r.key.Connection
	}
	if b.NativeRun != "" && e.NativeRun != "" && b.NativeRun != e.NativeRun {
		return
	}
	if e.Native != "" {
		b.Native = e.Native
	}
	if e.NativeRun != "" {
		b.NativeRun = e.NativeRun
	}
	if e.Tool != "" {
		b.ParentTool = e.Tool
	}
	if e.Model != "" && validModel(e.Model) {
		b.Model = e.Model
	}
	if e.Title != "" {
		b.Title, _, _ = page(strings.Map(func(v rune) rune {
			if unicode.IsControl(v) {
				return ' '
			}
			return v
		}, e.Title), 0, 120)
	}
	if e.Report != "" {
		b.Report, _, b.Partial = page(e.Report, 0, 64<<10)
	}
	if e.State != "" && (b.State != "stopping" || slices.Contains([]string{"stopped", "completed", "failed", "unknown"}, e.State)) {
		b.State = e.State
	}
	if stop != nil {
		b.stop = stop
	}
	if b.ended() {
		b.stop = nil
	}
	b.Updated = time.Now().UnixMilli()
	r.backgroundChanged(s)
}

func (r *run) loseJobs(kind string) {
	r.Lock()
	defer r.Unlock()
	for _, b := range r.s.background {
		if b.Connection == r.key.Connection && b.Kind == kind && !b.ended() {
			b.State, b.Reason, b.stop = "unknown", "connection closed before a terminal event", nil
			r.signal()
		}
	}
}

func (s *session) blockedBackground(run string) (string, bool) {
	for _, b := range s.background {
		if b.Wait && (run == "" || b.Run == run) && !b.ended() && (b.State == "unknown" || b.State == "input") {
			return b.ID, true
		}
	}
	return "", false
}
