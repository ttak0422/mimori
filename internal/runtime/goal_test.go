package runtime

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func goalOptions(g *Goal) Request {
	return Request{Options: Options{Expected: g.ID, GoalRevision: g.Revision}}
}
func TestGoalContinuationAndLimits(t *testing.T) {
	m := claudeFixture(t)
	a := issue(t, m, "launch", "", Request{Cwd: t.TempDir()})
	start := issue(t, m, "goal-set", a.ID, Request{Prompt: "Goal fixture steps", Options: Options{MaxTurns: 1}})
	complete(t, m, a.ID, start.RunID)
	g := issue(t, m, "goal-status", a.ID, Request{}).Goal
	if g.State != "limited" || g.Evidence != "fixture checks" || g.Turns != 1 {
		t.Fatal(g)
	}
	if v := control(m, "goal-resume", a.ID, goalOptions(g)); v.Error == "" {
		t.Fatal("allowed ordinary resume after limit")
	}
	q := goalOptions(g)
	q.MaxTurns = 4
	second := issue(t, m, "goal-resume-limit", a.ID, q)
	complete(t, m, a.ID, second.RunID)
	g = issue(t, m, "goal-status", a.ID, Request{}).Goal
	if g.State != "achieved" || g.Turns != 2 {
		t.Fatal(g)
	}
	if v := control(m, "goal-clear", a.ID, q); v.Error == "" {
		t.Fatal("stale goal cleared")
	}
	issue(t, m, "goal-clear", a.ID, goalOptions(g))
	start = issue(t, m, "goal-set", a.ID, Request{Prompt: "Goal fixture steps"})
	complete(t, m, a.ID, start.RunID)
	cold, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	defer cold.close()
	if g := control(cold, "goal-status", a.ID, Request{}).Goal; g.State != "paused" || g.Turns != 1 {
		t.Fatal("restart replayed", g)
	}
	awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.GoalState == "achieved" })
	g = issue(t, m, "goal-status", a.ID, Request{}).Goal
	if g.Turns != 2 || g.Run == start.RunID {
		t.Fatal(g)
	}
	b, _ := json.Marshal(m.handle(Request{Op: "list", Provider: m.provider}).Threads)
	if strings.Contains(string(b), g.Evidence) || strings.Contains(string(b), g.Condition) {
		t.Fatal("goal body leaked in list")
	}
}
func TestExplicitGoalStopVersusOrdinaryWake(t *testing.T) {
	for _, driver := range []string{"claude-code", "codex"} {
		t.Run(driver, func(t *testing.T) {
			var m *manager
			if driver == "claude-code" {
				m = claudeFixture(t)
			} else {
				installCodexFixture(t)
				var err error
				m, err = load(t.TempDir(), driver)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(m.close)
			}
			a := issue(t, m, "launch", "", Request{Cwd: t.TempDir()})
			start := issue(t, m, "goal-set", a.ID, Request{Prompt: "Goal fixture wait"})
			awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.CanSteer })
			issue(t, m, "stop", a.ID, Request{Run: start.RunID})
			issue(t, m, "wait", a.ID, Request{Run: start.RunID, Options: Options{Timeout: 3000}})
			g := issue(t, m, "goal-status", a.ID, Request{}).Goal
			expected := "paused"
			if driver == "claude-code" {
				expected = "armed"
			}
			if g.State != expected || g.Turns != 1 {
				t.Fatal(g)
			}
			if driver == "claude-code" {
				ext := issue(t, m, "send", a.ID, Request{Prompt: "outside", Options: Options{Token: "schedule", Cause: "schedule", Route: "send", Expected: start.RunID}})
				complete(t, m, a.ID, ext.RunID)
				if next := issue(t, m, "goal-status", a.ID, Request{}).Goal; next.State != "armed" || next.Turns != 1 {
					t.Fatal("schedule woke the goal", next)
				}
				direct := issue(t, m, "send", a.ID, Request{Prompt: "stay running"})
				awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.CanSteer && s.GoalTurns == 2 })
				m.Lock()
				r := m.threads[a.ID].active
				m.Unlock()
				if _, err := r.submit(start.RunID, `{"verdict":"achieved","evidence":"wrong owner"}`); err == nil {
					t.Fatal("stale verdict")
				}
				if _, err := r.submit(direct.RunID, `{"verdict":"achieved","evidence":"verified"}`); err != nil {
					t.Fatal(err)
				}
				issue(t, m, "steer", a.ID, Request{Run: direct.RunID, Prompt: "finish"})
				complete(t, m, a.ID, direct.RunID)
				g = issue(t, m, "goal-status", a.ID, Request{}).Goal
				if g.State != "achieved" {
					t.Fatal(g)
				}
			} else {
				if _, err := m.threads[a.ID].goalFor(Request{Op: "send"}, driver, nil); err != nil {
					t.Fatal(err)
				}
				v := issue(t, m, "goal-resume", a.ID, goalOptions(g))
				awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.CanSteer })
				issue(t, m, "goal-pause", a.ID, goalOptions(v.Goal))
				issue(t, m, "wait", a.ID, Request{Run: v.RunID, Options: Options{Timeout: 3000}})
				g = issue(t, m, "goal-status", a.ID, Request{}).Goal
				if g.State != "paused" {
					t.Fatal(g)
				}
			}
		})
	}
}
func TestGoalBudgetAndExpiry(t *testing.T) {
	m := claudeFixture(t)
	a := issue(t, m, "launch", "", Request{Cwd: t.TempDir()})
	v := issue(t, m, "goal-set", a.ID, Request{Prompt: "Goal fixture wait", Options: Options{MaxTokens: 100}})
	awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	m.Lock()
	r := m.threads[a.ID].active
	m.Unlock()
	r.usage(50)
	r.usage(50)
	r.usage(100)
	res := issue(t, m, "wait", a.ID, Request{Run: v.RunID, Options: Options{Timeout: 3000}})
	g := issue(t, m, "goal-status", a.ID, Request{}).Goal
	if res.Status != turn.Interrupted || g.UsedTokens != 100 || g.State != "limited" {
		t.Fatal(g, res.Status)
	}
	m.Lock()
	m.sweep(time.Now().Add(2 * 24 * time.Hour).UnixMilli())
	m.Unlock()
	if g = issue(t, m, "goal-status", a.ID, Request{}).Goal; g.Condition != "" || g.State != "expired" {
		t.Fatal(g)
	}
}
