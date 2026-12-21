package runtime

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

type Question struct {
	ID, Text                  string
	Options                   []string
	Multi, Secret, AllowOther bool
}

// A prompt with no Questions is an approval. The wire ID is one-use and
// local to this run, never a harness's own JSON-RPC ID.
type Approval struct {
	ID, Text  string
	Questions []Question
}

type prompt struct {
	Approval
	approval chan bool
	answers  chan map[string][]string
}

func (r *run) register(p *prompt) string {
	r.Lock()
	defer r.Unlock()
	p.ID = uid()
	if data, err := json.Marshal(p.Approval); err != nil || len(data) > 128<<10 ||
		r.s.active != r || r.state.Request(r.key, p.ID) != nil {
		return ""
	}
	r.pending[p.ID] = p
	r.s.Status = turn.Waiting
	return p.ID
}

const maxApprovalText = 65536

func (r *run) ask(text string) (string, <-chan bool) {
	ch := make(chan bool, 1)
	p := &prompt{Approval: Approval{Text: text}, approval: ch}
	if len(text) > maxApprovalText || r.register(p) == "" {
		ch <- false
		return "", ch
	}
	return p.ID, ch
}

func (r *run) askQuestion(text string, questions []Question) (string, <-chan map[string][]string) {
	ch := make(chan map[string][]string, 1)
	seen := make(map[string]bool)
	for _, q := range questions {
		if q.ID == "" || seen[q.ID] || q.Text == "" {
			ch <- nil
			return "", ch
		}
		seen[q.ID] = true
	}
	p := &prompt{Approval: Approval{Text: text, Questions: questions}, answers: ch}
	if len(questions) == 0 || r.register(p) == "" {
		ch <- nil
		return "", ch
	}
	return p.ID, ch
}

func validAnswers(questions []Question, answers map[string][]string) bool {
	if len(answers) != len(questions) {
		return false
	}
	for _, q := range questions {
		values := answers[q.ID]
		if len(values) == 0 || (!q.Multi && len(values) != 1) {
			return false
		}
		seen := make(map[string]bool)
		for _, v := range values {
			if strings.TrimSpace(v) == "" || seen[v] || (len(q.Options) > 0 && !q.AllowOther && !slices.Contains(q.Options, v)) {
				return false
			}
			seen[v] = true
		}
	}
	return true
}

// Called with the manager lock held. Validate first so an incorrect answer
// cannot consume a valid pending request.
func (r *run) resolve(q Request) error {
	p := r.pending[q.Decision]
	if p == nil {
		return turn.ErrRequest
	}
	if q.Op == "answer" {
		if p.answers == nil || !validAnswers(p.Questions, q.Answers) {
			return errors.New("invalid answers for pending questions")
		}
	} else if q.Op == "allow" && p.approval == nil {
		return errors.New("this request needs an answer")
	}
	if err := r.state.Claim(r.key, q.Decision); err != nil {
		return err
	}
	delete(r.pending, q.Decision)
	if p.approval != nil {
		p.approval <- q.Op == "allow"
	} else if q.Op == "deny" {
		p.answers <- nil
	} else {
		p.answers <- q.Answers
	}
	return nil
}

func (r *run) expire(id string) {
	r.Lock()
	defer r.Unlock()
	if r.s.active == r && r.state.Claim(r.key, id) == nil {
		p := r.pending[id]
		if p.approval != nil {
			close(p.approval)
		} else {
			close(p.answers)
		}
		delete(r.pending, id)
		r.s.Status = r.state.Snapshot().Status
	}
}
