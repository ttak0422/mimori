package application

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/flow"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

type fixture struct {
	t         *testing.T
	caller    call
	catalogue map[string]operation
	requests  []rt.Request
	woken     int
	failWake  bool
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, caller: call{Root: filepath.Join(t.TempDir(), "root"), Provider: "codex", Driver: "codex", Directory: t.TempDir(), DirectoryID: "original", Instance: "codex", Thread: "owner", Run: "current", Key: "one"}, catalogue: map[string]operation{}}
	svc := service{thread: func(q rt.Request) (rt.Response, error) {
		f.requests = append(f.requests, q)
		return rt.Response{Protocol: rt.ProtocolVersion, ID: q.ID, Pending: []rt.Approval{{Text: "local only"}}, Queue: []rt.QueuedPrompt{{Prompt: "local only"}}, Threads: []rt.Summary{{ID: q.ID, Cwd: f.caller.Directory, Directory: "original", Native: "local only"}}}, nil
	}, wake: func(_ context.Context, path string) (flow.ServiceStatus, error) {
		if path != f.caller.Root {
			t.Fatal("different root")
		}
		f.woken++
		if f.failWake {
			return flow.ServiceStatus{}, errors.New("launch failed")
		}
		return flow.ServiceStatus{Running: true}, nil
	}}
	for _, o := range svc.operations() {
		if _, ok := f.catalogue[o.Name]; ok || o.Name == "" || o.Description == "" || o.Arguments == "" || !o.ReadOnly && !o.Confirm {
			t.Fatal(o)
		}
		if _, _, err := o.Bind(json.RawMessage(`{"Owner":"stolen","Dir":"/"}`)); err == nil {
			t.Fatal(o.Name, "accepted extra arguments")
		}
		f.catalogue[o.Name] = o
	}
	return f
}
func (f *fixture) run(name, raw string) (any, error) {
	f.t.Helper()
	o, ok := f.catalogue[name]
	if !ok {
		f.t.Fatal(name)
	}
	_, invoke, err := o.Bind([]byte(raw))
	if err != nil {
		return nil, err
	}
	return invoke(f.t.Context(), f.caller)
}
func (f *fixture) must(name, raw string) any {
	f.t.Helper()
	v, err := f.run(name, raw)
	if err != nil {
		f.t.Fatal(name, err)
	}
	return v
}
func TestScopedOperations(t *testing.T) {
	f := setup(t)
	if _, err := f.run("thread.launch", `{"Thread":"other"}`); err == nil {
		t.Fatal("injected caller")
	}
	f.must("thread.launch", `{"Title":"independent","Prompt":"hello","Plan":true}`)
	q := f.requests[0]
	if q.Op != "thread" || q.Action != "launch" || q.Protocol != rt.ProtocolVersion || q.Token != "one" || q.Cwd != f.caller.Directory || q.Provider != "codex" || q.Target != q.Provider || q.Plan == nil || !*q.Plan {
		t.Fatal(q)
	}
	reply := f.must("thread.send", `{"ID":"peer","Prompt":"hello"}`).(rt.Response)
	q = f.requests[1]
	if q.Scope == nil || q.Scope.DirectoryID != "original" || q.Scope.Except != f.caller.Thread || len(reply.Pending) != 0 || len(reply.Queue) != 0 || reply.Threads[0].Native != "" {
		t.Fatal(q, reply)
	}
	if len(f.must("link.list", "{}").([]flow.Link)) != 0 {
		t.Fatal("initial links")
	}
	raw := `{"Source":"github-pr","Target":"https://github.com/acme/lib/pull/14","Position":2,"ReviewOnly":true}`
	linked := f.must("link.add", raw).(flow.Link)
	if linked.Thread != f.caller.Thread || linked.Position != 2 || !linked.ReviewOnly || linked.Rev != 1 {
		t.Fatal(linked)
	}
	if v := f.must("link.add", raw).(flow.Link); v.ID != linked.ID || v.Rev != linked.Rev {
		t.Fatal(v)
	}
	remove := `{"ID":"` + linked.ID + `","Rev":1}`
	f.caller.Thread = "other"
	if _, err := f.run("link.remove", remove); !errors.Is(err, outside) {
		t.Fatal(err)
	}
	if _, err := f.run("watch.start", remove); err == nil {
		t.Fatal("unowned link")
	}
	f.caller.Thread = linked.Thread
	f.must("link.remove", remove)
	if len(f.must("link.list", "{}").([]flow.Link)) != 0 {
		t.Fatal("not detached")
	}
}
func TestConfiguredWorkflowAndSchedule(t *testing.T) {
	f := setup(t)
	e, err := flow.Open(f.caller.Root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	d := flow.Definition{Name: "approved", Version: "v1", Steps: []flow.Step{{Name: "finish", Kind: "return", Value: json.RawMessage("true")}}}
	if err = e.Define(t.Context(), d, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = f.run("workflow.start", `{"Definition":"approved"}`); err == nil {
		t.Fatal("unversioned start")
	}
	request := `{"Definition":"approved","Version":"v1","Input":{"a":"once"}}`
	f.failWake = true
	if _, err = f.run("workflow.start", request); err == nil || !strings.Contains(err.Error(), "accepted") {
		t.Fatal(err)
	}
	f.failWake = false
	r := f.must("workflow.start", request).(flow.Run)
	rows := f.must("workflow.list", "{}").([]flow.Summary)
	if len(rows) != 1 || r.ID == "" || r.ID != rows[0].ID {
		t.Fatal(r, rows)
	}
	if _, err = f.run("workflow.start", strings.Replace(request, "once", "again", 1)); err == nil {
		t.Fatal("conflicting retry")
	}
	f.caller.Key = "two"
	schedule := f.must("schedule.set", `{"ID":"daily","Mode":"continue","Prompt":"check build","Timing":{"Kind":"fixed_time","Zone":"Asia/Tokyo","Time":"09:00"}}`).(flow.Schedule)
	if schedule.Target.Thread != f.caller.Thread || schedule.Target.Cwd != f.caller.Directory || schedule.Next <= time.Now().UnixMilli() {
		t.Fatal(schedule)
	}
	if _, err = f.run("schedule.run", `{"ID":"daily","Rev":25}`); err == nil {
		t.Fatal("stale schedule")
	}
	f.must("schedule.run", `{"ID":"daily","Rev":1}`)
	again := f.must("schedule.run", `{"ID":"daily","Rev":1}`).(flow.Schedule)
	if again.Queued != 1 {
		t.Fatal(again)
	}
}
func TestAtomicStackAndReviewOnlyWrites(t *testing.T) {
	f := setup(t)
	target := "https://github.com/acme/lib/pull/10"
	first := `{"Source":"github-pr","Target":"` + target + `","Position":1,"ReviewOnly":true}`
	second := `{"Source":"github-pr","Target":"https://github.com/acme/lib/pull/11","Position":2}`
	args := `{"Links":[` + first + "," + second + `]}`
	for _, invalid := range []string{strings.Replace(args, `"Position":2`, `"Position":2,"Rev":42`, 1), strings.Replace(args, "/pull/11", "/pull/10", 1)} {
		if _, err := f.run("link.batch", invalid); err == nil {
			t.Fatal("invalid batch accepted")
		}
		if got := f.must("link.list", "{}").([]flow.Link); len(got) != 0 {
			t.Fatal("partial write", got)
		}
	}
	for range 2 {
		got := f.must("link.batch", args).([]flow.Link)
		if len(got) != 2 || got[0].Rev != 1 || got[1].Rev != 1 {
			t.Fatal(got)
		}
	}
	if _, err := f.run("pull.merge", `{"plan":{"source":"github-pr","target":"https://github.com/ACME/Lib/pull/10"},"method":"merge"}`); err == nil || !strings.Contains(err.Error(), "review-only") {
		t.Fatal(err)
	}
	if err := checkWrite(t.Context(), f.caller, "github-pr", "https://github.com/acme/lib/pull/11"); err != nil {
		t.Fatal(err)
	}
	f.caller.Thread = "different"
	if err := checkWrite(t.Context(), f.caller, "github-pr", target); err != nil {
		t.Fatal(err)
	}
}

func TestScopedQuestionsAndQueueOperations(t *testing.T) {
	f := setup(t)
	for _, name := range []string{"thread.questions", "thread.answer", "thread.queue-edit", "thread.queue-list", "thread.queue-get", "thread.queue-move", "thread.unqueue", "thread.steer-queued", "thread.force-stop", "thread.stop-tree"} {
		if op := f.catalogue[name]; !op.Confirm {
			t.Fatal("no consent", name)
		}
	}
	if reply := f.must("thread.questions", `{"ID":"peer"}`).(rt.Response); len(reply.Pending) != 0 || len(reply.Queue) != 0 {
		t.Fatal(reply)
	}
	if _, err := f.run("thread.answer", `{"ID":"peer","Run":"x","Decision":"only"}`); err == nil {
		t.Fatal("missing answers")
	}
	if result := f.must("thread.answer", `{"ID":"peer","Run":"x","Decision":"d","Answers":{"c":["yes"]}}`).(rt.Response); len(result.Threads) != 0 || result.Route != "answer" {
		t.Fatal(result)
	}
	if result := f.must("thread.queue-list", `{"ID":"peer"}`).(rt.Response); len(result.Queue) != 1 || result.Queue[0].Prompt != "" {
		t.Fatal(result)
	}
	if result := f.must("thread.queue-get", `{"ID":"peer","Run":"reserved"}`).(rt.Response); result.Queue[0].Prompt == "" {
		t.Fatal(result)
	}
	if _, err := f.run("thread.queue-move", `{"ID":"peer","Decision":"item","Expected":"v1"}`); err == nil {
		t.Fatal("missing destination")
	}
	f.must("thread.queue-move", `{"ID":"peer","Decision":"item","Expected":"v1","Before":""}`)
	if _, err := f.run("thread.queue-edit", `{"ID":"peer","Decision":"item","Prompt":"other"}`); err == nil {
		t.Fatal("missing version")
	}
	f.must("thread.steer-queued", `{"ID":"peer","Run":"active","Decision":"item","Expected":"v1"}`)
	if q := f.requests[len(f.requests)-1]; q.Expected != "v1" || q.Run != "active" || q.Scope == nil || q.Scope.Except != "owner" {
		t.Fatal(q)
	}
}
