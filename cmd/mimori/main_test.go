package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/artifact"
	"github.com/ttak0422/mimori/v2/internal/work"
)

func TestPreviewHTML(t *testing.T) {
	var bitmap, out bytes.Buffer
	if err := png.Encode(&bitmap, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(artifact.Preview{Height: 180, PNG: bitmap.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	old := artifact.Viewer
	t.Cleanup(func() { artifact.Viewer = old })
	artifact.Viewer = filepath.Join(t.TempDir(), "viewer")
	script := `#!/bin/sh
test "$#" = 1 && test "$1" = --preview || exit 1
IFS= read -r doc
case "$doc" in
  *Content-Security-Policy*'<h1>Example</h1>'*) echo '` + string(want) + `' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(artifact.Viewer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	const source = "<h1>Example</h1>"
	for _, arg := range []string{"--show", "example.html"} {
		if err := run([]string{"preview-html", arg}, &out); err == nil || out.Len() != 0 {
			t.Fatalf("accepted argument %q", arg)
		}
	}
	for _, s := range []string{"", source + "<script>bad()</script>", source + strings.Repeat("x", 96<<10)} {
		if err := previewHTML(strings.NewReader(s), &out); err == nil || out.Len() != 0 {
			t.Fatalf("accepted invalid HTML of length %d", len(s))
		}
	}
	if err := previewHTML(strings.NewReader(source), &out); err != nil || !bytes.Equal(bytes.TrimSpace(out.Bytes()), want) {
		t.Fatalf("preview: %s, %v", out.Bytes(), err)
	}
}

func TestWorkCLI(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMORI_STATE_DIR", filepath.Join(root, "personal"))
	call := func(dest any, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if err := run(append([]string{"work"}, args...), &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if err := json.Unmarshal(out.Bytes(), dest); err != nil {
			t.Fatalf("%v: %v for %s", args, err, out.String())
		}
	}
	var first, retry work.Work
	start := []string{"start", "--project", "mimori", "--text", "調査", "--token", "request-1"}
	call(&first, start...)
	call(&retry, start...)
	if first.ID == "" || retry.ID != first.ID || first.Title != "調査" {
		t.Fatalf("unexpected start or retry: %+v %+v", first, retry)
	}
	var added, linked work.Work
	call(&added, "add", "--id", first.ID, "--text", "Read results")
	call(&linked, "link", "--id", first.ID, "--provider", "codex", "--session", "s")
	if len(added.Tasks) != 1 || len(linked.Sessions) != 1 || linked.Sessions[0].ID != "s" {
		t.Fatalf("unexpected task or link: %+v %+v", added, linked)
	}
	var done work.Work
	call(&done, "done", "--id", first.ID, "--task", added.Tasks[0].ID)
	var history []work.Activity
	call(&history, "history", "--id", first.ID)
	if len(history) != 4 || history[3].Kind != "done" {
		t.Fatal(history)
	}
	var list []work.Work
	call(&list, "list", "--project", "mimori")
	if len(list) != 1 || list[0].ID != first.ID || len(list[0].Tasks) != 1 || !list[0].Tasks[0].Done {
		t.Fatal(list)
	}
	other := filepath.Join(root, "business")
	call(&list, "list", "--state-dir", other)
	if list == nil || len(list) != 0 {
		t.Fatal(list)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("list created state: %v", err)
	}
	var board []work.BoardEntry
	call(&board, "list", "--board", "--state-dir", other)
	if _, err := os.Stat(other); !os.IsNotExist(err) || board == nil || len(board) != 0 {
		t.Fatalf("board created state: %v %v", err, board)
	}
	call(&done, "block", "--id", first.ID, "--text", "Waiting for design")
	call(&done, "attach", "--id", first.ID, "--source", "track", "--vault", root, "--target", "76", "--title", "private title")
	for range 6 {
		call(&done, "report", "--id", first.ID, "--text", "private progress")
	}
	call(&done, "start", "--project", "other", "--text", "unlinked")
	call(&board, "list", "--board")
	if len(board) != 1 || board[0].Project != "mimori" || board[0].Blocked != "Waiting for design" ||
		len(board[0].Sessions) != 1 || board[0].Sessions[0].ID != "s" || len(board[0].References) != 1 ||
		board[0].References[0].Vault != root || board[0].References[0].Title != "" {
		t.Fatal(board)
	}
	call(&done, "resume", "--id", first.ID)
	board = nil
	call(&board, "list", "--board", "--project", "mimori")
	if len(board) != 1 || board[0].Blocked != "" {
		t.Fatal(board)
	}
	call(&done, "complete", "--id", first.ID)
	call(&board, "list", "--board")
	if len(board) != 0 {
		t.Fatal(board)
	}
}

func TestLostOutput(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv("MIMORI_STATE_DIR", dir)
	r, w := io.Pipe()
	r.Close()
	defer w.Close()
	start := []string{"work", "start", "--project", "p", "--text", "x", "--token", "request"}
	if err := run(start, w); !errors.Is(err, io.ErrClosedPipe) || !strings.Contains(err.Error(), "saved") {
		t.Fatalf("missing confirmation after lost output: %v", err)
	}
	if err := run(start, io.Discard); err != nil {
		t.Fatal(err)
	}
	rows, err := work.List(t.Context(), dir, "", -1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("retry: %v, %v", rows, err)
	}
}

func TestVerificationCLI(t *testing.T) {
	t.Setenv("MIMORI_STATE_DIR", filepath.Join(t.TempDir(), "personal"))
	runWork := func(dst any, args ...string) {
		t.Helper()
		var out bytes.Buffer
		err := run(append([]string{"work"}, args...), &out)
		if dst == nil {
			if err == nil || out.Len() != 0 {
				t.Fatalf("accepted %q", args)
			}
			return
		}
		if err != nil || json.Unmarshal(out.Bytes(), dst) != nil {
			t.Fatalf("%q: %s, %v", args, out.String(), err)
		}
	}
	var w work.Work
	runWork(&w, "start", "--project", "editor", "--text", "Resize")
	runWork(&w, "link", "--id", w.ID, "--provider", "codex", "--session", "same")
	runWork(&w, "expect", "--id", w.ID, "--text", "load 100 sessions", "--before", "300", "--at-most", "200", "--unit", "ms", "--if-seq", "2")
	if len(w.Tasks) != 1 || w.Checks["1"].Before != "300" {
		t.Fatal(w)
	}
	runWork(nil, "verify", "--id", w.ID, "--task", "1", "--result", "pass", "--by", "bench", "--text", "too slow")
	runWork(nil, "verify", "--id", w.ID, "--task", "1", "--after", "100", "--by", "bench", "--text", "stale", "--if-seq", "2")
	runWork(nil, "verify", "--id", w.ID, "--task", "1", "--after", "100", "--by", "bench")
	runWork(nil, "done", "--id", w.ID, "--task", "1")
	runWork(&w, "verify", "--id", w.ID, "--task", "1", "--after", "198.7", "--by", "bench", "--text", "trial 1", "--if-seq", "3")
	if w.Checks["1"].Latest.Result != "pass" || w.Tasks[0].Done {
		t.Fatal(w)
	}
	var linked []work.Work
	runWork(nil, "list", "--provider", "codex")
	runWork(nil, "list", "--session", "same")
	runWork(nil, "list", "--provider", "codex", "--session", "same", "--board")
	runWork(&linked, "list", "--provider", "claude-code", "--session", "same")
	if len(linked) != 0 {
		t.Fatal(linked)
	}
	runWork(&linked, "list", "--provider", "codex", "--session", "same")
	if len(linked) != 1 || linked[0].Checks["1"].Latest.Text != "trial 1" {
		t.Fatal(linked)
	}
	runWork(&w, "done", "--id", w.ID, "--task", "1", "--if-seq", "4")
	runWork(&w, "complete", "--id", w.ID)
	var history []work.Activity
	runWork(&history, "history", "--id", w.ID, "--task", "1")
	if len(history) != 2 || history[0].Kind != "expect" || history[1].Verification.Check.Latest.Text != "trial 1" {
		t.Fatal(history)
	}
	runWork(nil, "history", "--id", w.ID, "--task", "2")
	runWork(&linked, "list", "--provider", "codex", "--session", "same")
	if len(linked) != 0 {
		t.Fatal(linked)
	}
}

func TestStateDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MIMORI_STATE_DIR", "")
	t.Setenv("NVIM_APPNAME", "")
	t.Setenv("XDG_STATE_HOME", "")
	check := func(override, want string) {
		t.Helper()
		if got, err := stateDir(override); err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	}
	check("", filepath.Join(home, ".local/state/nvim/mimori-v2"))
	t.Setenv("XDG_STATE_HOME", home)
	t.Setenv("NVIM_APPNAME", "nagi/work")
	check("", filepath.Join(home, "nagi/work/mimori-v2"))
	for _, app := range []string{"../wrong", "nvim/../other", "/absolute", "."} {
		t.Setenv("NVIM_APPNAME", app)
		if _, err := stateDir(""); err == nil {
			t.Errorf("accepted NVIM_APPNAME=%q", app)
		}
	}
	t.Setenv("MIMORI_STATE_DIR", home)
	check("", home)
	check("/explicit", "/explicit")
}

func TestWorkUsage(t *testing.T) {
	t.Setenv("MIMORI_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	for _, args := range [][]string{
		{}, {"daemon"}, {"work"}, {"work", "unknown"}, {"work", "list", "--id", "x"},
		{"work", "list", "--state-dir", "relative"}, {"work", "list", "--state-dir="},
		{"work", "list", "--state-dir", "/a", "--state-dir", "/b"},
		{"work", "start", "--token=", "--project", "p", "--text", "x"},
		{"work", "start", "--project", "p", "--text", "x", "extra"},
	} {
		var out bytes.Buffer
		if err := run(args, &out); err == nil || out.Len() != 0 {
			t.Errorf("%v: got %q, %v", args, out.String(), err)
		}
	}
	var out bytes.Buffer
	if err := run([]string{"work", "link", "--help"}, &out); err != nil ||
		!strings.Contains(out.String(), "-session") || strings.Contains(out.String(), "-task") {
		t.Fatalf("link help: %q, %v", out.String(), err)
	}
}
