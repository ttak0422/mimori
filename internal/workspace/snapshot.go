package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ttak0422/mimori/v2/internal/state"
)

// A checkpoint has its own object store. No refs, working files or index
// entries in the user's checkout are changed by taking or diffing it.
type Snapshot struct {
	ID, Owner, Run, Stage, Index, Tree string
	Location                           Location
	At                                 int64
}

func checkpointDir(root, id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", errors.New("invalid checkpoint")
	}
	return filepath.Join(root, "checkpoints", id), nil
}
func LoadSnapshot(root, id string) (Snapshot, error) {
	var s Snapshot
	dir, err := checkpointDir(root, id)
	if err != nil {
		return s, err
	}
	if err = state.ReadJSON(filepath.Join(dir, "state.json"), &s); err != nil {
		return s, err
	}
	if s.ID != id || !object.MatchString(s.Tree) || !object.MatchString(s.Index) || !object.MatchString(s.Location.Head) {
		return s, errors.New("invalid checkpoint record")
	}
	return s, nil
}

// Refuse ambiguous index state and check the input budget before Git
// writes objects. A partial or filtered checkout is never expanded.
func checkSnapshot(ctx context.Context, l Location, root string) error {
	if l.Submodules || l.Sparse {
		return errors.New("sparse checkouts and submodules require repository-level review")
	}
	if rel, err := filepath.Rel(l.Path, root); err != nil || filepath.IsLocal(rel) {
		return errors.New("private checkpoints cannot be inside this repository")
	}
	if s, err := git(ctx, l.Path, "ls-files", "--unmerged"); err != nil || s != "" {
		return errors.New("resolve index conflicts first")
	}
	if s, err := git(ctx, l.Path, "rev-parse", "--shared-index-path"); err != nil || s != "" {
		return errors.New("split index checkpoints are unavailable")
	}
	b, err := command(ctx, l.Path, nil, nil, "ls-files", "-v", "--cached", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	var paths bytes.Buffer
	var total int64
	for _, entry := range bytes.Split(b, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		if len(entry) < 3 || entry[0] != 'H' && entry[0] != '?' {
			return errors.New("index flags prevent a complete checkpoint")
		}
		path := string(entry[2:])
		if !filepath.IsLocal(path) {
			return errors.New("unsafe index path")
		}
		st, err := os.Lstat(filepath.Join(l.Path, path))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !st.Mode().IsRegular() {
			return errors.New("checkout has symlinks, nested repositories or special files")
		}
		if st.Size() > 32<<20 || total+st.Size() > 256<<20 {
			return errors.New("checkout exceeds the checkpoint size limit")
		}
		total += st.Size()
		paths.WriteString(path)
		paths.WriteByte(0)
	}
	data, err := command(ctx, l.Path, nil, paths.Bytes(), "check-attr", "-z", "--stdin", "filter", "working-tree-encoding", "ident")
	if err != nil {
		return err
	}
	for i, v := range bytes.Split(data, []byte{0}) {
		if i%3 == 2 && string(v) != "unspecified" && string(v) != "unset" {
			return errors.New("filtered files require manual checkpoints")
		}
	}
	return nil
}

func storeEnv(dir string, l Location, extras ...string) []string {
	alt := []string{strconv.Quote(filepath.Join(l.Common, "objects"))}
	for _, p := range extras {
		alt = append(alt, strconv.Quote(filepath.Join(p, "objects")))
	}
	return []string{"GIT_OBJECT_DIRECTORY=" + filepath.Join(dir, "objects"), "GIT_INDEX_FILE=" + filepath.Join(dir, "index"), "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strings.Join(alt, string(os.PathListSeparator))}
}

func Capture(ctx context.Context, root, path, owner, run, stage string) (snap Snapshot, err error) {
	if owner == "" || run == "" || stage != "before" && stage != "after" && stage != "manual" {
		return snap, errors.New("expected a checkpoint owner, run and stage")
	}
	l, err := Inspect(ctx, path)
	if err != nil {
		return snap, err
	}
	if err = state.PrivateDir(root, true); err != nil {
		return snap, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return snap, err
	}
	if err = checkSnapshot(ctx, l, root); err != nil {
		return snap, err
	}
	snap = Snapshot{ID: NewID(), Owner: owner, Run: run, Stage: stage, Location: l, At: time.Now().UnixMilli()}
	dir, _ := checkpointDir(root, snap.ID)
	if err = state.PrivateDir(filepath.Dir(dir), true); err != nil {
		return snap, err
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return snap, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	if err = os.Mkdir(filepath.Join(dir, "objects"), 0700); err != nil {
		return snap, err
	}
	index, err := git(ctx, l.Path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return snap, err
	}
	if st, e := os.Lstat(index); e != nil || !st.Mode().IsRegular() || st.Size() > 32<<20 {
		return snap, errors.New("expected a regular Git index")
	}
	original, err := os.ReadFile(index)
	if err != nil {
		return snap, err
	}
	if err = state.Replace(filepath.Join(dir, "index"), original); err != nil {
		return snap, err
	}
	env := storeEnv(dir, l)
	tree := func() (string, error) {
		b, e := command(ctx, l.Path, env, nil, "write-tree")
		v := strings.TrimSpace(string(b))
		if e == nil && !object.MatchString(v) {
			e = errors.New("invalid tree ID")
		}
		return v, e
	}
	if snap.Index, err = tree(); err != nil {
		return snap, err
	}
	if _, err = command(ctx, l.Path, env, nil, "add", "-A", "--", "."); err != nil {
		return snap, err
	}
	if snap.Tree, err = tree(); err != nil {
		return snap, err
	}
	if err = l.Check(ctx, true); err != nil {
		return snap, err
	}
	if b, e := os.ReadFile(index); e != nil || !bytes.Equal(original, b) {
		return snap, errors.New("index changed while taking a checkpoint")
	}
	if err = os.Remove(filepath.Join(dir, "index")); err != nil {
		return snap, err
	}
	return snap, state.WriteJSON(filepath.Join(dir, "state.json"), snap)
}

func Forget(root, id, owner string) error {
	s, err := LoadSnapshot(root, id)
	if err != nil {
		return err
	}
	if s.Owner != owner {
		return errors.New("checkpoint owner changed")
	}
	dir, _ := checkpointDir(root, id)
	return os.RemoveAll(dir)
}

func pair(root, from, to, owner string) (Snapshot, Snapshot, []string, error) {
	a, err := LoadSnapshot(root, from)
	if err != nil {
		return a, Snapshot{}, nil, err
	}
	b, err := LoadSnapshot(root, to)
	if err != nil {
		return a, b, nil, err
	}
	if a.Owner != owner || b.Owner != owner || a.Location.Repository != b.Location.Repository || a.Location.Identity != b.Location.Identity || a.Location.Path != b.Location.Path {
		return a, b, nil, errors.New("different checkpoint owners or locations")
	}
	ad, _ := checkpointDir(root, a.ID)
	bd, _ := checkpointDir(root, b.ID)
	return a, b, storeEnv(ad, a.Location, bd), nil
}
func Diff(ctx context.Context, root, from, to, owner, kind string) (string, error) {
	a, b, env, err := pair(root, from, to, owner)
	if err != nil {
		return "", err
	}
	l, r := a.Tree, b.Tree
	switch kind {
	case "", "run":
	case "all":
		l = a.Location.Head
	case "staged":
		l, r = a.Index, b.Index
	case "unstaged":
		l = b.Index
	default:
		return "", errors.New("unknown diff mode")
	}
	if err = b.Location.Check(ctx, false); err != nil {
		return "", err
	}
	out, err := command(ctx, a.Location.Path, env, nil, "diff", "--no-ext-diff", "--no-textconv", "--no-color", l, r, "--")
	return string(out), err
}

// Lease prevents a managed run from starting during an exclusive restore.
// The identity is shared across provider profiles and symlink spellings.
func Lease(root, identity string, exclusive bool) (*os.File, error) {
	if identity == "" {
		return nil, errors.New("missing working directory identity")
	}
	dir := filepath.Join(root, "leases")
	if err := state.PrivateDir(dir, true); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(identity))))
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("working directory is in use")
	}
	return f, nil
}

// Restore takes the exact after-checkpoint as a compare-and-swap condition.
// The two immutable checkpoints remain available even if an external editor
// races the last filesystem operation. Never reset HEAD or clean untracked files.
func Restore(ctx context.Context, root, owner, before, expected string) error {
	a, b, env, err := pair(root, before, expected, owner)
	if err != nil {
		return err
	}
	if a.Location.Head != b.Location.Head || a.Location.Branch != b.Location.Branch || a.At > b.At {
		return errors.New("cannot restore across commits, branches or a newer checkpoint")
	}
	if err = b.Location.Check(ctx, true); err != nil {
		return err
	}
	lock, err := Lease(root, b.Location.Identity, true)
	if err != nil {
		return err
	}
	defer lock.Close()
	path := b.Location.Path
	index, err := git(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	guard, err := os.OpenFile(index+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("Git index is busy")
	}
	defer os.Remove(index + ".lock")
	if err = guard.Close(); err != nil {
		return err
	}
	live, err := Capture(ctx, root, path, owner, b.Run, "manual")
	if err != nil {
		return err
	}
	defer Forget(root, live.ID, owner)
	if live.Tree != b.Tree || live.Index != b.Index || live.Location.Head != b.Location.Head {
		return errors.New("working files, HEAD or staging changed after the selected run")
	}
	patch, err := command(ctx, path, env, nil, "diff", "--no-ext-diff", "--no-textconv", "--binary", "--no-renames", "--full-index", b.Tree, a.Tree, "--")
	if err != nil {
		return err
	}
	if len(patch) > 0 {
		if _, err = command(ctx, path, env, patch, "apply", "--check", "--whitespace=nowarn", "-"); err != nil {
			return errors.New("cannot apply the full inverse patch")
		}
	}
	if a.Index != b.Index {
		locked := append([]string{}, env...)
		locked = append(locked, "GIT_INDEX_FILE="+index+".lock")
		if _, err = command(ctx, path, locked, nil, "read-tree", a.Index); err != nil {
			return errors.New("cannot reconstruct the original staging area")
		}
	}
	if err = b.Location.Check(ctx, true); err != nil {
		return err
	}
	if len(patch) > 0 {
		if _, err = command(ctx, path, env, patch, "apply", "--whitespace=nowarn", "-"); err != nil {
			return fmt.Errorf("restore not confirmed, inspect retained snapshots: %w", err)
		}
	}
	if a.Index != b.Index {
		if err = os.Rename(index+".lock", index); err != nil {
			return fmt.Errorf("worktree restored, staging not confirmed: %w", err)
		}
	}
	verified, err := Capture(ctx, root, path, owner, a.Run, "manual")
	if err != nil {
		return fmt.Errorf("restore not verified: %w", err)
	}
	defer Forget(root, verified.ID, owner)
	if verified.Tree != a.Tree || verified.Index != a.Index {
		return errors.New("restore verification failed, retained both checkpoints")
	}
	return nil
}
