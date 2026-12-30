package flow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/resource"
)

type ScheduleSpec struct {
	ID                          string
	Timing                      Timing
	Definition, Version, Prompt string          `json:",omitempty"`
	Target                      *Target         `json:",omitempty"`
	Returns, Input              json.RawMessage `json:",omitempty"`
	Settled                     bool            `json:",omitempty"`
	Timeout, Quiet, Retain      int64           `json:",omitempty"`
	Tags                        []string        `json:",omitempty"`
	Repository, Label           string          `json:",omitempty"`
	Filter                      *Condition      `json:",omitempty"`
	Coalesce                    int64           `json:",omitempty"`
}
type Schedule struct {
	ScheduleSpec
	Rev                         int64
	Status                      string
	Next, LastAt                int64    `json:",omitempty"`
	LastRun, LastResult, Reason string   `json:",omitempty"`
	Active                      []string `json:",omitempty"`
	Queued                      int      `json:",omitempty"`
}
type queuedEvent struct {
	Key, Subject   string
	Ready, Expires int64
	Data           json.RawMessage
}
type timer struct {
	Schedule
	Pending                    []queuedEvent `json:",omitempty"`
	Generation                 string
	Workflow, Edition          string
	Route                      string `json:",omitempty"`
	Highest                    int    `json:",omitempty"`
	Window, Accepted, Failures int64  `json:",omitempty"`
	Baseline                   bool   `json:",omitempty"`
}

func (t timer) due(now int64) int64 {
	var at int64
	if len(t.Active) > 0 {
		at = now + 1000
	}
	if t.Status == "enabled" {
		at = nextWake(at, t.Next)
		if len(t.Pending) > 0 {
			next := t.Pending[0].Ready
			if len(t.Active) > 0 && (t.Timing.Overlap != "parallel" || len(t.Active) >= 8) {
				next = max(next, now+1000)
			}
			at = nextWake(at, next)
		}
	}
	for _, p := range t.Pending {
		at = nextWake(at, p.Expires)
	}
	return at
}
func (t *timer) save(tx *journal.Tx, o journal.Object, action string) error {
	o.Kind, o.ID, o.Status, o.Due = "schedule", t.ID, t.Status, t.due(tx.Now)
	t.Queued, t.Rev = len(t.Pending), o.Rev+1
	return tx.Save(o, t, action)
}
func validateSchedule(q ScheduleSpec) error {
	if !name.MatchString(q.ID) || len(q.Tags) > 32 || slices.ContainsFunc(q.Tags, func(s string) bool { return !name.MatchString(s) }) || q.Retain < 0 || q.Retain > MaxRetention || q.Retain != 0 && q.Retain < 1000 {
		return errors.New("invalid schedule identity, tags or retention")
	}
	if err := q.Timing.check(); err != nil {
		return err
	}
	if len(q.Input) > 0 && validateValue(q.Input, 65536) != nil {
		return errors.New("invalid input")
	}
	if q.Timing.Kind == "issue" || q.Timing.Kind == "pull" {
		if _, err := resource.GitHubRepository(q.Repository); err != nil {
			return err
		}
		if len(q.Label) > 128 {
			return errors.New("invalid label")
		}
	} else if q.Repository != "" || q.Label != "" {
		return errors.New("repository and label require issue or pull events")
	}
	if q.Timing.Kind != "webhook" && (q.Filter != nil || q.Coalesce != 0) || q.Coalesce < 0 || q.Coalesce > 60000 {
		return errors.New("invalid webhook aggregation")
	}
	if q.Filter != nil && (q.Filter.From != "input" || len(q.Filter.Path) > 512 || validateValue(q.Filter.Equals, 4096) != nil) {
		return errors.New("expected input filter")
	}
	if q.Definition == "" {
		if q.Version != "" || q.Target == nil || !text(q.Prompt, 48000) {
			return errors.New("expected a configured workflow or agent prompt")
		}
		if q.Target.Thread != "" && q.Timing.Overlap == "parallel" {
			return errors.New("parallel runs require new threads")
		}
	} else if !name.MatchString(q.Definition) || !name.MatchString(q.Version) || q.Prompt != "" || q.Target != nil || len(q.Returns) != 0 || q.Quiet != 0 || q.Settled || q.Timeout != 0 {
		return errors.New("specify a pinned workflow or a single agent")
	}
	return nil
}
func (e *Engine) PutSchedule(ctx context.Context, q ScheduleSpec, expected int64) (Schedule, error) {
	var x timer
	if err := validateSchedule(q); err != nil {
		return x.Schedule, err
	}
	if err := e.policy(false); err != nil {
		return x.Schedule, err
	}
	var oldRoute string
	err := e.write(ctx, func(tx *journal.Tx) error {
		o, err := tx.Get("schedule", q.ID, &x)
		if err != nil && !errors.Is(err, missing) {
			return err
		}
		if o.Rev != expected {
			return journal.Conflict
		}
		if len(x.Pending) > 0 {
			return errors.New("resolve pending deliveries before changing the target")
		}
		id := journal.ID()
		active := x.Status != "paused"
		if q.Timing.Kind != x.Timing.Kind || q.Repository != x.Repository || q.Label != x.Label {
			x.Highest = 0
			x.Baseline = false
			oldRoute, x.Route = x.Route, ""
		}
		x.ScheduleSpec, x.Generation, x.Workflow, x.Edition = q, id, q.Definition, q.Version
		if q.Definition == "" {
			d := Definition{Name: "schedule-" + id, Version: "1", Steps: []Step{{Kind: "agent", Name: "send", Prompt: q.Prompt, Target: q.Target, Returns: q.Returns, Settled: q.Settled, Quiet: q.Quiet, Timeout: q.Timeout}}}
			if err := d.check(); err != nil {
				return err
			}
			x.Workflow, x.Edition = d.Name, d.Version
			if err = tx.Save(journal.Object{Kind: "version", ID: definitionID(d.Name, d.Version), Status: "private"}, version{Definition: d, Created: tx.Now}, "bound"); err != nil {
				return err
			}
		} else {
			if _, err = loadDefinition(tx, q.Definition, q.Version); err != nil {
				return err
			}
			h, err := tx.Get("definition", q.Definition, nil)
			if err != nil || h.Status != "enabled" {
				return errors.New("disabled workflow")
			}
		}
		x.Next = q.Timing.next(tx.Now, 0)
		if t := q.Timing.Kind; t == "issue" || t == "pull" {
			x.Next = tx.Now
		}
		if active {
			x.Status, x.Reason = "enabled", ""
		}
		return x.save(tx, o, "configured")
	})
	if err == nil && oldRoute != "" {
		_ = os.Remove(e.secretPath(oldRoute))
	}
	return x.Schedule, err
}

func (e *Engine) Schedule(ctx context.Context, id string) (Schedule, error) {
	var x timer
	_, err := e.read(ctx).Get("schedule", id, &x)
	return x.Schedule, err
}
func (e *Engine) ManageSchedule(ctx context.Context, action string, c Control, rev int64) (Schedule, error) {
	var x timer
	var drop string
	err := e.write(ctx, func(tx *journal.Tx) error {
		o, err := tx.Get("schedule", c.ID, &x)
		if err != nil {
			return err
		}
		if action == "run" {
			key, prior, err := tx.Reserve("schedule-run", c.Key, []any{c.ID, c.Value}, "schedule", journal.ID())
			if err != nil || prior {
				return err
			}
			if rev != 0 && rev != o.Rev {
				return journal.Conflict
			}
			if x.Status == "paused" || len(x.Pending) >= 32 {
				return errors.New("schedule paused or at capacity")
			}
			x.Status = "enabled"
			x.Pending = append(x.Pending, x.event(tx.Now, key, "manual", c.Value))
		} else {
			if rev == 0 || rev != o.Rev {
				return journal.Conflict
			}
			switch action {
			case "pause":
				x.Status, x.Reason = "paused", "manual pause"
			case "resume":
				if x.Status != "paused" {
					return errors.New("schedule is not paused")
				}
				if x.Next != 0 && x.Next <= tx.Now && x.Timing.Missed == "skip" {
					x.Next = x.Timing.next(tx.Now, x.Next)
					if x.Timing.Kind == "issue" || x.Timing.Kind == "pull" {
						x.Next = tx.Now
						x.Baseline = false
					}
				}
				x.Status, x.Reason, x.Failures = "enabled", "", 0
			case "delete":
				if len(x.Active) > 0 {
					return errors.New("finish or cancel active runs before deleting a schedule")
				}
				drop = x.Route
				if x.Definition == "" {
					if prior, err := tx.Get("version", definitionID(x.Workflow, x.Edition), nil); err == nil {
						if err = tx.Delete(prior, "removed"); err != nil {
							return err
						}
					}
				}
				x.Status = "deleted"
				return tx.Delete(o, "deleted")
			default:
				return errors.New("unknown schedule operation")
			}
		}
		return x.save(tx, o, action)
	})
	if err == nil && drop != "" {
		_ = os.Remove(e.secretPath(drop))
	}
	return x.Schedule, err
}

func (t timer) event(now int64, key, subject string, value json.RawMessage) queuedEvent {
	if len(value) == 0 {
		value = t.Input
	}
	return queuedEvent{Key: key, Subject: subject, Data: value, Ready: now, Expires: now + cmp.Or(t.Retain, Day)}
}
func scheduleRun(tx *journal.Tx, t *timer, p queuedEvent) (Run, error) {
	q := Start{Definition: t.Workflow, Version: t.Edition, Key: p.Key, Input: p.Data, Expires: p.Expires, Tags: t.Tags, Subject: p.Subject}
	source := "schedule/" + t.ID
	if t.Definition != "" {
		return start(tx, q, source, "", "")
	}
	id, replay, err := tx.Reserve("schedule:"+t.ID, p.Key, []any{t.Generation, p.Subject, p.Data}, "run", journal.ID())
	if err != nil {
		return Run{}, err
	}
	if replay {
		var r Run
		_, err = tx.Get("run", id, &r)
		return r, err
	}
	d, err := loadDefinition(tx, q.Definition, q.Version)
	if err != nil {
		return Run{}, err
	}
	return initRun(tx, id, q, source, "", "", d.Definition)
}

func (w *Worker) tickSchedule(ctx context.Context, id string) error {
	e := w.engine
	denied := e.policy(false) != nil
	return e.write(ctx, func(tx *journal.Tx) error {
		var t timer
		o, err := tx.Get("schedule", id, &t)
		if errors.Is(err, missing) {
			return nil
		}
		if err != nil {
			return err
		}
		if o.Due == 0 || o.Due > tx.Now {
			return nil
		}
		act := ""
		t.Pending = slices.DeleteFunc(t.Pending, func(p queuedEvent) bool { return p.Expires <= tx.Now })
		active := []string{}
		for _, key := range t.Active {
			var r Run
			_, err := tx.Get("run", key, &r)
			if err != nil && !errors.Is(err, missing) {
				return err
			}
			if err == nil && !terminal(r.Status) {
				active = append(active, key)
			}
			if key == t.LastRun && t.LastResult != r.Status {
				t.LastResult = cmp.Or(r.Status, "expired")
				act = "result"
			}
		}
		t.Active = active
		if denied {
			t.Status, t.Reason, act = "paused", "policy disabled scheduling", "disabled"
		}
		if t.Status == "enabled" {
			if t.Next > 0 && t.Next <= tx.Now && !slices.Contains([]string{"issue", "pull"}, t.Timing.Kind) {
				slot := t.Next
				t.Next = t.Timing.next(tx.Now, slot)
				switch {
				case t.Timing.Missed == "skip" && tx.Now-slot > 60000:
					t.Reason, act = "missed trigger skipped", "skipped"
				case len(t.Active) > 0 && t.Timing.Overlap == "skip":
					t.Reason, act = "overlap skipped", "skipped"
				case len(t.Pending) >= 32:
					t.Reason, act = "pending limit reached", "skipped"
				default:
					t.Pending = append(t.Pending, t.event(tx.Now, fmt.Sprintf("%s-%d", t.Generation, slot), "timer", nil))
					act = "queued"
				}
			}
			if len(t.Pending) > 0 && t.Pending[0].Ready <= tx.Now && (len(t.Active) == 0 || t.Timing.Overlap == "parallel" && len(t.Active) < 8) {
				p := t.Pending[0]
				run, err := scheduleRun(tx, &t, p)
				if err != nil {
					t.Status, t.Reason = "paused", "check pinned workflow, input schema and policy"
					return t.save(tx, o, "paused")
				}
				t.Pending = t.Pending[1:]
				t.LastRun, t.LastAt, t.LastResult = run.ID, tx.Now, run.Status
				t.Active = append(t.Active, run.ID)
				t.Reason, act = "", "started"
			}
			if t.Timing.Kind == "once" && t.Next == 0 && len(t.Pending) == 0 && len(t.Active) == 0 {
				t.Status, act = "done", "finished"
			}
		}
		return t.save(tx, o, act)
	})
}
func (t timer) external() bool {
	return strings.EqualFold(t.Timing.Kind, "issue") || t.Timing.Kind == "pull"
}
