package flow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/journal"
)

// The editor draws the dashboard. This read model contains no transcript,
// step inputs, command arguments, model output or webhook credentials.
type Entry struct {
	ID, Kind, Name, Status                                            string
	Rev                                                               int64
	Updated, Next                                                     int64  `json:",omitempty"`
	Provider, Thread, Run, Step, Reason, Target, Source, Head, Health string `json:",omitempty"`
	ReviewOnly                                                        bool   `json:",omitempty"`
	Pending, Position                                                 int    `json:",omitempty"`
}
type Board struct {
	Entries []Entry
	Service ServiceStatus
}

func (e *Engine) Dashboard(ctx context.Context) (Board, error) {
	tx := e.read(ctx)
	b := Board{Entries: []Entry{}}
	b.Service, _ = Service(e.Root, "status")
	for _, kind := range []string{"run", "schedule", "watch", "link", "goal", "remote", "machine", "transfer"} {
		os, err := tx.Recent(kind, []string{"completed", "failed", "cancelled", "skipped", "expired"}, 25)
		if err != nil {
			return Board{}, err
		}
		for i := len(os) - 1; i >= 0; i-- {
			o := os[i]
			item := Entry{Kind: o.Kind, ID: o.ID, Rev: o.Rev, Status: o.Status, Name: o.ID}
			switch kind {
			case "run":
				var r Run
				if err = journal.Decode(o.Body, &r); err != nil {
					return Board{}, err
				}
				s := r.summary(o)
				slices.Sort(s.Active)
				slices.Sort(s.Questions)
				item.Name, item.Updated, item.Reason, item.Step = r.Definition+" @"+r.Version, r.Updated, r.Reason, strings.Join(s.Active, ", ")
				item.Source = r.Source
				if len(s.Questions) > 0 {
					item.Pending = len(s.Questions)
					item.Step = strings.Join(s.Questions, ", ")
				}
				if v, err := loadDefinition(tx, r.Definition, r.Version); err == nil {
					for _, step := range v.Definition.Steps {
						n := r.Nodes[step.Name]
						if n != nil && step.Target != nil && n.Thread != "" {
							item.Provider, item.Thread, item.Run = step.Target.Provider, n.Thread, n.Run
							if !terminal(n.State) {
								break
							}
						}
					}
				}
			case "transfer":
				var t Transfer
				if err = journal.Decode(o.Body, &t); err != nil {
					return Board{}, err
				}
				item.Name, item.Provider, item.Thread, item.Source = t.Project, t.Provider, t.Thread, t.Environment
				if len(t.Sources) > 0 {
					item.Name = t.Sources[0].Title + " → " + t.Project
				}
				item.Updated, item.Reason, item.Step = t.Updated, t.Reason, t.DestinationThread
				if !terminal(t.Status) {
					item.Pending = 1
				}
			case "remote":
				var t remoteTask
				if err = journal.Decode(o.Body, &t); err != nil {
					return Board{}, err
				}
				item.Name, item.Source, item.Provider, item.Thread = t.Title, t.Driver, t.Provider, t.Thread
				item.Next, item.Updated, item.Step, item.Reason = t.Next, t.Updated, t.Activity, t.Reason
				item.Pending = len(t.Questions)
				if t.NeedsLocal && item.Pending == 0 {
					item.Pending = 1
				}
				item.Run = t.RemoteRun
			case "machine":
				var m Machine
				if err = journal.Decode(o.Body, &m); err != nil {
					return Board{}, err
				}
				if m.Status == "disconnected" {
					continue
				}
				item.Name, item.Source, item.Updated, item.Reason = m.Info.Device.Name, m.Info.Grant.Project, m.Checked, m.Reason
				item.Step = fmt.Sprintf("%s · %d running · %d waiting", m.Info.Grant.Scope, m.Info.Active, m.Info.Waiting)
				if m.Info.Grant.Expires <= tx.Now {
					item.Status = "expired"
				}
			case "link":
				var l Link
				if err = journal.Decode(o.Body, &l); err != nil {
					return Board{}, err
				}
				item.Provider, item.Thread, item.Source, item.Target, item.Position = l.Provider, l.Thread, l.Source, l.Target, l.Position
				item.ReviewOnly = l.ReviewOnly
			case "watch":
				var w Watch
				if err = journal.Decode(o.Body, &w); err != nil {
					return Board{}, err
				}
				item.Name, item.Provider, item.Thread, item.Source, item.Target, item.Position = w.Link.Repository+"#"+w.Link.Number, w.Link.Provider, w.Link.Thread, w.Link.Source, w.Link.Target, w.Link.Position
				item.Reason, item.Head, item.Health, item.Updated, item.Next = w.Reason, w.Current.Head, w.health(), w.Updated, w.Next
				if len(w.Pending) > 0 {
					item.Step = strings.Join(w.Pending, ", ")
				}
			case "schedule":
				var t timer
				if err = journal.Decode(o.Body, &t); err != nil {
					return Board{}, err
				}
				item.Updated, item.Next, item.Run, item.Reason = t.LastAt, t.Next, t.LastRun, t.Reason
				item.Source = t.Timing.Kind
				if t.Target != nil {
					item.Provider, item.Thread = t.Target.Provider, t.Target.Thread
				}
				item.Step = t.LastResult
			default:
				continue
			}
			b.Entries = append(b.Entries, item)
		}
	}
	return b, nil
}
