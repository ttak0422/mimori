package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	threads, turns := 0, 0
	current := map[string]string{}
	ignoreInterrupt := map[string]bool{}
	for {
		var f cx.Frame
		if in.Decode(&f) != nil {
			os.Exit(0)
		}
		var args struct {
			ThreadID, TurnID string
			Input            []struct{ Text string }
		}
		json.Unmarshal(f.Params, &args)
		fmt.Fprintln(log, f.Method)
		reply := func(v any) { out.Encode(cx.Frame{ID: f.ID, Result: raw(v)}) }
		switch f.Method {
		case "initialize":
			reply(fields{})
		case "thread/start":
			threads++
			reply(fields{"thread": fields{"id": fmt.Sprintf("native-%d", threads)}})
		case "thread/resume":
			reply(fields{"thread": fields{"id": args.ThreadID}})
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
			if prompt == "disconnect" {
				os.Exit(0)
			}
			ticket := args.ThreadID
			if prompt == "duplicate" {
				ticket = "native-1"
			}
			out.Encode(cx.Frame{ID: raw(ticket), Method: "item/commandExecution/requestApproval",
				Params: raw(fields{"threadId": args.ThreadID, "turnId": id, "command": prompt})})
			out.Encode(cx.Frame{Method: "serverRequest/resolved", Params: raw(fields{
				"threadId": args.ThreadID, "turnId": "old", "requestId": ticket})})
		case "turn/interrupt":
			if ignoreInterrupt[args.ThreadID] {
				continue
			}
			out.Encode(cx.Frame{Method: "turn/completed", Params: raw(fields{"threadId": args.ThreadID,
				"turn": fields{"id": args.TurnID, "status": "interrupted"}})})
		case "":
			var native string
			json.Unmarshal(f.ID, &native)
			out.Encode(cx.Frame{Method: "turn/completed", Params: raw(fields{"threadId": native,
				"turn": fields{"id": current[native], "status": "completed"}})})
		}
	}
}

func TestSharedCodexServer(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MIMORI_FIXTURE_BIN", exe)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexport MIMORI_FIXTURE_PROCESS=codex\nexec \"$MIMORI_FIXTURE_BIN\" -test.run '^TestCodexFixture$'\n"), 0700); err != nil {
		t.Fatal(err)
	}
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

	// A hung interrupt should retire the server without killing its sibling.
	grace := interruptGrace
	t.Cleanup(func() { interruptGrace = grace })
	interruptGrace = 100 * time.Millisecond
	workspace = t.TempDir()
	x = send("", workspace, "sibling")
	live := decision(x, "sibling")
	y = send("", workspace, "ignore interrupt")
	stop := decision(y, "ignore interrupt")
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
