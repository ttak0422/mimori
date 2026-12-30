package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	cx "github.com/ttak0422/mimori/v2/internal/codex"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Run the test binary as a local app server. Each native thread can hold
// an independent approval while other threads start, finish or stop.
func TestCodexFixture(t *testing.T) {
	if os.Getenv("MIMORI_FIXTURE_PROCESS") != "codex" {
		t.Skip("subprocess fixture")
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	log, err := os.OpenFile("requests", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(1)
	}
	var first string
	turns := 0
	current := map[string]string{}
	ignoreInterrupt := map[string]bool{}
	for {
		var f cx.Frame
		if in.Decode(&f) != nil {
			os.Exit(0)
		}
		var args struct {
			ThreadID, TurnID, Cursor string
			ExpectedTurnID           string
			ExcludeTurns             bool
			Model                    *string
			Effort                   json.RawMessage
			Input                    []struct{ Text string }
			Sandbox, ApprovalPolicy  string
			SandboxPolicy            struct{ Type string }
			CollaborationMode        struct {
				Mode     string
				Settings struct {
					Model  string
					Effort string `json:"reasoning_effort"`
				}
			}
		}
		json.Unmarshal(f.Params, &args)
		if args.Model != nil {
			fmt.Fprintln(log, f.Method, *args.Model)
		} else {
			fmt.Fprintln(log, f.Method)
		}
		if args.Effort != nil {
			fmt.Fprintln(log, f.Method, "effort", string(args.Effort))
		}
		if mode := args.CollaborationMode; mode.Mode != "" {
			fmt.Fprintln(log, mode.Mode, mode.Settings.Model, mode.Settings.Effort, args.SandboxPolicy.Type, args.ApprovalPolicy)
		}
		if args.Sandbox == "read-only" {
			fmt.Fprintln(log, args.Sandbox, args.ApprovalPolicy)
		}
		reply := func(v any) { out.Encode(cx.Frame{ID: f.ID, Result: raw(v)}) }
		switch f.Method {
		case "initialize":
			if os.Getenv("MIMORI_FIXTURE_MODELS") == "stuck" {
				os.WriteFile("stuck.pid", []byte(strconv.Itoa(os.Getpid())), 0600)
				time.Sleep(10 * time.Second)
				continue
			}
			reply(fields{})
		case "model/list":
			if args.Cursor == "" || os.Getenv("MIMORI_FIXTURE_MODELS") == "repeat" {
				reply(fields{"data": []fields{
					{"id": "other", "model": "first", "supportedReasoningEfforts": []fields{
						{"reasoningEffort": "medium", "description": "Balanced"}, {"reasoningEffort": "high"},
						{"reasoningEffort": "high"}, {"reasoningEffort": "bad level"},
					}},
					{"model": "hidden", "hidden": true, "supportedReasoningEfforts": []fields{{"reasoningEffort": "low"}}},
				}, "nextCursor": "page2"})
			} else if args.Cursor == "page2" && os.Getenv("MIMORI_FIXTURE_MODELS") != "invalid" {
				reply(fields{"data": []fields{{"model": "first"}, {"model": "second"}}})
			} else {
				reply(fields{})
			}
		case "thread/start":
			id := uid()
			if first == "" {
				first = id
			}
			reply(fields{"thread": fields{"id": id}, "model": "from-start", "reasoningEffort": "high"})
		case "thread/fork":
			id, source := uid(), args.ThreadID
			switch os.Getenv("MIMORI_FIXTURE_FORK") {
			case "parent":
				id = source
			case "other":
				source = "another-parent"
			}
			fmt.Fprintln(log, "fork", source, args.ExcludeTurns)
			reply(fields{"thread": fields{"id": id, "forkedFromId": source}, "model": "from-fork"})
		case "thread/resume":
			reply(fields{"thread": fields{"id": args.ThreadID}, "model": "from-resume"})
		case "turn/start":
			turns++
			id := fmt.Sprintf("turn-%d", turns)
			current[args.ThreadID] = id
			prompt := args.Input[0].Text
			ignoreInterrupt[args.ThreadID] = prompt == "ignore interrupt"
			if prompt == "finish before ack" {
				out.Encode(cx.Frame{Method: "item/agentMessage/delta", Params: raw(fields{
					"threadId": args.ThreadID, "turnId": id, "itemId": "m", "delta": "early answer"})})
				out.Encode(cx.Frame{Method: "turn/completed", Params: raw(fields{"threadId": args.ThreadID,
					"turn": fields{"id": id, "status": "completed"}})})
				reply(fields{"turn": fields{"id": id}})
				os.Exit(0)
			}
			reply(fields{"turn": fields{"id": id}})
			if prompt == "stay running" || strings.HasSuffix(prompt, "\nGoal fixture wait") {
				continue
			}
			if prompt == "model" || prompt == "reroute" || prompt == "plan" {
				if prompt == "plan" {
					out.Encode(cx.Frame{Method: "item/plan/delta", Params: raw(fields{
						"threadId": args.ThreadID, "turnId": id, "itemId": "p", "delta": "discarded draft"})})
					out.Encode(cx.Frame{Method: "item/completed", Params: raw(fields{
						"threadId": args.ThreadID, "turnId": id,
						"item": fields{"type": "plan", "id": "p", "text": "Canonical proposal"}})})
				}
				if prompt == "reroute" {
					out.Encode(cx.Frame{Method: "model/rerouted", Params: raw(fields{
						"threadId": args.ThreadID, "turnId": id, "toModel": "routed"})})
				}
				out.Encode(cx.Frame{Method: "model/rerouted", Params: raw(fields{
					"threadId": args.ThreadID, "turnId": "old", "toModel": "stale"})})
				out.Encode(cx.Frame{Method: "turn/completed", Params: raw(fields{"threadId": args.ThreadID,
					"turn": fields{"id": id, "status": "completed"}})})
				continue
			}
			if prompt == "disconnect" {
				os.Exit(0)
			}
			ticket := args.ThreadID
			if prompt == "duplicate" {
				ticket = first
			}
			out.Encode(cx.Frame{ID: raw(ticket), Method: "item/commandExecution/requestApproval",
				Params: raw(fields{"threadId": args.ThreadID, "turnId": id, "command": prompt})})
			out.Encode(cx.Frame{Method: "serverRequest/resolved", Params: raw(fields{
				"threadId": args.ThreadID, "turnId": "old", "requestId": ticket})})
		case "turn/steer":
			id := current[args.ThreadID]
			if id == "" || args.ExpectedTurnID != id || len(args.Input) != 1 {
				t.Fatal("wrong steer target")
			}
			switch args.Input[0].Text {
			case "rejected":
				out.Encode(cx.Frame{ID: f.ID, Error: raw(fields{"message": "unsupported correction"})})
			case "unconfirmed":
				reply(fields{"turnId": "other"})
				out.Encode(cx.Frame{Method: "turn/completed", Params: raw(fields{"threadId": args.ThreadID,
					"turn": fields{"id": id, "status": "completed"}})})
			default:
				reply(fields{"turnId": id})
			}
		case "turn/interrupt":
			if ignoreInterrupt[args.ThreadID] {
				continue
			}
			out.Encode(cx.Frame{Method: "turn/completed", Params: raw(fields{"threadId": args.ThreadID,
				"turn": fields{"id": args.TurnID, "status": "interrupted"}})})
		case "":
			var native string
			json.Unmarshal(f.ID, &native)
			fmt.Fprintln(log, "decision", string(f.Result))
			out.Encode(cx.Frame{Method: "turn/completed", Params: raw(fields{"threadId": native,
				"turn": fields{"id": current[native], "status": "completed"}})})
		}
	}
}

func installCodexFixture(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MIMORI_FIXTURE_BIN", exe)
	t.Setenv("MIMORI_FIXTURE_MODELS", "")
	t.Setenv("MIMORI_FIXTURE_FORK", "")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexport MIMORI_FIXTURE_PROCESS=codex\nexec \"$MIMORI_FIXTURE_BIN\" -test.run '^TestCodexFixture$'\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestCodexModels(t *testing.T) {
	installCodexFixture(t)
	cwd := t.TempDir()
	got, err := listModels("codex", cwd)
	if err != nil || strings.Join(got.Models, ",") != "first,second" ||
		len(got.Efforts) != 1 || strings.Join(got.Efforts["first"], ",") != "medium,high" {
		t.Fatal(got, err)
	}
	if b, err := os.ReadFile(filepath.Join(cwd, "requests")); err != nil || string(b) != "initialize\ninitialized\nmodel/list\nmodel/list\n" {
		t.Fatal(string(b), err)
	}
	for _, mode := range []string{"invalid", "repeat"} {
		t.Setenv("MIMORI_FIXTURE_MODELS", mode)
		got, err := codexModels(t.Context(), cwd)
		if got != nil || err == nil {
			t.Fatalf("%s: accepted incomplete catalog: %v, %v", mode, got, err)
		}
	}
	t.Setenv("MIMORI_FIXTURE_MODELS", "stuck")
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := codexModels(ctx, cwd); err == nil || time.Since(start) > 2*time.Second {
		t.Fatal("expected a bounded failure during initialization", err)
	}
	b, err := os.ReadFile(filepath.Join(cwd, "stuck.pid"))
	pid, parseErr := strconv.Atoi(string(b))
	if err != nil || parseErr != nil || pid < 2 || syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Fatalf("Codex subprocess %q did not start and exit cleanly: %v", b, err)
	}
}

func TestCodexModelSwitch(t *testing.T) {
	installCodexFixture(t)
	dir, cwd := t.TempDir(), t.TempDir()
	open := func() *manager {
		m, err := load(dir, "codex")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.close)
		return m
	}
	m := open()
	send := func(id, prompt string, model, effort *string) Summary {
		t.Helper()
		r := m.handle(Request{Provider: "codex", Op: "send", ID: id, Cwd: cwd, Prompt: prompt, Model: model, Effort: effort})
		if r.Error != "" || r.ID == "" {
			t.Fatal(r)
		}
		m.turns.Wait()
		row := m.threads[r.ID].Summary
		if row.Status != turn.Completed {
			t.Fatal(row)
		}
		return row
	}
	if row := send("", "model", nil, nil); row.ActualModel != "from-start" || row.Model != "" || row.Effort != "" {
		t.Fatal(row)
	}
	first, second := "first", "second"
	medium, high := "medium", "high"
	row := send("", "model", &first, &medium)
	if row.Model != first || row.ActualModel != "from-start" || row.Effort != medium {
		t.Fatal(row)
	}
	row = send(row.ID, "model", &first, &high)
	if row.Model != first || row.Effort != high {
		t.Fatal(row)
	}
	row = send(row.ID, "reroute", &second, &medium)
	if row.Model != second || row.ActualModel != "routed" || row.Effort != medium {
		t.Fatal(row)
	}
	row = send(row.ID, "model", nil, nil)
	if row.Model != second || row.ActualModel != "" {
		t.Fatal("previous reroute leaked into next turn", row)
	}
	m.close()
	m = open()
	row = send(row.ID, "model", nil, nil)
	if row.Model != second || row.ActualModel != "from-resume" || row.Effort != medium {
		t.Fatal(row)
	}
	b, err := os.ReadFile(filepath.Join(cwd, "requests"))
	want := "initialize\ninitialized\nthread/start\nturn/start\n" +
		"thread/start first\nturn/start first\nturn/start effort \"medium\"\n" +
		"turn/start first\nturn/start effort \"high\"\n" +
		"turn/start second\nturn/start effort \"medium\"\n" +
		"turn/start second\nturn/start effort \"medium\"\n" +
		"initialize\ninitialized\nthread/resume second\nturn/start second\nturn/start effort \"medium\"\n"
	if err != nil || string(b) != want {
		t.Fatal(string(b), err)
	}
}

func TestCodexPlanMode(t *testing.T) {
	installCodexFixture(t)
	cwd, dir := t.TempDir(), t.TempDir()
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	send := func(q Request) *session {
		t.Helper()
		q.Provider, q.Cwd = m.provider, cwd
		out := m.handle(q)
		if out.Error != "" || out.ID == "" {
			t.Fatal(out)
		}
		done := make(chan struct{})
		go func() { m.turns.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatal("plan mode stalled or attempted to escalate permissions")
		}
		s := m.threads[out.ID]
		if s.Status != turn.Completed {
			t.Fatal(s.Status, s.text.String())
		}
		return s
	}
	on, off := true, false
	parent := send(Request{Op: "send", Prompt: "reroute"})
	send(Request{Op: "send-mode", ID: parent.ID, Plan: &on, Prompt: "plan"})
	if !parent.Plan || strings.Contains(parent.text.String(), "discarded") || strings.Count(parent.text.String(), "Canonical proposal") != 1 {
		t.Fatal(parent.text.String())
	}
	model, effort := "explicit", "low"
	child := send(Request{Op: "btw-mode", ID: parent.ID, Plan: &on, Model: &model, Effort: &effort, Prompt: "plan"})
	if child.ID == parent.ID || child.ParentID != parent.ID || !parent.Plan {
		t.Fatal("plan was sent to the wrong session", child.Summary)
	}
	send(Request{Op: "send", ID: child.ID, Prompt: "attempt escalation"})
	send(Request{Op: "send-mode", ID: parent.ID, Plan: &off, Prompt: "model"})
	if parent.Plan || !child.Plan {
		t.Fatal("mode change crossed threads")
	}
	m.close()
	m, err = load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	send(Request{Op: "send-mode", ID: child.ID, Plan: &off, Prompt: "model"})
	b, err := os.ReadFile(filepath.Join(cwd, "requests"))
	for _, want := range []string{
		"plan from-start high readOnly never",
		"thread/fork explicit\nread-only never",
		"plan explicit low readOnly never",
		`decision {"decision":"decline"}`,
		"default from-start high workspaceWrite on-request",
		"default explicit low workspaceWrite on-request",
	} {
		if err != nil || !strings.Contains(string(b), want) {
			t.Fatalf("expected %q, got %s (%v)", want, b, err)
		}
	}
}

func TestCodexFork(t *testing.T) {
	installCodexFixture(t)
	for _, mode := range []string{"ok", "parent", "other"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MIMORI_FIXTURE_FORK", mode)
			cwd := t.TempDir()
			m, err := load(t.TempDir(), "codex")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(m.close)
			// A cold server has no routing entry to protect the parent.
			parent := Summary{ID: "main", Native: "original", Cwd: cwd, Model: "selected", Effort: "medium"}
			m.threads[parent.ID] = &session{Summary: parent}
			res := m.handle(Request{Op: "btw", Provider: "codex", ID: parent.ID, Prompt: "model"})
			if res.Error != "" || res.ID == "" || res.ID == parent.ID {
				t.Fatal(res)
			}
			m.turns.Wait()
			child := m.threads[res.ID].Summary
			if m.threads[parent.ID].Summary != parent || child.ParentID != parent.ID {
				t.Fatal("parent changed or missing", parent, child)
			}
			if mode != "ok" {
				b, err := os.ReadFile(filepath.Join(cwd, "requests"))
				if err != nil || child.Native != "" || child.Status != turn.Disconnected || m.threads[child.ID].failedDraft != "model" || strings.Contains(string(b), "turn/start") {
					t.Fatal("unsafe fork", err, child, string(b))
				}
				return
			}
			if child.Native == "" || child.Native == parent.Native || child.Status != turn.Completed || child.ActualModel != "from-fork" {
				t.Fatal(child)
			}
			if r := m.handle(Request{Op: "send", Provider: "codex", ID: res.ID, Prompt: "model"}); r.Error != "" {
				t.Fatal(r.Error)
			}
			m.turns.Wait()
			b, err := os.ReadFile(filepath.Join(cwd, "requests"))
			if err != nil || string(b) != "initialize\ninitialized\nthread/fork selected\nfork original true\n"+
				strings.Repeat("turn/start selected\nturn/start effort \"medium\"\n", 2) {
				t.Fatal(err, string(b))
			}
		})
	}
}

func TestSharedCodexServer(t *testing.T) {
	installCodexFixture(t)
	cwd := t.TempDir()
	m, err := load(t.TempDir(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	m.idleDuration = 100 * time.Millisecond
	t.Cleanup(m.close)
	send := func(id, dir, prompt string) string {
		t.Helper()
		res := m.handle(Request{Op: "send", Provider: "codex", ID: id, Cwd: dir, Prompt: prompt})
		if res.ID == "" {
			t.Fatal(res.Error)
		}
		return res.ID
	}
	wait := func(id string, status turn.Status) Response {
		t.Helper()
		var last Response
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
			last = m.handle(Request{Op: "list", Provider: "codex", ID: id})
			for _, s := range last.Threads {
				if s.ID == id && s.Status == status {
					return last
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("waiting for %s: %+v", status, last)
		return Response{}
	}
	decision := func(id, prompt string) Request {
		t.Helper()
		res := wait(id, turn.Waiting)
		if len(res.Pending) != 1 || !strings.Contains(res.Pending[0].Text, prompt) {
			t.Fatal("misrouted request", res)
		}
		for _, s := range res.Threads {
			if s.ID == id {
				return Request{Provider: "codex", ID: id, Run: s.Run, Decision: res.Pending[0].ID, Op: "allow"}
			}
		}
		t.Fatal("thread missing")
		return Request{}
	}
	log := func() string {
		b, err := os.ReadFile(filepath.Join(cwd, "requests"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	first := send("", cwd, "first command")
	a := decision(first, "first command")
	second := send("", cwd, "second command")
	b := decision(second, "second command")
	wrong := a
	wrong.Decision = b.Decision
	if m.handle(wrong).Error == "" {
		t.Fatal("accepted another thread's decision")
	}
	a.Op = "stop"
	if res := m.handle(a); res.Error != "" {
		t.Fatal(res.Error)
	}
	wait(first, turn.Interrupted)
	// Expiration of another workspace must not close this pending turn.
	other := send("", t.TempDir(), "other project")
	if r := m.handle(decision(other, "other project")); r.Error != "" {
		t.Fatal(r.Error)
	}
	wait(other, turn.Completed)
	time.Sleep(2 * m.idleTimeout())
	if r := m.handle(b); r.Error != "" {
		t.Fatal(r.Error)
	}
	wait(second, turn.Completed)
	if s := log(); strings.Count(s, "initialize\n") != 1 || strings.Count(s, "thread/start") != 2 {
		t.Fatal(s)
	}
	for until := time.Now().Add(2 * time.Second); ; {
		m.codexServers.Lock()
		n := len(m.codexServers.servers)
		m.codexServers.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("idle servers were not released")
		}
		time.Sleep(5 * time.Millisecond)
	}
	send(second, cwd, "disconnect")
	wait(second, turn.Disconnected)
	if s := log(); strings.Count(s, "initialize\n") != 2 || strings.Count(s, "thread/resume") != 1 || strings.Count(s, "turn/start") != 3 {
		t.Fatal("expected one resume and no replay", s)
	}
	send(second, cwd, "explicit retry")
	if res := m.handle(decision(second, "explicit retry")); res.Error != "" {
		t.Fatal(res.Error)
	}
	wait(second, turn.Completed)
	if s := log(); strings.Count(s, "initialize\n") != 3 || strings.Count(s, "thread/resume") != 2 {
		t.Fatal(s)
	}
	early := send("", t.TempDir(), "finish before ack")
	if res := wait(early, turn.Completed); !strings.Contains(res.Text, "early answer") {
		t.Fatal("lost a confirmed answer on EOF", res)
	}
	// Reusing an outstanding wire ID would make a reply ambiguous.
	workspace := t.TempDir()
	x := send("", workspace, "waiting")
	stale := decision(x, "waiting")
	y := send("", workspace, "duplicate")
	wait(x, turn.Disconnected)
	wait(y, turn.Disconnected)
	if m.handle(stale).Error == "" {
		t.Fatal("accepted a decision after the connection closed")
	}

	// A child can start and stop while its parent awaits approval.
	parent := send("", t.TempDir(), "parent request")
	allow := decision(parent, "parent request")
	child := m.handle(Request{Op: "btw", Provider: "codex", ID: parent, Prompt: "child request"})
	if child.Error != "" {
		t.Fatal(child.Error)
	}
	stop := decision(child.ID, "child request")
	stop.Op = "stop"
	if r := m.handle(stop); r.Error != "" {
		t.Fatal(r.Error)
	}
	wait(child.ID, turn.Interrupted)
	if r := m.handle(allow); r.Error != "" {
		t.Fatal(r.Error)
	}
	if r := wait(parent, turn.Completed); strings.Contains(r.Text, "child request") {
		t.Fatal("child leaked into parent", r.Text)
	}

	// A hung interrupt should retire the server without killing its sibling.
	grace := interruptGrace
	t.Cleanup(func() { interruptGrace = grace })
	interruptGrace = 100 * time.Millisecond
	workspace = t.TempDir()
	x = send("", workspace, "sibling")
	live := decision(x, "sibling")
	y = send("", workspace, "ignore interrupt")
	stop = decision(y, "ignore interrupt")
	stop.Op = "stop"
	if r := m.handle(stop); r.Error != "" {
		t.Fatal(r.Error)
	}
	wait(y, turn.Disconnected)
	if r := m.handle(live); r.Error != "" {
		t.Fatal(r.Error)
	}
	wait(x, turn.Completed)
}
