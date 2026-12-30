package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTwoUnpublishedCommitReviews(t *testing.T) {
	m, dir := gitFixture(t)
	parent := issue(t, m, "launch", "", Request{Cwd: dir, Prompt: "stay running"})
	awaitReview(t, m, parent.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	m.Lock()
	r := m.threads[parent.ID].active
	m.Unlock()
	var tasks []string
	for _, role := range []string{"first", "second"} {
		v := submitTask(t, r, role, "stay running", `{"role":"implementation","isolation":"worktree"}`)
		id := v["threadId"].(string)
		view := awaitReview(t, m, id, func(s Summary, _ Response) bool { return s.CanSteer })
		row := reviewSummary(view, id)
		if row.Cwd == dir {
			t.Fatal("wrong checkout")
		}
		if err := os.WriteFile(filepath.Join(row.Cwd, "work.md"), []byte(role), 0600); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-am", role)
		c.Dir = row.Cwd
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
		issue(t, m, "steer", id, Request{Run: row.Run, Prompt: "report"})
		done := waitTask(t, r, v)
		if done["head"] == "" || done["base"] == done["head"] {
			t.Fatal(done)
		}
		tasks = append(tasks, v["taskId"].(string))
	}
	if _, err := r.parentTool("mimori_delegate", map[string]string{"task": "bad", "options": `{"role":"review","reviewTasks":["bad"]}`, "requestId": "other"}); err == nil {
		t.Fatal("unowned task")
	}
	reviewer := submitTask(t, r, "audit", "review/evidence", string(raw(fields{"role": "review", "reviewTasks": tasks})))
	done := waitTask(t, r, reviewer)
	data, err := r.parentTool("mimori_review_result", map[string]string{"taskId": done["taskId"].(string)})
	report, ok := data["report"].(string)
	if err != nil || !ok || !strings.Contains(report, "compared both patches") {
		t.Fatal(done, data, err)
	}
	finishParent(t, r)
}
