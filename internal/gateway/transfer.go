package gateway

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/journal"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

// An import creates an ordinary local conversation. It does not confer
// write access to that conversation or dispatch a provider turn. The sender
// can later look up only its own receipt, even without ReadExisting.
func (s Service) transfer(ctx context.Context, c access.Credential, g access.Grant, q Request) (Reply, error) {
	if g.Kind != "machine" || g.Scope == "read" || !g.AllowTransfer || !g.History || !validKey(q.Key) || len(q.Expected) != 64 {
		return Reply{}, access.ErrDenied
	}
	key := "transfer." + q.Key
	lookup := func() (Reply, error) {
		v, err := s.runtime(g, "lookup", "", rt.Request{Options: rt.Options{Token: token(g, key)}})
		if err != nil {
			return Reply{}, err
		}
		if v.Route != "transfer" || v.ID == "" || v.RequestID != q.Expected {
			return Reply{}, ErrChanged
		}
		return Reply{ID: v.ID, Status: "received", Replayed: true}, nil
	}
	if q.Operation == "transfer-withdraw" {
		if err := access.Withdraw(ctx, s.Root, c, key); err != nil {
			return Reply{}, err
		}
		v, err := lookup()
		if errors.Is(err, ErrNotFound) {
			return Reply{Status: "withdrawn"}, nil
		}
		return v, err
	}
	if q.Operation == "transfer-lookup" {
		return lookup()
	}
	if q.Operation == "transfer-receive" {
		if q.Move == nil || q.Move.Validate() != nil || journal.Hash(q.Move) != q.Expected {
			return Reply{}, ErrUnsupported
		}
		if v, err := lookup(); !errors.Is(err, ErrNotFound) {
			return v, err
		}
	}
	repo, err := s.repository(ctx, g, q)
	if err != nil {
		return Reply{}, err
	}
	l, err := workspace.CheckTransfer(ctx, repo.Location.Path)
	if err != nil || l.Head != q.Head || l.Branch != q.MoveBranch || repo.Origin == "" || repo.Origin != q.MoveOrigin || l.Repository != q.Repository {
		return Reply{}, ErrChanged
	}
	if !filepath.IsLocal(q.MoveRelative) || filepath.Clean(q.MoveRelative) != q.MoveRelative {
		return Reply{}, ErrChanged
	}
	cwd := filepath.Join(l.Path, q.MoveRelative)
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil || real != cwd {
		return Reply{}, ErrChanged
	}
	if q.Operation == "transfer-check" {
		return Reply{Status: "ready"}, nil
	}
	if err = access.Reserve(ctx, s.Root, c, key, q); err != nil {
		return Reply{}, err
	}
	plan, reviews := q.Move.Plan || g.Scope == "plan", false
	req := rt.Request{Cwd: cwd, Decision: g.Peer, Title: &q.Move.Title, History: true, Plan: &plan, Reviews: &reviews, Options: rt.Options{
		Move: q.Move, Project: g.Project, Source: g.ID, Target: g.Provider, ExpectedHead: q.Head, MoveBranch: q.MoveBranch, Token: token(g, key), Expected: q.Expected,
	}}
	v, err := s.runtime(g, "transfer-receive", "", req)
	if err != nil {
		return Reply{}, err
	}
	if v.Route != "transfer" || v.ID == "" || v.RequestID != q.Expected {
		return Reply{}, ErrUnavailable
	}
	return Reply{ID: v.ID, Status: "received", Replayed: v.Replayed}, nil
}
