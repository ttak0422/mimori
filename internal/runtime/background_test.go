package runtime

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	cx "github.com/ttak0422/mimori/v2/internal/codex"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestEarlyNativeChildEventsAndUnrelatedTurn(t *testing.T) {
	m, q := steerFixture(t, "codex")
	m.Lock()
	r := m.threads[q.ID].active
	m.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := &codexServer{codexPool: &codexPool{}, ctx: ctx, active: map[string]*codexClient{}, loaded: map[string]string{"unrelated": "someone else"}}
	c := &codexClient{codexServer: server, ctx: ctx, native: "parent"}
	c.active["parent"] = c
	event := func(id, method, tid, status string) {
		server.childFrame(id, cx.Frame{Method: method, Params: raw(fields{"threadId": id, "turn": fields{"id": tid, "status": status}})})
	}
	event("early", "turn/completed", "first", "completed")
	event("early", "turn/started", "first", "inProgress")
	item := collabItem{ID: "call", Type: "collabAgentToolCall", Tool: "spawnAgent", SenderThreadID: "parent", ReceiverThreadIDs: []string{"early", "next", "parent", "unrelated"}}
	r.observeChildren(c, item)
	r.observeChildren(c, item)
	event("next", "turn/started", "next", "inProgress")
	event("next", "turn/completed", "old", "completed")
	list := issue(t, m, "background-list", q.ID, Request{})
	if len(list.Jobs) != 2 || list.Threads[0].NativeChildren != 1 || list.Threads[0].Status != turn.Running {
		t.Fatal(list)
	}
	for _, b := range list.Jobs {
		if b.Native == "early" && !b.ended() || b.Native == "next" && b.ended() {
			t.Fatal(b)
		}
	}
	server.childFrame("next", cx.Frame{Method: "item/completed", Params: raw(fields{"turnId": "next", "item": fields{"type": "agentMessage", "text": "separate body"}})})
	event("next", "turn/completed", "next", "completed")
	event("next", "turn/completed", "next", "failed")
	list = issue(t, m, "background-list", q.ID, Request{})
	if len(list.Jobs) != 2 || list.Threads[0].NativeChildren != 0 {
		t.Fatal(list)
	}
	for _, b := range list.Jobs {
		if !b.ended() || b.State != "completed" || b.Report != "" {
			t.Fatal(b)
		}
		if b.Native == "next" {
			view := issue(t, m, "background-read", q.ID, Request{Decision: b.ID})
			if view.Jobs[0].Report != "separate body" {
				t.Fatal(view)
			}
		}
	}
	if read := issue(t, m, "read", q.ID, Request{}); strings.Contains(read.Text, "separate body") {
		t.Fatal("child leaked into parent")
	}
	issue(t, m, "stop", q.ID, Request{Run: q.Run})
}
func TestBackgroundShellFixture(t *testing.T) {
	if os.Args[len(os.Args)-1] != "background-fixture" {
		t.Skip("subprocess")
	}
	time.Sleep(8 * time.Second)
	os.Exit(0)
}

func TestExplicitBackgroundWaitReleaseAndScopedCancellation(t *testing.T) {
	m := claudeFixture(t)
	item := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "stay running"})
	awaitReview(t, m, item.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	exe, _ := os.Executable()
	wait := true
	q := Request{Run: item.RunID, Value: &wait, Options: Options{Mode: "shell", Token: "shell", Until: time.Now().Add(time.Minute).UnixMilli(), Command: []string{exe, "-test.run=TestBackgroundShellFixture", "background-fixture"}}}
	job := issue(t, m, "background-start", item.ID, q)
	if next := issue(t, m, "background-start", item.ID, q); !next.Replayed || next.RequestID != job.RequestID {
		t.Fatal(next)
	}
	issue(t, m, "steer", item.ID, Request{Run: item.RunID, Prompt: "finish"})
	complete(t, m, item.ID, item.RunID)
	waitQ := Request{Run: item.RunID, Options: Options{Settled: true, Timeout: 25}}
	if res := issue(t, m, "wait", item.ID, waitQ); !res.Timeout {
		t.Fatal(res)
	}
	op := Request{Decision: job.RequestID, Run: item.RunID, Options: Options{Mode: "input"}}
	issue(t, m, "background-update", item.ID, op)
	if res := issue(t, m, "wait", item.ID, waitQ); res.Reason != "needs_input" || res.RequestID != job.RequestID {
		t.Fatal(res)
	}
	wait = false
	op.Value = &wait
	op.Mode = "running"
	issue(t, m, "background-update", item.ID, op)
	if res := issue(t, m, "wait", item.ID, waitQ); res.Timeout || res.Status != turn.Completed {
		t.Fatal(res)
	}
	follow := issue(t, m, "send", item.ID, Request{Prompt: "stay running"})
	awaitReview(t, m, item.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	if control(m, "background-stop", item.ID, Request{Run: follow.RunID, Decision: job.RequestID}).Error == "" {
		t.Fatal("later execution cancelled old job")
	}
	issue(t, m, "background-stop", item.ID, op)
	until := time.Now().Add(4 * time.Second)
	for {
		job := issue(t, m, "background-read", item.ID, op)
		if job.Status != turn.Running || job.RunID != follow.RunID {
			t.Fatal("stopped unrelated turn")
		}
		if job.Jobs[0].State == "stopped" || job.Jobs[0].State == "unknown" {
			break
		}
		if time.Now().After(until) {
			t.Fatal(job)
		}
		time.Sleep(10 * time.Millisecond)
	}
	issue(t, m, "stop", item.ID, Request{Run: follow.RunID})
}
