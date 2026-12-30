package runtime

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	cx "github.com/ttak0422/mimori/v2/internal/codex"
)

// A shared app-server may publish a child's completion before the parent's
// tool item identifies the recipients. Hold only bounded state, not bodies,
// requests for approval or arbitrary frames from another thread.
type observedChild struct {
	owner     *run
	nativeRun string
	ended     bool
}
type earlyChild struct {
	at    time.Time
	event nativeEvent
}
type collabItem struct {
	ID, Type, Tool, SenderThreadID string
	ReceiverThreadIDs              []string
	AgentsStates                   map[string]struct{ Status, Message string }
}

func nativeStatus(status string) string {
	switch strings.ToLower(status) {
	case "completed", "success", "succeeded":
		return "completed"
	case "interrupted", "shutdown", "cancelled", "canceled", "stopped":
		return "stopped"
	case "failed", "error", "errored":
		return "failed"
	case "waiting", "waitingforinput", "input":
		return "input"
	case "notfound", "unknown":
		return "unknown"
	default:
		return "running"
	}
}

func (s *codexServer) childFrame(id string, f cx.Frame) {
	if !validChildID(id) || f.ID != nil {
		return
	}
	var p struct {
		TurnID string
		Turn   struct{ ID, Status string }
		Item   struct{ Type, Phase, Text string }
	}
	switch f.Method {
	case "turn/started", "turn/completed", "thread/closed", "item/completed":
	default:
		return
	}
	if json.Unmarshal(f.Params, &p) != nil {
		return
	}
	e := nativeEvent{Native: id, Kind: "codex-agent", NativeRun: p.Turn.ID, State: "running"}
	if f.Method == "turn/completed" {
		e.State = nativeStatus(p.Turn.Status)
	}
	if f.Method == "thread/closed" {
		e.State = "unknown"
	}
	if f.Method == "item/completed" {
		if p.Item.Type != "agentMessage" || p.Item.Phase == "commentary" {
			return
		}
		e.NativeRun = p.TurnID
		e.Report = p.Item.Text
	}
	s.Lock()
	if s.active[id] != nil || s.loaded[id] != "" {
		s.Unlock()
		return
	}
	child := s.observed[id]
	if child == nil {
		if f.Method != "item/completed" && validChildID(e.NativeRun) {
			now := time.Now()
			if s.early == nil {
				s.early = map[string]earlyChild{}
			}
			for k, v := range s.early {
				if now.Sub(v.at) > 30*time.Second {
					delete(s.early, k)
				}
			}
			if prev, ok := s.early[id]; ok && prev.event.NativeRun == e.NativeRun && prev.event.State != "running" {
				s.Unlock()
				return
			}
			if len(s.early) < 128 {
				s.early[id] = earlyChild{at: now, event: e}
			}
		}
		s.Unlock()
		return
	}
	if child.ended || child.nativeRun != "" && e.NativeRun != "" && child.nativeRun != e.NativeRun {
		s.Unlock()
		return
	}
	if e.NativeRun != "" {
		child.nativeRun = e.NativeRun
	}
	child.ended = (Background{State: e.State}).ended()
	owner := child.owner
	s.Unlock()
	owner.nativeEvent(e, s.interruptChild(id, child))
}

func (s *codexServer) interruptChild(id string, child *observedChild) func() error {
	return func() error {
		s.Lock()
		if child.ended || child.nativeRun == "" || s.observed[id] != child || s.loaded[id] != "" || s.active[id] != nil || s.ctx.Err() != nil {
			s.Unlock()
			return errors.New("child turn changed")
		}
		tid := child.nativeRun
		s.Unlock()
		// The response is only a receipt. A terminal event confirms the stop.
		return s.proc.Send(cx.Frame{ID: raw(uid()), Method: "turn/interrupt", Params: raw(fields{"threadId": id, "turnId": tid})})
	}
}

func (r *run) observeChildren(c *codexClient, item collabItem) {
	if item.Type != "collabAgentToolCall" || !validChildID(item.ID) || item.SenderThreadID != "" && item.SenderThreadID != c.native {
		return
	}
	for _, id := range item.ReceiverThreadIDs {
		if !validChildID(id) || id == c.native {
			continue
		}
		c.Lock()
		if c.active[c.native] != c || c.loaded[id] != "" || c.active[id] != nil {
			c.Unlock()
			continue
		}
		if c.observed == nil {
			c.observed = map[string]*observedChild{}
		}
		child := c.observed[id]
		if child == nil {
			if item.Tool != "spawnAgent" && item.Tool != "spawn_agent" && item.Tool != "resumeAgent" || len(c.observed) >= 512 {
				c.Unlock()
				continue
			}
			child = &observedChild{owner: r}
			c.observed[id] = child
		} else if child.owner.s != r.s || child.ended {
			c.Unlock()
			continue
		}
		e := nativeEvent{Kind: "codex-agent", Native: id, Tool: item.ID, State: "running"}
		if status, ok := item.AgentsStates[id]; ok {
			e.State = nativeStatus(status.Status)
			e.Report = status.Message
		}
		if before, ok := c.early[id]; ok {
			delete(c.early, id)
			if time.Since(before.at) < 30*time.Second && before.at.UnixMilli() >= r.s.Started {
				child.nativeRun = before.event.NativeRun
				if e.State == "running" {
					e.State = before.event.State
				}
			}
		}
		e.NativeRun = child.nativeRun
		child.ended = (Background{State: e.State}).ended()
		owner := child.owner
		c.Unlock()
		owner.nativeEvent(e, c.interruptChild(id, child))
	}
}

func (s *codexServer) loseChildren() {
	s.Lock()
	children := s.observed
	s.observed = nil
	s.early = nil
	s.Unlock()
	for _, c := range children {
		if !c.ended {
			c.owner.loseJobs("codex-agent")
		}
	}
}
