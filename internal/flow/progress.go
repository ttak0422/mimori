package flow

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/journal"
)

// Each effect has a stable ticket. The transition to dispatching is committed
// before a goroutine receives the request. No answer is inferred from a crash.
type effect struct {
	RunID, Name, Kind, Origin, Trust string
	Step                             Step
	Node                             Node
	Input                            json.RawMessage
	Expires                          int64
}

func (a effect) key() string { return a.RunID + "/" + a.Name }

type outcome struct {
	Effect                                                      effect
	State, Reason, Thread, Run, ResultRun, ExternalID, Question string
	Output                                                      json.RawMessage
	Touched                                                     int64
}
type capacity struct {
	definitions map[string]int
	occupied    map[string]string
	first       map[string]string
	order       map[string]int64
	all         int
}

func stepResource(s Step) string {
	if s.Resource != "" {
		return s.Resource
	}
	if s.Target != nil && s.Target.Thread != "" {
		return "thread/" + s.Target.Provider + "/" + s.Target.Thread
	}
	return ""
}
func (c *capacity) mayStart(r Run, d Definition, s Step) bool {
	label, key := stepResource(s), r.ID+"/"+s.Name
	if label != "" && (c.occupied[label] != "" || c.first[label] != "" && c.first[label] != key) {
		return false
	}
	return s.Kind == "child" || c.all < 16 && c.definitions[d.Name] < cmp.Or(d.Limit, 4)
}
func (c *capacity) claim(r Run, s Step) {
	if label := stepResource(s); label != "" {
		c.occupied[label] = r.ID + "/" + s.Name
	}
	if s.Kind != "child" {
		c.definitions[r.Definition]++
		c.all++
	}
}
func slots(tx *journal.Tx) (*capacity, error) {
	c := &capacity{definitions: map[string]int{}, occupied: map[string]string{}, first: map[string]string{}, order: map[string]int64{}}
	rows, err := tx.Active("run")
	if err != nil {
		return nil, err
	}
	for _, o := range rows {
		var r Run
		if err = journal.Decode(o.Body, &r); err != nil {
			return nil, err
		}
		v, e := loadDefinition(tx, r.Definition, r.Version)
		if e != nil {
			continue
		}
		for _, s := range v.Definition.Steps {
			n := r.Nodes[s.Name]
			if n == nil {
				return nil, errors.New("step not found")
			}
			switch n.State {
			case "dispatching", "agent", "child", "uncertain", "stopping":
				c.claim(r, s)
			case "ready":
				if label := stepResource(s); label != "" && r.Status == "running" && (c.first[label] == "" || n.Order < c.order[label]) {
					c.first[label], c.order[label] = r.ID+"/"+s.Name, n.Order
				}
			}
		}
	}
	return c, nil
}

func matches(r Run, c *Condition) bool {
	if c == nil {
		return true
	}
	b := r.Input
	if c.From != "input" {
		b = r.Nodes[c.From].Output
	}
	var value, match any
	if json.Unmarshal(b, &value) != nil || json.Unmarshal(c.Equals, &match) != nil {
		return false
	}
	if c.Path != "" {
		for _, k := range strings.Split(c.Path, ".") {
			m, ok := value.(map[string]any)
			if !ok {
				return false
			}
			if value, ok = m[k]; !ok {
				return false
			}
		}
	}
	return journal.Hash(value) == journal.Hash(match)
}

func stepData(r Run, d Definition, i int, n *Node) json.RawMessage {
	inputs := map[string]json.RawMessage{}
	for _, key := range dependencies(d, i) {
		inputs[key] = r.Nodes[key].Output
	}
	return encoded(struct {
		ID, Name, Version, Ticket string
		Attempt                   int
		Input                     json.RawMessage
		Dependencies, Values      map[string]json.RawMessage `json:",omitempty"`
	}{r.ID, d.Steps[i].Name, d.Version, n.Ticket, n.Attempt, r.Input, inputs, r.Values})
}
func completeNode(n *Node, r *Run, s Step, at int64, value json.RawMessage) {
	if len(value) == 0 {
		value = encoded(nil)
	}
	if err := checkOutput(s.Returns, value); err != nil {
		runError(n, r, "step returned invalid output", at)
		return
	}
	n.State, n.Ended, n.Output, n.Reason, n.Question = "completed", at, value, "", ""
}

func launchChild(tx *journal.Tx, r *Run, n *Node, s Step, data json.RawMessage) error {
	if len(s.Value) > 0 {
		data = s.Value
	}
	child, err := start(tx, Start{Definition: s.Definition, Version: s.Version, Key: n.Ticket, Subject: r.Subject, Input: data, Expires: min(r.Expires, n.Deadline)}, "child", r.ID, s.Name)
	if err != nil {
		return err
	}
	n.State, n.Child = "child", child.ID
	return nil
}
func childState(tx *journal.Tx, r *Run, n *Node, s Step, cancel bool) error {
	var child Run
	o, err := tx.Get("run", n.Child, &child)
	if err != nil || child.Parent != r.ID || child.Step != s.Name {
		return errors.New("child requires reconciliation")
	}
	if terminal(child.Status) {
		if cancel {
			n.State, n.Ended = "cancelled", tx.Now
		} else if child.Status == "completed" {
			completeNode(n, r, s, tx.Now, child.Output)
		} else {
			runError(n, r, "child "+child.Status, tx.Now)
		}
		return nil
	}
	if cancel && child.Status != "cancelling" {
		child.Status, child.Reason = "cancelling", "parent stopped"
		return saveRun(tx, o, child, tx.Now, "parent-stop")
	}
	n.Question = ""
	if child.Status == "paused" {
		n.Question = "child paused"
	}
	for _, x := range child.Nodes {
		if x.State == "approval" || x.Question != "" {
			n.Question = "child awaiting input"
			break
		}
	}
	return nil
}

// Advance does no remote I/O. The caller launches returned effects only after
// committing this transaction; a second process cannot concurrently own them.
func (w *Worker) advance(tx *journal.Tx, o journal.Object, r *Run, d version, c *capacity) ([]effect, error) {
	now := tx.Now
	var work []effect
	due := int64(0)
	before := journal.Hash(r)
	wake := func(at int64) { due = nextWake(due, at) }
	def := d.Definition
	ready := func(i int) bool {
		s := def.Steps[i]
		for _, k := range dependencies(def, i) {
			if n := r.Nodes[k]; n == nil || !terminal(n.State) {
				return false
			}
		}
		if s.Finally {
			for _, x := range def.Steps {
				if !x.Finally && !terminal(r.Nodes[x.Name].State) {
					return false
				}
			}
		}
		return true
	}
	for i, s := range def.Steps {
		n := r.Nodes[s.Name]
		if n == nil {
			return nil, errors.New("definition differs from the pinned version")
		}
		if terminal(n.State) {
			continue
		}
		if r.Expires <= now {
			r.Status = "cancelling"
			r.Reason = "retention expired"
		}
		key := r.ID + "/" + s.Name
		expired := n.Deadline > 0 && now >= n.Deadline
		stopping := r.Expires <= now || expired || (r.Status == "cancelling" || r.Status == "returning") && !s.Finally
		if stopping && n.State != "uncertain" {
			if r.Status == "returning" && (n.State == "pending" || n.State == "ready") {
				n.State, n.Ended = "skipped", now
				continue
			}
			if active := w.active[key]; active != nil {
				active.cancel()
				wake(now + 100)
				continue
			}
			switch n.State {
			case "child":
				if err := childState(tx, r, n, s, true); err != nil {
					return nil, err
				}
				if n.State == "child" {
					wake(now + 300)
					continue
				}
			case "agent", "stopping":
				n.State = "stopping"
				work = append(work, effect{RunID: r.ID, Name: s.Name, Step: s, Node: *n, Kind: "stop"})
				wake(now + 500)
				continue
			case "dispatching":
				// Recovery must still check whether an effect started.
				work = append(work, effect{RunID: r.ID, Name: s.Name, Step: s, Node: *n, Kind: "recover-stop"})
				wake(now + 500)
				continue
			case "approval", "decided":
				if expired {
					n.Decisions = append(n.Decisions, Decision{State: "expired", At: now})
				}
			}
			n.Ended, n.State = now, "cancelled"
			if expired && r.Status != "cancelling" && r.Status != "returning" {
				runError(n, r, "step deadline expired", now)
				n.Question = ""
			}
			continue
		}
		if n.Deadline > 0 && !expired {
			wake(n.Deadline)
		}
		if w.active[key] != nil {
			wake(now + 1000)
			continue
		}
		if r.Status == "paused" && n.State != "agent" && n.State != "dispatching" {
			continue
		}
		if n.State == "pending" {
			if !ready(i) {
				continue
			}
			if s.Kind == "skip" || !matches(*r, s.When) {
				n.State, n.Ended = "skipped", now
				continue
			}
			n.State, n.Order = "ready", now
		}
		if n.State == "ready" || n.State == "retry" {
			if n.Next > now {
				wake(n.Next)
				continue
			}
			if (s.Kind == "agent" || s.Kind == "code" || s.Kind == "child") && !c.mayStart(*r, def, s) {
				wake(now + 500)
				continue
			}
			if n.Started == 0 {
				n.Started = now
				n.Deadline = min(r.Expires, now+defaultTimeout(s))
			}
			n.Attempt++
			n.Ticket = journal.Hash([]any{r.ID, s.Name, n.Attempt})
			n.Reason = ""
			n.Next = 0
			switch s.Kind {
			case "value":
				completeNode(n, r, s, now, s.Value)
			case "return":
				completeNode(n, r, s, now, s.Value)
				if n.State == "completed" {
					r.Status, r.Output = "returning", n.Output
					wake(now)
				}
			case "sleep":
				n.State = "sleeping"
				n.Next = cmp.Or(s.Until, now+s.Delay)
			case "wait":
				n.State = "waiting"
			case "approval":
				n.State = "approval"
				n.Question = s.Prompt
			case "child":
				if err := launchChild(tx, r, n, s, stepData(*r, def, i, n)); err != nil {
					runError(n, r, "cannot start pinned child", now)
					break
				}
				c.claim(*r, s)
			case "code", "agent":
				data := stepData(*r, def, i, n)
				if len(data) > 1<<20 {
					runError(n, r, "step input too large", now)
					break
				}
				n.State, n.Payload = "dispatching", data
				c.claim(*r, s)
				work = append(work, effect{RunID: r.ID, Name: s.Name, Kind: s.Kind, Origin: r.Source, Trust: d.Trusted[s.Name], Step: s, Node: *n, Input: data, Expires: r.Expires})
				wake(now + 1000)
				continue
			}
		}
		switch n.State {
		case "sleeping":
			if now >= n.Next {
				completeNode(n, r, s, now, encoded(n.Next))
			} else {
				wake(n.Next)
			}
		case "waiting":
			val, err := takeSignal(tx, *r, s)
			if err != nil {
				return nil, err
			}
			if val != nil {
				completeNode(n, r, s, now, val)
			} else if s.Address != "" {
				wake(now + 1000)
			}
		case "decided":
			completeNode(n, r, s, now, n.Output)
		case "child":
			if err := childState(tx, r, n, s, false); err != nil {
				return nil, err
			}
			if n.State == "child" {
				wake(now + 500)
			}
		case "agent":
			if n.Next > now {
				wake(n.Next)
				continue
			}
			work = append(work, effect{RunID: r.ID, Name: s.Name, Step: s, Node: *n, Kind: "poll", Expires: r.Expires})
			wake(now + 1000)
		case "dispatching":
			work = append(work, effect{RunID: r.ID, Name: s.Name, Step: s, Node: *n, Kind: "recover", Origin: r.Source, Input: n.Payload, Trust: d.Trusted[s.Name+"/reconcile"], Expires: r.Expires})
			wake(now + 1000)
		}
		if !terminal(n.State) && n.Deadline > now {
			wake(n.Deadline)
		}
	}
	complete := true
	for _, n := range r.Nodes {
		if !terminal(n.State) {
			complete = false
			break
		}
	}
	if complete {
		switch r.Status {
		case "cancelling":
			r.Status = "cancelled"
		default:
			if r.Output == nil {
				key := cmp.Or(def.Result, def.Steps[len(def.Steps)-1].Name)
				r.Output = r.Nodes[key].Output
				if r.Output == nil {
					r.Output = encoded(nil)
				}
			}
			if err := checkOutput(def.Returns, r.Output); err != nil {
				r.Status, r.Reason = "failed", "invalid final output"
			} else {
				r.Status, r.Reason = "completed", ""
			}
		}
	}
	if before != journal.Hash(r) {
		if !complete && r.Status != "paused" {
			wake(now)
		}
		return work, saveRun(tx, o, *r, due, "progress")
	}
	if o.Due != due {
		return work, saveRun(tx, o, *r, due, "")
	}
	return work, nil
}

func (e *Engine) commitResult(result outcome, tx *journal.Tx) error {
	a := result.Effect
	var r Run
	o, err := tx.Get("run", a.RunID, &r)
	if err != nil {
		return err
	}
	n := r.Nodes[a.Name]
	if n == nil || n.Ticket != a.Node.Ticket || terminal(n.State) {
		return journal.Conflict
	}
	now := tx.Now
	s := a.Step
	if result.State != "lookup" {
		n.Payload = nil
	}
	act := "step." + result.State
	switch result.State {
	case "completed":
		completeNode(n, &r, s, now, result.Output)
		n.ResultRun, n.ExternalID = result.ResultRun, result.ExternalID
	case "agent":
		n.Thread, n.Run, n.State = result.Thread, result.Run, "agent"
		n.QuietAt = now + s.Quiet
	case "poll", "reminded":
		n.Next = now + 1000
		if n.Question == result.Question {
			act = ""
		}
		n.Question = result.Question
		if result.State == "reminded" {
			n.Reminders++
			n.QuietAt = now + s.Quiet
			act = "reminded"
		}
		if result.Touched > 0 && s.Quiet > 0 {
			n.QuietAt = max(n.QuietAt, result.Touched+s.Quiet)
		}
	case "lookup":
		n.State, n.Reason = "dispatching", result.Reason
	case "busy":
		n.State, n.Next, n.Reason = "retry", now+1000, result.Reason
		n.Attempt--
	case "failed":
		if s.Kind == "code" && n.Attempt > 0 && n.Attempt <= len(s.Retry) && now+s.Retry[n.Attempt-1] < n.Deadline {
			n.State, n.Next, n.Reason = "retry", now+s.Retry[n.Attempt-1], result.Reason
		} else {
			runError(n, &r, result.Reason, now)
		}
	case "uncertain":
		n.State, n.Reason = "uncertain", result.Reason
		r.Status, r.Reason = "paused", result.Reason
	case "cancelled":
		n.State, n.Ended, n.Question = "cancelled", now, ""
		if r.Status != "cancelling" && r.Status != "returning" {
			runError(n, &r, "deadline expired", now)
		}
	case "stopping":
		n.State, n.Reason = "stopping", result.Reason
		if result.Thread != "" {
			n.Thread, n.Run = result.Thread, result.Run
		}
	default:
		return fmt.Errorf("unrecognized effect result %q", result.State)
	}
	if r.Status == "cancelling" && n.State == "blocked" {
		n.State = "cancelled"
	}
	return saveRun(tx, o, r, now, act)
}
