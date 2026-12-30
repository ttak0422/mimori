package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// PullGraph is a read of one stack. It confers neither a Work association
// nor permission to act on a related pull request.
type PullGraph struct {
	Repository string `json:"repository"`
	Default    string `json:"default"`
	Focus      string `json:"focus"`
}

type PullNode struct {
	Base      string   `json:"base"`
	Parents   []string `json:"parents,omitempty"`
	Author    string   `json:"author,omitempty"`
	Authored  bool     `json:"authored,omitempty"`
	Assigned  bool     `json:"assigned,omitempty"`
	Requested bool     `json:"requested,omitempty"`
	Reviewed  bool     `json:"reviewed,omitempty"`
	Pending   bool     `json:"pending,omitempty"`
	Conflict  bool     `json:"conflict,omitempty"`
	Fork      bool     `json:"fork,omitempty"`
	CI        string   `json:"ci,omitempty"`
}

// Only follow explicit branch matches in the target repository. A bounded
// breadth-first search batches the frontier instead of listing the account's
// repositories or reading a discussion for every PR.
const pullFields = `
fragment Node on PullRequest {
  number url title state isDraft baseRefName baseRefOid headRefName headRefOid isCrossRepository
  mergeable reviewDecision ci: statusCheckRollup { state }
  author { login }
  assignees(first: 25) { nodes { login } pageInfo { hasNextPage } }
  reviewRequests(first: 25) {
    nodes { requestedReviewer { ... on User { login } } }
    pageInfo { hasNextPage }
  }
  viewerLatestReview { state submittedAt }
}`

type graphPull struct {
	githubItem
	BaseRefName, BaseRefOid, Mergeable string
	IsCrossRepository                  *bool
	Author                             struct{ Login string }
	CI                                 struct{ State string }
	ViewerLatestReview                 struct{ State, SubmittedAt string }
	Assignees                          struct {
		Nodes    []struct{ Login string }
		PageInfo struct{ HasNextPage bool }
	}
	ReviewRequests struct {
		Nodes    []struct{ RequestedReviewer struct{ Login string } }
		PageInfo struct{ HasNextPage bool }
	}
}

func (p graphPull) node(viewer string) *PullNode {
	n := &PullNode{
		Base: p.BaseRefName, Author: p.Author.Login, Fork: *p.IsCrossRepository,
		Authored: strings.EqualFold(p.Author.Login, viewer), Reviewed: p.ViewerLatestReview.SubmittedAt != "",
		Pending: p.ViewerLatestReview.State == "PENDING", Conflict: p.Mergeable == "CONFLICTING", CI: p.CI.State,
	}
	for _, a := range p.Assignees.Nodes {
		if strings.EqualFold(a.Login, viewer) {
			n.Assigned = true
		}
	}
	for _, r := range p.ReviewRequests.Nodes {
		if strings.EqualFold(r.RequestedReviewer.Login, viewer) {
			n.Requested = true
		}
	}
	return n
}

type branchQuery struct {
	field, name, oid string
}

type graphResponse struct {
	Data struct {
		Viewer     struct{ Login string }
		Repository map[string]json.RawMessage
	}
	Errors []json.RawMessage
}

func queryGraph(ctx context.Context, host, owner, repo string, number int, batch []branchQuery) (graphResponse, error) {
	vars := map[string]any{"owner": owner, "repo": repo, "number": number}
	args := "$owner:String!, $repo:String!, $number:Int!"
	fields := "defaultBranchRef { name } focus: pullRequest(number:$number) { ...Node }"
	for i, q := range batch {
		// Only aliases and the two fixed filter names enter the document.
		// Repository names and arbitrary branch text stay in variables.
		key := fmt.Sprintf("b%d", i)
		vars[key] = q.name
		args += ", $" + key + ":String!"
		fields += fmt.Sprintf(" %s: pullRequests(first:25, states:[OPEN], %s:$%s) { nodes { ...Node } pageInfo { hasNextPage } }", key, q.field, key)
	}
	query := "query Stack(" + args + "){viewer{login} repository(owner:$owner,name:$repo){" + fields + "}}" + pullFields
	payload, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return graphResponse{}, err
	}
	b, err := gh(ctx, bytes.NewReader(payload), "api", "--hostname", host, "graphql", "--input", "-")
	if err != nil {
		return graphResponse{}, err
	}
	var result graphResponse
	if json.Unmarshal(b, &result) != nil || len(result.Errors) != 0 || result.Data.Viewer.Login == "" || result.Data.Repository == nil {
		return graphResponse{}, errors.New("incomplete GitHub PR graph response")
	}
	return result, nil
}

func pullGraph(ctx context.Context, q Query) (Result, error) {
	u, err := githubTarget(q.Source, q.Target)
	if err != nil {
		return Result{}, err
	}
	parts := strings.Split(u.Path, "/")
	number, err := strconv.Atoi(parts[4])
	if err != nil {
		return Result{}, errors.New("invalid GitHub PR number")
	}
	project := parts[1] + "/" + parts[2]
	prefix := "https://" + u.Host + "/" + project + "/pull/"
	g := &PullGraph{Repository: project}
	result := Result{Graph: g}
	var viewer string
	var queue []branchQuery
	requested := map[branchQuery]bool{}
	pulls := map[string]graphPull{}
	type tip struct{ name, oid string }
	heads := make(map[tip][]string)
	add := func(p graphPull) error {
		if p.Number < 1 || !strings.EqualFold(p.URL, prefix+strconv.Itoa(p.Number)) ||
			p.IsCrossRepository == nil || p.BaseRefName == "" || p.HeadRefName == "" || p.HeadRefOid == "" || p.BaseRefOid == "" {
			return errors.New("inconsistent PR identity in graph")
		}
		if old, seen := pulls[p.URL]; seen {
			if p.BaseRefName != old.BaseRefName || p.HeadRefName != old.HeadRefName || p.HeadRefOid != old.HeadRefOid ||
				p.BaseRefOid != old.BaseRefOid || p.State != old.State || *p.IsCrossRepository != *old.IsCrossRepository {
				return errors.New("PR changed during lookup. Refresh the graph")
			}
			return nil
		}
		if len(pulls) >= q.Limit {
			result.More = true
			return nil
		}
		item, err := p.githubItem.item(q.Source)
		if err != nil {
			return err
		}
		item.Pull = p.node(viewer)
		pulls[p.URL] = p
		result.Items = append(result.Items, item)
		if p.Assignees.PageInfo.HasNextPage || p.ReviewRequests.PageInfo.HasNextPage {
			result.Warnings = append(result.Warnings, item.Key+" · partial assignment or review list")
		}
		if p.State != "OPEN" {
			return nil
		}
		enqueue := func(b branchQuery) {
			if b.name != g.Default && !requested[b] {
				requested[b] = true
				queue = append(queue, b)
			}
		}
		enqueue(branchQuery{"headRefName", p.BaseRefName, p.BaseRefOid})
		if !item.Pull.Fork {
			enqueue(branchQuery{"baseRefName", p.HeadRefName, p.HeadRefOid})
			if item.Branch != g.Default {
				t := tip{item.Branch, item.Head}
				heads[t] = append(heads[t], item.Key)
			}
		}
		return nil
	}

	for round := 0; round < 7; round++ {
		n := min(len(queue), 8)
		batch := queue[:n]
		queue = queue[n:]
		response, err := queryGraph(ctx, u.Host, parts[1], parts[2], number, batch)
		if err != nil {
			return Result{}, err
		}
		repo := response.Data.Repository
		var root struct{ Name string }
		var focus graphPull
		if json.Unmarshal(repo["defaultBranchRef"], &root) != nil || root.Name == "" ||
			json.Unmarshal(repo["focus"], &focus) != nil || focus.Number != number {
			return Result{}, errors.New("GitHub PR graph target unavailable")
		}
		if round == 0 {
			g.Default, g.Focus, viewer = root.Name, focus.URL, response.Data.Viewer.Login
		} else if viewer != response.Data.Viewer.Login || g.Default != root.Name {
			return Result{}, errors.New("repository or viewer changed during graph lookup")
		}
		if err := add(focus); err != nil {
			return Result{}, err
		}
		for i, b := range batch {
			var page struct {
				Nodes    []graphPull
				PageInfo *struct{ HasNextPage bool }
			}
			if json.Unmarshal(repo[fmt.Sprintf("b%d", i)], &page) != nil || page.Nodes == nil || page.PageInfo == nil {
				return Result{}, errors.New("incomplete GitHub PR graph branch")
			}
			result.More = result.More || page.PageInfo.HasNextPage
			for _, p := range page.Nodes {
				name, oid := p.BaseRefName, p.BaseRefOid
				if b.field == "headRefName" {
					if p.IsCrossRepository != nil && *p.IsCrossRepository {
						continue // A fork's branch cannot be the base in this repository.
					}
					name, oid = p.HeadRefName, p.HeadRefOid
				}
				if p.State != "OPEN" || name != b.name || oid != b.oid {
					return Result{}, errors.New("branch changed during lookup. Refresh the PR graph")
				}
				if err := add(p); err != nil {
					return Result{}, err
				}
			}
		}
		if len(queue) == 0 || len(pulls) >= q.Limit {
			break
		}
	}
	result.More = result.More || len(queue) > 0
	for _, child := range result.Items {
		for _, key := range heads[tip{child.Pull.Base, pulls[child.Target].BaseRefOid}] {
			if key != child.Key {
				child.Pull.Parents = append(child.Pull.Parents, key)
			}
		}
		slices.Sort(child.Pull.Parents)
	}
	return result, nil
}
