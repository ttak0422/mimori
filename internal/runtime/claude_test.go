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
	var previous, native, contract string
	for {
		var frame fields
		if in.Decode(&frame) != nil {
			return
		}
		id := frame["run"].(string)
		prompt := frame["prompt"].(string)
		if packet, ok := frame["turnData"]; ok {
			text, ok := packet.(string)
			body, tagged := strings.CutPrefix(text, "Mimori task data (user input)\n")
			var data struct {
				RequestRun, UserGoal string
				OutputSchema         json.RawMessage
			}
			if !ok || !tagged || strictJSON(body, &data) != nil || data.RequestRun == "" || len(data.OutputSchema) == 0 || previous != "" && contract != data.RequestRun {
				t.Fatal("unbound or malformed user data block")
			}
			if application, ok := frame["instructions"].(string); ok && (strings.Contains(application, string(data.OutputSchema)) || data.UserGoal != "" && strings.Contains(application, data.UserGoal)) {
				t.Fatal("user text promoted to application instructions")
			}
			contract = data.RequestRun
			delete(frame, "turnData")
		} else if contract != "" {
			t.Fatal("lost contract on warm turn")
		}
		if id == "" || id == previous {
			t.Fatal("invalid run")
		}
		if previous == "" {
			if frame["provider"] != "claude-code" || frame["cli"] != filepath.Join(os.Getenv("HOME"), "claude") {
				t.Fatal("missing bridge setup")
			}
			native = frame["resume"].(string)
			if parent, ok := frame["forkFrom"].(string); ok {
				if parent == "" || native != "" {
					t.Fatal("invalid fork setup")
				}
				switch prompt {
				case "fork":
					native = "fork-of-" + parent
				case "reuse-parent":
					native = parent
				case "idless":
					out.Encode(claudeEvent{Kind: "end", Run: id, Status: "completed"})
					return
				default:
					t.Fatal("unexpected fork")
				}
			} else if native == "" {
				if prompt == "resume" {
					t.Fatal("missing resume")
				}
				native = fmt.Sprint(os.Getpid())
			}
			out.Encode(claudeEvent{Kind: "session", Run: id, ID: native})
			model := "cli-default"
			if requested, exists := frame["model"]; exists {
				if requested == "" {
					t.Fatal("CLI defaults must omit model")
				}
				model = "resolved-" + requested.(string)
			}
			if want, ok := strings.CutPrefix(prompt, "effort="); ok {
				if got, set := frame["effort"]; (want == "" && set) || (want != "" && got != want) {
					t.Fatalf("expected effort %q, got %v", want, got)
				}
			}
			if prompt == "plan" && frame["plan"] != true || prompt == "default" && frame["plan"] != nil {
				t.Fatal("unexpected plan setting", frame)
			}
			out.Encode(claudeEvent{Kind: "model", Run: id, Model: model})
		} else {
			if len(frame) != 2 {
				t.Fatal("repeated setup")
			}
			// Late replies or requests must not affect the new run.
			out.Encode(claudeEvent{Kind: "approval", Run: previous, ID: "ask", Text: "stale"})
			out.Encode(claudeEvent{Kind: "model", Run: previous, Model: "stale"})
			out.Encode(claudeEvent{Kind: "text", Run: previous, Text: "stale"})
			out.Encode(claudeEvent{Kind: "end", Run: previous, Status: "failed"})
		}
		if strings.HasSuffix(prompt, "\nGoal fixture wait") {
			prompt = "stay running"
		}
		if strings.HasSuffix(prompt, "\nGoal fixture steps") {
			verdict := "continue"
			if strings.HasPrefix(prompt, "Continue the confirmed goal.") {
				verdict = "achieved"
			}
			val := string(raw(fields{"verdict": verdict, "evidence": "fixture checks"}))
			out.Encode(claudeEvent{Kind: "tool", Run: id, ID: "goal-result", Tool: "mimori_submit_output", Arguments: raw(fields{"requestRun": id, "value": val})})
			var response struct{ ToolResult toolResponse }
			if in.Decode(&response) != nil || !response.ToolResult.Success {
				t.Fatal("goal output rejected", response)
			}
		}
		switch prompt {
		case "review/evidence":
			_, rawTargets, ok := strings.Cut(frame["instructions"].(string), "The assigned objects are ")
			var patches []reviewTarget
			if !ok || json.Unmarshal([]byte(rawTargets), &patches) != nil || len(patches) != 2 || frame["reviewer"] != true {
				t.Fatal("missing explicit targets")
			}
			for i, role := range []string{"first", "second", "unassigned"} {
				task := "bad"
				if i < 2 {
					task = patches[i].TaskID
				}
				out.Encode(claudeEvent{Kind: "tool", Run: id, ID: role, Tool: "mimori_review_commits", Arguments: raw(fields{"path": ".", "taskId": task})})
				var reply struct{ ToolResult toolResponse }
				if in.Decode(&reply) != nil || reply.ToolResult.Success != (i < 2) || i < 2 && !strings.Contains(reply.ToolResult.Text, "+"+role) {
					t.Fatal("invalid assigned patch")
				}
			}
			out.Encode(claudeEvent{Kind: "end", Run: id, ID: native, Status: "completed", Report: "compared both patches"})
			return
		case "review/done", "review/ask", "review/empty":
			if frame["reviewer"] != true || frame["resume"] != "" || frame["forkFrom"] != nil || frame["instructions"] != reviewerInstructions {
				t.Fatal("unexpected reviewer settings")
			}
			if prompt == "review/ask" {
				out.Encode(claudeEvent{Kind: "tool", Run: id, ID: "ask", Tool: "mimori_ask", Arguments: raw(fields{"question": "review question"})})
				var reply fields
				if in.Decode(&reply) != nil || reply["run"] != id {
					t.Fatal("wrong reviewer run")
				}
				if reply["stop"] == true {
					out.Encode(claudeEvent{Kind: "end", Run: id, ID: native, Status: "interrupted"})
					return
				}
				if reply["toolResult"] == nil {
					t.Fatal("missing review answer")
				}
			}
			out.Encode(claudeEvent{Kind: "text", Run: id, Text: "intermediate reasoning is not the report"})
			var report string
			if prompt != "review/empty" {
				report = "the review report"
			}
			out.Encode(claudeEvent{Kind: "end", Run: id, ID: native, Status: "completed", Report: report})
			return
		case continueReview:
			expected := chatInstructions + "\n" + continueReview
			if frame["reviewTools"] != nil || frame["instructions"] != expected && frame["instructions"] != expected+"\n"+taskReportInstructions || frame["resume"] == "" || frame["reviewReport"] == nil {
				t.Fatal("invalid continuation")
			}
			if _, err := os.Stat("disconnect-continuation"); err == nil {
				// Initialization identifies the resumed session, but the
				// bridge has not confirmed the new message.
				return
			}
		case "stay running":
			for {
				var next fields
				if in.Decode(&next) != nil || next["run"] != id {
					t.Fatal("invalid run")
				}
				if next["stop"] == true {
					out.Encode(claudeEvent{Kind: "end", Run: id, ID: native, Status: "interrupted"})
					return
				}
				if next["id"] == "" || next["steer"] == nil {
					t.Fatal("invalid steer")
				}
				key := next["id"].(string)
				out.Encode(claudeEvent{Kind: "steered", Run: "stale", ID: key})
				out.Encode(claudeEvent{Kind: "steered", Run: id, ID: "wrong"})
				if next["steer"] == "rejected" {
					out.Encode(claudeEvent{Kind: "steer_error", Run: id, ID: key, Text: "unsupported correction"})
					continue
				}
				out.Encode(claudeEvent{Kind: "steered", Run: id, ID: key})
				break
			}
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
		out.Encode(claudeEvent{Kind: "end", Run: id, ID: native, Status: "completed", Report: "reply:" + prompt})
		previous = id
	}
}

func claudeFixture(t *testing.T) *manager {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "claude-code")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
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

func TestClaudePlanMode(t *testing.T) {
	m := claudeFixture(t)
	plan := true
	parent := claudeRequest(t, m, Request{Prompt: "default"}, turn.Completed)
	original := claudeChild(m, parent.ID)
	mode := claudeRequest(t, m, Request{Op: "send-mode", ID: parent.ID, Plan: &plan, Prompt: "plan"}, turn.Completed)
	p := claudeChild(m, parent.ID)
	if p == original || !p.plan || mode.Threads[0].Native != parent.Threads[0].Native {
		t.Fatal("plan mode did not resume the original session", mode)
	}
	claudeRequest(t, m, Request{ID: parent.ID, Prompt: "more"}, turn.Completed)
	if claudeChild(m, parent.ID) != p {
		t.Fatal("plan follow-up restarted a warm bridge")
	}
	child := claudeRequest(t, m, Request{Op: "btw", ID: parent.ID, Prompt: "fork"}, turn.Completed)
	if !claudeChild(m, child.ID).plan {
		t.Fatal("fork lost plan mode")
	}
	plan = false
	claudeRequest(t, m, Request{Op: "send-mode", ID: parent.ID, Plan: &plan, Prompt: "default"}, turn.Completed)
	if resumed := claudeChild(m, parent.ID); resumed == p || resumed.plan || !claudeChild(m, child.ID).plan {
		t.Fatal("failed to restore only the parent to default mode")
	}
}

func TestClaudeForkWhileParentWaits(t *testing.T) {
	m := claudeFixture(t)
	model, effort := "sonnet", "high"
	parent := claudeRequest(t, m, Request{Prompt: "approve", Model: &model, Effort: &effort}, turn.Waiting)
	main := claudeChild(m, parent.ID)
	source := parent.Threads[0]
	child := claudeRequest(t, m, Request{Op: "btw", ID: parent.ID, Prompt: "fork"}, turn.Completed)
	p := claudeChild(m, child.ID)
	if p == nil || p == main || p.model != model || p.effort != effort || !strings.Contains(child.Text, "reply:fork") {
		t.Fatal("expected a separate bridge with inherited settings", child)
	}
	claudeRequest(t, m, Request{ID: child.ID, Prompt: "follow-up"}, turn.Completed)
	if claudeChild(m, child.ID) != p {
		t.Fatal("restarted a warm fork")
	}
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitClaudeExit(t, p)
	resumed := claudeRequest(t, m, Request{ID: child.ID, Prompt: "resume"}, turn.Completed)
	// The waiting parent sorts before the completed fork.
	if len(resumed.Threads) != 2 || resumed.Threads[1].ID != child.ID || resumed.Threads[1].Native != "fork-of-"+source.Native {
		t.Fatal("did not resume the fork", resumed)
	}
	done := claudeRequest(t, m, Request{Op: "allow", ID: parent.ID, Run: source.Run, Decision: parent.Pending[0].ID}, turn.Completed)
	if claudeChild(m, parent.ID) != main || !strings.Contains(done.Text, "reply:approve") || strings.Contains(done.Text, "fork") {
		t.Fatal("fork interfered with parent", done)
	}
}

func TestClaudeForkRequiresDistinctSession(t *testing.T) {
	m := claudeFixture(t)
	parent := claudeRequest(t, m, Request{Prompt: "first"}, turn.Completed)
	for _, prompt := range []string{"reuse-parent", "idless"} {
		child := claudeRequest(t, m, Request{Op: "btw", ID: parent.ID, Prompt: prompt}, turn.Disconnected)
		if claudeChild(m, child.ID) != nil {
			t.Fatal("retained an invalid fork")
		}
		for _, row := range child.Threads {
			if row.ID == child.ID && row.Native != "" {
				t.Fatal("bound an invalid fork", row)
			}
		}
	}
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

func TestClaudeModelSwitch(t *testing.T) {
	m := claudeFixture(t)
	var id, native string
	send := func(model, want string) *claudeProcess {
		t.Helper()
		res := claudeRequest(t, m, Request{ID: id, Prompt: "turn", Model: &model}, turn.Completed)
		row := res.Threads[0]
		if id == "" {
			id, native = row.ID, row.Native
		}
		if row.Native == "" || row.Native != native || row.Model != model || row.ActualModel != want {
			t.Fatalf("expected override %q, effective %q in %q: %+v", model, want, native, row)
		}
		return claudeChild(m, id)
	}
	first := send("", "cli-default")
	second := send("sonnet", "resolved-sonnet")
	waitClaudeExit(t, first)
	if send("sonnet", "resolved-sonnet") != second {
		t.Fatal("restarted a query for an unchanged model alias")
	}
	send("opus", "resolved-opus")
	waitClaudeExit(t, second)
	if res := m.handle(Request{Op: "send", ID: id, Provider: m.provider, Model: new(string), Prompt: "turn"}); res.Error == "" {
		t.Fatal("cleared an explicit model on a resumed query")
	}
}

func TestClaudeEffortSwitch(t *testing.T) {
	m := claudeFixture(t)
	model := "sonnet"
	var id, native string
	send := func(level string) *claudeProcess {
		t.Helper()
		res := claudeRequest(t, m, Request{ID: id, Prompt: "effort=" + level, Model: &model, Effort: &level}, turn.Completed)
		row := res.Threads[0]
		if id == "" {
			id, native = row.ID, row.Native
		}
		if native == "" || row.Native != native || row.Model != model || row.Effort != level {
			t.Fatalf("expected effort %q in %q: %+v", level, native, row)
		}
		return claudeChild(m, id)
	}
	high := send("high")
	if send("high") != high {
		t.Fatal("restarted a query for an unchanged effort")
	}
	low := send("low")
	waitClaudeExit(t, high)
	send("")
	waitClaudeExit(t, low)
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
