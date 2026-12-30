// Package flow coordinates versioned local workflows and external triggers.
// Only a worker with the state-root lease may dispatch effects. Definitions,
// decisions, queue entries and receipts survive a worker restart.
package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/gateway"
	"github.com/ttak0422/mimori/v2/internal/integration"
	"github.com/ttak0422/mimori/v2/internal/journal"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

const dbName = "flow.db"
const (
	Day          int64 = 86400000
	MaxRetention       = 30 * Day
)

var name = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$")
var missing = journal.Missing

type Engine struct {
	Exchange gateway.Exchange
	Snapshot func(context.Context, string) (integration.PullStatus, error)
	Recent   func(context.Context, string) ([]integration.NewItem, error)
	Root     string
	Store    *journal.Store
	Now      func() int64
	Call     func(rt.Request) (rt.Response, error)
}

func Open(root string, write bool) (*Engine, error) {
	s, err := journal.Open(root, dbName, write)
	if err != nil {
		return nil, err
	}
	return &Engine{Exchange: gateway.Connect, Root: root, Store: s, Now: func() int64 { return time.Now().UnixMilli() }, Call: rt.Call, Snapshot: integration.PullSnapshot, Recent: integration.RecentIssues}, nil
}
func (e *Engine) Close() error                         { return e.Store.Close() }
func (e *Engine) read(ctx context.Context) *journal.Tx { return e.Store.Read(ctx, e.Now()) }
func (e *Engine) write(ctx context.Context, fn func(*journal.Tx) error) error {
	return e.Store.Update(ctx, e.Now(), fn)
}
func (e *Engine) policy(code bool) error {
	p, err := rt.PolicyAt(e.Root)
	if err != nil {
		return err
	}
	if p.DisableAutomation || p.DisableHistory || code && p.PlanOnly {
		return errors.New("workflow execution or retention disabled by policy")
	}
	return nil
}

type Target struct {
	Provider, Project, Instance, Cwd, Thread, Mode, Isolation, Base, Workspace, Branch, Role string  `json:",omitempty"`
	Model, Effort                                                                            *string `json:",omitempty"`
	Plan, Reviews                                                                            *bool   `json:",omitempty"`
	History, TrackChanges                                                                    bool    `json:",omitempty"`
	// An optional pinned repository head is evaluated again before dispatch.
	ExpectedHead string `json:",omitempty"`
}
type Condition struct {
	From, Path string
	Equals     json.RawMessage
}
type Step struct {
	Name, Kind string
	After      []string   // nil follows the previous step. [] runs independently.
	Resource   string     `json:",omitempty"`
	When       *Condition `json:",omitempty"`
	Finally    bool       `json:",omitempty"`
	// Timeouts and retry delays are milliseconds, never wall clock strings.
	Timeout, Quiet, Delay, Until int64           `json:",omitempty"`
	Retry                        []int64         `json:",omitempty"`
	Prompt                       string          `json:",omitempty"`
	Target                       *Target         `json:",omitempty"`
	Settled                      bool            `json:",omitempty"`
	Returns                      json.RawMessage `json:",omitempty"`
	Cwd                          string          `json:",omitempty"`
	Command, Reconcile           []string        `json:",omitempty"`
	Definition, Version, Address string          `json:",omitempty"`
	Choices                      []string        `json:",omitempty"`
	Value                        json.RawMessage `json:",omitempty"`
}
type Definition struct {
	Name, Version  string
	Tags           []string        `json:",omitempty"`
	Limit          int             `json:",omitempty"`
	Input, Returns json.RawMessage `json:",omitempty"`
	Result         string          `json:",omitempty"`
	Steps          []Step
}
type version struct {
	Definition Definition
	Trusted    map[string]string `json:",omitempty"`
	Created    int64
}

func definitionID(key, version string) string { return key + "@" + version }

type Decision struct {
	Key, Actor, Choice, Reason, State string
	At                                int64
}
type Node struct {
	Payload                                                             json.RawMessage `json:",omitempty"`
	State                                                               string
	Started, Ended, Deadline, Next, QuietAt, Order                      int64           `json:",omitempty"`
	Attempt, Reminders                                                  int             `json:",omitempty"`
	Ticket, Thread, Run, ResultRun, Child, Reason, ExternalID, Question string          `json:",omitempty"`
	Output                                                              json.RawMessage `json:",omitempty"`
	Decisions                                                           []Decision      `json:",omitempty"`
}
type Run struct {
	ID, Definition, Version, Status       string
	Source, Parent, Step, Reason, Subject string   `json:",omitempty"`
	Tags                                  []string `json:",omitempty"`
	Created, Updated, Expires             int64
	Input, Output                         json.RawMessage `json:",omitempty"`
	Nodes                                 map[string]*Node
	Values                                map[string]json.RawMessage `json:",omitempty"`
}
type Start struct {
	Definition, Version, Key, Subject string
	Input                             json.RawMessage
	Expires                           int64
	Tags                              []string
}
type Control struct {
	Definition                                                   string `json:",omitempty"`
	ID, Step, Key, Address, Choice, Reason, ExternalID, Expected string
	Value                                                        json.RawMessage
	Expires                                                      int64
}
type Query struct {
	Before, Kind, Prefix                                        string
	OnlyQuestions                                               bool
	ID, Name, Tag, Subject, Step, Status, Search, Question, Key string
	After                                                       int64
	Limit                                                       int
}
type Signal struct {
	Definition        string `json:",omitempty"`
	ID, Step, Address string
	At, Expires       int64
	Value             json.RawMessage
	Consumed          string `json:",omitempty"`
}
type Summary struct {
	ID, Kind, Status                     string
	Rev, Due, Expires                    int64
	Definition, Version, Subject, Reason string   `json:",omitempty"`
	Tags, Active, Questions              []string `json:",omitempty"`
}

func describe(o journal.Object) Summary {
	return Summary{ID: o.ID, Kind: o.Kind, Status: o.Status, Rev: o.Rev, Due: o.Due, Expires: o.Expires}
}
func (r Run) summary(o journal.Object) Summary {
	s := describe(o)
	s.Definition, s.Version, s.Subject, s.Reason, s.Tags = r.Definition, r.Version, r.Subject, r.Reason, r.Tags
	for n, node := range r.Nodes {
		if !terminal(node.State) && node.State != "pending" {
			s.Active = append(s.Active, n)
		}
		if !terminal(node.State) && node.State != "decided" && (node.Question != "" || node.State == "approval") {
			s.Questions = append(s.Questions, n)
		}
	}
	return s
}
func terminal(s string) bool {
	switch s {
	case "completed", "failed", "cancelled", "skipped", "expired":
		return true
	}
	return false
}
func encoded(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
func text(s string, n int) bool {
	return strings.TrimSpace(s) != "" && len(s) <= n && !strings.ContainsRune(s, 0)
}
func validateValue(b json.RawMessage, limit int) error {
	if len(b) > limit || !json.Valid(b) {
		return fmt.Errorf("expected a JSON value up to %d bytes", limit)
	}
	return nil
}
func (e *Engine) History(ctx context.Context, q Query) ([]journal.Event, error) {
	return e.read(ctx).Events(q.After, q.Name, q.ID, q.Limit)
}
func (e *Engine) Run(ctx context.Context, id string) (Run, error) {
	var r Run
	_, err := e.read(ctx).Get("run", id, &r)
	if err == nil && r.Expires <= e.Now() {
		return Run{}, errors.New("run expired")
	}
	return r, err
}
