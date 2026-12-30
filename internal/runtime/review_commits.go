package runtime

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"time"

	"github.com/ttak0422/mimori/v2/internal/orchestration"
)

type reviewTarget struct{ TaskID, Base, Head string }

var commitTool = spec("mimori_review_commits", "Read one assigned, immutable base-to-head comparison. Use . for all paths or narrow to a relative path.", "taskId", "path")
var fullObject = regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$")

// The parent supplies receipt IDs, never ambient paths, branches or arbitrary
// revisions. Git can read an unpublished commit through the shared object store.
func (r *run) reviewTargets(a assignment) (string, error) {
	if a.ReviewTasks == nil {
		return "", nil
	}
	if a.Role != "review" || len(a.ReviewTasks) == 0 || len(a.ReviewTasks) > orchestration.MaxSiblings {
		return "", errors.New("expected one or more completed tasks for a read-only reviewer")
	}
	var targets []reviewTarget
	used := map[string]bool{}
	for _, id := range a.ReviewTasks {
		var item *review
		for _, v := range r.s.children {
			if v.ID == id && v.Owner.Parent.Thread == r.s.ID && v.Owner.Native == r.s.Native && v.Owner.Project == r.s.cwdID && v.Owner.Provider == r.provider {
				item = v
				break
			}
		}
		if used[id] || item == nil || item.State != orchestration.Completed || !fullObject.MatchString(item.Base) || !fullObject.MatchString(item.Head) {
			return "", errors.New("no confirmed base and head for this delegate")
		}
		used[id] = true
		targets = append(targets, reviewTarget{id, item.Base, item.Head})
	}
	return string(raw(targets)), nil
}

func (r *run) reviewCommits(id, path string) (fields, error) {
	for _, target := range r.patches {
		if id != target.TaskID || !fullObject.MatchString(target.Base) || !fullObject.MatchString(target.Head) {
			continue
		}
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", "--no-pager", "--no-replace-objects", "--no-optional-locks", "--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--no-color", target.Base, target.Head, "--", path)
		cmd.Dir = r.s.Cwd
		cmd.Env = append(env("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
		cmd.WaitDelay = 250 * time.Millisecond
		var out boundedOutput
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return nil, errors.New("assigned commits unavailable or patch exceeds 64 KiB, narrow the path")
		}
		return fields{"taskId": id, "base": target.Base, "head": target.Head, "diff": out.buf.String()}, nil
	}
	return nil, errors.New("unassigned review task")
}
