package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/project"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

type fixture struct {
	Service
	t        *testing.T
	c        access.Credential
	r        project.Repository
	rows     []rt.Summary
	count    int
	revision int64
	seen     map[string]rt.Response
}

func setup(t *testing.T, scope string) *fixture {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "init"}, {"remote", "add", "origin", "https://github.com/test/example.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(string(b), err)
		}
	}
	h := &fixture{Service: New(filepath.Join(t.TempDir(), "state")), t: t, seen: map[string]rt.Response{}}
	ctx := t.Context()
	reg, err := project.Change(ctx, h.Root, "add", project.Request{ID: "visible", Paths: []string{dir}})
	if err != nil {
		t.Fatal(err)
	}
	h.r = reg.Projects[0].Repositories[0]
	if _, err = access.Init(ctx, h.Root, "client-test"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(h.Root, "private")
	request := access.Request{Kind: "mcp", Name: "editor", Project: "visible", Scope: scope, Provider: "codex", Expires: time.Now().Add(time.Hour).UnixMilli()}
	if scope != "read" {
		request.MaxRuns = 1
	}
	g, err := access.Issue(ctx, h.Root, request, file)
	if err != nil {
		t.Fatal(err)
	}
	h.c, err = access.ReadFile(file)
	if err != nil || h.c.Grant != g.ID {
		t.Fatal("credential file", err)
	}
	if _, err = access.Issue(ctx, h.Root, request, file); err == nil {
		t.Fatal("credential overwritten")
	}
	h.Call = h.call
	return h
}
func (h *fixture) call(q rt.Request) (rt.Response, error) {
	t := h.t
	if q.Provider != "codex" || q.Op != "thread" || q.Protocol != rt.ProtocolVersion {
		t.Fatal("bad route")
	}
	v := rt.Response{Protocol: rt.ProtocolVersion, ID: q.ID}
	v.Revision = h.revision
	switch q.Action {
	case "list":
		v.Threads = h.rows
	case "lookup":
		if a, ok := h.seen[q.Token]; ok {
			return a, nil
		}
		v.Error = "request not found"
	case "launch":
		if q.ExternalGrant != h.c.Grant || q.Reviews == nil || *q.Reviews || q.Cause != "external" || q.Plan == nil || !*q.Plan || q.Project != "visible" || q.ExpectedHead != h.r.Location.Head || q.Cwd != h.r.Location.Path {
			t.Fatalf("wrong binding %+v", q)
		}
		h.count++
		h.revision++
		v.ID = "local"
		v.RunID = "first"
		v.Route = "send"
		v.Status = turn.Running
		h.rows = append(h.rows, rt.Summary{ID: "local", Run: v.RunID, Status: turn.Running, ExternalGrant: q.ExternalGrant, Plan: true, Project: q.Project})
		h.seen[q.Token] = v
	case "status":
		for _, r := range h.rows {
			if q.ID == r.ID {
				v.Threads = []rt.Summary{r}
				v.Pending = []rt.Approval{
					{ID: "secret", Secret: true, Text: "super private"},
					{ID: "permission", Text: "command request"},
					{ID: "masked", Questions: []rt.Question{{ID: "nested", Text: "ask for secret", Secret: true}}},
					{ID: "question", Questions: []rt.Question{{ID: "normal", Text: "choose a color"}}},
				}
				break
			}
		}
	case "answer":
		if q.Decision != "question" {
			t.Error("unexpected authority")
		}
	default:
		t.Fatalf("unsupported action reached runtime: %s", q.Action)
	}
	return v, nil
}
func TestMCPScopesSubscriptionsAndRevalidation(t *testing.T) {
	h := setup(t, "read")
	ctx := t.Context()
	h.rows = []rt.Summary{{ID: "my", Project: "visible", Title: "visible", Run: "one"}, {ID: "secret", Project: "hidden", Title: "other title"}}
	var b bytes.Buffer
	s := session{Service: h.Service, auth: h.c, enc: json.NewEncoder(&b)}
	if err := s.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	rpc := func(raw string) string {
		b.Reset()
		if err := s.handle(ctx, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), h.c.Secret) || strings.Contains(b.String(), "other title") {
			t.Fatal("data outside scope")
		}
		return b.String()
	}
	if !strings.Contains(rpc(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), "Initialize") {
		t.Error("lifecycle bypass")
	}
	rpc(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	rpc(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	tools := rpc(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if strings.Contains(tools, "launch") || !strings.Contains(tools, "mimori_list") {
		t.Fatal("tools scope")
	}
	for _, op := range []string{"launch", "stop", "delegate", "request_secret", "answer", "review_start", "allow", "environment_link"} {
		if !strings.Contains(rpc(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"mimori_%s","arguments":{}}}`, op)), "unavailable") {
			t.Fatal(op)
		}
	}
	if v := rpc(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"mimori_status","arguments":{"id":"my"}}}`); strings.Contains(v, "super private") || strings.Contains(v, "command request") || strings.Contains(v, "nested") || !strings.Contains(v, "choose a color") {
		t.Fatal(v)
	}
	sub := fmt.Sprintf(`{"jsonrpc":"2.0","id":"id","method":"resources/subscribe","params":{"uri":%q}}`, s.uri())
	rpc(sub)
	if s.sub == nil {
		t.Fatal("no subscription")
	}
	cursor := s.sub.cursor
	b.Reset()
	if err := s.poll(ctx); err != nil || b.Len() != 0 {
		t.Fatal("duplicate notification", err)
	}
	h.revision++
	h.rows[0].Title = "new"
	if err := s.poll(ctx); err != nil || !strings.Contains(b.String(), "notifications/resources/updated") || strings.Contains(b.String(), "new") {
		t.Fatal("unsafe notification", err)
	}
	v, err := h.Do(ctx, h.c, "mcp", Request{Operation: "list", Cursor: cursor})
	if err != nil || !v.Resync || len(v.Threads) != 1 || v.Threads[0].Title != "new" {
		t.Fatal(v, err)
	}
	rpc(strings.Replace(sub, "subscribe", "unsubscribe", 1))
	if s.sub != nil {
		t.Fatal("still subscribed")
	}
	if _, err = h.Do(ctx, h.c, "machine", Request{Operation: "info"}); !errors.Is(err, access.ErrDenied) {
		t.Fatal("grant crossed protocols")
	}
	if _, err = access.Revoke(ctx, h.Root, h.c.Grant); err != nil {
		t.Fatal(err)
	}
	if err = s.poll(ctx); !errors.Is(err, access.ErrDenied) {
		t.Fatal("revoked client retained access")
	}
}
func TestMCPBoundWritesCannotEscalate(t *testing.T) {
	h := setup(t, "plan")
	ctx := t.Context()
	call := func(q Request) (Reply, error) { return h.Do(ctx, h.c, "mcp", q) }
	q := Request{Operation: "launch", Repository: h.r.Location.Repository, Head: h.r.Location.Head, Prompt: "review", Key: "one"}
	v, err := call(q)
	if err != nil || v.ID == "" || v.Run == "" || h.count != 1 {
		t.Fatal(v, err)
	}
	if v, err = call(q); err != nil || !v.Replayed || h.count != 1 {
		t.Fatal(err, v)
	}
	q.Prompt = "changed"
	if _, err = call(q); err == nil {
		t.Error("changed payload accepted")
	}
	q.Key = "two"
	if _, err = call(q); !errors.Is(err, access.ErrBudget) {
		t.Fatal(err)
	}
	for _, op := range []string{"allow", "review", "secret", "delegate", "configure", "goal-set", "transfer"} {
		if _, err = call(Request{Operation: op, ID: "local", Run: "first"}); err == nil {
			t.Error(op)
		}
	}
	for _, id := range []string{"permission", "masked", "secret", "question"} {
		_, err = call(Request{Operation: "answer", ID: "local", Run: "first", Decision: id, Answers: map[string][]string{"normal": {"red"}}})
		if (err == nil) != (id == "question") {
			t.Error(id, err)
		}
	}
	if access.Bound(ctx, h.Root, h.c.Grant, "codex", "visible", false, false, false) == nil || access.Bound(ctx, h.Root, h.c.Grant, "codex", "visible", true, true, false) == nil {
		t.Error("escaped scope")
	}
	if _, err = project.Change(ctx, h.Root, "unregister", project.Request{ID: "visible"}); err != nil {
		t.Fatal(err)
	}
	if _, err = project.Change(ctx, h.Root, "add", project.Request{ID: "visible", Paths: []string{h.r.Location.Path}}); err != nil {
		t.Fatal(err)
	}
	if _, err = call(Request{Operation: "list"}); !errors.Is(err, access.ErrDenied) {
		t.Fatal("reused grant after registration change")
	}
}
func TestMCPStreamAndExpiry(t *testing.T) {
	h := setup(t, "read")
	ctx := t.Context()
	var out bytes.Buffer
	c := h.c
	c.Secret = strings.Repeat("0", 64)
	if err := h.MCP(ctx, c, strings.NewReader(""), &out); !errors.Is(err, access.ErrDenied) {
		t.Fatal("invalid token")
	}
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mimori_list","arguments":{"parent":"other"}}}
{"jsonrpc":"2.0","id":3,"method":"resources/list"}
`
	if err := h.MCP(ctx, h.c, strings.NewReader(in), &out); err != nil || strings.Count(out.String(), "\n") != 3 || !strings.Contains(out.String(), "Invalid parameters") || strings.Contains(out.String(), h.c.Secret) {
		t.Fatal(err, out.String())
	}
	file := filepath.Join(h.Root, "short")
	g, err := access.Issue(ctx, h.Root, access.Request{Kind: "mcp", Name: "short-lived", Project: "visible", Scope: "read", Provider: "codex", Expires: time.Now().Add(80 * time.Millisecond).UnixMilli()}, file)
	if err != nil {
		t.Fatal(err)
	}
	c, err = access.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.UnixMilli(g.Expires)) + time.Millisecond)
	if _, err = h.Do(ctx, c, "mcp", Request{Operation: "list"}); !errors.Is(err, access.ErrDenied) {
		t.Fatal("expired client")
	}
	if err = os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = access.ReadFile(file); !errors.Is(err, access.ErrDenied) {
		t.Fatal("insecure credential file")
	}
}
