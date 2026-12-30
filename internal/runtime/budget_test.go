package runtime

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func setTaskLimits(t *testing.T, r *run, limits fields) {
	t.Helper()
	if err := state.WriteJSON(filepath.Join(r.stateRoot(), "policy.json"), limits); err != nil {
		t.Fatal(err)
	}
}
func waitingWorker(t *testing.T, r *run, key string) (*run, fields) {
	t.Helper()
	task := submitTask(t, r, key, "stay running", `{"role":"implementation"}`)
	id := task["threadId"].(string)
	awaitReview(t, r.manager, id, func(s Summary, _ Response) bool { return s.CanSteer && s.Native != "" })
	r.Lock()
	defer r.Unlock()
	return r.threads[id].active, task
}
func TestDelegationCapacityHandsOffSingleSlot(t *testing.T) {
	root := reviewParent(t)
	setTaskLimits(t, root, fields{"Depth": 2, "Parallel": 1, "Total": 3})
	reject := func(owner *run, want string) {
		t.Helper()
		_, err := owner.parentTool("mimori_delegate", map[string]string{"requestId": "extra", "task": "stay running", "options": "{}"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("wanted %q, got %v", want, err)
		}
	}
	worker, first := waitingWorker(t, root, "one")
	reject(root, "concurrency")
	leaf, result := waitingWorker(t, worker, "two")
	reject(leaf, "depth")
	reject(root, "concurrency")
	reject(worker, "concurrency")
	if retry := submitTask(t, root, "one", "stay running", `{"role":"implementation"}`); retry["taskId"] != first["taskId"] {
		t.Fatal(retry)
	}
	finishParent(t, leaf)
	waitTask(t, worker, result)
	finishParent(t, worker)
	waitTask(t, root, first)
	third := submitTask(t, root, "three", "report", `{"role":"review"}`)
	waitTask(t, root, third)
	reject(root, "budget")
	finishParent(t, root)
}

func TestDelegatedUsageAndDeadline(t *testing.T) {
	for _, why := range []string{"delegated token budget reached", "delegated run timed out"} {
		t.Run(why, func(t *testing.T) {
			root := reviewParent(t)
			setTaskLimits(t, root, fields{"Tokens": 32, "Seconds": 1})
			worker, task := waitingWorker(t, root, "test")
			if strings.Contains(why, "token") {
				for _, n := range []int64{12, 12, -3, 6, 20} {
					worker.usage(n)
				}
				s := issue(t, root.manager, "status", worker.key.Thread, Request{}).Threads[0]
				if s.UsedTokens != 20 || s.Status != turn.Running {
					t.Fatal(s)
				}
				worker.usage(32)
			}
			done := waitTask(t, root, task)
			if done["reason"] != why {
				t.Fatal(done)
			}
			worker.usage(100)
			s := issue(t, root.manager, "status", worker.key.Thread, Request{}).Threads[0]
			if s.PausedReason != why || s.Status != turn.Interrupted || s.UsedTokens > 32 {
				t.Fatal(s)
			}
			finishParent(t, root)
		})
	}
}

func TestConcurrentDelegationRetryAtCapacity(t *testing.T) {
	m, cwd := gitFixture(t)
	first := issue(t, m, "launch", "", Request{Cwd: cwd, Prompt: "stay running"})
	awaitReview(t, m, first.ID, func(s Summary, _ Response) bool { return s.CanSteer && s.Native != "" })
	m.Lock()
	r := m.threads[first.ID].active
	m.Unlock()
	setTaskLimits(t, r, fields{"Parallel": 1, "Total": 1})
	type result struct {
		fields fields
		err    error
	}
	ready := make(chan struct{})
	replies := make(chan result, 16)
	for range cap(replies) {
		go func() {
			<-ready
			value, err := r.parentTool("mimori_delegate", map[string]string{"requestId": "same", "task": "stay running", "options": `{"role":"test"}`})
			replies <- result{value, err}
		}()
	}
	close(ready)
	var id string
	for range cap(replies) {
		got := <-replies
		current, _ := got.fields["taskId"].(string)
		if got.err != nil || current == "" || id != "" && id != current {
			t.Errorf("replay %q %q: %v", id, current, got.err)
		}
		if id == "" {
			id = current
		}
	}
	if n := len(issue(t, m, "children", first.ID, Request{}).Threads); n != 1 {
		t.Errorf("started %d children", n)
	}
	if _, err := r.parentTool("mimori_review_cancel", map[string]string{"taskId": id}); err != nil {
		t.Fatal(err)
	}
	waitTask(t, r, fields{"taskId": id})
	finishParent(t, r)
}
