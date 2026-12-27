package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

type githubComment struct {
	Author      struct{ Login string }
	Body, State string
}

type githubItem struct {
	Number                                  int
	Title, URL, State, Body, UpdatedAt      string
	HeadRefOid, HeadRefName, ReviewDecision string
	IsDraft                                 bool
	Comments, Reviews                       []githubComment
	StatusCheckRollup                       []struct {
		Name, Context, State, Status, Conclusion, DetailsURL, TargetURL string
	}
}

func gh(ctx context.Context, input io.Reader, args ...string) ([]byte, error) {
	env := append(environment("GH_PROMPT_DISABLED=", "GH_PAGER=", "GH_DEBUG=", "GH_FORCE_TTY=", "GH_NO_UPDATE_NOTIFIER="),
		"GH_PROMPT_DISABLED=1", "GH_PAGER=cat", "GH_NO_UPDATE_NOTIFIER=1")
	return command(ctx, "gh", args, env, input)
}

func githubTarget(source, target string) (*url.URL, error) {
	if err := (resource.Reference{Source: source, Target: target}).Validate(); err != nil {
		return nil, err
	}
	u, _ := url.Parse(target)
	return u, checkGitHubHost(u)
}

func checkGitHubHost(u *url.URL) error {
	host := os.Getenv("GH_HOST")
	if host == "" {
		host = "github.com"
	}
	if !strings.EqualFold(u.Host, host) {
		return errors.New("GitHub URL does not match GH_HOST")
	}
	return nil
}

func (g githubItem) item(source string) (Item, error) {
	u, err := githubTarget(source, g.URL)
	if err != nil {
		return Item{}, err
	}
	n := strconv.Itoa(g.Number)
	if g.Number < 1 || !strings.HasSuffix(u.Path, "/"+n) || g.State == "" {
		return Item{}, errors.New("GitHub returned an inconsistent item")
	}
	i := Item{Reference: resource.Reference{Source: source, Target: g.URL, Title: g.Title}, Key: "#" + n,
		State: g.State, Body: g.Body, Head: g.HeadRefOid, Branch: g.HeadRefName, Review: g.ReviewDecision, Updated: g.UpdatedAt}
	if g.IsDraft && g.State == "OPEN" {
		i.State = "DRAFT"
	}
	for _, check := range g.StatusCheckRollup {
		name, state, link := check.Name, check.Conclusion, check.DetailsURL
		if name == "" {
			name, state, link = check.Context, check.State, check.TargetURL
		}
		if state == "" {
			state = check.Status
		}
		if state == "" {
			state = "UNKNOWN"
		}
		i.Checks = append(i.Checks, Check{Name: name, Status: state, URL: link})
	}
	for _, c := range append(g.Comments, g.Reviews...) {
		i.Comments = append(i.Comments, Comment{Author: c.Author.Login, Body: c.Body, State: c.State})
	}
	return i, nil
}

func github(ctx context.Context, q Query) (Result, error) {
	pr := q.Source == "github-pr"
	kind := "issue"
	if pr {
		kind = "pr"
	}
	fields := "number,title,url,state,updatedAt"
	if pr {
		fields += ",headRefName,headRefOid,isDraft,reviewDecision"
	}
	var result Result
	if q.List || q.Search != "" || (!pr && q.Target == "") {
		args := []string{kind, "list", "--json", fields, "--limit", strconv.Itoa(q.Limit + 1)}
		if q.Search != "" {
			args = append(args, "--search="+q.Search)
		}
		b, err := gh(ctx, nil, args...)
		if err != nil {
			return Result{}, err
		}
		var rows []githubItem
		if json.Unmarshal(b, &rows) != nil || rows == nil {
			return Result{}, errors.New("invalid GitHub list")
		}
		for _, g := range rows {
			item, err := g.item(q.Source)
			if err != nil {
				return Result{}, err
			}
			result.Items = append(result.Items, item)
		}
		return result, nil
	}
	if q.Target != "" && !positive(q.Target) {
		if _, err := githubTarget(q.Source, q.Target); err != nil {
			return Result{}, err
		}
	}
	fields += ",body,comments"
	if pr {
		fields += ",reviews,statusCheckRollup"
	}
	args := []string{kind, "view", "--json", fields}
	if q.Target != "" {
		args = append(args, q.Target)
	}
	b, err := gh(ctx, nil, args...)
	if err != nil {
		return Result{}, err
	}
	var row githubItem
	if err = json.Unmarshal(b, &row); err != nil {
		return Result{}, fmt.Errorf("GitHub: %w", err)
	}
	item, err := row.item(q.Source)
	if err != nil {
		return Result{}, err
	}
	if q.Target != "" && q.Target != strconv.Itoa(row.Number) && !strings.EqualFold(q.Target, item.Target) {
		return Result{}, errors.New("GitHub returned a different target")
	}
	if pr {
		// Review bodies do not include inline comments. A separate failure here
		// must not erase an otherwise readable PR, review decision or checks.
		if err = inlineComments(ctx, &item); err != nil {
			result.Warnings = append(result.Warnings, "Inline comments: "+err.Error())
		}
	}
	result.Items = []Item{item}
	return result, nil
}

func inlineComments(ctx context.Context, i *Item) error {
	u, _ := url.Parse(i.Target)
	parts := strings.Split(u.Path, "/")
	endpoint := fmt.Sprintf("repos/%s/%s/pulls/%s/comments?per_page=100&sort=updated&direction=desc", parts[1], parts[2], parts[4])
	b, err := gh(ctx, nil, "api", "--hostname", u.Host, endpoint)
	if err != nil {
		return err
	}
	var rows []struct {
		ID               int64
		User             struct{ Login string }
		Body, Path, Side string
		Line             int
	}
	if json.Unmarshal(b, &rows) != nil || rows == nil {
		return errors.New("invalid response")
	}
	for _, c := range rows {
		if c.Side == "LEFT" {
			c.Line = 0
		}
		i.Comments = append(i.Comments, Comment{Author: c.User.Login, Path: c.Path, Line: c.Line, Body: c.Body, ID: c.ID})
	}
	if len(rows) == 100 {
		return errors.New("showing the 100 most recently updated inline comments")
	}
	return nil
}

// FailedLog reads a single GitHub Actions job selected from the displayed PR.
// External check links are only for the browser, never input to gh.
func FailedLog(ctx context.Context, pr, head, check string) (string, error) {
	u, err := githubTarget("github-pr", pr)
	if err != nil {
		return "", err
	}
	base := strings.Split(u.Path, "/")
	repo := base[1] + "/" + base[2]
	job, err := url.Parse(check)
	if err != nil || job.Scheme != "https" || job.User != nil || job.Host != u.Host || !sha.MatchString(head) {
		return "", errors.New("expected a GitHub Actions job link")
	}
	parts := strings.Split(job.Path, "/")
	if len(parts) != 8 || parts[1]+"/"+parts[2] != repo || parts[3] != "actions" || parts[4] != "runs" || !positive(parts[5]) || parts[6] != "job" {
		return "", errors.New("expected a GitHub Actions job on this repository")
	}
	id := parts[7]
	if !positive(id) {
		return "", errors.New("invalid job ID")
	}
	var result struct {
		SHA        string `json:"head_sha"`
		ID         int64
		Conclusion string
	}
	if err = githubRead(ctx, &result, "api", "--hostname", u.Host, "repos/"+repo+"/actions/jobs/"+id); err != nil {
		return "", err
	}
	if result.SHA != head || strconv.FormatInt(result.ID, 10) != id || (result.Conclusion != "failure" && result.Conclusion != "timed_out") {
		return "", errors.New("job does not match a failed check on the selected revision")
	}
	b, err := gh(ctx, nil, "run", "view", "--repo", u.Host+"/"+repo, "--job", id, "--log-failed")
	if err != nil {
		return "", err
	}
	if len(b) == 0 {
		return "", errors.New("no failed steps available")
	}
	if len(b) > 128<<10 {
		b = append([]byte("[Earlier output omitted]\n"), b[len(b)-(128<<10):]...)
	}
	return string(b), nil
}
