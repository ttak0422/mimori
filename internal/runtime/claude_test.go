package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Run this test alone in a subprocess in place of Node. Check the wire
// contract independently of the SDK and never launch a real CLI.
func TestClaudeBridgeFixture(t *testing.T) {
	if os.Getenv("MIMORI_CLAUDE_TEST_BRIDGE") != "1" {
		t.Skip("subprocess fixture")
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var previous, native string
	for {
		var frame fields
		if in.Decode(&frame) != nil {
			return
		}
		id := frame["run"].(string)
		prompt := frame["prompt"].(string)
		if id == "" || id == previous {
			t.Fatal("invalid run")
		}
		if previous == "" {
			if frame["provider"] != "claude-code" || frame["cli"] != filepath.Join(os.Getenv("HOME"), "claude") {
				t.Fatal("missing bridge setup")
			}
			native = frame["resume"].(string)
			if native == "" {
				if prompt == "resume" {
					t.Fatal("missing resume")
				}
				native = fmt.Sprint(os.Getpid())
			}
			out.Encode(claudeEvent{Kind: "session", Run: id, ID: native})
		} else {
			if len(frame) != 2 {
				t.Fatal("repeated setup")
			}
			// Late replies or requests must not affect the new run.
			out.Encode(claudeEvent{Kind: "approval", Run: previous, ID: "ask", Text: "stale"})
			out.Encode(claudeEvent{Kind: "text", Run: previous, Text: "stale"})
			out.Encode(claudeEvent{Kind: "end", Run: previous, Status: "failed"})
		}
		switch prompt {
		case "approve", "interrupt":
			out.Encode(claudeEvent{Kind: "approval", Run: id, ID: "ask", Text: "current"})
			var reply fields
			if in.Decode(&reply) != nil || reply["run"] != id {
				t.Fatal("misrouted decision")
			}
			if prompt == "interrupt" {
				if reply["stop"] != true {
					t.Fatal("expected stop")
				}
				out.Encode(claudeEvent{Kind: "end", Run: id, ID: native, Status: "interrupted"})
				return
			}
			if reply["allow"] != true || reply["id"] != "ask" {
				t.Fatal("missing approval")
			}
		case "disconnect":
			f, err := os.OpenFile("attempts", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(f, id)
			f.Close()
			os.Exit(2)
		}
		out.Encode(claudeEvent{Kind: "text", Run: id, Text: "reply:" + prompt})
		out.Encode(claudeEvent{Kind: "end", Run: id, ID: native, Status: "completed"})
		previous = id
	}
}

func claudeFixture(t *testing.T) *manager {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MIMORI_CLAUDE_TEST_BRIDGE", "1")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	oldNode, oldBridge := node, bridge
	t.Cleanup(func() { node, bridge = oldNode, oldBridge })
	var err error
	node, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bridge = "-test.run=^TestClaudeBridgeFixture$"
	m, err := load(dir, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	return m
}

func claudeRequest(t *testing.T, m *manager, q Request, want turn.Status) Response {
	t.Helper()
	q.Provider = m.provider
	q.Cwd = filepath.Dir(m.file)
	if q.Op == "" {
		q.Op = "send"
	}
	res := m.handle(q)
	if res.Error != "" || res.ID == "" {
		t.Fatal(res)
	}
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		res = m.handle(Request{Op: "list", Provider: m.provider, ID: res.ID})
		for _, row := range res.Threads {
			if row.ID == res.ID {
				if row.Status == want {
					return res
				}
				if row.Run == "" {
					t.Fatalf("wanted %s: %+v", want, res)
				}
			}
		}
	}
	t.Fatalf("timeout waiting for %s: %+v", want, res)
	return Response{}
}

func claudeChild(m *manager, id string) *claudeProcess {
	m.Lock()
	defer m.Unlock()
	return m.threads[id].claude
}

func waitClaudeExit(t *testing.T, p *claudeProcess) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		t.Fatal("bridge still running")
	}
}

func TestClaudeReuseAndIsolation(t *testing.T) {
	m := claudeFixture(t)
	first := claudeRequest(t, m, Request{Prompt: "first"}, turn.Completed)
	p := claudeChild(m, first.ID)
	pending := claudeRequest(t, m, Request{ID: first.ID, Prompt: "approve"}, turn.Waiting)
	if p == nil || claudeChild(m, first.ID) != p || len(pending.Pending) != 1 || pending.Pending[0].Text != "current" || strings.Contains(pending.Text, "stale") {
		t.Fatal("did not reuse bridge or accepted stale event", pending)
	}
	other := claudeRequest(t, m, Request{Prompt: "separate"}, turn.Completed)
	if child := claudeChild(m, other.ID); child == nil || child == p {
		t.Fatal("shared bridge between threads")
	}
	done := claudeRequest(t, m, Request{Op: "allow", ID: first.ID, Run: pending.Threads[0].Run, Decision: pending.Pending[0].ID}, turn.Completed)
	if !strings.Contains(done.Text, "reply:approve") || strings.Contains(done.Text, "separate") || claudeChild(m, first.ID) != p {
		t.Fatal(done)
	}
	m.close()
	waitClaudeExit(t, p)
}

func TestClaudeIdleResume(t *testing.T) {
	m := claudeFixture(t)
	m.idleDuration = 150 * time.Millisecond
	first := claudeRequest(t, m, Request{Prompt: "first"}, turn.Completed)
	p := claudeChild(m, first.ID)
	pending := claudeRequest(t, m, Request{ID: first.ID, Prompt: "approve"}, turn.Waiting)
	select {
	case <-p.done:
		t.Fatal("idle timer retired a pending approval")
	case <-time.After(2 * m.idleDuration):
	}
	claudeRequest(t, m, Request{Op: "allow", ID: first.ID, Run: pending.Threads[0].Run, Decision: pending.Pending[0].ID}, turn.Completed)
	waitClaudeExit(t, p)
	resumed := claudeRequest(t, m, Request{ID: first.ID, Prompt: "resume"}, turn.Completed)
	if resumed.Threads[0].Native != first.Threads[0].Native || claudeChild(m, first.ID) == p {
		t.Fatal(resumed)
	}
}

func TestClaudeReconnect(t *testing.T) {
	m := claudeFixture(t)
	first := claudeRequest(t, m, Request{Prompt: "first"}, turn.Completed)
	p := claudeChild(m, first.ID)
	claudeRequest(t, m, Request{ID: first.ID, Prompt: "disconnect"}, turn.Disconnected)
	waitClaudeExit(t, p)
	resume := func() {
		t.Helper()
		res := claudeRequest(t, m, Request{ID: first.ID, Prompt: "resume"}, turn.Completed)
		if res.Threads[0].Native != first.Threads[0].Native {
			t.Fatal(res)
		}
	}
	resume()
	attempts, err := os.ReadFile(filepath.Join(filepath.Dir(m.file), "attempts"))
	if err != nil || len(strings.Fields(string(attempts))) != 1 {
		t.Fatal("replayed ambiguous send", err)
	}
	p = claudeChild(m, first.ID)
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitClaudeExit(t, p)
	resume()
	p = claudeChild(m, first.ID)
	pending := claudeRequest(t, m, Request{ID: first.ID, Prompt: "interrupt"}, turn.Waiting)
	claudeRequest(t, m, Request{Op: "stop", ID: first.ID, Run: pending.Threads[0].Run}, turn.Interrupted)
	waitClaudeExit(t, p)
	resume()
}
