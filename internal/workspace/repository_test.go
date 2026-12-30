package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTransferInventory(t *testing.T) {
	p, l := repo(t)
	gitDo := func(args ...string) {
		t.Helper()
		if _, err := git(t.Context(), p, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(p, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(problem string) {
		t.Helper()
		s, err := CheckTransfer(t.Context(), p)
		if problem == "" {
			if err != nil || s.Head != l.Head {
				t.Fatal(s, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), problem) {
			t.Fatalf("wanted %s, got %v", problem, err)
		}
	}
	gitDo("remote", "add", "origin", "https://github.com/acme/example")
	gitDo("update-ref", "refs/remotes/origin/main", "HEAD~")
	gitDo("branch", "--set-upstream-to=origin/main", "main")
	check("exact local commit")
	gitDo("update-ref", "refs/remotes/origin/main", "HEAD")
	check("")
	write("a", "unsaved")
	check("differs")
	gitDo("update-index", "--assume-unchanged", "a")
	check("hides")
	gitDo("update-index", "--no-assume-unchanged", "a")
	gitDo("checkout", "--", "a")
	write("pending", "pending")
	check("untracked")
	write(".git/info/exclude", "pending\n")
	check("ignored")
	if err := os.Remove(filepath.Join(p, "pending")); err != nil {
		t.Fatal(err)
	}
	write(".git/info/attributes", "a filter=lfs\n")
	check("LFS")
	write(".git/info/attributes", "")
	write(".git/MERGE_HEAD", l.Head+"\n")
	check("operation")
	if err := os.Remove(filepath.Join(p, ".git", "MERGE_HEAD")); err != nil {
		t.Fatal(err)
	}
	gitDo("switch", "-qc", "conflict", "HEAD~")
	write("a", "conflict")
	gitDo("commit", "-am", "conflict")
	gitDo("switch", "-q", "main")
	if _, err := git(t.Context(), p, "merge", "conflict"); err == nil {
		t.Fatal("expected conflict")
	}
	check("conflicts")
	gitDo("merge", "--abort")
	check("")
}
