package runtime

import (
	"errors"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Providers report cumulative counts. Never apply a late or duplicate
// update to a new run, or let a model reset a delegation's budget.
func (r *run) usage(n int64) {
	if n <= 0 || n > 1<<46 {
		return
	}
	r.Lock()
	defer r.Unlock()
	if r.s.active != r || r.key.Turn != r.s.Run || n <= r.tokens {
		return
	}
	if g := r.s.goal; g != nil && g.ID == r.goalID && g.Run == r.key.Turn && g.State == "running" {
		g.UsedTokens += n - r.tokens
		if g.UsedTokens >= g.MaxTokens && (r.s.Status == turn.Running || r.s.Status == turn.Waiting) {
			r.limited = true
			_ = r.stop()
		}
	}
	r.s.UsedTokens += n - r.tokens
	r.tokens = n
	if rec := r.s.record(r.key.Turn); rec != nil {
		rec.Tokens = n
	}
	if r.s.TaskID != "" && r.limit > 0 && r.budgetTokens() >= int64(r.limit) {
		r.s.PausedReason = "delegated token budget reached"
		r.limited = true
		if r.s.Status == turn.Running || r.s.Status == turn.Waiting {
			_ = r.stop()
		}
	}
	r.signal()
}

func (r *run) budgetTokens() int64 {
	var n int64
	for _, e := range r.s.runs {
		if e.Task == r.s.TaskID {
			n += e.Tokens
		}
	}
	return n
}

func (s *session) deadline(p Policy) time.Time {
	started := s.Started
	for _, e := range s.runs {
		if e.Task == s.TaskID && e.Started != 0 {
			started = e.Started
			break
		}
	}
	return time.UnixMilli(started).Add(time.Duration(p.Seconds) * time.Second)
}
func (s *session) quota(p Policy) error {
	if s.TaskID == "" {
		return nil
	}
	var n int64
	var started int64
	for _, e := range s.runs {
		if e.Task == s.TaskID {
			n += e.Tokens
			if started == 0 {
				started = e.Started
			}
		}
	}
	if n >= int64(p.Tokens) || started != 0 && time.Now().After(time.UnixMilli(started).Add(time.Duration(p.Seconds)*time.Second)) {
		return errors.New("delegation budget already exhausted")
	}
	return nil
}
