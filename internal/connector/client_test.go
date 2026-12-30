package connector

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const schema = `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`
const initialize = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}`
const tools = `{"tools":[{"name":"invoke","description":"test","inputSchema":` + schema + `},{"name":"unapproved","inputSchema":{}}]}`

type packet struct {
	ID     int
	Method string
	Params struct {
		Arguments struct{ Text string }
		Name      string
	}
}

func TestConnectorProcess(t *testing.T) {
	token := os.Getenv("MIMORI_CONNECTOR_TEST_TOKEN")
	if token == "" {
		return
	}
	if os.Getenv("MIMORI_UNRELATED") != "" {
		t.Fatal("inherited unapproved credentials")
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var q packet
		if json.Unmarshal(in.Bytes(), &q) != nil {
			t.Fatal("malformed request")
		}
		var result string
		switch q.Method {
		case "initialize":
			result = initialize
		case "notifications/initialized":
			continue
		case "tools/list":
			result = tools
		case "tools/call":
			if q.Params.Name != "invoke" {
				t.Fatal("unauthorized method")
			}
			s := q.Params.Arguments.Text
			if s == "leak" {
				s = token
			}
			if s == "block" {
				time.Sleep(8 * time.Second)
			}
			b, _ := json.Marshal(s)
			result = fmt.Sprintf(`{"content":[{"type":"text","text":%s}]}`, b)
		default:
			t.Fatal("unexpected method")
		}
		fmt.Println(`{"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":%s}\n", q.ID, result)
	}
}
func configure(t *testing.T, root string, c Config) Info {
	t.Helper()
	plan, err := Plan(root, c)
	if err != nil {
		t.Fatal(err)
	}
	info := plan.Servers[0]
	if _, err = Change(root, c, plan.Revision, info.Trust, false); err != nil {
		t.Fatal(err)
	}
	return info
}
func TestConnectorSettingsAndStdio(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("MIMORI_CONNECTOR_TEST_TOKEN", "private token returned")
	t.Setenv("MIMORI_UNRELATED", "not inherited")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Scope: Scope{ID: "local"}, Directory: t.TempDir(), Command: []string{executable, "-test.run=^TestConnectorProcess$", "--", "private argument"}, Environment: []string{"MIMORI_CONNECTOR_TEST_TOKEN"}, Allow: []string{"invoke"}}
	info := configure(t, root, c)
	inv, err := List(root)
	b, _ := json.Marshal(inv)
	if err != nil || len(inv.Servers) != 1 || strings.Contains(string(b), "private") || strings.Contains(string(b), "test.run") || strings.Contains(string(b), c.Directory) {
		t.Fatal(inv, err)
	}
	if _, err = Change(root, c, 0, info.Trust, false); !errors.Is(err, ErrChanged) {
		t.Fatal("stale revision")
	}
	s := Scope{Instance: "codex", ID: "local"}
	client, err := Open(root, s, info.Trust)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := client.Tools(t.Context()); err != nil || len(v.Tools) != 1 || v.Tools[0].Name != "invoke" {
		t.Fatal(v, err)
	}
	call := func(key, tool, text string) (Result, error) {
		return client.CallOnce(t.Context(), key, tool, []byte(text), nil)
	}
	if _, err = call("blocked", "unapproved", "{}"); err == nil {
		t.Fatal("allowlist")
	}
	if _, err = call("schema", "invoke", "{}"); err == nil {
		t.Fatal("schema")
	}
	v, err := call("one", "invoke", `{"text":"日本語"}`)
	if err != nil || len(v.Text) != 1 || v.Text[0] != "日本語" {
		t.Fatal(v, err)
	}
	if _, err = call("one", "invoke", `{"text":"日本語"}`); err == nil {
		t.Fatal("duplicate delivery")
	}
	if v, err := call("leak", "invoke", `{"text":"leak"}`); err == nil || len(v.Text) > 0 || strings.Contains(err.Error(), "private") {
		t.Fatal("secret exposed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	if _, err = client.CallOnce(ctx, "wait", "invoke", []byte(`{"text":"block"}`), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	c.Instance = "codex"
	c.Disabled = true
	x := configure(t, root, c)
	if _, err = Open(root, s, ""); !errors.Is(err, ErrDisabled) {
		t.Fatal("disabled connection fell back", err)
	}
	if _, err = client.Tools(t.Context()); !errors.Is(err, ErrDisabled) {
		t.Fatal("revoked client", err)
	}
	if _, err = Change(root, c, 2, x.Trust, true); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(root, s, info.Trust); err != nil {
		t.Fatal(err)
	}
}
func TestConnectorHTTP(t *testing.T) {
	var closed, called atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			closed.Add(1)
			return
		}
		var q packet
		if json.NewDecoder(r.Body).Decode(&q) != nil || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			t.Error("bad request")
			w.WriteHeader(400)
			return
		}
		if q.Method != "initialize" && (r.Header.Get("MCP-Session-Id") != "session" || r.Header.Get("MCP-Protocol-Version") != protocol) {
			t.Error("missing binding")
		}
		w.Header().Set("Content-Type", "application/json")
		switch q.Method {
		case "initialize":
			w.Header().Set("MCP-Session-Id", "session")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":%s}`, initialize)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":%s}\n\n", tools)
		case "tools/call":
			called.Add(1)
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":32,"result":{"structuredContent":{"value":42},"content":[]}}`)
		default:
			t.Error("unexpected message")
		}
	}))
	t.Cleanup(srv.Close)
	root := filepath.Join(t.TempDir(), "state")
	c := Config{Scope: Scope{ID: "http"}, URL: srv.URL, Allow: []string{"invoke"}}
	info := configure(t, root, c)
	client, err := Open(root, c.Scope, info.Trust)
	if err != nil {
		t.Fatal(err)
	}
	v, err := client.CallOnce(t.Context(), "key", "invoke", []byte(`{"text":"hi"}`), nil)
	if err != nil || string(v.Structured) != `{"value":42}` || closed.Load() != 1 || called.Load() != 1 {
		t.Fatal(v, err, closed.Load(), called.Load())
	}
	c.Headers = map[string]string{"Authorization": "HEADER"}
	if _, err = Plan(root, c); err == nil {
		t.Fatal("credentials over plaintext HTTP")
	}
	for _, s := range []string{"https://user@host.invalid", "https://host.invalid?token=1234", "file:///tmp/local", "http://remote.invalid/"} {
		c.URL = s
		if _, err = Plan(root, c); err == nil {
			t.Error("accepted unsafe endpoint")
		}
	}
}
