package application

import (
	"context"

	"github.com/ttak0422/mimori/v2/internal/flow"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

// Do not disclose SSH endpoints, credential files or local grant details.
type machine struct {
	ID, Name, Status, Reason, Project, Provider, Scope string
	Expires, Checked                                   int64
	Active, Waiting, Remaining                         int
}

func remoteOf(ctx context.Context, e *flow.Engine, c call, id string) (flow.Remote, error) {
	x, err := e.Remote(ctx, id)
	if err != nil || x.Provider != c.Provider || x.Thread != c.Thread {
		return flow.Remote{}, outside
	}
	return x, nil
}
func (s service) remotes() rt.Application {
	type start struct {
		Machine, Title, Prompt, Repository string
		Plan, History, NoNotify            bool
		Expires                            int64
	}
	type control struct {
		ID, Run, Prompt, Decision, Repository string `json:",omitempty"`
		Rev                                   int64
		Answers                               map[string][]string `json:",omitempty"`
	}
	ops := rt.Application{
		inFlow(s, "remote.machines", "List previously linked environments, roles, load and limits for remote tasks.", "{}", inspect, func(ctx context.Context, e *flow.Engine, _ call, _ empty) ([]machine, error) {
			items, err := e.Machines(ctx)
			out := []machine{}
			for _, v := range items {
				g := v.Info.Grant
				out = append(out, machine{ID: v.ID, Name: v.Info.Device.Name, Status: v.Status, Reason: v.Reason, Project: g.Project, Provider: g.Provider, Scope: g.Scope, Expires: g.Expires, Checked: v.Checked, Active: v.Info.Active, Waiting: v.Info.Waiting, Remaining: max(0, g.MaxRuns-g.Used)})
			}
			return out, err
		}),
		inFlow(s, "remote.start", "Send a new independent task to a linked machine. Records local progress and results, retained 24h by default.", "Machine ID, Title, Prompt, Repository? (explicit ID), Plan?, History?, NoNotify?, Expires? (epoch ms)", write, func(ctx context.Context, e *flow.Engine, c call, a start) (flow.Remote, error) {
			return e.RemoteStart(ctx, flow.RemoteSpec{Key: c.Key, Machine: a.Machine, Provider: c.Provider, Thread: c.Thread, Title: a.Title, Prompt: a.Prompt, Repository: a.Repository, Plan: a.Plan, History: a.History, NoNotify: a.NoNotify, Expires: a.Expires})
		}),
		inFlow(s, "remote.list", "List remote tasks delegated from this conversation.", "{}", read, func(ctx context.Context, e *flow.Engine, c call, _ empty) ([]flow.Remote, error) {
			rows, err := e.Remotes(ctx)
			out := []flow.Remote{}
			for _, v := range rows {
				if v.Provider == c.Provider && v.Thread == c.Thread {
					out = append(out, v)
				}
			}
			return out, err
		}),
		inFlow(s, "remote.status", "Read a remote task's progress, selection, questions and results.", "ID", read, func(ctx context.Context, e *flow.Engine, c call, a byID) (flow.Remote, error) {
			return remoteOf(ctx, e, c, a.ID)
		}),
	}
	for _, verb := range []struct{ name, description, args string }{
		{"sync", "Reconcile the local task with the destination.", "Run? (RemoteRun)"},
		{"choose", "Select a destination from this task's candidates.", "Repository ID"},
		{"send", "Send a follow-up for a completed task.", "Prompt"},
		{"cancel", "Request cancellation. Check status for confirmation.", "Run? (RemoteRun)"},
		{"answer", "Answer a remote question. Execution permissions remain with the destination user.", "Run (RemoteRun), Decision (question ID), Answers (map of answer arrays)"},
	} {
		ops = append(ops, inFlow(s, "remote."+verb.name, verb.description, "ID, Rev from remote.status, "+verb.args, write, func(ctx context.Context, e *flow.Engine, c call, a control) (flow.Remote, error) {
			if _, err := remoteOf(ctx, e, c, a.ID); err != nil {
				return flow.Remote{}, err
			}
			q := flow.RemoteControl{ID: a.ID, Key: c.Key, Run: a.Run, Rev: a.Rev, Decision: a.Decision, Answers: a.Answers, Prompt: a.Prompt, Repository: a.Repository}
			return e.RemoteControl(ctx, verb.name, q)
		}))
	}
	return ops
}
