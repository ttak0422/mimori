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

func TestCodexUserInput(t *testing.T) {
	dir := t.TempDir()
	// Simulate the CLI resolving its own stale request, followed by an
	// unrelated question on the same connection with a large integer wire ID.
	script := `#!/bin/sh
while IFS= read -r line; do
 case "$line" in
 *'"id":"init"'*) echo '{"id":"init","result":{}}';;
 *'"id":"auth"'*) echo '{"id":"auth","result":{"account":{"type":"chatgpt"}}}';;
 *'"id":"thread"'*) echo '{"id":"thread","result":{"thread":{"id":"native"}}}';;
 *'"id":"turn"'*)
 echo '{"id":"turn","result":{"turn":{"id":"turn-1"}}}'
 echo '{"id":"expired","method":"item/tool/requestUserInput","params":{"threadId":"native","turnId":"turn-1","questions":[{"id":"obsolete","question":"Old?"}]}}'
 echo '{"method":"serverRequest/resolved","params":{"threadId":"native","requestId":"expired"}}'
 echo '{"id":9007199254740993,"method":"item/tool/requestUserInput","params":{"threadId":"native","turnId":"turn-1","questions":[{"id":"mode","header":"Mode","question":"Which?","options":[{"label":"A","description":"First"},{"label":"B","description":"Second"}]},{"id":"secret","question":"Value?","isSecret":true,"options":null}]}}';;
 *'"id":"expired"'*) exit 5;;
 *'"id":9007199254740993'*)
 echo "$line" > answer.json
 echo '{"method":"turn/completed","params":{"threadId":"native","turn":{"id":"turn-1","status":"completed"}}}';;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	start := m.handle(Request{Provider: "codex", Op: "send", Cwd: dir, Prompt: "test", History: true})
	if start.Error != "" {
		t.Fatal(start.Error)
	}
	id := start.ID
	t.Cleanup(func() { m.handle(Request{Op: "stop", Provider: "codex", ID: id, Run: start.Threads[0].Run}) })
	await := func(ready func(Response) bool) Response {
		t.Helper()
		var resp Response
		for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
			resp = m.handle(Request{Op: "list", Provider: "codex", ID: id})
			if ready(resp) {
				return resp
			}
			if resp.Threads[0].Run == "" {
				break
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("unexpected state: %+v", resp)
		return resp
	}
	resp := await(func(r Response) bool { return len(r.Pending) == 1 && len(r.Pending[0].Questions) == 2 })
	if resp.Threads[0].Questions != 1 || resp.Threads[0].Approvals != 0 || resp.Threads[0].Status != turn.Waiting {
		t.Fatal(resp)
	}
	qs := resp.Pending[0].Questions
	if !strings.Contains(qs[0].Text, "First") || qs[0].AllowOther || !qs[1].Secret || !qs[1].AllowOther {
		t.Fatal(qs)
	}
	decision := Request{Op: "allow", ID: id, Provider: "codex", Run: resp.Threads[0].Run, Decision: resp.Pending[0].ID}
	if m.handle(decision).Error == "" {
		t.Fatal("tool approval accepted as an answer")
	}
	decision.Op = "answer"
	decision.Answers = map[string][]string{"mode": {"unknown"}, "secret": {"hidden"}}
	if m.handle(decision).Error == "" {
		t.Fatal("unknown choice accepted")
	}
	decision.Answers["mode"] = []string{"A"}
	if got := m.handle(decision); got.Error != "" {
		t.Fatal(got.Error)
	}
	done := await(func(r Response) bool { return r.Threads[0].Status == turn.Completed })
	got, err := os.ReadFile(filepath.Join(dir, "answer.json"))
	if err != nil || strings.TrimSpace(string(got)) != `{"id":9007199254740993,"result":{"answers":{"mode":{"answers":["A"]},"secret":{"answers":["hidden"]}}}}` {
		t.Fatal(string(got), err)
	}
	saved, err := os.ReadFile(m.file)
	if err != nil || strings.Contains(done.Text, "hidden") || strings.Contains(string(saved), "hidden") {
		t.Fatal("secret persisted or repeated")
	}
}

func TestCodexQuestionValidationAndDenial(t *testing.T) {
	for _, raw := range []string{
		`{"questions":[]}`,
		`{"questions":[{"id":"key","question":"A?"},{"id":"key","question":"B?"}]}`,
		`{"questions":[{"id":"","question":"Pick?"}]}`,
		`{"questions":[{"id":"key","question":"  "}]}`,
	} {
		if _, err := codexQuestions(json.RawMessage(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	q := answer{question: true}
	for _, stopping := range []bool{false, true} {
		if stopping {
			q.values = map[string][]string{"key": {"ignored"}}
		}
		if result := string(raw(q.codexResult(stopping))); result != `{"answers":{}}` {
			t.Fatal(result)
		}
	}
}

func TestClaudeAccountIsolation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "personal"))
	t.Setenv("AWS_PROFILE", "work")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("MIMORI_BEDROCK_MODEL", "work-model")
	t.Setenv("ANTHROPIC_API_KEY", "unused")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "unused")
	r := &run{manager: &manager{provider: "claude", file: filepath.Join(dir, "threads.json")}, ctx: t.Context(), s: &session{Summary: Summary{Cwd: dir}}}
	bin := filepath.Join(dir, "claude")
	if _, _, _, err := r.claudeEnvironment(); err == nil {
		t.Fatal("accepted missing client")
	}
	for _, status := range []string{
		`{"loggedIn":true,"authMethod":"api_key","apiProvider":"firstParty"}`,
		`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"bedrock"}`,
		`{"loggedIn":false,"authMethod":"claude.ai","apiProvider":"firstParty"}`,
		`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}`,
	} {
		script := `#!/bin/sh
[ "$1" = "--setting-sources" ] && [ "$2" = "" ] && [ "$3 $4 $5" = "auth status --json" ] || exit 1
[ -z "$AWS_PROFILE$AWS_REGION$ANTHROPIC_API_KEY$CLAUDE_CODE_OAUTH_TOKEN" ] || exit 1
echo '` + status + "'\n"
		if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		env, exe, model, err := r.claudeEnvironment()
		if status != `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}` {
			if err == nil {
				t.Fatal("accepted wrong login", status)
			}
			continue
		}
		if err != nil || exe != bin || model != "" || !strings.Contains(strings.Join(env, "\n"), "CLAUDE_CONFIG_DIR="+dir+"/personal") {
			t.Fatal("personal profile", err)
		}
	}
	r.provider = "bedrock"
	env, exe, model, err := r.claudeEnvironment()
	if err != nil || exe != "" || model != "work-model" || !strings.Contains(strings.Join(env, "\n"), "CLAUDE_CONFIG_DIR="+dir+"/claude") {
		t.Fatal("bedrock profile", err)
	}
}
