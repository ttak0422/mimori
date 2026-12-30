package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/integration"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

type monitorRig struct {
	*rig
	row        rt.Summary
	state      integration.PullStatus
	fail, lost bool
	sent       []string
	link       Link
	watch      Watch
}

func monitor(t *testing.T) *monitorRig {
	t.Helper()
	h := &monitorRig{rig: fixture(t)}
	h.row = rt.Summary{ID: "parent", Driver: "codex", Cwd: h.Root, Directory: "cwd", Result: "old"}
	h.state = integration.PullStatus{State: "OPEN", Head: strings.Repeat("a", 40), Actor: "user", URL: "https://github.com/user/one/pull/1", Queued: true}
	h.Snapshot = func(ctx context.Context, target string) (integration.PullStatus, error) {
		if target != h.state.URL || h.fail {
			return integration.PullStatus{}, errors.New("unavailable")
		}
		return h.state, nil
	}
	receipts := map[string]rt.Response{}
	h.Call = func(q rt.Request) (rt.Response, error) {
		res := rt.Response{ID: "parent", Protocol: rt.ProtocolVersion}
		switch q.Action {
		case "status":
			res.Threads = []rt.Summary{h.row}
		case "lookup":
			if prev, ok := receipts[q.Token]; ok {
				return prev, nil
			}
			res.Error = "request not found"
		case "send":
			if _, used := receipts[q.Token]; used || q.Cause != "watch" || q.ExpectedEpoch == nil || *q.ExpectedEpoch != h.row.WakeEpoch || q.Expected != h.row.Result || q.Route != "send" || q.Plan == nil || !*q.Plan || q.ID != "parent" {
				t.Fatalf("unexpected send %+v", q)
			}
			h.sent = append(h.sent, q.Prompt)
			res.RunID = fmt.Sprint("run", len(h.sent))
			res.Route = "send"
			receipts[q.Token] = res
			if h.lost {
				h.lost = false
				return rt.Response{}, errors.New("lost after acceptance")
			}
		default:
			t.Fatalf("unexpected %q", q.Action)
		}
		return res, nil
	}
	var err error
	h.link, err = h.Attach(h.ctx, LinkSpec{Provider: "codex", Thread: "parent", Source: "github-pr", Target: h.state.URL, Position: 2, ReviewOnly: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.watch, err = h.StartWatch(h.ctx, h.link.ID, 10000)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
func (h *monitorRig) advance() Watch {
	h.t.Helper()
	h.clock.Store(h.watch.Next)
	if err := h.watchTick(h.ctx, h.link.ID); err != nil {
		h.t.Fatal(err)
	}
	w, err := h.Watch(h.ctx, h.link.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	h.watch = w
	return w
}
func TestWatchResolvesLostNotificationBeforeNewChanges(t *testing.T) {
	h := monitor(t)
	if w := h.advance(); w.Notifications != 0 || len(h.sent) != 0 {
		t.Fatal(w)
	}
	h.state.Conflict = true
	h.state.Failed = true
	h.state.Queued = false
	h.state.Reviews = "new"
	h.state.Waiting = true
	h.lost = true
	if w := h.advance(); len(h.sent) != 1 || w.Reason != "delivery unconfirmed" || w.Ticket == "" {
		t.Fatal(w)
	}
	for _, event := range []string{"merge conflict", "checks failed", "left merge queue", "review changed", "maintainer approval required"} {
		if !strings.Contains(h.sent[0], event) {
			t.Error(event, h.sent)
		}
	}
	h.restart()
	h.row.Run = "run1"
	h.state.Comments = "one"
	if w := h.advance(); w.Notifications != 1 || w.LastRun != "run1" || len(w.Pending) != 1 || w.Pending[0] != "discussion changed" {
		t.Fatalf("lost receipt %+v", w)
	}
	h.state.Head = strings.Repeat("b", 40)
	h.state.Failed = false
	h.state.Waiting = false
	h.state.RequiredPassed = true
	h.row.Run = ""
	if w := h.advance(); w.Initial.Head == w.Current.Head || w.LastRun != "run2" || len(h.sent) != 2 || !strings.Contains(h.sent[1], "required checks passed") || strings.Contains(h.sent[1], "discussion") {
		t.Fatal(w, h.sent)
	}
	if w := h.advance(); w.Notifications != 2 || len(h.sent) != 2 {
		t.Fatal(w)
	}
	h.row.WakeEpoch++
	if w := h.advance(); w.Status != "stopped" || w.Next != 0 || !strings.Contains(w.Reason, "stopped") {
		t.Fatal(w)
	}
}
func TestLinkIndependenceAndMonitorBoundaries(t *testing.T) {
	h := monitor(t)
	q := h.link.LinkSpec
	q.Source = "github-issue"
	q.Target = "https://github.com/user/one/issues/10"
	q.Position = 1
	l, err := h.Attach(h.ctx, q, 0)
	if err != nil || l.Host != "github.com" || l.Repository != "one" || l.Number != "10" {
		t.Fatal(l, err)
	}
	if all, err := h.Links(h.ctx, "codex", "parent"); err != nil || len(all) != 2 || all[0].ID != l.ID {
		t.Fatal(all, err)
	}
	if _, err = h.StartWatch(h.ctx, l.ID, 0); err == nil {
		t.Fatal("watched issue as PR")
	}
	if err = h.Detach(h.ctx, h.link.ID, h.link.Rev); err != nil {
		t.Fatal(err)
	}
	h.state.State = "MERGED"
	if w := h.advance(); w.Status != "stopped" || len(h.sent) != 1 || !strings.Contains(h.sent[0], "merged") {
		t.Fatal(w)
	}
	if all, err := h.Links(h.ctx, "", ""); err != nil || len(all) != 1 || all[0].ID != l.ID {
		t.Fatal(all, err)
	}
	for _, test := range []string{"error", "comments", "archived", "settled", "account", "manual"} {
		t.Run(test, func(t *testing.T) {
			h := monitor(t)
			switch test {
			case "error":
				h.fail = true
				for range 7 {
					if h.advance().Status != "watching" {
						t.Fatal(h.watch)
					}
				}
			case "comments":
				for i := range 9 {
					h.state.Comments = fmt.Sprint(i)
					h.advance()
				}
				h.state.Comments = "next"
			case "archived":
				h.row.Archived = true
			case "settled":
				h.row.Settled = true
			case "account":
				h.state.Actor = "other"
			case "manual":
				if _, err := h.StopWatch(h.ctx, h.link.ID, 0); err == nil {
					t.Fatal("stale stop")
				}
				if _, err := h.StopWatch(h.ctx, h.link.ID, h.watch.Rev); err != nil {
					t.Fatal(err)
				}
			}
			if w := h.advance(); w.Status != "stopped" || w.Reason == "" || test == "comments" && w.Notifications != 10 || test != "comments" && len(h.sent) != 0 {
				t.Fatal(w)
			}
		})
	}
}

func TestNewIssueAndPullOnlyAfterBaseline(t *testing.T) {
	for _, kind := range []string{"pull", "issue"} {
		t.Run(kind, func(t *testing.T) {
			h := fixture(t)
			h.define(Definition{Name: "incoming", Version: "1", Steps: []Step{{Name: "ready", Kind: "value", Value: encoded(5)}}})
			repo := "https://github.com/user/project"
			spec := ScheduleSpec{ID: "incoming", Timing: Timing{Kind: kind}, Definition: "incoming", Version: "1", Repository: repo, Label: "triage"}
			if _, err := h.PutSchedule(h.ctx, spec, 0); err != nil {
				t.Fatal(err)
			}
			page := []integration.NewItem{{Number: 8, URL: repo + "/issues/8", Kind: "issue", Labels: []string{"triage"}}, {Number: 9, URL: repo + "/pull/9", Kind: "pull", Labels: []string{"triage"}}}
			h.Recent = func(_ context.Context, target string) ([]integration.NewItem, error) {
				if target != repo {
					t.Fatal(target)
				}
				return page, nil
			}
			check := func(n, want int) {
				t.Helper()
				if err := h.feed(h.ctx, spec.ID); err != nil {
					t.Fatal(err)
				}
				var x timer
				if _, err := h.read(h.ctx).Get("schedule", spec.ID, &x); err != nil || !x.Baseline || x.Highest != n || len(x.Pending) != want {
					t.Fatal(x, err)
				}
				h.clock.Store(x.Next)
			}
			check(9, 0)
			h.restart()
			page = append(page, integration.NewItem{Number: 11, URL: repo + "/issues/11", Kind: "issue", Labels: []string{"triage"}}, integration.NewItem{Number: 12, URL: repo + "/pull/12", Kind: "pull", Labels: []string{"triage"}}, integration.NewItem{Number: 10, URL: repo + "/issues/10", Kind: "issue"})
			check(12, 1)
			check(12, 1)
		})
	}
}

func TestWatchDropsObsoleteCheckWhileParentIsBusy(t *testing.T) {
	h := monitor(t)
	h.row.Run = "already-running"
	h.state.RequiredPassed = true
	h.state.Waiting = true
	h.state.Conflict = true
	h.state.Queued = false
	a := h.advance()
	if a.Ticket == "" || len(a.Pending) != 4 || len(h.sent) != 0 {
		t.Fatal(a)
	}
	h.state.RequiredPassed = false
	h.state.Waiting = false
	h.state.Conflict = false
	h.state.Queued = true
	if b := h.advance(); b.Ticket != "" || len(b.Pending) != 0 {
		t.Fatal("obsolete statuses retained", b)
	}
	h.state.RequiredPassed = true
	h.advance()
	h.restart()
	h.state.Head = strings.Repeat("b", 40)
	h.state.RequiredPassed = false
	h.state.Failed = true
	h.advance()
	h.row.Run = ""
	if w := h.advance(); w.Notifications != 1 || len(h.sent) != 1 || strings.Contains(h.sent[0], "required checks passed") || !strings.Contains(h.sent[0], h.state.Head) || !strings.Contains(h.sent[0], "checks failed") {
		t.Fatal(w, h.sent)
	}
	if w := h.advance(); w.Notifications != 1 || len(h.sent) != 1 {
		t.Fatal("duplicate", w)
	}
}
