package application

import (
	"context"
	"errors"

	"github.com/ttak0422/mimori/v2/internal/flow"
	dev "github.com/ttak0422/mimori/v2/internal/integration"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

func connected[A any, T any](name, description, arguments string, access mode, fn func(context.Context, call, A) (T, error)) operation {
	return bind(name, description, arguments, access, func(ctx context.Context, c call, a A) (T, error) {
		return fn(dev.WithDirectory(ctx, c.Directory), c, a)
	})
}

type destination struct{ Target string }

func checkWrite(ctx context.Context, c call, source, target string) error {
	e, err := flow.Open(c.Root, false)
	if err != nil {
		return err
	}
	defer e.Close()
	return e.CheckTargetWrite(ctx, c.Provider, c.Thread, source, target)
}
func integrations() rt.Application {
	type pull struct {
		Target, Search string
		Limit          int
		Graph, Summary bool
	}
	type guide struct{ Target, Head string }
	type stack struct{ Targets []string }
	type log struct{ Target, Head, Job string }
	type search struct {
		Source, Query string
		Limit         int
	}
	type issue struct{ Source, Target string }
	type confirmed struct {
		Plan                   dev.IssuePlan
		Visibility, Transition string
	}
	ops := rt.Application{
		connected("pull.read", "Read a GitHub PR including review, checks and optionally the graph, or list PRs in this repository.", "Target? URL or Search?, Graph? or Summary? with URL, Limit? (1-50)", inspect, func(ctx context.Context, _ call, a pull) (dev.Result, error) {
			if a.Limit == 0 {
				a.Limit = 10
			}
			return dev.Fetch(ctx, dev.Query{Source: "github-pr", Target: a.Target, Search: a.Search, Graph: a.Graph, Summary: a.Summary, List: a.Target == "" && a.Search == "", Limit: a.Limit})
		}),
		connected("pull.status", "Inspect live GitHub checks, review and merge state.", "Target URL", inspect, func(ctx context.Context, _ call, a destination) (dev.PullStatus, error) {
			return dev.PullSnapshot(ctx, a.Target)
		}),
		connected("pull.guide", "Build a review guide for a verified PR revision.", "Target URL, Head SHA", inspect, func(ctx context.Context, _ call, a guide) (dev.Guide, error) {
			return dev.PullGuide(ctx, a.Target, a.Head)
		}),
		connected("pull.plan", "Verify current GitHub account, base and head before modifying a PR. Omit Target only to prepare a new draft PR.", "Target? URL", inspect, func(ctx context.Context, _ call, a destination) (dev.Plan, error) {
			p, err := dev.Prepare(ctx, a.Target)
			if err == nil && p.Source == "github-issue" {
				return dev.Plan{}, errors.New("use issue.plan for issues")
			}
			return p, err
		}),
		connected("pull.stack", "Verify a stack of GitHub pull requests from bottom to top.", "Targets (URL array)", inspect, func(ctx context.Context, _ call, a stack) ([]dev.Plan, error) {
			return dev.Stack(ctx, a.Targets)
		}),
		connected("branch.plan", "Inspect the current branch, publisher, remote revision and pre-push hook before a push.", "{}", inspect, func(ctx context.Context, _ call, _ empty) (dev.Plan, error) {
			return dev.PreparePush(ctx)
		}),
		connected("ci.log", "Read a bounded, redacted log for a failed GitHub Actions job on the selected PR revision.", "Target PR URL, Head SHA, Job URL", inspect, func(ctx context.Context, _ call, a log) (string, error) {
			return dev.FailedLog(ctx, a.Target, a.Head, a.Job)
		}),
		bind("issue.capabilities", "List issue sources, supported actions and comment audiences.", "{}", read, func(context.Context, call, empty) (map[string]dev.IssueCapability, error) {
			return dev.IssueCapabilities(), nil
		}),
		connected("issue.search", "Search issues in a supported service.", "Source (github-issue, jira, linear), Query, Limit? (1-50)", inspect, func(ctx context.Context, _ call, a search) (dev.Result, error) {
			if a.Limit == 0 {
				a.Limit = 10
			}
			return dev.IssueRead(ctx, "search", a.Source, "", a.Query, a.Limit)
		}),
		connected("issue.read", "Read one issue from a supported service.", "Source, Target URL", inspect, func(ctx context.Context, _ call, a issue) (dev.Result, error) {
			return dev.IssueRead(ctx, "get", a.Source, a.Target, "", 1)
		}),
		connected("issue.plan", "Preview an issue write including actor, visibility, revision and available transitions.", "Source, Target, Action (create/comment/transition), Title?, Body?, Visibility?, Transition?, IssueType?", inspect, func(ctx context.Context, _ call, a dev.IssueDraft) (dev.IssuePlan, error) {
			return dev.PrepareIssue(ctx, a)
		}),
	}
	for _, action := range []string{"create", "comment", "transition"} {
		ops = append(ops, connected("issue."+action, "Publish the verified issue "+action+" to the selected service.", "Plan (complete issue.plan result), Visibility, Transition?", write, func(ctx context.Context, c call, a confirmed) (string, error) {
			if action != "create" {
				if err := checkWrite(ctx, c, a.Plan.Draft.Source, a.Plan.Draft.Target); err != nil {
					return "", err
				}
			}
			return (dev.Ledger{Root: c.Root, Key: c.Key}).Issue(ctx, action, a.Plan, a.Visibility, a.Transition)
		}))
	}
	for _, action := range []string{"push", "create-pr", "edit", "ready", "comment", "reply", "approve", "request-changes", "review", "update-branch", "merge", "queue", "rerun"} {
		name := "pull." + action
		args := "plan (complete pull.plan result), title?, body?, reply_to? number, method? merge/squash/rebase, stack? from pull.stack"
		if action == "push" {
			name = "branch.push"
			args = "plan from branch.plan. Pushing may run the verified pre-push hook"
		}
		if action == "rerun" {
			name = "ci.rerun"
			args = "plan from pull.plan, job URL, reason"
		}
		ops = append(ops, connected(name, "Publish GitHub operation "+action+" with a fresh account and revision check.", args, write, func(ctx context.Context, c call, a dev.Publication) (string, error) {
			if a.Action != "" && a.Action != action || action != "push" && action != "create-pr" && a.Plan.Source != "github-pr" {
				return "", errors.New("plan and operation do not match")
			}
			if action != "push" && action != "create-pr" {
				if err := checkWrite(ctx, c, a.Plan.Source, a.Plan.Target); err != nil {
					return "", err
				}
			}
			a.Action = action
			return (dev.Ledger{Root: c.Root, Key: c.Key}).Publish(ctx, a)
		}))
	}
	return ops
}
