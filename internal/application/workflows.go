package application

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/ttak0422/mimori/v2/internal/flow"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

func (s service) workflows() rt.Application {
	type start struct {
		Definition, Version, Subject string
		Input                        json.RawMessage `json:",omitempty"`
		Tags                         []string        `json:",omitempty"`
		Expires                      int64           `json:",omitempty"`
	}
	type signal struct {
		ID, Step, Address, Definition string `json:",omitempty"`
		Value                         json.RawMessage
		Expires                       int64 `json:",omitempty"`
	}
	type filter struct {
		ID, Name, Tag, Subject, Step, Status, Search, Question, Key, Before, Kind string `json:",omitempty"`
		Limit                                                                     int    `json:",omitempty"`
	}
	type readValues struct {
		ID, Key, Prefix, Before string `json:",omitempty"`
		Limit                   int    `json:",omitempty"`
	}
	type record struct {
		ID, Key string
		Value   json.RawMessage `json:",omitempty"`
	}
	ops := rt.Application{
		inFlow(s, "workflow.definitions", "List registered workflow names, selected versions and status.", "{}", inspect, func(ctx context.Context, e *flow.Engine, _ call, _ empty) ([]flow.Summary, error) {
			return e.List(ctx, "definition", flow.Query{})
		}),
		inFlow(s, "workflow.start", "Start an enabled, previously registered workflow, including its configured code and agent steps. Inputs and results are retained for 24h by default.", "Definition, Version (required), Subject?, Input? JSON, Tags? string array, Expires? epoch ms", write, func(ctx context.Context, e *flow.Engine, c call, a start) (flow.Run, error) {
			if a.Version == "" {
				return flow.Run{}, errors.New("pin a registered version from workflow.definitions")
			}
			return e.Start(ctx, flow.Start{Definition: a.Definition, Version: a.Version, Key: c.Key, Subject: a.Subject, Input: a.Input, Expires: a.Expires, Tags: a.Tags})
		}),
		inFlow(s, "workflow.list", "Search local workflow runs and outstanding questions.", "ID?, Name?, Tag?, Subject?, Step?, Question?, Status?, Search?, Key?, Before? (last run ID), Limit?", inspect, func(ctx context.Context, e *flow.Engine, _ call, a filter) ([]flow.Summary, error) {
			return e.List(ctx, "run", flow.Query{ID: a.ID, Name: a.Name, Tag: a.Tag, Subject: a.Subject, Step: a.Step, Question: a.Question, Status: a.Status, Search: a.Search, Key: a.Key, Limit: a.Limit, Before: a.Before, Kind: a.Kind})
		}),
		inFlow(s, "workflow.questions", "List pending decisions grouped by run. Never submit an approval on the user's behalf.", "Kind? approval/agent/child, ID?, Name?, Subject?, Tag?, Question?, Before?, Limit?", inspect, func(ctx context.Context, e *flow.Engine, _ call, a filter) ([]flow.Pending, error) {
			return e.Questions(ctx, flow.Query{Kind: a.Kind, ID: a.ID, Name: a.Name, Subject: a.Subject, Tag: a.Tag, Question: a.Question, Step: a.Step, Key: a.Key, Search: a.Search, Status: a.Status, Before: a.Before, Limit: a.Limit})
		}),
		inFlow(s, "workflow.store", "Read shared JSON values from one workflow run.", "ID, Key? or Prefix?, Before? (last key), Limit?", inspect, func(ctx context.Context, e *flow.Engine, _ call, a readValues) ([]flow.Value, error) {
			return e.Values(ctx, flow.Query{ID: a.ID, Key: a.Key, Prefix: a.Prefix, Before: a.Before, Limit: a.Limit})
		}),
		inFlow(s, "workflow.status", "Inspect a workflow run including inputs, outputs, step states and decisions.", "ID", inspect, func(ctx context.Context, e *flow.Engine, _ call, a byID) (flow.Run, error) { return e.Run(ctx, a.ID) }),
		inFlow(s, "workflow.signal", "Deliver a JSON value to a workflow wait or named receiver. Human approvals remain separate.", "ID and Step, or Address with optional Definition. Value (JSON), Expires? epoch ms", write, func(ctx context.Context, e *flow.Engine, c call, a signal) (string, error) {
			return e.Signal(ctx, flow.Control{ID: a.ID, Step: a.Step, Address: a.Address, Definition: a.Definition, Value: a.Value, Expires: a.Expires, Key: c.Key})
		}),
	}
	for _, verb := range []string{"set", "unset"} {
		ops = append(ops, inFlow(s, "workflow."+verb, "Request shared value "+verb+" for an exact key within one run.", "ID, Key, Value (JSON, set only)", write, func(ctx context.Context, e *flow.Engine, c call, a record) (string, error) {
			_, err := e.Control(ctx, verb, flow.Control{ID: a.ID, Key: c.Key, Step: a.Key, Value: a.Value})
			return a.Key, err
		}))
	}
	for _, verb := range []string{"pause", "resume", "cancel"} {
		ops = append(ops, inFlow(s, "workflow."+verb, "Request workflow "+verb+" for the selected run.", "ID", write, func(ctx context.Context, e *flow.Engine, c call, a byID) (flow.Run, error) {
			return e.Control(ctx, verb, flow.Control{ID: a.ID, Key: c.Key})
		}))
	}
	return ops
}

func (s service) schedules() rt.Application {
	type schedule struct {
		ID                                string
		Rev                               int64
		Timing                            flow.Timing
		Mode, Prompt, Definition, Version string          `json:",omitempty"`
		Input, Returns                    json.RawMessage `json:",omitempty"`
		Quiet, Timeout, Retain            int64           `json:",omitempty"`
		Settled                           bool            `json:",omitempty"`
		Repository, Label                 string          `json:",omitempty"`
		Tags                              []string        `json:",omitempty"`
	}
	ops := rt.Application{
		inFlow(s, "schedule.list", "List local schedules and their current revisions.", "{}", inspect, func(ctx context.Context, e *flow.Engine, _ call, _ empty) ([]flow.Summary, error) {
			return e.List(ctx, "schedule", flow.Query{})
		}),
		inFlow(s, "schedule.status", "Inspect schedule settings, prompts, last run and next wake time.", "ID", inspect, func(ctx context.Context, e *flow.Engine, _ call, a byID) (flow.Schedule, error) {
			return e.Schedule(ctx, a.ID)
		}),
		inFlow(s, "schedule.set", "Schedule future work. Stores the prompt until changed or deleted. Run data expires in 24h by default. Webhook keys are configured by the user.",
			"ID, Rev (0 to create), Timing {Kind: once/interval/fixed_time/issue/pull/webhook, At?: epoch ms, Interval?: ms, Zone?: IANA, Time?: HH:MM, Days?: [Sunday=0], Missed?: skip/once, Overlap?: skip/queue/parallel}, Prompt and Mode (continue/reset this thread or new in same folder) OR Definition and Version. Optional Input, Returns (schema), Quiet, Timeout, Retain (ms), Settled, Tags, Repository URL, Label", write, func(ctx context.Context, e *flow.Engine, c call, a schedule) (flow.Schedule, error) {
				spec := flow.ScheduleSpec{ID: a.ID, Timing: a.Timing, Prompt: a.Prompt, Definition: a.Definition, Version: a.Version, Returns: a.Returns, Input: a.Input, Settled: a.Settled, Quiet: a.Quiet, Timeout: a.Timeout, Retain: a.Retain, Tags: a.Tags, Repository: a.Repository, Label: a.Label}
				if a.Definition == "" {
					t := &flow.Target{Provider: c.Provider, Project: c.Project, Cwd: c.Directory, Thread: c.Thread, Mode: a.Mode, History: c.History}
					if t.Mode == "new" {
						t.Thread = ""
						t.Instance = c.Instance
						if c.Provider != c.Driver && t.Instance == "" {
							return flow.Schedule{}, errors.New("new thread requires an explicitly matching provider")
						}
					} else if t.Mode != "continue" && t.Mode != "reset" {
						return flow.Schedule{}, errors.New("choose new, continue or reset")
					}
					spec.Target = t
				} else if a.Mode != "" || a.Version == "" {
					return flow.Schedule{}, errors.New("pin a registered version without a thread mode")
				}
				return e.PutSchedule(ctx, spec, a.Rev)
			}),
	}
	for _, verb := range []string{"pause", "resume", "run", "delete"} {
		ops = append(ops, inFlow(s, "schedule."+verb, "Request schedule "+verb+" at the specified revision.", "ID, Rev from schedule.status", write, func(ctx context.Context, e *flow.Engine, c call, a revision) (flow.Schedule, error) {
			if a.Rev <= 0 {
				return flow.Schedule{}, errors.New("a current revision is required")
			}
			return e.ManageSchedule(ctx, verb, flow.Control{ID: a.ID, Key: c.Key}, a.Rev)
		}))
	}
	return ops
}
