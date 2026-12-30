package work

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"time"
)

// A goal is either an observable behavior or one numeric bound. Preserve
// decimal strings exactly, including the precision the operator recorded.
type Goal struct {
	Expect  string `json:"expect"`
	Unit    string `json:"unit,omitempty"`
	Before  string `json:"before,omitempty"`
	AtMost  string `json:"at_most,omitempty"`
	AtLeast string `json:"at_least,omitempty"`
}

// By identifies the supplied evidence (a person, test run, etc.). It is not
// an authenticated approval or an instruction to run anything.
type Observation struct {
	By     string `json:"by"`
	Text   string `json:"text"`
	Result string `json:"result"`
	After  string `json:"after,omitempty"`
}

type Check struct {
	Goal
	Latest   *Observation `json:"latest,omitempty"`
	At       string       `json:"at,omitempty"`
	Attempts int          `json:"attempts"`
	Failures int          `json:"failures"`
}

// History keeps the goal in effect at the time, even after a revision.
type Verification struct {
	Task  string `json:"task"`
	Check Check  `json:"check"`
}

func (v Verification) label() string {
	prefix := "Task " + v.Task + " · "
	if o := v.Check.Latest; o != nil {
		return prefix + o.Result + " · " + o.By
	}
	return prefix + v.Check.Expect
}

var decimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

func number(s string) (*big.Rat, bool) {
	if len(s) > 64 || !decimal.MatchString(s) {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

func (g Goal) bound() (*big.Rat, bool) {
	if g.AtMost != "" && g.AtLeast == "" {
		return number(g.AtMost)
	}
	if g.AtMost == "" && g.AtLeast != "" {
		return number(g.AtLeast)
	}
	return nil, false
}

func (g Goal) validate() error {
	if !valid(g.Expect) {
		return errors.New("expected a single-line acceptance condition (--text)")
	}
	if g.Unit == "" && g.Before == "" && g.AtMost == "" && g.AtLeast == "" {
		return nil
	}
	_, before := number(g.Before)
	_, bound := g.bound()
	if !valid(g.Unit) || !before || !bound {
		return errors.New("measurement requires --unit, --before and one decimal bound (--at-most or --at-least)")
	}
	return nil
}

func (g Goal) outcome(o Observation) (string, error) {
	if o.After == "" && o.Result == "unchecked" {
		return o.Result, nil
	}
	if g.Unit == "" {
		if o.After != "" || (o.Result != "pass" && o.Result != "fail") {
			return "", errors.New("behavior check requires --result pass, fail or unchecked, without --after")
		}
		return o.Result, nil
	}
	after, ok := number(o.After)
	bound, hasBound := g.bound()
	if !ok || !hasBound || o.Result != "" {
		return "", errors.New("supply a decimal --after in the goal's unit, or --result unchecked")
	}
	cmp := after.Cmp(bound)
	if g.AtMost != "" && cmp > 0 || g.AtLeast != "" && cmp < 0 {
		return "fail", nil
	}
	return "pass", nil
}

func (check Check) passed() bool {
	return check.Latest != nil && check.Latest.Result == "pass"
}

func (check Check) valid() bool {
	if check.Goal.validate() != nil || check.Failures < 0 || check.Attempts < check.Failures {
		return false
	}
	if check.Latest == nil {
		return check.Attempts == 0 && check.At == ""
	}
	o := *check.Latest
	if _, err := time.Parse(time.RFC3339Nano, check.At); err != nil || !valid(o.By) || !valid(o.Text) || check.Attempts == 0 {
		return false
	}
	if o.Result == "fail" && check.Failures == 0 || o.Result != "fail" && check.Failures == check.Attempts {
		return false
	}
	if o.After != "" {
		o.Result = "" // Recompute a measured verdict before accepting a saved pass.
	}
	result, err := check.outcome(o)
	return err == nil && result == check.Latest.Result
}

func (w *Work) verify(c Change, now string) (*Verification, error) {
	id := c.Task
	if c.Action == "expect" && id == "" {
		id = strconv.Itoa(len(w.Tasks) + 1)
		w.Tasks = append(w.Tasks, Task{ID: id, Title: c.Goal.Expect})
	}
	i, err := strconv.Atoi(id)
	if err != nil || i < 1 || i > len(w.Tasks) || w.Tasks[i-1].ID != id {
		return nil, errors.New("unknown task")
	}
	task := &w.Tasks[i-1]
	check, exists := w.Checks[id]
	if c.Action == "expect" {
		if exists && check.Goal == *c.Goal {
			return nil, errors.New("task already has this condition")
		}
		if w.Checks == nil {
			w.Checks = map[string]Check{}
		}
		check = Check{Goal: *c.Goal}
		task.Done = false
	} else {
		if !exists {
			return nil, errors.New("set a condition with work expect before recording evidence")
		}
		o := *c.Observation
		o.Result, err = check.outcome(o)
		if err != nil {
			return nil, err
		}
		check.Latest, check.At = &o, now
		check.Attempts++
		if o.Result == "fail" {
			check.Failures++
		}
		if !check.passed() {
			task.Done = false
		}
	}
	w.Checks[id] = check
	return &Verification{Task: id, Check: check}, nil
}

func (w Work) validateChecks() error {
	for id, check := range w.Checks {
		n, err := strconv.Atoi(id)
		if err != nil || n < 1 || n > len(w.Tasks) || w.Tasks[n-1].ID != id || !check.valid() ||
			w.Tasks[n-1].Done && !check.passed() || w.Status == "completed" && !w.Tasks[n-1].Done {
			return fmt.Errorf("inconsistent verification for task %s", id)
		}
	}
	return nil
}
