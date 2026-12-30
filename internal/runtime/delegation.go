package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/orchestration"
	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/turn"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

const maxDepth = 4

// The manager owns a profile's receipts. A different target selects an
// adapter, never a different state root or credentials supplied by a model.
type assignment struct {
	ReviewTasks                                                []string
	Role, Target, Title, Isolation, Access, Previous, Instance string
	Model, Effort                                              *string
	Plan                                                       *bool
}

func strictJSON(text string, value any) error {
	d := json.NewDecoder(strings.NewReader(text))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}

func (r *run) delegate(token, task string, a assignment) (*review, error) {
	if err := (Request{Prompt: task}).checkPrompt(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) == "" || len(token) > 128 {
		return nil, errors.New("expected a request ID of 1–128 bytes")
	}
	s := r.s
	var prev *review
	if a.Previous != "" {
		for _, old := range s.children {
			if old.ID == a.Previous {
				prev = old
				break
			}
		}
		if prev == nil || s.retiredTasks[prev.ID] || prev.Owner.Native != s.Native || prev.Owner.Project != s.cwdID || prev.State != orchestration.Completed || prev.Role == "review" || prev.Role == "" {
			return nil, errors.New("follow-up requires a completed, resumable delegate")
		}
		if a.Role != "" && a.Role != prev.Role || a.Target != "" && a.Target != prev.Target || a.Isolation != "" && a.Isolation != prev.Isolation || a.Instance != "" && a.Instance != prev.Instance || a.Access != "" && a.Access != prev.Access {
			return nil, errors.New("follow-up cannot change task identity")
		}
		a.Role, a.Target, a.Isolation = prev.Role, prev.Target, prev.Isolation
		a.Instance, a.Access = prev.Instance, prev.Access
		if a.Model == nil {
			a.Model = &prev.Model
		}
		if a.Effort == nil {
			a.Effort = &prev.Effort
		}
		if a.Plan == nil {
			a.Plan = &prev.Plan
		}
	}
	if a.Role == "" {
		a.Role = "general"
	}
	if !slices.Contains([]string{"review", "implementation", "research", "design", "test", "general"}, a.Role) {
		return nil, errors.New("unsupported role")
	}
	if a.Title != "" {
		title, err := (Request{Op: "rename", Title: &a.Title}).requestedTitle()
		if err != nil {
			return nil, err
		}
		a.Title = title
	}
	reg, err := project.Read(r.stateRoot())
	if err != nil {
		return nil, err
	}
	if a.Instance != "" {
		inst, err := reg.Instance(a.Instance)
		if err != nil || inst.Disabled || a.Target != "" && inst.Provider != a.Target {
			return nil, errors.New("provider instance unavailable or mismatched")
		}
		a.Target = inst.Provider
	}
	if a.Target == "" {
		a.Target = r.driver()
	}
	if a.Target != "codex" && a.Target != "claude-code" {
		return nil, errors.New("unsupported delegation provider")
	}
	if a.Access != "" && a.Access != "inherit" && a.Access != "approval-required" && !(a.Access == "read-only" && a.Role == "review") {
		return nil, errors.New("unsupported access or privilege escalation")
	}
	if s.Plan && a.Plan != nil && !*a.Plan {
		return nil, errors.New("cannot leave the parent's plan mode")
	}
	if a.Isolation == "" {
		a.Isolation = "shared"
	}
	if a.Isolation != "shared" && a.Isolation != "worktree" {
		return nil, errors.New("unsupported isolation")
	}

	explicit := a.Model != nil || a.Effort != nil
	// Only settings compatible with the target are inherited. Explicit
	// empty values clear inherited overrides for a fresh native session.
	plan := s.Plan
	if a.Plan != nil {
		plan = *a.Plan
	}
	if a.Instance == "" && a.Target == r.driver() {
		a.Instance = s.Instance
	}
	if a.Instance == "" {
		a.Instance = a.Target
	}
	if a.Target == r.driver() && (a.Instance == s.Instance || s.Instance == "" && a.Instance == a.Target) {
		if a.Model == nil {
			a.Model = &s.Model
		}
		if a.Effort == nil && *a.Model == s.Model {
			a.Effort = &s.Effort
		}
	}
	settings, err := (Request{Provider: a.Target, Model: a.Model, Effort: a.Effort, Plan: &plan}).settings(Summary{})
	if err != nil {
		return nil, err
	}
	if err = reg.Check(s.Project, a.Instance, a.Target, settings.Model, ""); err != nil {
		return nil, err
	}
	owner := orchestration.Owner{Provider: r.provider, Project: s.cwdID, Native: s.Native, Parent: r.key}
	proposal, err := orchestration.NewReview(owner, token, task, settings.Model, settings.Effort, settings.Plan)
	if err != nil {
		return nil, err
	}
	targets, err := r.reviewTargets(a)
	if err != nil {
		return nil, err
	}
	proposal = proposal.WithAssignment(orchestration.Assignment{Instance: a.Instance, Access: a.Access, Targets: targets, Previous: a.Previous, Role: a.Role, Title: a.Title, Target: a.Target, Isolation: a.Isolation,
		ParentModel: s.Model, ParentEffort: s.Effort, ParentPlan: s.Plan}, orchestration.MaxSiblings)
	prior := func() (*review, error) {
		for _, v := range s.children {
			if v.Owner == owner && v.request == proposal.Request {
				if v.fingerprint != proposal.Fingerprint {
					return nil, errors.New("requestId reused with different arguments")
				}
				return v, nil
			}
		}
		return nil, nil
	}
	if v, err := prior(); v != nil || err != nil {
		return v, err
	}
	if prev != nil {
		child := r.threads[prev.Child.Thread]
		if child == nil || child.retiredTasks[prev.ID] || child.review != prev || child.Result != cmp.Or(prev.FinalRun, prev.ResultRun, prev.Child.Turn) || child.Transferred || child.Deleted || child.changing || child.Project != s.Project || child.Registration != s.Registration || child.Native != prev.Native || child.active != nil || child.Archived || child.Native == "" || child.awaitingReview() || len(child.queue) > 0 || child.checkDirectory() != nil {
			return nil, errors.New("previous task is unavailable or has newer work")
		}
	} else if a.Isolation == "worktree" || (a.Role != "review" && inGit(s.Cwd)) {
		// Capture HEAD before admission. The potentially slow Git read must not
		// block answers, cancellations, or the transport's reader.
		path := s.Cwd
		r.Unlock()
		source, e := workspace.Inspect(r.ctx, path)
		r.Lock()
		if err := r.checkTool(); err != nil {
			return nil, err
		}
		if e != nil {
			return nil, e
		}
		proposal.Review.Base = source.Head
	}
	if explicit && a.Previous == "" && settings.Model != "" {
		path := s.Cwd
		r.Unlock()
		e := checkExplicitModel(a.Target, path, settings.Model, settings.Effort)
		r.Lock()
		if err = r.checkTool(); err != nil {
			return nil, err
		}
		if e != nil {
			return nil, e
		}
	}
	// A concurrent invocation may have claimed the last slot for this
	// very request while Git inspection or model discovery held no lock.
	if v, err := prior(); v != nil || err != nil {
		return v, err
	}
	if err := r.capacity(a.Target); err != nil {
		return nil, err
	}
	record, err := r.coordinator().Apply(proposal)
	if err != nil {
		return nil, err
	}
	for _, existing := range s.children {
		if existing.ID == record.ID {
			return existing, nil
		}
	}
	if record.Owner != owner || record.State != orchestration.Accepted || (prev == nil && r.threads[record.Child.Thread] != nil) {
		return nil, errors.New("already dispatched; inspect the receipt")
	}
	v := &review{Review: record, request: proposal.Request, fingerprint: proposal.Fingerprint}
	s.children = append(s.children, v)
	if err = r.changeReview(v, orchestration.Change{Action: orchestration.Start}); err != nil {
		return nil, err
	}
	child := v.session(s)
	var selected Request
	if prev != nil {
		child = r.threads[record.Child.Thread]
		child.TaskID, child.review = v.ID, v
		selected.Model, selected.Effort, selected.Plan = &settings.Model, &settings.Effort, &settings.Plan
		if err = r.changeReview(v, orchestration.Change{Action: orchestration.Attach, Native: child.Native}); err != nil {
			return nil, err
		}
	}
	selected.Provider, selected.Prompt, selected.History = a.Target, task, s.keep
	if err = r.startBound(child, selected, "", v.Child, nil); err != nil {
		child.Status, child.Result, child.Unread = turn.Failed, v.Child.Turn, true
		child.Updated = s.Updated
		r.threads[child.ID] = child
		child.append("\n[Delegation failed to start. " + err.Error() + "]\n")
		if e := r.changeReview(v, orchestration.Change{Action: orchestration.Finish, State: orchestration.Failed, Reason: "launch rejected"}); e != nil {
			return nil, e
		}
	}
	return v, nil
}

func (r *run) prepareAssignment() error {
	r.Lock()
	s := r.s
	if s.review == nil || s.Isolation != "worktree" || s.review.Workspace != "" || s.review.Child != r.key {
		r.Unlock()
		return nil
	}
	v := s.review
	id, path, base, project := v.ID, s.Cwd, s.Base, s.Project
	r.Unlock()
	src, err := workspace.Inspect(r.ctx, path)
	if err != nil {
		return err
	}
	rec, err := workspace.Prepare(r.ctx, r.stateRoot(), id, s.ID, src, base, workspace.Plan{Project: project, Selection: "delegated"})
	if err != nil {
		return err
	}
	if err = workspace.Assign(r.ctx, r.stateRoot(), id, s.ID, "assigned"); err != nil {
		return err
	}
	r.Lock()
	if r.s.active != r || r.ctx.Err() != nil || s.checkDirectory() != nil {
		r.Unlock()
		return turn.ErrIdentity
	}
	err = r.changeReview(v, orchestration.Change{Action: orchestration.Bind, Workspace: rec.Checkout.Path, DirectoryID: rec.Checkout.Identity})
	if err == nil {
		s.Cwd, s.cwdID = rec.Checkout.Path, rec.Checkout.Identity
		s.WorkspaceID, s.Repository, s.Checkout, s.Branch, s.Directory = id, rec.Checkout.Repository, rec.Checkout.Path, rec.Checkout.Branch, rec.Checkout.Identity
		err = r.save()
	}
	r.Unlock()
	if err != nil {
		return err
	}
	return workspace.Assign(r.ctx, r.stateRoot(), id, s.ID, "running")
}

func (r *run) capacity(target string) error {
	p, err := r.authorize(r.s.Summary, r.s.keep)
	if err != nil {
		return err
	}
	if p.DisableDelegation || r.s.Depth >= p.Depth {
		return errors.New("delegation depth reached")
	}
	root := r.s
	for root.TaskID != "" && root.Depth > 0 {
		parent := r.threads[root.ParentID]
		if parent == nil || parent.Depth >= root.Depth {
			return turn.ErrIdentity
		}
		root = parent
	}
	active, total := 0, 0
	var count func(*session, turn.Key)
	count = func(owner *session, key turn.Key) {
		for _, v := range owner.children {
			if v.Owner.Parent != key {
				continue
			}
			total++
			if child := r.threads[v.Child.Thread]; child != nil && child.Depth > owner.Depth {
				count(child, v.Child)
			}
		}
	}
	count(root, root.family)
	for _, s := range r.threads {
		// The caller yields its slot to the requested child at admission.
		// Otherwise a single-slot target could never run a grandchild.
		if s != r.s && s.TaskID != "" && s.driver(r.provider) == target && s.Status == turn.Running && s.active != nil && !s.awaitingReview() {
			active++
		}
	}
	if total >= p.Total {
		return errors.New("delegation budget exhausted")
	}
	if active >= p.Parallel {
		return errors.New("target concurrency limit reached")
	}
	return nil
}

// A stop may outlive the original provider turn. Follow only the exact
// borrowed authority recorded at dispatch. Revoking write access must
// never prevent a local owner from shutting down its own processes.
func (m *manager) stopTarget(parent *session, v *review) (*session, error) {
	if parent == nil || v == nil || parent.family != v.Owner.Parent || parent.ID != v.Owner.Parent.Thread || v.Owner.Provider != m.provider || v.Owner.Native != parent.Native || v.Owner.Project != parent.cwdID {
		return nil, turn.ErrIdentity
	}
	child := m.threads[v.Child.Thread]
	if child == nil || child == parent || child.ID != v.Child.Thread || child.review != v || child.ParentID != parent.ID || child.TaskID != v.ID || child.Project != parent.Project || child.Registration != parent.Registration || child.Depth != parent.Depth+1 || child.Depth > maxDepth || child.ExternalGrant != parent.ExternalGrant || child.Transferred || child.Deleted {
		return nil, turn.ErrIdentity
	}
	return child, nil
}
func (m *manager) validateStopTree(s *session) error {
	for _, v := range s.children {
		if !v.Active() && v.Delivery != orchestration.Ready {
			continue
		}
		child, err := m.stopTarget(s, v)
		if err != nil {
			return err
		}
		if v.Active() {
			if err = m.validateStopTree(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *manager) stopChildren(s *session) {
	for _, v := range s.children {
		if !v.Active() && v.Delivery != orchestration.Ready {
			continue
		}
		if _, err := m.stopTarget(s, v); err != nil {
			s.NeedInput = true
			s.PausedReason = "verify delegated ownership before stopping"
			continue
		}
		v.suppressed = true
		if v.Delivery == orchestration.Ready {
			m.changeReview(v, orchestration.Change{Action: orchestration.Hold})
			continue
		}
		m.cancelChild(s, v)
	}
}

func (m *manager) cancelChild(parent *session, v *review) error {
	child, err := m.stopTarget(parent, v)
	if err != nil || !v.Active() || m.validateStopTree(child) != nil {
		return turn.ErrIdentity
	}
	if child.active != nil {
		if child.Status == turn.Stopping {
			return nil
		}
		return child.active.stop()
	}
	if wait, _ := child.waitingBackground(""); child.awaitingReview() || wait {
		v.suppressed = true
		if err := m.changeReview(v, orchestration.Change{Action: orchestration.Stop}); err != nil {
			return err
		}
		child.WakeEpoch++
		child.Status = turn.Interrupted
		m.stopChildren(child)
		m.stopFamilyJobs(child)
		m.settle(child)
		return nil
	}
	return turn.ErrIdentity
}

// Each admission is separate. The Ready -> Resuming claim and the receipt
// acknowledgement cover one immutable set and one continuation identity.
func (m *manager) group(action orchestration.Action, items []*review) bool {
	rows := make([]orchestration.Review, len(items))
	for i, v := range items {
		rows[i] = v.Review
	}
	next, err := m.coordinator().ApplyGroup(action, rows)
	if err != nil {
		for _, v := range items {
			v.suppressed = true
			v.Delivery = orchestration.Unconfirmed
			v.report = ""
		}
		m.reviewError(err)
		return false
	}
	for i, v := range items {
		v.Review = next[i]
		if action != orchestration.Resume {
			v.report = ""
			v.batch = nil
		}
	}
	return true
}

func (r *run) deliveryReports() any {
	if len(r.batch) == 1 {
		return r.delivery.result(true)
	}
	all := make([]fields, 0, len(r.batch))
	for _, v := range r.batch {
		all = append(all, v.result(true))
	}
	return all
}

func (r *run) finishReview(paused bool) bool {
	s := r.s
	if r.delivery != nil && r.delivery.Delivery == orchestration.Resuming {
		r.group(orchestration.Recover, r.batch)
		paused = true
	}
	if paused {
		for _, v := range s.children {
			if v.Owner.Parent == s.family {
				v.suppressed = true
			}
		}
	}
	if strings.TrimSpace(r.report) != "" && len(r.report) <= maxReviewResult {
		s.report, s.reportRun = r.report, r.key.Turn
	}
	if wait, _ := s.waitingBackground(""); wait {
		return true
	}
	if s.review == nil && len(s.children) == 0 {
		return false
	}
	return r.settle(s)
}

// A finished provider turn is not necessarily the task result. A child may
// owe a report after receiving a grandchild's result or a human response.
func (m *manager) settle(s *session) bool {
	if wait, _ := s.waitingBackground(""); wait {
		return true
	}
	if s.active != nil {
		return true
	}
	var ready []*review
	for _, v := range s.children {
		if v.Delivery != orchestration.Ready {
			continue
		}
		if v.suppressed || m.closed || m.warning != "" || m.reviewWarning != "" || s.family != v.Owner.Parent || s.Archived || s.Native != v.Owner.Native ||
			s.Status != turn.Completed || s.cwdID != v.Owner.Project || s.checkDirectory() != nil || !s.Reviews ||
			s.Model != v.ParentModel || s.Effort != v.ParentEffort || s.Plan != v.ParentPlan {
			m.changeReview(v, orchestration.Change{Action: orchestration.Hold})
			continue
		}
		ready = append(ready, v)
	}
	if len(ready) > 0 {
		if !m.group(orchestration.Resume, ready) {
			return true
		}
		first := ready[0]
		first.batch = ready
		q := Request{Provider: s.driver(m.provider), Prompt: continueReview, History: s.keep}
		if err := m.startBound(s, q, "", first.Resume, first); err != nil {
			s.append(fmt.Sprintf("\n[Reports not delivered: %v]\n", err))
			m.group(orchestration.Recover, ready)
		}
		return true
	}
	if s.awaitingReview() {
		return true
	}
	v := s.review
	if v == nil || !v.Active() {
		return false
	}
	state := orchestration.Interrupted
	switch s.Status {
	case turn.Completed:
		state = orchestration.Completed
		v.report = s.report
		if v.report == "" {
			state = orchestration.Failed
		}
	case turn.Failed:
		state = orchestration.Failed
	case turn.Disconnected:
		state = orchestration.Unknown
	case turn.Interrupted:
		if v.State == orchestration.Stopping {
			state = orchestration.Cancelled
		}
	}
	result, head := s.Result, ""
	if state == orchestration.Completed && s.reportRun != "" {
		result = s.reportRun
	}
	if rec := s.record(s.Result); rec != nil && rec.Task == v.ID {
		head = rec.Head
	}
	reason := ""
	switch state {
	case orchestration.Cancelled:
		reason = "cancelled by owner"
	case orchestration.Interrupted:
		reason = "interrupted before completion"
	case orchestration.Failed:
		reason = "provider or task failed"
		if s.Status == turn.Completed {
			reason = "no usable final report"
		}
	case orchestration.Unknown:
		reason = "provider connection interrupted. Check before retrying"
	}
	if s.PausedReason == "delegated token budget reached" || s.PausedReason == "delegated run timed out" {
		reason = s.PausedReason
	}
	if m.changeReview(v, orchestration.Change{Action: orchestration.Finish, State: state, ActualModel: s.ActualModel, ResultRun: result, FinalRun: s.Result, Reason: reason, Head: head}) != nil {
		v.Review = v.Lost()
		return true
	}
	if parent := m.threads[v.Owner.Parent.Thread]; parent != nil && parent.active == nil {
		if !m.settle(parent) && len(parent.queue) > 0 && parent.Status == turn.Completed && !v.suppressed && !m.closed {
			if err := m.startNext(parent); err != nil {
				parent.append("\n[Queue paused: " + err.Error() + "]\n")
			}
		}
	}
	return true
}

func (r *run) waitChild(ctx context.Context, task string, timeout time.Duration) (fields, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		r.Lock()
		if err := r.checkTool(); err != nil {
			r.Unlock()
			return nil, err
		}
		v := r.ownedChild(task)
		if v == nil {
			r.Unlock()
			return nil, turn.ErrIdentity
		}
		result := r.childStatus(v)
		done := !v.Active() || v.State == orchestration.Waiting
		signal := r.changed()
		r.Unlock()
		if done {
			return result, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			result["timeout"] = true
			return result, nil
		case <-signal:
		}
	}
}

func (r *run) ownedChild(id string) *review {
	if !r.mayReview() {
		return nil
	}
	for _, v := range r.s.children {
		if v.ID == id && v.Owner.Parent == r.key && v.Owner.Native == r.s.Native && v.Owner.Provider == r.provider && v.Owner.Project == r.s.cwdID {
			return v
		}
	}
	return nil
}

func (r *run) childStatus(v *review) fields {
	out := v.result(false)
	if child := r.threads[v.Child.Thread]; child != nil && child.review == v && child.active != nil {
		var questions, approvals int
		for _, p := range child.active.pending {
			if len(p.Questions) > 0 {
				questions++
			} else {
				approvals++
			}
		}
		out["questions"], out["approvals"] = questions, approvals
	}
	return out
}

func (r *run) childInput(v *review, name string, args map[string]string) (fields, error) {
	child := r.threads[v.Child.Thread]
	if child == nil || child.review != v || child.active == nil || !v.Active() {
		return nil, turn.ErrIdentity
	}
	if _, err := r.authorize(child.Summary, child.keep); err != nil {
		return nil, err
	}
	if err := child.checkDirectory(); err != nil {
		return nil, err
	}
	out := r.childStatus(v)
	pending := []Approval{}
	for _, id := range child.active.state.Snapshot().Pending {
		p := child.active.pending[id]
		if !p.PublicQuestion() {
			continue
		}
		if name == "mimori_task_answer" && args["decision"] == id {
			var a map[string][]string
			if err := strictJSON(args["answers"], &a); err != nil {
				return nil, errors.New("expected a question-to-answers object")
			}
			if err := child.active.resolve(Request{Op: "answer", Decision: id, Answers: a}); err != nil {
				return nil, err
			}
			child.Status = child.active.state.Snapshot().Status
			return r.childStatus(v), nil
		}
		pending = append(pending, p.Approval)
	}
	if name == "mimori_task_answer" {
		return nil, turn.ErrRequest
	}
	out["pending"] = pending
	return out, nil
}
