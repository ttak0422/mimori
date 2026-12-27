package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestQueueFollowsApprovalInOrder(t *testing.T) {
	m := claudeFixture(t)
	initial, medium := "first", "medium"
	pending := claudeRequest(t, m, Request{Prompt: "approve", Model: &initial, Effort: &medium}, turn.Waiting)
	id, run := pending.ID, pending.Threads[0].Run
	model, effort, plan := "second", "high", true
	q := Request{ID: id, Run: run, Provider: m.provider, Op: "queue", Prompt: "effort=high",
		Model: &model, PreviousModel: &initial, Effort: &effort, Plan: &plan}
	first := m.handle(q)
	if first.Error != "" || len(first.Queue) != 1 || first.Queue[0].Model != model || !first.Queue[0].Plan {
		t.Fatal(first)
	}
	// Another client's choices must not silently change either queued turn.
	model, effort, plan = "changed", "low", false
	q = Request{ID: id, Run: run, Provider: m.provider, Op: "queue", Prompt: "afterwards", History: true}
	second := m.handle(q)
	if len(second.Queue) != 2 || second.Queue[1].Model != initial || second.Queue[1].Effort != medium || second.Queue[1].Plan {
		t.Fatal(second)
	}
	if len(second.Pending) != 1 || second.Pending[0].ID != pending.Pending[0].ID || second.Text != pending.Text {
		t.Fatal("queue changed the live approval", second)
	}
	first.Queue[0].Prompt = "mutated response"
	// Reading the thread list or another conversation must expose only a count.
	other := claudeRequest(t, m, Request{Prompt: "separate"}, turn.Completed)
	for _, thread := range []string{"", other.ID} {
		got := m.handle(Request{ID: thread, Provider: m.provider, Op: "list"})
		if got.Threads[0].Queued != 2 || got.Threads[0].ID != id || len(got.Queue) > 0 {
			t.Fatal(got)
		}
		b, err := json.Marshal(got)
		if err != nil || strings.Contains(string(b), q.Prompt) || strings.Contains(string(b), first.Queue[0].ID) {
			t.Fatal("leaked a queued prompt", string(b), err)
		}
	}
	b, err := os.ReadFile(m.file)
	if err != nil || strings.Contains(string(b), q.Prompt) || strings.Contains(string(b), "Queued") {
		t.Fatal("persisted queue", string(b), err)
	}
	done := claudeRequest(t, m, Request{Op: "allow", ID: id, Run: run, Decision: pending.Pending[0].ID}, turn.Completed)
	if len(done.Queue) > 0 || strings.Count(done.Text, "reply:") != 3 ||
		!strings.Contains(done.Text, "reply:approve\nYou\neffort=high") ||
		!strings.Contains(done.Text, "reply:effort=high\nYou\nafterwards") || !strings.Contains(done.Text, "reply:afterwards") {
		t.Fatal("expected each queued request once, in order", done)
	}
	saved, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	s := saved.threads[id]
	if s.Model != initial || s.Effort != medium || s.Plan || !strings.Contains(s.text.String(), q.Prompt) || strings.Contains(s.text.String(), "effort=high") {
		t.Fatal("queued turn used another turn's options", s.Summary, s.text.String())
	}
}

func TestQueuePausesAndResumes(t *testing.T) {
	m := claudeFixture(t)
	active := claudeRequest(t, m, Request{Prompt: "interrupt"}, turn.Waiting)
	q := Request{ID: active.ID, Run: active.Threads[0].Run, Provider: m.provider, Op: "queue"}
	for _, p := range []string{"disconnect", "last"} {
		q.Prompt = p
		if r := m.handle(q); r.Error != "" {
			t.Fatal(r)
		}
	}
	paused := claudeRequest(t, m, Request{ID: q.ID, Run: q.Run, Op: "stop"}, turn.Interrupted)
	if len(paused.Queue) != 2 || strings.Contains(paused.Text, "disconnect") {
		t.Fatal("stop did not pause the queue", paused)
	}
	for _, op := range []string{"resume-queue", "send", "archive", "queue"} {
		if r := m.handle(Request{Op: op, Provider: m.provider, ID: q.ID, Decision: paused.Queue[1].ID, Prompt: "unexpected"}); r.Error == "" {
			t.Fatal("ignored paused queue or out-of-order item", op, r)
		}
	}
	resume := Request{ID: q.ID, Provider: m.provider, Op: "resume-queue", Decision: paused.Queue[0].ID}
	lost := claudeRequest(t, m, resume, turn.Disconnected)
	if len(lost.Queue) != 1 || lost.Queue[0].ID != paused.Queue[1].ID || strings.Contains(lost.Text, "last") {
		t.Fatal(lost)
	}
	if m.handle(resume).Error == "" {
		t.Fatal("accepted a stale resume")
	}
	resume.Decision = lost.Queue[0].ID
	done := claudeRequest(t, m, resume, turn.Completed)
	if len(done.Queue) != 0 || strings.Count(done.Text, "reply:last") != 1 || strings.Count(done.Text, "\nYou\ndisconnect\n") != 1 {
		t.Fatal(done)
	}
}

// A synthetic live turn allows deterministic stop/completion and I/O races.
func queuedRun(t *testing.T) (*run, Request) {
	t.Helper()
	m, err := load(t.TempDir(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	k := turn.Key{Connection: "c", Thread: "thread", Turn: "run"}
	state, err := turn.Start(k)
	if err != nil {
		t.Fatal(err)
	}
	s := &session{Summary: Summary{ID: k.Thread, Native: "native", Run: k.Turn, Cwd: t.TempDir(), Status: turn.Running}}
	m.threads[s.ID] = s
	ctx, cancel := context.WithCancel(context.Background())
	s.active = &run{manager: m, key: k, state: state, s: s, ctx: ctx, cancel: cancel}
	return s.active, Request{Op: "queue", ID: s.ID, Run: s.Run, Provider: m.provider, Prompt: "pending"}
}

func TestQueueGuards(t *testing.T) {
	r, q := queuedRun(t)
	reject := func(bad Request) {
		t.Helper()
		if got := r.handle(bad); got.Error == "" {
			t.Fatal("accepted", bad, got)
		}
	}
	wrong, yes := "other", true
	for _, edit := range []func(*Request){
		func(q *Request) { q.ID = "" }, func(q *Request) { q.Run = "" }, func(q *Request) { q.Run = "old" },
		func(q *Request) { q.Prompt = " " }, func(q *Request) { q.Prompt = strings.Repeat("x", 65537) },
		func(q *Request) { q.PreviousModel = &wrong }, func(q *Request) { q.PreviousEffort = &wrong },
		func(q *Request) { q.PreviousPlan = &yes }, func(q *Request) { q.Effort = &wrong },
	} {
		bad := q
		edit(&bad)
		reject(bad)
	}
	q.Model = &wrong
	first := r.handle(q)
	if len(first.Queue) != 1 {
		t.Fatal(first)
	}
	reject(q)
	q.Model, q.Prompt = nil, "unavailable default after model override"
	reject(q)
	take := Request{Op: "unqueue", Provider: q.Provider, ID: q.ID, Decision: first.Queue[0].ID}
	got := r.handle(take)
	if got.Removed == nil || got.Removed.Prompt != "pending" || got.Removed.Model != wrong || got.Draft != "" || len(got.Queue) != 0 {
		t.Fatal(got)
	}
	reject(take)
	for i := range queueLimit {
		q.Prompt = strconv.Itoa(i)
		if got := r.handle(q); got.Error != "" {
			t.Fatal(got)
		}
	}
	q.Prompt = "overflow"
	reject(q)
}

func TestQueueDoesNotDispatchOnUnsafeCompletion(t *testing.T) {
	for _, scenario := range []string{"stop", "shutdown", "failure", "save", "directory"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv("PATH", "")
			r, q := queuedRun(t)
			first := r.handle(q)
			if len(first.Queue) != 1 {
				t.Fatal(first)
			}
			status := turn.Completed
			switch scenario {
			case "stop":
				q.Op = "stop"
				if res := r.handle(q); res.Error != "" {
					t.Fatal(res)
				}
			case "shutdown":
				r.close()
			case "failure":
				status = turn.Failed
			case "save":
				r.file = filepath.Join(t.TempDir(), "missing", "threads.json")
			case "directory":
				if err := os.Rename(r.s.Cwd, r.s.Cwd+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(r.s.Cwd, 0700); err != nil {
					t.Fatal(err)
				}
			}
			r.finish(status, "original", nil)
			r.turns.Wait()
			if len(r.s.queue) != 1 || r.s.Run != "" || strings.Contains(r.s.text.String(), q.Prompt) {
				t.Fatal(r.s)
			}
			if scenario == "save" || scenario == "directory" {
				q.Op, q.Decision = "resume-queue", first.Queue[0].ID
				if got := r.handle(q); got.Error == "" || len(r.s.queue) != 1 || r.s.Run != "" {
					t.Fatal("lost queue after failed resume", got)
				}
			}
		})
	}
}
