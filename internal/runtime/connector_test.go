package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/connector"
)

func TestConnectorApprovalRechecksScope(t *testing.T) {
	m := claudeFixture(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var v struct {
			Method string
			ID     int
		}
		if json.NewDecoder(req.Body).Decode(&v) != nil {
			t.Error("request")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var result string
		switch v.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}`
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = `{"tools":[{"name":"write","inputSchema":{"type":"object"}}]}`
		case "tools/call":
			calls.Add(1)
			result = `{"content":[{"type":"text","text":"accepted"}]}`
		default:
			t.Error(v.Method)
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, v.ID, result)
	}))
	t.Cleanup(srv.Close)
	root := m.stateRoot()
	c := connector.Config{Scope: connector.Scope{ID: "server", Instance: m.provider}, URL: srv.URL, Allow: []string{"write"}}
	change := func() {
		p, err := connector.Plan(root, c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = connector.Change(root, c, p.Revision, p.Servers[0].Trust, false); err != nil {
			t.Fatal(err)
		}
	}
	change()
	started := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "stay running"})
	awaitReview(t, m, started.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	m.Lock()
	r := m.threads[started.ID].active
	m.Unlock()
	if _, err := r.mcpTool("mimori_mcp_tools", map[string]string{"server": "*"}); err != nil {
		t.Fatal(err)
	}
	begin := func(id string) (Request, <-chan error) {
		res := make(chan error, 1)
		go func() {
			_, err := r.mcpTool("mimori_mcp_call", map[string]string{"server": "server", "requestId": id, "tool": "write", "arguments": `{"name":"expected value"}`})
			res <- err
		}()
		got := issue(t, m, "wait", started.ID, Request{Run: started.RunID, Options: Options{Timeout: 1200}})
		if len(got.Pending) != 1 || !strings.Contains(got.Pending[0].Text, "expected value") || got.Pending[0].Secret || len(got.Pending[0].Questions) != 0 {
			t.Fatal(got)
		}
		return Request{Run: started.RunID, Decision: got.Pending[0].ID}, res
	}
	q, res := begin("decline")
	issue(t, m, "deny", started.ID, q)
	if <-res == nil || calls.Load() != 0 {
		t.Fatal("unexpected effect")
	}
	q, res = begin("stale")
	c.Disabled = true
	change()
	issue(t, m, "allow", started.ID, q)
	if !errors.Is(<-res, connector.ErrDisabled) || calls.Load() != 0 {
		t.Fatal("stale approval allowed")
	}
	c.Disabled = false
	change()
	q, res = begin("approved")
	issue(t, m, "allow", started.ID, q)
	if err := <-res; err != nil || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
	if control(m, "allow", started.ID, q).Error == "" {
		t.Fatal("approval replay")
	}
	issue(t, m, "stop", started.ID, Request{Run: started.RunID})
	if _, err := r.mcpTool("mimori_mcp_tools", map[string]string{"server": "*"}); err == nil {
		t.Fatal("expired parent")
	}
}
