package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/project"
)

func TestLiveApplicationTools(t *testing.T) {
	m := claudeFixture(t)
	var applied []Caller
	op := Operation{Name: "thread.launch", Description: "Launch another thread", Arguments: "Prompt", Bind: func(data json.RawMessage) (any, func(context.Context, Caller) (any, error), error) {
		var q struct{ Prompt string }
		if json.Unmarshal(data, &q) != nil || q.Prompt == "" {
			return nil, nil, errors.New("bad args")
		}
		return q, func(_ context.Context, c Caller) (any, error) { applied = append(applied, c); return q, nil }, nil
	}}
	m.application = Application{op, {Name: "issue.list", ReadOnly: true}}
	dir := t.TempDir()
	start := issue(t, m, "launch", "", Request{Cwd: dir, Prompt: "stay running"})
	awaitReview(t, m, start.ID, func(x Summary, _ Response) bool { return x.CanSteer })
	m.Lock()
	r := m.threads[start.ID].active
	m.Unlock()
	search := func(q string) []Operation {
		t.Helper()
		res, err := r.applicationTool("mimori_tool_search", map[string]string{"query": q})
		if err != nil {
			t.Fatal(err)
		}
		return res.(fields)["operations"].([]Operation)
	}
	if got := search("*"); len(got) != 2 || got[0].Arguments != "" || got[0].Description != "" {
		t.Fatal(got)
	}
	if got := search("LAUNCH"); len(got) != 1 || got[0].Arguments != "Prompt" {
		t.Fatal(got)
	}
	begin := func(id string) (Request, <-chan error) {
		t.Helper()
		result := make(chan error, 1)
		go func() {
			_, err := r.applicationTool("mimori_call", map[string]string{"operation": op.Name, "requestId": id, "arguments": `{"prompt":"shadowed","Prompt":"selected"}`})
			result <- err
		}()
		v := issue(t, m, "wait", start.ID, Request{Run: start.RunID, Options: Options{Timeout: 2500}})
		if len(v.Pending) != 1 || !strings.Contains(v.Pending[0].Text, "selected") || strings.Contains(v.Pending[0].Text, "shadowed") {
			t.Fatal(v)
		}
		return Request{Run: start.RunID, Decision: v.Pending[0].ID}, result
	}
	d, result := begin("first")
	issue(t, m, "deny", start.ID, d)
	if <-result == nil || len(applied) != 0 {
		t.Fatal("denial ignored")
	}
	for _, k := range []string{"first", "first", "second"} {
		d, result = begin(k)
		issue(t, m, "allow", start.ID, d)
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	a := applied[0]
	if len(applied) != 3 || a != applied[1] || a.Key == applied[2].Key || a.Root != m.stateRoot() || a.Provider != m.provider || a.Driver != m.provider || a.Thread != start.ID || a.Run != start.RunID || a.DirectoryID == "" || a.Key == "first" {
		t.Fatal(applied)
	}
	d, result = begin("policy")
	_, err := project.Change(t.Context(), m.stateRoot(), "defaults", project.Request{Settings: project.Settings{Tools: map[string]bool{"mimori." + op.Name: false}}})
	if err != nil {
		t.Fatal(err)
	}
	issue(t, m, "allow", start.ID, d)
	if <-result == nil || len(applied) != 3 || len(search("launch")) != 0 {
		t.Fatal("stale policy")
	}
	issue(t, m, "stop", start.ID, Request{Run: start.RunID})
	if _, err = r.applicationTool("mimori_tool_search", map[string]string{"query": "*"}); err == nil {
		t.Fatal("expired turn")
	}
}
func TestPeerScopeIsCheckedAtUse(t *testing.T) {
	m := claudeFixture(t)
	dir := t.TempDir()
	a := issue(t, m, "launch", "", Request{Cwd: dir})
	b := issue(t, m, "launch", "", Request{Cwd: dir})
	other := issue(t, m, "launch", "", Request{Cwd: t.TempDir()})
	scope := ThreadScope{Directory: a.Threads[0].Cwd, DirectoryID: m.threads[a.ID].cwdID, Except: a.ID}
	q := Request{Options: Options{Scope: &scope}}
	list := issue(t, m, "list", "", q)
	if len(list.Threads) != 1 || list.Threads[0].ID != b.ID {
		t.Fatal(list)
	}
	for _, id := range []string{other.ID, a.ID} {
		for _, op := range []string{"read", "wait", "send", "organize", "stop"} {
			input := q
			input.Prompt = "do not start"
			if res := control(m, op, id, input); res.Error == "" {
				t.Fatal(op, res)
			}
		}
	}
	q.Token = "duplicate"
	q.Prompt = "stay running"
	running := issue(t, m, "send", b.ID, q)
	awaitReview(t, m, b.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	scope.DirectoryID = "changed"
	if res := control(m, "send", b.ID, q); res.Error == "" {
		t.Fatal("replay crossed scope")
	}
	scope.DirectoryID = m.threads[b.ID].cwdID
	issue(t, m, "stop", b.ID, Request{Run: running.RunID, Options: Options{Scope: &scope}})
}
func TestApplicationNotInherited(t *testing.T) {
	m := claudeFixture(t)
	m.application = Application{{Name: "write"}}
	for _, s := range []Summary{
		{ParentID: "caller", TaskID: "child"},
		{ParentID: "caller"},
		{ExternalGrant: "web"},
		{ReviewID: "standalone"},
	} {
		s.Driver, s.Reviews = m.provider, true
		r := &run{manager: m, s: &session{Summary: s}}
		tools, _ := r.tools()
		if slices.ContainsFunc(tools, func(v reviewTool) bool { return v.Name == "mimori_call" || v.Name == "mimori_tool_search" }) {
			t.Fatal(s)
		}
	}
}
