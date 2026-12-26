package runtime

import (
	"errors"
	"slices"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

const queueLimit = 8

// QueuedPrompt is held only in memory, even if the sender opts in to history.
// The history preference travels with the message until its own turn starts.
type QueuedPrompt struct {
	ID, Prompt, Model, Effort string
	Plan                      bool
	history                   bool
}

func (p QueuedPrompt) request(provider string) Request {
	q := Request{Provider: provider, Prompt: p.Prompt, History: p.history}
	if provider == "codex" || provider == "claude-code" {
		q.Model, q.Effort, q.Plan = &p.Model, &p.Effort, &p.Plan
	}
	return q
}

func (s *session) enqueue(q Request) error {
	if s.active == nil || q.Run == "" || s.Run != q.Run || s.Archived || (s.Status != turn.Running && s.Status != turn.Waiting) {
		return errors.New("turn has changed")
	}
	if len(s.queue) >= queueLimit {
		return errors.New("queue full")
	}
	if err := q.checkPrompt(); err != nil {
		return err
	}
	if err := s.checkDirectory(); err != nil {
		return err
	}
	next, err := q.settings(s.Summary)
	if err != nil {
		return err
	}
	item := QueuedPrompt{ID: uid(), Prompt: q.Prompt, Model: next.Model, Effort: next.Effort, Plan: next.Plan, history: q.History}
	for _, p := range s.queue {
		if p.Prompt == item.Prompt && p.Model == item.Model && p.Effort == item.Effort && p.Plan == item.Plan {
			return errors.New("message already queued")
		}
	}
	// A prior queued override may make the harness default unavailable
	// on this thread. Never silently inherit a different model or effort.
	if len(s.queue) > 0 {
		last := s.queue[len(s.queue)-1]
		if _, err := item.request(q.Provider).settings(Summary{Model: last.Model, Effort: last.Effort, Plan: last.Plan}); err != nil {
			return err
		}
	}
	s.queue = append(s.queue, item)
	return nil
}

func (s *session) removeQueued(id string) (*QueuedPrompt, error) {
	for i, p := range s.queue {
		if p.ID == id {
			s.queue = slices.Delete(s.queue, i, i+1)
			return &p, nil
		}
	}
	return nil, errors.New("queue has changed")
}

// The manager lock keeps a cancellation or a second resume from racing
// dispatch. Leave the message untouched if it could not be started.
func (m *manager) startNext(s *session) error {
	if err := m.start(s, s.queue[0].request(m.provider), ""); err != nil {
		return err
	}
	s.queue = slices.Delete(s.queue, 0, 1)
	return nil
}
