package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
		case <-timer.C:
			forceClose()
		}
	})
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
	startTurn := func() error {
		return c.request("turn", "turn/start", fields{"threadId": native, "input": []fields{{"type": "text", "text": prompt}}})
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
		if r.s.Native != "" {
			method = "thread/resume"
			args["threadId"] = r.s.Native
		}
		err = c.request("thread", method, args)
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
			case x := <-a.replies:
				if !a.live(x) {
					continue
				}
				if err := c.send(cx.Frame{ID: json.RawMessage(x.id), Result: raw(x.codexResult(r.ctx.Err() != nil))}); err != nil {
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
			var data struct {
				Thread, Turn struct{ ID string }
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
				native = data.Thread.ID
				if _, err = c.bind(r.s.ID, native, true); err != nil {
					return turn.Disconnected, err
				}
				if err = r.sessionID(native); err == nil {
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
			RequestID, Changes              json.RawMessage
			Item                            struct {
				ID, Type, Text, Command string
				Changes                 json.RawMessage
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
