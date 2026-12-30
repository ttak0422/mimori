package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ttak0422/mimori/v2/internal/project"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

const projectUsage = `usage: mimori project {list|show|add|create|clone|update|unregister|defaults|instance} [--state-dir DIR] [--input JSON|-]
Use --id ID with --path /checkout or --folder /directory for add. create takes a new --path.
clone needs --source URL --destination /dir [--filter blob:none|tree:0] [--depth N]. Use add separately to register it.
update, defaults and instance take JSON. Unregister only removes registration.`

func projectCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" {
		_, err := fmt.Fprintln(out, projectUsage)
		return err
	}
	var dir, input string
	var q project.Request
	var filter string
	var depth int
	f := flag.NewFlagSet("mimori project", flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&dir, "state-dir", "", "private state root")
	f.StringVar(&input, "input", "", "request file or -")
	f.StringVar(&q.ID, "id", "", "project ID")
	f.StringVar(&q.Name, "name", "", "display name")
	f.StringVar(&filter, "filter", "", "partial clone filter")
	f.IntVar(&depth, "depth", 0, "shallow clone depth")
	f.StringVar(&q.Source, "source", "", "repository to clone")
	f.StringVar(&q.Destination, "destination", "", "new clone path")
	f.Int64Var(&q.Revision, "revision", 0, "expected revision")
	f.Func("folder", "plain folder path", func(s string) error { q.Folders = append(q.Folders, s); return nil })
	f.Func("path", "checkout path", func(s string) error { q.Paths = append(q.Paths, s); return nil })
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return errors.New(projectUsage)
	}
	if input != "" {
		b, err := limitedInput(input, in, 256<<10)
		if err != nil {
			return err
		}
		if err = strict(b, &q); err != nil {
			return err
		}
	}
	root, e := stateDir(dir)
	if e != nil {
		return e
	}
	enc := json.NewEncoder(out)
	action := args[0]
	if action != "clone" && (filter != "" || depth != 0) {
		return errors.New("filter and depth only apply to clone")
	}
	if action == "list" || action == "show" {
		r, err := project.Read(root)
		if err != nil {
			return err
		}
		if action == "list" {
			return enc.Encode(r)
		}
		p, err := r.Find(q.ID)
		if err != nil {
			return err
		}
		merged, err := r.Effective(q.ID)
		if err != nil {
			return err
		}
		return enc.Encode(map[string]any{"Project": p, "Effective": merged, "Revision": r.Revision})
	}
	if input == "" && (action == "instance" || action == "defaults" || action == "update") {
		return errors.New("explicit JSON settings required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if action == "clone" {
		if q.ID != "" || len(q.Paths) != 0 || len(q.Folders) != 0 {
			return errors.New("clone does not register a project. Supply only source and destination, then use project add")
		}
		location, err := workspace.CloneFiltered(ctx, q.Source, q.Destination, filter, depth)
		if err != nil {
			return err
		}
		return enc.Encode(location)
	}
	r, err := project.Change(ctx, root, action, q)
	if err != nil {
		return err
	}
	return enc.Encode(r)
}

const workspaceUsage = `usage: mimori workspace {inspect|list|create|batch|project|record|release|remove|clean} [--state-dir DIR]
inspect or create takes --path DIR [--base REF] [--remote] [--branch NAME].
Use repeated --sparse DIR or --submodule PATH, and --fetch-missing to permit partial-clone downloads.
project --project P previews registered repositories. Select paths with --select DIR or --all.
Repeat the selection with --id GROUP --apply to prepare it. Above eight repositories select explicitly.
record --id ID --owner OWNER --head SHA [--pull URL] retains a checkout result.
batch takes an array of plans with unique IDs on standard input. Each result is independent.
release and remove require the exact --id and --owner from list.
clean lists eligible released checkouts. --apply removes only verified, clean Mimori checkouts.
Use mimori thread move, checkpoint, snapshot-list, diff and restore for a conversation.`

type treePlan struct {
	ID, Owner string
	workspace.Plan
}
type checkoutResult struct {
	ID, Base, InitHash, Error, Selection string               `json:",omitempty"`
	Inventory                            *workspace.Inventory `json:",omitempty"`
	Source                               *workspace.Location  `json:",omitempty"`
	Record                               *workspace.Record    `json:",omitempty"`
	Users                                []string             `json:",omitempty"`
}

func planTree(ctx context.Context, root, action string, p treePlan) (res checkoutResult) {
	if p.ID == "" {
		p.ID = workspace.NewID()
	}
	if p.Owner == "" {
		p.Owner = p.ID
	}
	res.ID, res.Selection = p.ID, p.Selection
	if action == "batch" {
		defer func() {
			if res.Error != "" && (res.Record == nil || res.Record.ID == "") {
				r, e := workspace.RecordFailure(root, p.ID, p.Owner, p.Plan, res.Error)
				if e == nil {
					res.Record = &r
				} else {
					res.Error += ". Unable to persist failure: " + e.Error()
				}
			}
		}()
	}
	if p.Path == "" {
		p.Path, _ = os.Getwd()
	}
	if action != "inspect" {
		if prev, e := workspace.Load(root, p.ID); e == nil {
			res.Record = &prev
			real, _ := filepath.EvalSymlinks(p.Path)
			if prev.Owner != p.Owner || prev.Source.Path != real || prev.Branch != p.Branch || prev.InitHash != p.Trust || prev.Phase != "ready" || prev.Request != workspace.PlanHash(p.Plan) {
				res.Error = "reservation is not reusable, inspect the existing checkout"
			}
			return res
		}
	}
	if p.Project != "" {
		reg, e := project.Read(root)
		if e != nil {
			res.Error = e.Error()
			return res
		}
		selected, e := reg.Find(p.Project)
		if e != nil {
			res.Error = e.Error()
			return res
		}
		if _, e = selected.Repository(ctx, p.Path); e != nil {
			res.Error = e.Error()
			return res
		}
	}
	l, base, e := workspace.Resolve(ctx, p.Plan)
	if e != nil {
		res.Error = e.Error()
		return res
	}
	res.Source, res.Base = &l, base
	if len(p.Init) > 0 {
		res.InitHash, e = workspace.InitDigest(l, base, p.Plan)
		if e != nil {
			res.Error = e.Error()
			return res
		}
	}
	if action == "inspect" {
		inv, err := workspace.Describe(ctx, l, base)
		res.Inventory = &inv
		if err != nil {
			res.Error = err.Error()
			return res
		}
		res.Users, e = rt.CheckoutUsers(root, l.Identity)
		if e != nil {
			res.Error = e.Error()
		}
		return res
	}
	r, e := workspace.Prepare(ctx, root, p.ID, p.Owner, l, base, p.Plan)
	res.Record = &r
	if e != nil {
		res.Error = e.Error()
	}
	return res
}

func releaseTree(ctx context.Context, root, action string, p treePlan) error {
	r, err := workspace.Load(root, p.ID)
	if err != nil {
		return err
	}
	if p.Owner == "" || p.Owner != r.Owner {
		return errors.New("confirm the exact owner first")
	}
	guard, err := workspace.Lease(root, r.Checkout.Identity, true)
	if err != nil {
		return err
	}
	defer guard.Close()
	users, err := rt.CheckoutUsers(root, r.Checkout.Identity)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return errors.New("a thread still references this checkout")
	}
	if action == "release" {
		return workspace.Assign(ctx, root, p.ID, p.Owner, "released")
	}
	return workspace.Remove(ctx, root, p.ID, p.Owner)
}

func workspaceCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" {
		_, err := fmt.Fprintln(out, workspaceUsage)
		return err
	}
	var p treePlan
	var dir, input string
	var apply, all bool
	var head, pull string
	var selected []string
	f := flag.NewFlagSet("mimori workspace", flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&dir, "state-dir", "", "private root")
	f.StringVar(&input, "input", "", "JSON file or -")
	f.StringVar(&p.Path, "path", "", "repository")
	f.StringVar(&head, "head", "", "exact result commit")
	f.StringVar(&pull, "pull", "", "pull request URL for this commit")
	f.StringVar(&p.Project, "project", "", "project registration ID")
	f.BoolVar(&all, "all", false, "select all project repositories")
	f.Func("select", "specific registered path", func(s string) error { selected = append(selected, s); return nil })
	f.Func("sparse", "sparse cone", func(s string) error { p.Sparse = append(p.Sparse, s); return nil })
	f.Func("submodule", "local submodule", func(s string) error { p.Submodules = append(p.Submodules, s); return nil })
	f.BoolVar(&p.FetchMissing, "fetch-missing", false, "allow Git to download missing objects")
	f.StringVar(&p.Base, "base", "", "base commit or branch")
	f.StringVar(&p.Branch, "branch", "", "new branch")
	f.StringVar(&p.ID, "id", "", "reservation ID")
	f.StringVar(&p.Owner, "owner", "", "reservation owner")
	f.StringVar(&p.Trust, "trust", "", "explicit initialization digest")
	f.BoolVar(&p.Remote, "remote", false, "fetch the requested origin branch")
	f.BoolVar(&apply, "apply", false, "remove only released, clean worktrees")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return errors.New(workspaceUsage)
	}
	action := args[0]
	if apply && action != "clean" && action != "project" || (all || len(selected) > 0) && action != "project" || (head != "" || pull != "") && action != "record" {
		return errors.New(workspaceUsage)
	}
	if action == "project" && (all && len(selected) > 0 || p.Path != "" || input != "") {
		return errors.New("specify paths with --select or use --all")
	}
	var batch []treePlan
	if action == "batch" && input == "" {
		input = "-"
	}
	if input != "" {
		b, err := limitedInput(input, in, 1<<20)
		if err != nil {
			return err
		}
		if action == "batch" {
			err = strict(b, &batch)
		} else {
			err = strict(b, &p)
		}
		if err != nil {
			return err
		}
	}
	dir, err := stateDir(dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	enc := json.NewEncoder(out)
	failed := false
	switch action {
	case "record":
		rec, e := workspace.RecordResult(ctx, dir, p.ID, p.Owner, head, pull)
		if e != nil {
			return e
		}
		return enc.Encode(rec)
	case "project":
		return projectTrees(ctx, dir, p, selected, all, apply, enc)
	case "list", "clean":
		trees, err := workspace.List(dir)
		if err != nil {
			return err
		}
		results := []checkoutResult{}
		for _, tree := range trees {
			if action == "clean" && tree.Phase != "released" || p.Project != "" && tree.Project != p.Project {
				continue
			}
			res := checkoutResult{ID: tree.ID, Record: &tree}
			if tree.Checkout.Identity != "" {
				res.Users, err = rt.CheckoutUsers(dir, tree.Checkout.Identity)
				if err == nil && len(res.Users) == 0 && (tree.Phase == "assigned" || tree.Phase == "running") {
					res.Error = "no matching thread, inspect assignment"
				}
				if err == nil && action == "clean" {
					if len(res.Users) > 0 {
						err = errors.New("thread still uses this checkout")
					} else if !apply {
						err = tree.CanRemove(ctx)
					}
				}
				if err == nil && action == "clean" && apply {
					err = releaseTree(ctx, dir, "remove", treePlan{ID: tree.ID, Owner: tree.Owner})
					if err == nil {
						tree.Phase = "removed"
					}
				}
				if err != nil {
					res.Error = err.Error()
					failed = true
				}
			}
			results = append(results, res)
		}
		if err = enc.Encode(results); err != nil {
			return err
		}
	case "inspect", "create":
		p.Selection = "explicit"
		res := planTree(ctx, dir, action, p)
		if err := enc.Encode(res); err != nil {
			return err
		}
		failed = res.Error != ""
	case "batch":
		if len(batch) < 1 || len(batch) > 64 {
			return errors.New("expected 1–64 checkouts")
		}
		var ids []string
		for _, p := range batch {
			if p.ID == "" || p.Path == "" || slices.Contains(ids, p.ID) {
				return errors.New("provide a path and distinct ID for each checkout")
			}
			ids = append(ids, p.ID)
		}
		var results []checkoutResult
		for _, p := range batch {
			p.Selection = "explicit"
			v := planTree(ctx, dir, "batch", p)
			failed = failed || v.Error != ""
			results = append(results, v)
		}
		if err := enc.Encode(results); err != nil {
			return err
		}
	case "release", "remove":
		if err := releaseTree(ctx, dir, action, p); err != nil {
			return err
		}
		res, err := workspace.Load(dir, p.ID)
		if err != nil {
			return err
		}
		return enc.Encode(res)
	default:
		return errors.New(workspaceUsage)
	}
	if failed {
		return errors.New("inspect each checkout result")
	}
	return nil
}

// With many checkouts we still return the complete inventory on preview,
// but never start preparing an implicit subset.
func projectTrees(ctx context.Context, root string, p treePlan, paths []string, all, apply bool, enc *json.Encoder) error {
	reg, err := project.Read(root)
	if err != nil {
		return err
	}
	pr, err := reg.Find(p.Project)
	if err != nil {
		return err
	}
	if len(pr.Repositories) == 0 {
		return errors.New("project has no Git repositories")
	}
	p.Selection = "automatic"
	if all || len(paths) > 0 {
		p.Selection = "explicit"
	} else if len(pr.Repositories) > 8 {
		p.Selection = "required"
		if apply {
			return errors.New("select repositories with --select or --all before creating checkouts")
		}
	}
	if p.ID == "" && apply {
		return errors.New("provide a stable group ID for this operation")
	}
	if p.ID == "" {
		p.ID = workspace.NewID()
	}
	requested := map[string]bool{}
	for _, path := range paths {
		path, err = filepath.EvalSymlinks(path)
		if err != nil || requested[path] || !slices.ContainsFunc(pr.Repositories, func(r project.Repository) bool { return r.Location.Path == path }) {
			return errors.New("select distinct registered repository roots")
		}
		requested[path] = true
	}
	action := "inspect"
	if apply {
		action = "batch"
	}
	var results []checkoutResult
	failed := false
	for _, repo := range pr.Repositories {
		q := p
		q.Path = repo.Location.Path
		if len(requested) > 0 && !requested[q.Path] {
			continue
		}
		q.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(p.ID+"\x00"+p.Project+"\x00"+q.Path)))[:32]
		v := planTree(ctx, root, action, q)
		failed = failed || v.Error != ""
		results = append(results, v)
	}
	if err := enc.Encode(struct {
		ID, Selection string
		Results       []checkoutResult
	}{p.ID, p.Selection, results}); err != nil {
		return err
	}
	if failed {
		return errors.New("inspect the result for each repository")
	}
	return nil
}
