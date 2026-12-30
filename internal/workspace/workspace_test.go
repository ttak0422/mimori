package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func repo(t *testing.T) (string, Location) {
	t.Helper()
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("XDG_CONFIG_HOME", d)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "test"}, {"config", "user.email", "test@example.invalid"}} {
		if _, err := git(t.Context(), d, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"first", "unpublished"} {
		if err := os.WriteFile(filepath.Join(d, "a"), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := git(t.Context(), d, "add", "a"); err != nil {
			t.Fatal(err)
		}
		if _, err := git(t.Context(), d, "commit", "-qm", v); err != nil {
			t.Fatal(err)
		}
	}
	l, err := Inspect(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	return l.Path, l
}
func TestTreeIsolation(t *testing.T) {
	ctx := t.Context()
	d, l := repo(t)
	root := filepath.Join(t.TempDir(), "state")
	os.WriteFile(filepath.Join(d, "a"), []byte("staged"), 0600)
	git(ctx, d, "add", "a")
	os.WriteFile(filepath.Join(d, "a"), []byte("edited"), 0600)
	os.WriteFile(filepath.Join(d, "untracked"), []byte("new"), 0600)
	if _, _, err := Resolve(ctx, Plan{Path: d, Remote: true, Base: "not-found"}); err == nil {
		t.Fatal("fell back to HEAD")
	}
	for _, branch := range []string{"", "feature/x"} {
		id := NewID()
		p := Plan{Path: d, Branch: branch}
		r, err := Prepare(ctx, root, id, "task", l, l.Head, p)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(r.Checkout.Path, "a")); err != nil || string(b) != "unpublished" {
			t.Fatal(string(b), err)
		}
		if _, err := os.Stat(filepath.Join(r.Checkout.Path, "untracked")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err = Assign(ctx, root, id, "task", "assigned"); err != nil {
			t.Fatal(err)
		}
		if err = Remove(ctx, root, id, "task"); err == nil {
			t.Fatal("removed live worktree")
		}
		if err = Assign(ctx, root, id, "task", "released"); err != nil {
			t.Fatal(err)
		}
		if err = Remove(ctx, root, id, "other"); err == nil {
			t.Fatal("foreign checkout")
		}
		if err = Remove(ctx, root, id, "task"); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Check(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(ctx, root, NewID(), "task", l, l.Head, Plan{Branch: "main"}); err == nil {
		t.Fatal("branch collision")
	}
	init := []string{"/bin/sh", "-c", "exit 42"}
	if _, err := Prepare(ctx, root, NewID(), "task", l, l.Head, Plan{Init: init}); err == nil {
		t.Fatal("untrusted setup")
	}
	id := NewID()
	digest, e := InitDigest(l, l.Head, Plan{Init: init})
	if e != nil {
		t.Fatal(e)
	}
	if _, err := Prepare(ctx, root, id, "task", l, l.Head, Plan{Init: init, Trust: digest}); err == nil {
		t.Fatal("initialization should fail")
	}
	if r, err := Load(root, id); err != nil || r.Phase != "failed" || r.Reason != "failed during initializing" {
		t.Fatal(r, err)
	}
}
