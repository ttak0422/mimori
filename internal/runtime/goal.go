package runtime

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

// A goal is attached to one conversation on its original driver. The public
// list carries its state only. Its text, evidence and limits are opt-in data.
type Goal struct {
	ID, Driver, Condition, State                        string
	Revision, Expires, UsedTokens, MaxTokens            int64
	Turns, MaxTurns                                     int
	Instance, Directory, Run, Reason, Evidence, Verdict string `json:",omitempty"`
	Next, RetryAt                                       int64  `json:",omitempty"`
	Plan                                                bool   `json:",omitempty"`
}

const goalSchema = `{"type":"object","required":["verdict","evidence"],"properties":{"verdict":{"enum":["achieved","continue","blocked"]},"evidence":{"type":"string","minLength":1,"maxLength":2048}},"additionalProperties":false}`

func (g *Goal) clone() *Goal {
	if g == nil {
		return nil
	}
	c := *g
	return &c
}
func (g *Goal) change(status, reason string) {
	g.State, g.Reason, g.Next = status, reason, 0
	g.Revision++
}
func (m *manager) goalResponse(s *session) Response {
	v := m.view(s)
	v.Goal = s.goal.clone()
	return v
}
func (m *manager) goalControl(s *session, q Request) Response {
	fail := func(reason string) Response { return Response{Error: reason} }
	now := time.Now().UnixMilli()
	driver := s.driver(m.provider)
	if s.ExternalGrant != "" || s.ParentID != "" || s.ReviewID != "" || s.TaskID != "" || driver != "claude-code" && driver != "codex" {
		return fail("goals require a standalone Codex or Claude Code conversation")
	}
	prev := s.goal
	g := prev.clone()
	if q.Action == "goal-set" {
		if g != nil {
			return fail("clear the previous goal first")
		}
		if s.Archived || s.Settled || s.active != nil || q.checkPrompt() != nil || len(q.Prompt) > 8192 || strings.ContainsRune(q.Prompt, 0) {
			return fail("select an idle active conversation and a condition up to 8192 bytes")
		}
		g = &Goal{ID: uid(), Driver: driver, Instance: s.Instance, Directory: s.cwdID, Plan: s.Plan, Condition: q.Prompt, Expires: now + 86400000, MaxTurns: 8, MaxTokens: 100000}
	} else if g == nil || g.ID != q.Expected || g.Revision != q.GoalRevision {
		return fail("goal changed, inspect it again")
	}
	switch q.Action {
	case "goal-clear", "goal-pause":
		if q.Action == "goal-pause" {
			if g.State == "achieved" || g.State == "expired" {
				return fail("the goal has ended")
			}
			g.change("paused", "paused by user")
		} else {
			g = nil
		}
		s.goal = g
		if err := m.save(); err != nil {
			s.goal = prev
			return fail(err.Error())
		}
		if s.goalTimer != nil {
			s.goalTimer.Stop()
			s.goalTimer = nil
		}
		if s.active != nil && s.active.goalID == prev.ID && s.Status != turn.Stopping {
			if err := s.active.stop(); err != nil {
				return fail(err.Error())
			}
		}
		m.signal()
	case "goal-set", "goal-resume", "goal-resume-limit":
		if q.Action != "goal-set" {
			if g.State == "achieved" || g.State == "expired" || g.State == "running" || g.State == "continuing" {
				return fail("goal is not resumable")
			}
			limited := g.State == "limited" || g.UsedTokens >= g.MaxTokens || g.Turns >= g.MaxTurns || g.RetryAt != 0
			if limited != (q.Action == "goal-resume-limit") {
				return fail("budget recovery requires a separate resume-limit action")
			}
			if g.RetryAt > now {
				return fail("provider cooldown has not elapsed")
			}
		}
		if q.MaxTurns != 0 {
			g.MaxTurns = q.MaxTurns
		}
		if q.MaxTokens != 0 {
			g.MaxTokens = q.MaxTokens
		}
		if q.Expires != 0 {
			g.Expires = q.Expires
		}
		if g.Expires <= now || g.Expires > now+30*86400000 || g.MaxTurns > 100 || g.MaxTurns <= g.Turns || g.MaxTokens > 10000000 || g.MaxTokens <= g.UsedTokens {
			return fail("choose a future expiry and unused capacity within the goal limits")
		}
		s.goal = g
		if err := m.startGoal(s); err != nil {
			s.goal = prev
			return fail(err.Error())
		}
	default:
		return fail("unknown goal operation")
	}
	return m.goalResponse(s)
}

func (s *session) goalAllowed(driver string, policy Policy) error {
	g := s.goal
	if g == nil || s.Settled || s.Archived || s.Transferred || s.changing || s.Deleted || s.Instance != g.Instance || s.cwdID != g.Directory || s.Plan != g.Plan || g.Driver != driver || s.TaskID != "" || s.ParentID != "" || s.ReviewID != "" {
		return errors.New("goal owner, permissions or workspace changed")
	}
	if policy.DisableAutomation || policy.DisableHistory || g.Expires <= time.Now().UnixMilli() || g.Turns >= g.MaxTurns || g.UsedTokens >= g.MaxTokens {
		return errors.New("goal expired or no longer permitted")
	}
	if len(s.queue) != 0 || s.NeedInput || s.awaitingReview() || s.output != nil && s.output.Submitted == "" {
		return errors.New("resolve pending work before resuming the goal")
	}
	return nil
}
func (m *manager) startGoal(s *session) error {
	g := s.goal
	prompt := "Continue the confirmed goal. Check the condition and provide current evidence.\n" + g.Condition
	if g.Turns == 0 {
		prompt = "Work toward this goal and verify it.\n" + g.Condition
	}
	q := Request{Op: "thread", Provider: g.Driver, ID: s.ID, Prompt: prompt, goalID: g.ID, History: s.keep, Options: Options{Action: "send", Origin: "goal", Cause: "goal"}}
	return m.start(s, q, "")
}

// A Claude stop arms only the next manual message, never a replay, queue,
// schedule, child delivery, webhook or another machine's instruction.
func (s *session) goalFor(q Request, driver string, delivery *review) (string, error) {
	if q.goalID != "" {
		if s.goal == nil || s.goal.ID != q.goalID {
			return "", errors.New("goal was replaced")
		}
		return q.goalID, nil
	}
	if s.goal == nil || s.goal.State != "armed" || driver != "claude-code" || q.Cause != "" || q.Origin != "" || q.NewSession || len(q.Schema) != 0 || q.ResumeUntil != 0 || delivery != nil {
		return "", nil
	}
	if q.Action == "send" || q.Op == "send" || strings.HasPrefix(q.Op, "send-") {
		return s.goal.ID, nil
	}
	return "", nil
}
func (r *run) submitGoal(key, body string) (fields, error) {
	if key != r.key.Turn || len(body) > 16384 {
		return nil, turn.ErrIdentity
	}
	var data struct{ Verdict, Evidence string }
	if strictJSON(body, &data) != nil || strings.TrimSpace(data.Evidence) == "" || len([]rune(data.Evidence)) > 2048 || data.Verdict != "continue" && data.Verdict != "achieved" && data.Verdict != "blocked" {
		return nil, errors.New("submit a verdict of achieved, continue or blocked and concise evidence")
	}
	r.Lock()
	defer r.Unlock()
	if err := r.checkTool(); err != nil {
		return nil, err
	}
	g := r.s.goal
	if g == nil || g.ID != r.goalID || g.State != "running" || g.Run != key || g.Expires <= time.Now().UnixMilli() {
		return nil, turn.ErrIdentity
	}
	if g.Verdict != "" && (g.Verdict != data.Verdict || g.Evidence != data.Evidence) {
		return nil, errors.New("different goal verdict already submitted")
	}
	prev := *g
	g.Verdict, g.Evidence = data.Verdict, data.Evidence
	if err := r.save(); err != nil {
		*g = prev
		return nil, err
	}
	return fields{"requestRun": key, "resultRun": key}, nil
}
func (r *run) finishGoal(stopped, failed bool) {
	s := r.s
	g := s.goal
	if g == nil || g.ID != r.goalID || g.Run != r.key.Turn || g.State != "running" {
		return
	}
	now := time.Now().UnixMilli()
	switch {
	case g.Expires <= now:
		g.change("expired", "goal retention ended")
		g.Condition, g.Evidence = "", ""
	case r.retryAt[providerKey(g.Driver, g.Instance)] > now:
		g.change("limited", "provider usage limit")
		g.RetryAt = r.retryAt[providerKey(g.Driver, g.Instance)]
	case r.limited || g.UsedTokens >= g.MaxTokens:
		g.change("limited", "goal token limit")
	case stopped:
		if g.Driver == "claude-code" {
			g.change("armed", "continues with the next manual message")
		} else {
			g.change("paused", "stopped. Explicit resume required")
		}
	case failed || s.Status != turn.Completed || r.closed || r.warning != "":
		g.change("paused", "turn interrupted or incomplete")
	case s.awaitingReview() || s.NeedInput || len(s.queue) > 0:
		g.change("paused", "resolve outstanding work before resuming")
	case g.Verdict == "achieved":
		g.change("achieved", "model supplied evidence. Verify before external actions")
	case g.Verdict != "continue":
		g.change("paused", "goal needs input or a progress report")
	case g.Turns >= g.MaxTurns:
		g.change("limited", "goal turn limit")
	default:
		if wait, _ := s.waitingBackground(""); wait {
			g.change("paused", "waiting for a background task")
			return
		}
		g.change("continuing", "")
		g.Next = now + 1500
		id, rev, run := g.ID, g.Revision, g.Run
		s.goalTimer = time.AfterFunc(1500*time.Millisecond, func() {
			r.Lock()
			defer r.Unlock()
			if r.closed || s.goal == nil || s.goal.ID != id || s.goal.Revision != rev || s.goal.State != "continuing" {
				return
			}
			s.goalTimer = nil
			if r.warning != "" || s.Result != run || s.active != nil || s.Status != turn.Completed {
				s.goal.change("paused", "conversation changed")
			} else if err := r.startGoal(s); err != nil {
				s.goal.change("paused", fmt.Sprintf("resume blocked: %v", err))
			} else {
				return
			}
			r.checkpoint()
			r.signal()
		})
	}
}
func (s *session) expireGoal(now int64) bool {
	if s.goal == nil || s.goal.State == "expired" || s.goal.Expires > now {
		return false
	}
	s.goal.change("expired", "goal retention ended")
	s.goal.Condition, s.goal.Evidence = "", ""
	if s.active != nil && s.active.goalID == s.goal.ID && s.Status != turn.Stopping {
		_ = s.active.stop()
	}
	return true
}
