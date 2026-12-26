package runtime

import (
	"errors"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

// One outstanding delivery per run. Keep a promoted message in its original
// queue position until the harness acknowledges it. All state except the
// channels is protected by the manager lock.
type steer struct {
	id, queued, text string
	history          bool
	deadline         time.Time
	done             chan error
}

var errUnconfirmed = errors.New("steer not confirmed; check the conversation and queue before retrying")

func (r *run) enableSteering() <-chan *steer {
	r.Lock()
	defer r.Unlock()
	r.steers = make(chan *steer, 1)
	return r.steers
}

func (r *run) canSteer() bool {
	return r.steers != nil && r.steering == nil && r.s.Native != "" &&
		r.s.Status == turn.Running && r.ctx.Err() == nil
}

// Called with the manager lock held. Release it while the provider event
// loop writes and reads the receipt, so approvals, stop and other threads
// remain responsive. The socket client has a four-second deadline.
func (s *session) steer(q Request) error {
	r := s.active
	if r == nil || q.Run == "" || s.Run != q.Run || s.Archived {
		return errors.New("turn has changed")
	}
	if !r.canSteer() {
		return errors.New("cannot steer now; check the running turn and pending requests")
	}
	if err := s.checkDirectory(); err != nil {
		return err
	}
	p := &steer{id: uid(), done: make(chan error, 1)}
	if q.Op == "steer-queued" {
		if q.Decision == "" || q.Prompt != "" {
			return errors.New("select a queued message")
		}
		for _, item := range s.queue {
			if item.ID == q.Decision {
				p.queued = item.ID
				q = item.request(q.Provider)
				break
			}
		}
		if p.queued == "" {
			return errors.New("queue has changed")
		}
	}
	if err := q.checkPrompt(); err != nil {
		return err
	}
	next, err := q.settings(s.Summary)
	if err != nil {
		return err
	}
	if next.Model != s.Model || next.Effort != s.Effort || next.Plan != s.Plan {
		return errors.New("steer uses the running model, effort and mode; queue changes for the next turn")
	}
	p.text, p.history = q.Prompt, q.History
	p.deadline = time.Now().Add(3 * time.Second)
	r.steering = p
	r.steers <- p
	r.Unlock()
	defer r.Lock()
	select {
	case err := <-p.done:
		return err
	case <-time.After(time.Until(p.deadline)):
		// The provider loop still owns the receipt. A late acknowledgement
		// updates the transcript and removes the reserved item exactly once.
		return errUnconfirmed
	}
}

// An approval, cancellation or client timeout may have won the select.
func (r *run) dispatchSteer(p *steer) bool {
	r.Lock()
	defer r.Unlock()
	if r.ctx.Err() != nil || r.s.Status != turn.Running || time.Now().After(p.deadline) {
		r.resolveSteer(errors.New("turn no longer ready to steer"))
		return false
	}
	return true
}

func (r *run) acknowledgeSteer(id string, err error) {
	r.Lock()
	defer r.Unlock()
	if r.steering != nil && r.steering.id == id {
		r.resolveSteer(err)
	}
}

func (r *run) resolveSteer(err error) {
	p := r.steering
	r.steering = nil
	if err == nil {
		if p.queued != "" {
			r.s.removeQueued(p.queued)
		}
		r.s.appendText("\nYou · Steer\n"+p.text+"\n\n"+r.provider+"\n", r.s.keep && p.history)
		r.s.Updated = time.Now().UnixMilli()
	}
	p.done <- err
}
