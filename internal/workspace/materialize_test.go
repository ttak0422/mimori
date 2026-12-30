package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	v, err := git(t.Context(), dir, args...)
	if err != nil {
		t.Fatal(args, err)
	}
	return v
}

func TestSparseModulesAndPartialClone(t *testing.T) {
	ctx := t.Context()
	path, _ := repo(t)
	mod, _ := repo(t)
	root := filepath.Join(t.TempDir(), "state")
	for _, dir := range []string{"src", "extra"} {
		if err := os.Mkdir(filepath.Join(path, dir), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, dir, "file"), []byte(dir), 0600); err != nil {
			t.Fatal(err)
		}
	}
	fixtureGit(t, path, "-c", "protocol.file.allow=always", "submodule", "add", "--", mod, "src/child")
	child := filepath.Join(path, "src/child")
	fixtureGit(t, child, "checkout", "--detach", "HEAD~1")
	pinned := fixtureGit(t, child, "rev-parse", "HEAD")
	fixtureGit(t, path, "add", ".")
	fixtureGit(t, path, "commit", "-qm", "submodule")
	fixtureGit(t, child, "checkout", "main")
	if err := os.WriteFile(filepath.Join(child, "a"), []byte("do not copy"), 0600); err != nil {
		t.Fatal(err)
	}
	loc, err := Inspect(ctx, path)
	if err != nil || !loc.Submodules {
		t.Fatal(loc, err)
	}
	info, err := Describe(ctx, loc, loc.Head)
	if err != nil || len(info.Modules) != 1 || info.Modules[0].Base != pinned || info.Modules[0].State != "modified" {
		t.Fatal(info, err)
	}
	plan := Plan{Path: path, Sparse: []string{"src"}, Submodules: []string{"src/child"}}
	r, err := Prepare(ctx, root, NewID(), "test", loc, loc.Head, plan)
	if err != nil || !r.Checkout.Sparse || len(r.Modules) != 1 || r.Modules[0].Head != pinned || r.Modules[0].State != "ready" {
		t.Fatal(r, err)
	}
	for name, want := range map[string]string{"src/child/a": "first", "src/file": "src"} {
		data, err := os.ReadFile(filepath.Join(r.Checkout.Path, name))
		if err != nil || string(data) != want {
			t.Fatal(name, string(data), err)
		}
	}
	if _, err = os.Stat(filepath.Join(r.Checkout.Path, "extra/file")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(path, "extra/file")); err != nil {
		t.Fatal(err)
	}
	if _, err = Prepare(ctx, root, NewID(), "test", loc, loc.Head, Plan{Submodules: []string{"extra"}}); err == nil {
		t.Fatal("ordinary directory accepted")
	}
	if _, err = Prepare(ctx, root, NewID(), "test", loc, loc.Head, Plan{Sparse: []string{"../escape"}}); err == nil {
		t.Fatal("path escaped")
	}
	if err = Assign(ctx, root, r.ID, "test", "released"); err != nil {
		t.Fatal(err)
	}
	if err = Remove(ctx, root, r.ID, "test"); err == nil {
		t.Fatal("removed populated submodule")
	}
	fixtureGit(t, path, "config", "uploadpack.allowFilter", "true")
	l, err := CloneFiltered(ctx, path, filepath.Join(t.TempDir(), "partial"), "blob:none", 1)
	if err != nil || !l.Partial {
		t.Fatal(l, err)
	}
	d, err := Describe(ctx, l, l.Head)
	if err != nil || !d.Shallow || d.Filter != "blob:none" {
		t.Fatal(d, err)
	}
}

func TestWorkspaceDigestResultsAndHiddenChanges(t *testing.T) {
	ctx := t.Context()
	path, loc := repo(t)
	root := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	p := Plan{Path: path, Init: []string{script}}
	var err error
	p.Trust, err = InitDigest(loc, loc.Head, p)
	if err != nil {
		t.Fatal(err)
	}
	empty := p
	empty.Sparse, empty.Submodules = []string{}, []string{}
	digest, err := InitDigest(loc, loc.Head, empty)
	if err != nil || digest != p.Trust || PlanHash(p) != PlanHash(empty) {
		t.Fatal("empty path selection changed reservation", err)
	}
	selected, err := inspectOptions(ctx, loc, loc.Head, empty)
	if err != nil || selected.Sparse != nil {
		t.Fatal("empty paths selected an implicit sparse checkout", err)
	}
	if err = os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, e := Prepare(ctx, root, NewID(), "test", loc, loc.Head, p); e == nil || !strings.Contains(e.Error(), "digest") {
		t.Fatal(e)
	}
	r, err := Prepare(ctx, root, NewID(), "test", loc, loc.Head, Plan{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, path, "remote", "add", "origin", "https://github.com/example/repo")
	for _, pull := range []string{"https://github.com/other/repo/pull/10", "https://github.com/example/repo/pull/10?token=secret"} {
		if _, e := RecordResult(ctx, root, r.ID, r.Owner, loc.Head, pull); e == nil {
			t.Fatal("foreign or credentialed URL accepted")
		}
	}
	for range 2 {
		r, err = RecordResult(ctx, root, r.ID, r.Owner, loc.Head, "https://github.com/example/repo/pull/10")
		if err != nil || len(r.Results) != 1 {
			t.Fatal(r, err)
		}
	}
	if err = Assign(ctx, root, r.ID, "test", "released"); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, r.Checkout.Path, "update-index", "--assume-unchanged", "a")
	if err = os.WriteFile(filepath.Join(r.Checkout.Path, "a"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = Remove(ctx, root, r.ID, "test"); err == nil {
		t.Fatal("removed hidden changes")
	}
}
