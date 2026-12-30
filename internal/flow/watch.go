package flow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/integration"
	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/resource"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

type LinkSpec struct {
	Provider, Thread, Source, Target string
	Position                         int
	ReviewOnly                       bool
}
type LinkInput struct {
	Source, Target string
	Position       int
	ReviewOnly     bool
	Rev            int64
}
type Link struct {
	WorkspaceID, RepositoryID, BaseCommit string `json:",omitempty"`
	LinkSpec
	ID, Host, Organization, Repository, Number string
	Rev                                        int64
}
type Watch struct {
	Link                                         Link
	ID, Status, Reason                           string
	Started, Updated, Next, Interval, Rev, Epoch int64
	Initial, Current                             integration.PullStatus
	Pending                                      []string `json:",omitempty"`
	Ticket, LastRun, Directory, Project, Driver  string   `json:",omitempty"`
	Failures, Notifications, Comments            int
}

func link(q LinkSpec) (Link, error) {
	var x Link
	switch q.Source {
	case "github-pr", "github-issue", "linear", "jira", "bitbucket":
	default:
		return x, errors.New("unsupported issue or pull request source")
	}
	if q.Provider != "codex" && q.Provider != "claude-code" || !name.MatchString(q.Thread) || q.Position < 0 || q.Position > 4096 {
		return x, errors.New("invalid thread, profile or stack position")
	}
	if err := (resource.Reference{Source: q.Source, Target: q.Target}).Validate(); err != nil {
		return x, err
	}
	u, _ := url.Parse(q.Target)
	p := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	canonical := q.Target
	x = Link{LinkSpec: q, Host: u.Host, Organization: p[0], Number: p[len(p)-1]}
	switch q.Source {
	case "github-pr", "github-issue", "bitbucket":
		x.Repository = p[1]
		canonical = strings.ToLower(q.Target)
	case "linear":
		x.Number = p[2]
		canonical = "https://linear.app/" + strings.Join(p[:3], "/")
	case "jira":
		x.Organization = strings.TrimSuffix(u.Host, ".atlassian.net")
	}
	x.ID = journal.Hash([]string{q.Provider, q.Thread, q.Source, canonical})[:32]
	return x, nil
}
func (e *Engine) owner(provider, id string) (rt.Summary, error) {
	res, err := e.thread(provider, "status", id, rt.Request{})
	if err != nil {
		return rt.Summary{}, err
	}
	if len(res.Threads) != 1 || res.Threads[0].ID != id {
		return rt.Summary{}, errors.New("unexpected owner")
	}
	return res.Threads[0], nil
}
func (e *Engine) Attach(ctx context.Context, q LinkSpec, rev int64) (Link, error) {
	out, err := e.AttachBatch(ctx, q.Provider, q.Thread, []LinkInput{{Source: q.Source, Target: q.Target, Position: q.Position, ReviewOnly: q.ReviewOnly, Rev: rev}})
	if err != nil {
		return Link{}, err
	}
	return out[0], nil
}

// AttachBatch validates one owner and records every layer in one transaction.
// There is no partial stack if one of the caller's revisions was stale.
func (e *Engine) AttachBatch(ctx context.Context, provider, thread string, inputs []LinkInput) ([]Link, error) {
	if len(inputs) < 1 || len(inputs) > 64 {
		return nil, errors.New("expected 1–64 links")
	}
	links := make([]Link, len(inputs))
	seen := map[string]bool{}
	for i, in := range inputs {
		l, err := link(LinkSpec{Provider: provider, Thread: thread, Source: in.Source, Target: in.Target, Position: in.Position, ReviewOnly: in.ReviewOnly})
		if err != nil {
			return nil, err
		}
		if seen[l.ID] || in.Rev < 0 {
			return nil, errors.New("expected unique targets with nonnegative revisions")
		}
		links[i] = l
		seen[l.ID] = true
	}
	row, err := e.owner(provider, thread)
	if err != nil || row.Archived || row.Transferred || row.Deleted {
		return nil, errors.New("select a current conversation")
	}
	err = e.write(ctx, func(tx *journal.Tx) error {
		for i := range links {
			l := &links[i]
			var prev Link
			o, err := tx.Get("link", l.ID, &prev)
			if err == nil && prev.LinkSpec == l.LinkSpec {
				*l = prev
				continue
			}
			if err != nil && !errors.Is(err, missing) {
				return err
			}
			if inputs[i].Rev != o.Rev {
				return journal.Conflict
			}
			o.Kind, o.ID, o.Status = "link", l.ID, "linked"
			l.Rev = o.Rev + 1
			l.WorkspaceID, l.RepositoryID, l.BaseCommit = row.WorkspaceID, row.Repository, row.Base
			if err := tx.Save(o, l, "linked"); err != nil {
				return err
			}
			if l.ReviewOnly {
				var watch Watch
				obj, err := tx.Get("watch", l.ID, &watch)
				if err != nil && !errors.Is(err, missing) {
					return err
				}
				if err == nil && watch.Status == "watching" && !watch.Link.ReviewOnly {
					// Narrow a running watch immediately. Broadening the link
					// never broadens a watch that was started read-only.
					watch.Link = *l
					watch.Rev = obj.Rev + 1
					if err := tx.Save(obj, watch, "review-only"); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return links, nil
}

func (e *Engine) CheckTargetWrite(ctx context.Context, provider, thread, source, target string) error {
	l, err := link(LinkSpec{Provider: provider, Thread: thread, Source: source, Target: target})
	if err != nil {
		return err
	}
	var existing Link
	_, err = e.read(ctx).Get("link", l.ID, &existing)
	if err != nil && !errors.Is(err, missing) {
		return err
	}
	if existing.ReviewOnly {
		return errors.New("this conversation has a review-only link for the target")
	}
	return nil
}
func (e *Engine) Detach(ctx context.Context, id string, expected int64) error {
	return e.write(ctx, func(tx *journal.Tx) error {
		o, err := tx.Get("link", id, nil)
		if err != nil {
			return err
		}
		if o.Rev != expected {
			return journal.Conflict
		}
		return tx.Delete(o, "unlinked")
	})
}
func (e *Engine) Links(ctx context.Context, provider, id string) ([]Link, error) {
	rows, err := e.read(ctx).List("link")
	if err != nil {
		return nil, err
	}
	out := []Link{}
	for _, o := range rows {
		var v Link
		if err = journal.Decode(o.Body, &v); err != nil {
			return nil, err
		}
		if (provider == "" || provider == v.Provider) && (id == "" || id == v.Thread) {
			out = append(out, v)
		}
	}
	slices.SortStableFunc(out, func(a, b Link) int { return cmp.Compare(a.Position, b.Position) })
	return out, nil
}

func (w *Watch) save(tx *journal.Tx, o journal.Object, action string) error {
	o.Kind, o.ID, o.Status, o.Due = "watch", w.ID, w.Status, w.Next
	if w.Status != "watching" {
		o.Due = 0
		w.Next = 0
	}
	w.Updated, w.Rev = tx.Now, o.Rev+1
	return tx.Save(o, w, action)
}
func (w *Watch) stop(reason string) {
	w.Status, w.Reason, w.Pending, w.Ticket = "stopped", reason, nil, ""
}
func (e *Engine) Watch(ctx context.Context, id string) (Watch, error) {
	var w Watch
	_, err := e.read(ctx).Get("watch", id, &w)
	return w, err
}
func (e *Engine) StartWatch(ctx context.Context, id string, interval int64) (Watch, error) {
	var l Link
	var w Watch
	if err := e.policy(false); err != nil {
		return w, err
	}
	if interval == 0 {
		interval = 120000
	}
	if interval < 10000 || interval > 3600000 {
		return w, errors.New("poll interval must be 10 seconds to one hour")
	}
	view := e.read(ctx)
	binding, err := view.Get("link", id, &l)
	if err != nil || l.Source != "github-pr" {
		return w, errors.New("select a GitHub PR link")
	}
	owner, err := e.owner(l.Provider, l.Thread)
	if err != nil || owner.ParentID != "" || owner.Archived || owner.Settled || owner.Transferred || owner.ReviewID != "" || owner.TaskID != "" {
		return w, errors.New("only an active parent conversation can watch")
	}
	snap, err := e.Snapshot(ctx, l.Target)
	if err != nil {
		return w, err
	}
	if snap.State != "OPEN" || snap.URL != l.Target || snap.Head == "" || snap.Actor == "" {
		return w, errors.New("an open pull request and account are required")
	}
	err = e.write(ctx, func(tx *journal.Tx) error {
		now, err := tx.Get("link", id, nil)
		if err != nil || now.Rev != binding.Rev {
			return journal.Conflict
		}
		o, err := tx.Get("watch", id, &w)
		if err == nil && w.Status == "watching" {
			return errors.New("already watching")
		}
		if err != nil && !errors.Is(err, missing) {
			return err
		}
		w = Watch{Link: l, ID: id, Interval: interval, Initial: snap, Current: snap, Status: "watching", Started: tx.Now, Next: tx.Now + interval, Epoch: owner.WakeEpoch, Directory: owner.Directory, Project: owner.Project, Driver: owner.Driver}
		return w.save(tx, o, "watching")
	})
	return w, err
}
func (e *Engine) StopWatch(ctx context.Context, id string, expected int64) (Watch, error) {
	var w Watch
	err := e.write(ctx, func(tx *journal.Tx) error {
		o, err := tx.Get("watch", id, &w)
		if err != nil {
			return err
		}
		if o.Rev != expected {
			return journal.Conflict
		}
		w.stop("manual")
		return w.save(tx, o, "stopped")
	})
	return w, err
}

func changes(before, after integration.PullStatus) []string {
	var out []string
	head := before.Head != after.Head
	if head {
		out = append(out, "head changed")
	}
	if after.State != "OPEN" && after.State != before.State {
		out = append(out, "pull request "+strings.ToLower(after.State))
	}
	if after.Failed && (head || !before.Failed || after.Checks != before.Checks) {
		out = append(out, "checks failed")
	}
	if after.Waiting && (head || !before.Waiting) {
		out = append(out, "maintainer approval required")
	}
	if after.RequiredPassed && (head || !before.RequiredPassed) {
		out = append(out, "required checks passed")
	}
	if after.Conflict && (head || !before.Conflict) {
		out = append(out, "merge conflict")
	}
	if !after.Queued && before.Queued {
		out = append(out, "left merge queue")
	}
	if after.Reviews != before.Reviews || after.Review != before.Review {
		out = append(out, "review changed")
	}
	if after.Comments != before.Comments {
		out = append(out, "discussion changed")
	}
	return out
}

func (e *Engine) watchOwner(w Watch) (rt.Summary, string) {
	row, err := e.owner(w.Link.Provider, w.Link.Thread)
	switch {
	case err != nil:
		return row, "parent unavailable"
	case row.Archived:
		return row, "parent archived"
	case row.Settled:
		return row, "parent settled"
	case row.Transferred:
		return row, "parent transferred"
	case row.Status == turn.Interrupted || row.Status == turn.Stopping || row.WakeEpoch != w.Epoch:
		return row, "parent stopped or session changed"
	case row.Directory != w.Directory || row.Project != w.Project || row.Driver != w.Driver || row.ParentID != "":
		return row, "owner changed"
	}
	return row, ""
}

func (w *Watch) acknowledged(res rt.Response) bool {
	if res.Route != "send" || res.ID != w.Link.Thread || res.RunID == "" {
		return false
	}
	if len(w.Pending) == 1 && w.Pending[0] == "discussion changed" {
		w.Comments++
	} else {
		w.Comments = 0
	}
	w.Notifications++
	w.LastRun, w.Pending, w.Ticket, w.Reason = res.RunID, nil, "", ""
	if w.Current.State != "OPEN" {
		w.stop("pull request " + strings.ToLower(w.Current.State))
	} else if w.Comments >= 10 || w.Notifications >= 100 {
		w.stop("notification limit reached")
	}
	return true
}

func (e *Engine) watchTick(ctx context.Context, id string) error {
	w, err := e.Watch(ctx, id)
	if err != nil || w.Status != "watching" || w.Next > e.Now() {
		return err
	}
	save := func(action string) error {
		return e.write(ctx, func(tx *journal.Tx) error { return w.save(tx, journal.Object{Rev: w.Rev}, action) })
	}
	stop := func(reason string) error { w.stop(reason); return save("stopped") }
	failed := func(reason string) error {
		w.Failures++
		w.Reason = reason
		if w.Failures >= 8 {
			return stop(reason + " (8 consecutive failures)")
		}
		w.Next = e.Now() + min(w.Interval*int64(w.Failures), 900000)
		return save("read-failure")
	}
	if e.policy(false) != nil {
		return stop("policy changed")
	}
	_, why := e.watchOwner(w)
	if why == "parent unavailable" {
		return failed(why)
	}
	if why != "" {
		return stop(why)
	}
	// A send can have succeeded without a reply. Resolve that ticket before
	// reading new events, even while the accepted parent turn is still active.
	if w.Ticket != "" {
		prev, lookupErr := e.thread(w.Link.Provider, "lookup", "", rt.Request{Options: rt.Options{Token: "watch/" + w.Ticket}})
		if lookupErr == nil {
			if !w.acknowledged(prev) {
				return stop("invalid delivery receipt")
			}
			w.Failures = 0
			if w.Status == "stopped" {
				return save("stopped")
			}
			if err = save("notified"); err != nil {
				return err
			}
		} else if prev.Error != "request not found" {
			return failed("cannot reconcile notification")
		}
	}
	snap, err := e.Snapshot(ctx, w.Link.Target)
	if err != nil {
		return failed("PR read failed")
	}
	if snap.Actor != w.Initial.Actor || snap.URL != w.Link.Target {
		return stop("GitHub account or target changed")
	}
	if snap.Head == "" {
		return failed("pull request head missing")
	}
	if w.Reason != "delivery unconfirmed" {
		w.Failures = 0
	}
	w.Reason = ""
	if w.Current.Head != snap.Head {
		w.Pending = nil
		w.Ticket = ""
	} else if len(w.Pending) > 0 {
		// While a parent is busy the same head can be rerun, queued again
		// or unblocked. A stale "passed" must never travel with the new result.
		prev := len(w.Pending)
		w.Pending = slices.DeleteFunc(w.Pending, func(event string) bool {
			switch event {
			case "checks failed":
				return !snap.Failed
			case "required checks passed":
				return !snap.RequiredPassed
			case "maintainer approval required":
				return !snap.Waiting
			case "merge conflict":
				return !snap.Conflict
			case "left merge queue":
				return snap.Queued
			}
			return false
		})
		if len(w.Pending) != prev {
			w.Ticket = ""
			if len(w.Pending) > 0 {
				w.Ticket = journal.ID()
			}
		}
	}
	events := changes(w.Current, snap)
	if len(events) > 0 {
		for _, event := range events {
			if !slices.Contains(w.Pending, event) {
				w.Pending = append(w.Pending, event)
			}
		}
		w.Ticket = journal.ID()
	}
	w.Current = snap
	w.Next = e.Now() + w.Interval
	if len(w.Pending) == 0 {
		w.Failures = 0
		if snap.State != "OPEN" {
			return stop("pull request closed")
		}
		return save("")
	}
	// Freeze the observation before attempting any provider effect. A replay
	// of a lost acknowledgement uses the same ticket and canonical message.
	if err = save("observed"); err != nil {
		return err
	}
	if w.Notifications >= 100 || w.Comments >= 10 {
		return stop("notification limit reached")
	}
	owner, why := e.watchOwner(w)
	if why != "" {
		return stop(why)
	}
	if owner.Run != "" || owner.Queued > 0 || owner.NeedInput || owner.ActiveChildren > 0 || owner.UnreadReports > 0 || owner.Status == turn.Failed || owner.Status == turn.Disconnected {
		if snap.State != "OPEN" {
			return stop("pull request closed while parent busy")
		}
		return nil
	}
	fresh, err := e.Watch(ctx, w.ID)
	if err != nil || fresh.Rev != w.Rev || fresh.Status != "watching" || ctx.Err() != nil {
		return journal.Conflict
	}
	token := "watch/" + w.Ticket
	res, err := e.thread(w.Link.Provider, "lookup", "", rt.Request{Options: rt.Options{Token: token}})
	if err != nil && res.Error == "request not found" {
		prompt := fmt.Sprintf("PR observation for %s at head %s: %s. Check current evidence. This is not authorization to publish or merge.", w.Link.Target, w.Current.Head, strings.Join(w.Pending, ", "))
		if w.Link.ReviewOnly {
			prompt += " Keep this a read-only review."
		}
		var plan *bool
		if w.Link.ReviewOnly {
			required := true
			plan = &required
		}
		res, err = e.thread(w.Link.Provider, "send", w.Link.Thread, rt.Request{Plan: plan, Options: rt.Options{Cause: "watch", Token: token, Expected: cmp.Or(owner.Result, owner.ID), ExpectedEpoch: &w.Epoch, Route: "send"}, Prompt: prompt})
	}
	if err != nil || !w.acknowledged(res) {
		return failed("delivery unconfirmed")
	}
	w.Failures = 0
	if w.Status == "stopped" {
		return save("stopped")
	}
	return save("notified")
}

func (w Watch) health() string {
	s := w.Current
	if s.Failed {
		return "CI failed"
	}
	if s.Waiting {
		return "approval pending"
	}
	if s.Conflict {
		return "conflict"
	}
	if s.Queued {
		return "merge queue"
	}
	if s.Draft {
		return "draft"
	}
	if s.Review != "" {
		return strings.ToLower(strings.ReplaceAll(s.Review, "_", " "))
	}
	if s.Total > 0 {
		return "CI " + strconv.Itoa(s.Passed) + "/" + strconv.Itoa(s.Total)
	}
	return strings.ToLower(s.State)
}
