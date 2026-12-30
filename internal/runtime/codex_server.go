package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"

	cx "github.com/ttak0422/mimori/v2/internal/codex"
)

// A daemon has a fixed account environment. Within it, share a server only
// across threads with the same launch directory and filesystem identity.
type codexPool struct {
	sync.Mutex
	servers map[*codexServer]bool
	closed  bool
}

type codexServer struct {
	observed map[string]*observedChild
	early    map[string]earlyChild
	*codexPool
	dir, cwdID string
	proc       *cx.Process
	ctx        context.Context
	cancel     context.CancelFunc
	ready      chan struct{}
	users      int
	retiring   bool
	idle       *time.Timer
	loaded     map[string]string // native ID -> local thread ID
	active     map[string]*codexClient
	requests   map[string]codexRequest
	decisions  map[string]codexDecision
}

type codexRequest struct {
	client *codexClient
	op     string
}

type codexDecision struct {
	client *codexClient
	turnID string
}

// A client belongs to exactly one turn. Its replies, approvals and interrupt
// deadline cannot outlive its registration on the shared connection.
type codexClient struct {
	*codexServer
	ctx     context.Context
	cancel  context.CancelFunc
	frames  chan cx.Frame
	native  string
	writing bool
}

func (p *codexPool) acquire(dir, cwdID string) (*codexClient, error) {
	p.Lock()
	defer p.Unlock()
	if p.closed {
		return nil, errors.New("daemon shutting down")
	}
	var s *codexServer
	for candidate := range p.servers {
		if !candidate.retiring && candidate.dir == dir && candidate.cwdID == cwdID {
			s = candidate
			break
		}
	}
	if s == nil {
		bin, err := exec.LookPath("codex")
		if err != nil {
			return nil, errors.New("codex not found in PATH")
		}
		ctx, cancel := context.WithCancel(context.Background())
		proc, err := cx.Start(ctx, cx.Config{
			Binary: bin, Dir: dir,
			Overrides: []string{"features.default_mode_request_user_input=true"},
			Env:       append(os.Environ(), "PWD="+dir),
		})
		if err != nil {
			cancel()
			return nil, err
		}
		s = &codexServer{codexPool: p, dir: dir, cwdID: cwdID, proc: proc, ctx: ctx, cancel: cancel,
			ready: make(chan struct{}), loaded: make(map[string]string),
			active: make(map[string]*codexClient), requests: make(map[string]codexRequest),
			decisions: make(map[string]codexDecision)}
		if p.servers == nil {
			p.servers = make(map[*codexServer]bool)
		}
		p.servers[s] = true
		go s.listen()
	}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.users++
	ctx, cancel := context.WithCancel(s.ctx)
	// Hand off frames in order before reading EOF. An immediate exit after
	// turn/completed must never turn a confirmed result into a disconnect.
	return &codexClient{codexServer: s, ctx: ctx, cancel: cancel, frames: make(chan cx.Frame)}, nil
}

func (p *codexPool) close() {
	p.Lock()
	p.closed = true
	var servers []*codexServer
	for s := range p.servers {
		s.removeLocked()
		servers = append(servers, s)
	}
	p.Unlock()
	for _, s := range servers {
		s.proc.Close()
	}
}

func (s *codexServer) removeLocked() {
	delete(s.servers, s)
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.cancel()
}

func (s *codexServer) listen() {
	defer s.loseChildren()
	defer func() {
		s.Lock()
		s.removeLocked()
		s.Unlock()
		s.proc.Close()
	}()
	if err := s.proc.Send(cx.Frame{ID: raw("init"), Method: "initialize", Params: raw(fields{
		"capabilities": fields{"experimentalApi": true},
		"clientInfo":   fields{"name": "mimori", "version": "2"},
	})}); err != nil {
		return
	}
	for {
		f, err := s.proc.Receive()
		if err != nil {
			return
		}
		if f.Method == "" && string(f.ID) == `"init"` {
			if f.Error != nil || s.proc.Send(cx.Frame{Method: "initialized"}) != nil {
				return
			}
			close(s.ready)
			break
		}
	}
	for {
		f, err := s.proc.Receive()
		if err != nil {
			return
		}
		var c *codexClient
		if f.Method == "" {
			s.Lock()
			req := s.requests[string(f.ID)]
			delete(s.requests, string(f.ID))
			s.Unlock()
			c = req.client
			f.ID = raw(req.op)
		} else {
			var target struct {
				ThreadID  string
				TurnID    string
				RequestID json.RawMessage
			}
			if json.Unmarshal(f.Params, &target) != nil && f.ID != nil {
				return
			}
			s.Lock()
			c = s.active[target.ThreadID]
			// Approval replies carry only a JSON-RPC ID. An overlapping ID,
			// even on another thread, makes it unsafe to answer either.
			if f.ID != nil {
				if _, pending := s.decisions[string(f.ID)]; pending {
					s.Unlock()
					return
				}
				if c != nil {
					s.decisions[string(f.ID)] = codexDecision{c, target.TurnID}
				}
			}
			if f.Method == "serverRequest/resolved" {
				prior := s.decisions[string(target.RequestID)]
				if prior.client == c && (target.TurnID == "" || target.TurnID == prior.turnID) {
					delete(s.decisions, string(target.RequestID))
				}
			}
			if f.Method == "thread/closed" {
				delete(s.loaded, target.ThreadID)
			}
			s.Unlock()
			if c == nil && f.ID == nil {
				s.childFrame(target.ThreadID, f)
			}
		}
		if c != nil {
			select {
			case c.frames <- f:
				continue
			case <-c.ctx.Done():
			}
		}
		if f.Method != "" && f.ID != nil {
			if s.proc.Send(cx.Frame{ID: f.ID, Error: raw(fields{"code": -32601, "message": "no active turn"})}) != nil {
				return
			}
		}
	}
}

// An existing native ID is warm only on the process that loaded it for this
// local thread. A fresh process must wait for thread/resume to confirm it.
func (c *codexClient) bind(local, native string, confirmed bool) (bool, error) {
	c.Lock()
	defer c.Unlock()
	if c.observed[native] != nil {
		return false, errors.New("cannot adopt a native child as an independent thread")
	}
	if native == "" {
		return false, errors.New("missing Codex thread ID")
	}
	if owner, ok := c.loaded[native]; ok {
		if owner != local || c.active[native] != nil {
			return false, errors.New("Codex thread already bound")
		}
	} else if !confirmed {
		return false, nil
	}
	c.native = native
	c.loaded[native] = local
	c.active[native] = c
	return true, nil
}

func (c *codexClient) request(op, method string, params fields) error {
	id := raw(uid())
	c.Lock()
	c.requests[string(id)] = codexRequest{c, op}
	c.Unlock()
	return c.send(cx.Frame{ID: id, Method: method, Params: raw(params)})
}

func (c *codexClient) send(f cx.Frame) error {
	c.Lock()
	if err := c.ctx.Err(); err != nil {
		c.Unlock()
		return err
	}
	if f.Method == "" {
		if c.decisions[string(f.ID)].client != c {
			c.Unlock()
			return nil // expired by the server before the user answered
		}
		delete(c.decisions, string(f.ID))
	}
	c.writing = true
	c.Unlock()
	err := c.proc.Send(f)
	c.Lock()
	c.writing = false
	c.Unlock()
	return err
}

// An unacknowledged interrupt retires this server once its other turns
// finish. A blocked pipe itself is unusable and must be broken immediately.
func (c *codexClient) abort() {
	c.Lock()
	defer c.Unlock()
	if c.ctx.Err() == nil {
		c.retiring = true
		c.cancel()
		if c.writing {
			c.removeLocked()
		}
	}
}

func (c *codexClient) release(idle time.Duration, healthy bool) {
	c.Lock()
	defer c.Unlock()
	c.cancel()
	if c.native != "" {
		delete(c.active, c.native)
	}
	for id, req := range c.requests {
		if req.client == c {
			delete(c.requests, id)
		}
	}
	for id, owner := range c.decisions {
		if owner.client == c {
			delete(c.decisions, id)
		}
	}
	s := c.codexServer
	s.users--
	s.retiring = s.retiring || !healthy
	if s.users != 0 || s.ctx.Err() != nil {
		return
	}
	if s.retiring {
		s.removeLocked()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(idle, func() {
		s.Lock()
		defer s.Unlock()
		if s.idle == timer {
			s.removeLocked()
		}
	})
	s.idle = timer
}
