package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Provider request IDs are connection-local. Editors only receive opaque IDs.
// A question stays distinct from a tool approval even when the user declines.
type answer struct {
	id, local string
	allow     bool
	question  bool
	values    map[string][]string
}

type approvals struct {
	pending map[string]string
	replies chan answer
}

func (a *approvals) register(r *run, id, text string, questions []Question) error {
	if _, ok := a.pending[id]; ok || id == "" {
		return errors.New("duplicate or missing provider request ID")
	}
	x := answer{id: id, question: questions != nil}
	var approve <-chan bool
	var reply <-chan map[string][]string
	if x.question {
		x.local, reply = r.askQuestion(text, questions)
	} else {
		x.local, approve = r.ask(text)
	}
	a.pending[id] = x.local
	go func() {
		select {
		case x.allow = <-approve:
		case x.values = <-reply:
		case <-r.ctx.Done():
			return
		}
		select {
		case a.replies <- x:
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

func (a *approvals) expire(r *run, id string) {
	if local, ok := a.pending[id]; ok {
		delete(a.pending, id)
		r.expire(local)
	}
}

func codexQuestions(params json.RawMessage) ([]Question, error) {
	var data struct {
		Questions []struct {
			ID, Question      string
			IsOther, IsSecret bool
			Options           []struct{ Label, Description string }
		}
	}
	if json.Unmarshal(params, &data) != nil || len(data.Questions) == 0 {
		return nil, errors.New("invalid Codex question")
	}
	var questions []Question
	seen := make(map[string]bool)
	for _, q := range data.Questions {
		if q.ID == "" || seen[q.ID] || strings.TrimSpace(q.Question) == "" {
			return nil, errors.New("missing or repeated Codex question")
		}
		seen[q.ID] = true
		item := Question{ID: q.ID, Secret: q.IsSecret, AllowOther: q.IsOther || len(q.Options) == 0}
		var text strings.Builder
		text.WriteString(q.Question)
		for _, option := range q.Options {
			item.Options = append(item.Options, option.Label)
			if option.Description != "" {
				fmt.Fprintf(&text, "\n%s — %s", option.Label, option.Description)
			}
		}
		item.Text = text.String()
		questions = append(questions, item)
	}
	return questions, nil
}

func (x answer) codexResult(stopping bool) fields {
	if x.question {
		// An empty answer map dismisses a question without authorizing any action.
		answers := fields{}
		if !stopping {
			for key, values := range x.values {
				answers[key] = fields{"answers": values}
			}
		}
		return fields{"answers": answers}
	}
	if x.allow && !stopping {
		return fields{"decision": "accept"}
	}
	return fields{"decision": "decline"}
}
