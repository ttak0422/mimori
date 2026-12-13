package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	cx "github.com/ttak0422/mimori/v2/internal/codex"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

type fields = map[string]any

func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
func env(keys ...string) []string {
	out := []string{}
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// Provider request IDs are connection-local. UI actions only see fresh opaque IDs.
type answer struct {
	id, local string
	allow     bool
}
type approvals struct {
	pending map[string]string
	replies chan answer
}

func (a *approvals) register(r *run, id, text string) error {
	if _, ok := a.pending[id]; ok {
		return errors.New("duplicate provider request")
	}
	local, ch := r.ask(text)
	a.pending[id] = local
	go func() {
		select {
		case ok := <-ch:
			select {
			case a.replies <- answer{id, local, ok}:
			case <-r.ctx.Done():
			}
		case <-r.ctx.Done():
		}
	}()
	return nil
}
func (a *approvals) live(x answer) bool {
	id, ok := a.pending[x.id]
	if !ok || id != x.local {
		return false
	}
	delete(a.pending, x.id)
	return true
}

func (r *run) codex(prompt string) (turn.Status, error) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		return turn.Failed, errors.New("codex not found in PATH")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := cx.Start(ctx, cx.Config{Binary: bin, Dir: r.s.Cwd, Env: env("HOME", "PATH", "USER", "TMPDIR", "LANG", "CODEX_HOME", "TERM", "SHELL", "XDG_CONFIG_HOME", "SSL_CERT_FILE", "HTTPS_PROXY", "NO_PROXY")})
	if err != nil {
		return turn.Failed, err
	}
	defer p.Close()
	frames := make(chan cx.Frame)
	go func() {
		defer close(frames)
		for {
			f, e := p.Receive()
			if e != nil {
				return
			}
			select {
			case frames <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	send := func(id, method string, params fields) error {
		return p.Send(cx.Frame{ID: raw(id), Method: method, Params: raw(params)})
	}
	if err := send("init", "initialize", fields{"clientInfo": fields{"name": "mimori", "version": "2"}}); err != nil {
		return turn.Failed, err
	}
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	var native, tid string
	seen := map[string]bool{}
	a := approvals{map[string]string{}, make(chan answer)}
	stop := r.ctx.Done()
	stopping := false
	interrupt := func() error { return send("interrupt", "turn/interrupt", fields{"threadId": native, "turnId": tid}) }
	for {
		select {
		case <-deadline.C:
			return turn.Disconnected, errors.New("Codex did not confirm the operation")
		case <-stop:
			stop = nil
			stopping = true
			if native == "" {
				return turn.Interrupted, nil
			}
			deadline.Reset(10 * time.Second)
			if tid != "" {
				if err := interrupt(); err != nil {
					return turn.Disconnected, err
				}
			}
		case x := <-a.replies:
			if !a.live(x) {
				continue
			}
			decision := "decline"
			if x.allow && !stopping {
				decision = "accept"
			}
			if err := p.Send(cx.Frame{ID: json.RawMessage(x.id), Result: raw(fields{"decision": decision})}); err != nil {
				return turn.Disconnected, err
			}
		case f, ok := <-frames:
			if !ok {
				return turn.Disconnected, errors.New("Codex disconnected. Check codex login and model configuration.")
			}
			if f.Method == "" {
				var id string
				if json.Unmarshal(f.ID, &id) != nil {
					continue
				}
				var data struct {
					Thread, Turn struct{ ID string }
					Account      struct{ Type string }
				}
				if f.Error != nil {
					var problem struct{ Message string }
					json.Unmarshal(f.Error, &problem)
					if id == "interrupt" {
						r.write("\n" + problem.Message)
						continue
					}
					return turn.Failed, fmt.Errorf("Codex %s: %s", id, problem.Message)
				}
				if err := json.Unmarshal(f.Result, &data); err != nil {
					return turn.Disconnected, err
				}
				switch id {
				case "init":
					if err = p.Send(cx.Frame{Method: "initialized"}); err == nil {
						err = send("auth", "account/read", fields{"refreshToken": false})
					}
				case "auth":
					if data.Account.Type != "chatgpt" {
						return turn.Failed, errors.New("sign in with ChatGPT using codex login first")
					}
					method := "thread/start"
					args := fields{"cwd": r.s.Cwd, "sandbox": "workspace-write", "approvalPolicy": "on-request"}
					if r.s.Native != "" {
						method = "thread/resume"
						args["threadId"] = r.s.Native
					}
					err = send("thread", method, args)
				case "thread":
					native = data.Thread.ID
					if err = r.sessionID(native); err == nil {
						if r.ctx.Err() != nil {
							return turn.Interrupted, nil
						}
						err = send("turn", "turn/start", fields{"threadId": native, "input": []fields{{"type": "text", "text": prompt}}})
					}
				case "turn":
					tid = data.Turn.ID
					if tid == "" {
						return turn.Disconnected, errors.New("missing Codex turn ID")
					}
					if stopping {
						err = interrupt()
					} else {
						deadline.Stop()
						r.activity("Thinking")
					}
				}
				if err != nil {
					return turn.Disconnected, err
				}
				continue
			}
			var e struct {
				ThreadID, TurnID, ItemID, Delta string
				RequestID                       json.RawMessage
				Item                            struct{ ID, Type, Text, Command string }
				Turn                            struct {
					ID, Status string
					Error      struct{ Message string }
				}
			}
			if err = json.Unmarshal(f.Params, &e); err != nil {
				return turn.Disconnected, err
			}
			if f.ID != nil {
				if !stopping && native != "" && e.ThreadID == native && tid != "" && e.TurnID == tid && (f.Method == "item/commandExecution/requestApproval" || f.Method == "item/fileChange/requestApproval") {
					var params any
					json.Unmarshal(f.Params, &params)
					b, _ := json.MarshalIndent(params, "", "  ")
					err = a.register(r, string(f.ID), f.Method+"\n"+string(b))
				} else {
					err = p.Send(cx.Frame{ID: f.ID, Error: raw(fields{"code": -32601, "message": "unsupported or stale request"})})
					r.write("\n[Request not supported: " + f.Method + "]\n")
				}
				if err != nil {
					return turn.Disconnected, err
				}
				continue
			}
			if native == "" || e.ThreadID != native {
				continue
			}
			if f.Method == "serverRequest/resolved" {
				id := string(e.RequestID)
				r.expire(a.pending[id])
				delete(a.pending, id)
				continue
			}
			if e.TurnID != "" && e.TurnID != tid {
				continue
			}
			switch f.Method {
			case "item/agentMessage/delta":
				seen[e.ItemID] = true
				r.activity("Writing")
				r.write(e.Delta)
			case "item/started":
				r.activity(e.Item.Type)
				if e.Item.Command != "" {
					r.write("\n$ " + e.Item.Command + "\n")
				}
			case "item/completed":
				if e.Item.Type == "agentMessage" {
					if !seen[e.Item.ID] {
						r.write(e.Item.Text)
					}
					r.write("\n")
				}
			case "turn/completed":
				if tid == "" || e.Turn.ID != tid {
					continue
				}
				switch e.Turn.Status {
				case "interrupted":
					return turn.Interrupted, nil
				case "completed":
					return turn.Completed, nil
				default:
					return turn.Failed, errors.New("Codex: " + e.Turn.Error.Message)
				}
			}
		}
	}
}

var node, bridge string

func (r *run) claude(prompt string) (turn.Status, error) {
	model := os.Getenv("MIMORI_BEDROCK_MODEL")
	if node == "" || model == "" || os.Getenv("AWS_REGION") == "" {
		return turn.Failed, errors.New("business runtime needs MIMORI_BEDROCK_MODEL and AWS_REGION")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, node, bridge)
	cmd.Dir = r.s.Cwd
	cmd.Env = env("PATH", "HOME", "AWS_REGION", "AWS_PROFILE", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "AWS_EC2_METADATA_DISABLED", "AWS_MAX_ATTEMPTS", "AWS_ENDPOINT_URL_BEDROCK", "ANTHROPIC_BEDROCK_BASE_URL", "CLAUDE_CODE_MAX_RETRIES")
	cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+strings.TrimSuffix(r.file, "threads.json")+"claude")
	in, err := cmd.StdinPipe()
	if err != nil {
		return turn.Failed, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return turn.Failed, err
	}
	if err = cmd.Start(); err != nil {
		return turn.Failed, err
	}
	defer func() { in.Close(); cancel(); cmd.Wait() }()
	send := json.NewEncoder(in).Encode
	if err = send(fields{"model": model, "prompt": prompt, "resume": r.s.Native}); err != nil {
		return turn.Disconnected, err
	}
	type event struct{ Kind, ID, Text, Status string }
	events := make(chan event)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 4096), 16<<20)
		for sc.Scan() {
			var e event
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				return
			}
			select {
			case events <- e:
			case <-ctx.Done():
				return
			}
		}
	}()
	a := approvals{map[string]string{}, make(chan answer)}
	stop := r.ctx.Done()
	var timeout <-chan time.Time
	for {
		select {
		case <-timeout:
			return turn.Disconnected, errors.New("Claude interrupt timed out")
		case <-stop:
			stop = nil
			timeout = time.After(10 * time.Second)
			err = send(fields{"stop": true})
		case x := <-a.replies:
			if a.live(x) {
				err = send(fields{"id": x.id, "allow": x.allow && stop != nil})
			}
		case e, ok := <-events:
			if !ok {
				return turn.Disconnected, errors.New("Claude SDK disconnected")
			}
			switch e.Kind {
			case "session":
				err = r.sessionID(e.ID)
				r.activity("Thinking")
			case "activity":
				r.activity(e.Text)
				r.write("\n› " + e.Text + "\n")
			case "text":
				r.write(e.Text)
			case "approval":
				err = a.register(r, e.ID, e.Text)
			case "expired":
				r.expire(a.pending[e.ID])
				delete(a.pending, e.ID)
			case "end":
				if e.ID != "" {
					if err := r.sessionID(e.ID); err != nil {
						return turn.Disconnected, err
					}
				}
				if e.Status == "completed" {
					return turn.Completed, nil
				}
				if stop == nil {
					return turn.Interrupted, nil
				}
				return turn.Failed, errors.New(e.Text)
			}
		}
		if err != nil {
			return turn.Disconnected, err
		}
	}
}
