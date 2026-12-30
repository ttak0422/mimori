package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const headSHA = "1234567890abcdef1234567890abcdef12345678"

func TestPublish(t *testing.T) {
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("TEST_ACTOR", "user")
	t.Setenv("TEST_SHA", headSHA)
	t.Setenv("TEST_FAIL", "")
	t.Setenv("TEST_PUBLISH", filepath.Join(t.TempDir(), "writes"))
	fakeCLI(t, "git", `
if [ "$1" = branch ]; then echo feature/code; else echo "$TEST_SHA"; fi
`)
	fakeCLI(t, "gh", `
case "$1" in
repo) echo '{"url":"https://github.com/o/r","defaultBranchRef":{"name":"main"}}';;
pr) printf '{"url":"https://github.com/o/r/pull/2","headRefOid":"%s","state":"OPEN"}' "$TEST_SHA";;
issue) echo '{"url":"https://github.com/o/r/issues/3","state":"OPEN","updatedAt":"2026-01-01T00:00:00Z"}';;
api)
  test "$2" = "--hostname"
  test "$3" = github.com
  case "$4" in
    user) printf '{"login":"%s"}' "$TEST_ACTOR";;
    repos/o/r/branches/feature%2Fcode) printf '{"name":"feature/code","commit":{"sha":"%s"}}' "$TEST_SHA";;
    repos/o/r/pulls/comments/56) echo '{"id":56,"pull_request_url":"https://api.github.com/repos/o/r/pulls/2","in_reply_to_id":40}';;
    repos/o/r/pulls/comments/99) echo '{"id":99,"pull_request_url":"https://api.github.com/repos/o/r/pulls/3"}';;
    repos/o/r/actions/jobs/72) printf '{"id":72,"run_id":55,"head_sha":"%s","conclusion":"failure"}' "$TEST_SHA";;
    --method)
      test "$7" = "--input"
      test "$8" = "-"
      [ "$#" = 8 ]
      printf '%s %s ' "$5" "$6" >> "$TEST_PUBLISH"
      cat >> "$TEST_PUBLISH"
      echo >> "$TEST_PUBLISH"
      if test "$TEST_FAIL" = 1; then exit 1; fi
      echo '{"html_url":"https://github.com/o/r/pull/2"}';;
    *) exit 2;;
  esac;;
run) echo "test failed";;
*) exit 3;;
esac
`)
	ctx := t.Context()
	ledger := Ledger{Root: filepath.Join(t.TempDir(), "state")}
	prepare := func(target string) Plan {
		t.Helper()
		p, err := Prepare(ctx, target)
		if err != nil || p.Actor != "user" {
			t.Fatal(p, err)
		}
		return p
	}
	pr := prepare("https://github.com/o/r/pull/2")
	issue := prepare("https://github.com/o/r/issues/3")
	branch := prepare("")
	log := os.Getenv("TEST_PUBLISH")
	check := func(req Publication, prefix string, expected map[string]any) {
		t.Helper()
		before, _ := os.ReadFile(log)
		_, err := ledger.Publish(ctx, req)
		after, _ := os.ReadFile(log)
		if prefix == "" {
			if err == nil || string(after) != string(before) {
				t.Errorf("expected no write: %v %s", err, after)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		line := strings.TrimSpace(string(after[len(before):]))
		var data map[string]any
		if !strings.HasPrefix(line, prefix) || json.Unmarshal([]byte(strings.TrimPrefix(line, prefix)), &data) != nil {
			t.Fatal(line)
		}
		for k, v := range expected {
			if data[k] != v {
				t.Fatal(k, v, data)
			}
		}
	}
	check(Publication{Plan: branch, Action: "create-pr", Title: "Draft", Body: "text"}, "POST repos/o/r/pulls ", map[string]any{"draft": true, "head": "feature/code", "base": "main", "title": "Draft"})
	check(Publication{Plan: pr, Action: "comment", Body: "@/not-a-file\nline"}, "POST repos/o/r/issues/2/comments ", map[string]any{"body": "@/not-a-file\nline"})
	check(Publication{Plan: pr, Action: "request-changes", Body: "update"}, "POST repos/o/r/pulls/2/reviews ", map[string]any{"event": "REQUEST_CHANGES", "commit_id": headSHA})
	check(Publication{Plan: pr, Action: "approve"}, "POST repos/o/r/pulls/2/reviews ", map[string]any{"event": "APPROVE"})
	check(Publication{Plan: pr, Action: "reply", Body: "here", ReplyTo: 56}, "POST repos/o/r/pulls/2/comments/40/replies ", map[string]any{"body": "here"})
	check(Publication{Plan: issue, Action: "close-issue"}, "PATCH repos/o/r/issues/3", map[string]any{"state": "closed"})
	check(Publication{Plan: issue, Action: "reopen-issue"}, "", nil)
	check(Publication{Plan: pr, Action: "reply", ReplyTo: 99, Body: "wrong PR"}, "", nil)
	check(Publication{Plan: pr, Action: "comment", Body: " "}, "", nil)
	check(Publication{Plan: pr, Action: "close-issue"}, "", nil)
	req := Publication{Plan: pr, Action: "review", Body: "comment"}
	t.Setenv("TEST_ACTOR", "another")
	check(req, "", nil)
	t.Setenv("TEST_ACTOR", "user")
	t.Setenv("TEST_SHA", strings.Repeat("e", 40))
	check(req, "", nil)
	t.Setenv("TEST_SHA", headSHA)
	t.Setenv("TEST_FAIL", "1")
	before, _ := os.ReadFile(log)
	if _, err := ledger.Publish(ctx, req); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(log)
	if strings.Count(string(after[len(before):]), "POST") != 1 {
		t.Fatal("unsafe retry")
	}
	job := "https://github.com/o/r/actions/runs/55/job/72"
	if got, err := FailedLog(ctx, pr.Target, headSHA, job); err != nil || got != "test failed\n" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"https://example.com/", "https://github.com/other/r/actions/runs/55/job/72", "https://github.com/o/r/actions/runs/55/job/--help"} {
		if _, err := FailedLog(ctx, pr.Target, headSHA, bad); err == nil {
			t.Fatal(bad)
		}
	}
}
