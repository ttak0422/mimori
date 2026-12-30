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
	id, queued, text, receipt string
	files                     []Attachment
	history                   bool
	deadline                  time.Time
	done                      chan error
}

var errUnconfirmed = errors.New("steer not confirmed; check the conversation and queue before retrying")

func (r *run) enableSteering() <-chan *steer {
	r.Lock()
	defer r.Unlock()
	if r.s.ReviewID != "" {
		return nil
	}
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
				if item.Unconfirmed || item.Expires != 0 && item.Expires <= time.Now().UnixMilli() || q.Expected != "" && q.Expected != digest(item) {
					return errors.New("queued message is expired, changed or unconfirmed")
				}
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
	if _, err := r.authorize(s.Summary, q.History); err != nil {
		return err
	}
	if p.queued != "" {
		for i, v := range s.queue {
			if v.ID == p.queued && v.Expires != 0 {
				s.queue[i].Unconfirmed = true
				if err = r.save(); err != nil {
					s.queue[i].Unconfirmed = false
					return err
				}
			}
		}
	}
	if q.Token != "" {
		p.receipt = digest(q.Token)
		s.receipts = append(s.receipts, Receipt{Key: p.receipt, Fingerprint: q.fingerprint, Run: s.Run, Route: "steer", State: "unconfirmed"})
		if err := r.save(); err != nil {
			s.receipts = s.receipts[:len(s.receipts)-1]
			return err
		}
	}
	// A second editor may send while this call is waiting for the provider.
	// Reserve these one-shot files before releasing the manager lock.
	for _, id := range q.Attachments {
		p.files = append(p.files, s.attachments[id])
		delete(s.attachments, id)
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
	for _, file := range p.files {
		if err != nil && !errors.Is(err, errUnconfirmed) && file.Expires > time.Now().UnixMilli() {
			r.s.attachments[file.ID] = file
		} else {
			clear(file.body)
		}
	}
	if p.receipt != "" || p.queued != "" && err == nil {
		for i := range r.s.receipts {
			rec := &r.s.receipts[i]
			if p.queued != "" && p.queued == rec.Item && err == nil {
				rec.Run, rec.Route, rec.State = r.key.Turn, "steer", "acknowledged"
			}
			if p.receipt != "" && p.receipt == rec.Key {
				if err == nil {
					rec.State = "acknowledged"
				} else if !errors.Is(err, errUnconfirmed) {
					rec.State = "rejected"
				}
			}
		}
	}
	if err != nil && p.queued != "" {
		for i, item := range r.s.queue {
			if item.ID == p.queued {
				r.s.queue[i].Unconfirmed = errors.Is(err, errUnconfirmed)
				if r.s.queue[i].Unconfirmed {
					r.s.NeedInput = true
					r.s.PausedReason = "correction delivery unconfirmed"
				}
				if item.Expires != 0 {
					r.checkpoint()
				}
			}
		}
	}
	if err == nil {
		if p.queued != "" {
			r.s.removeQueued(p.queued)
			r.checkpoint()
		}
		r.s.appendText("\nYou · Steer\n"+p.text+"\n\n"+r.driver()+"\n", r.s.keep && p.history)
		r.s.Updated = time.Now().UnixMilli()
	}
	if p.receipt != "" {
		r.checkpoint()
	}
	p.done <- err
}
