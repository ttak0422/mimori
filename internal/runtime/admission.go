package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Only a still-accepted record can be automatically replayed. Once the
// dispatch marker is durable, a provider might already have the message.
type Unsent struct {
	Run, Prompt string
	Saved       bool
	Until       int64
}

func (m *manager) recoverAccepted() {
	m.Lock()
	defer m.Unlock()
	if m.closed {
		return
	}
	now := time.Now().UnixMilli()
	changed := false
	for _, s := range m.threads {
		p := s.outbox
		if p == nil {
			continue
		}
		e := s.record(p.Run)
		changed = true
		if p.Until <= now || s.Result != p.Run || e == nil || e.Phase != "accepted" || s.active != nil || s.TaskID != "" || s.Archived || s.Transferred || s.Deleted || s.ReviewID != "" || s.awaitingReview() || s.checkDirectory() != nil || strings.TrimSpace(p.Prompt) == "" || s.output != nil && s.output.Submitted == "" && len(s.output.Schema) == 0 {
			s.outbox = nil
			s.NeedInput = true
			s.PausedReason = "unsent request unavailable, check the target and enter it again"
			continue
		}
		if policy, err := m.authorize(s.Summary, p.Saved); err != nil || policy.DisableHistory {
			s.outbox = nil
			s.NeedInput = true
			s.PausedReason = "unsent request blocked by current policy"
			continue
		}
		k := turn.Key{Connection: uid(), Thread: s.ID, Turn: p.Run}
		state, err := turn.Start(k)
		if err != nil {
			continue
		}
		e.Connection, e.Attempt, e.Status, e.Ended = k.Connection, uid(), turn.Running, 0
		e.Input = p.Prompt
		s.Run, s.Started, s.Status, s.family = k.Turn, now, turn.Running, k
		s.Result, s.PausedReason, s.NeedInput, s.Unread = "", "", false, false
		s.keep = p.Saved
		ctx, cancel := context.WithCancel(context.Background())
		r := &run{force: make(chan struct{}), manager: m, s: s, key: k, state: state, ctx: ctx, cancel: cancel, pending: map[string]*prompt{}}
		if s.output != nil && s.output.Submitted == "" {
			r.contract, r.schema = s.output.Requested, s.output.Schema
		}
		s.active = r
		s.append("\nYou\n" + p.Prompt + "\n\n" + r.driver() + "\n")
		m.turns.Go(func() { r.execute(p.Prompt) })
	}
	if changed {
		m.checkpoint()
	}
}

// Commit the transition under the same lock used by stop, with no
// external command running under the lock. Do not replay ambiguous I/O.
func (r *run) dispatch() error {
	r.Lock()
	defer r.Unlock()
	s := r.s
	if r.closed || r.ctx.Err() != nil || s.active != r || s.Run != r.key.Turn {
		return turn.ErrIdentity
	}
	if _, err := r.authorize(s.Summary, s.keep); err != nil {
		return err
	}
	if r.contract != "" {
		if err := r.toolPermitted(outputTool.Name); err != nil {
			return err
		}
	}
	if err := s.checkDirectory(); err != nil {
		return err
	}
	e := s.record(r.key.Turn)
	if e == nil || e.Phase != "accepted" {
		return errors.New("request is no longer accepted")
	}
	if s.ExternalGrant != "" && e.Request != "" {
		if err := access.IsWithdrawn(r.ctx, r.stateRoot(), e.Request); err != nil {
			return err
		}
	}
	if e.Cause != "" && e.Cause != "remote" {
		p, err := PolicyAt(r.stateRoot())
		if err != nil || p.DisableAutomation {
			return errors.New("managed execution no longer allowed")
		}
	}
	e.Phase = "dispatching"
	s.outbox = nil
	return r.save()
}

func (m *manager) sweep(now int64) {
	changed := false
	for _, s := range m.threads {
		s.expireFigures(now)
		if s.finishOrganization() {
			changed = true
		}
		if s.ExternalGrant != "" && s.active != nil && s.Status != turn.Stopping {
			if _, err := m.authorize(s.Summary, s.keep); err != nil {
				s.PausedReason = "external authorization expired or revoked"
				_ = s.active.stop()
				changed = true
			}
		}
		if s.expireGoal(now) {
			changed = true
		}
		for id, a := range s.attachments {
			if a.Expires <= now {
				s.discard([]string{id})
			}
		}
		if s.outbox != nil && s.outbox.Until <= now {
			s.outbox = nil
			changed = true
		}
		if s.expireOutputs(now) {
			changed = true
		}
		if s.output != nil && s.output.Until > 0 && s.output.Until <= now && (len(s.output.Schema) > 0 || len(s.output.Value) > 0) {
			s.output = &Contract{Requested: s.output.Requested, Submitted: s.output.Submitted}
			if s.output.Submitted == "" {
				s.NeedInput = true
				s.PausedReason = "output request expired"
			}
			changed = true
		}
		before := len(s.queue)
		s.queue = slices.DeleteFunc(s.queue, func(v QueuedPrompt) bool {
			return v.Expires > 0 && v.Expires <= now && !(s.active != nil && s.active.steering != nil && s.active.steering.queued == v.ID)
		})
		if before != len(s.queue) {
			s.NeedInput = true
			s.PausedReason = "queued message expired, re-enter before continuing"
			changed = true
		}
	}
	if changed {
		m.checkpoint()
	}
}
