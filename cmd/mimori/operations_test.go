package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/flow"
)

func TestCLISummaryReadsDoNotInitialize(t *testing.T) {
	root := filepath.Join(t.TempDir(), "uninitialized")
	t.Setenv("MIMORI_STATE_DIR", root)
	t.Setenv("HOME", t.TempDir())
	for _, op := range []string{"coordinator dashboard", "coordinator events", "coordinator status", "schedule list", "workflow list", "workflow questions", "watch list", "link list", "environment list", "remote list", "transfer list", "mcp list", "access list", "project list", "issue capabilities"} {
		var out bytes.Buffer
		if err := run(strings.Fields(op), &out); err != nil || !json.Valid(out.Bytes()) {
			t.Errorf("%s: %v %s", op, err, out.String())
		}
		if _, err := os.Stat(root); !os.IsNotExist(err) {
			t.Fatalf("read %s created state: %v", op, err)
		}
	}
}

func TestCLIWorkflowAndSchedule(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("MIMORI_STATE_DIR", root)
	t.Setenv("HOME", t.TempDir())
	invoke := func(ok bool, input, cmd string, dst any) string {
		t.Helper()
		args := append(strings.Fields(cmd), "--manual")
		if input != "" {
			args = append(args, "--input", "-")
		}
		var out bytes.Buffer
		err := flowCommand(args, strings.NewReader(input), &out)
		if (err == nil) != ok {
			t.Fatalf("%s: %v %s", cmd, err, out.String())
		}
		if ok && (!json.Valid(out.Bytes()) || dst != nil && json.Unmarshal(out.Bytes(), dst) != nil) {
			t.Fatalf("%s: %s", cmd, out.String())
		}
		return out.String()
	}
	def := `{"Name":"publish","Version":"v1","Steps":[{"Name":"confirm","Kind":"approval","Prompt":"Publish?","Choices":["yes","no"]}]}`
	var plan struct{ Trust string }
	invoke(true, def, "workflow plan", &plan)
	invoke(true, def, "workflow define --trust "+plan.Trust, nil)
	var r flow.Run
	invoke(true, "", "workflow start --name publish --key request --subject release", &r)
	if r.ID == "" {
		t.Fatal("missing result identity")
	}
	operator := func() {
		t.Helper()
		engine, err := flow.Open(root, true)
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		w, err := flow.Acquire(engine)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		for range 3 {
			if err = w.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	operator()
	which := " --id " + r.ID
	invoke(true, "", "workflow show"+which, &r)
	if r.Nodes["confirm"] == nil || r.Nodes["confirm"].Ticket == "" {
		t.Fatalf("%+v", r)
	}
	for _, cmd := range []string{"workflow list --subject release", "workflow questions --kind approval", "coordinator dashboard", "workflow history" + which, "coordinator events"} {
		if out := invoke(true, "", cmd, nil); !strings.Contains(out, r.ID) {
			t.Fatal(cmd, out)
		}
	}
	invoke(true, fmt.Sprintf(`{"ID":%q,"Step":"head","Value":"abc"}`, r.ID), "workflow set", nil)
	if out := invoke(true, "", "workflow store"+which+" --prefix he", nil); !strings.Contains(out, "abc") {
		t.Fatal(out)
	}
	invoke(true, "", "workflow unset"+which+" --step head", nil)
	args := "workflow approve" + which + " --step confirm --key decision --choice yes --reason checked --expected "
	invoke(false, "", args+"expired", nil)
	invoke(true, "", args+r.Nodes["confirm"].Ticket, nil)
	operator()
	invoke(true, "", "workflow show"+which, &r)
	if r.Status != "completed" {
		t.Fatal(r.Status, r.Nodes["confirm"])
	}
	var s flow.Schedule
	invoke(true, `{"ID":"daily","Definition":"publish","Version":"v1","Timing":{"Kind":"fixed_time","Time":"09:30","Zone":"Asia/Tokyo","Days":[1,2,3,4,5]}}`, "schedule add", &s)
	if s.Next == 0 || s.Rev == 0 {
		t.Fatal(s)
	}
	pause := fmt.Sprintf("schedule pause --id daily --revision %d", s.Rev)
	invoke(true, "", pause, &s)
	invoke(false, "", pause, nil)
	invoke(true, "", fmt.Sprintf("schedule resume --id daily --revision %d", s.Rev), &s)
	for range 2 {
		invoke(true, "", "schedule run --id daily --key instant", nil)
	}
	invoke(true, "", "schedule show --id daily", &s)
	if s.Queued != 1 {
		t.Fatal(s)
	}
}

func TestCLIGrantRestrictedToApprovedProject(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("MIMORI_STATE_DIR", root)
	t.Setenv("HOME", t.TempDir())
	var log bytes.Buffer
	invoke := func(ok bool, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(args, &out); (err == nil) != ok || ok && !json.Valid(out.Bytes()) {
			t.Fatalf("%s: %v", args, err)
		}
		log.Write(out.Bytes())
		return out.String()
	}
	invoke(true, "environment", "init", "--name", "test")
	invoke(true, "project", "add", "--id", "example", "--path", projectRepository(t))
	file := filepath.Join(root, "credential.json")
	grant := append(strings.Fields("access grant --name viewer --kind mcp --project example --provider codex --scope read --credential"), file)
	invoke(false, grant...)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("credential created without confirmation")
	}
	invoke(true, append(grant, "--confirm")...)
	invoke(false, append(grant, "--confirm")...)
	c, err := access.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	g, err := access.Authenticate(t.Context(), root, c, "mcp")
	if err != nil || g.ID != c.Grant || g.Scope != "read" || g.Project != "example" {
		t.Fatal(g, err)
	}
	if !strings.Contains(invoke(true, "access", "list"), g.ID) {
		t.Fatal("grant missing")
	}
	invoke(true, "access", "revoke", "--id", g.ID)
	if _, err = access.Authenticate(t.Context(), root, c, "mcp"); !errors.Is(err, access.ErrDenied) {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), c.Secret) {
		t.Fatal("credential exposed in the CLI")
	}
}
