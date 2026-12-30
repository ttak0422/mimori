package runtime

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/orchestration"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Open the gate only after all simulated clients are waiting. The assertions
// below intentionally don't depend on which goroutine wins.
func raceClients(n int, action func(int)) {
	var ready, done sync.WaitGroup
	ready.Add(n)
	start := make(chan struct{})
	for i := range n {
		done.Go(func() { ready.Done(); <-start; action(i) })
	}
	ready.Wait()
	close(start)
	done.Wait()
}

func TestContendedPromotionOrEdit(t *testing.T) {
	m := claudeFixture(t)
	for i := range 4 {
		first := issue(t, m, "launch", "", Request{Prompt: "stay running", Cwd: t.TempDir()})
		id := first.ID
		awaitReview(t, m, id, func(s Summary, _ Response) bool { return s.CanSteer })
		next := issue(t, m, "queue", id, Request{Prompt: "old", History: true})
		issue(t, m, "stop", id, Request{Run: first.RunID})
		if r := issue(t, m, "wait", id, Request{Run: first.RunID, Options: Options{Timeout: 4000}}); r.Status != turn.Interrupted {
			t.Fatal(r)
		}
		before := issue(t, m, "queue-list", id, Request{})
		ticket := before.QueueVersions[next.RequestID]
		if ticket == "" {
			t.Fatal("missing version")
		}
		req := Request{Decision: next.RequestID, Options: Options{Expected: ticket}}
		var edit, send Response
		raceClients(2, func(j int) {
			if j == i%2 {
				q := req
				q.Prompt = "new"
				edit = control(m, "queue-edit", id, q)
			} else {
				send = control(m, "resume-queue", id, req)
			}
		})
		if (edit.Error == "") == (send.Error == "") {
			t.Fatalf("edit %q, resume %q", edit.Error, send.Error)
		}
		expected := "old"
		if edit.Error == "" {
			expected = "new"
			if r := m.handle(Request{Op: "resume-queue", Provider: m.provider, ID: id, Decision: req.Decision, Options: req.Options}); r.Error == "" {
				t.Fatal("stale editor advanced changed prompt")
			}
			req.Expected = digest(edit.Queue[0])
			send = issue(t, m, "resume-queue", id, req)
		}
		if send.RunID != next.RunID {
			t.Fatal(send.RunID, next.RunID)
		}
		complete(t, m, id, send.RunID)
		history := issue(t, m, "history", id, Request{})
		if len(history.Records) != 2 || history.Records[1].Input != expected {
			t.Fatal(history.Records)
		}
	}
}

func TestSiblingQuestionsAndCompetingReaders(t *testing.T) {
	r := reviewParent(t)
	const n = 3
	var args [n]map[string]string
	var tasks [n]fields
	for i := range n {
		tasks[i] = submitTask(t, r, fmt.Sprintf("child%d", i), "review/ask", `{"role":"review"}`)
	}
	for i, item := range tasks {
		if v := waitTask(t, r, item); v["questions"] != 1 {
			t.Fatal(v)
		}
		a := map[string]string{"taskId": item["taskId"].(string)}
		pending, err := r.parentTool("mimori_task_questions", a)
		if err != nil {
			t.Fatal(err)
		}
		a["decision"] = pending["pending"].([]Approval)[0].ID
		a["answers"] = `{"mimori-review-answer":["green"]}`
		args[i] = a
	}
	var allowed, reports [n * 2]bool
	raceClients(n*2, func(i int) {
		_, e := r.parentTool("mimori_task_answer", args[i%n])
		allowed[i] = e == nil
	})
	for i, item := range tasks {
		if allowed[i] == allowed[i+n] {
			t.Fatal("answer was lost or duplicated", allowed)
		}
		if got := waitTask(t, r, item); got["state"] != orchestration.Completed {
			t.Fatal(got)
		}
	}
	raceClients(n*2, func(i int) {
		answer, err := r.parentTool("mimori_review_result", map[string]string{"taskId": args[i%n]["taskId"]})
		if err != nil {
			t.Error(err)
			return
		}
		reports[i] = answer["report"] == "the review report"
	})
	for i := range n {
		if reports[i] == reports[i+n] {
			t.Fatal("report was lost or duplicated", reports)
		}
	}
	finishParent(t, r)
	complete(t, r.manager, r.key.Thread, r.key.Turn)
	snapshot := r.handle(Request{Op: "list", ID: r.key.Thread, Provider: r.provider})
	if strings.Contains(snapshot.Text, "[Review returned]") || reviewSummary(snapshot, r.key.Thread).UnreadReports != 0 {
		t.Fatal("duplicate delivery", snapshot.Text)
	}
}

func TestCancellationRacingLastAnswer(t *testing.T) {
	r := reviewParent(t)
	child := submitTask(t, r, "racing", "review/ask", `{"role":"review"}`)
	if got := waitTask(t, r, child); got["questions"] != 1 {
		t.Fatal(got)
	}
	task := child["taskId"].(string)
	pending, err := r.parentTool("mimori_task_questions", map[string]string{"taskId": task})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]string{"taskId": task, "decision": pending["pending"].([]Approval)[0].ID, "answers": `{"mimori-review-answer":["green"]}`}
	raceClients(2, func(i int) {
		if i == 0 {
			_, _ = r.parentTool("mimori_task_answer", args)
		} else {
			if _, err := r.parentTool("mimori_review_cancel", map[string]string{"taskId": task}); err != nil {
				t.Error(err)
			}
		}
	})
	awaitReview(t, r.manager, r.key.Thread, func(s Summary, _ Response) bool { return s.ActiveChildren == 0 && s.PendingChildren == 0 })
	if _, err := r.parentTool("mimori_task_answer", args); err == nil {
		t.Fatal("stale decision accepted")
	}
	first, err := r.parentTool("mimori_review_result", map[string]string{"taskId": task})
	if err != nil {
		t.Fatal(err)
	}
	switch first["state"] {
	case orchestration.Cancelled, orchestration.Interrupted:
		if first["report"] != nil {
			t.Fatal(first)
		}
	case orchestration.Completed:
		// A provider may confirm completion just after cancellation was
		// accepted. Suppress the wake in that order, but keep the result
		// available to the operator on the original task.
		if first["delivery"] == orchestration.Held {
			if first["report"] != nil {
				t.Fatal("held item woke the parent", first)
			}
			saved := issue(t, r.manager, "task", r.key.Thread, Request{Decision: task})
			if saved.Task["report"] != "the review report" {
				t.Fatal("late result lost", saved.Task)
			}
		} else if first["report"] != "the review report" || first["delivery"] != orchestration.Collected {
			t.Fatal(first)
		}
	default:
		t.Fatal(first)
	}
	if again, err := r.parentTool("mimori_review_result", map[string]string{"taskId": task}); err != nil || again["report"] != nil || again["state"] != first["state"] {
		t.Fatal(again, err)
	}
	finishParent(t, r)
	complete(t, r.manager, r.key.Thread, r.key.Turn)
}

func TestQuestionQueryAndScopedReplyExcludePrivatePrompts(t *testing.T) {
	r := reviewParent(t)
	run, id := r.key.Turn, r.key.Thread
	m := r.manager
	permit, _ := r.ask("permission")
	secret, _ := r.askQuestion("private form", []Question{{ID: "s", Text: "PIN", Secret: true}})
	ask, out := r.askQuestion("public", []Question{{ID: "c", Text: "pick", Options: []string{"a", "b"}, Multi: true}})
	if permit == "" || secret == "" || ask == "" {
		t.Fatal("registration failed")
	}
	r.Lock()
	scope := &ThreadScope{Project: r.s.Project, Directory: r.s.Cwd, DirectoryID: r.s.cwdID, Except: "other"}
	r.Unlock()
	list := issue(t, m, "questions", id, Request{Run: run})
	if len(list.Pending) != 1 || list.Pending[0].ID != ask || !list.Pending[0].Questions[0].Multi {
		t.Fatal(list)
	}
	for _, ticket := range []string{secret, permit, "stale"} {
		q := Request{Run: run, Decision: ticket, Options: Options{Scope: scope}, Answers: map[string][]string{"s": {"no"}}}
		if control(m, "questions", id, q).Error == "" || control(m, "answer", id, q).Error == "" {
			t.Fatal("exposed local request", ticket)
		}
	}
	query := Request{Run: run, Decision: ask, Options: Options{Scope: scope}}
	if len(issue(t, m, "questions", id, query).Pending) != 1 {
		t.Fatal("question unavailable")
	}
	if control(m, "answer", id, query).Error == "" {
		t.Fatal("accepted empty answer")
	}
	query.Answers = map[string][]string{"c": {"b"}}
	issue(t, m, "answer", id, query)
	if (<-out)["c"][0] != "b" || control(m, "questions", id, query).Error == "" || len(issue(t, m, "status", id, Request{}).Pending) != 2 {
		t.Fatal("lost another prompt")
	}
	r.expire(permit)
	r.expire(secret)
	finishParent(t, r)
	complete(t, m, id, run)
}
