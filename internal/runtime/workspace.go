package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

func (m *manager) replay(q Request) (Response, bool) {
	key := digest(q.Token)
	for _, s := range m.threads {
		for _, rec := range s.receipts {
			if rec.Key != key {
				continue
			}
			if !q.Scope.matches(s) {
				return Response{Error: "thread unavailable"}, true
			}
			if q.Action != "lookup" && rec.Fingerprint != q.fingerprint {
				return Response{Error: "request token reused with different arguments"}, true
			}
			out := m.view(s)
			out.RunID, out.Route, out.RequestID, out.Replayed = rec.Run, rec.Route, rec.Item, true
			if item := s.record(rec.Run); item != nil {
				out.Status = item.Status
				out.Output = s.outputFor(rec.Run)
			} else if rec.Route == "queue" {
				out.Reason = "no longer queued"
				for _, p := range s.queue {
					if p.ID == rec.Item {
						out.Reason = "queued"
						if p.Unconfirmed {
							out.Reason = "unconfirmed"
						}
					}
				}
			}
			if rec.State != "" {
				out.Reason = rec.State
			}
			return out, true
		}
	}
	return Response{}, false
}

func (s *session) setLocation(l workspace.Location) {
	s.Repository, s.Checkout, s.Branch, s.Directory = l.Repository, l.Path, l.Branch, l.Identity
	if s.Base == "" {
		s.Base = l.Head
	}
}

func (m *manager) place(s *session, q Request, reg project.Registry) error {
	root := m.stateRoot()
	if q.Isolation == "" {
		q.Isolation = "shared"
	}
	if q.Isolation != "worktree" && q.Isolation != "shared" {
		return errors.New("unknown workspace isolation")
	}
	if (q.Base != "" || q.Branch != "" || q.Remote || len(q.Init) > 0 || q.Trust != "") && (q.Isolation != "worktree" || q.Workspace != "") {
		return errors.New("new worktree settings require a new worktree")
	}
	if (s.Plan || s.ReviewID != "") && len(q.Init) > 0 {
		return errors.New("initialization is disabled for read-only work")
	}
	if s.Project == "" && !q.TrackChanges && q.Isolation == "shared" && q.Workspace == "" && !inGit(s.Cwd) {
		return nil
	}
	// Only called with an unpublished session or a private copy for a move.
	m.Unlock()
	defer m.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 44*time.Second)
	defer cancel()
	var l workspace.Location
	var err error
	if s.Project != "" {
		p, e := reg.Find(s.Project)
		if e != nil {
			return e
		}
		if real, err := filepath.EvalSymlinks(s.Cwd); err == nil {
			if folder, ok := p.LocalFolder(real); ok {
				if q.Isolation != "shared" || q.Workspace != "" || q.TrackChanges || q.ExpectedHead != "" || s.Repository != "" {
					return errors.New("Git operations require a registered repository")
				}
				if folder.Identity != s.cwdID {
					return errors.New("project folder was replaced")
				}
				s.Isolation, s.Directory, s.Checkout = "shared", folder.Identity, folder.Path
				return s.checkDirectory()
			}
		}
		repo, e := p.Repository(ctx, s.Cwd)
		if e != nil {
			return e
		}
		l = repo.Location
	} else {
		l, err = workspace.Inspect(ctx, s.Cwd)
		if err != nil {
			if !q.TrackChanges && q.Isolation == "shared" && q.Workspace == "" {
				return nil
			}
			return err
		}
	}
	if s.Repository != "" && s.Repository != l.Repository {
		return errors.New("different source repository")
	}
	s.Isolation = q.Isolation
	if q.Workspace != "" {
		rec, e := workspace.Load(root, q.Workspace)
		if e != nil {
			return e
		}
		if rec.Checkout.Repository != l.Repository {
			return errors.New("registered checkout is in another repository")
		}
		rec, e = workspace.Claim(ctx, root, q.Workspace, s.ID)
		if e != nil {
			return e
		}
		s.Isolation, s.WorkspaceID, s.Base, s.Cwd = "worktree", rec.ID, rec.Base, rec.Checkout.Path
		l = rec.Checkout
	} else if q.Isolation == "worktree" {
		p := workspace.Plan{Project: s.Project, Selection: "explicit", Path: s.Cwd, Base: q.Base, Branch: q.Branch, Remote: q.Remote, Init: q.Init, Trust: q.Trust}
		source, base, e := workspace.Resolve(ctx, p)
		if e != nil {
			return e
		}
		if source.Repository != l.Repository {
			return errors.New("source changed during setup")
		}
		key := uid()
		if q.Token != "" {
			key = digest([]string{m.provider, q.Token, "checkout"})[:32]
		}
		rec, e := workspace.Prepare(ctx, root, key, s.ID, source, base, p)
		if e != nil {
			return fmt.Errorf("worktree %s: %w", key, e)
		}
		if e = workspace.Assign(ctx, root, rec.ID, s.ID, "assigned"); e != nil {
			return e
		}
		s.WorkspaceID, s.Base, s.Cwd = rec.ID, base, rec.Checkout.Path
		l = rec.Checkout
	}
	if q.Action == "transfer-receive" {
		current, e := workspace.CheckTransfer(ctx, l.Path)
		if e != nil || l.Identity != current.Identity || current.Head != q.ExpectedHead || current.Branch != q.MoveBranch {
			return errors.New("destination checkout changed during transfer")
		}
	}
	s.setLocation(l)
	s.cwdID = ""
	return s.checkDirectory()
}
func inGit(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

func (r *run) prepareRun() (*os.File, error) {
	if err := r.prepareAssignment(); err != nil {
		return nil, err
	}
	r.Lock()
	s := r.s
	cwd, identity, owner, managed, tracked, branch, repo := s.Cwd, cmp.Or(s.Directory, s.cwdID), s.ID, s.WorkspaceID, s.TrackChanges, s.Branch, s.Repository
	root := r.stateRoot()
	expected := ""
	if rec := s.record(r.key.Turn); rec != nil {
		expected = rec.ExpectedHead
	}
	r.Unlock()
	if repo != "" || tracked || expected != "" {
		l, e := workspace.Inspect(r.ctx, cwd)
		if e != nil || repo != "" && (l.Repository != repo || l.Branch != branch) || l.Identity != identity || expected != "" && l.Head != expected {
			return nil, errors.New("repository, directory or branch changed since assignment")
		}
	}
	if managed != "" {
		if e := workspace.Assign(r.ctx, root, managed, owner, "running"); e != nil {
			return nil, e
		}
	}
	lease, e := workspace.Lease(root, identity, false)
	if e != nil {
		return nil, e
	}
	if tracked {
		snap, err := workspace.Capture(r.ctx, root, cwd, owner, r.key.Turn, "before")
		if err != nil {
			lease.Close()
			return nil, err
		}
		r.Lock()
		if rec := s.record(r.key.Turn); rec != nil {
			rec.Before = snap.ID
		}
		r.Unlock()
	}
	return lease, nil
}
func (r *run) afterFiles() {
	r.Lock()
	s := r.s
	cwd, id, managed, root := s.Cwd, s.ID, s.WorkspaceID, r.stateRoot()
	rec := s.record(r.key.Turn)
	take := rec != nil && rec.Before != ""
	commit := rec != nil && (managed != "" || s.TaskID != "") && s.Base != "" && s.ReviewID == ""
	base := s.Base
	identity, repo := s.cwdID, s.Repository
	r.Unlock()
	if !take && managed == "" && !commit {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if commit {
		if l, err := workspace.Inspect(ctx, cwd); err == nil && (repo == "" || repo == l.Repository) && l.Identity == identity {
			r.Lock()
			if rec := s.record(r.key.Turn); rec != nil {
				rec.Head = l.Head
			}
			r.Unlock()
			if managed != "" && base != l.Head {
				if _, e := workspace.RecordResult(ctx, root, managed, id, l.Head, ""); e != nil {
					r.Lock()
					if rec := s.record(r.key.Turn); rec != nil {
						rec.FileError = "could not retain checkout commit"
					}
					r.Unlock()
				}
			}
		}
	}
	if managed != "" {
		if err := workspace.Assign(ctx, root, managed, id, "assigned"); err != nil {
			r.Lock()
			s.PausedReason = "verify worktree identity before resuming"
			s.NeedInput = true
			r.Unlock()
		}
	}
	if take {
		snap, err := workspace.Capture(ctx, root, cwd, id, r.key.Turn, "after")
		r.Lock()
		defer r.Unlock()
		rec = s.record(r.key.Turn)
		if err != nil {
			rec.FileError = err.Error()
			s.PausedReason = "after-checkpoint unavailable"
			s.NeedInput = true
		} else {
			rec.After = snap.ID
		}
	}
}

// CheckoutUsers reads the indexes without starting another daemon. It
// fails closed when the active set cannot be reconstructed.
func CheckoutUsers(root, identity string) ([]string, error) {
	if identity == "" {
		return nil, errors.New("missing checkout identity")
	}
	var ids []string
	for _, provider := range []string{"codex", "claude-code", "claude", "bedrock"} {
		dir := filepath.Join(root, provider)
		if err := state.PrivateDir(dir, false); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		index, _, e := readIndex(filepath.Join(dir, "threads.json"), false)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, e
		}
		for _, s := range index.Threads {
			if s.Deleted || s.Transferred {
				continue
			}
			if s.Directory == identity || s.CwdID == identity {
				ids = append(ids, provider+"/"+s.ID)
			}
		}
	}
	slices.Sort(ids)
	return ids, nil
}

func (m *manager) locationAction(q Request, s *session) Response {
	res := m.view(s)
	root, id, cwd, identity := m.stateRoot(), s.ID, s.Cwd, cmp.Or(s.Directory, s.cwdID)
	ids := slices.Clone(s.manual)
	for _, rec := range s.runs {
		if rec.Before != "" {
			ids = append(ids, rec.Before)
		}
		if rec.After != "" {
			ids = append(ids, rec.After)
		}
	}
	if q.Action == "snapshot-list" {
		res.Snapshots = ids
		return res
	}
	if q.Action == "move" {
		return m.move(s, q)
	}
	if q.Action != "diff" && (s.active != nil || s.awaitingReview() || s.changing || s.Transferred || s.ReviewID != "" || s.TaskID != "" || len(s.queue) > 0) {
		return Response{Error: "checkout has outstanding or read-only work"}
	}
	if q.Action == "restore" {
		if s.Plan || q.Expected == "" || q.Source == "" {
			return Response{Error: "specify the restore checkpoint and expected after-checkpoint on a writable thread"}
		}
		if _, err := m.authorize(s.Summary, false); err != nil {
			return Response{Error: err.Error()}
		}
	}
	if q.Run != "" && q.Action == "diff" {
		rec := s.record(q.Run)
		if rec == nil {
			return Response{Error: "unknown run"}
		}
		q.Source, q.Expected = rec.Before, rec.After
	}
	if q.Action != "checkpoint" && (!slices.Contains(ids, q.Source) || !slices.Contains(ids, q.Expected)) {
		return Response{Error: "select two available checkpoints from this thread"}
	}
	if q.Action != "diff" {
		s.changing = true
		defer func() { s.changing = false }()
	}
	m.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var data string
	var snap workspace.Snapshot
	var err error
	switch q.Action {
	case "diff":
		data, err = workspace.Diff(ctx, root, q.Source, q.Expected, id, q.Mode)
	case "checkpoint":
		snap, err = workspace.Capture(ctx, root, cwd, id, uid(), "manual")
	case "restore":
		var users []string
		users, err = CheckoutUsers(root, identity)
		if err == nil && (len(users) != 1 || users[0] != m.provider+"/"+id) {
			err = errors.New("checkout is shared, cannot restore")
		}
		var after workspace.Snapshot
		if err == nil {
			after, err = workspace.LoadSnapshot(root, q.Expected)
		}
		if err == nil && after.Location.Identity != identity {
			err = errors.New("checkpoint belongs to the previous checkout")
		}
		if err == nil {
			err = workspace.Restore(ctx, root, id, q.Source, q.Expected)
		}
	default:
		err = errors.New("invalid workspace action")
	}
	m.Lock()
	if err != nil {
		return Response{Error: err.Error()}
	}
	if q.Action == "checkpoint" {
		s.manual = append(s.manual, snap.ID)
		if e := m.save(); e != nil {
			s.manual = s.manual[:len(s.manual)-1]
			return Response{Error: e.Error()}
		}
		res.Snapshots = []string{snap.ID}
	}
	if q.Action == "diff" {
		var next int
		res.Text, next, res.Partial = page(data, q.Offset, q.Limit)
		if res.Partial {
			res.Next = fmt.Sprint(next)
		}
	}
	return res
}

func (m *manager) move(s *session, q Request) Response {
	if s.active != nil || s.awaitingReview() || len(s.queue) != 0 || s.TaskID != "" || len(s.children) > 0 || s.ReviewID != "" || s.Transferred || s.changing || s.output != nil && s.output.Submitted == "" {
		return Response{Error: "only move a quiescent independent thread"}
	}
	if q.Expected == "" || q.Expected != s.cwdID || q.Workspace == "" && q.Isolation != "worktree" {
		return Response{Error: "confirm the original directory identity and select a worktree"}
	}
	if _, e := m.authorize(s.Summary, false); e != nil {
		return Response{Error: e.Error()}
	}
	reg, e := project.Read(m.stateRoot())
	if e != nil {
		return Response{Error: e.Error()}
	}
	if q.Run != "" {
		if _, e = excerpt(s, q.Run, q.Limit, true); e != nil {
			return Response{Error: e.Error()}
		}
	}
	if q.Prompt != "" {
		if e = q.checkPrompt(); e != nil {
			return Response{Error: e.Error()}
		}
	}
	copy := &session{Summary: s.Summary, cwdID: s.cwdID}
	s.changing = true
	err := m.place(copy, q, reg)
	s.changing = false
	if err != nil {
		return Response{Error: err.Error()}
	}
	if m.closed || copy.Repository != s.Repository || copy.cwdID == s.cwdID || s.checkDirectory() != nil || copy.checkDirectory() != nil {
		return Response{Error: "checkout changed, inspect workspace list"}
	}
	prev, prevID := s.Summary, s.cwdID
	s.Summary, s.cwdID = copy.Summary, copy.cwdID
	s.WaitingStart, s.Native, s.ActualModel = true, "", ""
	s.ContextSource, s.ContextRun, s.ContextLimit = "", q.Run, q.Limit
	if q.Token != "" {
		s.receipts = append(s.receipts, Receipt{Key: digest(q.Token), Fingerprint: q.fingerprint, Route: "move"})
	}
	if err = m.save(); err != nil {
		if q.Token != "" {
			s.receipts = s.receipts[:len(s.receipts)-1]
		}
		s.Summary, s.cwdID = prev, prevID
		return Response{Error: err.Error()}
	}
	if s.claude != nil {
		s.claude.retire()
	}
	s.codexModel, s.codexEffort, s.codexPlan = "", "", false
	if q.Prompt != "" {
		q.Token = ""
		if err = m.start(s, q, ""); err != nil {
			res := m.view(s)
			res.Error = "moved, resume paused: " + err.Error()
			return res
		}
	}
	return m.view(s)
}
