package workspace

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

// Origin returns only a repository identity. Never store URL userinfo,
// passwords, query strings or local absolute paths as remote credentials.
func Origin(ctx context.Context, path string) string {
	v, err := git(ctx, path, "remote", "get-url", "origin")
	if err != nil || strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return ""
	}
	host, name := "", ""
	if u, err := url.Parse(v); err == nil && (u.Scheme == "ssh" || u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "git") {
		host, name = u.Host, u.Path
	} else if _, scp, ok := strings.Cut(v, "@"); ok {
		host, name, _ = strings.Cut(scp, ":")
		if strings.ContainsAny(host, "/ @?#") {
			return ""
		}
	}
	name = strings.TrimSuffix(strings.Trim(name, "/"), ".git")
	if host == "" || name == "" || !filepath.IsLocal(name) || strings.ContainsAny(name, "?#@") {
		return ""
	}
	return strings.ToLower(host) + "/" + name
}

func Clone(ctx context.Context, source, dest string) (Location, error) {
	return CloneFiltered(ctx, source, dest, "", 0)
}

func CloneFiltered(ctx context.Context, source, dest, filter string, depth int) (Location, error) {
	if filter != "" && filter != "blob:none" && filter != "tree:0" || depth < 0 || depth > 1000000 {
		return Location{}, errors.New("unsupported clone filter or depth")
	}
	if !filepath.IsAbs(dest) || source == "" || strings.HasPrefix(source, "-") || strings.IndexFunc(source, unicode.IsControl) >= 0 {
		return Location{}, errors.New("expected an absolute destination and a source")
	}
	if _, e := os.Lstat(dest); !os.IsNotExist(e) {
		return Location{}, errors.New("clone destination already exists or is unavailable")
	}
	if !filepath.IsAbs(source) {
		u, e := url.Parse(source)
		if e != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "ssh" || u.User != nil && (u.Scheme != "ssh" || u.User.String() != "git") {
			return Location{}, errors.New("use a credential-free HTTPS or SSH URL, or an absolute local source")
		}
	}
	args := []string{"clone", "--no-local", "--no-recurse-submodules"}
	if filter != "" {
		args = append(args, "--filter="+filter)
	}
	if depth != 0 {
		args = append(args, "--depth="+strconv.Itoa(depth))
	}
	if _, err := command(ctx, filepath.Dir(dest), []string{"GIT_ALLOW_PROTOCOL=https:ssh:file", "GIT_NO_LAZY_FETCH=0"}, nil, append(args, "--", source, dest)...); err != nil {
		return Location{}, err
	}
	return Inspect(ctx, dest)
}

// CheckTransfer is intentionally stricter than a normal Git status. A
// remote continuation must be able to reproduce the whole local checkout.
func CheckTransfer(ctx context.Context, path string) (Location, error) {
	l, e := Inspect(ctx, path)
	if e != nil {
		return l, e
	}
	if l.Sparse || l.Submodules || l.Branch == "" || Origin(ctx, path) == "" {
		return l, errors.New("transfer requires a full branch checkout with a known origin")
	}
	path = l.Path
	for _, check := range []struct {
		args   []string
		detail string
	}{
		{[]string{"ls-files", "--unmerged"}, "unresolved Git conflicts"},
		{[]string{"ls-files", "--others", "--ignored", "--exclude-standard", "--directory"}, "ignored content is present"},
		{[]string{"ls-files", "--others", "--exclude-standard", "--directory"}, "untracked content is present"},
		{[]string{"status", "--porcelain", "--ignored", "--untracked-files=all"}, "working tree or index differs from HEAD"},
		{[]string{"ls-files", "--stage", "--", ".lfsconfig", ".gitmodules"}, "nested or LFS repository needs manual transfer"},
	} {
		if v, err := git(ctx, path, check.args...); err != nil {
			return l, err
		} else if v != "" {
			return l, errors.New(check.detail)
		}
	}
	if entries, err := command(ctx, path, nil, nil, "ls-files", "-v", "-z", "--stage"); err != nil {
		return l, err
	} else {
		for entry := range strings.SplitSeq(string(entries), "\x00") {
			if entry != "" && !strings.HasPrefix(entry, "H ") {
				return l, errors.New("index hides tracked files or contains unresolved entries")
			}
			if strings.HasPrefix(entry, "H 160000 ") {
				return l, errors.New("submodule checkout needs manual transfer")
			}
		}
	}
	if files, err := command(ctx, path, nil, nil, "ls-files", "-z"); err != nil {
		return l, err
	} else if data, e := command(ctx, path, nil, files, "check-attr", "-z", "--stdin", "filter"); e != nil || strings.Contains(string(data), "\x00lfs\x00") {
		return l, errors.New("Git LFS content needs manual transfer")
	}
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "BISECT_START", "sequencer"} {
		p, err := git(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", marker)
		if err != nil {
			return l, err
		}
		if _, err = os.Lstat(p); !os.IsNotExist(err) {
			return l, errors.New("finish the current Git operation before transferring")
		}
	}
	if up, err := git(ctx, path, "rev-parse", "--symbolic-full-name", "@{upstream}"); err != nil || up != "refs/remotes/origin/"+l.Branch {
		return l, errors.New("the branch must track its namesake on origin")
	}
	if up, err := commit(ctx, path, "@{upstream}"); err != nil || up != l.Head {
		return l, errors.New("the upstream must point to the exact local commit")
	}
	return l, nil
}
