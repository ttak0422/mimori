package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func steerFixture(t *testing.T, provider string) (*manager, Request) {
	t.Helper()
	var m *manager
	if provider == "codex" {
		installCodexFixture(t)
		var err error
		m, err = load(t.TempDir(), provider)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.close)
	} else {
		m = claudeFixture(t)
	}
	res := m.handle(Request{Provider: provider, Op: "send", Prompt: "stay running", Cwd: filepath.Dir(m.file), History: true})
	if res.Error != "" {
		t.Fatal(res)
	}
	q := Request{Provider: provider, ID: res.ID, Run: res.Threads[0].Run, Op: "list"}
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if res = m.handle(q); res.Threads[0].CanSteer {
			q.Op = "steer"
			return m, q
		}
	}
	t.Fatal(res)
	return nil, Request{}
}

func TestSteerReceipts(t *testing.T) {
	for _, provider := range []string{"codex", "claude-code"} {
		t.Run(provider, func(t *testing.T) {
			m, q := steerFixture(t, provider)
			q.Prompt = "rejected"
			if got := m.handle(q); !strings.Contains(got.Error, "unsupported correction") {
				t.Fatal(got)
			}
			q.Prompt = "実装を中断せず方針変更"
			got := m.handle(q)
			if got.Error != "" || strings.Contains(got.Text, "rejected") || strings.Count(got.Text, q.Prompt) != 1 {
				t.Fatal("expected only the acknowledged correction", got)
			}
			if provider == "codex" {
				stop := Request{Provider: provider, ID: q.ID, Op: "stop", Run: q.Run}
				if res := m.handle(stop); res.Error != "" {
					t.Fatal(res)
				}
			}
			m.turns.Wait()
			s := m.threads[q.ID]
			if s.Result != q.Run || strings.Contains(s.recorded.String(), q.Prompt) || !strings.Contains(s.recorded.String(), "stay running") {
				t.Fatal("steer started another turn or ignored history opt-out", s)
			}
			if res := m.handle(q); res.Error == "" {
				t.Fatal("steered a completed turn")
			}
		})
	}
}

func TestSteerQueuedUnconfirmedPauses(t *testing.T) {
	m, q := steerFixture(t, "codex")
	q.Op = "queue"
	for _, text := range []string{"first", "unconfirmed", "last"} {
		q.Prompt = text
		res := m.handle(q)
		if res.Error != "" {
			t.Fatal(res)
		}
		if text == "unconfirmed" {
			q.Decision = res.Queue[1].ID
		}
	}
	q.Op, q.Prompt = "steer-queued", ""
	if res := m.handle(q); res.Error != errUnconfirmed.Error() {
		t.Fatal(res)
	}
	m.turns.Wait()
	q.Op = "list"
	res := m.handle(q)
	if res.Threads[0].Status != turn.Completed || res.Threads[0].CanSteer || len(res.Queue) != 3 ||
		res.Queue[1].ID != q.Decision || strings.Contains(res.Text, "unconfirmed") {
		t.Fatal("invalid receipt consumed or auto-dispatched a queued prompt", res)
	}
}

func TestSteerQueuedReservation(t *testing.T) {
	r, q := queuedRun(t)
	ch := r.enableSteering()
	r.s.keep = true
	q.History = true
	res := r.handle(q)
	q.Op, q.Decision, q.Prompt = "steer-queued", res.Queue[0].ID, ""
	done := make(chan Response, 1)
	go func() { done <- r.handle(q) }()
	var p *steer
	select {
	case p = <-ch:
	case <-time.After(time.Second):
		t.Fatal("did not dispatch")
	}
	if !r.dispatchSteer(p) {
		t.Fatal("not live")
	}
	if res := r.handle(q); res.Error == "" {
		t.Fatal("allowed repeat")
	}
	edit := q
	edit.Op = "unqueue"
	if res := r.handle(edit); res.Error == "" {
		t.Fatal("removed reserved item")
	}
	r.acknowledgeSteer(p.id, nil)
	r.acknowledgeSteer(p.id, nil)
	res = <-done
	if len(res.Queue) != 0 || res.Error != "" || strings.Count(r.s.recorded.String(), "pending") != 1 {
		t.Fatal(res)
	}
	if res := r.handle(q); res.Error == "" {
		t.Fatal("stale queue selection")
	}
}

func TestSteerGuards(t *testing.T) {
	r, q := queuedRun(t)
	q.Op = "steer"
	reject := func(q Request) {
		t.Helper()
		if got := r.handle(q); got.Error == "" || r.steering != nil {
			t.Fatal(q, got)
		}
	}
	reject(q) // before native turn confirmation
	r.enableSteering()
	other, plan := "other", true
	for _, change := range []func(*Request){
		func(q *Request) { q.ID = "" }, func(q *Request) { q.Run = "old" },
		func(q *Request) { q.Prompt = " " }, func(q *Request) { q.Prompt = strings.Repeat("x", 65537) },
		func(q *Request) { q.Model = &other }, func(q *Request) { q.Plan = &plan },
		func(q *Request) { q.PreviousModel = &other }, func(q *Request) { q.Effort = &other },
	} {
		bad := q
		change(&bad)
		reject(bad)
	}
	queue := q
	queue.Op, queue.Plan = "queue", &plan
	held := r.handle(queue)
	queue.Op, queue.Prompt, queue.Decision = "steer-queued", "", held.Queue[0].ID
	reject(queue)
	r.s.Status = turn.Waiting
	reject(q)
	r.s.Status = turn.Running
	if err := os.Rename(r.s.Cwd, r.s.Cwd+".old"); err != nil {
		t.Fatal(err)
	}
	reject(q)
}
