package flow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/gateway"
	"github.com/ttak0422/mimori/v2/internal/journal"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

type TransferSpec struct {
	Provider, Thread, Machine, Repository string
	Summary                               string `json:",omitempty"`
}
type TransferCheckout struct {
	rt.TransferPart
	Origin, Head, Relative string
}
type TransferPlan struct {
	Provider, Thread, Machine, Environment, Project, Driver string
	Destination                                             gateway.Repository
	Candidates                                              []gateway.Repository `json:",omitempty"`
	Plan, SummaryOnly                                       bool
	Turns, Omitted, Bytes                                   int
	Sources                                                 []TransferCheckout
	Pause, Problems                                         []string `json:",omitempty"`
	SourceDigest, ContentDigest, Proof                      string
}
type Transfer struct {
	TransferPlan
	ID, Status, Reason, DestinationThread string
	Rev, Created, Updated                 int64
}

func (e *Engine) Transfer(ctx context.Context, id string) (Transfer, error) {
	var t Transfer
	_, err := e.read(ctx).Get("transfer", id, &t)
	return t, err
}
func (e *Engine) Transfers(ctx context.Context) ([]Transfer, error) {
	rows := []Transfer{}
	objects, err := e.read(ctx).List("transfer")
	if err != nil {
		return nil, err
	}
	for _, o := range objects {
		var t Transfer
		if err = journal.Decode(o.Body, &t); err != nil {
			return nil, err
		}
		rows = append(rows, t)
	}
	return rows, nil
}
func (t *Transfer) save(tx *journal.Tx, status, reason string) error {
	x := *t
	x.Rev++
	x.Updated = tx.Now
	x.Status, x.Reason = status, reason
	if err := tx.Save(journal.Object{Kind: "transfer", ID: t.ID, Rev: t.Rev, Status: status}, x, status); err != nil {
		return err
	}
	*t = x
	return nil
}
func (p TransferPlan) parts() map[string]bool {
	ids := map[string]bool{}
	for _, s := range p.Sources {
		ids[s.ID] = true
	}
	return ids
}

// Find direct and nested workflow references. A transfer never cancels
// arbitrary code steps or other people's work to make a source eligible.
func (p *TransferPlan) bindings(tx *journal.Tx, commit bool) error {
	ids := p.parts()
	belongs := func(provider, thread string) bool { return p.Provider == provider && ids[thread] }
	known := map[string]bool{}
	var depends func(string, string, int) (bool, error)
	depends = func(def, ver string, depth int) (bool, error) {
		if depth > 8 {
			return false, errors.New("invalid nested workflow")
		}
		id := definitionID(def, ver)
		if v, ok := known[id]; ok {
			return v, nil
		}
		d, err := loadDefinition(tx, def, ver)
		if err != nil {
			return false, err
		}
		for _, step := range d.Definition.Steps {
			matched := step.Target != nil && belongs(step.Target.Provider, step.Target.Thread)
			if step.Kind == "child" {
				if matched, err = depends(step.Definition, step.Version, depth+1); err != nil {
					return false, err
				}
			}
			if matched {
				known[id] = true
				return true, nil
			}
		}
		known[id] = false
		return false, nil
	}
	for _, kind := range []string{"schedule", "watch", "run", "remote"} {
		records, err := tx.List(kind)
		if err != nil {
			return err
		}
		for _, o := range records {
			if terminal(o.Status) && kind != "remote" {
				continue
			}
			switch kind {
			case "schedule":
				var t timer
				if err = journal.Decode(o.Body, &t); err != nil {
					return err
				}
				if t.Status != "enabled" {
					continue
				}
				matches, err := depends(t.Workflow, t.Edition, 0)
				if err != nil {
					return err
				}
				if !matches {
					continue
				}
				p.Pause = append(p.Pause, "schedule/"+t.ID)
				if commit {
					t.Status, t.Reason, t.Next = "paused", "target conversation transferred", 0
					if err = t.save(tx, o, "transferred"); err != nil {
						return err
					}
				}
			case "watch":
				var w Watch
				if err = journal.Decode(o.Body, &w); err != nil {
					return err
				}
				if w.Status == "stopped" || !belongs(w.Link.Provider, w.Link.Thread) {
					continue
				}
				p.Pause = append(p.Pause, "watch/"+w.ID)
				if commit {
					w.stop("conversation transferred")
					if err = w.save(tx, o, "transferred"); err != nil {
						return err
					}
				}
			case "remote":
				var t remoteTask
				if err = journal.Decode(o.Body, &t); err != nil {
					return err
				}
				if belongs(t.Provider, t.Thread) && (!terminal(t.Status) || t.Delivering) {
					p.Problems = append(p.Problems, "resolve remote task "+t.ID)
				}
			case "run":
				var r Run
				if err = journal.Decode(o.Body, &r); err != nil {
					return err
				}
				matched, err := depends(r.Definition, r.Version, 0)
				if err != nil {
					return err
				}
				for _, n := range r.Nodes {
					if ids[n.Thread] {
						matched = true
					}
				}
				if matched {
					p.Problems = append(p.Problems, "finish workflow "+r.ID)
				}
			}
		}
	}
	slices.Sort(p.Pause)
	return nil
}

func (p TransferPlan) packet(action, key string) gateway.Request {
	return gateway.Request{Operation: "transfer-" + action, Key: key, Repository: p.Destination.ID, MoveOrigin: p.Destination.Origin, MoveRelative: p.Sources[0].Relative, MoveBranch: p.Destination.Branch, Head: p.Destination.Head, Expected: p.ContentDigest}
}
func (p *TransferPlan) check(ctx context.Context, e *Engine, v *rt.TransferView) error {
	p.Pause = nil
	p.Sources = nil
	p.Problems = slices.Clone(v.Problems)
	if len(v.Parts) == 0 || v.Parts[0].ID != p.Thread || v.Data.Thread != p.Thread {
		return errors.New("missing source inventory")
	}
	p.SourceDigest, p.ContentDigest = v.Digest, journal.Hash(v.Data)
	p.Turns, p.Omitted, p.Bytes = len(v.Data.Turns), v.Omitted, v.Bytes
	locations := map[string]workspace.Location{}
	for _, part := range v.Parts {
		s := TransferCheckout{TransferPart: part}
		l, ok := locations[part.Cwd]
		if !ok {
			var err error
			l, err = workspace.CheckTransfer(ctx, part.Cwd)
			if err != nil {
				p.Problems = append(p.Problems, part.ID+": "+err.Error())
			} else {
				locations[part.Cwd] = l
			}
		}
		if l.Identity != part.Directory && part.Directory != "" || part.Repository != "" && l.Repository != part.Repository || part.Branch != "" && part.Branch != l.Branch {
			p.Problems = append(p.Problems, part.ID+": workspace identity or branch changed")
		}
		if l.Path != "" {
			real, err := filepath.EvalSymlinks(part.Cwd)
			rel, relErr := filepath.Rel(l.Path, real)
			if err != nil || relErr != nil || !filepath.IsLocal(rel) {
				p.Problems = append(p.Problems, part.ID+": cannot locate source directory")
			} else {
				s.Relative = rel
			}
		}
		s.Head, s.Branch, s.Origin = l.Head, l.Branch, workspace.Origin(ctx, part.Cwd)
		p.Sources = append(p.Sources, s)
	}
	return p.bindings(e.read(ctx), false)
}
func (e *Engine) InspectTransfer(ctx context.Context, q TransferSpec) (TransferPlan, error) {
	p := TransferPlan{Provider: q.Provider, Thread: q.Thread, Machine: q.Machine, SummaryOnly: q.Summary != ""}
	if q.Provider != "codex" && q.Provider != "claude-code" || !name.MatchString(q.Thread) || len(q.Summary) > 16384 {
		return p, errors.New("specify a source provider, thread, and optional short summary")
	}
	m, err := e.Probe(ctx, q.Machine)
	if err != nil {
		return p, err
	}
	g := m.Info.Grant
	if m.Status != "connected" || !g.AllowTransfer || !g.History || g.Scope == "read" {
		return p, access.ErrDenied
	}
	p.Environment, p.Project, p.Driver = m.Info.Device.ID, g.Project, g.Provider
	row, err := e.thread(q.Provider, "transfer-inspect", q.Thread, rt.Request{Prompt: q.Summary})
	if err != nil {
		return p, err
	}
	if row.Transfer == nil {
		return p, gateway.ErrUnsupported
	}
	if err = p.check(ctx, e, row.Transfer); err != nil {
		return p, err
	}
	p.Plan = row.Transfer.Data.Plan || g.Scope == "plan"
	s := p.Sources[0]
	for _, r := range m.Info.Repositories {
		if s.Origin != "" && r.Origin == s.Origin && r.Head == s.Head && r.Branch == s.Branch {
			p.Candidates = append(p.Candidates, r)
			if r.ID == q.Repository {
				p.Destination = r
			}
		}
	}
	if len(p.Candidates) == 1 && q.Repository == "" {
		p.Destination = p.Candidates[0]
	}
	if p.Destination.ID == "" {
		p.Problems = append(p.Problems, "select one matching destination with the same origin, branch and commit")
	} else if len(p.Problems) == 0 {
		v, err := e.peer(ctx, q.Machine, p.packet("check", "inspect"))
		if err != nil {
			return p, fmt.Errorf("check destination checkout: %w", err)
		}
		if v.Status != "ready" {
			return p, gateway.ErrUnsupported
		}
	}
	if len(p.Problems) == 0 {
		p.Proof = journal.Hash(p)
	}
	return p, nil
}

func (e *Engine) StartTransfer(ctx context.Context, q TransferSpec, proof string, confirm bool) (Transfer, error) {
	var t Transfer
	if !confirm || proof == "" {
		return t, errors.New("confirm the proof returned by transfer inspect")
	}
	lease, err := state.Lock(filepath.Join(e.Root, "transfer.lock"))
	if err != nil {
		return t, err
	}
	defer lease.Close()
	p, err := e.InspectTransfer(ctx, q)
	if err != nil {
		return t, err
	}
	if p.Proof != proof || len(p.Problems) > 0 {
		return t, errors.New("transfer inventory changed. Run transfer inspect again")
	}
	t = Transfer{TransferPlan: p, ID: journal.ID(), Created: e.Now()}
	if err = e.write(ctx, func(tx *journal.Tx) error { return t.save(tx, "preparing", "source reservation pending") }); err != nil {
		return t, err
	}
	return e.move(ctx, t, false, q.Summary)
}

func (e *Engine) ResumeTransfer(ctx context.Context, id string, rev int64, abort bool, summary string) (Transfer, error) {
	lease, err := state.Lock(filepath.Join(e.Root, "transfer.lock"))
	if err != nil {
		return Transfer{}, err
	}
	defer lease.Close()
	t, err := e.Transfer(ctx, id)
	if err != nil {
		return Transfer{}, err
	}
	if t.Rev != rev || t.Status == "cancelled" || t.Status == "completed" {
		return t, journal.Conflict
	}
	return e.move(ctx, t, abort, summary)
}

// Phases survive both process exits and lost responses. Before any payload
// can leave the machine, persist "sending". From then on, only a durable
// receipt or a withdrawal tombstone from that receiver can release the lock.
func (e *Engine) move(ctx context.Context, t Transfer, abort bool, summary string) (Transfer, error) {
	persist := func(status, reason string) error {
		next := t
		err := e.write(ctx, func(tx *journal.Tx) error { return next.save(tx, status, reason) })
		if err == nil {
			t = next
		}
		return err
	}
	stop := func(cause error) (Transfer, error) {
		return t, fmt.Errorf("transfer %s (%s): %w", t.ID, t.Status, cause)
	}
	packet := func(action string) (gateway.Reply, error) { return e.peer(ctx, t.Machine, t.packet(action, t.ID)) }
	source := func(action string) (rt.Response, error) {
		q := rt.Request{Decision: t.ID, Options: rt.Options{Target: t.Environment, Reason: t.DestinationThread, Expected: t.SourceDigest}}
		if action == "freeze" {
			q.Prompt = summary
		}
		return e.thread(t.Provider, "transfer-"+action, t.Thread, q)
	}
	received := func(v gateway.Reply) error {
		if v.Status != "received" || len(v.ID) != 32 || !name.MatchString(v.ID) {
			return gateway.ErrUnavailable
		}
		t.DestinationThread = v.ID
		return persist("received", "destination accepted. Finalizing the source")
	}
	if abort && (t.Status == "preparing" || t.Status == "sending") {
		if err := persist(map[bool]string{true: "withdrawing", false: "returning"}[t.Status == "sending"], "return requested"); err != nil {
			return stop(err)
		}
	}
	if t.Status == "sending" {
		v, err := packet("lookup")
		if err == nil {
			if err = received(v); err != nil {
				return stop(err)
			}
		} else if !errors.Is(err, gateway.ErrNotFound) {
			return stop(err)
		}
	}
	if t.Status == "preparing" || t.Status == "sending" {
		if t.SummaryOnly != (summary != "") || len(summary) > 16384 {
			return stop(errors.New("provide the same approved summary, or abort"))
		}
		row, err := source("freeze")
		if err != nil {
			return stop(err)
		}
		if row.Transfer == nil || row.Transfer.Digest != t.SourceDigest || journal.Hash(row.Transfer.Data) != t.ContentDigest {
			return stop(gateway.ErrChanged)
		}
		p := t.TransferPlan
		p.Proof = ""
		if err = p.check(ctx, e, row.Transfer); err != nil {
			return stop(err)
		}
		if len(p.Problems) > 0 || journal.Hash(p) != t.Proof {
			if t.Status == "sending" {
				return stop(errors.New("source changed after the send attempt. Abort to confirm withdrawal"))
			}
			if err = persist("returning", "inventory changed before sending"); err != nil {
				return stop(err)
			}
		} else {
			if err = persist("sending", "destination receipt pending. Resume to look up the original request or abort to confirm withdrawal"); err != nil {
				return stop(err)
			}
			req := t.packet("receive", t.ID)
			req.Move = &row.Transfer.Data
			v, err := e.peer(ctx, t.Machine, req)
			if err == nil {
				if err = received(v); err != nil {
					return stop(err)
				}
			} else if errors.Is(err, gateway.ErrChanged) || errors.Is(err, access.ErrBudget) || errors.Is(err, gateway.ErrUnsupported) {
				if err = persist("withdrawing", "destination rejected the transfer"); err != nil {
					return stop(err)
				}
			} else {
				return stop(err)
			}
		}
	}
	if t.Status == "withdrawing" {
		v, err := packet("withdraw")
		if err != nil {
			return stop(err)
		}
		if v.Status == "withdrawn" && v.ID == "" {
			err = persist("returning", "confirmed absent at the destination")
		} else {
			err = received(v)
		}
		if err != nil {
			return stop(err)
		}
	}
	if t.Status == "returning" {
		owner, err := e.owner(t.Provider, t.Thread)
		if err != nil {
			return stop(err)
		}
		if owner.Transferred && owner.TransferID == t.ID {
			if _, err = source("abort"); err != nil {
				return stop(err)
			}
		}
		if err = persist("cancelled", cmp.Or(t.Reason, "nothing sent")); err != nil {
			return stop(err)
		}
		return t, nil
	}
	if t.Status != "received" || t.DestinationThread == "" {
		return stop(errors.New("inconsistent source reservation"))
	}
	if _, err := source("commit"); err != nil {
		return stop(err)
	}
	next := t
	err := e.write(ctx, func(tx *journal.Tx) error {
		p := t.TransferPlan
		p.Pause = nil
		if err := p.bindings(tx, true); err != nil {
			return err
		}
		next.Pause = p.Pause
		return next.save(tx, "completed", "source and descendants are read-only")
	})
	if err != nil {
		return stop(err)
	}
	return next, nil
}
