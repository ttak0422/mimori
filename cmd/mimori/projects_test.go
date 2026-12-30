package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/workspace"
)

func projectRepository(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.email=test@example.invalid", "-c", "user.name=test", "commit", "-qm", "initial", "--allow-empty"}} {
		c := exec.Command("git", args...)
		c.Dir = path
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + path, "GIT_CONFIG_NOSYSTEM=1"}
		if b, e := c.CombinedOutput(); e != nil {
			t.Fatal(string(b), e)
		}
	}
	real, e := filepath.EvalSymlinks(path)
	if e != nil {
		t.Fatal(e)
	}
	return real
}
func TestWorkspaceProjectBatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "state")
	a, b := projectRepository(t), projectRepository(t)
	var out bytes.Buffer
	if e := projectCommand([]string{"add", "--state-dir", root, "--id", "repos", "--path", a, "--path", b}, nil, &out); e != nil {
		t.Fatal(e)
	}
	run := func(action string, args ...string) error {
		out.Reset()
		return workspaceCommand(append([]string{action, "--state-dir", root}, args...), nil, &out)
	}
	type group struct {
		ID, Selection string
		Results       []checkoutResult
	}
	read := func() group {
		var g group
		if e := json.Unmarshal(out.Bytes(), &g); e != nil {
			t.Fatal(e, out.String())
		}
		return g
	}
	if e := run("project", "--project", "repos"); e != nil {
		t.Fatal(e)
	}
	preview := read()
	if preview.Selection != "automatic" || len(preview.Results) != 2 || preview.Results[0].Inventory == nil {
		t.Fatal(preview)
	}
	if trees, e := workspace.List(root); e != nil || len(trees) != 0 {
		t.Fatal(trees, e)
	}
	if e := run("project", "--project", "repos", "--select", b); e != nil {
		t.Fatal(e)
	}
	if single := read(); single.Selection != "explicit" || len(single.Results) != 1 || single.Results[0].Source.Path != b {
		t.Fatal(single)
	}
	if e := os.Rename(b, b+".offline"); e != nil {
		t.Fatal(e)
	}
	defer os.Rename(b+".offline", b)
	args := []string{"--project", "repos", "--id", preview.ID, "--apply"}
	for range 2 {
		if e := run("project", args...); e == nil {
			t.Fatal("missing repository was dropped")
		}
		g := read()
		if len(g.Results) != 2 || g.Results[0].Record == nil || g.Results[0].Record.Phase != "ready" || g.Results[0].ID != preview.Results[0].ID || g.Results[1].Error == "" || g.Results[1].Record == nil || g.Results[1].Record.Phase != "failed" {
			t.Fatal(out.String())
		}
	}
	if e := run("list", "--project", "repos"); e != nil || strings.Count(out.String(), "\"Phase\"") != 2 {
		t.Fatal(out.String(), e)
	}
	rec, e := workspace.Load(root, preview.Results[0].ID)
	if e != nil {
		t.Fatal(e)
	}
	if e := run("record", "--id", rec.ID, "--owner", rec.Owner, "--head", rec.Base, "--pull", "https://github.com/team/repo/pull/80"); e != nil {
		t.Fatal(out.String(), e)
	}
	if e := run("release", "--id", rec.ID, "--owner", rec.Owner); e != nil {
		t.Fatal(e)
	}
	if e := run("clean"); e != nil || !strings.Contains(out.String(), "released") {
		t.Fatal(out.String(), e)
	}
	if e := run("clean", "--apply"); e != nil || !strings.Contains(out.String(), "removed") {
		t.Fatal(out.String(), e)
	}
	saved, e := workspace.Load(root, rec.ID)
	if e != nil || saved.Phase != "removed" || len(saved.Results) != 1 {
		t.Fatal(saved, e)
	}
}
