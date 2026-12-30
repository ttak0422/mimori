package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

type Module struct {
	Path, Base string
	Head       string `json:",omitempty"`
	State      string `json:",omitempty"`
}

type Inventory struct {
	Sparse  []string `json:",omitempty"`
	Modules []Module `json:",omitempty"`
	Partial bool     `json:",omitempty"`
	Shallow bool     `json:",omitempty"`
	Filter  string   `json:",omitempty"`
}

type materialization struct {
	Inventory
	allowFetch bool
}

func (m materialization) env() []string {
	if m.allowFetch {
		return []string{"GIT_NO_LAZY_FETCH=0", "GIT_ALLOW_PROTOCOL=https:ssh:file"}
	}
	return nil
}

// A cone contains literal repository-relative directories. Reject pathspecs,
// wildcards and "C-style" quoted input instead of letting Git reinterpret it.
func validatePaths(paths []string) error {
	if len(paths) > 256 {
		return errors.New("too many paths")
	}
	seen := map[string]bool{}
	for _, path := range paths {
		if !filepath.IsLocal(path) || len(path) > 2048 || path == "." || filepath.Clean(path) != path || strings.IndexFunc(path, unicode.IsControl) >= 0 || strings.ContainsAny(path, "*?[]\\\"") || strings.HasPrefix(path, "!") || seen[path] {
			return errors.New("expected distinct literal relative directory names")
		}
		for part := range strings.SplitSeq(path, "/") {
			if strings.EqualFold(part, ".git") {
				return errors.New("cannot select Git metadata")
			}
		}
		seen[path] = true
	}
	return nil
}

func sparsePaths(ctx context.Context, source Location) ([]string, error) {
	if !source.Sparse {
		return nil, nil
	}
	if cone, _ := git(ctx, source.Path, "config", "--bool", "core.sparseCheckoutCone"); cone != "true" {
		return nil, errors.New("select explicit sparse directories for a non-cone source")
	}
	raw, err := git(ctx, source.Path, "-c", "core.quotePath=false", "sparse-checkout", "list")
	if err != nil {
		return nil, err
	}
	if raw == "" {
		return []string{}, nil
	}
	paths := strings.Split(raw, "\n")
	return paths, validatePaths(paths)
}

func moduleStatus(ctx context.Context, root string, m *Module) {
	m.State = "uninitialized"
	dir := filepath.Join(root, m.Path)
	resolved, e := filepath.EvalSymlinks(dir)
	if e != nil || dir != resolved {
		return
	}
	loc, e := Inspect(ctx, dir)
	if e != nil || loc.Path != dir {
		return
	}
	m.Head = loc.Head
	m.State = "ready"
	if m.Head != m.Base {
		m.State = "different-commit"
	}
	if status, err := git(ctx, dir, "status", "--porcelain", "--untracked-files=normal"); err != nil {
		m.State = "unverified"
	} else if status != "" {
		m.State = "modified"
	}
}

// Read gitlinks from the pinned tree, never from mutable URLs or update
// commands in .gitmodules. Only an explicit local selection copies content.
func moduleList(ctx context.Context, source Location, base string, paths []string, env []string) ([]Module, error) {
	args := []string{"ls-tree", "-rz", "--full-tree", base, "--"}
	for _, path := range paths {
		args = append(args, ":(literal)"+path)
	}
	data, e := command(ctx, source.Path, env, nil, args...)
	if e != nil {
		return nil, e
	}
	var modules []Module
	for line := range strings.SplitSeq(string(data), "\x00") {
		meta, path, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(meta, "160000 commit ") {
			continue
		}
		sha := strings.TrimPrefix(meta, "160000 commit ")
		if !object.MatchString(sha) || validatePaths([]string{path}) != nil || len(modules) >= 256 {
			return nil, errors.New("too many or unsupported submodule paths")
		}
		if len(paths) > 0 && !slices.Contains(paths, path) {
			continue
		}
		m := Module{Path: path, Base: sha}
		moduleStatus(ctx, source.Path, &m)
		modules = append(modules, m)
	}
	if len(paths) > 0 && len(modules) != len(paths) {
		return nil, errors.New("requested submodule missing from the selected commit")
	}
	return modules, nil
}

func Describe(ctx context.Context, l Location, base string) (Inventory, error) {
	var out Inventory
	out.Partial = l.Partial
	if l.Partial {
		out.Filter, _ = git(ctx, l.Path, "config", "--get", "remote.origin.partialclonefilter")
	}
	v, err := git(ctx, l.Path, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return out, err
	}
	out.Shallow = v == "true"
	out.Sparse, err = sparsePaths(ctx, l)
	if err != nil {
		return out, err
	}
	if l.Submodules || base != l.Head {
		out.Modules, err = moduleList(ctx, l, base, nil, nil)
	}
	return out, err
}

func inspectOptions(ctx context.Context, source Location, base string, p Plan) (materialization, error) {
	out := materialization{allowFetch: p.FetchMissing}
	if e := validatePaths(p.Sparse); e != nil {
		return out, e
	}
	if e := validatePaths(p.Submodules); e != nil {
		return out, e
	}
	if len(p.Sparse) > 0 {
		out.Sparse = p.Sparse
	} else if source.Sparse {
		if len(p.Init) > 0 {
			return out, errors.New("pin sparse paths explicitly before approving initialization")
		}
		paths, err := sparsePaths(ctx, source)
		if err != nil {
			return out, err
		}
		out.Sparse = paths
	}
	for _, path := range p.Sparse {
		b, e := command(ctx, source.Path, out.env(), nil, "cat-file", "-t", base+":"+path)
		if e != nil || string(b) != "tree\n" {
			return out, fmt.Errorf("sparse directory unavailable at base: %s", path)
		}
	}
	if len(p.Submodules) > 0 {
		modules, e := moduleList(ctx, source, base, p.Submodules, out.env())
		if e != nil {
			return out, e
		}
		for _, m := range modules {
			if m.Head == "" {
				return out, fmt.Errorf("local submodule not initialized: %s", m.Path)
			}
			if out.Sparse != nil && !slices.ContainsFunc(out.Sparse, func(dir string) bool { return strings.HasPrefix(m.Path, dir+"/") }) {
				return out, errors.New("selected submodule lies outside the sparse directories")
			}
			if _, e := commit(ctx, filepath.Join(source.Path, m.Path), m.Base); e != nil {
				return out, errors.New("pinned submodule commit is unavailable locally")
			}
		}
		out.Modules = modules
	}
	return out, nil
}

func (m materialization) materialize(ctx context.Context, dest, source string) error {
	if m.Sparse != nil {
		if _, err := command(ctx, dest, m.env(), []byte(strings.Join(m.Sparse, "\n")), "sparse-checkout", "set", "--cone", "--stdin"); err != nil {
			return err
		}
		if _, err := command(ctx, dest, m.env(), nil, "read-tree", "-mu", "HEAD"); err != nil {
			return err
		}
	}
	for i, mod := range m.Modules {
		dir := filepath.Join(dest, mod.Path)
		// Git populates an empty directory for a gitlink. Refuse to
		// follow a symlink or replace an existing repository there.
		if v, err := filepath.EvalSymlinks(dir); err != nil || v != dir {
			return errors.New("submodule destination changed")
		}
		if e, err := os.ReadDir(dir); err != nil || len(e) != 0 {
			return errors.New("submodule destination not empty")
		}
		src := filepath.Join(source, mod.Path)
		if v, err := filepath.EvalSymlinks(src); err != nil || v != src {
			return errors.New("submodule source changed")
		}
		env := []string{"GIT_ALLOW_PROTOCOL=file"}
		if _, err := command(ctx, dir, env, nil, "init", "--quiet"); err != nil {
			return err
		}
		if _, err := command(ctx, dir, env, nil, "fetch", "--no-tags", "--no-recurse-submodules", "--", src, mod.Base); err != nil {
			return err
		}
		if _, err := command(ctx, dir, env, nil, "checkout", "--quiet", "--detach", mod.Base); err != nil {
			return err
		}
		moduleStatus(ctx, dest, &m.Modules[i])
		if m.Modules[i].State != "ready" {
			return errors.New("submodule checkout does not match reservation")
		}
	}
	return nil
}
