package connector

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/job"
	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/output"
)

const protocol = "2025-11-25"
const maxPacket = 512 << 10

var errWire = errors.New("invalid, oversized or interrupted MCP exchange")
var errRejected = errors.New("MCP server rejected the request")

type Tool struct {
	Name, Description string
	InputSchema       json.RawMessage `json:"inputSchema"`
}
type Result struct {
	Tools      []Tool          `json:",omitempty"`
	Text       []string        `json:",omitempty"`
	Structured json.RawMessage `json:",omitempty"`
	IsError    bool            `json:",omitempty"`
}
type message struct {
	Version       string          `json:"jsonrpc"`
	ID            json.RawMessage `json:"id,omitempty"`
	Result, Error json.RawMessage
	Method        string
}

func response(data []byte, id int) (json.RawMessage, error) {
	var m message
	if len(data) > maxPacket || !utf8.Valid(data) || json.Unmarshal(data, &m) != nil || m.Version != "2.0" {
		return nil, errWire
	}
	if len(m.ID) == 0 && strings.HasPrefix(m.Method, "notifications/") {
		return nil, nil
	}
	if m.Method != "" || string(m.ID) != fmt.Sprint(id) {
		return nil, errWire
	}
	if len(m.Error) != 0 {
		return nil, errRejected
	}
	if len(m.Result) == 0 || m.Result[0] != '{' {
		return nil, errWire
	}
	return m.Result, nil
}

type channel func(int, string, any) (json.RawMessage, error)

func payload(id int, method string, params any) []byte {
	data := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if id != 0 {
		data["id"] = id
	}
	v, _ := json.Marshal(data)
	return v
}
func stdio(in io.Reader, out io.Writer) channel {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 8192), maxPacket)
	return func(id int, method string, params any) (json.RawMessage, error) {
		data := payload(id, method, params)
		if _, err := out.Write(append(data, '\n')); err != nil {
			return nil, errWire
		}
		if id == 0 {
			return nil, nil
		}
		for n := 0; n < 128 && scanner.Scan(); n++ {
			v, err := response(scanner.Bytes(), id)
			if err != nil || v != nil {
				return v, err
			}
		}
		return nil, errWire
	}
}

type stream struct {
	ctx                        context.Context
	client                     *http.Client
	endpoint, session, version string
	headers                    http.Header
}

func (s *stream) do(ctx context.Context, method string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errWire
	}
	req.Header = s.headers.Clone()
	req.Header.Set("Accept", "application/json, text/event-stream")
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.session != "" {
		req.Header.Set("MCP-Session-Id", s.session)
	}
	if s.version != "" {
		req.Header.Set("MCP-Protocol-Version", s.version)
	}
	v, err := s.client.Do(req)
	if err != nil {
		return nil, errWire
	}
	return v, nil
}
func (s *stream) close() {
	defer s.client.CloseIdleConnections()
	if s.session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 1500*time.Millisecond)
	defer cancel()
	if r, err := s.do(ctx, "DELETE", nil); err == nil {
		r.Body.Close()
	}
}
func (s *stream) request(id int, method string, params any) (json.RawMessage, error) {
	v, err := s.do(s.ctx, "POST", payload(id, method, params))
	if err != nil {
		return nil, err
	}
	defer v.Body.Close()
	if id == 0 && v.StatusCode == 202 {
		return nil, nil
	}
	if id == 0 || v.StatusCode != 200 {
		return nil, errRejected
	}
	if sid := v.Header.Get("MCP-Session-Id"); sid != "" {
		if len(sid) > 512 || strings.IndexFunc(sid, func(r rune) bool { return r < 33 || r > 126 }) >= 0 || method != "initialize" && sid != s.session {
			return nil, errWire
		}
		s.session = sid
	}
	media, _, err := mime.ParseMediaType(v.Header.Get("Content-Type"))
	if err != nil {
		return nil, errWire
	}
	switch media {
	case "application/json":
		data, err := io.ReadAll(io.LimitReader(v.Body, maxPacket+1))
		if err != nil {
			return nil, errWire
		}
		raw, err := response(data, id)
		if raw == nil && err == nil {
			return nil, errWire
		}
		return raw, err
	case "text/event-stream":
		scanner := bufio.NewScanner(io.LimitReader(v.Body, 2*maxPacket))
		scanner.Buffer(make([]byte, 4096), maxPacket)
		var data bytes.Buffer
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data:") {
				data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
				data.WriteByte('\n')
				if data.Len() > maxPacket {
					return nil, errWire
				}
			} else if line == "" && data.Len() > 0 {
				raw, err := response(data.Bytes(), id)
				if raw != nil || err != nil {
					return raw, err
				}
				data.Reset()
			}
		}
	}
	return nil, errWire
}

func (c Client) run(rpc channel, version *string, tool string, args json.RawMessage) (Result, error) {
	var res Result
	v, err := rpc(1, "initialize", map[string]any{"protocolVersion": protocol, "clientInfo": map[string]string{"name": "mimori", "version": "2"}, "capabilities": struct{}{}})
	if err != nil {
		return res, err
	}
	var first struct {
		ProtocolVersion string
		Capabilities    struct{ Tools *struct{} }
	}
	if json.Unmarshal(v, &first) != nil || first.Capabilities.Tools == nil || !slices.Contains([]string{protocol, "2025-06-18", "2025-03-26", "2024-11-05"}, first.ProtocolVersion) {
		return res, errors.New("MCP version or tools capability unavailable")
	}
	*version = first.ProtocolVersion
	if _, err = rpc(0, "notifications/initialized", struct{}{}); err != nil {
		return res, err
	}
	cursor := ""
	seen := map[string]bool{}
	for n := 0; n < 16; n++ {
		params := map[string]string{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		v, err = rpc(2+n, "tools/list", params)
		if err != nil {
			return res, err
		}
		var page struct {
			Tools      []Tool
			NextCursor string
		}
		if json.Unmarshal(v, &page) != nil || page.Tools == nil {
			return res, errWire
		}
		for _, t := range page.Tools {
			if !slices.Contains(c.record.Allow, t.Name) {
				continue
			}
			if seen[t.Name] || len(t.Description) > 8192 || len(t.InputSchema) > 32768 {
				return Result{}, errWire
			}
			seen[t.Name] = true
			res.Tools = append(res.Tools, t)
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == cursor || len(page.NextCursor) > 2048 || n == 15 {
			return Result{}, errWire
		}
		cursor = page.NextCursor
	}
	if tool == "" {
		return res, nil
	}
	for _, t := range res.Tools {
		if t.Name != tool {
			continue
		}
		schema, err := output.Compile(t.InputSchema)
		if err != nil || output.Validate(schema, args) != nil {
			return Result{}, errors.New("arguments do not match the approved MCP tool schema")
		}
		if _, err = Open(c.root, c.scope, c.record.Trust); err != nil {
			return Result{}, err
		}
		if c.before == nil {
			return Result{}, errors.New("explicit call confirmation required")
		}
		if err = c.before(); err != nil {
			return Result{}, err
		}
		v, err = rpc(32, "tools/call", map[string]any{"name": tool, "arguments": args})
		if err != nil {
			return Result{}, err
		}
		var out struct {
			Content           []struct{ Type, Text string }
			IsError           bool
			StructuredContent json.RawMessage
		}
		if json.Unmarshal(v, &out) != nil || out.Content == nil && len(out.StructuredContent) == 0 {
			return Result{}, errWire
		}
		result := Result{IsError: out.IsError, Structured: out.StructuredContent}
		for _, b := range out.Content {
			if b.Type == "text" {
				result.Text = append(result.Text, b.Text)
			} else {
				result.Text = append(result.Text, "[non-text MCP content omitted]")
			}
		}
		return result, nil
	}
	return Result{}, ErrDisabled
}

// CallOnce marks the approved request immediately before delivery. If the
// connection fails after that point, a retry cannot repeat a side effect.
func (c Client) CallOnce(ctx context.Context, key, tool string, args json.RawMessage, live func() error) (Result, error) {
	if strings.TrimSpace(key) == "" || len(key) > 256 || tool == "" {
		return Result{}, ErrDisabled
	}
	c.before = func() error {
		if live != nil {
			if err := live(); err != nil {
				return err
			}
		}
		db, err := journal.Open(c.root, "mcp-calls.db", true)
		if err != nil {
			return err
		}
		defer db.Close()
		return db.Update(ctx, time.Now().UnixMilli(), func(tx *journal.Tx) error {
			_, seen, err := tx.Reserve("mcp/"+journal.Hash(c.scope), key, []any{c.record.Trust, tool, args}, "call", journal.ID())
			if err != nil {
				return err
			}
			if seen {
				return errors.New("MCP request already dispatched or unconfirmed. Check the destination before a new call")
			}
			return nil
		})
	}
	return c.invoke(ctx, tool, args)
}
func (c Client) Tools(ctx context.Context) (Result, error) { return c.invoke(ctx, "", nil) }
func (c Client) invoke(ctx context.Context, tool string, args json.RawMessage) (Result, error) {
	var res Result
	x := c.record
	if x.Trust == "" {
		return res, ErrDisabled
	}
	if _, err := Open(c.root, c.scope, x.Trust); err != nil {
		return res, err
	}
	if tool != "" {
		args = bytes.TrimSpace(args)
		if !slices.Contains(x.Allow, tool) || len(args) == 0 || len(args) > 32768 || args[0] != '{' || !json.Valid(args) {
			return res, ErrDisabled
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(x.Timeout)*time.Second)
	defer cancel()
	var secrets []string
	variable := func(name string) (string, error) {
		v, ok := os.LookupEnv(name)
		if !ok || v == "" || len(v) > 16384 || strings.ContainsAny(v, "\r\n\x00") {
			return "", errors.New("MCP environment value missing or invalid")
		}
		secrets = append(secrets, v)
		if _, token, ok := strings.Cut(v, " "); ok && len(token) > 5 {
			secrets = append(secrets, token)
		}
		return v, nil
	}
	var err error
	if len(x.Command) > 0 {
		var env []string
		for _, name := range x.Environment {
			value, e := variable(name)
			if e != nil {
				return res, e
			}
			env = append(env, name+"="+value)
		}
		err = job.Interact(ctx, x.Directory, x.Command, env, x.Program, func(in io.Reader, out io.Writer) error {
			var version string
			var e error
			res, e = c.run(stdio(in, out), &version, tool, args)
			return e
		})
	} else {
		s := stream{ctx: ctx, endpoint: x.URL, headers: http.Header{}, client: &http.Client{Transport: &http.Transport{DisableCompression: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
		defer s.close()
		for key, name := range x.Headers {
			value, e := variable(name)
			if e != nil {
				return res, e
			}
			s.headers.Set(key, value)
		}
		res, err = c.run(s.request, &s.version, tool, args)
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if err != nil {
		return Result{}, err
	}
	data, err := json.Marshal(res)
	if err != nil || len(data) > 128<<10 {
		return Result{}, errWire
	}
	for _, v := range secrets {
		encoded, _ := json.Marshal(v)
		if bytes.Contains(data, []byte(v)) || bytes.Contains(data, encoded[1:len(encoded)-1]) {
			return Result{}, errors.New("MCP response contains a protected environment value")
		}
	}
	return res, nil
}
