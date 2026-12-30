package flow

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/ttak0422/mimori/v2/internal/integration"
	"github.com/ttak0422/mimori/v2/internal/journal"
)

// Long reads, including a stalled forge, cannot hold the write transaction
// or the coordinator loop. At most one lookup per destination can be live.
func (w *Worker) poll(parent context.Context, o journal.Object, fn func(context.Context, string) error) {
	key := o.Kind + "/" + o.ID
	if w.external[key] != nil || len(w.external) >= 4 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 40*time.Second)
	job := &polling{cancel: cancel, done: make(chan error, 1)}
	w.external[key] = job
	w.turns.Go(func() {
		defer cancel()
		job.done <- fn(ctx, o.ID)
		select {
		case w.ready <- struct{}{}:
		default:
		}
	})
}

func (e *Engine) feed(ctx context.Context, id string) error {
	var x timer
	o, err := e.read(ctx).Get("schedule", id, &x)
	if err != nil || !x.external() || x.Status != "enabled" || x.Next > e.Now() {
		return err
	}
	if e.policy(false) != nil {
		return e.write(ctx, func(tx *journal.Tx) error {
			x.Status, x.Reason = "paused", "scheduling is disabled"
			return x.save(tx, o, "paused")
		})
	}
	page, readErr := e.Recent(ctx, x.Repository)
	// Numbers are allocated across issues and PRs in a repository. Fetch
	// both kinds, mark the initial high watermark, and never feed old prose.
	slices.SortFunc(page, func(a, b integration.NewItem) int { return a.Number - b.Number })
	return e.write(ctx, func(tx *journal.Tx) error {
		x.Next = tx.Now + 120000
		if readErr != nil {
			x.Failures++
			x.Reason = "source read failed"
			if x.Failures >= 8 {
				x.Status = "paused"
			}
			return x.save(tx, o, "unavailable")
		}
		x.Failures, x.Reason = 0, ""
		if x.Baseline && len(page) >= 100 && page[0].Number > x.Highest+1 {
			x.Status, x.Reason = "paused", "source gap, reconcile older items first"
			return x.save(tx, o, "gap")
		}
		action := ""
		for _, item := range page {
			if item.Number <= x.Highest {
				continue
			}
			if x.Baseline && item.Kind == x.Timing.Kind && (x.Label == "" || slices.Contains(item.Labels, x.Label)) {
				if len(x.Pending) >= 32 {
					x.Status, x.Reason = "paused", "incoming queue full"
					break
				}
				key := x.Generation + "/" + strconv.Itoa(item.Number)
				if !name.MatchString(item.Kind) || item.URL == "" {
					return errors.New("invalid external event")
				}
				x.Pending = append(x.Pending, x.event(tx.Now, key, item.URL, encoded(map[string]any{"kind": item.Kind, "number": item.Number, "url": item.URL})))
				action = "received"
			}
			x.Highest = item.Number
		}
		if !x.Baseline {
			x.Baseline = true
			action = "baseline"
		}
		return x.save(tx, o, action)
	})
}
