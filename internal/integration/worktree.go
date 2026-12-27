package integration

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

func git(ctx context.Context, args ...string) (string, error) {
	b, err := command(ctx, "git", args, environment("GIT_DIR=", "GIT_WORK_TREE=", "GIT_COMMON_DIR=", "GIT_INDEX_FILE="), nil)
	return strings.TrimSuffix(string(b), "\n"), err
}

func worktrees(ctx context.Context, q Query) (Result, error) {
	if q.Search != "" {
		return Result{}, errors.New("worktree accepts --list or --target")
	}
	if !q.List && q.Target == "" {
		root, err := git(ctx, "rev-parse", "--show-toplevel")
		if err != nil {
			return Result{}, err
		}
		q.Target = root
	}
	raw, err := git(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return Result{}, err
	}
	var result Result
	for _, entry := range strings.Split(raw, "\x00\x00") {
		if entry == "" {
			continue
		}
		fields := strings.Split(entry, "\x00")
		path, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok || !filepath.IsAbs(path) {
			return Result{}, errors.New("invalid git worktree list")
		}
		if q.Target != "" && q.Target != path {
			continue
		}
		item := Item{Reference: resource.Reference{Source: "worktree", Target: path, Title: filepath.Base(path)}, State: "detached"}
		for _, field := range fields[1:] {
			key, value, _ := strings.Cut(field, " ")
			switch key {
			case "HEAD":
				item.Head = value
			case "branch":
				item.Branch = strings.TrimPrefix(value, "refs/heads/")
				item.State = "branch"
				item.Title = item.Branch
			case "prunable", "bare":
				item.State = key
			}
		}
		result.Items = append(result.Items, item)
	}
	if q.Target != "" && len(result.Items) == 0 {
		return Result{}, errors.New("worktree is not registered in this repository")
	}
	return result, nil
}
