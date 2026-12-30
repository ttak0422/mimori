package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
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

var interruptGrace = 10 * time.Second

// Let the harness acknowledge a normal interrupt. If a pipe write is
// blocked, the event loop cannot observe either the stop or a timeout.
// Watch the turn independently and force-close the transport at the limit.
func (r *run) watchInterrupt(transport context.Context, forceClose func()) func() bool {
	grace := interruptGrace
	return context.AfterFunc(r.ctx, func() {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-transport.Done():
		case <-r.force:
			forceClose()
		case <-timer.C:
			forceClose()
		}
	})
}

// The native collaboration mode and sandbox both persist on a warm thread.
// Ordinary turns need no overrides until the first turn leaving Plan mode.
func (s *session) codexMode(args fields) error {
	if !s.Plan && !s.codexPlan {
		return nil
	}
	model := s.Model
	if model == "" {
		// Use the CLI's configured model, never a one-off reroute.
		model = s.codexModel
	}
	if !validModel(model) {
		return errors.New("Codex did not report a model for the mode switch; choose one with /model")
	}
	// A null collaboration effort clears the CLI's configured effort.
	effort := args["effort"]
	if effort == nil && s.codexEffort != "" {
		effort = s.codexEffort
	}
	mode := "default"
	if s.Plan {
		mode = "plan"
		args["approvalPolicy"] = "never"
		args["sandboxPolicy"] = fields{"type": "readOnly", "networkAccess": false}
	} else {
		args["approvalPolicy"] = "on-request"
		args["sandboxPolicy"] = fields{
			"type": "workspaceWrite", "writableRoots": []string{}, "networkAccess": false,
			"excludeTmpdirEnvVar": false, "excludeSlashTmp": false,
		}
	}
	args["collaborationMode"] = fields{"mode": mode, "settings": fields{
		"model": model, "reasoning_effort": effort, "developer_instructions": nil,
	}}
	return nil
}

func (r *run) codex(prompt string) (status turn.Status, err error) {
	if r.ctx.Err() != nil {
		return turn.Interrupted, nil
	}
	c, err := r.codexServers.acquire(r.s.Cwd, r.s.cwdID)
	if err != nil {
		return turn.Failed, err
	}
	defer func() { c.release(r.idleTimeout(), status == turn.Completed || status == turn.Interrupted) }()
	defer r.watchInterrupt(c.ctx, c.abort)()
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	select {
	case <-r.ctx.Done():
		return turn.Interrupted, nil
	case <-c.ctx.Done():
		return turn.Disconnected, errors.New("Codex initialization failed")
	case <-deadline.C:
		return turn.Disconnected, errors.New("Codex initialization timed out")
	case <-c.ready:
	}
	var native, tid string
	specs, instructions := r.tools()
	reviewer := r.s.ReviewID != ""
	withModel := func(args fields) fields {
		if r.s.Model != "" {
			args["model"] = r.s.Model
		}
		return args
	}
	startTurn := func() error {
		// A warm thread skips thread/start and thread/resume entirely.
		args := withModel(fields{
			"threadId": native, "input": []fields{{"type": "text", "text": prompt}},
		})
		if data := r.turnData(); data != "" {
			args["input"] = append(args["input"].([]fields), fields{"type": "text", "text": data})
		}
		if r.s.Effort != "" {
			args["effort"] = r.s.Effort
		}
		if !reviewer && instructions != "" {
			fragments := fields{"mimori": fields{"kind": "application", "value": instructions}}
			if r.delivery != nil {
				fragments["mimori_report"] = fields{"kind": "untrusted", "name": "independent_review", "value": string(raw(r.deliveryReports()))}
			}
			args["additionalContext"] = fragments
		}
		if reviewer {
			args["approvalPolicy"] = "never"
			args["sandboxPolicy"] = fields{"type": "readOnly", "networkAccess": false}
		}
		if err := r.s.codexMode(args); err != nil {
			return err
		}
		r.s.codexPlan = r.s.Plan
		return c.request("turn", "turn/start", args)
	}
	var warm bool
	if r.s.Native != "" {
		warm, err = c.bind(r.s.ID, r.s.Native, false)
		if err != nil {
			return turn.Disconnected, err
		}
	}
	if r.ctx.Err() != nil {
		return turn.Interrupted, nil
	}
	if warm {
		native = r.s.Native
		err = startTurn()
	} else {
		method := "thread/start"
		args := fields{"cwd": r.s.Cwd, "sandbox": "workspace-write", "approvalPolicy": "on-request"}
		if r.s.Plan {
			args["sandbox"], args["approvalPolicy"] = "read-only", "never"
		}
		if r.forkFrom != "" {
			// Fork the provider history without attaching this client to
			// the parent or bringing its transcript into Mimori.
			method = "thread/fork"
			args["threadId"] = r.forkFrom
			args["excludeTurns"] = true
		} else if r.s.Native != "" {
			method = "thread/resume"
			args["threadId"] = r.s.Native
		} else if len(specs) > 0 {
			args["dynamicTools"] = specs
			if reviewer {
				// A read-only sandbox by itself still exposes the user's
				// MCP servers and native delegation tools. Require isolation
				// and verify that the harness actually applied it below.
				args["sandbox"], args["approvalPolicy"] = "read-only", "never"
				args["ephemeral"], args["isolatedDynamicTools"] = true, true
				args["environments"], args["selectedCapabilityRoots"] = []any{}, []string{}
				args["baseInstructions"] = "You are a read-only code reviewer."
				args["developerInstructions"] = instructions
			}
		}
		err = c.request("thread", method, withModel(args))
	}
	if err != nil {
		return turn.Disconnected, err
	}
	seen := map[string]bool{}
	patches := filePatches{}
	decline := func(id, reason string) error {
		r.write("\n[File change declined: " + reason + "]\n")
		return c.send(cx.Frame{ID: json.RawMessage(id), Result: raw(fields{"decision": "decline"})})
	}
	a := approvals{map[string]string{}, make(chan answer)}
	replies := make(toolReplies)
	toolReply := func(id string, result toolResponse) error {
		content := []fields{{"type": "inputText", "text": result.Text}}
		if len(result.Image) > 0 {
			content = append(content, fields{"type": "inputImage", "imageUrl": "data:image/png;base64," + base64.StdEncoding.EncodeToString(result.Image)})
		}
		return c.send(cx.Frame{ID: json.RawMessage(id), Result: raw(fields{"success": result.Success, "contentItems": content})})
	}
	var steers <-chan *steer
	stop := r.ctx.Done()
	stopping := false
	interrupt := func() error {
		return c.request("interrupt", "turn/interrupt", fields{"threadId": native, "turnId": tid})
	}
	// A notification can precede the turn/start reply. Defer processing it
	// until we know which turn owns it, including an early completion.
	var early []cx.Frame
	var earlyBytes int
	for {
		var f cx.Frame
		if tid != "" && len(early) > 0 {
			f, early = early[0], early[1:]
		} else {
			select {
			case <-c.ctx.Done():
				return turn.Disconnected, errors.New("Codex disconnected or interrupt timed out")
			case <-deadline.C:
				return turn.Disconnected, errors.New("Codex did not confirm the operation")
			case <-stop:
				stop = nil
				stopping = true
				if native == "" {
					return turn.Interrupted, nil
				}
				deadline.Stop()
				if tid != "" {
					if err := interrupt(); err != nil {
						return turn.Disconnected, err
					}
				}
				continue
			case p := <-steers:
				if !r.dispatchSteer(p) {
					continue
				}
				if err := c.request("steer:"+p.id, "turn/steer", fields{
					"threadId": native, "expectedTurnId": tid,
					"input": []fields{{"type": "text", "text": p.text}},
				}); err != nil {
					return turn.Disconnected, err
				}
				continue
			case result := <-replies:
				if err := toolReply(result.id, result.result); err != nil {
					return turn.Disconnected, err
				}
				continue
			case x := <-a.replies:
				if !a.live(x) {
					continue
				}
				if reviewer {
					err = toolReply(x.id, x.reviewAnswer(r.ctx.Err() == nil))
				} else {
					err = c.send(cx.Frame{ID: json.RawMessage(x.id), Result: raw(x.codexResult(r.ctx.Err() != nil))})
				}
				if err != nil {
					return turn.Disconnected, err
				}
				continue
			case f = <-c.frames:
			}
		}
		if tid == "" && f.Method != "" && f.Method != "thread/closed" {
			earlyBytes += len(f.Params)
			if len(early) >= 256 || earlyBytes > 4<<20 {
				return turn.Disconnected, errors.New("too many Codex events before turn confirmation")
			}
			early = append(early, f)
			continue
		}
		if f.Method == "" {
			var id string
			if json.Unmarshal(f.ID, &id) != nil {
				continue
			}
			if ticket, ok := strings.CutPrefix(id, "steer:"); ok {
				// A rejected correction does not fail the original task.
				var receipt struct{ TurnID string }
				if f.Error != nil {
					var problem struct{ Message string }
					json.Unmarshal(f.Error, &problem)
					r.acknowledgeSteer(ticket, fmt.Errorf("Codex rejected steer: %s", problem.Message))
				} else if json.Unmarshal(f.Result, &receipt) == nil && receipt.TurnID == tid {
					r.acknowledgeSteer(ticket, nil)
				}
				// An invalid receipt leaves delivery uncertain until completion.
				continue
			}
			var data struct {
				Thread                 struct{ ID, ForkedFromID string }
				Turn                   struct{ ID string }
				Model, ReasoningEffort string
				Cwd                    string
				IsolatedDynamicTools   bool
				ApprovalPolicy         json.RawMessage
				Sandbox                struct {
					Type          string
					NetworkAccess bool
				}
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
			case "thread":
				if reviewer {
					dir := session{Summary: Summary{Cwd: data.Cwd}, cwdID: r.s.cwdID}
					if !data.IsolatedDynamicTools || data.Sandbox.Type != "readOnly" || data.Sandbox.NetworkAccess ||
						string(data.ApprovalPolicy) != `"never"` || dir.checkDirectory() != nil {
						return turn.Failed, errors.New("Codex did not confirm isolated read-only review support")
					}
				}
				if source := data.Thread.ForkedFromID; r.forkFrom != "" && source != "" && source != r.forkFrom {
					return turn.Disconnected, errors.New("Codex forked a different thread")
				}
				native = data.Thread.ID
				if _, err = c.bind(r.s.ID, native, true); err != nil {
					return turn.Disconnected, err
				}
				registered := r.forkFrom == "" && slices.ContainsFunc(specs, func(t reviewTool) bool { return t.Name == outputTool.Name })
				if err = r.sessionID(native, registered); err == nil {
					r.s.codexModel, r.s.codexEffort = data.Model, data.ReasoningEffort
					r.observedModel(data.Model)
					if r.ctx.Err() != nil {
						return turn.Interrupted, nil
					}
					err = startTurn()
				}
			case "turn":
				tid = data.Turn.ID
				if tid == "" {
					return turn.Disconnected, errors.New("missing Codex turn ID")
				}
				if stopping {
					err = interrupt()
				} else {
					r.confirmReview()
					deadline.Stop()
					r.activity("Thinking")
					steers = r.enableSteering()
				}
			}
			if err != nil {
				return turn.Disconnected, err
			}
			continue
		}
		var e struct {
			ThreadID, TurnID, ItemID, Delta, ToModel string
			TokenUsage                               struct{ Total, Last struct{ TotalTokens int64 } }
			CallID, Namespace, Tool                  string
			Arguments                                json.RawMessage
			RequestID, Changes                       json.RawMessage
			Item                                     struct {
				collabItem
				Text, Command, Phase string
				Changes              json.RawMessage
			}
			Turn struct {
				ID, Status string
				Error      struct{ Message string }
			}
		}
		if err = json.Unmarshal(f.Params, &e); err != nil {
			return turn.Disconnected, err
		}
		if f.ID != nil {
			valid := !stopping && native != "" && e.ThreadID == native && tid != "" && e.TurnID == tid
			if _, duplicate := a.pending[string(f.ID)]; duplicate {
				return turn.Disconnected, errors.New("duplicate Codex request ID")
			}
			switch {
			case valid && f.Method == "item/tool/call" && e.CallID != "" && e.Namespace == "":
				var reply *toolResponse
				reply, err = replies.dispatch(r, string(f.ID), e.Tool, e.Arguments, &a)
				if err == nil && reply != nil {
					err = toolReply(string(f.ID), *reply)
				}
			case reviewer:
				err = c.send(cx.Frame{ID: f.ID, Error: raw(fields{"code": -32601, "message": "unavailable to the reviewer"})})
			case valid && r.s.Plan && (f.Method == "item/fileChange/requestApproval" || f.Method == "item/commandExecution/requestApproval"):
				err = c.send(cx.Frame{ID: f.ID, Result: raw(fields{"decision": "decline"})})
				r.write("\n[Approval declined in Plan mode]\n")
			case valid && f.Method == "item/fileChange/requestApproval":
				patch := patches[e.ItemID]
				id := string(f.ID)
				text := patch.approval(f.Params)
				if text == "" || patch.waiting(&a) {
					err = decline(id, "no unambiguous, complete patch available")
				} else {
					err = a.register(r, id, text, nil)
					patch.request, patch.local = id, a.pending[id]
					patches[e.ItemID] = patch
				}
			case valid && f.Method == "item/commandExecution/requestApproval":
				var params any
				json.Unmarshal(f.Params, &params)
				b, _ := json.MarshalIndent(params, "", "  ")
				err = a.register(r, string(f.ID), f.Method+"\n"+string(b), nil)
			case valid && f.Method == "item/tool/requestUserInput":
				qs, parseErr := codexQuestions(f.Params)
				if parseErr != nil {
					err = c.send(cx.Frame{ID: f.ID, Error: raw(fields{"code": -32602, "message": parseErr.Error()})})
				} else {
					err = a.register(r, string(f.ID), "Codex asks", qs)
				}
			default:
				err = c.send(cx.Frame{ID: f.ID, Error: raw(fields{"code": -32601, "message": "unsupported or stale request"})})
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
		if f.Method == "thread/closed" {
			return turn.Disconnected, errors.New("Codex thread closed")
		}
		if f.Method == "serverRequest/resolved" && (e.TurnID == "" || e.TurnID == tid) {
			a.expire(r, string(e.RequestID))
			continue
		}
		if f.Method != "turn/completed" && (tid == "" || e.TurnID != tid) {
			continue
		}
		if tid != "" && e.TurnID == tid {
			if e.Item.Type == "collabAgentToolCall" && (f.Method == "item/started" || f.Method == "item/completed") {
				r.observeChildren(c, e.Item.collabItem)
			}
			var stale string
			switch {
			case f.Method == "item/started" && e.Item.Type == "fileChange":
				stale = patches.update(r, &a, e.Item.ID, e.Item.Changes)
			case f.Method == "item/fileChange/patchUpdated":
				stale = patches.update(r, &a, e.ItemID, e.Changes)
			case f.Method == "item/completed" && e.Item.Type == "fileChange":
				stale = patches.update(r, &a, e.Item.ID, nil)
			}
			if stale != "" {
				if err := decline(stale, "the displayed patch changed or expired"); err != nil {
					return turn.Disconnected, err
				}
			}
		}
		switch f.Method {
		case "thread/tokenUsage/updated":
			r.usage(e.TokenUsage.Last.TotalTokens)
		case "model/rerouted":
			r.observedModel(e.ToModel)
		case "item/agentMessage/delta":
			seen[e.ItemID] = true
			r.activity("Writing")
			r.write(e.Delta)
		case "item/plan/delta":
			// Plan deltas may differ from the completed plan. Publish the
			// canonical text once rather than appending both versions.
			r.activity("Planning")
		case "item/started":
			r.activity(e.Item.Type)
			if e.Item.Command != "" {
				r.write("\n$ " + e.Item.Command + "\n")
			}
		case "item/completed":
			if (e.Item.Type == "agentMessage" || e.Item.Type == "plan") && e.Item.Phase != "commentary" && strings.TrimSpace(e.Item.Text) != "" {
				r.report = e.Item.Text
			}
			if e.Item.Type == "plan" {
				r.write("\n## Proposed plan\n\n" + e.Item.Text + "\n")
			} else if e.Item.Type == "agentMessage" {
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
