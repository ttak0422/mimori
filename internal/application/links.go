package application

import (
	"context"
	"errors"
	"slices"

	"github.com/ttak0422/mimori/v2/internal/flow"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

var outside = errors.New("operation is outside this conversation")

func ownLink(ctx context.Context, e *flow.Engine, c call, id string) error {
	xs, err := e.Links(ctx, c.Provider, c.Thread)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(xs, func(x flow.Link) bool { return x.ID == id }) {
		return outside
	}
	return nil
}

func (s service) links() rt.Application {
	type attach = flow.LinkInput
	type batch struct{ Links []flow.LinkInput }
	type watch struct {
		ID       string
		Interval int64
	}
	return rt.Application{
		inFlow(s, "link.list", "List this thread's linked pull requests and issues in stack order.", "{}", read, func(ctx context.Context, e *flow.Engine, c call, _ empty) ([]flow.Link, error) {
			return e.Links(ctx, c.Provider, c.Thread)
		}),
		inFlow(s, "link.add", "Link or update a pull request or issue in this conversation.", "Source (github-pr, github-issue, linear, jira, bitbucket), Target URL, Position?, ReviewOnly?, Rev? (required for changes)", write, func(ctx context.Context, e *flow.Engine, c call, a attach) (flow.Link, error) {
			return e.Attach(ctx, flow.LinkSpec{Provider: c.Provider, Thread: c.Thread, Source: a.Source, Target: a.Target, Position: a.Position, ReviewOnly: a.ReviewOnly}, a.Rev)
		}),
		inFlow(s, "link.batch", "Link a complete stack or set of issues atomically in this conversation.", "Links (1-64 entries with Source, Target, Position?, ReviewOnly?, Rev?)", write, func(ctx context.Context, e *flow.Engine, c call, a batch) ([]flow.Link, error) {
			return e.AttachBatch(ctx, c.Provider, c.Thread, a.Links)
		}),
		inFlow(s, "link.remove", "Remove a link from this conversation.", "ID, Rev from link.list", write, func(ctx context.Context, e *flow.Engine, c call, a revision) (string, error) {
			if err := ownLink(ctx, e, c, a.ID); err != nil {
				return "", err
			}
			return a.ID, e.Detach(ctx, a.ID, a.Rev)
		}),
		inFlow(s, "watch.start", "Monitor a linked GitHub pull request and resume this thread on changes.", "ID from link.list, Interval? (milliseconds, default 120000)", write, func(ctx context.Context, e *flow.Engine, c call, a watch) (flow.Watch, error) {
			if err := ownLink(ctx, e, c, a.ID); err != nil {
				return flow.Watch{}, err
			}
			return e.StartWatch(ctx, a.ID, a.Interval)
		}),
		inFlow(s, "watch.status", "Read a PR watch, its baseline and pending updates.", "ID from link.list", read, func(ctx context.Context, e *flow.Engine, c call, a byID) (flow.Watch, error) {
			return watchOf(ctx, e, c, a.ID)
		}),
		inFlow(s, "watch.stop", "Stop a PR watch owned by this thread.", "ID, Rev from watch.status", write, func(ctx context.Context, e *flow.Engine, c call, a revision) (flow.Watch, error) {
			if _, err := watchOf(ctx, e, c, a.ID); err != nil {
				return flow.Watch{}, err
			}
			return e.StopWatch(ctx, a.ID, a.Rev)
		}),
	}
}
func watchOf(ctx context.Context, e *flow.Engine, c call, id string) (flow.Watch, error) {
	w, err := e.Watch(ctx, id)
	if err != nil || w.Link.Thread != c.Thread || w.Link.Provider != c.Provider {
		return flow.Watch{}, outside
	}
	return w, nil
}
