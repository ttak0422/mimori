package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/work"
)

func TestReferenceCLI(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("MIMORI_STATE_DIR", root)
	var buf bytes.Buffer
	for _, args := range [][]string{{"context", "track"}, {"context", "github-pr", "--target="}, {"context", "github-pr", "--target", "--help"}, {"context", "worktree", "--query", "text"}, {"context", "linear", "--limit", "200"}, {"context", "bad"}} {
		if err := run(args, &buf); err == nil || buf.Len() != 0 {
			t.Fatal("accepted", args)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("read created state", err)
	}
	call := func(args ...string) work.Work {
		t.Helper()
		buf.Reset()
		if err := run(append([]string{"work"}, args...), &buf); err != nil {
			t.Fatal(err)
		}
		var w work.Work
		if err := json.Unmarshal(buf.Bytes(), &w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := call("start", "--project", "test", "--text", "demo")
	w = call("attach", "--id", w.ID, "--source", "track", "--target", "42", "--vault", "/notes", "--title", "Knowledge")
	if len(w.References) != 1 || w.References[0].Title != "Knowledge" {
		t.Fatal(w)
	}
	w = call("detach", "--id", w.ID, "--source", "track", "--target", "42", "--vault", "/notes")
	if len(w.References) != 0 {
		t.Fatal(w)
	}
	buf.Reset()
	if err := run([]string{"context", "--help"}, &buf); err != nil || !strings.Contains(buf.String(), "track|confluence") {
		t.Fatal(err, buf.String())
	}
}

func TestPublicationRequiresConfirmationAndOneRequest(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		args []string
		body string
	}{
		{[]string{"publish"}, "{}"},
		{[]string{"publish", "--confirm=false"}, "{}"},
		{[]string{"publish", "--confirm"}, `{"plan":{"actor":"user"},"extra":true}`},
		{[]string{"publish", "--confirm"}, `{"plan":{"actor":"user"}}{}`},
		{[]string{"publish", "--confirm"}, strings.Repeat("x", 513<<10)},
	} {
		var out bytes.Buffer
		err := githubCommand(tc.args, strings.NewReader(tc.body), &out)
		if err == nil || strings.Contains(err.Error(), "executable") || out.Len() != 0 {
			t.Fatalf("unexpected publication attempt: %v %v", tc.args, err)
		}
	}
}
