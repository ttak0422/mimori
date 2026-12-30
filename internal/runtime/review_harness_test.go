package runtime

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func reviewManager(t *testing.T, provider string) *manager {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, provider)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	m, err := load(dir, provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	return m
}

func reviewSummary(r Response, id string) Summary {
	for _, s := range r.Threads {
		if s.ID == id {
			return s
		}
	}
	return Summary{}
}

func awaitReview(t *testing.T, m *manager, id string, test func(s Summary, r Response) bool) Response {
	t.Helper()
	var result Response
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); {
		result = m.handle(Request{Provider: m.provider, Op: "list", ID: id})
		if test(reviewSummary(result, id), result) {
			return result
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for review: %+v", result)
	return Response{}
}

// Exercise the actual Codex binary against a loopback Responses endpoint.
// The child process starts with a fresh home and no inherited credentials.
func TestCodexReviewAppServer(t *testing.T) {
	testReviewPair(t, "codex", "codex")
}

func TestCrossProviderReviewCLIs(t *testing.T) {
	t.Run("codex-to-claude", func(t *testing.T) { testReviewPair(t, "codex", "claude-code") })
	t.Run("claude-to-codex", func(t *testing.T) { testReviewPair(t, "claude-code", "codex") })
}

type reviewProbe struct {
	bin, owner, target, tool string
	args                     fields
}

func testReviewPair(t *testing.T, owner, target string) {
	t.Helper()
	for _, mode := range []string{"default", "plan"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "example.txt"), []byte("local-sample"), 0600); err != nil {
				t.Fatal(err)
			}
			fixture := reviewProbe{bin: t.TempDir(), owner: owner, target: target, tool: "mimori_review_start", args: fields{"requestId": "request-one", "task": "review-task"}}
			if owner != target {
				fixture.tool = "mimori_delegate"
				fixture.args["options"] = string(raw(fields{"target": target, "role": "review"}))
			}
			if owner == "codex" || target == "codex" {
				fixture.codex(t)
			}
			if owner == "claude-code" || target == "claude-code" {
				fixture.claude(t)
			}
			t.Setenv("TEST_HOME", t.TempDir())
			t.Setenv("TEST_PATH", os.Getenv("PATH"))
			t.Setenv("PATH", fixture.bin)
			testReviewExchange(t, reviewManager(t, owner), dir, mode == "plan", target)
		})
	}
}

// Check both sides independently. The owner keeps the receipts even when
// another provider executes the review.
func (p reviewProbe) check(t *testing.T, provider string, parent, child int) {
	t.Helper()
	if t.Skipped() || t.Failed() {
		return
	}
	var wantParent, wantChild int
	if p.owner == provider {
		wantParent = 6
	}
	if p.target == provider {
		wantChild = 3
	}
	if parent != wantParent || child != wantChild {
		t.Errorf("%s received %d parent and %d child calls, want %d and %d", provider, parent, child, wantParent, wantChild)
	}
}

func (p reviewProbe) codex(t *testing.T) {
	if os.Getenv("MIMORI_CODEX_TEST") != "1" {
		t.Skip("set MIMORI_CODEX_TEST=1 to run against the local Codex CLI")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var parent, child, seq int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/responses" {
			http.NotFound(w, req)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		var body struct {
			Tools []struct{ Name, Type string }
			Input []json.RawMessage
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || len(body.Input) == 0 {
			t.Error("model request", err)
			w.WriteHeader(400)
			return
		}
		seq++
		var names []string
		for _, tool := range body.Tools {
			names = append(names, tool.Name)
		}
		all := string(raw(body.Input))
		last := string(body.Input[len(body.Input)-1])
		call := func(name string, args fields) fields {
			return fields{"type": "function_call", "id": fmt.Sprintf("fc_%d", seq), "call_id": fmt.Sprintf("call_%d", seq), "name": name, "arguments": string(raw(args))}
		}
		answer := func(text string) fields {
			return fields{"type": "message", "id": fmt.Sprintf("msg_%d", seq), "role": "assistant", "phase": "final_answer", "content": []fields{{"type": "output_text", "text": text}}}
		}
		var item fields
		if slices.Contains(names, "mimori_read") {
			child++
			if len(names) != len(reviewerTools) || strings.Contains(all, "parent-private") || !strings.Contains(all, "review-task") {
				t.Error("review was not isolated", names)
			}
			switch child {
			case 1:
				item = call("mimori_read", fields{"path": "example.txt", "line": "1"})
			case 2:
				if !strings.Contains(last, "local-sample") {
					t.Error("missing read tool output", last)
				}
				item = call("mimori_ask", fields{"question": "Which case?"})
			case 3:
				if !strings.Contains(last, "only-blue") {
					t.Error("missing answer", last)
				}
				item = answer("evidence-42")
			default:
				t.Error("extra reviewer turn")
				item = answer("extra")
			}
		} else {
			parent++
			if !slices.Contains(names, "mimori_review_start") {
				t.Error("missing parent tools", names)
			}
			switch parent {
			case 1:
				if !strings.Contains(last, "parent-private") || strings.Contains(last, "mimori_review_start") || !strings.Contains(all, "<mimori>") && !strings.Contains(all, `\u003cmimori\u003e`) {
					t.Error("incorrect user or application input", last)
				}
				item = call(p.tool, p.args)
			case 2:
				if !strings.Contains(last, "taskId") {
					t.Error("missing review receipt", last)
				}
				item = answer("review-started")
			case 3:
				if !strings.Contains(all, "evidence-42") || strings.Contains(last, "evidence-42") {
					t.Error("missing untrusted context", last)
				}
				for _, input := range body.Input {
					if strings.Contains(string(input), "evidence-42") && strings.Contains(string(input), `"role":"developer"`) {
						t.Error("report promoted to developer instructions")
					}
				}
				item = answer("parent-used-review")
			case 4, 5, 6:
				for _, entry := range body.Input {
					if strings.Contains(string(entry), "Use concise Markdown") {
						var msg struct{ Role string }
						if json.Unmarshal(entry, &msg) != nil || msg.Role != "developer" {
							t.Errorf("follow-up %d: formatting instructions in %q message", parent, msg.Role)
						}
					}
				}
				checkReviewFollowup(t, parent, names, "", all, last)
				item = answer(fmt.Sprintf("follow-up-%d", parent))
			default:
				t.Error("extra parent turn")
				item = answer("extra")
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		response := fmt.Sprintf("resp_%d", seq)
		for _, event := range []fields{
			{"type": "response.created", "response": fields{"id": response}},
			{"type": "response.output_item.done", "item": item},
			{"type": "response.completed", "response": fields{"id": response, "status": "completed", "output": []any{}}},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], raw(event))
		}
	}))
	t.Cleanup(func() {
		server.Close()
		mu.Lock()
		defer mu.Unlock()
		p.check(t, "codex", parent, child)
	})
	sh := `#!/bin/sh
exec /usr/bin/env -i HOME="$TEST_HOME" CODEX_HOME="$TEST_HOME" PATH="$TEST_PATH" "$TEST_CODEX" "$@" -c 'model="gpt-5.4"' -c 'model_provider="fixture"' -c 'model_providers.fixture.name="fixture"' -c 'model_providers.fixture.base_url="` + server.URL + `/v1"' -c 'model_providers.fixture.wire_api="responses"'
`
	if err = os.WriteFile(filepath.Join(p.bin, "codex"), []byte(sh), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CODEX", binary)
}

func checkReviewFollowup(t *testing.T, n int, names []string, prefix, instructions, last string) {
	t.Helper()
	for _, tool := range parentTools {
		count := 0
		for _, name := range names {
			if name == prefix+tool.Name {
				count++
			}
		}
		if count != 1 {
			t.Errorf("follow-up %d: %q offered %d times", n, tool.Name, count)
		}
	}
	if count := strings.Count(instructions, "Only when the user explicitly requests an independent review"); count != 1 {
		t.Errorf("follow-up %d: policy occurred %d times", n, count)
	}
	// Compare the encoded string body since each adapter captures raw JSON.
	quoted := string(raw(chatInstructions))
	encoded := quoted[1 : len(quoted)-1]
	if strings.Count(instructions, encoded) != 1 || strings.Contains(last, encoded) {
		t.Errorf("follow-up %d: missing or misplaced formatting instructions", n)
	}
	if !strings.Contains(last, fmt.Sprintf("ordinary-%d", n)) || strings.Contains(last, "mimori_review_start") || strings.Contains(last, "evidence-42") {
		t.Errorf("follow-up %d: user message mixed with review data", n)
	}
}

func testReviewExchange(t *testing.T, m *manager, dir string, plan bool, target string) {
	t.Helper()
	r := m.handle(Request{Op: "send", Cwd: dir, Prompt: "parent-private", Provider: m.provider, Plan: &plan})
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	await := awaitReview(t, m, r.ID, func(s Summary, x Response) bool { return s.ReviewState == "waiting" && s.Run == "" })
	childID := reviewSummary(await, r.ID).ReviewChild
	if got := reviewSummary(await, childID); cmp.Or(got.Driver, m.provider) != target {
		t.Fatalf("expected %s, got %s", target, got.Driver)
	} else if got.Plan != plan {
		t.Fatal("reviewer did not inherit the parent mode")
	}
	waiting := m.handle(Request{Op: "list", Provider: m.provider, ID: childID})
	if len(waiting.Pending) != 1 {
		t.Fatal(waiting)
	}
	q := Request{Provider: m.provider, ID: childID, Op: "answer", Run: reviewSummary(await, childID).Run,
		Decision: waiting.Pending[0].ID, Answers: map[string][]string{reviewQuestion: {"only-blue"}}}
	if x := m.handle(q); x.Error != "" {
		t.Fatal(x.Error)
	}
	done := awaitReview(t, m, r.ID, func(s Summary, x Response) bool {
		return s.Status == turn.Completed && s.ReviewDelivery == "delivered" && strings.Contains(x.Text, "parent-used-review")
	})
	if strings.Contains(done.Text, "evidence-42") || strings.Contains(done.Text, "only-blue") {
		t.Fatal("reviewer transcript leaked to parent", done.Text)
	}
	// Restore the parent's tools after the restricted continuation, use
	// the same connection again, then reopen the persisted native session.
	for i := 4; i <= 6; i++ {
		if i == 6 {
			m.close()
			reopened, err := loadThreads(filepath.Dir(m.file), m.provider, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(reopened.close)
			m = reopened
		}
		if got := m.handle(Request{Op: "send", ID: r.ID, Provider: m.provider, Prompt: fmt.Sprintf("ordinary-%d", i)}); got.Error != "" {
			t.Fatal(got.Error)
		}
		result := awaitReview(t, m, r.ID, func(s Summary, _ Response) bool { return s.Run == "" })
		if !strings.Contains(result.Text, fmt.Sprintf("follow-up-%d", i)) || strings.Contains(result.Text, "Only when the user explicitly") || len(result.Threads) != 2 {
			t.Fatalf("incorrect follow-up %d: %+v", i, result)
		}
	}
}

// Use a clean SDK query and local Anthropic Messages responses. This also
// catches changes in MCP naming, short-lived review sessions, and CLI resume.
func TestClaudeReviewSDK(t *testing.T) {
	testReviewPair(t, "claude-code", "claude-code")
}

func (p reviewProbe) claude(t *testing.T) {
	js, cli := os.Getenv("MIMORI_TEST_CLAUDE_BRIDGE"), os.Getenv("MIMORI_TEST_CLAUDE_CLI")
	if js == "" || cli == "" {
		t.Skip("set MIMORI_TEST_CLAUDE_BRIDGE and MIMORI_TEST_CLAUDE_CLI to absolute paths")
	}
	engine, err := exec.LookPath("node")
	if err != nil || !filepath.IsAbs(js) || !filepath.IsAbs(cli) {
		t.Fatal("expected Node and absolute bridge and CLI paths")
	}
	var mu sync.Mutex
	var parent, child, seq int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Tools    []struct{ Name string }
			System   json.RawMessage
			Messages []json.RawMessage
			Stream   bool
		}
		if req.URL.Path != "/v1/messages" || json.NewDecoder(req.Body).Decode(&body) != nil || !body.Stream || len(body.Messages) == 0 {
			http.NotFound(w, req)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		seq++
		var names []string
		for _, tool := range body.Tools {
			names = append(names, tool.Name)
		}
		all := string(raw(body.Messages))
		last := string(body.Messages[len(body.Messages)-1])
		var tool, answer string
		var args fields
		const prefix = "mcp__mimori__"
		if slices.Contains(names, prefix+"mimori_read") {
			child++
			for _, name := range names {
				if name != "DeferredToolPlaceholder" && !slices.ContainsFunc(reviewerTools, func(spec reviewTool) bool { return name == prefix+spec.Name }) {
					t.Error("unexpected reviewer tool", name)
				}
			}
			if strings.Contains(all, "parent-private") || !strings.Contains(all, "review-task") {
				t.Error("review was not isolated")
			}
			switch child {
			case 1:
				tool, args = "mimori_read", fields{"path": "example.txt", "line": "1"}
			case 2:
				if !strings.Contains(last, "local-sample") {
					t.Error("missing file contents", last)
				}
				tool, args = "mimori_ask", fields{"question": "Which case?"}
			case 3:
				if !strings.Contains(last, "only-blue") {
					t.Error("missing human answer", last)
				}
				answer = "evidence-42"
			default:
				t.Error("unexpected reviewer turn")
				answer = "extra"
			}
		} else {
			parent++
			switch parent {
			case 1:
				if !slices.Contains(names, prefix+"mimori_review_start") || !strings.Contains(all, "parent-private") || !strings.Contains(string(body.System), prefix+"mimori_review_start") {
					t.Error("missing tool or application instruction")
				}
				tool, args = p.tool, p.args
			case 2:
				if !strings.Contains(last, "taskId") {
					t.Error("missing task receipt", last)
				}
				answer = "review-started"
			case 3:
				// On resume the CLI may keep cached schemas, followed by a
				// system notice revoking access. The report remains user data.
				revoked := !slices.Contains(names, prefix+"mimori_review_start")
				report := false
				for _, message := range body.Messages {
					var part struct {
						Role    string
						Content json.RawMessage
					}
					if err := json.Unmarshal(message, &part); err != nil {
						t.Error(err)
					}
					content := string(part.Content)
					if strings.Contains(content, "evidence-42") {
						if part.Role != "user" {
							t.Error("review promoted to instructions")
						}
						report = true
					}
					if part.Role == "system" && strings.Contains(content, prefix+"mimori_review_start") && strings.Contains(content, "Denied by a permission rule") {
						revoked = true
					}
				}
				if !strings.Contains(all, "parent-private") || !report || !revoked || strings.Contains(string(body.System), "evidence-42") {
					t.Error("incorrect review continuation", names)
				}
				answer = "parent-used-review"
			case 4, 5, 6:
				// The CLI can append a system notice restoring the MCP
				// permissions after the new user message.
				var user string
				for _, message := range body.Messages {
					var part struct{ Role string }
					if json.Unmarshal(message, &part) == nil && part.Role == "user" {
						user = string(message)
					}
				}
				checkReviewFollowup(t, parent, names, prefix, string(body.System), user)
				answer = fmt.Sprintf("follow-up-%d", parent)
			default:
				t.Error("unexpected parent turn")
				answer = "extra"
			}
		}
		stop := "end_turn"
		start := fields{"type": "text", "text": ""}
		delta := fields{"type": "text_delta", "text": answer}
		if tool != "" {
			stop = "tool_use"
			start = fields{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", seq), "name": prefix + tool, "input": fields{}}
			delta = fields{"type": "input_json_delta", "partial_json": string(raw(args))}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []fields{
			{"type": "message_start", "message": fields{"type": "message", "id": fmt.Sprintf("msg_%d", seq), "role": "assistant", "content": []any{}, "model": "claude-test", "usage": fields{"input_tokens": 10, "output_tokens": 0}}},
			{"type": "content_block_start", "index": 0, "content_block": start},
			{"type": "content_block_delta", "index": 0, "delta": delta},
			{"type": "content_block_stop", "index": 0},
			{"type": "message_delta", "delta": fields{"stop_reason": stop}, "usage": fields{"output_tokens": 5}},
			{"type": "message_stop"},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], raw(event))
		}
	}))
	t.Cleanup(func() {
		server.Close()
		mu.Lock()
		defer mu.Unlock()
		p.check(t, "claude-code", parent, child)
	})
	prevNode, prevBridge := node, bridge
	t.Cleanup(func() { node, bridge = prevNode, prevBridge })
	node, bridge = filepath.Join(p.bin, "node"), js
	if err = os.Symlink(cli, filepath.Join(p.bin, "claude")); err != nil {
		t.Fatal(err)
	}
	sh := `#!/bin/sh
exec /usr/bin/env -i HOME="$TEST_HOME" CLAUDE_CONFIG_DIR="$TEST_HOME" PATH="$TEST_PATH" ANTHROPIC_BASE_URL="` + server.URL + `" ANTHROPIC_API_KEY=fixture CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 CLAUDE_CODE_MAX_RETRIES=0 DISABLE_AUTOUPDATER=1 "$TEST_NODE" "$@"
`
	if err = os.WriteFile(node, []byte(sh), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_NODE", engine)
}
