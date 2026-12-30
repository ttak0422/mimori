// Package workspace prepares and identifies Git checkouts. It never switches
// the branch of a caller's working tree or removes a caller-owned checkout.
package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ttak0422/mimori/v2/internal/job"
	"github.com/ttak0422/mimori/v2/internal/state"
)

type Location struct {
	Path, Identity, Common, Repository, Branch, Head string
	Sparse, Submodules                               bool
	Partial                                          bool `json:",omitempty"`
}
type Plan struct {
	Path, Base, Branch string
	Remote             bool
	Init               []string
	Trust              string
	Sparse, Submodules []string `json:",omitempty"`
	FetchMissing       bool     `json:",omitempty"`
	Project, Selection string   `json:",omitempty"`
}
type Record struct {
	Request                                          string `json:",omitempty"`
	ID, Owner, Phase, Reason, Base, Branch, InitHash string
	Source, Checkout                                 Location
	Project, Selection                               string   `json:",omitempty"`
	Sparse                                           []string `json:",omitempty"`
	Modules                                          []Module `json:",omitempty"`
	Results                                          []Result `json:",omitempty"`
}

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var object = regexp.MustCompile(`^([a-f0-9]{40}|[a-f0-9]{64})$`)

func NewID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func identity(info os.FileInfo) string {
	st := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

type bounded struct {
	bytes.Buffer
	max int
}

func (w *bounded) Write(b []byte) (int, error) {
	if w.Len()+len(b) > w.max {
		return 0, errors.New("git output exceeds limit")
	}
	return w.Buffer.Write(b)
}
func (w *bounded) ReadFrom(r io.Reader) (int64, error) { return io.Copy(struct{ io.Writer }{w}, r) }

func command(ctx context.Context, dir string, extra []string, input []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "protocol.ext.allow=never", "--no-optional-locks"}, args...)...)
	c.Dir = dir
	c.Env = slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GIT_") || strings.HasPrefix(s, "PWD=") })
	c.Env = append(c.Env, "PWD="+dir, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C")
	c.Env = append(c.Env, extra...)
	c.WaitDelay = time.Second
	c.Stdin = bytes.NewReader(input)
	out := &bounded{max: 4 << 20}
	c.Stdout = out
	if err := c.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out.Bytes(), nil
}
func git(ctx context.Context, dir string, args ...string) (string, error) {
	b, err := command(ctx, dir, nil, nil, args...)
	return strings.TrimSuffix(string(b), "\n"), err
}

// Folder records the identity of an explicit, non-repository project root.
func Folder(path string) (Location, error) {
	if !filepath.IsAbs(path) {
		return Location{}, errors.New("an absolute project folder is required")
	}
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Location{}, err
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return Location{}, errors.New("project folder unavailable")
	}
	return Location{Path: p, Identity: identity(st)}, nil
}
func Inspect(ctx context.Context, path string) (Location, error) {
	var l Location
	if !filepath.IsAbs(path) {
		return l, errors.New("absolute repository path required")
	}
	root, err := git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return l, err
	}
	if l.Path, err = filepath.EvalSymlinks(root); err != nil {
		return l, err
	}
	info, err := os.Stat(l.Path)
	if err != nil {
		return l, err
	}
	l.Identity = identity(info)
	common, err := git(ctx, l.Path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return l, err
	}
	if l.Common, err = filepath.EvalSymlinks(common); err != nil {
		return l, err
	}
	st, err := os.Stat(l.Common)
	if err != nil {
		return l, err
	}
	l.Repository = identity(st)
	if l.Head, err = commit(ctx, l.Path, "HEAD"); err != nil {
		return l, err
	}
	l.Branch, _ = git(ctx, l.Path, "symbolic-ref", "--short", "-q", "HEAD")
	config, _ := git(ctx, l.Path, "config", "--get-regexp", `^(core\.sparsecheckout|remote\..*\.promisor|extensions\.partialclone)$`)
	for line := range strings.SplitSeq(config, "\n") {
		name, value, _ := strings.Cut(line, " ")
		yes := value == "true" || value == "1" || value == "yes" || value == "on" || value == ""
		if name == "core.sparsecheckout" {
			l.Sparse = yes
		} else if name == "extensions.partialclone" || strings.HasSuffix(name, ".promisor") && yes {
			l.Partial = true
		}
	}
	_, err = os.Stat(filepath.Join(l.Path, ".gitmodules"))
	l.Submodules = err == nil
	return l, nil
}
func commit(ctx context.Context, path, base string) (string, error) {
	if base == "" || base[0] == '-' || strings.ContainsAny(base, "\r\n\x00") {
		return "", errors.New("invalid base")
	}
	sha, err := git(ctx, path, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil || !object.MatchString(sha) {
		return "", errors.New("cannot resolve requested commit")
	}
	return sha, nil
}
func (l Location) Check(ctx context.Context, head bool) error {
	current, err := Inspect(ctx, l.Path)
	if err != nil || current.Path != l.Path || current.Identity != l.Identity || current.Repository != l.Repository || current.Common != l.Common ||
		current.Branch != l.Branch || current.Sparse != l.Sparse || current.Partial != l.Partial || head && l.Head != current.Head {
		return errors.New("working directory, repository, branch or expected commit changed")
	}
	return nil
}

func Resolve(ctx context.Context, p Plan) (Location, string, error) {
	l, err := Inspect(ctx, p.Path)
	if err != nil {
		return l, "", err
	}
	base := p.Base
	if p.Remote {
		if base == "" {
			base, err = git(ctx, l.Path, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
			if err != nil || !strings.HasPrefix(base, "refs/remotes/origin/") {
				return l, "", errors.New("no remote default branch; specify a base")
			}
			base = strings.TrimPrefix(base, "refs/remotes/origin/")
		}
		if _, err = git(ctx, l.Path, "check-ref-format", "refs/heads/"+base); err != nil || strings.HasPrefix(base, "-") {
			return l, "", errors.New("invalid remote branch")
		}
		ref := "refs/remotes/origin/" + base
		if _, err = git(ctx, l.Path, "fetch", "--no-tags", "--no-recurse-submodules", "origin", "refs/heads/"+base+":"+ref); err != nil {
			return l, "", errors.New("origin fetch failed")
		}
		base = ref
	}
	if base == "" {
		base = l.Head
	}
	sha, err := commit(ctx, l.Path, base)
	return l, sha, err
}

func dir(root, id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", errors.New("invalid workspace ID")
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(real, "trees", id), nil
}
func (r Record) write(folder string) error {
	return state.WriteJSON(filepath.Join(folder, "owner.json"), r)
}
func (r Record) Validate(ctx context.Context) error {
	if r.Phase != "ready" && r.Phase != "assigned" && r.Phase != "running" {
		return errors.New("worktree is not ready")
	}
	if r.Source.Repository != r.Checkout.Repository {
		return errors.New("repository identity mismatch")
	}
	return r.Checkout.Check(ctx, false)
}
func Load(root, id string) (Record, error) {
	var r Record
	folder, err := dir(root, id)
	if err != nil {
		return r, err
	}
	if err := state.ReadJSON(filepath.Join(folder, "owner.json"), &r); err != nil {
		return r, err
	}
	if r.ID != id || r.Checkout.Path != filepath.Join(folder, "checkout") {
		return r, errors.New("mismatched checkout identity")
	}
	return r, nil
}

func List(root string) ([]Record, error) {
	entries, err := os.ReadDir(filepath.Join(root, "trees"))
	if errors.Is(err, os.ErrNotExist) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, e := range entries {
		if !idPattern.MatchString(e.Name()) {
			continue
		}
		r, err := Load(root, e.Name())
		if err != nil {
			r = Record{ID: e.Name(), Phase: "unknown", Reason: "cannot verify checkout ownership"}
		}
		out = append(out, r)
	}
	return out, nil
}

func PlanHash(p Plan) string { b, _ := json.Marshal(p); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func InitDigest(source Location, base string, p Plan) (string, error) {
	fp, err := job.Fingerprint(source.Path, p.Init)
	if err != nil {
		return "", err
	}
	// Bind consent to the executable bytes, original repository, exact
	// revision and materialized files, independently of the reservation ID.
	// Plan omits empty path arrays on the wire. They must not switch a full
	// checkout into a root-only sparse checkout after a retry.
	if len(p.Sparse) == 0 {
		p.Sparse = nil
	}
	if len(p.Submodules) == 0 {
		p.Submodules = nil
	}
	b, err := json.Marshal([]any{source.Repository, base, fp, p.Branch, p.Sparse, p.Submodules, p.FetchMissing})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

func checkInit(source Location, base string, p Plan) error {
	if len(p.Init) == 0 && p.Trust == "" {
		return nil
	}
	if sig, err := InitDigest(source, base, p); err != nil || sig != p.Trust {
		return errors.New("initialization needs a matching inspection digest for this executable and checkout")
	}
	return nil
}

func Prepare(ctx context.Context, root, id, owner string, source Location, base string, p Plan) (r Record, err error) {
	if owner == "" || !object.MatchString(base) {
		return r, errors.New("need an owner and a pinned base")
	}
	if err = source.Check(ctx, false); err != nil {
		return r, err
	}
	if err = checkInit(source, base, p); err != nil {
		return r, err
	}
	opts, err := inspectOptions(ctx, source, base, p)
	if err != nil {
		return r, err
	}
	if p.Branch != "" {
		if _, err = git(ctx, source.Path, "check-ref-format", "--branch", p.Branch); err != nil || strings.HasPrefix(p.Branch, "-") || strings.Contains(p.Branch, "@{") {
			return r, errors.New("invalid branch name")
		}
	}
	if err = state.PrivateDir(root, true); err != nil {
		return r, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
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
	path := filepath.Join(folder, "checkout")
	r = Record{Request: PlanHash(p), ID: id, Owner: owner, Source: source, Base: base, Branch: p.Branch, Phase: "creating", Checkout: Location{Path: path}, Project: p.Project, Selection: p.Selection, Sparse: opts.Sparse, Modules: opts.Modules}
	if len(p.Init) > 0 {
		r.InitHash = p.Trust
	}
	if err = r.write(folder); err != nil {
		return r, err
	}
	defer func() {
		if err != nil {
			r.Reason = "failed during " + r.Phase
			r.Phase = "failed"
			err = errors.Join(err, r.write(folder))
		}
	}()
	args := []string{"worktree", "add"}
	if opts.Sparse != nil {
		args = append(args, "--no-checkout")
	}
	if p.Branch != "" {
		args = append(args, "--no-track", "-b", p.Branch)
	} else {
		args = append(args, "--detach")
	}
	if _, err = command(ctx, source.Path, opts.env(), nil, append(args, "--", path, base)...); err != nil {
		return r, err
	}
	if err = opts.materialize(ctx, path, source.Path); err != nil {
		return r, err
	}
	actual, e := Inspect(ctx, path)
	if e != nil {
		return r, e
	}
	r.Checkout = actual
	if r.Checkout.Path != path || r.Checkout.Repository != source.Repository || r.Checkout.Head != base || r.Checkout.Branch != p.Branch || opts.Sparse != nil && !r.Checkout.Sparse {
		return r, errors.New("worktree does not match reservation")
	}
	if len(p.Init) > 0 {
		r.Phase = "initializing"
		if err = r.write(folder); err != nil {
			return r, err
		}
		boot, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err = checkInit(source, base, p); err != nil {
			return r, err
		}
		home := filepath.Join(folder, "home")
		if err = os.Mkdir(home, 0700); err != nil {
			return r, err
		}
		if err = job.Initialize(boot, path, home, p.Init); err != nil {
			return r, fmt.Errorf("workspace initialization failed: %w", err)
		}
		if err = r.Checkout.Check(ctx, true); err != nil {
			return r, err
		}
	}
	r.Phase = "ready"
	return r, r.write(folder)
}

func Assign(ctx context.Context, root, id, owner, phase string) error {
	folder, err := dir(root, id)
	if err != nil {
		return err
	}
	lock, err := state.Lock(filepath.Join(folder, "lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	r, err := Load(root, id)
	if err != nil {
		return err
	}
	if r.Owner != owner || phase != "assigned" && phase != "running" && phase != "released" {
		return errors.New("invalid workspace assignment")
	}
	if err = r.Validate(ctx); err != nil {
		return err
	}
	r.Phase = phase
	return r.write(folder)
}

// A released checkout is eligible only if its identity and tip match the
// original reservation. Git's own non-forced check remains the last guard.
func Remove(ctx context.Context, root, id, owner string) error {
	folder, err := dir(root, id)
	if err != nil {
		return err
	}
	lock, err := state.Lock(filepath.Join(folder, "lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	r, err := Load(root, id)
	if err != nil {
		return err
	}
	if r.Owner != owner {
		return errors.New("owner mismatch")
	}
	if err = r.CanRemove(ctx); err != nil {
		return err
	}
	if _, err = git(ctx, r.Source.Path, "worktree", "remove", "--", r.Checkout.Path); err != nil {
		return err
	}
	r.Phase = "removed"
	return r.write(folder)
}

// Claim binds a prepared, unattached worktree at most once. A client
// that lost the reply can reconcile using Owner and Phase.
func Claim(ctx context.Context, root, id, owner string) (Record, error) {
	folder, err := dir(root, id)
	if err != nil {
		return Record{}, err
	}
	lock, err := state.Lock(filepath.Join(folder, "lock"))
	if err != nil {
		return Record{}, err
	}
	defer lock.Close()
	rec, err := Load(root, id)
	if err != nil {
		return Record{}, err
	}
	if owner == "" || rec.Phase != "ready" && !(rec.Phase == "assigned" && rec.Owner == owner) {
		return rec, errors.New("another thread owns the worktree")
	}
	if err = rec.Validate(ctx); err != nil {
		return rec, err
	}
	rec.Owner, rec.Phase = owner, "assigned"
	return rec, rec.write(folder)
}
