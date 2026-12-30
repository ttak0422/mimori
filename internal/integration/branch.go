package integration

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

// Use only the approved HTTPS repository through the account named by gh.
// Never inherit a different push URL, a fallback credential or a force refspec.
func authenticatedGit(ctx context.Context, args ...string) (string, error) {
	flags := []string{"-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential", "-c", "http.followRedirects=false", "-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "push.followTags=false", "--no-replace-objects"}
	return git(ctx, append(flags, args...)...)
}
func prePush(ctx context.Context) ([]byte, error) {
	file, err := git(ctx, "rev-parse", "--path-format=absolute", "--git-path", "hooks/pre-push")
	if err != nil || !filepath.IsAbs(file) {
		return nil, errors.New("cannot locate pre-push hook")
	}
	st, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, errors.New("inspect non-regular or oversized pre-push hook manually")
	}
	if st.Mode()&0111 == 0 {
		return nil, nil
	}
	b, err := os.ReadFile(file)
	if err != nil || len(b) == 0 {
		return nil, errors.New("cannot verify pre-push hook")
	}
	return b, nil
}

func PreparePush(ctx context.Context) (Plan, error) {
	p, _, err := pushPlan(ctx)
	return p, err
}

func pushPlan(ctx context.Context) (Plan, []byte, error) {
	var repo struct {
		URL              string
		DefaultBranchRef struct{ Name string }
	}
	var p Plan
	if err := githubRead(ctx, &repo, "repo", "view", "--json", "url,defaultBranchRef"); err != nil {
		return p, nil, err
	}
	u, err := resource.GitHubRepository(repo.URL)
	if err != nil || checkGitHubHost(u) != nil || repo.DefaultBranchRef.Name == "" {
		return p, nil, errors.New("verify the GitHub repository")
	}
	var actor struct{ Login string }
	if err = githubRead(ctx, &actor, "api", "--hostname", u.Host, "user"); err != nil || actor.Login == "" {
		return p, nil, errors.New("verify the GitHub account")
	}
	p = Plan{Source: "branch", Target: repo.URL, Actor: actor.Login, Base: repo.DefaultBranchRef.Name}
	p.Branch, err = git(ctx, "branch", "--show-current")
	if err != nil || p.Branch == "" || p.Branch == p.Base || strings.HasPrefix(p.Branch, "-") {
		return p, nil, errors.New("check out a feature branch")
	}
	p.Version, err = git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || !sha.MatchString(p.Version) {
		return p, nil, errors.New("invalid local revision")
	}
	destination := p.Target + ".git"
	resolved, err := authenticatedGit(ctx, "ls-remote", "--get-url", destination)
	if err != nil || resolved != destination {
		return p, nil, errors.New("refusing a rewritten Git destination")
	}
	if table, err := git(ctx, "config", "--list", "--name-only"); err != nil || strings.Contains(strings.ToLower(table), ".pushinsteadof") {
		return p, nil, errors.New("review Git push URL rewrites manually")
	}
	ref := "refs/heads/" + p.Branch
	result, err := authenticatedGit(ctx, "ls-remote", "--refs", destination, ref)
	if err != nil {
		return p, nil, errors.New("cannot read destination branch")
	}
	if result != "" {
		remote, name, _ := strings.Cut(result, "\t")
		if !sha.MatchString(remote) || name != ref || remote == p.Version {
			return p, nil, errors.New("branch unavailable or already published")
		}
		if _, err = git(ctx, "--no-replace-objects", "merge-base", "--is-ancestor", remote, p.Version); err != nil {
			return p, nil, errors.New("fetch first, only fast-forward updates are supported")
		}
		p.Remote = remote
	}
	hook, err := prePush(ctx)
	if err != nil {
		return p, nil, err
	}
	if len(hook) > 0 {
		p.Hook = fmt.Sprintf("%x", sha256.Sum256(hook))
	}
	return p, hook, nil
}

func (l Ledger) push(ctx context.Context, q Publication) (string, error) {
	if q.Title != "" || q.Body != "" || checkPublication(q) != nil {
		return "", errors.New("unexpected push arguments")
	}
	plan, hook, err := pushPlan(ctx)
	if err != nil || q.Plan != plan {
		return "", errors.New("recheck repository, account, hook and commits before pushing")
	}
	tmp, err := os.MkdirTemp("", "mimori-hook-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if len(hook) > 0 {
		if err = os.WriteFile(filepath.Join(tmp, "pre-push"), hook, 0700); err != nil {
			return "", err
		}
	}
	ref := "refs/heads/" + plan.Branch
	return l.apply(ctx, publicationIntent(q), func() (string, error) {
		// A lease protects both absence and the exact already-checked ancestor.
		_, err := authenticatedGit(ctx, "-c", "core.hooksPath="+tmp, "push", "--no-recurse-submodules", "--porcelain", "--force-with-lease="+ref+":"+plan.Remote, plan.Target+".git", plan.Version+":"+ref)
		if err != nil {
			return "", err
		}
		return plan.Target + "/tree/" + url.PathEscape(plan.Branch), nil
	})
}
