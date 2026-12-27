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

func TestAutomaticThreadTitle(t *testing.T) {
	m := claudeFixture(t)
	first := claudeRequest(t, m, Request{Prompt: "  調査\n　 \t" + strings.Repeat("あ", 80)}, turn.Completed)
	next := claudeRequest(t, m, Request{ID: first.ID, Prompt: "follow up"}, turn.Completed)
	if want := "調査 " + strings.Repeat("あ", 69); first.Threads[0].Title != want || next.Threads[0].Title != want {
		t.Fatal(first.Threads, next.Threads)
	}
}

func TestNamedThreadsAndLiveRename(t *testing.T) {
	m := claudeFixture(t)
	title, model, effort, plan := "　調査  A ", "sonnet", "high", true
	pending := claudeRequest(t, m, Request{Op: "send-named", Title: &title, Prompt: "approve",
		Model: &model, Effort: &effort, Plan: &plan}, turn.Waiting)
	parent := pending.Threads[0]
	if parent.Title != "調査  A" || parent.Model != model || parent.Effort != effort || !parent.Plan {
		t.Fatal(parent)
	}
	renamed := strings.Repeat("界", 72)
	got := m.handle(Request{Op: "rename", Provider: m.provider, ID: parent.ID, PreviousTitle: &parent.Title, Title: &renamed})
	parent.Title = renamed
	if got.Error != "" || got.ID != parent.ID || got.Threads[0] != parent || got.Text != pending.Text ||
		len(got.Pending) != 1 || got.Pending[0].ID != pending.Pending[0].ID {
		t.Fatal("renaming changed the pending turn", got)
	}
	side := "別の質問"
	child := claudeRequest(t, m, Request{Op: "btw-named", ID: parent.ID, Title: &side, Prompt: "fork"}, turn.Completed)
	// A waiting parent sorts ahead of its completed branch.
	if child.Threads[0] != parent || child.Threads[1].Title != side || child.Threads[1].ParentID != parent.ID ||
		!strings.Contains(child.Text, "reply:fork") || strings.Contains(child.Text, side) {
		t.Fatal("named branch affected its parent or prompt", child)
	}
	done := claudeRequest(t, m, Request{Op: "allow", ID: parent.ID, Run: parent.Run, Decision: pending.Pending[0].ID}, turn.Completed)
	if !strings.Contains(done.Text, "reply:approve") || strings.Contains(done.Text, "調査") || strings.Contains(done.Text, renamed) {
		t.Fatal("title leaked into transcript", done)
	}
	saved, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	if main, fork := saved.threads[parent.ID], saved.threads[child.ID]; main.Title != renamed || fork.Title != side ||
		main.text.String() != "" || fork.text.String() != "" || main.Native != parent.Native || fork.ParentID != main.ID {
		t.Fatal("names must persist independently of history", main.Summary, fork.Summary)
	}
}

func TestTitleGuards(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	original := Summary{ID: "one", Title: "before", Cwd: dir, Native: "existing"}
	m.threads[original.ID] = &session{Summary: original}
	reject := func(q Request) {
		t.Helper()
		q.Provider, q.Cwd = m.provider, dir
		if res := m.handle(q); res.Error == "" || len(m.threads) != 1 || m.threads[original.ID].Summary != original {
			t.Fatal("invalid title request changed state", q, res)
		}
	}
	newTitle, stale := "after", "stale"
	create := Request{Op: "send-named", Prompt: "private first prompt"}
	rename := Request{Op: "rename", ID: original.ID, PreviousTitle: &original.Title}
	reject(create)
	reject(rename)
	for _, title := range []string{"", " 　", "first\nsecond", "a\tb", "end\r", "a\u2028b", "a\u2029b", "\xff", strings.Repeat("あ", 73)} {
		create.Title, rename.Title = &title, &title
		reject(create)
		reject(rename)
	}
	reject(Request{Op: "rename", ID: original.ID, Title: &newTitle})
	reject(Request{Op: "rename", ID: original.ID, Title: &newTitle, PreviousTitle: &stale})
	reject(Request{Op: "send", Title: &newTitle, Prompt: "unexpected"})
	reject(Request{Op: "send-named", ID: original.ID, Title: &newTitle, Prompt: "unexpected"})
	reject(Request{Op: "btw-named", ID: original.ID, Prompt: "unexpected"})
	reject(Request{Op: "btw-named", Title: &newTitle, Prompt: "unexpected"})
	if _, err := os.Stat(m.file); !os.IsNotExist(err) {
		t.Fatal("rejected request modified the thread index")
	}
	// A failed write rolls back both creation and rename.
	m.file = filepath.Join(dir, "missing", "threads.json")
	create.Title, rename.Title = &newTitle, &newTitle
	reject(create)
	reject(rename)
	m.file, m.provider = filepath.Join(dir, "threads.json"), "bedrock"
	rename.Provider = m.provider
	if res := m.handle(rename); res.Error != "" || res.Threads[0].Title != newTitle {
		t.Fatal("legacy thread rename", res)
	}
}

func TestRejectInvalidOrStaleModelBeforeSending(t *testing.T) {
	dir := t.TempDir()
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	s := &session{Summary: Summary{ID: "one", Cwd: dir, Native: "existing", Model: "current"}}
	m.threads[s.ID] = s
	reject := func(q Request) {
		t.Helper()
		q.ID, q.Provider, q.Prompt = s.ID, m.provider, "must not be sent"
		if res := m.handle(q); res.Error == "" || s.active != nil || s.Model != "current" {
			t.Fatal("accepted invalid model change", res)
		}
	}
	for _, invalid := range []string{"--help", "two words", "id\n", "id\x00", strings.Repeat("x", 257)} {
		reject(Request{Op: "send-model", Model: &invalid})
	}
	reject(Request{Op: "send-model"})
	reject(Request{Op: "send-mode"})
	reject(Request{Op: "btw-mode"})
	on := true
	reject(Request{Op: "send-mode", Plan: &on, PreviousPlan: &on})
	old, next := "stale", "next"
	reject(Request{Op: "send-model", Model: &next, PreviousModel: &old})
	high, low, empty := "high", "low", ""
	reject(Request{Op: "send-effort", Model: &next})
	reject(Request{Op: "send-effort", Effort: &high})
	for _, invalid := range []string{"--low", "two words", "high\n", strings.Repeat("a", 33)} {
		reject(Request{Op: "send-effort", Model: &next, Effort: &invalid})
	}
	s.Effort = high
	reject(Request{Op: "send-effort", Model: &s.Model, Effort: &high, PreviousEffort: &low})
	reject(Request{Op: "send-effort", Model: &next, Effort: &empty})
	reject(Request{Op: "send-model", Model: &next})
	if s.Effort != high {
		t.Fatal("rejected change mutated the thread effort")
	}
	m.provider = "claude-code"
	unsupported := "ultra"
	reject(Request{Op: "send-effort", Model: &next, Effort: &unsupported})
	m.provider = "bedrock"
	reject(Request{Op: "send-mode", Plan: &on})
	reject(Request{Op: "send-model", Model: &next})
	reject(Request{Op: "send-effort", Model: &next, Effort: &high})
	if _, err := os.Stat(m.file); !os.IsNotExist(err) {
		t.Fatal("rejected request modified the thread index")
	}
}

func TestBtwRequiresValidParent(t *testing.T) {
	dir := t.TempDir()
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	parent := &session{Summary: Summary{ID: "main", Cwd: dir, Native: "native", Model: "current"}}
	m.threads[parent.ID] = parent
	q := Request{Op: "btw", Provider: m.provider, Prompt: "question", Cwd: t.TempDir()}
	reject := func(reason string) {
		t.Helper()
		before := parent.Summary
		res := m.handle(q)
		if !strings.Contains(res.Error, reason) || len(m.threads) != 1 || parent.Summary != before {
			t.Fatalf("expected %q without changing the parent, got %+v", reason, res)
		}
	}
	reject("main session")
	q.ID = parent.ID
	parent.Archived = true
	reject("main session")
	parent.Archived, parent.Native = false, ""
	reject("main session")
	parent.Native, parent.ParentID = "native", "root"
	reject("main session")
	parent.ParentID = ""
	stale := "old"
	q.PreviousModel = &stale
	reject("model or effort changed")
	q.PreviousModel = nil
	// The request's own valid Cwd must not bypass the parent identity check.
	parent.cwdID = "replaced"
	reject("working directory changed")
	parent.cwdID = ""
	m.file = filepath.Join(dir, "missing", "threads.json")
	reject("missing")
	for _, provider := range []string{"claude", "bedrock"} {
		m.provider, q.Provider = provider, provider
		reject("existing threads only")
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
