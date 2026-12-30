package flow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/output"
)

func checkOutput(schema, data json.RawMessage) error {
	if err := validateValue(data, 65536); err != nil {
		return err
	}
	if len(schema) == 0 {
		return nil
	}
	rule, err := output.Compile(schema)
	if err != nil {
		return err
	}
	return output.Validate(rule, data)
}
func saveRun(tx *journal.Tx, o journal.Object, r Run, due int64, action string) error {
	r.Updated = tx.Now
	if terminal(r.Status) {
		due = 0
	}
	o.Kind, o.ID, o.Status, o.Due, o.Expires = "run", r.ID, r.Status, due, r.Expires
	if r.Expires <= tx.Now {
		o.Expires = 0
		r.Input, r.Output, r.Values = nil, nil, nil
		for _, n := range r.Nodes {
			n.Output, n.Payload, n.Decisions, n.Question = nil, nil, nil, ""
		}
		if terminal(r.Status) {
			o.Status, r.Status = "expired", "expired"
		}
	}
	return tx.Save(o, r, action)
}
func (e *Engine) Start(ctx context.Context, q Start) (Run, error) {
	var r Run
	if err := e.policy(false); err != nil {
		return r, err
	}
	err := e.write(ctx, func(tx *journal.Tx) error {
		var err error
		r, err = start(tx, q, "manual", "", "")
		return err
	})
	return r, err
}
func start(tx *journal.Tx, q Start, source, parent, step string) (Run, error) {
	var r Run
	key := q.Key
	q.Key = ""
	id, replay, err := tx.Reserve("start:"+source, key, []any{q, parent, step}, "run", journal.ID())
	if err != nil {
		return r, err
	}
	if replay {
		_, err = tx.Get("run", id, &r)
		if err == nil && r.Expires <= tx.Now {
			return Run{}, errors.New("run expired")
		}
		return r, err
	}
	if len(q.Subject) > 1024 || len(q.Tags) > 32 || slices.ContainsFunc(q.Tags, func(t string) bool { return !name.MatchString(t) }) {
		return r, errors.New("invalid subject or tags")
	}
	if source != "child" {
		var latest string
		head, er := tx.Get("definition", q.Definition, &latest)
		if er != nil || head.Status != "enabled" {
			return r, errors.New("workflow not enabled")
		}
		if q.Version == "" {
			q.Version = latest
		}
	}
	v, err := loadDefinition(tx, q.Definition, q.Version)
	if err != nil {
		return r, fmt.Errorf("workflow version unavailable: %w", err)
	}
	return initRun(tx, id, q, source, parent, step, v.Definition)
}
func initRun(tx *journal.Tx, id string, q Start, source, parent, step string, d Definition) (Run, error) {
	var r Run
	if len(q.Input) == 0 {
		q.Input = encoded(nil)
	}
	if err := checkOutput(d.Input, q.Input); err != nil {
		return r, err
	}
	if q.Expires == 0 {
		q.Expires = tx.Now + Day
	}
	if q.Expires <= tx.Now || q.Expires > tx.Now+MaxRetention {
		return r, errors.New("workflow inputs and outputs require an expiry in the next 30 days")
	}
	r = Run{ID: id, Definition: d.Name, Version: d.Version, Status: "running", Source: source, Parent: parent, Step: step,
		Created: tx.Now, Updated: tx.Now, Expires: q.Expires, Subject: q.Subject, Tags: append(slices.Clone(d.Tags), q.Tags...), Input: q.Input, Nodes: map[string]*Node{}}
	for _, s := range d.Steps {
		r.Nodes[s.Name] = &Node{State: "pending"}
	}
	return r, saveRun(tx, journal.Object{}, r, tx.Now, "started")
}

func (e *Engine) List(ctx context.Context, kind string, q Query) ([]Summary, error) {
	switch kind {
	case "definition", "run", "schedule", "watch", "goal", "link", "source", "machine", "transfer", "remote", "operation":
	default:
		return nil, errors.New("unsupported collection")
	}
	if q.Limit == 0 {
		q.Limit = 100
	}
	if q.Limit < 0 || q.Limit > 500 {
		return nil, errors.New("limit must be 1–500")
	}
	if q.Kind != "" && !slices.Contains([]string{"approval", "agent", "child"}, q.Kind) {
		return nil, errors.New("expected approval, agent or child questions")
	}
	tx := e.read(ctx)
	out := []Summary{}
	pageSize := min(q.Limit, 64)
	for len(out) < q.Limit {
		rows, err := tx.Page(kind, q.Before, pageSize)
		if err != nil {
			return nil, err
		}
		for _, o := range rows {
			if len(out) >= q.Limit {
				break
			}
			if q.ID != "" && o.ID != q.ID || q.Status != "" && q.Status != o.Status || o.Expires != 0 && o.Expires <= e.Now() {
				continue
			}
			s := describe(o)
			switch kind {
			case "definition":
				s.Definition = o.ID
				if err = journal.Decode(o.Body, &s.Version); err != nil {
					return nil, err
				}
			case "run":
				var r Run
				if err = journal.Decode(o.Body, &r); err != nil {
					return nil, err
				}
				s = r.summary(o)
				if q.Kind != "" {
					s.Questions = slices.DeleteFunc(s.Questions, func(step string) bool { return r.Nodes[step].State != q.Kind })
				}
				if (q.OnlyQuestions || q.Kind != "") && len(s.Questions) == 0 {
					continue
				}
				slices.Sort(s.Questions)
				slices.Sort(s.Active)
				if q.Name != "" && r.Definition != q.Name || q.Tag != "" && !slices.Contains(r.Tags, q.Tag) || q.Subject != "" && r.Subject != q.Subject || q.Step != "" && !slices.Contains(s.Active, q.Step) || q.Question != "" && !slices.Contains(s.Questions, q.Question) {
					continue
				}
				if q.Key != "" && r.Values[q.Key] == nil {
					continue
				}
				if q.Search != "" && !strings.Contains(strings.ToLower(strings.Join([]string{r.Subject, r.Definition, string(encoded(r.Values)), strings.Join(r.Tags, " ")}, " ")), strings.ToLower(q.Search)) {
					continue
				}
			}
			out = append(out, s)
		}
		if len(rows) < pageSize {
			break
		}
		q.Before = rows[len(rows)-1].ID
	}
	return out, nil
}

func (e *Engine) Signal(ctx context.Context, c Control) (string, error) {
	if c.Definition != "" && (c.Address == "" || !name.MatchString(c.Definition)) || (c.Address == "") == (c.ID == "" && c.Step == "") || c.Address != "" && !name.MatchString(c.Address) || c.Address == "" && (!name.MatchString(c.Step) || !name.MatchString(c.ID)) || validateValue(c.Value, 65536) != nil {
		return "", errors.New("expected a value and exactly one signal destination (run + step, or address)")
	}
	var id string
	err := e.write(ctx, func(tx *journal.Tx) error {
		var replay bool
		var err error
		id, replay, err = tx.Reserve("signal", c.Key, c, "signal", journal.ID())
		if err != nil || replay {
			return err
		}
		if c.Expires == 0 {
			c.Expires = tx.Now + Day
		}
		if c.Expires <= tx.Now || c.Expires > tx.Now+MaxRetention {
			return errors.New("invalid signal expiry")
		}
		if c.ID != "" {
			var r Run
			o, err := tx.Get("run", c.ID, &r)
			if err != nil || terminal(r.Status) || r.Expires <= tx.Now || r.Nodes[c.Step] == nil || terminal(r.Nodes[c.Step].State) {
				return errors.New("signal destination unavailable")
			}
			v, err := loadDefinition(tx, r.Definition, r.Version)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(v.Definition.Steps, func(s Step) bool {
				return s.Name == c.Step && s.Kind == "wait" && checkOutput(s.Returns, c.Value) == nil
			}) {
				return errors.New("target step cannot receive this value")
			}
			c.Expires = min(c.Expires, r.Expires)
			if r.Status == "running" {
				if err := saveRun(tx, o, r, tx.Now, "signal"); err != nil {
					return err
				}
			}
		}
		return tx.Save(journal.Object{Kind: "signal", ID: id, Status: "available", Expires: c.Expires},
			Signal{ID: c.ID, Step: c.Step, Address: c.Address, Definition: c.Definition, At: tx.Now, Expires: c.Expires, Value: c.Value}, "received")
	})
	return id, err
}

func takeSignal(tx *journal.Tx, r Run, s Step) (json.RawMessage, error) {
	rows, err := tx.List("signal")
	if err != nil {
		return nil, err
	}
	for _, o := range rows {
		if o.Status != "available" || o.Expires <= tx.Now {
			continue
		}
		var event Signal
		if err := journal.Decode(o.Body, &event); err != nil {
			return nil, err
		}
		if !(event.ID == r.ID && event.Step == s.Name || s.Address != "" && event.Address == s.Address && (event.Definition == "" || event.Definition == r.Definition)) {
			continue
		}
		if checkOutput(s.Returns, event.Value) != nil {
			continue
		}
		payload := event.Value
		event.Consumed = r.ID + "/" + s.Name
		event.Value = nil
		o.Status = "consumed"
		return payload, tx.Save(o, event, "consumed")
	}
	return nil, nil
}

func (e *Engine) Control(ctx context.Context, action string, c Control) (Run, error) {
	var r Run
	err := e.write(ctx, func(tx *journal.Tx) error {
		o, err := tx.Get("run", c.ID, &r)
		if err != nil {
			return err
		}
		if c.Key != "" || action == "approve" || action == "resolve" || action == "withdraw" {
			_, replay, err := tx.Reserve("control", c.Key, []any{action, c}, "run", r.ID)
			if err != nil || replay {
				return err
			}
		}
		if terminal(r.Status) || r.Expires <= tx.Now {
			return errors.New("inactive workflow")
		}
		n := r.Nodes[c.Step]
		if c.Step != "" && n == nil && action != "set" && action != "unset" {
			return errors.New("unknown step")
		}
		switch action {
		case "cancel":
			if r.Status == "cancelling" {
				return nil
			}
			if len(c.Reason) > 2048 {
				return errors.New("cancellation reason too long")
			}
			r.Status, r.Reason = "cancelling", cmp.Or(c.Reason, "user cancellation")
		case "pause":
			if r.Status != "running" {
				return errors.New("workflow is not running")
			}
			r.Status = "paused"
			r.Reason = "user pause"
		case "resume":
			if r.Status != "paused" {
				return errors.New("workflow is not paused")
			}
			if _, err = loadDefinition(tx, r.Definition, r.Version); err != nil {
				return err
			}
			for key, v := range r.Nodes {
				if v.State == "uncertain" {
					return errors.New("resolve the uncertain write first")
				}
				if v.State == "blocked" {
					if key != c.Step {
						return errors.New("supply the blocked step name to retry")
					}
					if v.Thread != "" && v.Run != "" && v.Ended == 0 {
						return errors.New("stop the previous attempt or reconcile its result")
					}
					*v = Node{State: "pending", Attempt: v.Attempt, Decisions: v.Decisions}
				}
			}
			r.Status, r.Reason = "running", ""
		case "approve", "withdraw":
			if n == nil || c.Expected != "" && c.Expected != n.Ticket || n.Deadline <= tx.Now || !text(c.Reason, 2048) {
				return errors.New("a current decision and reason are required")
			}
			v, err := loadDefinition(tx, r.Definition, r.Version)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(v.Definition.Steps, func(s Step) bool { return s.Name == c.Step && s.Kind == "approval" })
			if i < 0 {
				return errors.New("not a human decision")
			}
			record := Decision{Key: journal.Hash(c.Key), Actor: fmt.Sprintf("uid-%d", os.Getuid()), Reason: c.Reason, At: tx.Now}
			if action == "withdraw" {
				switch n.State {
				case "decided":
					n.State, n.Output, record.State = "approval", nil, "withdrawn"
					n.Question = v.Definition.Steps[i].Prompt
				case "approval":
					if c.Choice != "" {
						return errors.New("unanswered withdrawal does not take a choice")
					}
					record.State = "withdrawn-unanswered"
					n.Question, n.Deadline = "", tx.Now
				default:
					return errors.New("decision is no longer pending or was applied")
				}
			} else {
				if n.State != "approval" || !slices.Contains(v.Definition.Steps[i].Choices, c.Choice) {
					return errors.New("invalid or stale decision")
				}
				record.Choice, record.State = c.Choice, "approved"
				n.State, n.Output = "decided", encoded(map[string]string{"choice": c.Choice, "reason": c.Reason, "actor": record.Actor})
			}
			n.Decisions = append(n.Decisions, record)
		case "resolve":
			if n == nil || n.State != "uncertain" || !text(c.ExternalID, 512) || !text(c.Reason, 2048) {
				return errors.New("expected an uncertain operation and a verified external ID and reason")
			}
			v, err := loadDefinition(tx, r.Definition, r.Version)
			if err != nil {
				return err
			}
			for _, s := range v.Definition.Steps {
				if s.Name == c.Step {
					if err = checkOutput(s.Returns, c.Value); err != nil {
						return err
					}
				}
			}
			n.ExternalID, n.Output, n.State, n.Ended, n.Reason = c.ExternalID, c.Value, "completed", tx.Now, c.Reason
			r.Reason = ""
		case "unset":
			if !name.MatchString(c.Step) || len(c.Value) > 0 || r.Values[c.Step] == nil {
				return errors.New("expected one existing, exact store key")
			}
			delete(r.Values, c.Step)
		case "set":
			if !name.MatchString(c.Step) || validateValue(c.Value, 65536) != nil {
				return errors.New("expected a key and JSON value")
			}
			if r.Values == nil {
				r.Values = map[string]json.RawMessage{}
			}
			r.Values[c.Step] = c.Value
			if len(encoded(r.Values)) > 256<<10 {
				return errors.New("too many shared values")
			}
		default:
			return errors.New("unknown workflow operation")
		}
		return saveRun(tx, o, r, tx.Now, action)
	})
	return r, err
}
func nextWake(curr, v int64) int64 {
	if curr <= 0 {
		return v
	}
	if v <= 0 {
		return curr
	}
	return min(curr, v)
}
func runError(n *Node, r *Run, reason string, at int64) {
	n.State, n.Reason, n.Ended = "blocked", reason, at
	r.Status, r.Reason = "paused", reason
}
func defaultTimeout(s Step) int64 {
	fallback := Day
	if s.Kind == "agent" || s.Kind == "code" {
		fallback = 3600000
	}
	return cmp.Or(s.Timeout, fallback)
}
