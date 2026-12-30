package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

var node, bridge string

type claudeEvent struct {
	Job                                nativeEvent
	Tokens                             int64
	Run, Kind, ID, Text, Status, Model string
	Tool, Report                       string
	Arguments                          json.RawMessage
	Questions                          []Question
}

// A thread has at most one active run. The bridge owns one SDK query for
// that thread, but the wire run ID and all approvals change on every send.
type claudeProcess struct {
	write        sync.Mutex
	owners       map[string]*run
	model        string // Requested override. The CLI may resolve an alias differently.
	effort       string
	plan         bool
	continuation bool
	contract     string
	ctx          context.Context
	close        context.CancelFunc
	cmd          *exec.Cmd
	input        *json.Encoder
	events       chan claudeEvent
	done         chan struct{}

	// Protected by the manager lock. A closed lease releases any late
	// delivery that was already waiting when the previous run finished.
	lease chan struct{}
	idle  *time.Timer
}

// Called with the manager lock held. Leave the bridge attached until it
// exits so a replacement cannot open the same native session too early.
func (p *claudeProcess) retire() {
	if p.idle != nil {
		p.idle.Stop()
		p.idle = nil
	}
	p.close()
}

func (m *manager) closeClaude() {
	var processes []*claudeProcess
	m.Lock()
	for _, s := range m.threads {
		if p := s.claude; p != nil {
			p.retire()
			processes = append(processes, p)
		}
	}
	m.Unlock()
	for _, p := range processes {
		<-p.done
	}
}

func (p *claudeProcess) read(m *manager, s *session, out io.Reader) {
	defer func() {
		m.Lock()
		p.retire()
		m.Unlock()
		p.cmd.Wait()
		m.Lock()
		s.claude = nil
		for _, b := range s.background {
			if p.owners[b.Run] != nil && !b.ended() && strings.HasPrefix(b.Kind, "claude-") {
				b.State, b.Reason, b.stop = "unknown", "Claude closed before task completion", nil
				m.signal()
			}
		}
		m.Unlock()
		close(p.done)
	}()
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 4096), 16<<20)
	for sc.Scan() {
		var e claudeEvent
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			return
		}
		m.Lock()
		lease := p.lease
		owner := p.owners[e.Run]
		m.Unlock()
		if e.Kind == "background" {
			if owner != nil && strings.HasPrefix(e.Job.Kind, "claude-") {
				var stop func() error
				if e.Job.Native != "" {
					job, run := e.Job, e.Run
					stop = func() error {
						if p.ctx.Err() != nil {
							return errors.New("task connection closed")
						}
						message := fields{"run": run, "stopTask": job.Native}
						if job.NativeRun != "" {
							message["nativeRun"] = job.NativeRun
						}
						return p.send(message)
					}
				}
				owner.nativeEvent(e.Job, stop)
			}
			continue
		}
		if lease == nil {
			continue
		}
		select {
		case p.events <- e:
		case <-lease:
		case <-p.ctx.Done():
			return
		}
	}
}

func (p *claudeProcess) send(msg fields) error {
	p.write.Lock()
	defer p.write.Unlock()
	return p.input.Encode(msg)
}

func (r *run) acquireClaude() (*claudeProcess, fields, error) {
	r.Lock()
	previous := r.s.claude
	if r.forkFrom != "" && (previous != nil || r.s.Native != "") {
		r.Unlock()
		return nil, nil, errors.New("Claude fork requires a new session")
	}
	override, effort, plan := r.s.Model, r.s.Effort, r.s.Plan
	// Wait for the previous query to close before resuming the same native
	// session with a different model, reasoning effort or tool set.
	if previous != nil && (previous.model != override || previous.effort != effort || previous.plan != plan || previous.continuation != (r.delivery != nil) || previous.contract != r.contract) {
		previous.retire()
	}
	if previous != nil && previous.ctx.Err() == nil {
		previous.idle.Stop()
		previous.idle = nil
		previous.lease = make(chan struct{})
		// A live query need not emit another session initialization.
		r.s.Activity = "Thinking"
		r.Unlock()
		return previous, fields{}, nil
	}
	r.Unlock()
	if previous != nil {
		<-previous.done
	}

	if node == "" || bridge == "" {
		return nil, nil, errors.New("Claude support is unavailable in this build")
	}
	environment, cli, model, err := r.claudeEnvironment()
	if err != nil {
		return nil, nil, err
	}
	if r.driver() == "claude-code" {
		model = override
	}
	if err = r.ctx.Err(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, node, bridge)
	cmd.Dir, cmd.Env = r.s.Cwd, environment
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	// EOF lets the bridge close its SDK query and reap the CLI. Bound
	// shutdown even if the bridge ignores EOF.
	cmd.Cancel, cmd.WaitDelay = in.Close, time.Second
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		in.Close()
		return nil, nil, err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		return nil, nil, err
	}
	p := &claudeProcess{
		model:        override,
		effort:       effort,
		plan:         plan,
		continuation: r.delivery != nil, contract: r.contract,
		ctx: ctx, close: cancel, cmd: cmd, input: json.NewEncoder(in),
		events: make(chan claudeEvent), done: make(chan struct{}), lease: make(chan struct{}),
	}
	r.Lock()
	if r.closed {
		r.Unlock()
		cancel()
		cmd.Wait()
		return nil, nil, errors.New("Claude daemon closed")
	}
	r.s.claude = p
	r.Unlock()
	go p.read(r.manager, r.s, out)

	request := fields{"provider": r.driver(), "cli": cli, "resume": r.s.Native}
	if specs, instructions := r.tools(); instructions != "" {
		request["instructions"], request["reviewTools"] = instructions, specs
		request["reviewer"] = r.s.ReviewID != ""
	}
	if plan {
		request["plan"] = true
	}
	if r.forkFrom != "" {
		// Never pass the parent's ID as an ordinary resume request.
		request["forkFrom"] = r.forkFrom
	}
	if model != "" {
		request["model"] = model
	}
	if r.driver() == "claude-code" && effort != "" {
		request["effort"] = effort
	}
	return p, request, nil
}

func (r *run) releaseClaude(p *claudeProcess, status turn.Status) {
	m, s := r.manager, r.s
	m.Lock()
	close(p.lease)
	p.lease = nil
	if status == turn.Completed && r.driver() == "claude-code" && s.ReviewID == "" && r.ctx.Err() == nil &&
		s.Native != "" && p.ctx.Err() == nil && !m.closed {
		var timer *time.Timer
		timer = time.AfterFunc(m.idleTimeout(), func() {
			m.Lock()
			defer m.Unlock()
			if p.idle == timer {
				for _, b := range s.background {
					if strings.HasPrefix(b.Kind, "claude-") && !b.ended() && b.State != "unknown" {
						timer.Reset(m.idleTimeout())
						return
					}
				}
				p.retire()
			}
		})
		p.idle = timer
		m.Unlock()
		return
	}
	p.retire()
	m.Unlock()
	<-p.done
}

func (r *run) claude(prompt string) (status turn.Status, err error) {
	if r.ctx.Err() != nil {
		return turn.Interrupted, nil
	}
	p, request, err := r.acquireClaude()
	if err != nil {
		if r.ctx.Err() != nil {
			return turn.Interrupted, nil
		}
		return turn.Failed, err
	}
	defer func() { r.releaseClaude(p, status) }()
	r.Lock()
	if p.owners == nil {
		p.owners = map[string]*run{}
	}
	p.owners[r.key.Turn] = r
	r.Unlock()
	lease := p.lease
	defer r.watchInterrupt(p.ctx, func() {
		r.Lock()
		defer r.Unlock()
		if p.lease == lease {
			p.cmd.Process.Kill()
		}
	})()
	send := func(msg fields) error {
		if r.driver() == "claude-code" {
			msg["run"] = r.key.Turn
		}
		return p.send(msg)
	}
	request["prompt"] = prompt
	if data := r.turnData(); data != "" {
		request["turnData"] = data
	}
	if r.delivery != nil {
		request["reviewReport"] = string(raw(r.deliveryReports()))
	}
	if r.ctx.Err() != nil {
		return turn.Interrupted, nil
	}
	// Any write failure is ambiguous. A new bridge may be opened only by
	// the next explicit send, which will resume from the saved session ID.
	if err = send(request); err != nil {
		return turn.Disconnected, err
	}
	a := approvals{map[string]string{}, make(chan answer)}
	replies := make(toolReplies)
	toolReply := func(id string, res toolResponse) error { return send(fields{"id": id, "toolResult": res}) }
	reviewer := r.s.ReviewID != ""
	var steers <-chan *steer
	if r.driver() == "claude-code" {
		steers = r.enableSteering()
	}
	stop := r.ctx.Done()
	for {
		select {
		case <-p.ctx.Done():
			return turn.Disconnected, errors.New("Claude SDK disconnected")
		case <-stop:
			stop = nil
			err = send(fields{"stop": true})
		case p := <-steers:
			if r.dispatchSteer(p) {
				err = send(fields{"id": p.id, "steer": p.text})
			}
		case result := <-replies:
			err = toolReply(result.id, result.result)
		case x := <-a.replies:
			if a.live(x) {
				live := r.ctx.Err() == nil
				if reviewer {
					if err = toolReply(x.id, x.reviewAnswer(live)); err != nil {
						return turn.Disconnected, err
					}
					continue
				}
				reply := fields{"id": x.id, "allow": x.allow && live}
				if x.question && live {
					reply["answers"] = x.values
				}
				err = send(reply)
			}
		case e := <-p.events:
			if r.driver() == "claude-code" {
				if e.Run == "" {
					return turn.Disconnected, errors.New("missing Claude run ID")
				}
				if e.Run != r.key.Turn {
					continue
				}
			}
			switch e.Kind {
			case "tool":
				var reply *toolResponse
				reply, err = replies.dispatch(r, e.ID, e.Tool, e.Arguments, &a)
				if err == nil && reply != nil {
					err = toolReply(e.ID, *reply)
				}
			case "steered":
				r.acknowledgeSteer(e.ID, nil)
			case "steer_error":
				r.acknowledgeSteer(e.ID, errors.New("Claude rejected steer: "+e.Text))
			case "session":
				// An init event identifies the session even if the bridge
				// disconnects before processing the review report.
				err = r.sessionID(e.ID, false)
				r.activity("Thinking")
			case "model":
				r.observedModel(e.Model)
			case "activity":
				r.activity(e.Text)
				r.write("\n› " + e.Text + "\n")
			case "text":
				r.write(e.Text)
			case "approval":
				if reviewer {
					err = send(fields{"id": e.ID, "allow": false})
				} else {
					err = a.register(r, e.ID, e.Text, nil)
				}
			case "question":
				if reviewer {
					return turn.Disconnected, errors.New("unexpected reviewer permission request")
				}
				if len(e.Questions) == 0 {
					return turn.Disconnected, errors.New("missing Claude questions")
				}
				err = a.register(r, e.ID, e.Text, e.Questions)
			case "expired":
				a.expire(r, e.ID)
			case "usage":
				r.usage(e.Tokens)
			case "end":
				r.usage(e.Tokens)
				if e.ID != "" {
					if err := r.sessionID(e.ID, false); err != nil {
						return turn.Disconnected, err
					}
				}
				if e.Status == "completed" {
					r.report = e.Report
					r.confirmReview()
					if r.forkFrom != "" && r.s.Native == "" {
						return turn.Disconnected, errors.New("missing Claude fork session ID")
					}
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
