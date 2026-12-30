package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A guide only needs paths, change counts and hunk headers. Never check
// out a pull request, load its Git configuration or execute its code.
type Guide struct {
	Plan           Plan
	Summary, Focus string
	Sections       []string
	Truncated      bool
}

func PullGuide(ctx context.Context, target, head string) (Guide, error) {
	var g Guide
	p, err := Prepare(ctx, target)
	if err != nil || p.Source != "github-pr" || p.Version != head || !sha.MatchString(p.BaseVersion) {
		return g, errors.New("select a current pull request revision")
	}
	diff, err := gh(ctx, nil, "pr", "diff", target, "--color", "never")
	if err != nil || len(diff) == 0 {
		return g, errors.New("pull request diff unavailable or too large")
	}
	parent, err := os.MkdirTemp("", "mimori-guide-*")
	if err != nil {
		return g, err
	}
	defer os.RemoveAll(parent)
	dir := filepath.Join(parent, "view")
	if err = os.Mkdir(dir, 0700); err != nil {
		return g, err
	}
	if err = os.WriteFile(filepath.Join(dir, "changes.diff"), diff, 0400); err != nil {
		return g, err
	}
	if err = os.Chmod(dir, 0500); err != nil {
		return g, err
	}
	defer os.Chmod(dir, 0700)
	cmd := exec.CommandContext(ctx, "git", "--no-pager", "--no-optional-locks", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "apply", "--numstat", "--summary", "--", "changes.diff")
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CEILING_DIRECTORIES=" + parent, "HOME=" + dir, "LC_ALL=C"}
	data, err := cmd.Output()
	if err != nil || len(data) == 0 {
		return g, errors.New("cannot inspect the isolated diff")
	}
	if again, err := Prepare(ctx, target); err != nil || again != p {
		return g, errors.New("pull request changed while preparing the guide")
	}
	g.Plan = p
	if len(data) > 65536 {
		data = data[:65536]
		g.Truncated = true
	}
	g.Summary = redact(string(data))
	sections, tests := 0, 0
	for line := range strings.SplitSeq(string(diff), "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			sections++
			if strings.Contains(strings.ToLower(line), "test") {
				tests++
			}
		} else if !strings.HasPrefix(line, "@@ ") {
			continue
		}
		if len(g.Sections) < 160 {
			g.Sections = append(g.Sections, oneLine(redact(line)))
		} else {
			g.Truncated = true
		}
	}
	g.Focus = fmt.Sprintf("%d changed files, %d paths matching test. Review the file summary first, then the affected sections and their tests.", sections, tests)
	return g, nil
}
