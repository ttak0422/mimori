package flow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/journal"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

type rig struct {
	t   *testing.T
	ctx context.Context
	*Engine
	w     *Worker
	clock atomic.Int64
}

func fixture(t *testing.T) *rig {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	e, err := Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	h := &rig{t: t, ctx: t.Context(), Engine: e}
	h.clock.Store(time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC).UnixMilli())
	e.Now = h.clock.Load
	h.restart()
	t.Cleanup(func() { h.w.Close(); h.Engine.Close() })
	return h
}
func (h *rig) restart() {
	if h.w != nil {
		h.w.Close()
		h.Engine.Close()
		e, err := Open(h.Root, true)
		if err != nil {
			h.t.Fatal(err)
		}
		e.Now = h.clock.Load
		e.Exchange = h.Exchange
		e.Call, e.Snapshot, e.Recent = h.Call, h.Snapshot, h.Recent
		h.Engine = e
	}
	w, err := Acquire(h.Engine)
	if err != nil {
		h.t.Fatal(err)
	}
	h.w = w
}
func (h *rig) define(d Definition) {
	h.t.Helper()
	trust, err := Plan(d)
	if err != nil {
		h.t.Fatal(err)
	}
	if err = h.Define(h.ctx, d, trust); err != nil {
		h.t.Fatal(err)
	}
}
func (h *rig) start(key, definition string) Run {
	h.t.Helper()
	r, err := h.Start(h.ctx, Start{Key: key, Definition: definition})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}
func (h *rig) control(action string, c Control) Run {
	h.t.Helper()
	r, err := h.Control(h.ctx, action, c)
	if err != nil {
		h.t.Fatal(action, err)
	}
	return r
}
func (h *rig) tick(id string) Run {
	h.t.Helper()
	if err := h.w.Tick(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	r, err := h.Run(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}
func (h *rig) until(id, key, state string) Run {
	h.t.Helper()
	var r Run
	for range 150 {
		r = h.tick(id)
		if key == "" && r.Status == state || key != "" && r.Nodes[key].State == state {
			return r
		}
		h.clock.Add(100)
		if len(h.w.active) > 0 {
			h.w.Wait(h.ctx, 10*time.Millisecond)
		}
	}
	h.t.Fatalf("waiting for %s/%s: %.1600s", key, state, encoded(r))
	return r
}

func TestVersionsApprovalsAndSignals(t *testing.T) {
	h := fixture(t)
	if w, e := Acquire(h.Engine); e == nil {
		w.Close()
		t.Fatal("second owner")
	}
	d := Definition{Name: "ship", Version: "1", Tags: []string{"release"}, Steps: []Step{
		{Name: "question", Kind: "approval", Prompt: "Ship?", Choices: []string{"yes", "no"}},
		{Name: "event", Kind: "wait", Address: "target", When: &Condition{From: "question", Path: "choice", Equals: encoded("yes")}},
		{Name: "sleep", Kind: "sleep", Delay: 2000},
		{Name: "stop", Kind: "return", Value: encoded("verified")},
		{Name: "ignored", Kind: "value", Value: encoded("no")},
		{Name: "release", Kind: "value", Value: encoded("clean"), Finally: true},
	}}
	h.define(d)
	h.define(d)
	if _, err := h.Start(h.ctx, Start{Definition: d.Name}); err == nil {
		t.Fatal("missing idempotency key")
	}
	r := h.start("s1", "ship")
	if again := h.start("s1", "ship"); again.ID != r.ID {
		t.Fatal("duplicated")
	}
	if _, err := h.Start(h.ctx, Start{Definition: "ship", Key: "s1", Input: encoded("new")}); err == nil {
		t.Fatal("changed input")
	}
	early := Control{Key: "delivery", Address: "target", Value: encoded("data")}
	if _, err := h.Signal(h.ctx, Control{Address: "target", ID: r.ID, Key: "bad", Value: encoded(9)}); err == nil {
		t.Fatal("dual routing")
	}
	if _, err := h.Signal(h.ctx, early); err != nil {
		t.Fatal(err)
	}
	h.until(r.ID, "question", "approval")
	d.Steps[0].Prompt = "changed"
	if h.Define(h.ctx, d, "") == nil {
		t.Fatal("replaced immutable version")
	}
	d.Version = "2"
	h.define(d)
	if err := h.SetEnabled(h.ctx, d.Name, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Start(h.ctx, Start{Definition: d.Name, Key: "other"}); err == nil {
		t.Fatal("started disabled version")
	}
	h.restart()
	answer := Control{ID: r.ID, Step: "question", Choice: "yes", Reason: "fixture", Key: "first"}
	h.control("approve", answer)
	h.control("approve", answer)
	answer.Key = "withdraw"
	h.control("withdraw", answer)
	answer.Key = "final"
	h.control("approve", answer)
	h.control("set", Control{ID: r.ID, Step: "head", Value: encoded("abc")})
	r = h.until(r.ID, "sleep", "sleeping")
	if r.Version != "1" || len(r.Nodes["question"].Decisions) != 3 || string(r.Nodes["event"].Output) != `"data"` {
		t.Fatal(string(encoded(r)))
	}
	if rows, err := h.List(h.ctx, "run", Query{Key: "head", Search: "abc", Step: "sleep", Tag: "release"}); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	h.restart()
	if _, err := h.Signal(h.ctx, early); err != nil {
		t.Fatal(err)
	}
	if h.tick(r.ID).Status != "running" {
		t.Fatal("clock skipped")
	}
	h.clock.Add(2000)
	r = h.until(r.ID, "", "completed")
	if string(r.Output) != `"verified"` || r.Nodes["release"].State != "completed" || r.Nodes["ignored"].State != "skipped" {
		t.Fatal(string(encoded(r)))
	}
}

func TestCodeTrustRetryAndChild(t *testing.T) {
	h := fixture(t)
	cmd := Step{Name: "once", Kind: "code", Cwd: h.Root, Resource: "git", Command: []string{"/bin/sh", "-c", `if test ! -f done;then touch done; exit 7;fi; printf '22'`}, Returns: json.RawMessage(`{"type":"integer"}`), Retry: []int64{200}}
	child := Definition{Name: "fix", Version: "a", Steps: []Step{cmd}}
	if h.Define(h.ctx, child, "") == nil {
		t.Fatal("untrusted code")
	}
	h.define(child)
	root := Definition{Name: "top", Version: "1", Steps: []Step{{Name: "call", Kind: "child", Definition: "fix", Version: "a", Resource: "git"}}}
	if err := h.Define(h.ctx, root, ""); err == nil {
		t.Fatal("nested resource deadlock")
	}
	root.Steps[0].Resource = "outer"
	h.define(root)
	r := h.start("one", "top")
	r = h.until(r.ID, "", "completed")
	c, err := h.Run(h.ctx, r.Nodes["call"].Child)
	if err != nil || string(r.Output) != "22" || c.Nodes["once"].Attempt != 2 {
		t.Fatal(string(encoded(r)), err)
	}
	script := filepath.Join(h.Root, "action")
	if err = os.WriteFile(script, []byte("#!/bin/sh\necho true\n"), 0700); err != nil {
		t.Fatal(err)
	}
	d := Definition{Name: "changed", Version: "v", Steps: []Step{{Kind: "code", Cwd: h.Root, Command: []string{script}, Name: "script"}}}
	h.define(d)
	if err = os.WriteFile(script, []byte("#!/bin/sh\ntouch bad\n"), 0700); err != nil {
		t.Fatal(err)
	}
	run := h.start("script", "changed")
	h.until(run.ID, "", "paused")
	if _, err = os.Stat(filepath.Join(h.Root, "bad")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ran unapproved code")
	}
}

func TestAgentLaterResultAndMissingVersion(t *testing.T) {
	h := fixture(t)
	d := Definition{Name: "agent", Version: "1", Steps: []Step{{Name: "answer", Kind: "agent", Prompt: "Compute", Settled: true, Target: &Target{Provider: "codex", Cwd: h.Root}}}}
	if h.Define(h.ctx, d, "") == nil {
		t.Fatal("waited without schema")
	}
	d.Steps[0].Returns = json.RawMessage(`{"type":"integer"}`)
	d.Steps[0].Quiet = 2000
	h.define(d)
	var launches, polls, reminders atomic.Int32
	h.Call = func(q rt.Request) (rt.Response, error) {
		res := rt.Response{ID: "local", Protocol: rt.ProtocolVersion}
		row := rt.Summary{ID: "local", Result: "initial"}
		switch q.Action {
		case "launch":
			if !strings.Contains(q.Prompt, "Compute") || q.Token == "" {
				t.Error("bad dispatch")
			}
			launches.Add(1)
			return rt.Response{}, errors.New("lost ack")
		case "lookup":
			res.RunID, res.Route = "initial", "send"
		case "wait":
			if !q.Settled || !q.UntilOutput || q.Run != "initial" {
				t.Error(q.Options)
			}
			res.Output = &rt.Contract{Requested: "initial"}
			if polls.Add(1) <= 2 {
				row.ActiveChildren = 1
			}
			if reminders.Load() == 0 {
				res.Timeout = true
			} else {
				res.Status = turn.Completed
				res.ResultRun = "later"
				res.Output.Submitted = "later"
				res.Output.Value = encoded(2)
			}
		case "send":
			if q.Expected != "initial" || polls.Load() < 3 {
				t.Error("early reminder")
			}
			res.Route = "send"
			reminders.Add(1)
		default:
			t.Error("unexpected", q.Action)
		}
		res.Threads = []rt.Summary{row}
		return res, nil
	}
	r := h.start("a", "agent")
	h.until(r.ID, "answer", "agent")
	h.restart()
	r = h.until(r.ID, "", "completed")
	if string(r.Output) != "2" || launches.Load() != 1 || reminders.Load() != 1 || r.Nodes["answer"].ResultRun != "later" {
		t.Fatal(string(encoded(r)))
	}
	r = h.start("b", "agent")
	var prior journal.Object
	if err := h.write(h.ctx, func(tx *journal.Tx) error {
		var e error
		prior, e = tx.Get("version", "agent@1", nil)
		if e != nil {
			return e
		}
		return tx.Delete(prior, "test")
	}); err != nil {
		t.Fatal(err)
	}
	r = h.until(r.ID, "", "paused")
	if r.Nodes["answer"].State != "pending" {
		t.Fatal("lost ongoing state")
	}
}

func TestRecoveryAfterCommandAndApprovalExpiry(t *testing.T) {
	h := fixture(t)
	d := Definition{Name: "external", Version: "a", Steps: []Step{
		{Kind: "code", Name: "write", Cwd: h.Root, Command: []string{"/bin/sh", "-c", `echo event >> marker;echo 1`}, Reconcile: []string{"/bin/sh", "-c", `test -s marker && echo '{"ExternalID":"event-1","Output":1}'`}},
		{Kind: "approval", Name: "verify", Prompt: "OK?", Choices: []string{"yes"}, Timeout: 5000},
	}}
	h.define(d)
	x := h.start("effect", "external")
	h.tick(x.ID)
	select {
	case <-h.w.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("command failed to exit")
	}
	// Simulate death after the write and before writing the outcome.
	h.restart()
	h.clock.Add(1500)
	x = h.until(x.ID, "verify", "approval")
	if x.Nodes["write"].ExternalID != "event-1" {
		t.Fatal("did not reconcile")
	}
	h.clock.Add(5000)
	x = h.until(x.ID, "", "paused")
	if v := x.Nodes["verify"].Decisions; len(v) != 1 || v[0].State != "expired" {
		t.Fatal(v)
	}
	if _, err := h.Control(h.ctx, "approve", Control{ID: x.ID, Key: "late", Step: "verify", Choice: "yes", Reason: "stale"}); err == nil {
		t.Fatal("late decision")
	}
	h.control("resume", Control{ID: x.ID, Step: "verify"})
	h.until(x.ID, "verify", "approval")
	h.control("approve", Control{ID: x.ID, Key: "final", Step: "verify", Choice: "yes", Reason: "current"})
	h.until(x.ID, "", "completed")
	b, err := os.ReadFile(filepath.Join(h.Root, "marker"))
	if err != nil || string(b) != "event\n" {
		t.Fatal("external command replayed", err)
	}
	d.Version = "b"
	d.Steps[0].Reconcile = nil
	h.define(d)
	x = h.start("unconfirmed", "external")
	h.tick(x.ID)
	select {
	case <-h.w.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("command failed")
	}
	h.restart()
	h.clock.Add(2000)
	h.until(x.ID, "write", "uncertain")
	if _, err = h.Control(h.ctx, "resume", Control{ID: x.ID, Step: "write"}); err == nil {
		t.Fatal("replayed uncertain command")
	}
	h.control("resolve", Control{ID: x.ID, Step: "write", Key: "resolved", ExternalID: "event-2", Reason: "seen", Value: encoded(1)})
	h.control("resume", Control{ID: x.ID})
	h.until(x.ID, "verify", "approval")
}

func TestSlotsCancellationAndSignalReplay(t *testing.T) {
	h := fixture(t)
	d := Definition{Name: "asks", Version: "1", Limit: 2, Steps: []Step{
		{Kind: "wait", Name: "reply", Address: "replies"},
		{Kind: "wait", Name: "next", Address: "replies"},
	}}
	h.define(d)
	e := Control{Address: "replies", Key: "first", Value: encoded(7)}
	if _, err := h.Signal(h.ctx, e); err != nil {
		t.Fatal(err)
	}
	x := h.start("one", "asks")
	x = h.until(x.ID, "next", "waiting")
	if _, err := h.Signal(h.ctx, e); err != nil {
		t.Fatal(err)
	}
	h.clock.Add(2000)
	if h.tick(x.ID).Status == "completed" {
		t.Fatal("duplicate advanced twice")
	}
	if _, err := h.Signal(h.ctx, Control{ID: x.ID, Step: "next", Key: "second", Value: encoded(9)}); err != nil {
		t.Fatal(err)
	}
	h.until(x.ID, "", "completed")
	d = Definition{Name: "many", Version: "1", Steps: []Step{
		{Kind: "child", Name: "first", Definition: "asks", Version: "1", Resource: "db"},
		{Kind: "child", Name: "second", Definition: "asks", Version: "1", Resource: "db", After: []string{}},
		{Kind: "child", Name: "third", Definition: "asks", Version: "1", Resource: "other", After: []string{}},
		{Kind: "value", Name: "clean", Finally: true, Value: encoded(true)},
	}}
	h.define(d)
	x = h.start("three", "many")
	x = h.tick(x.ID)
	if x.Nodes["first"].Child == "" || x.Nodes["second"].Child != "" || x.Nodes["third"].Child == "" {
		t.Fatal(string(encoded(x)))
	}
	h.restart()
	h.control("cancel", Control{ID: x.ID})
	x = h.until(x.ID, "", "cancelled")
	for _, k := range []string{"first", "third"} {
		c, err := h.Run(h.ctx, x.Nodes[k].Child)
		if err != nil || c.Status != "cancelled" {
			t.Fatal(k, c.Status, err)
		}
	}
	if x.Nodes["clean"].State != "completed" {
		t.Fatal("skipped cleanup")
	}
}
