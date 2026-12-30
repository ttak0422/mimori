package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/orchestration"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func reviewParent(t *testing.T) *run {
	t.Helper()
	m := claudeFixture(t)
	model, effort, plan := "requested", "high", true
	res := m.handle(Request{Op: "send", Provider: m.provider, Prompt: "stay running", Cwd: t.TempDir(), Model: &model, Effort: &effort, Plan: &plan})
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	awaitReview(t, m, res.ID, func(s Summary, _ Response) bool { return s.CanSteer && s.ActualModel != "" })
	m.Lock()
	defer m.Unlock()
	return m.threads[res.ID].active
}

func delegate(t *testing.T, r *run, task string) map[string]string {
	t.Helper()
	args := map[string]string{"requestId": "request", "task": task}
	result, err := r.parentTool("mimori_review_start", args)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := r.parentTool("mimori_review_start", args)
	if err != nil || retry["taskId"] != result["taskId"] {
		t.Fatal("replay changed task", retry, err)
	}
	return map[string]string{"taskId": result["taskId"].(string)}
}

func finishParent(t *testing.T, r *run) {
	t.Helper()
	res := r.handle(Request{Provider: r.provider, Op: "steer", ID: r.key.Thread, Run: r.key.Turn, Prompt: "finish parent"})
	if res.Error != "" {
		t.Fatal(res.Error)
	}
}

func TestReviewDirectResultAndReplay(t *testing.T) {
	for _, direct := range []bool{false, true} {
		name := "continue"
		if direct {
			name = "collect"
		}
		t.Run(name, func(t *testing.T) {
			r := reviewParent(t)
			q := delegate(t, r, "review/done")
			snapshot := awaitReview(t, r.manager, r.key.Thread, func(s Summary, _ Response) bool { return s.ReviewDelivery == "ready" })
			if len(snapshot.Threads) != 2 {
				t.Fatal("duplicate child", snapshot)
			}
			s := reviewSummary(snapshot, r.key.Thread)
			child := reviewSummary(snapshot, s.ReviewChild)
			if child.ParentID != s.ID || !child.Plan || child.Model != s.Model || child.Effort != s.Effort || child.Reviews || child.ActualModel != "resolved-requested" {
				t.Fatalf("wrong reviewer settings: %+v", child)
			}
			if strings.Contains(snapshot.Text, "the review report") || strings.Contains(snapshot.Text, "intermediate") {
				t.Fatal("review transcript copied to parent")
			}
			read := r.handle(Request{Op: "read", Provider: r.provider, ID: child.ID, Run: child.Result})
			if read.Error != "" || reviewSummary(read, child.ID).Unread || reviewSummary(read, s.ID).ReviewDelivery != "ready" {
				t.Fatal("human read changed delivery", read)
			}
			status, err := r.parentTool("mimori_review_status", q)
			if err != nil || status["delivery"] != orchestration.Ready || status["report"] != nil {
				t.Fatal(status, err)
			}
			if _, err = r.parentTool("mimori_review_result", map[string]string{"taskId": "not-owned"}); err == nil {
				t.Fatal("foreign result accepted")
			}
			if _, err = r.parentTool("mimori_review_start", map[string]string{"requestId": "request", "task": "changed"}); err == nil {
				t.Fatal("different payload accepted")
			}
			for _, op := range []string{"send", "btw", "send-mode", "queue", "steer", "allow"} {
				if reply := r.handle(Request{Op: op, Provider: r.provider, ID: child.ID, Prompt: "forbidden"}); reply.Error == "" {
					t.Fatal("reviewer accepted", op)
				}
			}
			want := "delivered"
			if direct {
				want = "collected"
				got, err := r.parentTool("mimori_review_result", q)
				if err != nil || got["report"] != "the review report" {
					t.Fatal(got, err)
				}
				again, err := r.parentTool("mimori_review_result", q)
				if err != nil || again["report"] != nil {
					t.Fatal("double result", again, err)
				}
			}
			finishParent(t, r)
			end := awaitReview(t, r.manager, r.key.Thread, func(s Summary, _ Response) bool { return s.Status == turn.Completed && s.ReviewDelivery == want })
			if (reviewSummary(end, r.key.Thread).Result == r.key.Turn) != direct || strings.Count(end.Text, "[Review returned]") != map[bool]int{true: 0, false: 1}[direct] {
				t.Fatal("incorrect continuation", end)
			}
			if _, err := r.parentTool("mimori_review_status", q); err == nil {
				t.Fatal("expired connection reused")
			}
			if strings.Contains(string(raw(end.Threads)), "the review report") {
				t.Fatal("result in public status")
			}
		})
	}
}

func TestReviewContinuationPrecedesQueue(t *testing.T) {
	r := reviewParent(t)
	delegate(t, r, "review/ask")
	parent := r.key.Thread
	waiting := awaitReview(t, r.manager, parent, func(s Summary, _ Response) bool { return s.ReviewState == "waiting" })
	child := reviewSummary(waiting, reviewSummary(waiting, parent).ReviewChild)
	queued := r.handle(Request{Provider: r.provider, Op: "queue", ID: parent, Run: r.key.Turn, Prompt: "after review"})
	if len(queued.Queue) != 1 {
		t.Fatal(queued)
	}
	finishParent(t, r)
	awaitReview(t, r.manager, parent, func(s Summary, _ Response) bool { return s.Status == turn.Completed })
	resume := Request{Provider: r.provider, Op: "resume-queue", ID: parent, Decision: queued.Queue[0].ID}
	if got := r.handle(resume); got.Error == "" {
		t.Fatal("queued message overtook the review")
	}
	pending := r.handle(Request{Provider: r.provider, Op: "list", ID: child.ID}).Pending
	if len(pending) != 1 {
		t.Fatal("missing question")
	}
	answer := Request{Provider: r.provider, ID: child.ID, Run: child.Run, Op: "answer", Decision: pending[0].ID, Answers: map[string][]string{reviewQuestion: {"blue"}}}
	if got := r.handle(answer); got.Error != "" {
		t.Fatal(got.Error)
	}
	end := awaitReview(t, r.manager, parent, func(s Summary, res Response) bool {
		return s.Status == turn.Completed && s.Queued == 0 && strings.Contains(res.Text, "reply:after review")
	})
	if reviewSummary(end, parent).ReviewDelivery != "delivered" || strings.Count(end.Text, "[Review returned]") != 1 ||
		strings.Index(end.Text, "[Review returned]") > strings.Index(end.Text, "after review") || strings.Count(end.Text, "reply:after review") != 1 {
		t.Fatalf("unexpected follow-up order: %+v", end)
	}
}

func TestReviewContinuationLostAfterInit(t *testing.T) {
	r := reviewParent(t)
	if err := os.WriteFile(filepath.Join(r.s.Cwd, "disconnect-continuation"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	delegate(t, r, "review/done")
	awaitReview(t, r.manager, r.key.Thread, func(s Summary, _ Response) bool { return s.ReviewDelivery == "ready" })
	finishParent(t, r)
	end := awaitReview(t, r.manager, r.key.Thread, func(s Summary, _ Response) bool { return s.Status == turn.Disconnected })
	if reviewSummary(end, r.key.Thread).ReviewDelivery != "unconfirmed" || end.Draft != "" || strings.Count(end.Text, "[Review returned]") != 1 {
		t.Fatalf("misclassified interrupted delivery: %+v", end)
	}
	r.manager.close()
	reopened, err := loadThreads(filepath.Dir(r.file), r.provider, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.close)
	list := reopened.handle(Request{Op: "list", Provider: r.provider, ID: r.key.Thread})
	if s := reviewSummary(list, r.key.Thread); s.ReviewDelivery != "unconfirmed" || s.Run != "" || s.Result != reviewSummary(end, s.ID).Result {
		t.Fatalf("replayed interrupted delivery: %+v", list)
	}
}

func TestReviewStopAndHumanDecisions(t *testing.T) {
	for _, which := range []string{"tool", "child", "parent", "replaced-directory"} {
		t.Run(which, func(t *testing.T) {
			r := reviewParent(t)
			q := delegate(t, r, "review/ask")
			snapshot := awaitReview(t, r.manager, r.key.Thread, func(s Summary, _ Response) bool { return s.ReviewState == "waiting" })
			s := reviewSummary(snapshot, r.key.Thread)
			child := reviewSummary(snapshot, s.ReviewChild)
			if child.CanSteer || child.Questions != 1 || len(snapshot.Pending) != 0 || s.Questions != 0 {
				t.Fatal("misrouted human prompt", snapshot)
			}
			pending := r.handle(Request{Provider: r.provider, ID: child.ID, Op: "list"}).Pending
			if len(pending) != 1 {
				t.Fatal("question missing")
			}
			answer := Request{Provider: r.provider, ID: child.ID, Run: child.Run, Op: "answer", Decision: pending[0].ID, Answers: map[string][]string{reviewQuestion: {"blue"}}}
			bad := answer
			bad.ID, bad.Run = s.ID, s.Run
			if reply := r.handle(bad); reply.Error == "" {
				t.Fatal("answered another thread")
			}
			r.Lock()
			reviewer := r.threads[child.ID].active
			r.Unlock()
			if _, err := reviewer.parentTool("mimori_review_start", map[string]string{"requestId": "child", "task": "another"}); err == nil {
				t.Fatal("recursive reviewer")
			}
			if _, err := r.toolArguments("mimori_review_start", raw(fields{"requestId": "id", "task": "test", "cwd": "/", "allow": true})); err == nil {
				t.Fatal("routing overrides accepted")
			}
			switch which {
			case "tool":
				result, err := r.parentTool("mimori_review_cancel", q)
				if err != nil || result["state"] != orchestration.Stopping {
					t.Fatal("cancellation confused with exit", result, err)
				}
			case "parent":
				if reply := r.handle(Request{Provider: r.provider, Op: "stop", ID: s.ID, Run: s.Run}); reply.Error != "" {
					t.Fatal(reply.Error)
				}
			case "child", "replaced-directory":
				if which == "replaced-directory" {
					if err := os.Rename(s.Cwd, s.Cwd+"-moved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(s.Cwd, 0700); err != nil {
						t.Fatal(err)
					}
					if reply := r.handle(answer); !strings.Contains(reply.Error, "directory changed") {
						t.Fatal("answered in replacement directory", reply)
					}
					if _, err := r.parentTool("mimori_review_status", q); err == nil {
						t.Fatal("accepted after directory replacement")
					}
				}
				if reply := r.handle(Request{Provider: r.provider, Op: "stop", ID: child.ID, Run: child.Run}); reply.Error != "" {
					t.Fatal(reply.Error)
				}
			}
			if reply := r.handle(answer); reply.Error == "" {
				t.Fatal("answered after stop")
			}
			end := awaitReview(t, r.manager, s.ID, func(s Summary, _ Response) bool {
				return s.ReviewState == "cancelled" && (which != "parent" || s.Run == "")
			})
			if reviewSummary(end, s.ID).ReviewDelivery != "held" || reviewSummary(end, child.ID).Status != turn.Interrupted {
				t.Fatal(end)
			}
			if which != "parent" && reviewSummary(end, s.ID).Run != s.Run {
				t.Fatal("child stop stopped parent")
			}
		})
	}
}

func TestReviewRequiresConfirmedIsolation(t *testing.T) {
	// This app server accepts ordinary threads, but does not confirm
	// isolatedDynamicTools. It must never receive a reviewer turn.
	installCodexFixture(t)
	m := reviewManager(t, "codex")
	dir := t.TempDir()
	parent := m.handle(Request{Provider: m.provider, Op: "send", Prompt: "stay running", Cwd: dir})
	if parent.Error != "" {
		t.Fatal(parent.Error)
	}
	awaitReview(t, m, parent.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	m.Lock()
	r := m.threads[parent.ID].active
	m.Unlock()
	q := delegate(t, r, "must not send")
	failed := awaitReview(t, m, parent.ID, func(s Summary, _ Response) bool { return s.ReviewState == "failed" })
	child := reviewSummary(failed, reviewSummary(failed, parent.ID).ReviewChild)
	if child.Native != "" || child.Status != turn.Failed || reviewSummary(failed, parent.ID).Run != r.key.Turn {
		t.Fatalf("unexpected session state: %+v", failed)
	}
	if result, err := r.parentTool("mimori_review_result", q); err != nil || result["reason"] == nil || result["report"] != nil {
		t.Fatal("missing failure receipt", result, err)
	}
	requests, err := os.ReadFile(filepath.Join(dir, "requests"))
	if err != nil || strings.Count(string(requests), "thread/start") != 2 || strings.Count(string(requests), "turn/start") != 1 {
		t.Fatal("sent a task before confirming isolation", string(requests), err)
	}
}

func TestReviewNoReport(t *testing.T) {
	r := reviewParent(t)
	q := delegate(t, r, "review/empty")
	awaitReview(t, r.manager, r.key.Thread, func(s Summary, _ Response) bool { return s.ReviewState == "failed" })
	got, err := r.parentTool("mimori_review_result", q)
	if err != nil || got["report"] != nil || got["reason"] == nil {
		t.Fatal("invented a result from activity", got, err)
	}
}

func TestReviewCrashBeforeIndexAndColdList(t *testing.T) {
	r := reviewParent(t)
	r.Lock()
	owner := orchestration.Owner{Provider: r.provider, Project: r.s.cwdID, Native: r.s.Native, Parent: r.key}
	dir := filepath.Dir(r.file)
	r.Unlock()
	q, err := orchestration.NewReview(owner, "retry", "private-task", "requested", "high", true)
	if err != nil {
		t.Fatal(err)
	}
	c := orchestration.New(r.stateRoot())
	receipt, err := c.Apply(q)
	c.Close()
	if err != nil {
		t.Fatal(err)
	}
	r.manager.close()
	cold, err := load(dir, r.provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cold.close)
	if cold.ledger != nil {
		t.Fatal("read elected a writer")
	}
	list := cold.handle(Request{Provider: r.provider, Op: "list"})
	child := reviewSummary(list, receipt.Child.Thread)
	if child.ReviewState != "needs_input" || child.Status != turn.Disconnected || child.Run != "" || child.ReviewID != receipt.ID {
		t.Fatalf("lost receipt: %+v", list)
	}
	stored, err := orchestration.List(r.stateRoot(), r.provider)
	if err != nil || len(stored) != 1 || stored[0] != receipt {
		t.Fatal("cold list mutated receipt", stored, err)
	}
	owned, err := loadThreads(dir, r.provider, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owned.close)
	stored, err = orchestration.List(r.stateRoot(), r.provider)
	if err != nil || len(stored) != 1 || stored[0].State != orchestration.NeedsInput || stored[0].ID != receipt.ID {
		t.Fatal("missing reconciliation", stored, err)
	}
}

func TestReviewInspectionBoundaries(t *testing.T) {
	dir := t.TempDir()
	r := &run{ctx: t.Context(), s: &session{Summary: Summary{Cwd: dir}}}
	if err := r.s.checkDirectory(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("first\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"../elsewhere", "/etc/passwd", ".git/config", "outside/example", "x/../a.txt"} {
		for _, op := range []string{"mimori_list", "mimori_read", "mimori_diff"} {
			if _, err := r.inspect(op, map[string]string{"path": file, "line": "1"}); err == nil {
				t.Fatal("unsafe path", op, file)
			}
		}
	}
	x, err := r.inspect("mimori_read", map[string]string{"path": "a.txt", "line": "2"})
	if err != nil || x.(fields)["text"] != "2\tsecond\n" {
		t.Fatal(x, err)
	}
	if _, err = exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(env("PATH"), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", output, err)
		}
	}
	git("init", "-q")
	git("add", "a.txt")
	if err = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("edited\n"), 0600); err != nil {
		t.Fatal(err)
	}
	diff, err := r.inspect("mimori_diff", map[string]string{"path": "."})
	if err != nil || !strings.Contains(diff.(fields)["unstaged"].(string), "+edited") || !strings.Contains(diff.(fields)["staged"].(string), "+first") {
		t.Fatal(diff, err)
	}
	git("config", "filter.fixture.clean", "touch side-effect")
	if err = os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("*.txt filter=fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = r.inspect("mimori_diff", map[string]string{"path": "."}); err == nil {
		t.Fatal("ran with content filter")
	}
	if _, err = os.Stat(filepath.Join(dir, "side-effect")); !os.IsNotExist(err) {
		t.Fatal("content filter executed")
	}
}

func TestReviewSettingsAndUnavailableConnections(t *testing.T) {
	m := claudeFixture(t)
	enable, disable, title := true, false, "custom name"
	for _, q := range []Request{
		{Op: "send", Reviews: &disable}, {Op: "send-reviews"}, {Op: "btw", Reviews: &enable},
	} {
		q.Provider, q.Prompt, q.Cwd = m.provider, "must not launch", t.TempDir()
		if got := m.handle(q); got.Error == "" || len(m.threads) != 0 {
			t.Fatal("ignored review policy", got)
		}
	}
	got := claudeRequest(t, m, Request{Op: "send-reviews", Reviews: &disable, Title: &title, Prompt: "disabled"}, turn.Completed)
	s := reviewSummary(got, got.ID)
	if s.Reviews || s.Title != title {
		t.Fatal(s)
	}
	if r := m.handle(Request{Op: "send-reviews", Provider: m.provider, ID: s.ID, Prompt: "change", Reviews: &enable}); r.Error == "" {
		t.Fatal("changed an existing session policy")
	}
	for _, summary := range []Summary{s, {Reviews: true, ParentID: "parent"}, {Reviews: true, ReviewID: "child", ParentID: "parent"}} {
		r := &run{manager: m, s: &session{Summary: summary}}
		if r.mayReview() {
			t.Fatal("exposed delegation to disabled or nested thread")
		}
		if tools, policy := r.tools(); summary.ReviewID == "" && (len(tools) != 0 || policy != chatInstructions) {
			t.Fatal("ordinary chat must retain formatting without delegation", tools, policy)
		}
	}
	for _, provider := range []string{"bedrock", "claude"} {
		r := &run{manager: &manager{provider: provider}, s: &session{Summary: Summary{Reviews: true}}}
		if tools, instructions := r.tools(); len(tools) != 0 || instructions != "" {
			t.Fatalf("exposed tools to %s", provider)
		}
	}
	if _, err := os.Stat(filepath.Join(m.stateRoot(), "orchestration.db")); !os.IsNotExist(err) {
		t.Fatal("created database without a review")
	}
	m.Lock()
	m.reviewWarning = "Review state unavailable"
	m.Unlock()
	normal := claudeRequest(t, m, Request{Prompt: "ordinary chat"}, turn.Completed)
	if normal.Warning == "" || reviewSummary(normal, normal.ID).Reviews {
		t.Fatal("offered tools during a review storage outage", normal)
	}
	explicit := m.handle(Request{Op: "send-reviews", Provider: m.provider, Reviews: &enable, Prompt: "explicitly enabled", Cwd: t.TempDir()})
	if !strings.Contains(explicit.Error, "Review state unavailable") || explicit.ID != "" {
		t.Fatal("ignored an explicit request for unavailable reviews", explicit)
	}
}
