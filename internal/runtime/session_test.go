package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestListBeforeSelection(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	for _, provider := range []string{"codex", "claude-code", "claude", "bedrock"} {
		r, err := Call(Request{Op: "list", Dir: root, Provider: provider})
		if err != nil || r.Error != "" || r.Threads == nil || len(r.Threads) != 0 {
			t.Fatalf("%s before selection: %+v %v", provider, r, err)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("listing created state before selection: %v", err)
	}
	// A saved session stays visible when its executable is no longer present.
	t.Setenv("PATH", "")
	dir := filepath.Join(root, "claude")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "threads.json")
	if err := os.WriteFile(file, []byte(`[{"ID":"previous"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	q := Request{Op: "list", Dir: root, Provider: "claude"}
	r, err := Call(q)
	if err != nil || len(r.Threads) != 1 || r.Threads[0].ID != "previous" {
		t.Fatalf("existing session missing: %+v %v", r, err)
	}
	if err := os.WriteFile(file, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(q); err == nil {
		t.Fatal("corrupt index reported as empty")
	}
}

func TestLocalClaudeSelection(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "claude")
	marker := filepath.Join(dir, "invoked")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\n: > \"$HOME/invoked\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	oldNode, oldBridge := node, bridge
	t.Cleanup(func() { node, bridge = oldNode, oldBridge })
	node, bridge = "node", "bridge.js"
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("AWS_REGION", "")
	t.Setenv("MIMORI_BEDROCK_MODEL", "")
	if _, err := Call(Request{Op: "probe", Provider: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("MIMORI_BEDROCK_MODEL", "legacy-model")
	r := &run{manager: &manager{provider: "claude-code"}}
	env, binary, model, err := r.claudeEnvironment()
	if err != nil || env != nil || binary != cli || model != "" {
		t.Fatalf("expected the local CLI with inherited settings, got %q, %q, %v", binary, model, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("selection ran the CLI")
	}
	for _, provider := range []string{"claude", "bedrock"} {
		if _, err := Call(Request{Op: "probe", Provider: provider}); err == nil {
			t.Fatalf("legacy provider %s is selectable", provider)
		}
		m, err := load(dir, provider)
		if err != nil {
			t.Fatal(err)
		}
		res := m.handle(Request{Op: "send", Provider: provider, Prompt: "test", Cwd: dir})
		if !strings.Contains(res.Error, "existing threads only") || len(m.threads) != 0 {
			t.Fatalf("%s accepted a new thread: %+v", provider, res)
		}
	}
}

func TestHistoryAndUnreadAfterDisconnect(t *testing.T) {
	dir := t.TempDir()
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	s := &session{Summary: Summary{ID: "one", Title: "Test", Native: "provider-id", Cwd: dir, Run: "run-2", Status: turn.Running}}
	m.threads[s.ID] = s
	s.append("before opt-in\n")
	s.keep = true
	s.append("saved reply\n")
	s.keep = false
	s.append("after opt-out\n")
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(m.file)
	if err != nil || st.Mode().Perm()&0077 != 0 {
		t.Fatalf("permissions: %v %v", st, err)
	}
	m, err = load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	list := m.handle(Request{Op: "list", Provider: "codex"})
	b, err := json.Marshal(list)
	if err != nil || strings.Contains(string(b), "saved reply") || len(list.Threads) != 1 {
		t.Fatalf("leaked history: %s", b)
	}
	row := list.Threads[0]
	if row.Run != "" || row.Status != turn.Disconnected || row.Result != "run-2" || !row.Unread {
		t.Fatal(row)
	}
	q := Request{Provider: "codex", Op: "read", ID: "one", Run: "run-1"}
	if r := m.handle(q); r.Error == "" {
		t.Fatal("acknowledged the wrong result")
	}
	q.Run = "run-2"
	if r := m.handle(q); r.Error != "" || r.Threads[0].Unread || r.Text != "saved reply\n" {
		t.Fatal(r)
	}
	yes := true
	for _, op := range []string{"pin", "archive"} {
		for range 2 {
			if r := m.handle(Request{Op: op, ID: "one", Provider: "codex", Value: &yes}); r.Error != "" {
				t.Fatal(r.Error)
			}
		}
	}
	m, err = load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if got := m.threads["one"]; !got.Pinned || !got.Archived || got.Unread || got.Native != "provider-id" {
		t.Fatal(got)
	}
}

func TestOneShotQuestions(t *testing.T) {
	m := &manager{provider: "codex", threads: map[string]*session{}}
	k := turn.Key{Connection: "c", Thread: "a", Turn: "r"}
	machine, err := turn.Start(k)
	if err != nil {
		t.Fatal(err)
	}
	original, replacement := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "work")
	if err := os.Symlink(original, link); err != nil {
		t.Fatal(err)
	}
	s := &session{Summary: Summary{ID: k.Thread, Run: k.Turn, Cwd: link}}
	if err := s.checkDirectory(); err != nil {
		t.Fatal(err)
	}
	r := &run{manager: m, s: s, key: k, state: machine, pending: make(map[string]*prompt)}
	s.active = r
	m.threads[s.ID] = s
	question := Question{ID: "q", Text: "Choose", Multi: true, Options: []string{"A", "B"}}
	id, ch := r.askQuestion("test", []Question{question})
	q := Request{Op: "answer", Provider: "codex", ID: k.Thread, Run: k.Turn, Decision: id}
	for _, bad := range []map[string][]string{nil, {"wrong": {"A"}}, {"q": {"A", "A"}}, {"q": {"other"}}} {
		q.Answers = bad
		if m.handle(q).Error == "" {
			t.Fatal("accepted", bad)
		}
	}
	q.Answers = map[string][]string{"q": {"A", "B"}}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement, link); err != nil {
		t.Fatal(err)
	}
	if r := m.handle(q); !strings.Contains(r.Error, "directory changed") {
		t.Fatal("answered after symlink retarget", r)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, link); err != nil {
		t.Fatal(err)
	}
	if m.handle(q).Error != "" || m.handle(q).Error == "" {
		t.Fatal("decision must succeed exactly once")
	}
	if got := <-ch; len(got["q"]) != 2 {
		t.Fatal(got)
	}
	id, ch = r.askQuestion("ask", []Question{question})
	r.expire(id)
	if _, ok := <-ch; ok || s.Status != turn.Running {
		t.Fatal("expired answer survived")
	}
	id, ch = r.askQuestion("ask", []Question{question})
	q.Decision = id
	q.Op = "deny"
	if m.handle(q).Error != "" || <-ch != nil {
		t.Fatal("question was not declined")
	}
}

func TestFailedDraftIsPrivate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir) // force the harness to fail without launching anything
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	prompt := strings.Repeat("p", 80) + "unsent text beyond the public title"
	result := m.handle(Request{Provider: "codex", Op: "send", Cwd: dir, Prompt: prompt})
	if result.Error != "" {
		t.Fatal(result.Error)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		r := m.handle(Request{Provider: "codex", Op: "list", ID: result.ID})
		if r.Threads[0].Status == turn.Failed {
			if r.Draft != prompt || r.Threads[0].Native != "" {
				t.Fatal(r)
			}
			all := m.handle(Request{Provider: "codex", Op: "list"})
			data, err := os.ReadFile(m.file)
			if err != nil || all.Draft != "" || strings.Contains(string(data), "unsent text") {
				t.Fatal("leaked draft")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("missing failure")
}
