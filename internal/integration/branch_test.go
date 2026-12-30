package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPushApprovesOnlyVerifiedHookAndDestination(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithDirectory(t.Context(), dir)
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("TEST_ORIGINAL_GIT", real)
	t.Setenv("TEST_PUBLISHED", filepath.Join(t.TempDir(), "published"))
	t.Setenv("HOME", dir)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, args := range [][]string{{"init", "-q", "-b", "feature/probe"}, {"-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "branch"}} {
		if _, e := git(ctx, args...); e != nil {
			t.Fatal(e)
		}
	}
	hook := filepath.Join(dir, ".git", "hooks", "pre-push")
	if e := os.MkdirAll(filepath.Dir(hook), 0700); e != nil {
		t.Fatal(e)
	}
	hookData := []byte("#!/bin/sh\nprintf 'verified hook\\n' >> \"$TEST_PUBLISHED\"\n")
	if err = os.WriteFile(hook, hookData, 0700); err != nil {
		t.Fatal(err)
	}
	fakeCLI(t, "gh", `
    case "$1" in
        repo) echo '{"url":"https://github.com/example/repo","defaultBranchRef":{"name":"main"}}';;
        api) echo '{"login":"fixture"}';;
        *) exit 42;;
    esac`)
	fakeCLI(t, "git", `
    case " $* " in
        *" ls-remote --refs "*) exit 0;;
        *" push "*)
            for part in "$@"; do
                case "$part" in
                    core.hooksPath=*) hookdir=${part#core.hooksPath=};;
                esac
            done
            test "$hookdir" != "$PWD/.git/hooks"
            "$hookdir/pre-push"
            echo "$*" >> "$TEST_PUBLISHED";;
        *" ls-remote --get-url "*) exec "$TEST_ORIGINAL_GIT" "$@";;
        *" ls-remote "*) exit 47;;
        *) exec "$TEST_ORIGINAL_GIT" "$@";;
    esac`)
	p, err := PreparePush(ctx)
	if err != nil || p.Hook == "" || p.Branch != "feature/probe" {
		t.Fatal(p, err)
	}
	l := Ledger{Root: filepath.Join(t.TempDir(), "state"), Key: "first"}
	q := Publication{Action: "push", Plan: p}
	if err = os.WriteFile(hook, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Publish(ctx, q); err == nil {
		t.Fatal("unapproved hook accepted")
	}
	if _, err = os.Stat(os.Getenv("TEST_PUBLISHED")); !os.IsNotExist(err) {
		t.Fatal("push attempted")
	}
	if err = os.WriteFile(hook, hookData, 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if v, err := l.Publish(ctx, q); err != nil || !strings.HasPrefix(v, p.Target+"/tree/") {
			t.Fatal(v, err)
		}
	}
	b, err := os.ReadFile(os.Getenv("TEST_PUBLISHED"))
	if err != nil || strings.Count(string(b), "verified hook") != 1 || !strings.Contains(string(b), "--force-with-lease=refs/heads/feature/probe: "+p.Target+".git "+p.Version+":refs/heads/feature/probe") {
		t.Fatal(string(b), err)
	}
	if _, e := git(ctx, "config", "url.https://other.example/.pushInsteadOf", "https://github.com/"); e != nil {
		t.Fatal(e)
	}
	if _, e := PreparePush(ctx); e == nil {
		t.Fatal("replaced push destination accepted")
	}
}
