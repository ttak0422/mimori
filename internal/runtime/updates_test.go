package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestProjectOverridesAndUserUpdates(t *testing.T) {
	m := claudeFixture(t)
	root := m.stateRoot()
	change := func(action string, q project.Request) project.Registry {
		t.Helper()
		reg, err := project.Change(t.Context(), root, action, q)
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}
	target := m.provider
	inst := "personal"
	change("instance", project.Request{Instance: project.Instance{ID: inst, Provider: target, Tools: map[string]bool{"mimori_mcp_call": false}}})
	change("defaults", project.Request{Settings: project.Settings{Target: &target, Tools: map[string]bool{"mimori_request_secret": false}}})
	dir := filepath.Join(t.TempDir(), "project")
	add := project.Request{ID: "scope", Paths: []string{dir}, Settings: project.Settings{Instance: &inst, Tools: map[string]bool{"mimori_request_secret": true}}}
	change("create", add)
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	change("update", project.Request{ID: add.ID, Name: "new name"})
	res := issue(t, m, "launch", "", Request{Prompt: "stay running", Options: Options{Project: add.ID}})
	s := res.Threads[0]
	if s.Project != add.ID || s.Cwd != dir || s.Instance != inst || s.Registration == "" {
		t.Fatal(s)
	}
	awaitReview(t, m, res.ID, func(x Summary, _ Response) bool { return x.CanSteer })
	m.Lock()
	r := m.threads[res.ID].active
	m.Unlock()
	tools, _ := r.tools()
	has := func(k string) bool { return slices.ContainsFunc(tools, func(x reviewTool) bool { return x.Name == k }) }
	if has("mimori_request_secret") || has("mimori_mcp_call") || !has("mimori_send_to_user") {
		t.Fatal(tools)
	}
	if _, err := r.toolCapabilities("*"); err != nil {
		t.Fatal(err)
	}
	q := map[string]string{"requestId": "one", "message": "途中報告"}
	for range 2 {
		if _, err := r.progressMessage(q); err != nil {
			t.Fatal(err)
		}
	}
	q["message"] = "substituted"
	if _, err := r.progressMessage(q); err == nil {
		t.Fatal("conflicting progress")
	}
	text := issue(t, m, "read", s.ID, Request{}).Text
	if strings.Count(text, "途中報告") != 1 || strings.Contains(text, "substituted") {
		t.Fatal(text)
	}
	if control(m, "force-stop", s.ID, Request{Run: res.RunID}).Error == "" {
		t.Fatal("bypassed normal cancellation")
	}
	issue(t, m, "steer", s.ID, Request{Run: res.RunID, Prompt: "done"})
	complete(t, m, s.ID, res.RunID)
	if _, err := r.progressMessage(q); err == nil {
		t.Fatal("inactive update")
	}
	result := issue(t, m, "result", s.ID, Request{}).Records[0]
	if result.Status != turn.Completed || strings.Contains(result.Answer, "途中報告") {
		t.Fatal(result)
	}
	data, err := os.ReadFile(m.file)
	if err != nil || strings.Contains(string(data), "途中報告") {
		t.Fatal("unretained progress on disk", err)
	}
	change("unregister", project.Request{ID: add.ID})
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	change("add", project.Request{ID: add.ID, Folders: []string{dir}})
	if x := control(m, "send", s.ID, Request{Prompt: "stale"}); x.Error == "" {
		t.Fatal("reused a different registration")
	}
}
func TestTurnDataIsNotPolicy(t *testing.T) {
	m := claudeFixture(t)
	r := &run{manager: m, s: &session{Summary: Summary{Driver: m.provider, Reviews: true}}, goalID: "g", goalText: "user condition", contract: "registered", schema: raw(fields{"type": "string", "description": "user schema"})}
	_, app := r.tools()
	data := r.turnData()
	for _, v := range []string{"user condition", "user schema"} {
		if strings.Contains(app, v) || !strings.Contains(data, v) {
			t.Fatal(app, data)
		}
	}
}

func TestOutputRegistrationOnResumedCodex(t *testing.T) {
	installCodexFixture(t)
	dir := filepath.Join(t.TempDir(), "private", "codex")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	open := func() *manager {
		t.Helper()
		m, err := load(dir, "codex")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := open()
	configure := func(enabled bool) {
		t.Helper()
		if _, err := project.Change(t.Context(), m.stateRoot(), "defaults", project.Request{Settings: project.Settings{Tools: map[string]bool{outputTool.Name: enabled}}}); err != nil {
			t.Fatal(err)
		}
	}
	start := func(enabled bool) string {
		t.Helper()
		configure(enabled)
		r := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "model"})
		complete(t, m, r.ID, r.RunID)
		return r.ID
	}
	denied, ready := start(false), start(true)
	m.close()
	m = open()
	defer m.close()
	q := Request{Prompt: "model", Options: Options{Schema: raw(fields{"type": "string"})}}
	assertDenied := func(id string) {
		t.Helper()
		if r := control(m, "send", id, q); r.Error == "" {
			t.Fatal("accepted unsupported output", r)
		}
		if r := control(m, "goal-set", id, Request{Prompt: "finish"}); r.Error == "" {
			t.Fatal("accepted goal without output tool", r)
		}
		if r := issue(t, m, "history", id, Request{}); len(r.Records) != 1 {
			t.Fatal(r)
		}
	}
	assertDenied(denied)
	configure(false)
	assertDenied(ready)
	configure(true)
	for _, id := range []string{ready, denied} {
		q.NewSession = id == denied
		sent := issue(t, m, "send", id, q)
		complete(t, m, id, sent.RunID)
	}
}
