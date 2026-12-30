package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/orchestration"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func submitTask(t *testing.T, r *run, key, task, options string) fields {
	t.Helper()
	res, err := r.parentTool("mimori_delegate", map[string]string{"requestId": key, "task": task, "options": options})
	if err != nil {
		t.Fatal(err)
	}
	return res
}
func waitTask(t *testing.T, r *run, task fields) fields {
	t.Helper()
	result, err := r.waitChild(t.Context(), task["taskId"].(string), 4*time.Second)
	if err != nil || result["timeout"] != nil {
		t.Fatal(result, err)
	}
	return result
}

func TestSiblingCollectionAndDelivery(t *testing.T) {
	r := reviewParent(t)
	for _, bad := range []string{`{"plan":false}`, `{"access":"auto"}`, `{"role":"review","target":"missing"}`, `{"cwd":"/"}`, `{"model":"bad model"}`} {
		if _, err := r.parentTool("mimori_delegate", map[string]string{"requestId": "x", "task": "not sent", "options": bad}); err == nil {
			t.Fatal("allowed unsafe option", bad)
		}
	}
	tasks := []fields{}
	for _, key := range []string{"first", "second", "third"} {
		tasks = append(tasks, submitTask(t, r, key, "review/done", `{"role":"review"}`))
	}
	for _, v := range tasks {
		if got := waitTask(t, r, v); got["state"] != orchestration.Completed {
			t.Fatal(got)
		}
	}
	q := map[string]string{"taskId": tasks[0]["taskId"].(string)}
	item := issue(t, r.manager, "task", r.key.Thread, Request{Decision: q["taskId"]})
	if item.Task["report"] != "the review report" || item.Task["reference"] != r.provider+"/"+r.key.Thread+"/"+q["taskId"] {
		t.Fatal(item.Task)
	}
	if control(r.manager, "task", tasks[1]["threadId"].(string), Request{Decision: q["taskId"]}).Error == "" {
		t.Fatal("different parent resolved a private report")
	}
	if got, err := r.parentTool("mimori_review_result", q); err != nil || got["report"] != "the review report" {
		t.Fatal(got, err)
	}
	finishParent(t, r)
	snapshot := awaitReview(t, r.manager, r.s.ID, func(s Summary, _ Response) bool {
		return s.Status == turn.Completed && s.UnreadReports == 0 && s.ActiveChildren == 0
	})
	if strings.Count(snapshot.Text, "[Review returned]") != 1 {
		t.Fatalf("wanted one batch: %s", snapshot.Text)
	}
	saved, err := orchestration.List(r.stateRoot(), r.provider)
	if err != nil || len(saved) != 3 || saved[0].Delivery != orchestration.Collected || saved[1].Delivery != orchestration.Delivered || saved[1].Resume != saved[2].Resume || saved[1].Resume.Turn == "" {
		t.Fatalf("group: %+v %v", saved, err)
	}
	cold, err := load(filepath.Dir(r.file), r.provider)
	if err != nil || cold.reviewWarning != "" || len(cold.threads[r.s.ID].children) != 3 {
		t.Fatal(err, cold.reviewWarning)
	}
}

func TestGrandchildQuestionDelaysResult(t *testing.T) {
	r := reviewParent(t)
	child := submitTask(t, r, "child", "stay running", `{"role":"implementation","title":"worker"}`)
	id := child["threadId"].(string)
	awaitReview(t, r.manager, id, func(s Summary, _ Response) bool { return s.CanSteer && s.Native != "" })
	r.Lock()
	sub := r.threads[id].active
	r.Unlock()
	question := submitTask(t, sub, "question", "review/ask", `{"role":"review"}`)
	if got := waitTask(t, sub, question); got["questions"] != 1 {
		t.Fatal(got)
	}
	q := map[string]string{"taskId": question["taskId"].(string)}
	if _, err := r.parentTool("mimori_task_questions", q); err == nil {
		t.Fatal("foreign parent saw questions")
	}
	open, err := sub.parentTool("mimori_task_questions", q)
	if err != nil || len(open["pending"].([]Approval)) != 1 {
		t.Fatal(open, err)
	}
	q["decision"] = open["pending"].([]Approval)[0].ID
	q["answers"] = `{"mimori-review-answer":["blue"]}`
	if _, err := sub.parentTool("mimori_task_answer", q); err != nil {
		t.Fatal(err)
	}
	if _, err := sub.parentTool("mimori_task_answer", q); err == nil {
		t.Fatal("answered twice")
	}
	waitTask(t, sub, question)
	finishParent(t, sub)
	if result := waitTask(t, r, child); result["state"] != orchestration.Completed || result["runId"] == result["resultRun"] {
		t.Fatal(result)
	}
	finishParent(t, r)
	end := awaitReview(t, r.manager, r.s.ID, func(s Summary, _ Response) bool { return s.Status == turn.Completed && s.ReviewDelivery == "delivered" })
	if strings.Count(end.Text, "[Review returned]") != 1 {
		t.Fatal(end.Text)
	}
}

func TestTaskWaitDoesNotSpendTheReceipt(t *testing.T) {
	r := reviewParent(t)
	child := submitTask(t, r, "human", "approve", `{"role":"test"}`)
	id := child["taskId"].(string)
	result := waitTask(t, r, child)
	if result["questions"] != 0 || result["approvals"] != 1 {
		t.Fatal(result)
	}
	open, err := r.parentTool("mimori_task_questions", map[string]string{"taskId": id})
	if err != nil || len(open["pending"].([]Approval)) != 0 {
		t.Fatal(open, err)
	}
	row := r.handle(Request{Provider: r.provider, Op: "list", ID: child["threadId"].(string)})
	if _, err := r.parentTool("mimori_task_answer", map[string]string{"taskId": id, "decision": row.Pending[0].ID, "answers": "{}"}); err == nil {
		t.Fatal("model approved an action")
	}
	if res := r.handle(Request{Provider: r.provider, Op: "allow", ID: row.ID, Run: reviewSummary(row, row.ID).Run, Decision: row.Pending[0].ID}); res.Error != "" {
		t.Fatal(res.Error)
	}
	if waitTask(t, r, child)["delivery"] != orchestration.Ready {
		t.Fatal("observation consumed result")
	}
	live := submitTask(t, r, "timeout", "stay running", "{}")
	awaitReview(t, r.manager, live["threadId"].(string), func(s Summary, _ Response) bool { return s.CanSteer && s.Native != "" })
	if v, err := r.waitChild(t.Context(), live["taskId"].(string), time.Millisecond); err != nil || v["timeout"] != true {
		t.Fatal(v, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.waitChild(ctx, live["taskId"].(string), time.Second); err == nil {
		t.Fatal("uncancellable wait")
	}
	if _, err := r.parentTool("mimori_review_cancel", map[string]string{"taskId": live["taskId"].(string)}); err != nil {
		t.Fatal(err)
	}
	if waitTask(t, r, live)["state"] != orchestration.Cancelled {
		t.Fatal("failed to stop")
	}
}

func TestDelegateWorktreeAndFollowUp(t *testing.T) {
	path := os.Getenv("PATH")
	r := reviewParent(t)
	t.Setenv("PATH", os.Getenv("PATH")+":"+path)
	r.Lock()
	cwd := r.s.Cwd
	r.Unlock()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "base"}} {
		c := exec.Command("git", args...)
		c.Dir = cwd
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
	}
	first := submitTask(t, r, "impl", "work", `{"role":"implementation","isolation":"worktree"}`)
	got := waitTask(t, r, first)
	if got["state"] != orchestration.Completed || got["workspace"] == "" || got["workspace"] == cwd || got["base"] == "" {
		t.Fatal(got)
	}
	q := map[string]string{"taskId": got["taskId"].(string)}
	if data, err := r.parentTool("mimori_review_result", q); err != nil || data["report"] != "reply:work" {
		t.Fatal(data, err)
	}
	opts := string(raw(fields{"previous": got["taskId"]}))
	next := submitTask(t, r, "follow", "new task", opts)
	if v := waitTask(t, r, next); v["threadId"] != got["threadId"] || v["taskId"] == got["taskId"] || v["state"] != orchestration.Completed || v["base"] != got["base"] {
		t.Fatal(v)
	}
	if id := submitTask(t, r, "follow", "new task", opts)["taskId"]; id != next["taskId"] {
		t.Fatal("follow-up retried")
	}
	if _, err := r.parentTool("mimori_delegate", map[string]string{"requestId": "duplicate", "options": opts, "task": "late"}); err == nil {
		t.Fatal("stale task accepted")
	}
	finishParent(t, r)
	awaitReview(t, r.manager, r.s.ID, func(s Summary, _ Response) bool { return s.Status == turn.Completed && s.ReviewDelivery == "delivered" })
	cold, err := load(filepath.Dir(r.file), r.provider)
	if err != nil || cold.reviewWarning != "" || len(cold.threads) != 2 {
		t.Fatal(err, cold.reviewWarning)
	}
}

func TestCrossProviderRoles(t *testing.T) {
	for _, parent := range []string{"codex", "claude-code"} {
		t.Run(parent, func(t *testing.T) {
			sdk := claudeFixture(t)
			claudePath := os.Getenv("PATH")
			installCodexFixture(t)
			t.Setenv("PATH", os.Getenv("PATH")+":"+claudePath)
			m := sdk
			if parent == "codex" {
				m = reviewManager(t, parent)
				t.Cleanup(m.close)
			}
			q := m.handle(Request{Provider: parent, Op: "send", Cwd: t.TempDir(), Prompt: "stay running"})
			awaitReview(t, m, q.ID, func(s Summary, _ Response) bool { return s.Native != "" && s.CanSteer })
			m.Lock()
			r := m.threads[q.ID].active
			m.Unlock()
			for _, target := range []string{"codex", "claude-code"} {
				task := submitTask(t, r, target, "plan", string(raw(fields{"target": target, "role": "test", "plan": true})))
				if result := waitTask(t, r, task); result["state"] != orchestration.Completed || result["target"] != target {
					t.Fatal(result)
				}
				if _, err := r.parentTool("mimori_review_result", map[string]string{"taskId": task["taskId"].(string)}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.parentTool("mimori_delegate", map[string]string{"requestId": "miss", "task": "plan", "options": `{"target":"codex","model":"not-a-model"}`}); err == nil {
				t.Fatal("model typo accepted")
			}
		})
	}
}

func TestDelegatedReportAndUnrelatedContinuation(t *testing.T) {
	out := fields{}
	addReport(out, `{"summary":"修正済み","evidence":["a.go:12"],"changes":["a.go"],"tests":["go test ./... passed"]}`)
	if out["summary"] != "修正済み" || len(out["tests"].([]string)) != 1 || out["changes"].([]string)[0] != "a.go" {
		t.Fatal(out)
	}
	out = fields{}
	addReport(out, "plain response")
	if _, ok := out["tests"]; ok || out["summary"] != "plain response" {
		t.Fatal(out)
	}
	r := reviewParent(t)
	task := submitTask(t, r, "helper", "work", `{"role":"implementation"}`)
	done := waitTask(t, r, task)
	target := done["threadId"].(string)
	if done["finalRun"] != done["resultRun"] {
		t.Fatal(done)
	}
	original, err := r.parentTool("mimori_review_result", map[string]string{"taskId": done["taskId"].(string)})
	if err != nil || original["summary"] != "reply:work" {
		t.Fatal(original, err)
	}
	replacement := issue(t, r.manager, "send", target, Request{Prompt: "third party", History: true})
	complete(t, r.manager, target, replacement.RunID)
	if _, err = r.parentTool("mimori_delegate", map[string]string{"requestId": "after", "task": "stale", "options": string(raw(fields{"previous": task["taskId"]}))}); err == nil {
		t.Fatal("follow-up adopted an unrelated conversation")
	}
	v := issue(t, r.manager, "task", r.s.ID, Request{Decision: task["taskId"].(string)})
	if v.Task["report"] != "reply:work" || v.Task["resultRun"] == replacement.RunID {
		t.Fatal(v.Task)
	}
}
func TestFamilyStopAfterChildReplyAndPendingBackground(t *testing.T) {
	parent := reviewParent(t)
	item := submitTask(t, parent, "job", "stay running", `{"role":"test"}`)
	id := item["threadId"].(string)
	awaitReview(t, parent.manager, id, func(s Summary, _ Response) bool { return s.CanSteer })
	stopped := make(chan bool, 2)
	unrelated := make(chan bool, 2)
	parent.Lock()
	child := parent.threads[id]
	sub := child.active
	child.background = map[string]*tracked{
		"current":  {Background: Background{ID: "current", Kind: "monitor", Run: sub.key.Turn, Wait: true, State: "running"}, stop: func() error { stopped <- true; return nil }},
		"previous": {Background: Background{ID: "previous", Kind: "monitor", Run: "old", State: "running"}, stop: func() error { unrelated <- true; return nil }},
	}
	parent.Unlock()
	finishParent(t, sub)
	awaitReview(t, parent.manager, id, func(s Summary, _ Response) bool { return s.Status == turn.Completed && s.WaitingJobs == 1 })
	finishParent(t, parent)
	awaitReview(t, parent.manager, parent.s.ID, func(s Summary, _ Response) bool { return s.Status == turn.Completed && s.ActiveChildren == 1 })
	q := Request{Run: parent.key.Turn}
	parent.Lock()
	child.Registration = "foreign"
	parent.Unlock()
	if control(parent.manager, "stop-tree", parent.s.ID, q).Error == "" {
		t.Fatal("foreign authority accepted")
	}
	parent.Lock()
	child.Registration = parent.s.Registration
	parent.Unlock()
	reply := issue(t, parent.manager, "stop-tree", parent.s.ID, q)
	if reply.Threads[0].WakeEpoch == 0 {
		t.Fatal("watch not disarmed")
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("monitor not stopped")
	}
	select {
	case <-unrelated:
		t.Fatal("previous job stopped")
	default:
	}
	parent.Lock()
	if child.review.State != orchestration.Stopping {
		parent.Unlock()
		t.Fatal("cancellation prematurely confirmed")
	}
	child.background["current"].State = "stopped"
	parent.backgroundChanged(child)
	state := child.review.State
	parent.Unlock()
	if state != orchestration.Cancelled {
		t.Fatal(state)
	}
}

func TestPurgeKeepsClosedTaskIdentityWithoutReusingResults(t *testing.T) {
	r := reviewParent(t)
	task := submitTask(t, r, "work", "work", `{"role":"implementation"}`)
	done := waitTask(t, r, task)
	m, parent, child, ref := r.manager, r.key.Thread, done["threadId"].(string), done["taskId"].(string)
	childReq := Request{Options: Options{Expected: done["finalRun"].(string)}}
	if got := control(m, "purge", child, childReq); got.Error == "" {
		t.Fatal("lost a pending report")
	}
	if _, err := r.parentTool("mimori_review_result", map[string]string{"taskId": ref}); err != nil {
		t.Fatal(err)
	}
	finishParent(t, r)
	complete(t, m, parent, r.key.Turn)

	// A stray native ID still fails closed until this exact receipt was cleared.
	m.Lock()
	s := m.threads[parent]
	original := s.Native
	s.Native = "foreign"
	m.checkpoint()
	m.Unlock()
	dir := filepath.Dir(m.file)
	cold, err := load(dir, m.provider)
	if err != nil || cold.reviewWarning == "" {
		t.Fatal("foreign identity accepted", err)
	}
	m.Lock()
	s.Native = original
	m.checkpoint()
	m.Unlock()
	issue(t, m, "purge", child, childReq)
	issue(t, m, "purge", parent, Request{Options: Options{Expected: r.key.Turn}})
	cold, err = load(dir, m.provider)
	if err != nil || cold.reviewWarning != "" || cold.threads[parent].Native != "" || cold.threads[child].Native != "" {
		t.Fatal("lost reset", err, cold)
	}
	for _, id := range []string{parent, child} {
		next := issue(t, m, "send", id, Request{Prompt: "new conversation"})
		complete(t, m, id, next.RunID)
	}
	cold, err = load(dir, m.provider)
	if err != nil || cold.reviewWarning != "" {
		t.Fatal("failed to restore", err, cold)
	}
	item := issue(t, cold, "task", parent, Request{Decision: ref})
	if item.Task["cleared"] != true || item.Task["report"] != nil || cold.threads[parent].family.Turn != "" {
		t.Fatal(item.Task)
	}
	v := cold.threads[parent].children[0].Review
	v.State = orchestration.Running
	if cold.threads[parent].retired(v) {
		t.Fatal("retired a live receipt")
	}
}
