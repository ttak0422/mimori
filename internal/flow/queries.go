package flow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type Value struct {
	Key   string
	Value json.RawMessage
}

// Shared data belongs to one workflow run. Empty values, false and zero are
// data, not a request to delete. Deletion is an explicit control operation.
func (e *Engine) Values(ctx context.Context, q Query) ([]Value, error) {
	if q.ID == "" || q.Key != "" && q.Prefix != "" || q.Limit < 0 || q.Limit > 500 {
		return nil, errors.New("choose a run, optional exact key or prefix and a bounded page")
	}
	r, err := e.Run(ctx, q.ID)
	if err != nil {
		return nil, err
	}
	keys := []string{}
	for k := range r.Values {
		if (q.Key == "" || q.Key == k) && strings.HasPrefix(k, q.Prefix) && (q.Before == "" || k < q.Before) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	if q.Limit == 0 {
		q.Limit = 100
	}
	result := []Value{}
	for _, k := range slices.Backward(keys) {
		if len(result) == q.Limit {
			break
		}
		result = append(result, Value{Key: k, Value: r.Values[k]})
	}
	return result, nil
}

type Question struct {
	Kind, Step, Ticket, Prompt string
	Deadline                   int64
	Choices                    []string `json:",omitempty"`
	Thread, Run, Child         string   `json:",omitempty"`
}
type Pending struct {
	ID, Definition, Version string
	Questions               []Question
}

func (e *Engine) Questions(ctx context.Context, q Query) ([]Pending, error) {
	q.OnlyQuestions = true
	rows, err := e.List(ctx, "run", q)
	if err != nil {
		return nil, err
	}
	pending := []Pending{}
	for _, item := range rows {
		r, err := e.Run(ctx, item.ID)
		if err != nil {
			return nil, err
		}
		d, err := e.Definition(ctx, r.Definition, r.Version)
		if err != nil {
			return nil, err
		}
		group := Pending{ID: r.ID, Definition: r.Definition, Version: r.Version}
		for _, s := range d.Steps {
			n := r.Nodes[s.Name]
			if n == nil || !slices.Contains(item.Questions, s.Name) || q.Question != "" && q.Question != s.Name || q.Step != "" && q.Step != s.Name || n.State == "decided" || terminal(n.State) || n.Question == "" || n.Deadline > 0 && n.Deadline <= e.Now() || q.Kind != "" && q.Kind != n.State {
				continue
			}
			group.Questions = append(group.Questions, Question{Kind: n.State, Step: s.Name, Prompt: n.Question, Choices: s.Choices, Ticket: n.Ticket, Deadline: n.Deadline, Thread: n.Thread, Run: n.Run, Child: n.Child})
		}
		if len(group.Questions) > 0 {
			pending = append(pending, group)
		}
	}
	return pending, nil
}
