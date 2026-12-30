package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/resource"
	"github.com/ttak0422/mimori/v2/internal/state"
)

type Result struct {
	Head string
	Pull string `json:",omitempty"`
	At   int64
}

// Retain a failed batch member even when its base could not be resolved.
// Never replace an existing reservation, including one being initialized.
func RecordFailure(root, id, owner string, p Plan, reason string) (Record, error) {
	var r Record
	if err := state.PrivateDir(root, true); err != nil {
		return r, err
	}
	folder, err := dir(root, id)
	if err != nil {
		return r, err
	}
	if err = state.PrivateDir(filepath.Dir(folder), true); err != nil {
		return r, err
	}
	if err = os.Mkdir(folder, 0700); err != nil {
		return r, err
	}
	r = Record{ID: id, Owner: owner, Request: PlanHash(p), Project: p.Project, Selection: p.Selection, Base: p.Base, Branch: p.Branch,
		Phase: "failed", Reason: reason, Source: Location{Path: p.Path}, Checkout: Location{Path: filepath.Join(folder, "checkout")}}
	return r, r.write(folder)
}

func RecordResult(ctx context.Context, root, id, owner, head, pull string) (Record, error) {
	var r Record
	if !object.MatchString(head) || owner == "" {
		return r, errors.New("expected an owner and a complete commit ID")
	}
	if pull != "" {
		if err := (resource.Reference{Source: "github-pr", Target: pull}).Validate(); err != nil {
			return r, err
		}
	}
	folder, err := dir(root, id)
	if err != nil {
		return r, err
	}
	lock, err := state.Lock(filepath.Join(folder, "lock"))
	if err != nil {
		return r, err
	}
	defer lock.Close()
	r, err = Load(root, id)
	if err != nil {
		return r, err
	}
	if r.Owner != owner {
		return r, errors.New("owner mismatch")
	}
	if slices.ContainsFunc(r.Results, func(item Result) bool { return item.Head == head && item.Pull == pull }) {
		return r, nil
	}
	if err = r.Validate(ctx); err != nil {
		return r, err
	}
	if tip, err := commit(ctx, r.Checkout.Path, "HEAD"); err != nil || tip != head {
		return r, errors.New("checkout HEAD changed")
	}
	if pull != "" {
		origin := Origin(ctx, r.Source.Path)
		repo, _, _ := strings.Cut(strings.TrimPrefix(pull, "https://"), "/pull/")
		if origin != "" && !strings.EqualFold(repo, origin) {
			return r, errors.New("pull request belongs to a different repository")
		}
	}
	if len(r.Results) >= 1024 {
		return r, errors.New("too many checkout results")
	}
	r.Results = append(r.Results, Result{Head: head, Pull: pull, At: time.Now().UnixMilli()})
	return r, r.write(folder)
}

func (r Record) CanRemove(ctx context.Context) error {
	if r.Phase != "released" || r.Owner == "" || r.Checkout.Repository != r.Source.Repository || r.Checkout.Head != r.Base || r.Checkout.Submodules || len(r.Modules) > 0 {
		return errors.New("in use or ownership uncertain")
	}
	if err := r.Source.Check(ctx, false); err != nil {
		return err
	}
	if err := r.Checkout.Check(ctx, true); err != nil {
		return err
	}
	status, err := git(ctx, r.Checkout.Path, "status", "--porcelain", "--ignored", "--untracked-files=all")
	if err != nil || status != "" {
		return errors.New("worktree has unverified or unsaved changes")
	}
	raw, err := command(ctx, r.Checkout.Path, nil, nil, "ls-files", "-v", "-z", "--stage")
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(string(raw), "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || strings.Contains(meta, " 160000 ") {
			return errors.New("cannot verify tracked files or submodules")
		}
		if strings.HasPrefix(meta, "H ") {
			continue
		}
		if strings.HasPrefix(meta, "S ") && r.Checkout.Sparse && filepath.IsLocal(path) {
			if _, e := os.Lstat(filepath.Join(r.Checkout.Path, path)); os.IsNotExist(e) {
				continue
			}
		}
		return errors.New("working tree has hidden changes or ambiguous index flags")
	}
	return nil
}
