// Package gateway exposes a narrow, project-scoped protocol. Provider
// requests are built here from typed arguments, never passed through.
package gateway

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/project"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/turn"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

var ErrNotFound = errors.New("request not found")
var ErrUnavailable = errors.New("runtime unavailable")
var ErrChanged = errors.New("conversation or repository changed, refresh and choose again")
var ErrUnsupported = errors.New("operation unavailable for this client")

type Service struct {
	Root string
	Call func(rt.Request) (rt.Response, error)
}

func New(root string) Service { return Service{Root: root, Call: rt.Call} }

type Repository struct{ ID, Name, Origin, Head, Branch string }
type Info struct {
	Device          access.Device
	Grant           access.Grant
	Repositories    []Repository
	Active, Waiting int
}
type Request struct {
	MoveBranch, MoveOrigin, MoveRelative                                      string           `json:",omitempty"`
	Move                                                                      *rt.Conversation `json:",omitempty"`
	Operation                                                                 string
	ID, Run, Key, Repository, Expected, Head, Title, Prompt, Decision, Cursor string              `json:",omitempty"`
	Answers                                                                   map[string][]string `json:",omitempty"`
	Offset, Limit                                                             int                 `json:",omitempty"`
	Plan, History                                                             bool                `json:",omitempty"`
}
type Item struct {
	ID, Title, Run, Result, Status, Activity string
	Updated                                  int64
	Plan, Archived, Transferred, NeedsLocal  bool `json:",omitempty"`
	Questions, Approvals                     int  `json:",omitempty"`
}
type Reply struct {
	Info                                *Info         `json:",omitempty"`
	Threads                             []Item        `json:",omitempty"`
	Questions                           []rt.Approval `json:",omitempty"`
	ID, Run, Status, Cursor, Text, Next string        `json:",omitempty"`
	Resync, Partial, Replayed           bool          `json:",omitempty"`
}

func (s Service) runtime(g access.Grant, action, id string, q rt.Request) (rt.Response, error) {
	q.Dir, q.Op, q.Protocol, q.Provider, q.Action, q.ID = s.Root, "thread", rt.ProtocolVersion, g.Provider, action, id
	v, err := s.Call(q)
	if err != nil {
		return rt.Response{}, ErrUnavailable
	}
	if v.Error != "" {
		if action == "lookup" && v.Error != "request not found" {
			return rt.Response{}, ErrUnavailable
		}
		if action == "lookup" && v.Error == "request not found" {
			return rt.Response{}, ErrNotFound
		}
		return rt.Response{}, ErrChanged
	}
	if v.Protocol != rt.ProtocolVersion {
		return rt.Response{}, ErrUnavailable
	}
	return v, nil
}

func allowed(g access.Grant, r rt.Summary, write bool) bool {
	if r.Project != g.Project || r.Deleted || cmp.Or(r.Driver, g.Provider) != g.Provider {
		return false
	}
	if !write {
		return g.ReadExisting || r.ExternalGrant == g.ID
	}
	return r.ExternalGrant == g.ID && g.Scope != "read" && !r.Archived && !r.Transferred && !r.Settled && r.ParentID == "" && r.TaskID == "" && r.ReviewID == "" && !r.Reviews && (g.Scope != "plan" || r.Plan)
}
func item(r rt.Summary) Item {
	return Item{ID: r.ID, Title: r.Title, Run: r.Run, Result: r.Result, Status: string(r.Status), Activity: r.Activity, Updated: r.Updated, Plan: r.Plan, Archived: r.Archived, Transferred: r.Transferred, NeedsLocal: r.NeedInput || r.Approvals > 0, Questions: r.Questions, Approvals: r.Approvals}
}
func (s Service) owner(g access.Grant, id string, write bool) (rt.Response, error) {
	if id == "" {
		return rt.Response{}, access.ErrDenied
	}
	v, err := s.runtime(g, "status", id, rt.Request{})
	if err != nil {
		return rt.Response{}, err
	}
	if len(v.Threads) != 1 || v.Threads[0].ID != id || !allowed(g, v.Threads[0], write) {
		return rt.Response{}, access.ErrDenied
	}
	return v, nil
}

func (s Service) list(g access.Grant, q Request) (Reply, error) {
	var out Reply
	if q.Offset < 0 || q.Offset > 1000000 || q.Limit < 0 || q.Limit > 100 {
		return out, ErrUnsupported
	}
	limit := q.Limit
	if limit == 0 {
		limit = 100
	}
	v, err := s.runtime(g, "list", "", rt.Request{Options: rt.Options{Project: g.Project, Limit: limit, Offset: q.Offset}})
	if err != nil {
		return out, err
	}
	for _, t := range v.Threads {
		if allowed(g, t, false) {
			out.Threads = append(out.Threads, item(t))
		}
	}
	out.Partial, out.Next = v.Partial, v.Next
	out.Cursor = journal.Hash([]any{g.ID, v.Revision, out.Threads, out.Next})
	out.Resync = q.Cursor != "" && q.Cursor != out.Cursor
	return out, nil
}

func (s Service) info(ctx context.Context, g access.Grant) (Reply, error) {
	d, err := access.Identity(ctx, s.Root)
	if err != nil {
		return Reply{}, err
	}
	reg, err := project.Read(s.Root)
	if err != nil {
		return Reply{}, access.ErrUnavailable
	}
	p, err := reg.Find(g.Project)
	if err != nil {
		return Reply{}, access.ErrDenied
	}
	a := &Info{Device: d, Grant: g}
	for _, repo := range p.Repositories {
		location, err := workspace.Inspect(ctx, repo.Location.Path)
		if err != nil || location.Identity != repo.Location.Identity || location.Repository != repo.Location.Repository {
			continue
		}
		origin := workspace.Origin(ctx, location.Path)
		if repo.Origin != origin {
			continue
		}
		a.Repositories = append(a.Repositories, Repository{ID: location.Repository, Name: filepath.Base(location.Path), Origin: origin, Head: location.Head, Branch: location.Branch})
	}
	rows, err := s.runtime(g, "list", "", rt.Request{Options: rt.Options{Project: g.Project, Limit: 500}})
	if err != nil {
		return Reply{}, err
	}
	for _, t := range rows.Threads {
		if t.Project != g.Project {
			continue
		}
		if t.Status == turn.Waiting || t.NeedInput {
			a.Waiting++
		}
		if t.Run != "" {
			a.Active++
		}
	}
	return Reply{Info: a}, nil
}

func (s Service) repository(ctx context.Context, g access.Grant, q Request) (project.Repository, error) {
	r, err := project.Read(s.Root)
	if err != nil {
		return project.Repository{}, access.ErrUnavailable
	}
	projectInfo, err := r.Find(g.Project)
	if err != nil {
		return project.Repository{}, access.ErrDenied
	}
	for _, repo := range projectInfo.Repositories {
		if q.Repository != repo.Location.Repository {
			continue
		}
		current, err := projectInfo.Repository(ctx, repo.Location.Path)
		if err != nil || current.Location.Head != q.Head || workspace.Origin(ctx, current.Location.Path) != repo.Origin {
			return project.Repository{}, ErrChanged
		}
		return current, nil
	}
	return project.Repository{}, ErrChanged
}
func token(g access.Grant, key string) string { return access.Token(g.ID, key) }
func validKey(key string) bool {
	return strings.TrimSpace(key) != "" && len(key) <= 128 && strings.IndexFunc(key, unicode.IsControl) < 0
}
func (s Service) lookup(g access.Grant, key string) (Reply, error) {
	if !validKey(key) {
		return Reply{}, ErrUnsupported
	}
	v, err := s.runtime(g, "lookup", "", rt.Request{Options: rt.Options{Token: token(g, key)}})
	if err != nil {
		return Reply{}, err
	}
	row, err := s.owner(g, v.ID, false)
	if err != nil {
		return Reply{}, err
	}
	if row.Threads[0].ExternalGrant != g.ID {
		return Reply{}, access.ErrDenied
	}
	return Reply{ID: v.ID, Run: v.RunID, Replayed: true, Status: string(row.Status)}, nil
}
func (s Service) send(ctx context.Context, c access.Credential, g access.Grant, q Request) (Reply, error) {
	if g.Scope == "read" || !validKey(q.Key) || q.History && !g.History || !utf8.ValidString(q.Prompt) || strings.TrimSpace(q.Prompt) == "" || len(q.Prompt) > 65536 || strings.ContainsRune(q.Prompt, 0) || len(q.Title) > 256 || strings.IndexFunc(q.Title, unicode.IsControl) >= 0 {
		return Reply{}, access.ErrDenied
	}
	if q.Operation == "launch" && (q.ID != "" || q.Expected != "" || q.Repository == "" || q.Head == "") || q.Operation == "send" && (q.ID == "" || q.Expected == "" || q.Title != "" || q.Head != "" || q.Repository != "") {
		return Reply{}, ErrUnsupported
	}
	// Reserve the exact request before looking up a preceding attempt. A
	// known key can never silently name a different recipient or prompt.
	if err := access.Reserve(ctx, s.Root, c, q.Key, q); err != nil {
		return Reply{}, err
	}
	if v, err := s.lookup(g, q.Key); !errors.Is(err, ErrNotFound) {
		return v, err
	}
	reviews := false
	cause := "external"
	if g.Kind == "machine" {
		cause = "remote"
	}
	req := rt.Request{Prompt: q.Prompt, History: q.History, Options: rt.Options{Project: g.Project, ExternalGrant: g.ID, Token: token(g, q.Key), Cause: cause, Route: "send"}}
	if q.Operation == "launch" {
		repo, err := s.repository(ctx, g, q)
		if err != nil {
			return Reply{}, err
		}
		req.Target, req.Cwd, req.Reviews = g.Provider, repo.Location.Path, &reviews
		if q.Plan || g.Scope == "plan" {
			v := true
			req.Plan = &v
		}
		req.ExpectedHead = repo.Location.Head
		if q.Title != "" {
			req.Title = &q.Title
		}
	} else {
		row, err := s.owner(g, q.ID, true)
		if err != nil {
			return Reply{}, err
		}
		t := row.Threads[0]
		if t.Run != "" || q.Expected != cmp.Or(t.Result, t.ID) || q.Plan && !t.Plan {
			return Reply{}, ErrChanged
		}
		req.Expected, req.ExpectedEpoch = q.Expected, &t.WakeEpoch
	}
	if _, err := access.Authenticate(ctx, s.Root, c, g.Kind); err != nil {
		return Reply{}, err
	}
	v, err := s.runtime(g, q.Operation, q.ID, req)
	if err != nil {
		return Reply{}, err
	}
	if v.Route != "send" || v.ID == "" || v.RunID == "" || q.ID != "" && q.ID != v.ID {
		return Reply{}, ErrUnavailable
	}
	return Reply{ID: v.ID, Run: v.RunID, Replayed: v.Replayed, Status: string(v.Status)}, nil
}

func (s Service) Do(ctx context.Context, c access.Credential, kind string, q Request) (Reply, error) {
	g, err := access.Authenticate(ctx, s.Root, c, kind)
	if err != nil {
		return Reply{}, err
	}
	if ctx.Err() != nil {
		return Reply{}, ErrUnavailable
	}
	switch q.Operation {
	case "transfer-check", "transfer-receive", "transfer-lookup", "transfer-withdraw":
		return s.transfer(ctx, c, g, q)
	case "info":
		return s.info(ctx, g)
	case "list":
		return s.list(g, q)
	case "withdraw":
		if g.Kind != "machine" || !validKey(q.Key) || g.Scope == "read" {
			return Reply{}, access.ErrDenied
		}
		if err = access.Withdraw(ctx, s.Root, c, q.Key); err != nil {
			return Reply{}, err
		}
		v, err := s.lookup(g, q.Key)
		if errors.Is(err, ErrNotFound) {
			return Reply{Status: "cancelled"}, nil
		}
		return v, err
	case "lookup":
		return s.lookup(g, q.Key)
	case "launch", "send":
		return s.send(ctx, c, g, q)
	case "status", "read", "result", "questions", "answer", "stop":
		write := q.Operation == "stop" || q.Operation == "answer"
		v, err := s.owner(g, q.ID, write)
		if err != nil {
			return Reply{}, err
		}
		t := v.Threads[0]
		out := Reply{ID: t.ID, Run: cmp.Or(t.Run, t.Result), Status: string(t.Status), Threads: []Item{item(t)}}
		switch q.Operation {
		case "read", "result":
			if q.Offset < 0 || q.Limit < 0 || q.Limit > 65536 {
				return Reply{}, ErrUnsupported
			}
			if q.Operation == "result" && q.Run == "" {
				q.Run = t.Result
				if q.Run == "" {
					return Reply{}, ErrChanged
				}
			}
			if q.Operation == "result" {
				res, err := s.runtime(g, "result", t.ID, rt.Request{Run: q.Run})
				if err != nil {
					return Reply{}, err
				}
				if len(res.Records) != 1 || res.Records[0].ID != q.Run {
					return Reply{}, ErrChanged
				}
				rec := res.Records[0]
				out.Status, out.Run, out.Partial = string(rec.Status), rec.ID, rec.Partial
				if rec.Status == turn.Completed && len(rec.Answer) <= 131072 && !rec.Partial {
					out.Text = rec.Answer
				} else if len(rec.Answer) > 131072 {
					out.Partial = true
				}
			} else {
				res, err := s.runtime(g, "read", t.ID, rt.Request{Run: q.Run, Options: rt.Options{Offset: q.Offset, Limit: q.Limit}})
				if err != nil {
					return Reply{}, err
				}
				out.Text, out.Partial, out.Next = res.Text, res.Partial, res.Next
			}
		case "questions", "status":
			if q.Run != "" && q.Run != out.Run {
				return Reply{}, ErrChanged
			}
			for _, a := range v.Pending {
				if a.PublicQuestion() {
					out.Questions = append(out.Questions, a)
				} else {
					out.Threads[0].NeedsLocal = true
				}
			}
		case "stop", "answer":
			if t.Run == "" || t.Run != q.Run {
				return Reply{}, ErrChanged
			}
			req := rt.Request{Run: q.Run}
			if q.Operation == "answer" {
				if len(q.Answers) == 0 || !slices.ContainsFunc(v.Pending, func(a rt.Approval) bool { return a.ID == q.Decision && a.PublicQuestion() }) {
					return Reply{}, access.ErrDenied
				}
				req.Decision, req.Answers = q.Decision, q.Answers
			}
			if _, err = access.Authenticate(ctx, s.Root, c, g.Kind); err != nil {
				return Reply{}, err
			}
			if _, err = s.runtime(g, q.Operation, t.ID, req); err != nil {
				return Reply{}, err
			}
			return Reply{ID: t.ID, Run: t.Run, Status: "accepted"}, nil
		}
		return out, nil
	default:
		return Reply{}, ErrUnsupported
	}
}
