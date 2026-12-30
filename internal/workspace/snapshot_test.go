package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotCASLeavesStageUntouchedAndRestores(t *testing.T) {
	ctx := t.Context()
	path, loc := repo(t)
	root := filepath.Join(t.TempDir(), "private")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	must := func(args ...string) string {
		t.Helper()
		v, e := git(ctx, path, args...)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	write("a", "already staged")
	must("add", "a")
	write("a", "my uncommitted edit")
	write("私のメモ", "未追跡")
	stage := must("ls-files", "-s")
	before, e := Capture(ctx, root, path, "m", "r", "before")
	if e != nil {
		t.Fatal(e)
	}
	if must("ls-files", "-s") != stage {
		t.Fatal("mutated index")
	}
	write("a", "change and stage")
	must("add", "a")
	write("a", "additional edit")
	write("agent", "作成")
	os.Remove(filepath.Join(path, "私のメモ"))
	after, e := Capture(ctx, root, path, "m", "r", "after")
	if e != nil {
		t.Fatal(e)
	}
	for mode, want := range map[string]string{"run": "-my uncommitted edit", "all": "-unpublished", "staged": "-already staged", "unstaged": "-change and stage"} {
		diff, err := Diff(ctx, root, before.ID, after.ID, "m", mode)
		if err != nil || !strings.Contains(diff, want) {
			t.Fatalf("%s %s %v", mode, diff, err)
		}
	}
	if Restore(ctx, root, "other", before.ID, after.ID) == nil {
		t.Fatal("restored someone else's snapshot")
	}
	lock, e := Lease(root, loc.Identity, false)
	if e != nil {
		t.Fatal(e)
	}
	if Restore(ctx, root, "m", before.ID, after.ID) == nil {
		t.Fatal("restored with another user")
	}
	lock.Close()
	write("post", "later change")
	if Restore(ctx, root, "m", before.ID, after.ID) == nil {
		t.Fatal("overwrote later edit")
	}
	os.Remove(filepath.Join(path, "post"))
	if e = Restore(ctx, root, "m", before.ID, after.ID); e != nil {
		t.Fatal(e)
	}
	data, _ := os.ReadFile(filepath.Join(path, "a"))
	memo, _ := os.ReadFile(filepath.Join(path, "私のメモ"))
	if string(data) != "my uncommitted edit" || string(memo) != "未追跡" || must("ls-files", "-s") != stage || must("rev-parse", "HEAD") != loc.Head {
		t.Fatal("failed to restore working tree and index")
	}
	if _, err := os.Stat(filepath.Join(path, "agent")); !os.IsNotExist(err) {
		t.Fatal("left the agent's file")
	}
	if Forget(root, after.ID, "other") == nil || Forget(root, after.ID, "m") != nil {
		t.Fatal("purge scope")
	}
}

func TestCheckpointRefusesFiltersAndEscapes(t *testing.T) {
	path, _ := repo(t)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(t.TempDir(), "state")
	blocked := func() {
		t.Helper()
		if _, err := Capture(t.Context(), root, path, "m", "r", "before"); err == nil {
			t.Fatal("accepted unsafe snapshot")
		}
	}
	write(".gitattributes", "a filter=lfs\n")
	blocked()
	os.Remove(filepath.Join(path, ".gitattributes"))
	os.Symlink(root, filepath.Join(path, "x"))
	blocked()
	os.Remove(filepath.Join(path, "x"))
	write(".gitmodules", "")
	blocked()
}
