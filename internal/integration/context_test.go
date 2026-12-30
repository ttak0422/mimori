package integration

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandOutputLimit(t *testing.T) {
	// os/exec copies through io.Copy. Embedding bytes.Buffer would expose
	// ReadFrom, which could bypass the size check in Write.
	b := limitedBuffer{limit: 4}
	r := io.LimitReader(strings.NewReader("12345"), 5)
	if _, err := io.Copy(&b, r); err == nil || !b.overflow || b.buf.Len() > b.limit {
		t.Fatal("command output bypassed the limit")
	}
	t.Setenv("MIMORI_ATLASSIAN_TOKEN", "never-export")
	t.Setenv("MIMORI_LINEAR_API_KEY", "never-export")
	t.Setenv("MIMORI_BITBUCKET_TOKEN", "never-export")
	fakeCLI(t, "track", `
test -z "${MIMORI_ATLASSIAN_TOKEN-}${MIMORI_LINEAR_API_KEY-}${MIMORI_BITBUCKET_TOKEN-}"
printf '%9000s' x >&2
`)
	if _, err := command(t.Context(), "track", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "response too large") {
		t.Fatal("expected a bounded diagnostic", err)
	}
}

func fakeCLI(t *testing.T, name, script string) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	log := filepath.Join(bin, "calls")
	t.Setenv("TEST_LOG", log)
	return log
}

func TestTrackScope(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "12.md"), []byte("draft"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_ROOT", root)
	t.Setenv("TRACK_VAULTS_UNRELATED", "/do/not/search")
	t.Setenv("TRACK_CONFIG", "/unrelated")
	log := fakeCLI(t, "track", `
echo "$*" >> "$TEST_LOG"
if [ "$1" = "--vault=stuff" ]; then
  shift
  if [ "$1" = vault ]; then
    printf '{"name":"stuff","path":"%s"}' "$TEST_ROOT"
    exit
  fi
elif [ "$1" = vault ]; then
  printf '{"name":"","path":"%s"}' "$TEST_ROOT"
  exit
else
  test -z "${TRACK_VAULTS_UNRELATED-}"
  test -f "$TRACK_CONFIG"
  test "$TRACK_VAULT" = "$TEST_ROOT"
fi
case "$1" in
search)
  case "${TEST_BAD-}" in
    partial) printf '{"results":[],"read_state":{"partial":true}}';;
    truncated) printf '{"results":[],"truncated":true}';;
    foreign) printf '{"results":[{"note_id":12,"vault":"another","path":"%s/12.md","title":"private"}]}' "$TEST_ROOT";;
    invalid) echo '{}';;
    outside) printf '{"results":[{"note_id":12,"path":"%s","title":"outside"}]}' "$TEST_LOG";;
    error) echo '{"error":"no such vault"}';;
    *) printf '{"results":[{"note_id":12,"path":"%s/12.md","title":"Design","snippet":"part","line":4}]}' "$TEST_ROOT";;
  esac;;
cite)
  test "$2" = "--id=12"
  printf '{"note_id":12,"title":"Design","body":"verified"}';;
*) exit 1;;
esac
`)
	q := Query{Source: "track", Limit: 5, Search: "--vault=another"}
	r, err := Fetch(t.Context(), q)
	if err != nil || len(r.Items) != 1 || r.Items[0].Body != "part" || r.Items[0].Vault != root {
		t.Fatal(r, err)
	}
	q.Vault = "stuff"
	q.Target, q.Search = "12", ""
	r, err = Fetch(t.Context(), q)
	if err != nil || len(r.Items) != 1 || r.Items[0].Body != "verified" {
		t.Fatal(r, err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "--query=--vault=another") || !strings.Contains(string(calls), "--vault=stuff cite --id=12") {
		t.Fatal(string(calls))
	}
	q.ExpectedVault = "/other"
	if _, err = Fetch(t.Context(), q); err == nil {
		t.Fatal("ignored vault switch")
	}
	q = Query{Source: "track", Limit: 1, Vault: root, Search: "test"}
	for _, bad := range []string{"foreign", "invalid", "outside", "error"} {
		t.Setenv("TEST_BAD", bad)
		if _, err = Fetch(t.Context(), q); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	t.Setenv("TEST_BAD", "partial")
	if r, err = Fetch(t.Context(), q); err != nil || len(r.Warnings) != 1 || r.Items == nil {
		t.Fatal(r, err)
	}
	t.Setenv("TEST_BAD", "truncated")
	if r, err = Fetch(t.Context(), q); err != nil || !r.More {
		t.Fatal(r, err)
	}
}

func TestGitHub(t *testing.T) {
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("TEST_BAD", "")
	log := fakeCLI(t, "gh", `
test "$GH_PROMPT_DISABLED" = 1
echo "$*" >> "$TEST_LOG"
case "$1 $2" in
  "pr view") echo '{"number":12,"url":"https://github.com/owner/repo/pull/12","state":"OPEN","title":"Login","body":"Details","headRefOid":"abc","reviewDecision":"CHANGES_REQUESTED","statusCheckRollup":[{"name":"lint","status":"COMPLETED","conclusion":"FAILURE"},{"context":"deploy","state":"PENDING"}],"reviews":[{"author":{"login":"Pat"},"state":"CHANGES_REQUESTED","body":"Please fix"}]}' ;;
  "api --hostname")
    [ "$TEST_BAD" != "comments" ] || exit 1
    echo '[{"id":14,"user":{"login":"Pat"},"body":"Whitespace","path":"main.go","line":10,"side":"RIGHT"}]' ;;
  "issue list") echo '[{"number":3,"url":"https://github.com/owner/repo/issues/3","state":"OPEN","title":"Broken login"},{"number":2,"url":"https://github.com/owner/repo/issues/2","state":"OPEN","title":"Feature"}]' ;;
  "issue view") echo '{"number":3,"url":"https://github.com/owner/repo/issues/3","state":"OPEN","title":"Broken login","body":"Test"}' ;;
  *) exit 2;;
esac
`)
	q := Query{Source: "github-pr", Limit: 1}
	r, err := Fetch(t.Context(), q)
	if err != nil || len(r.Items) != 1 || r.More || len(r.Warnings) > 0 {
		t.Fatal(r, err)
	}
	pr := r.Items[0]
	if len(pr.Checks) != 2 || pr.Checks[0].Status != "FAILURE" || pr.Checks[1].Name != "deploy" || pr.Review != "CHANGES_REQUESTED" || len(pr.Comments) != 2 || pr.Comments[1].Line != 10 {
		t.Fatal(pr)
	}
	q.Target = pr.Target
	q.Summary = true
	r, err = Fetch(t.Context(), q)
	if err != nil || len(r.Items) != 1 || len(r.Items[0].Checks) != 2 || r.Items[0].Review != pr.Review ||
		r.Items[0].Head != pr.Head || r.Items[0].Body != "" || len(r.Items[0].Comments) != 0 {
		t.Fatal(r, err)
	}
	before, _ := os.ReadFile(log)
	last := strings.Split(strings.TrimSpace(string(before)), "\n")
	args := last[len(last)-1]
	if len(last) != 3 || !strings.Contains(args, "statusCheckRollup") ||
		strings.Contains(args, "body") || strings.Contains(args, "comments") || strings.Contains(args, "reviews") {
		t.Fatalf("unexpected PR summary reads: %s", before)
	}
	for _, bad := range []Query{{Source: "github-pr", Summary: true, Limit: 1}, {Source: "github-issue", Summary: true, Target: "12", Limit: 1}} {
		if _, err := Fetch(t.Context(), bad); err == nil {
			t.Fatal("unexpected summary scope", bad)
		}
	}
	q.Summary = false
	t.Setenv("TEST_BAD", "comments")
	r, err = Fetch(t.Context(), q)
	if err != nil || len(r.Warnings) != 1 || r.Items[0].Body != "Details" {
		t.Fatal(r, err)
	}
	for _, bad := range []string{"--help", "42", "https://github.com/other/repo/pull/12", "https://other.net/owner/repo/pull/12"} {
		q.Target = bad
		if _, err = Fetch(t.Context(), q); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	q = Query{Source: "github-issue", Search: "--web", Limit: 1}
	r, err = Fetch(t.Context(), q)
	if err != nil || len(r.Items) != 1 || !r.More || r.Items[0].Key != "#3" {
		t.Fatal(r, err)
	}
	q.Target, q.Search = "3", ""
	if r, err = Fetch(t.Context(), q); err != nil || r.Items[0].Body != "Test" {
		t.Fatal(r, err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "--search=--web") || strings.Contains(string(calls), "--help") || strings.Contains(string(calls), "other.net") {
		t.Fatal(string(calls))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = Fetch(ctx, q); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestWorktrees(t *testing.T) {
	fakeCLI(t, "git", `
case "$1" in
  rev-parse) printf '/home/me/main\n';;
  worktree) printf 'worktree /home/me/main\000HEAD abc\000branch refs/heads/main\000\000worktree /home/me/work tree\000HEAD cde\000detached\000\000';;
  *) exit 1;;
esac
`)
	q := Query{Source: "worktree", Limit: 5}
	r, err := Fetch(t.Context(), q)
	if err != nil || len(r.Items) != 1 || r.Items[0].Branch != "main" {
		t.Fatal(r, err)
	}
	q.List = true
	if r, err = Fetch(t.Context(), q); err != nil || len(r.Items) != 2 || r.Items[1].Title != "work tree" {
		t.Fatal(r, err)
	}
	q.List, q.Target = false, "/other/repository"
	if _, err = Fetch(t.Context(), q); err == nil {
		t.Fatal("wrong repository")
	}
}
