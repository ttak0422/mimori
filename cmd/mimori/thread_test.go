package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/state"
)

func TestThreadCLIDaemon(t *testing.T) {
	dir := os.Getenv("MIMORI_CLI_TEST_DIR")
	if dir == "" {
		return
	}
	if err := run([]string{"serve", dir, "codex"}, os.Stdout); err != nil {
		t.Fatal(err)
	}
}

func cliDaemon(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	dir := filepath.Join(root, "codex")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	// Use a controlled executable so the real socket and CLI never need
	// a local installation, home directory or provider credentials.
	fixture := `#!/bin/sh
while IFS= read -r line; do
 ticket=${line%%,*}
 case "$line" in
 *'"id":"init"'*) echo '{"id":"init","result":{}}';;
 *'"method":"thread/start"'*|*'"method":"thread/resume"'*) echo "$ticket"',"result":{"thread":{"id":"native"}}}';;
 *'"method":"turn/start"'*)
   echo "$ticket"',"result":{"turn":{"id":"turn"}}}'
   case "$line" in
    *'"text":"question"'*) echo '{"id":7,"method":"item/tool/requestUserInput","params":{"threadId":"native","turnId":"turn","questions":[{"id":"choice","question":"Colour?"}]}}';;
   esac;;
 *'"method":"turn/interrupt"'*) echo '{"method":"turn/completed","params":{"threadId":"native","turn":{"id":"turn","status":"interrupted"}}}';;
 *'"id":7'*)
   echo '{"method":"item/completed","params":{"threadId":"native","turnId":"turn","item":{"type":"agentMessage","id":"answer","text":"confirmed"}}}'
   echo '{"method":"turn/completed","params":{"threadId":"native","turn":{"id":"turn","status":"completed"}}}';;
 esac
done
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	sock := state.SocketDir(real)
	cmd := exec.Command(os.Args[0], "-test.run=^TestThreadCLIDaemon$")
	cmd.Env = []string{"HOME=" + bin, "PATH=" + bin, "MIMORI_CLI_TEST_DIR=" + dir, "GORACE=atexit_sleep_ms=0", "TMPDIR=" + os.TempDir()}
	cmd.Stderr, cmd.Stdout = os.Stderr, os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
		os.Remove(sock)
	})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if c, e := net.DialTimeout("unix", filepath.Join(sock, "run.sock"), 30*time.Millisecond); e == nil {
			c.Close()
			return root
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("socket not ready")
	return ""
}

func TestCLIWaitAndPartialLaunchReplay(t *testing.T) {
	root := cliDaemon(t)
	cwd := t.TempDir()
	invoke := func(code int, stdin string, args ...string) []byte {
		t.Helper()
		var out bytes.Buffer
		err := threadCommand(append(args, "--state-dir", root), strings.NewReader(stdin), &out)
		var status exitError
		if code == 0 && err != nil || code != 0 && (!errors.As(err, &status) || status.code != code) {
			t.Fatalf("%v %v %.480s", args, err, out.String())
		}
		return out.Bytes()
	}
	call := func(code int, stdin string, args ...string) rt.Response {
		t.Helper()
		var v rt.Response
		if err := json.Unmarshal(invoke(code, stdin, args...), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	group := func(code int, second string) []rt.Response {
		t.Helper()
		input := fmt.Sprintf(`[{"Token":"alpha","Title":"first","Cwd":%q},{"Token":"beta","Title":"second","Cwd":%q}]`, cwd, second)
		var res []rt.Response
		if err := json.Unmarshal(invoke(code, input, "batch"), &res); err != nil || len(res) != 2 {
			t.Fatal(res, err)
		}
		return res
	}
	partial := group(1, "relative")
	if partial[0].ID == "" || partial[1].Error == "" {
		t.Fatal(partial)
	}
	entries := group(0, cwd)
	if !entries[0].Replayed || entries[0].ID != partial[0].ID || entries[1].Replayed || entries[1].ID == "" {
		t.Fatal(entries)
	}
	if rows := call(0, "", "list").Threads; len(rows) != 2 {
		t.Fatal(rows)
	}
	id := entries[0].ID
	if got := call(0, "", "lookup", "--token", "alpha"); got.ID != id {
		t.Fatal(got)
	}
	a := call(0, "question", "send", "--id", id, "--stdin", "--history")
	q := call(3, "", "wait", "--id", id, "--run", a.RunID, "--timeout-ms", "5000")
	if q.Reason != "input" || len(q.Pending) != 1 {
		t.Fatal(q)
	}
	decision := q.Pending[0].ID
	if res := call(0, "", "questions", "--id", id, "--decision", decision); len(res.Pending) != 1 {
		t.Fatal(res)
	}
	call(0, `{"choice":["blue"]}`, "answer", "--id", id, "--run", a.RunID, "--decision", decision, "--answers", "-")
	if res := call(0, "", "wait", "--id", id, "--run", a.RunID); res.Status != "completed" {
		t.Fatal(res)
	}
	if text := invoke(0, "", "result", "--id", id, "--human"); !bytes.Contains(text, []byte("confirmed")) {
		t.Fatal(string(text))
	}
	stalled := call(0, "", "send", "--id", id, "--prompt", "hold")
	if r := call(2, "", "wait", "--id", id, "--run", stalled.RunID, "--timeout-ms", "5"); !r.Timeout {
		t.Fatal(r)
	}
	for _, p := range []string{"one", "two"} {
		call(0, "", "queue", "--id", id, "--prompt", p)
	}
	before := call(0, "", "queue-list", "--id", id)
	if len(before.Queue) != 2 {
		t.Fatal(before)
	}
	first := before.Queue[0]
	data := fmt.Sprintf(`{"ID":%q,"Decision":%q,"Expected":%q,"Before":null}`, id, first.ID, before.QueueVersions[first.ID])
	after := call(0, data, "queue-move", "--input", "-")
	if len(after.Queue) != 2 || after.Queue[1].ID != first.ID {
		t.Fatal(after)
	}
	call(0, "", "stop", "--id", id, "--run", stalled.RunID)
	if r := call(4, "", "wait", "--id", id, "--run", stalled.RunID, "--timeout-ms", "5000"); r.Status != "interrupted" {
		t.Fatal(r)
	}
	scratch := call(0, "", "launch", "--scratch", "--title", "temporary")
	if !strings.HasPrefix(scratch.Threads[0].Cwd, filepath.Join(root, "scratch")) && !strings.HasSuffix(scratch.Threads[0].Cwd, "/scratch/"+scratch.ID) {
		t.Fatal(scratch)
	}
}

func TestCLIInputRestrictionsAndHumanRendering(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	for _, input := range []string{`{"Dir":"/"}`, `{"Action":"send"}`, `{"Cause":"workflow"}`, `{"Scope":{}}`, `{"Unknown":1}`, `{}{}`, `null`} {
		if err := threadCommand([]string{"launch", "--input", "-", "--state-dir", root}, strings.NewReader(input), &bytes.Buffer{}); err == nil {
			t.Fatal(input)
		}
	}
	if err := threadCommand([]string{"launch", "--scratch", "--project", "unrelated", "--state-dir", root}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("ambiguous project")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("bad request created state", err)
	}
	var out bytes.Buffer
	r := rt.Response{Text: "\x1b[31mred\x1b[0m", Details: rt.Details{Figures: []rt.Figure{{ID: "figure-id", Title: "推移"}}, Titles: []rt.TitleChange{{Title: "renamed"}}, RunID: "start", ResultRun: "final"}}
	if err := displayThread(&out, r); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"figure-id", "renamed", "final", "red"} {
		if !strings.Contains(out.String(), part) || strings.Contains(out.String(), "\x1b") {
			t.Fatal(out.String())
		}
	}
}
