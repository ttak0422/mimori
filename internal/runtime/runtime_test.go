package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestManagedThread(t *testing.T) {
	dir := t.TempDir()
	// This executable speaks the real wire protocol but never runs a command.
	program := `#!/bin/sh
while IFS= read -r line; do
 ticket=${line%%,*}
 case "$line" in
 *'"id":"init"'*) echo '{"id":"init","result":{}}';;
 *'"method":"thread/start"'*|*'"method":"thread/resume"'*) echo "$ticket"',"result":{"thread":{"id":"native"}}}';;
 *'"method":"turn/start"'*)
 echo "$ticket"',"result":{"turn":{"id":"t"}}}'
 echo '{"id":7,"method":"item/commandExecution/requestApproval","params":{"threadId":"native","turnId":"t","command":"test"}}';;
 *'"id":7'*)
 echo '{"method":"item/agentMessage/delta","params":{"threadId":"native","turnId":"t","delta":"answer"}}'
 echo '{"method":"turn/completed","params":{"threadId":"native","turn":{"id":"t","status":"completed"}}}';;
 *'"method":"turn/interrupt"'*) echo '{"method":"turn/completed","params":{"threadId":"native","turn":{"id":"t","status":"interrupted"}}}';;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	cwd := t.TempDir()
	req := Request{Provider: "codex", Op: "send", Prompt: "hello", Cwd: cwd}
	started := m.handle(req)
	if started.ID == "" {
		t.Fatal(started.Error)
	}
	req.ID = started.ID
	await := func(status turn.Status) Response {
		t.Helper()
		for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
			r := m.handle(Request{Op: "list", ID: req.ID, Provider: "codex"})
			if r.Threads[0].Status == status {
				return r
			}
			if r.Threads[0].Status == turn.Failed || r.Threads[0].Status == turn.Disconnected {
				t.Fatal(r)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s", status)
		return Response{}
	}
	pending := await(turn.Waiting)
	if m.handle(req).Error == "" {
		t.Fatal("accepted overlapping turn")
	}
	if strings.Contains(string(raw(pending)), "CwdID") {
		t.Fatal("exposed private directory identity")
	}
	// Moving the directory aside and creating a fresh one at the same
	// path must not authorize a pending command against a different tree.
	moved := cwd + "-old"
	if err := os.Rename(cwd, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	decision := Request{Provider: "codex", Op: "allow", ID: req.ID, Run: pending.Threads[0].Run, Decision: pending.Pending[0].ID}
	if r := m.handle(decision); !strings.Contains(r.Error, "directory changed") {
		t.Fatal("accepted a different directory", r)
	}
	decision.Op = "deny"
	if r := m.handle(decision); r.Error != "" {
		t.Fatal(r.Error)
	}
	if !strings.Contains(await(turn.Completed).Text, "answer") {
		t.Fatal("missing response")
	}
	if m.handle(decision).Error == "" {
		t.Fatal("duplicate decision")
	}
	m.close()
	m, err = load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	if m.threads[req.ID].text.String() != "" || m.threads[req.ID].Native != "native" {
		t.Fatal("bad restore")
	}
	req.Prompt = "again"
	if r := m.handle(req); !strings.Contains(r.Error, "directory changed") {
		t.Fatal("resumed after directory replacement and restart", r)
	}
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, cwd); err != nil {
		t.Fatal(err)
	}
	if r := m.handle(req); r.Error != "" {
		t.Fatal(r.Error)
	}
	pending = await(turn.Waiting)
	if m.handle(decision).Error == "" {
		t.Fatal("stale approval")
	}
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	if r := m.handle(Request{Provider: "codex", Op: "stop", ID: req.ID, Run: pending.Threads[0].Run}); r.Error != "" {
		t.Fatal(r.Error)
	}
	await(turn.Interrupted)
}

func TestInvalidIndex(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "threads.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := load(d, "codex"); err == nil {
		t.Fatal("invalid index accepted")
	}
}
