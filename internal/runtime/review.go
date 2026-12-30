package runtime

import (
	"errors"
	"path/filepath"

	"github.com/ttak0422/mimori/v2/internal/orchestration"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// The manager lock protects the projection and the transient report. The
// coordinator owns admission and delivery, not the provider or the editor.
type review struct {
	orchestration.Review
	report               string
	batch                []*review
	request, fingerprint [32]byte
	suppressed           bool
}

func (m *manager) stateRoot() string {
	// The daemon index is <canonical state root>/<provider>/threads.json.
	return filepath.Dir(filepath.Dir(m.file))
}

func (m *manager) coordinator() *orchestration.Coordinator {
	if m.ledger == nil {
		m.ledger = orchestration.New(m.stateRoot())
	}
	return m.ledger
}

func (m *manager) reviewError(err error) {
	m.reviewWarning = "Review state unavailable. " + err.Error()
}

func (m *manager) changeReview(v *review, c orchestration.Change) error {
	c.Review = v.Review
	updated, err := m.coordinator().Apply(c)
	if err != nil {
		v.suppressed = true
		if v.Delivery == orchestration.Ready || v.Delivery == orchestration.Resuming {
			v.Delivery = orchestration.Unconfirmed
			v.report = ""
		}
		m.reviewError(err)
		return err
	}
	v.Review = updated
	m.signal()
	if updated.Delivery != orchestration.Ready && updated.Delivery != orchestration.Resuming && updated.Delivery != orchestration.Collected {
		v.report = ""
	}
	return nil
}

func (s *session) driver(provider string) string {
	if s != nil && s.Driver != "" {
		return s.Driver
	}
	return provider
}

func (r *run) driver() string { return r.s.driver(r.provider) }

func (v *review) session(parent *session) *session {
	s := &session{Summary: Summary{ID: v.Child.Thread, Cwd: parent.Cwd, ParentID: parent.ID, TaskID: v.ID,
		Title: v.Title, Model: v.Model, Effort: v.Effort, Plan: v.Plan, Driver: v.Target, Role: v.Role,
		Isolation: v.Isolation, Base: v.Base, Depth: parent.Depth + 1, Project: parent.Project, Registration: parent.Registration, TrackChanges: parent.TrackChanges, Repository: parent.Repository, Checkout: parent.Checkout, Branch: parent.Branch, Directory: parent.Directory},
		cwdID: v.Owner.Project, review: v}
	if v.Instance != "" {
		s.Instance = v.Instance
	} else if v.Target == parent.Driver || v.Target == "" {
		s.Instance = parent.Instance
	}
	if v.Workspace != "" {
		s.Cwd = v.Workspace
		s.WorkspaceID = v.ID
		s.Directory = v.DirectoryID
		s.Branch = ""
		s.Checkout = v.Workspace
		s.cwdID = v.DirectoryID
	}
	if v.Role == "" || v.Role == "review" {
		s.ReviewID = v.ID
		if s.Title == "" {
			s.Title = "Read-only review"
		}
	} else {
		s.Reviews = parent.Reviews
		if s.Title == "" {
			s.Title = "Delegated " + v.Role
		}
	}
	return s
}

// Purging a conversation severs its native provider identity. Keep only
// the closed receipt IDs so the next load can distinguish an intentional
// reset from a stale or mismatched live parent. Never resume those tasks.
func (s *session) retired(v orchestration.Review) bool {
	return s.retiredTasks[v.ID] && !v.Active() && v.Delivery != orchestration.Ready && v.Delivery != orchestration.Resuming
}

func (s *session) retireTasks() error {
	tasks := make(map[string]bool, len(s.children)+1)
	if v := s.review; v != nil {
		if v.Active() || v.Delivery == orchestration.Ready || v.Delivery == orchestration.Resuming {
			return errors.New("wait for the delegate result to be collected or stopped")
		}
		tasks[v.ID] = true
	}
	for _, v := range s.children {
		tasks[v.ID] = true
	}
	s.retiredTasks = tasks
	s.family = turn.Key{}
	return nil
}

// A cold list projects interrupted work without starting a writer. Only a
// daemon holding this provider's exclusive lock can commit reconciliation.
func (m *manager) restoreReviews(owned bool) {
	if m.provider != "codex" && m.provider != "claude-code" {
		return
	}
	items, err := orchestration.List(m.stateRoot(), m.provider)
	if err != nil {
		m.reviewError(err)
		return
	}
	latest := map[string]string{}
	for _, stored := range items {
		latest[stored.Child.Thread] = stored.ID
	}
	for _, stored := range items {
		s := m.threads[stored.Owner.Parent.Thread]
		if s == nil || (s.Native != stored.Owner.Native && !s.retired(stored)) || s.cwdID != stored.Owner.Project || s.ParentID != "" && s.TaskID == "" {
			m.reviewError(errors.New("review parent identity mismatch"))
			continue
		}
		v := &review{Review: stored}
		if latest[v.Child.Thread] != v.ID {
			if v.Active() {
				m.reviewError(errors.New("overlapping child sessions"))
				continue
			}
			s.children = append(s.children, v)
			continue
		}
		child := m.threads[v.Child.Thread]
		expect := v.session(s)
		if child != nil && child.TaskID == v.Previous && v.Previous != "" && v.State == orchestration.Accepted {
			child.TaskID = v.ID
		}
		if child != nil && (child.ReviewID != expect.ReviewID || child.TaskID != "" && child.TaskID != v.ID || child.ParentID != s.ID ||
			child.cwdID != expect.cwdID || child.Native != "" && child.Native != v.Native && !child.retired(stored)) {
			m.reviewError(errors.New("review child identity mismatch"))
			continue
		}
		if lost := stored.Lost(); lost != stored {
			if !owned || m.changeReview(v, orchestration.Change{Action: orchestration.Recover}) != nil {
				v.Review = lost
			}
		}
		if child == nil {
			// The process may have died after admission but before writing
			// threads.json. Make the receipt visible without replaying it.
			child = v.session(s)
			child.Result, child.Unread = v.Child.Turn, true
			child.Updated = s.Updated
			m.threads[child.ID] = child
		}
		s.children = append(s.children, v)
		if !s.retired(stored) {
			s.family = v.Owner.Parent
		}
		child.TaskID, child.review, child.Depth = v.ID, v, expect.Depth
		// The user may have continued in this thread after the delegated
		// result closed. Do not replace a newer local status on restart.
		if child.retired(stored) || child.Result != "" && v.FinalRun != "" && child.Result != v.FinalRun {
			continue
		}
		switch v.State {
		case orchestration.Completed:
			child.Status = turn.Completed
		case orchestration.Failed:
			child.Status = turn.Failed
		case orchestration.Cancelled, orchestration.Interrupted:
			child.Status = turn.Interrupted
		default:
			child.Status = turn.Disconnected
		}
	}
}

func (s *session) projectReview(row *Summary) {
	if v := s.review; v != nil {
		row.ReviewState, row.ReviewDelivery = string(v.State), string(v.Delivery)
	}
	var selected *review
	for _, v := range s.children {
		if selected == nil || v.State == orchestration.Waiting || selected.State != orchestration.Waiting && (v.Active() || !selected.Active()) {
			selected = v
		}
	}
	if selected != nil {
		row.ReviewChild = selected.Child.Thread
		if s.review == nil {
			row.ReviewState, row.ReviewDelivery = string(selected.State), string(selected.Delivery)
		}
	}
}

func (m *manager) descendants(s *session, row *Summary) {
	for _, v := range s.children {
		if v.Active() {
			row.ActiveChildren++
		}
		if v.State == orchestration.Unknown || v.Delivery == orchestration.Unconfirmed {
			row.UnknownChildren++
		}
		if v.Delivery == orchestration.Ready || v.Delivery == orchestration.Resuming {
			row.UnreadReports++
		}
		if child := m.threads[v.Child.Thread]; child != nil && child.review == v && child.Depth > s.Depth {
			if child.active != nil {
				row.PendingChildren += len(child.active.pending)
			}
			m.descendants(child, row)
		}
	}
}

func (s *session) awaitingReview() bool {
	for _, v := range s.children {
		if v.Active() || v.Delivery == orchestration.Ready || v.Delivery == orchestration.Resuming {
			return true
		}
	}
	return false
}

func (r *run) mayReview() bool {
	return r.s.ExternalGrant == "" && r.s.Reviews && (r.s.ParentID == "" || r.s.TaskID != "") && r.s.ReviewID == "" && r.delivery == nil && r.s.Depth < maxDepth &&
		(r.driver() == "codex" || r.driver() == "claude-code")
}

// Called by a live provider tool, never by an editor-supplied parent ID.
func (r *run) startReview(token, task string) (*review, error) {
	return r.delegate(token, task, assignment{Role: "review"})
}

func (r *run) attachReviewer(native string) error {
	v := r.s.review
	if v == nil || r.key != v.Child || r.ctx.Err() != nil || r.s.active != r {
		return turn.ErrIdentity
	}
	return r.changeReview(v, orchestration.Change{Action: orchestration.Attach, Native: native})
}

func (r *run) reviewWaiting() {
	v := r.s.review
	if v == nil || !v.Active() || v.State == orchestration.Stopping {
		return
	}
	waiting := r.state.Snapshot().Status == turn.Waiting
	if v.State == orchestration.Running && waiting {
		r.changeReview(v, orchestration.Change{Action: orchestration.Wait})
	} else if v.State == orchestration.Waiting && !waiting {
		r.changeReview(v, orchestration.Change{Action: orchestration.Continue})
	}
}

// A stop must still reach the local provider during a storage outage. Every
// attempt to stop also disarms the automatic parent continuation.
func (r *run) stop() error {
	if err := r.state.Stop(r.key); err != nil {
		return err
	}
	r.s.WakeEpoch++
	r.s.Status, r.s.Activity = turn.Stopping, "Stopping"
	clear(r.pending)
	r.signal()
	r.cancel()
	if v := r.s.review; v != nil && v.Active() && v.State != orchestration.Stopping {
		v.suppressed = true
		r.changeReview(v, orchestration.Change{Action: orchestration.Stop})
	}
	r.stopChildren(r.s)
	r.stopFamilyJobs(r.s)
	return nil
}

func (r *run) confirmReview() {
	if r.delivery == nil {
		return
	}
	r.Lock()
	defer r.Unlock()
	v := r.delivery
	if v.Delivery == orchestration.Resuming && r.key == v.Resume && r.s.active == r {
		r.group(orchestration.Confirm, r.batch)
	}
}
