package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

func gitFixture(t *testing.T) (*manager, string) {
	t.Helper()
	path := os.Getenv("PATH")
	m := claudeFixture(t)
	t.Setenv("PATH", os.Getenv("PATH")+":"+path)
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "work.md"), []byte("planned"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "work.md"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "unpublished"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
	}
	return m, cwd
}
func TestIndependentCheckoutMoveAndRecovery(t *testing.T) {
	m, cwd := gitFixture(t)
	root := m.stateRoot()
	plan := true
	conf := project.Settings{Plan: &plan, Tools: map[string]bool{"mimori_delegate": false}}
	if _, err := project.Change(t.Context(), root, "add", project.Request{ID: "sandbox", Paths: []string{cwd}, Settings: conf}); err != nil {
		t.Fatal(err)
	}
	original := issue(t, m, "launch", "", Request{Options: Options{Project: "sandbox", Token: "project"}})
	row := original.Threads[0]
	if row.Repository == "" || row.Branch != "main" || !row.Plan || row.Directory == "" {
		t.Fatal(row)
	}
	if got := control(m, "launch", "", Request{Cwd: t.TempDir(), Options: Options{Project: "sandbox"}}); got.Error == "" {
		t.Fatal("unregistered path")
	}
	if err := os.WriteFile(filepath.Join(cwd, "work.md"), []byte("dirty"), 0600); err != nil {
		t.Fatal(err)
	}
	q := Request{Options: Options{Isolation: "worktree", Branch: "topic", Token: "move", Expected: row.Directory}}
	moved := issue(t, m, "move", row.ID, q)
	s := moved.Threads[0]
	if s.WorkspaceID == "" || s.Directory == row.Directory || s.ID != row.ID || s.Branch != "topic" || s.Repository != row.Repository || s.Base != row.Base || s.Native != "" {
		t.Fatal(s)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Cwd, "work.md")); string(b) != "planned" {
		t.Fatal("dirty file copied")
	}
	if again := issue(t, m, "move", row.ID, q); !again.Replayed || again.Threads[0].Cwd != s.Cwd {
		t.Fatal(again)
	}
	q.Token = "duplicate"
	if control(m, "move", row.ID, q).Error == "" {
		t.Fatal("moved a changed directory")
	}
	fresh := issue(t, m, "send", s.ID, Request{Prompt: "plan"})
	complete(t, m, s.ID, fresh.RunID)
	if users, err := CheckoutUsers(root, s.Directory); err != nil || len(users) != 1 {
		t.Fatal(users, err)
	}
	index, err := workspace.List(root)
	if err != nil || len(index) != 1 || index[0].Owner != s.ID || index[0].Phase != "assigned" {
		t.Fatal(index, err)
	}
	if _, err = project.Change(t.Context(), root, "unregister", project.Request{ID: "sandbox"}); err != nil {
		t.Fatal(err)
	}
	if control(m, "send", s.ID, Request{Prompt: "must fail"}).Error == "" {
		t.Fatal("used revoked project")
	}
	if b, _ := os.ReadFile(filepath.Join(cwd, "work.md")); string(b) != "dirty" {
		t.Fatal("lost user changes")
	}
}

func TestAroundTurnCheckpointsAndSharing(t *testing.T) {
	m, cwd := gitFixture(t)
	a := issue(t, m, "launch", "", Request{Cwd: cwd, Prompt: "stay running", Options: Options{TrackChanges: true}})
	awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	if err := os.WriteFile(filepath.Join(cwd, "work.md"), []byte("done"), 0600); err != nil {
		t.Fatal(err)
	}
	issue(t, m, "steer", a.ID, Request{Run: a.RunID, Prompt: "end"})
	done := issue(t, m, "wait", a.ID, Request{Run: a.RunID, Options: Options{Timeout: int(8 * time.Second / time.Millisecond)}})
	if done.Timeout {
		t.Fatal("capture never finished")
	}
	rec := issue(t, m, "result", a.ID, Request{}).Records[0]
	if rec.Before == "" || rec.After == "" || rec.FileError != "" {
		t.Fatal(rec)
	}
	diff := issue(t, m, "diff", a.ID, Request{Run: a.RunID})
	if !strings.Contains(diff.Text, "+done") {
		t.Fatal(diff)
	}
	b := issue(t, m, "launch", "", Request{Cwd: cwd})
	restore := Request{Options: Options{Expected: rec.After, Source: rec.Before}}
	if control(m, "restore", a.ID, restore).Error == "" {
		t.Fatal("overwrote shared checkout")
	}
	issue(t, m, "delete", b.ID, Request{Options: Options{Expected: b.ID}})
	issue(t, m, "restore", a.ID, restore)
	if data, _ := os.ReadFile(filepath.Join(cwd, "work.md")); string(data) != "planned" {
		t.Fatal("file not restored")
	}
}

func TestNamedInstanceInheritsItsOwnModel(t *testing.T) {
	m := claudeFixture(t)
	installCodexFixture(t)
	name, model, effort := "build", "first", "high"
	for _, step := range []struct {
		op string
		q  project.Request
	}{
		{"instance", project.Request{Instance: project.Instance{ID: name, Provider: "codex", Models: []string{model, "second"}}}},
		{"defaults", project.Request{Settings: project.Settings{Instance: &name, Model: &model, Effort: &effort}}},
	} {
		if _, err := project.Change(t.Context(), m.stateRoot(), step.op, step.q); err != nil {
			t.Fatal(err)
		}
	}
	launch := func(opts Options, model *string) Summary {
		t.Helper()
		r := issue(t, m, "launch", "", Request{Options: opts, Cwd: t.TempDir(), Model: model})
		return r.Threads[0]
	}
	for _, opts := range []Options{{}, {Target: "codex"}, {Instance: name}} {
		s := launch(opts, nil)
		if s.Driver != "codex" || s.Instance != name || s.Model != model || s.Effort != effort {
			t.Fatal(s)
		}
	}
	if s := launch(Options{}, new("second")); s.Model != "second" || s.Effort != "" {
		t.Fatal(s)
	}
	if s := launch(Options{Instance: "claude-code"}, nil); s.Model != "" || s.Driver != "claude-code" || s.Effort != "" {
		t.Fatal(s)
	}
	if s := launch(Options{Instance: "codex"}, new("")); s.Model != "" || s.Effort != "" {
		t.Fatal(s)
	}
	if r := control(m, "launch", "", Request{Cwd: t.TempDir(), Options: Options{Target: "claude-code", Instance: name}}); r.Error == "" {
		t.Fatal("accepted mismatched instance")
	}
}
