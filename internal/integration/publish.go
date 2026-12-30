package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

// A plan is a preview, not a capability. Validate the actor, destination
// and revision again immediately before making the single remote write.
type Plan struct {
	Source      string `json:"source"`
	Target      string `json:"target"`
	Actor       string `json:"actor"`
	Version     string `json:"version"`
	State       string `json:"state,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Base        string `json:"base,omitempty"`
	BaseVersion string `json:"base_version,omitempty"`
	Revision    string `json:"revision,omitempty"`
	Draft       bool   `json:"draft,omitempty"`
	Fork        bool   `json:"fork,omitempty"`
	Hook        string `json:"hook,omitempty"`
	Remote      string `json:"remote,omitempty"`
}

type Publication struct {
	Plan    Plan   `json:"plan"`
	Action  string `json:"action"`
	Title   string `json:"title,omitempty"`
	Body    string `json:"body,omitempty"`
	ReplyTo int64  `json:"reply_to,omitempty"`
	Method  string `json:"method,omitempty"`
	Job     string `json:"job,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Stack   []Plan `json:"stack,omitempty"`
}

var sha = regexp.MustCompile("^[a-fA-F0-9]{40}$")

func githubRead(ctx context.Context, dst any, args ...string) error {
	b, err := gh(ctx, nil, args...)
	if err != nil {
		return err
	}
	if json.Unmarshal(b, dst) != nil {
		return errors.New("invalid GitHub response")
	}
	return nil
}

func prepareBranch(ctx context.Context) (Plan, error) {
	var p Plan
	branch, err := git(ctx, "branch", "--show-current")
	if err != nil {
		return p, err
	}
	if branch == "" {
		return p, errors.New("check out a branch before creating a pull request")
	}
	head, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return p, err
	}
	var repo struct {
		URL              string
		DefaultBranchRef struct{ Name string }
	}
	if err = githubRead(ctx, &repo, "repo", "view", "--json", "url,defaultBranchRef"); err != nil {
		return p, err
	}
	u, err := resource.GitHubRepository(repo.URL)
	if err != nil || checkGitHubHost(u) != nil || repo.DefaultBranchRef.Name == "" || !sha.MatchString(head) {
		return p, errors.New("could not verify repository or revision")
	}
	if branch == repo.DefaultBranchRef.Name {
		return p, errors.New("current branch is the default branch")
	}
	var remote struct {
		Name   string
		Commit struct{ SHA string }
	}
	path := "repos" + u.Path + "/branches/" + url.PathEscape(branch)
	if err = githubRead(ctx, &remote, "api", "--hostname", u.Host, path); err != nil {
		return p, fmt.Errorf("verify the published branch first: %w", err)
	}
	if branch != remote.Name || remote.Commit.SHA != head {
		return p, errors.New("remote branch differs from the checkout; push it explicitly first")
	}
	return Plan{Source: "worktree", Target: repo.URL, Version: head, Branch: branch, Base: repo.DefaultBranchRef.Name}, nil
}

func Prepare(ctx context.Context, target string) (Plan, error) {
	var p Plan
	if target == "" {
		branch, err := prepareBranch(ctx)
		if err != nil {
			return p, err
		}
		p = branch
	} else {
		kind, source, fields := "pr", "github-pr", "url,headRefOid,headRefName,baseRefName,baseRefOid,state,updatedAt,isDraft,isCrossRepository"
		if _, err := githubTarget(source, target); err != nil {
			kind, source, fields = "issue", "github-issue", "url,updatedAt,state"
			if _, err := githubTarget(source, target); err != nil {
				return p, err
			}
		}
		var object githubItem
		if err := githubRead(ctx, &object, kind, "view", target, "--json", fields); err != nil {
			return p, err
		}
		if target != object.URL || object.State == "" {
			return p, errors.New("GitHub target changed")
		}
		p = Plan{Source: source, Target: target, State: object.State, Version: object.UpdatedAt}
		if kind == "pr" {
			p.Version = object.HeadRefOid
			p.Branch, p.Base, p.BaseVersion, p.Revision = object.HeadRefName, object.BaseRefName, object.BaseRefOid, object.UpdatedAt
			p.Draft, p.Fork = object.IsDraft, object.IsCrossRepository
			if !sha.MatchString(p.Version) {
				return Plan{}, errors.New("invalid pull request head")
			}
		}
		if p.Version == "" {
			return Plan{}, errors.New("missing GitHub revision")
		}
	}
	u, _ := url.Parse(p.Target)
	var user struct{ Login string }
	if err := githubRead(ctx, &user, "api", "--hostname", u.Host, "user"); err != nil {
		return Plan{}, err
	}
	if user.Login == "" {
		return Plan{}, errors.New("GitHub account unavailable")
	}
	p.Actor = user.Login
	return p, nil
}

func (l Ledger) Publish(ctx context.Context, in Publication) (string, error) {
	if len(in.Body) > 65536 || strings.ContainsRune(in.Body, 0) {
		return "", errors.New("invalid comment or body")
	}
	if in.Action == "push" {
		return l.push(ctx, in)
	}
	if err := checkPublication(in); err != nil {
		return "", err
	}
	if len(in.Stack) > 0 {
		targets := make([]string, len(in.Stack))
		for i, p := range in.Stack {
			targets[i] = p.Target
		}
		fresh, err := Stack(ctx, targets)
		if err != nil || !slices.Equal(fresh, in.Stack) || !slices.Contains(fresh, in.Plan) {
			return "", errors.New("recheck the complete pull request stack")
		}
	}
	lookup := in.Plan.Target
	if in.Action == "create-pr" {
		lookup = ""
	}
	if lookup == "" && in.Action != "create-pr" {
		return "", errors.New("missing GitHub target")
	}
	p, err := Prepare(ctx, lookup)
	if err != nil {
		return "", err
	}
	if p != in.Plan {
		return "", errors.New("account, target or revision changed; refresh before publishing")
	}
	u, _ := url.Parse(p.Target)
	parts := strings.Split(u.Path, "/")
	base := "repos/" + parts[1] + "/" + parts[2]
	method, endpoint := "POST", ""
	payload := map[string]any{}
	if p.Source == "worktree" {
		if in.Action != "create-pr" || in.Title == "" || oneLine(in.Title) != in.Title {
			return "", errors.New("expected a single line draft PR title")
		}
		endpoint = base + "/pulls"
		payload = map[string]any{"head": p.Branch, "base": p.Base, "title": in.Title, "body": in.Body, "draft": true}
	} else {
		if in.Title != "" && in.Action != "edit" {
			return "", errors.New("unexpected title")
		}
		number := parts[4]
		switch in.Action {
		case "edit", "ready", "update-branch", "merge", "queue", "rerun":
			if p.Source != "github-pr" || p.State != "OPEN" {
				return "", errors.New("select an open PR")
			}
			return l.changePull(ctx, in, u, base, number)
		case "close-issue", "reopen-issue":
			if p.Source != "github-issue" || in.Body != "" {
				return "", errors.New("expected an issue state change")
			}
			state := "closed"
			if in.Action == "reopen-issue" {
				state = "open"
			}
			if strings.EqualFold(state, p.State) {
				return "", errors.New("issue already " + state)
			}
			method, endpoint = "PATCH", base+"/issues/"+number
			payload["state"] = state
		case "comment":
			if strings.TrimSpace(in.Body) == "" {
				return "", errors.New("empty comment")
			}
			endpoint = base + "/issues/" + number + "/comments"
			payload["body"] = in.Body
		case "reply", "approve", "request-changes", "review":
			if p.Source != "github-pr" || p.State != "OPEN" {
				return "", errors.New("an open PR is required")
			}
			if in.Action != "approve" && strings.TrimSpace(in.Body) == "" {
				return "", errors.New("empty review or reply")
			}
			pull := base + "/pulls/" + number
			if in.Action == "reply" {
				if in.ReplyTo < 1 {
					return "", errors.New("select a review comment")
				}
				id := strconv.FormatInt(in.ReplyTo, 10)
				var comment struct {
					ID     int64
					URL    string `json:"pull_request_url"`
					Parent int64  `json:"in_reply_to_id"`
				}
				if err = githubRead(ctx, &comment, "api", "--hostname", u.Host, base+"/pulls/comments/"+id); err != nil {
					return "", err
				}
				if comment.ID != in.ReplyTo || !strings.HasSuffix(comment.URL, "/"+pull) {
					return "", errors.New("comment belongs to another pull request")
				}
				if comment.Parent > 0 {
					id = strconv.FormatInt(comment.Parent, 10)
				}
				endpoint = pull + "/comments/" + id + "/replies"
			} else {
				endpoint = pull + "/reviews"
				payload["event"] = map[string]string{"approve": "APPROVE", "review": "COMMENT", "request-changes": "REQUEST_CHANGES"}[in.Action]
				payload["commit_id"] = p.Version
			}
			if in.Body != "" {
				payload["body"] = in.Body
			}
		default:
			return "", errors.New("unknown GitHub action")
		}
	}
	if in.Action != "reply" && in.ReplyTo != 0 {
		return "", errors.New("unexpected reply target")
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return l.apply(ctx, publicationIntent(in), func() (string, error) {
		raw, err := gh(ctx, bytes.NewReader(b), "api", "--hostname", u.Host, "--method", method, endpoint, "--input", "-")
		var result struct {
			URL string `json:"html_url"`
		}
		if err != nil || json.Unmarshal(raw, &result) != nil || !strings.HasPrefix(result.URL, "https://"+u.Host+"/") {
			// Never retry a timed-out POST. The caller must inspect the destination.
			return "", errors.New("GitHub write not confirmed; check " + p.Target + " before retrying")
		}
		return result.URL, nil
	})
}
