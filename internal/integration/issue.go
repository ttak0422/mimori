package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

type IssueDraft struct {
	Source, Action, Target                         string
	Title, Body, Visibility, Transition, IssueType string `json:",omitempty"`
}
type IssueChoice struct{ ID, Name string }
type IssuePlan struct {
	Draft                                 IssueDraft
	Actor, ID, Version, Verified          string
	State, Assignee, Project, Destination string        `json:",omitempty"`
	Options                               []IssueChoice `json:",omitempty"`
}
type IssueCapability struct {
	Actions, Visibility []string
	Note                string
}

func IssueCapabilities() map[string]IssueCapability {
	common := []string{"search", "get", "create", "comment", "transition"}
	return map[string]IssueCapability{
		"github-issue": {common, []string{"repository"}, "Open or close an issue in the selected repository."},
		"linear":       {common, []string{"team"}, "Use an issue URL or a team URL for creation."},
		"jira":         {common, []string{"project", "internal", "customer"}, "Use an available transition ID. Service requests require an explicit internal or customer comment."},
		"bitbucket":    {[]string{}, []string{}, "Bitbucket Cloud Issues is retired. Bitbucket pull requests remain readable with context bitbucket."},
	}
}
func IssueRead(ctx context.Context, op, source, target, query string, limit int) (Result, error) {
	if !slices.Contains(IssueCapabilities()[source].Actions, op) || op != "search" && op != "get" || op == "get" && (target == "" || query != "") || op == "search" && (target != "" || strings.TrimSpace(query) == "") {
		return Result{}, errors.New("use a supported source and one issue target or search query")
	}
	return Fetch(ctx, Query{Source: source, Target: target, Search: query, Limit: limit})
}
func PrepareIssue(ctx context.Context, d IssueDraft) (IssuePlan, error) {
	var p IssuePlan
	cap, ok := IssueCapabilities()[d.Source]
	if !ok || !slices.Contains(cap.Actions, d.Action) || d.Target == "" || len(d.Target) > 2048 || len(d.Body) > 65536 || strings.ContainsRune(d.Body, 0) || len(d.Title) > 255 || oneLine(d.Title) != d.Title {
		return p, errors.New("unsupported or malformed issue operation")
	}
	switch d.Action {
	case "create":
		if d.Title == "" || d.Visibility != "" || d.Transition != "" || d.Source != "jira" && d.IssueType != "" {
			return p, errors.New("provide a title and optional description")
		}
	case "comment", "transition":
		if err := (resource.Reference{Source: d.Source, Target: d.Target}).Validate(); err != nil {
			return p, err
		}
		if d.Title != "" || d.IssueType != "" {
			return p, errors.New("unexpected fields for existing issue")
		}
		if d.Action == "comment" && (strings.TrimSpace(d.Body) == "" || d.Transition != "" || !slices.Contains(cap.Visibility, d.Visibility)) {
			return p, errors.New("supply a nonempty comment with an explicit supported audience")
		}
		if d.Action == "transition" && (d.Body != "" || d.Visibility != "") {
			return p, errors.New("transition is separate from posting a comment")
		}
	default:
		return p, errors.New("choose create, comment or transition")
	}
	p.Draft = d
	var err error
	switch d.Source {
	case "github-issue":
		err = p.github(ctx)
	case "jira":
		err = p.jira(ctx)
	case "linear":
		err = p.linear(ctx)
	default:
		err = errors.New("issue source not supported")
	}
	if err != nil {
		return IssuePlan{}, err
	}
	if p.Actor == "" || p.Version == "" || p.ID == "" || d.Action != "create" && p.State == "" {
		return IssuePlan{}, errors.New("account, target or revision unavailable")
	}
	if len(p.Options) > 0 {
		slices.SortFunc(p.Options, func(a, b IssueChoice) int { return strings.Compare(a.ID, b.ID) })
		selected := d.Transition
		if d.Action == "create" {
			selected = d.IssueType
		}
		for i, o := range p.Options {
			if o.ID == "" || o.Name == "" || i > 0 && p.Options[i-1].ID == o.ID {
				return IssuePlan{}, errors.New("invalid or ambiguous choices")
			}
			if o.ID == selected {
				p.Destination = o.Name
			}
		}
		if selected != "" && p.Destination == "" {
			return IssuePlan{}, errors.New("the selected destination is not available")
		}
	}
	p.Verified = fingerprint(p)
	return p, nil
}
func (l Ledger) Issue(ctx context.Context, op string, p IssuePlan, visibility, transition string) (string, error) {
	d := p.Draft
	if d.Action != op || visibility != d.Visibility || transition != d.Transition ||
		(d.Action == "transition" || d.Action == "create" && d.Source == "jira") && p.Destination == "" {
		return "", errors.New("reconfirm action, audience, issue type and transition")
	}
	fresh, err := PrepareIssue(ctx, d)
	if err != nil {
		return "", err
	}
	if fingerprint(fresh) != fingerprint(p) {
		return "", errors.New("account, destination, assignee, transitions or revision changed. Preview again")
	}
	q := intent{actor: p.Actor, target: d.Target, version: p.Version, action: d.Action, subject: d.Visibility, payload: p}
	return l.apply(ctx, q, func() (string, error) {
		switch d.Source {
		case "github-issue":
			return p.applyGitHub(ctx)
		case "jira":
			return p.applyJira(ctx)
		case "linear":
			return p.applyLinear(ctx)
		}
		return "", errors.New("unsupported issue operation")
	})
}
func (p *IssuePlan) github(ctx context.Context) error {
	d := p.Draft
	var u *url.URL
	var err error
	if d.Action == "create" {
		u, err = resource.GitHubRepository(d.Target)
	} else {
		u, err = githubTarget("github-issue", d.Target)
	}
	if err != nil || checkGitHubHost(u) != nil {
		return errors.New("expected a GitHub repository or issue on the configured host")
	}
	var user struct{ Login string }
	if err = githubRead(ctx, &user, "api", "--hostname", u.Host, "user"); err != nil {
		return err
	}
	p.Actor = user.Login
	if d.Action == "create" {
		var repo struct {
			ID       string `json:"node_id"`
			URL      string `json:"html_url"`
			Enabled  bool   `json:"has_issues"`
			Archived bool
		}
		if err = githubRead(ctx, &repo, "api", "--hostname", u.Host, "repos"+u.Path); err != nil || repo.URL != d.Target || !repo.Enabled || repo.Archived {
			return errors.New("verify that the repository accepts issues")
		}
		p.ID, p.Version = repo.ID, repo.ID
		return nil
	}
	var item struct {
		ID        string    `json:"node_id"`
		URL       string    `json:"html_url"`
		Updated   string    `json:"updated_at"`
		Pull      *struct{} `json:"pull_request"`
		Assignees []struct{ Login string }
		State     string
	}
	if err = githubRead(ctx, &item, "api", "--hostname", u.Host, "repos"+u.Path); err != nil || item.URL != d.Target || item.Pull != nil {
		return errors.New("expected an issue at the selected target")
	}
	p.ID, p.Version, p.State = item.ID, item.Updated, item.State
	var names []string
	for _, a := range item.Assignees {
		names = append(names, a.Login)
	}
	slices.Sort(names)
	p.Assignee = strings.Join(names, ", ")
	if d.Action == "transition" {
		switch p.State {
		case "open":
			p.Options = []IssueChoice{{"closed", "Close issue"}}
		case "closed":
			p.Options = []IssueChoice{{"open", "Reopen issue"}}
		}
	}
	return nil
}
func (p IssuePlan) applyGitHub(ctx context.Context) (string, error) {
	d := p.Draft
	u, _ := url.Parse(d.Target)
	method, path := "POST", "repos"+u.Path
	payload := map[string]string{}
	switch d.Action {
	case "create":
		path += "/issues"
		payload["title"] = d.Title
		payload["body"] = d.Body
	case "comment":
		path += "/comments"
		payload["body"] = d.Body
	case "transition":
		method = "PATCH"
		payload["state"] = d.Transition
	}
	raw, _ := json.Marshal(payload)
	b, err := gh(ctx, bytes.NewReader(raw), "api", "--hostname", u.Host, "--method", method, path, "--input", "-")
	var v struct {
		URL   string `json:"html_url"`
		ID    string `json:"node_id"`
		State string
	}
	if err != nil || json.Unmarshal(b, &v) != nil || v.ID == "" {
		return "", errors.New("invalid issue response")
	}
	switch d.Action {
	case "create":
		if _, err := githubTarget("github-issue", v.URL); err != nil || !strings.HasPrefix(v.URL, d.Target+"/issues/") {
			return "", errors.New("unexpected issue destination")
		}
	case "comment":
		if !strings.HasPrefix(v.URL, d.Target+"#issuecomment-") {
			return "", errors.New("unexpected comment destination")
		}
	case "transition":
		if v.ID != p.ID || v.URL != d.Target || v.State != d.Transition {
			return "", errors.New("unexpected issue state")
		}
	}
	return v.URL, nil
}
