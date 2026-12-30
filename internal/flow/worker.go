package flow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ttak0422/mimori/v2/internal/gateway"
	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/state"
)

type pending struct {
	cancel context.CancelFunc
	done   chan outcome
	result *outcome
}
type polling struct {
	cancel context.CancelFunc
	done   chan error
}
type Worker struct {
	external map[string]*polling
	engine   *Engine
	lease    *os.File
	active   map[string]*pending
	ready    chan struct{}
	turns    sync.WaitGroup
}

func Acquire(e *Engine) (*Worker, error) {
	f, err := state.Lock(filepath.Join(e.Root, "coordinator.lock"))
	if err != nil {
		return nil, err
	}
	return &Worker{external: map[string]*polling{}, engine: e, lease: f, active: map[string]*pending{}, ready: make(chan struct{}, 1)}, nil
}
func (w *Worker) Close() {
	for _, job := range w.external {
		job.cancel()
	}
	for _, v := range w.active {
		v.cancel()
	}
	w.turns.Wait()
	_ = w.lease.Close()
}

func (w *Worker) dispatch(ctx context.Context, a effect) {
	c, cancel := context.WithCancel(ctx)
	p := &pending{cancel: cancel, done: make(chan outcome, 1)}
	w.active[a.key()] = p
	w.turns.Go(func() {
		defer cancel()
		p.done <- w.engine.perform(c, a)
		select {
		case w.ready <- struct{}{}:
		default:
		}
	})
}
func (w *Worker) drain(ctx context.Context) error {
	for key, x := range w.active {
		if x.result == nil {
			select {
			case v := <-x.done:
				x.result = &v
			default:
				continue
			}
		}
		// On disk full, keep the result in hand for the next tick. Losing the
		// worker instead falls back to durable receipt reconciliation.
		err := w.engine.write(ctx, func(tx *journal.Tx) error { return w.engine.commitResult(*x.result, tx) })
		if err != nil && !errors.Is(err, missing) && !errors.Is(err, journal.Conflict) {
			return err
		}
		x.cancel()
		delete(w.active, key)
	}
	return nil
}

func (w *Worker) Tick(ctx context.Context) error {
	for id, v := range w.external {
		select {
		case err := <-v.done:
			v.cancel()
			delete(w.external, id)
			if err != nil && !errors.Is(err, journal.Conflict) && !errors.Is(err, missing) && !errors.Is(err, context.Canceled) {
				return err
			}
		default:
		}
	}
	if err := w.drain(ctx); err != nil {
		return err
	}
	e := w.engine
	read := e.read(ctx)
	expired, err := read.Expired(128)
	if err != nil {
		return err
	}
	for _, o := range expired {
		if o.Kind != "signal" && o.Kind != "run" && o.Kind != "remote" {
			continue
		}
		if err = e.write(ctx, func(tx *journal.Tx) error {
			row, err := tx.Get(o.Kind, o.ID, nil)
			if errors.Is(err, missing) {
				return nil
			}
			if err != nil {
				return err
			}
			if row.Expires > tx.Now || row.Expires == 0 {
				return nil
			}
			if row.Kind == "remote" && !terminal(row.Status) {
				var t remoteTask
				if err := journal.Decode(row.Body, &t); err != nil {
					return err
				}
				if !t.Started || t.Delivering {
					return tx.Delete(row, "expired")
				}
				t.Request = gateway.Request{Key: t.Request.Key}
				t.Notify, t.Cancel, t.Expires, t.Next = false, true, 0, tx.Now
				t.Title, t.Reason, t.Status, t.Activity = "Expired remote request", "checking cancellation after expiry", "cancelling", ""
				t.Questions, t.Candidates = nil, nil
				last := t.Turns[len(t.Turns)-1]
				t.Turns = []RemoteTurn{{ID: last.ID, Run: last.Run, Status: "cancelling"}}
				return t.save(tx, "expired")
			}
			if row.Kind == "run" && !terminal(row.Status) {
				var r Run
				if err = journal.Decode(row.Body, &r); err != nil {
					return err
				}
				for key, n := range r.Nodes {
					if p := w.active[r.ID+"/"+key]; p != nil {
						p.cancel()
					}
					n.Output, n.Payload, n.Decisions, n.Question = nil, nil, nil, ""
				}
				r.Input, r.Output, r.Values = nil, nil, nil
				r.Status, r.Reason = "cancelling", "retention expired"
				// Preserve the IDs for bounded cancellation and no payload for
				// a stale or unreachable target.
				row.Status, row.Due, row.Expires = r.Status, tx.Now, 0
				return tx.Save(row, r, "expired")
			}
			return tx.Delete(row, "expired")
		}); err != nil {
			return err
		}
	}
	due, err := read.Due(256)
	if err != nil {
		return err
	}
	for _, entry := range due {
		if entry.Kind == "remote" {
			w.poll(ctx, entry, e.remoteTick)
			continue
		}
		if entry.Kind == "watch" {
			w.poll(ctx, entry, e.watchTick)
			continue
		}
		if entry.Kind == "schedule" {
			var t timer
			if err = journal.Decode(entry.Body, &t); err != nil {
				return err
			}
			if t.external() && t.Status == "enabled" && t.Next <= e.Now() {
				w.poll(ctx, entry, e.feed)
				continue
			}
			if err = w.tickSchedule(ctx, entry.ID); err != nil {
				return err
			}
			continue
		}
		if entry.Kind != "run" {
			continue
		}
		var effects []effect
		err = e.write(ctx, func(tx *journal.Tx) error {
			var r Run
			o, err := tx.Get("run", entry.ID, &r)
			if errors.Is(err, missing) {
				return nil
			}
			if err != nil {
				return err
			}
			if o.Due == 0 || o.Due > tx.Now || terminal(r.Status) {
				return nil
			}
			v, err := loadDefinition(tx, r.Definition, r.Version)
			if err != nil {
				r.Status, r.Reason = "paused", "pinned workflow version unavailable"
				return saveRun(tx, o, r, 0, "missing-version")
			}
			capacity, err := slots(tx)
			if err != nil {
				return err
			}
			effects, err = w.advance(tx, o, &r, v, capacity)
			return err
		})
		if err != nil {
			return err
		}
		for _, a := range effects {
			w.dispatch(ctx, a)
		}
	}
	return nil
}
func (w *Worker) Next(ctx context.Context) (int64, error) {
	return w.engine.read(ctx).Next()
}
func (w *Worker) Wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-w.ready:
	case <-ctx.Done():
	case <-t.C:
	}
}
