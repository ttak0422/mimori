package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/work"
)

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
