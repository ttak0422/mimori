// Package orchestration owns review receipts and delivery decisions for a
// private Mimori state root. Provider sessions and message bodies stay with
// their respective runtimes.
package orchestration

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

type Owner struct {
	Provider, Project, Native string
	Parent                    turn.Key
}

func (o Owner) valid() bool {
	return (o.Provider == "codex" || o.Provider == "claude-code") &&
		o.Project != "" && o.Native != "" && validKey(o.Parent)
}

func validKey(k turn.Key) bool {
	return k.Thread != "" && k.Turn != "" && k.Connection != ""
}

type State string

const (
	Accepted    State = "accepted"
	Starting    State = "starting"
	Running     State = "running"
	Waiting     State = "waiting"
	Stopping    State = "stopping"
	Completed   State = "completed"
	Failed      State = "failed"
	Cancelled   State = "cancelled"
	Interrupted State = "interrupted"
	NeedsInput  State = "needs_input"
	Unknown     State = "unknown"
)

type Delivery string

const (
	Ready       Delivery = "ready"
	Collected   Delivery = "collected"
	Resuming    Delivery = "resuming"
	Delivered   Delivery = "delivered"
	Held        Delivery = "held"
	Unconfirmed Delivery = "unconfirmed"
)

// A receipt describes a single delegated attempt. Empty Role and Target
// identify the original local, read-only review.
// Native IDs alone never identify a caller. Version fences delayed updates
// within a single attempt, e.g. a question racing with cancellation.
// Assignment contains no prompt, answer or report body. Workspace and
// Base are resolved by Mimori, never supplied directly by an agent.
type Assignment struct {
	Instance, Access                                             string `json:",omitempty"`
	Targets                                                      string `json:",omitempty"`
	Role, Title, Target, Isolation, Base, Workspace, DirectoryID string
	ParentModel, ParentEffort, Previous                          string
	ParentPlan                                                   bool
}
type Review struct {
	ID, Attempt, Environment           string
	Owner                              Owner
	Child                              turn.Key
	Native, Model, Effort, ActualModel string
	Plan                               bool
	Assignment
	ResultRun, FinalRun, Reason, Head string
	State                             State
	Delivery                          Delivery
	Resume                            turn.Key
	Version                           int
}

func (r Review) Active() bool {
	switch r.State {
	case Accepted, Starting, Running, Waiting, Stopping:
		return true
	}
	return false
}

// Lost is also used for read-only projections while the provider is offline.
// A crash after a claim is ambiguous, even without a native ID. Neither
// claims nor bodies can be reconstructed safely from the thread index.
func (r Review) Lost() Review {
	switch {
	case r.State == Accepted:
		r.State, r.Delivery = NeedsInput, Held
	case r.Active():
		r.State, r.Delivery = Unknown, Held
	case r.Delivery == Ready:
		r.Delivery = Held
	case r.Delivery == Resuming:
		r.Delivery = Unconfirmed
	}
	return r
}

type Action string

const (
	Accept   Action = "accept"
	Start    Action = "start"
	Attach   Action = "attach"
	Bind     Action = "bind"
	Wait     Action = "wait"
	Continue Action = "continue"
	Stop     Action = "stop"
	Finish   Action = "finish"
	Collect  Action = "collect"
	Resume   Action = "resume"
	Confirm  Action = "confirm"
	Hold     Action = "hold"
	Recover  Action = "recover"
)

type Change struct {
	Action                                                 Action
	Review                                                 Review
	Request, Fingerprint                                   [sha256.Size]byte
	State                                                  State
	Native, ActualModel, ResultRun, FinalRun, Reason, Head string
	Workspace, DirectoryID                                 string
	Limit                                                  int
	Peers                                                  []Review
}

func NewReview(owner Owner, token, task, model, effort string, plan bool) (Change, error) {
	if !owner.valid() || token == "" || task == "" {
		return Change{}, errors.New("incomplete review request")
	}
	// Never persist or forward the caller's token or the contents to the
	// coordinator. Include the effective target and settings in the digest.
	r := Review{Owner: owner, Model: model, Effort: effort, Plan: plan}
	encoded, err := json.Marshal([]any{owner, task, model, effort, plan})
	if err != nil {
		return Change{}, err
	}
	return Change{Action: Accept, Review: r, Request: sha256.Sum256([]byte(token)), Fingerprint: sha256.Sum256(encoded)}, nil
}

// WithAssignment binds the complete effective settings to the retry key.
func (c Change) WithAssignment(a Assignment, limit int) Change {
	c.Review.Assignment = a
	c.Limit = limit
	b, _ := json.Marshal([]any{c.Fingerprint, a})
	c.Fingerprint = sha256.Sum256(b)
	return c
}

func id() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func (c Change) admission() (Review, error) {
	r := c.Review
	if !r.Owner.valid() || c.Request == [32]byte{} || c.Fingerprint == [32]byte{} {
		return Review{}, errors.New("missing review identity")
	}
	return Review{ID: id(), Attempt: id(), Owner: r.Owner, Child: turn.Key{Connection: id(), Thread: id(), Turn: id()},
		Model: r.Model, Effort: r.Effort, Plan: r.Plan, Assignment: r.Assignment, State: Accepted, Version: 1}, nil
}

func (r Review) next(c Change) (Review, error) {
	if r != c.Review {
		return Review{}, errors.New("review changed or belongs to a different run")
	}
	switch {
	case c.Action == Start && r.State == Accepted:
		r.State = Starting
	case c.Action == Bind && r.State == Starting && r.Workspace == "" && r.Isolation == "worktree" && c.Workspace != "" && c.DirectoryID != "":
		r.Workspace, r.DirectoryID = c.Workspace, c.DirectoryID
	case c.Action == Attach && r.State == Starting && c.Native != "" && c.Native != r.Owner.Native:
		r.State, r.Native = Running, c.Native
	case c.Action == Wait && r.State == Running:
		r.State = Waiting
	case c.Action == Continue && r.State == Waiting:
		r.State = Running
	case c.Action == Stop && (r.State == Starting || r.State == Running || r.State == Waiting):
		r.State = Stopping
	case c.Action == Finish && r.Active() && r.State != Accepted:
		switch c.State {
		case Completed:
			if r.Native == "" || r.State == Waiting {
				return Review{}, errors.New("review has no confirmed response")
			}
			r.Delivery = Ready
		case Failed:
			r.Delivery = Ready
		case Cancelled, Interrupted, Unknown:
			r.Delivery = Held
		default:
			return Review{}, errors.New("invalid review outcome")
		}
		if r.State == Stopping {
			r.Delivery = Held
		}
		r.State, r.ActualModel = c.State, c.ActualModel
		r.ResultRun, r.Reason, r.Head = c.ResultRun, c.Reason, c.Head
		if r.ResultRun == "" {
			r.ResultRun = r.Child.Turn
		}
		r.FinalRun = c.FinalRun
		if r.FinalRun == "" {
			r.FinalRun = r.ResultRun
		}
	case c.Action == Collect && r.Delivery == Ready:
		r.Delivery = Collected
	case c.Action == Resume && r.Delivery == Ready:
		r.Delivery = Resuming
		r.Resume = turn.Key{Connection: id(), Thread: r.Owner.Parent.Thread, Turn: id()}
	case c.Action == Confirm && r.Delivery == Resuming:
		r.Delivery = Delivered
	case c.Action == Hold && r.Delivery == Ready:
		r.Delivery = Held
	case c.Action == Recover && r.Lost() != r:
		r = r.Lost()
	default:
		return Review{}, fmt.Errorf("cannot %s review in state %s (%s)", c.Action, r.State, r.Delivery)
	}
	r.Version++
	return r, nil
}
