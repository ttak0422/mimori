package runtime

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func control(m *manager, action, id string, q Request) Response {
	q.Action, q.ID, q.Protocol, q.Op, q.Provider = action, id, ProtocolVersion, "thread", m.provider
	return m.handle(q)
}
func issue(t *testing.T, m *manager, action, id string, q Request) Response {
	t.Helper()
	res := control(m, action, id, q)
	if res.Error != "" {
		t.Fatalf("%s: %s", action, res.Error)
	}
	return res
}
func complete(t *testing.T, m *manager, id, run string) Response {
	t.Helper()
	res := issue(t, m, "wait", id, Request{Run: run, Options: Options{Timeout: 4000}})
	if res.Timeout || res.Status != turn.Completed {
		t.Fatalf("not complete: %s %s %v", res.Status, res.Reason, control(m, "result", id, Request{}).Records)
	}
	return res
}

func TestAdmitConcurrentReplayAndInterrupt(t *testing.T) {
	m := claudeFixture(t)
	q := Request{Cwd: t.TempDir(), Options: Options{Token: "first", FirstNotify: true}}
	var wg sync.WaitGroup
	results := make([]Response, 16)
	for i := range results {
		wg.Go(func() { results[i] = control(m, "launch", "", q) })
	}
	wg.Wait()
	id := results[0].ID
	accepted := 0
	for _, v := range results {
		if v.Error != "" || id == "" || v.ID != id || v.Route != "idle" || v.Status != "idle" {
			t.Fatal(v)
		}
		if !v.Replayed {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatal(accepted)
	}
	q.Prompt = "changed"
	if control(m, "launch", "", q).Error == "" {
		t.Fatal("reused ID with a new prompt")
	}
	q.Prompt = "stay running"
	q.Token = "abc"
	start := issue(t, m, "send", id, q)
	awaitReview(t, m, id, func(s Summary, _ Response) bool { return s.CanSteer })
	again := issue(t, m, "send", id, q)
	if !again.Replayed || again.RunID != start.RunID || again.Route != start.Route {
		t.Fatal(again)
	}
	timeout := issue(t, m, "wait", id, Request{Options: Options{Timeout: 1}})
	if !timeout.Timeout {
		t.Fatal(timeout)
	}
	finished := make(chan Response, 1)
	go func() { finished <- control(m, "wait", id, Request{Run: start.RunID, Options: Options{Timeout: 3000}}) }()
	issue(t, m, "stop", id, Request{Run: start.RunID})
	if got := <-finished; got.Status != turn.Interrupted || got.Timeout {
		t.Fatal(got)
	}
	next := issue(t, m, "retry", id, Request{Run: start.RunID, Prompt: "approve"})
	got := issue(t, m, "wait", id, Request{Run: next.RunID, Options: Options{Timeout: 4000}})
	if got.Reason != "input" || len(got.Pending) != 1 {
		t.Fatal(got)
	}
	if control(m, "stop", id, Request{Run: start.RunID}).Error == "" {
		t.Fatal("stale stop")
	}
	dec := Request{Decision: got.Pending[0].ID, Run: next.RunID}
	issue(t, m, "allow", id, dec)
	if control(m, "allow", id, dec).Error == "" {
		t.Fatal("answered twice")
	}
	complete(t, m, id, next.RunID)
	if got := issue(t, m, "lookup", "", Request{Options: Options{Token: "abc"}}); got.RunID != start.RunID || got.Status != turn.Interrupted {
		t.Fatal(got)
	}
}

func TestRetainedQueueAttachmentScopeAndExpiry(t *testing.T) {
	m := claudeFixture(t)
	cwd := t.TempDir()
	idle := issue(t, m, "launch", "", Request{Cwd: cwd})
	id := issue(t, m, "launch", "", Request{Cwd: cwd, Prompt: "stay running"}).ID
	awaitReview(t, m, id, func(s Summary, _ Response) bool { return s.CanSteer })
	data := base64.StdEncoding.EncodeToString([]byte("attachment contents"))
	up := Request{Options: Options{Field: "text.md", Upload: data}}
	f := issue(t, m, "prepare", id, up).Files[0]
	q := Request{Prompt: "queue this", Options: Options{Token: "asset", Attachments: []string{f.ID}, Expires: time.Now().Add(time.Hour).UnixMilli()}}
	if control(m, "send", idle.ID, q).Error == "" {
		t.Fatal("stole another thread's pending file")
	}
	sent := issue(t, m, "queue", id, q)
	if len(issue(t, m, "attachment-list", id, Request{}).Files) != 0 {
		t.Fatal("pending body still available")
	}
	if replay := issue(t, m, "queue", id, q); !replay.Replayed || replay.RequestID != sent.RequestID {
		t.Fatal(replay)
	}
	q.Token = "again"
	if control(m, "queue", id, q).Error == "" {
		t.Fatal("reused a consumed file")
	}
	second := issue(t, m, "queue", id, Request{Prompt: "volatile"})
	first := issue(t, m, "queue-get", id, Request{Decision: sent.RequestID}).Queue[0]
	if first.Prompt != "queue this" || !strings.Contains(first.Payload, "attachment contents") {
		t.Fatal(first)
	}
	edit := Request{Decision: sent.RequestID, Prompt: "changed", Options: Options{Expected: digest(first)}}
	edited := issue(t, m, "queue-edit", id, edit)
	if edited.Queue[0].Payload != first.Payload || edited.Queue[0].Expires != first.Expires || control(m, "queue-edit", id, edit).Error == "" {
		t.Fatal(edited)
	}
	moved := issue(t, m, "queue-move", id, Request{Decision: second.RequestID, Options: Options{Before: &sent.RequestID}})
	if len(moved.Queue) != 2 || moved.Queue[0].ID != second.RequestID {
		t.Fatal(moved)
	}
	cold, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	list := issue(t, cold, "queue-list", id, Request{})
	if len(list.Queue) != 1 || list.Queue[0].Prompt != "changed" || list.Queue[0].Payload != first.Payload || list.Status != turn.Disconnected {
		t.Fatal(list)
	}
	issue(t, m, "unqueue", id, Request{Decision: second.RequestID})
	m.Lock()
	m.sweep(first.Expires + 1)
	m.Unlock()
	if got := issue(t, m, "queue-list", id, Request{}); len(got.Queue) > 0 || !got.Threads[0].NeedInput {
		t.Fatal(got)
	}
	if b, _ := os.ReadFile(m.file); bytes.Contains(b, []byte("attachment contents")) || bytes.Contains(b, []byte("volatile")) {
		t.Fatal("persisted expired or ephemeral data")
	}
}

func TestControlOutputLateSubmissionAndHistory(t *testing.T) {
	m := claudeFixture(t)
	schema := json.RawMessage(`{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"}},"additionalProperties":false}`)
	a := issue(t, m, "launch", "", Request{Prompt: "first", Cwd: t.TempDir(), Options: Options{Schema: schema}})
	complete(t, m, a.ID, a.RunID)
	b := issue(t, m, "send", a.ID, Request{Prompt: "stay running"})
	awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	m.Lock()
	r := m.threads[a.ID].active
	m.Unlock()
	if _, err := r.submit(b.RunID, `{"ok":true}`); err == nil {
		t.Fatal("wrong request accepted")
	}
	if _, err := r.submit(a.RunID, `{"ok":4}`); err == nil || !strings.Contains(err.Error(), "schema") {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := r.submit(a.RunID, `{"ok":true}`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.submit(a.RunID, `{"ok":false}`); err == nil {
		t.Fatal("superseded result")
	}
	issue(t, m, "steer", a.ID, Request{Run: b.RunID, Prompt: "done"})
	out := issue(t, m, "wait", a.ID, Request{Run: a.RunID, Options: Options{UntilOutput: true, Settled: true, Timeout: 2000}})
	if out.Timeout || out.ResultRun != b.RunID || out.Output == nil || string(out.Output.Value) != `{"ok":true}` {
		t.Fatal(out)
	}
	if _, err := r.submit(a.RunID, `{"ok":true}`); err == nil {
		t.Fatal("closed connection accepted")
	}
	if data, err := os.ReadFile(m.file); err != nil || bytes.Contains(data, []byte("additionalProperties")) || bytes.Contains(data, []byte("stay running")) || bytes.Contains(data, []byte("reply:")) {
		t.Fatal("body on disk", err)
	}
}

func TestControlStableContextAndPrivateData(t *testing.T) {
	m := claudeFixture(t)
	cwd := t.TempDir()
	a := issue(t, m, "launch", "", Request{Prompt: "忘れない", Cwd: cwd, History: true})
	complete(t, m, a.ID, a.RunID)
	b := issue(t, m, "send", a.ID, Request{Prompt: "private"})
	complete(t, m, b.ID, b.RunID)
	c := issue(t, m, "send", a.ID, Request{Prompt: "今の依頼", History: true})
	complete(t, m, a.ID, c.RunID)
	branch := issue(t, m, "branch", "", Request{Run: a.RunID, Prompt: "branch", Options: Options{Source: a.ID}})
	complete(t, m, branch.ID, branch.RunID)
	answer := issue(t, m, "read", branch.ID, Request{Run: branch.RunID}).Text
	if !strings.Contains(answer, "忘れない") || strings.Contains(answer, "private") || strings.Contains(answer, "今の依頼") {
		t.Fatal(answer)
	}
	importQ := Request{Run: c.RunID, Prompt: "bring", Options: Options{Source: a.ID}}
	imported := issue(t, m, "import", branch.ID, importQ)
	complete(t, m, branch.ID, imported.RunID)
	if control(m, "import", branch.ID, importQ).Error == "" {
		t.Fatal("duplicate import")
	}
	other := issue(t, m, "launch", "", Request{Cwd: t.TempDir()})
	if control(m, "import", other.ID, importQ).Error == "" {
		t.Fatal("cross project import")
	}
	issue(t, m, "compact", a.ID, Request{Run: c.RunID})
	d := issue(t, m, "send", a.ID, Request{Prompt: "new"})
	complete(t, m, d.ID, d.RunID)
	result := issue(t, m, "read", a.ID, Request{Run: d.RunID}).Text
	if !strings.HasPrefix(result, "reply:new") || strings.Contains(result, "private") || !strings.Contains(result, "omitted") || !strings.Contains(result, "今の依頼") {
		t.Fatal(result)
	}
	items := issue(t, m, "history", a.ID, Request{Options: Options{Limit: 1, Reverse: true}})
	if !items.Partial || len(items.Records) != 1 || items.Records[0].Input != "new" || !items.Threads[0].Unread {
		t.Fatal(items)
	}
	p := issue(t, m, "read", a.ID, Request{Run: a.RunID, Options: Options{Field: "input", Limit: 4}})
	if p.Text != "忘" || p.Next != "3" {
		t.Fatal(p)
	}
	issue(t, m, "rewind", a.ID, Request{Run: a.RunID, Options: Options{Expected: d.RunID}})
	e := issue(t, m, "send", a.ID, Request{Prompt: "rewound"})
	complete(t, m, e.ID, e.RunID)
	if read := issue(t, m, "read", a.ID, Request{Run: e.RunID}); !strings.Contains(read.Text, "忘れない") || strings.Contains(read.Text, "今の依頼") {
		t.Fatal(read.Text)
	}
	issue(t, m, "purge", a.ID, Request{Options: Options{Expected: e.RunID}})
	if got := issue(t, m, "read", a.ID, Request{}); got.Text != "" {
		t.Fatal(got)
	}
	if b, _ := os.ReadFile(m.file); bytes.Contains(b, []byte("忘れない")) {
		t.Fatal("purge retained saved body")
	}
}

func TestColdMigrationAndAdmissionBoundaries(t *testing.T) {
	m := claudeFixture(t)
	cwd := t.TempDir()
	old := []storedThread{{Summary: Summary{ID: "master", Native: "1", Title: "one", Cwd: cwd}}, {Summary: Summary{ID: "aside", Native: "2", ParentID: "master", Title: "two", Cwd: cwd}}}
	data, _ := json.Marshal(old)
	dir := filepath.Dir(m.file)
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(m.file, data)
	cold, err := load(dir, m.provider)
	if err != nil || cold.threads["aside"].ParentID != "master" {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "threads.v1.json")
	if _, err = os.Stat(backup); !os.IsNotExist(err) {
		t.Fatal("read wrote backup")
	}
	write(backup, []byte("other"))
	if err = cold.save(); err == nil {
		t.Fatal("overwrote another backup")
	}
	if b, _ := os.ReadFile(m.file); !bytes.Equal(data, b) {
		t.Fatal("failed migration changed input")
	}
	if err = os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	if err = cold.save(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(backup); !bytes.Equal(data, b) {
		t.Fatal("backup differs")
	}
	if b, _ := os.ReadFile(m.file); json.Unmarshal(b, &old) == nil {
		t.Fatal("v1 writer can open new format")
	}
	write(m.file, []byte(`{"Version":99,"Threads":[]}`))
	if _, err = load(dir, m.provider); err == nil {
		t.Fatal("accepted future schema")
	}
	write(m.file, data)
	restored, err := load(dir, m.provider)
	if err != nil || restored.threads["aside"].ParentID != "master" {
		t.Fatal("lost restored fork", err)
	}
	for i, phase := range []string{"accepted", "dispatching", "accepted", "accepted"} {
		id := string(rune('a' + i))
		s := &session{Summary: Summary{ID: id, Run: id, Updated: 10, Status: turn.Running, Cwd: cwd}, runs: []RunRecord{{ID: id, Phase: phase, Status: turn.Running}}}
		if i != 2 {
			s.outbox = &Unsent{Run: id, Prompt: "replay " + id, Until: time.Now().Add(time.Hour).UnixMilli()}
		}
		if i == 3 {
			s.outbox.Until = 1
		}
		restored.threads[id] = s
	}
	if err = restored.save(); err != nil {
		t.Fatal(err)
	}
	reboot, err := loadThreads(dir, m.provider, true)
	if err != nil {
		t.Fatal(err)
	}
	defer reboot.close()
	reboot.recoverAccepted()
	complete(t, reboot, "a", "a")
	if r := issue(t, reboot, "result", "a", Request{}); len(r.Records) != 1 || r.Records[0].Answer != "reply:replay a" || r.Records[0].Attempt == "" {
		t.Fatal(r)
	}
	for _, id := range []string{"b", "c", "d"} {
		if st := issue(t, reboot, "status", id, Request{}); !st.Threads[0].NeedInput || st.Status != turn.Disconnected {
			t.Fatal(st)
		}
	}
	restarted, err := loadThreads(dir, m.provider, true)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.close()
	restarted.recoverAccepted()
	if r := issue(t, restarted, "history", "a", Request{}); len(r.Records) != 1 || r.Records[0].Input != "" || r.Status != turn.Completed {
		t.Fatal(r)
	}
	if b, _ := os.ReadFile(m.file); bytes.Contains(b, []byte("replay ")) {
		t.Fatal("retained unsent content")
	}
}

func TestControlReviewAndReadOnlyRoots(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	for _, action := range []string{"list", "search", "capabilities", "history", "wait", "attachment-list", "children", "questions", "lookup"} {
		if _, err := Call(Request{Dir: dir, Provider: "codex", Protocol: ProtocolVersion, Op: "thread", Options: Options{Action: action}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("reads created private directory")
	}
	m := claudeFixture(t)
	a := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "review/done", Options: Options{Role: "review"}})
	complete(t, m, a.ID, a.RunID)
	result := issue(t, m, "result", a.ID, Request{})
	rec := result.Records[0]
	if rec.Answer != "the review report" || rec.MessageRole != "assistant" || !rec.Final || rec.ContentType != "text/markdown" || rec.MessageID == "" {
		t.Fatal(result)
	}
	log := issue(t, m, "activities", a.ID, Request{Run: a.RunID}).Records[0]
	if log.Final || log.Answer != "" || log.ContentType != "" || log.MessageRole != "" {
		t.Fatal("activity was renderable", log)
	}
	rec.Partial = true
	if snapshotRecords([]RunRecord{rec})[0].Final {
		t.Fatal("marked a truncated answer complete")
	}
	if control(m, "send", a.ID, Request{Prompt: "regular"}).Error == "" {
		t.Fatal("standalone reviewer changed access")
	}
	if m.handle(Request{Op: "thread", Provider: m.provider, Protocol: ProtocolVersion - 1, Options: Options{Action: "launch"}}).Error == "" {
		t.Fatal("old protocol")
	}
}

func TestAdmittedQueueRunAndCorrectionReceipts(t *testing.T) {
	m := claudeFixture(t)
	a := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "stay running"})
	awaitReview(t, m, a.ID, func(x Summary, _ Response) bool { return x.CanSteer })
	q := Request{Prompt: "next", Options: Options{Token: "next"}}
	next := issue(t, m, "queue", a.ID, q)
	if next.RunID == "" || next.RunID == a.RunID || next.RequestID == next.RunID {
		t.Fatal(next)
	}
	second := issue(t, m, "queue", a.ID, Request{Prompt: "last"})
	partial := issue(t, m, "queue-list", a.ID, Request{Options: Options{Limit: 1}})
	if !partial.Partial || partial.Next != "1" || len(partial.Queue) != 1 || partial.Queue[0].RunID != next.RunID {
		t.Fatal(partial)
	}
	end := issue(t, m, "queue-list", a.ID, Request{Options: Options{Offset: 1, Limit: 1}})
	if end.Partial || len(end.Queue) != 1 || end.Queue[0].RunID != second.RunID {
		t.Fatal(end)
	}
	if v := issue(t, m, "queue-get", a.ID, Request{Run: second.RunID}); v.Queue[0].Prompt != "last" {
		t.Fatal(v)
	}
	issue(t, m, "unqueue", a.ID, Request{Decision: second.RequestID})
	v := issue(t, m, "wait", a.ID, Request{Run: next.RunID, Options: Options{Timeout: 25}})
	if !v.Timeout || v.RunID != next.RunID {
		t.Fatal(v)
	}
	steer := Request{Prompt: "done", Run: a.RunID, Options: Options{Token: "steer"}}
	issue(t, m, "steer", a.ID, steer)
	complete(t, m, a.ID, next.RunID)
	if replay := issue(t, m, "steer", a.ID, steer); !replay.Replayed || replay.RunID != a.RunID || replay.Reason != "acknowledged" {
		t.Fatal(replay)
	}
	for _, id := range []string{second.RunID, next.RunID} {
		if control(m, "queue-get", a.ID, Request{Run: id}).Error == "" {
			t.Fatal("already consumed", id)
		}
	}
	cold, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	if replay := issue(t, cold, "queue", a.ID, q); !replay.Replayed || replay.RunID != next.RunID || replay.Status != turn.Completed {
		t.Fatal(replay)
	}
}

func TestOutputContractsAcrossTurnsRestartAndExpiry(t *testing.T) {
	m := claudeFixture(t)
	until := time.Now().Add(time.Hour).UnixMilli()
	schema := json.RawMessage(`{"type":"integer"}`)
	a := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "one", Options: Options{Schema: schema, Expires: until}})
	complete(t, m, a.ID, a.RunID)
	b := issue(t, m, "send", a.ID, Request{Prompt: "stay running"})
	awaitReview(t, m, a.ID, func(x Summary, _ Response) bool { return x.CanSteer })
	m.Lock()
	r := m.threads[a.ID].active
	m.Unlock()
	if _, err := r.submit(a.RunID, "193721"); err != nil {
		t.Fatal(err)
	}
	issue(t, m, "steer", a.ID, Request{Run: b.RunID, Prompt: "done"})
	complete(t, m, a.ID, b.RunID)
	c := issue(t, m, "send", a.ID, Request{Prompt: "two", Options: Options{Schema: schema}})
	complete(t, m, a.ID, c.RunID)
	check := func(m *manager, body string) {
		t.Helper()
		v := issue(t, m, "wait", a.ID, Request{Run: a.RunID, Options: Options{Timeout: 100, UntilOutput: true}})
		if v.Timeout || v.ResultRun != b.RunID || v.Output == nil || v.Output.Requested != a.RunID || string(v.Output.Value) != body {
			t.Fatal(v)
		}
		got := issue(t, m, "result", a.ID, Request{Run: a.RunID})
		if got.ResultRun != b.RunID || got.Output == nil || string(got.Output.Value) != body {
			t.Fatal(got)
		}
	}
	check(m, "193721")
	cold, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	check(cold, "193721")
	cold.Lock()
	cold.sweep(until + 1)
	cold.Unlock()
	check(cold, "")
	if data, err := os.ReadFile(m.file); err != nil || strings.Contains(string(data), "193721") {
		t.Fatal(err, "expired retained body")
	}
}

func TestDormantBranchRewindAndModelSelection(t *testing.T) {
	m := claudeFixture(t)
	first := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "visible root", History: true})
	complete(t, m, first.ID, first.RunID)
	branch := issue(t, m, "branch", "", Request{Options: Options{Source: first.ID, Token: "fork"}})
	if branch.Route != "idle" || branch.RunID != "" || branch.Threads[0].ContextRun != first.RunID || branch.Threads[0].ContextSource != first.ID {
		t.Fatal(branch)
	}
	second := issue(t, m, "send", first.ID, Request{Prompt: "later change", History: true})
	complete(t, m, first.ID, second.RunID)
	for _, act := range []string{"send", "configure"} {
		if v := control(m, act, branch.ID, Request{Model: new("not advertised"), Prompt: "invalid"}); v.Error == "" {
			t.Fatal(act, v)
		}
	}
	if res := issue(t, m, "history", branch.ID, Request{}); len(res.Records) != 0 {
		t.Fatal(res)
	}
	expired := issue(t, m, "branch", "", Request{Options: Options{Source: first.ID}})
	issue(t, m, "rewind", first.ID, Request{Run: first.RunID, Options: Options{Expected: second.RunID}})
	if res := control(m, "send", expired.ID, Request{Prompt: "never"}); res.Error == "" {
		t.Fatal(res)
	}
	next := issue(t, m, "send", branch.ID, Request{Prompt: "start here", History: true})
	complete(t, m, next.ID, next.RunID)
	answer := issue(t, m, "read", branch.ID, Request{Run: next.RunID}).Text
	if !strings.Contains(answer, "visible root") || strings.Contains(answer, "later change") {
		t.Fatal(answer)
	}
	third := issue(t, m, "send", first.ID, Request{Prompt: "after rewind", History: true})
	complete(t, m, third.ID, third.RunID)
	if got := issue(t, m, "history", first.ID, Request{}); len(got.Records) != 2 || got.Records[1].ID != third.RunID {
		t.Fatal(got)
	}
	if got := issue(t, m, "history", first.ID, Request{Options: Options{All: true}}); len(got.Records) != 3 || !got.Records[1].Superseded {
		t.Fatal(got)
	}
	issue(t, m, "compact", first.ID, Request{})
	final := issue(t, m, "send", first.ID, Request{Prompt: "final"})
	complete(t, m, first.ID, final.RunID)
	if text := issue(t, m, "read", first.ID, Request{Run: final.RunID}).Text; strings.Contains(text, "later change") || !strings.Contains(text, "visible root") {
		t.Fatal(text)
	}
}

func TestAttachmentReferencesAreNotConversationImports(t *testing.T) {
	m := claudeFixture(t)
	dir := t.TempDir()
	src := issue(t, m, "launch", "", Request{Cwd: dir, Prompt: "private body", History: true})
	complete(t, m, src.ID, src.RunID)
	dst := issue(t, m, "launch", "", Request{Cwd: dir})
	other := issue(t, m, "launch", "", Request{Cwd: t.TempDir()})
	r := Reference{Kind: "thread", Thread: src.ID, Run: src.RunID}
	q := Request{Prompt: "metadata only", Options: Options{Token: "refs", References: []Reference{r, {Kind: "model", Instance: m.provider, Model: "fixture-small"}}}}
	if control(m, "send-attachments", dst.ID, Request{}).Error == "" || control(m, "send-attachments", other.ID, q).Error == "" {
		t.Fatal("invalid reference accepted")
	}
	sent := issue(t, m, "send-attachments", dst.ID, q)
	complete(t, m, dst.ID, sent.RunID)
	got := issue(t, m, "read", dst.ID, Request{Run: sent.RunID})
	if !strings.Contains(got.Text, src.ID) || strings.Contains(got.Text, "private body") || !strings.Contains(got.Text, "fixture-small") || got.Threads[0].Model != "" {
		t.Fatal(got)
	}
	if v := issue(t, m, "send-attachments", dst.ID, q); !v.Replayed || v.RunID != sent.RunID {
		t.Fatal(v)
	}
	q.Token = "too-many"
	q.References = make([]Reference, 9)
	if v := control(m, "send-attachments", dst.ID, q); v.Error == "" {
		t.Fatal(v)
	}
}

func TestIndexRejectsUnexpectedFilesAndMalformedStream(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "threads.json")
	for _, data := range []string{`{"Version":2,"Threads":[{}],"Threads":[]}`, `{"Version":2,"Threads":[{"ID":"x","Unknown":true}]}`,
		`{"Version":2,"Threads":[{"ID":"x"}]`, `{"Version":2,"Threads":[]}{}`, `[{"ID":"x"}][]`, `{"Version":2,"Threads":null}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := load(dir, "codex"); err == nil {
			t.Fatal("accepted", data)
		}
	}
	if err := os.WriteFile(path, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := load(dir, "codex"); err == nil {
		t.Fatal("read a world-readable index")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".other", path); err != nil {
		t.Fatal(err)
	}
	if _, err := load(dir, "codex"); err == nil {
		t.Fatal("followed a symbolic link")
	}
}
