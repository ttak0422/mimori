package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

// A snapshot intentionally has no network-supplied prose. The dashboard can
// show a new discussion without delivering comment instructions to a model.
type PullStatus struct {
	URL, Head, Base, Actor, State, Review, Checks, Comments, Reviews string
	Draft, Conflict, Queued, Auto, Waiting, Failed, RequiredPassed   bool
	Passed, Total, Required                                          int
}
type mark struct{ ID, UpdatedAt, SubmittedAt, State string }
type connection struct {
	TotalCount int
	Nodes      []mark
}
type statusContext struct {
	ID, Name, Context, State, Status, Conclusion string
	IsRequired                                   bool
}
type pullQuery struct {
	Errors []json.RawMessage
	Data   struct {
		Viewer     struct{ Login string }
		Repository struct {
			PullRequest struct {
				URL, HeadRefOid, BaseRefOid, State, ReviewDecision, Mergeable string
				AutoMergeRequest                                              *struct{ EnabledAt string }
				IsDraft, IsInMergeQueue                                       bool
				Comments, Reviews                                             connection
				ReviewThreads                                                 struct {
					TotalCount int
					Nodes      []struct {
						ID         string
						IsResolved bool
						Comments   connection
					}
				}
				Commits struct {
					Nodes []struct {
						Commit struct {
							OID               string
							StatusCheckRollup *struct {
								Contexts struct {
									PageInfo struct{ HasNextPage bool }
									Nodes    []statusContext
								}
							}
						}
					}
				}
			}
		}
	}
}

const watchQuery = `query($owner:String!,$repo:String!,$number:Int!){
 viewer{login}
 repository(owner:$owner,name:$repo){
  pullRequest(number:$number){
   url state isDraft isInMergeQueue autoMergeRequest{enabledAt} headRefOid baseRefOid reviewDecision mergeable
   comments(last:1){totalCount nodes{id updatedAt}}
   reviews(last:1){totalCount nodes{id state submittedAt}}
   reviewThreads(last:100){totalCount nodes{id isResolved comments(last:1){totalCount nodes{id updatedAt}}}}
   commits(last:1){nodes{commit{oid statusCheckRollup{contexts(first:100){
     pageInfo{hasNextPage}
     nodes{
      ... on CheckRun{id name status conclusion isRequired(pullRequestNumber:$number)}
      ... on StatusContext{id context state isRequired(pullRequestNumber:$number)}
     }
   }}}}}
  }
 }
}`

func fingerprint(v any) string {
	data, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func PullSnapshot(ctx context.Context, target string) (PullStatus, error) {
	u, err := githubTarget("github-pr", target)
	if err != nil {
		return PullStatus{}, err
	}
	parts := strings.Split(u.Path, "/")
	n, _ := strconv.Atoi(parts[4])
	b, _ := json.Marshal(map[string]any{"query": watchQuery, "variables": map[string]any{"owner": parts[1], "repo": parts[2], "number": n}})
	reply, err := gh(ctx, bytes.NewReader(b), "api", "--hostname", u.Host, "graphql", "--input", "-")
	if err != nil {
		return PullStatus{}, errors.New("cannot read pull request and check permissions")
	}
	return parseSnapshot(target, reply)
}
func parseSnapshot(target string, b []byte) (PullStatus, error) {
	var v pullQuery
	if json.Unmarshal(b, &v) != nil || len(v.Errors) > 0 || v.Data.Viewer.Login == "" {
		return PullStatus{}, errors.New("incomplete GitHub snapshot")
	}
	p := v.Data.Repository.PullRequest
	if !strings.EqualFold(p.URL, target) || !sha.MatchString(p.HeadRefOid) || len(p.Commits.Nodes) != 1 || p.Commits.Nodes[0].Commit.OID != p.HeadRefOid || p.State != "OPEN" && p.State != "MERGED" && p.State != "CLOSED" {
		return PullStatus{}, errors.New("pull request identity or head changed during lookup")
	}
	s := PullStatus{URL: target, Actor: v.Data.Viewer.Login, Head: p.HeadRefOid, Base: p.BaseRefOid, State: p.State, Conflict: p.Mergeable == "CONFLICTING", Queued: p.IsInMergeQueue, Auto: p.AutoMergeRequest != nil, Review: p.ReviewDecision, Draft: p.IsDraft,
		Comments: fingerprint([]any{p.Comments, p.ReviewThreads}), Reviews: fingerprint(p.Reviews)}
	rollup := p.Commits.Nodes[0].Commit.StatusCheckRollup
	if rollup == nil {
		return s, nil
	}
	contexts := rollup.Contexts
	if contexts.PageInfo.HasNextPage {
		return PullStatus{}, errors.New("cannot infer required checks from a partial rollup")
	}
	passed := 0
	for _, c := range contexts.Nodes {
		if c.ID == "" {
			return PullStatus{}, errors.New("unknown check variant")
		}
		s.Total++
		if c.IsRequired {
			s.Required++
		}
		state := c.Conclusion
		if state == "" {
			state = c.State
		}
		if state == "" {
			state = c.Status
		}
		switch state {
		case "SUCCESS", "SKIPPED", "NEUTRAL":
			s.Passed++
			if c.IsRequired {
				passed++
			}
		case "ACTION_REQUIRED", "WAITING":
			s.Waiting = true
		case "FAILURE", "FAILED", "ERROR", "TIMED_OUT", "STARTUP_FAILURE", "CANCELLED", "STALE":
			s.Failed = true
		}
	}
	s.RequiredPassed = s.Required > 0 && passed == s.Required
	s.Checks = fingerprint(contexts.Nodes)
	return s, nil
}

type NewItem struct {
	Number    int
	URL, Kind string
	Labels    []string
}

func RecentIssues(ctx context.Context, repo string) ([]NewItem, error) {
	u, err := resource.GitHubRepository(repo)
	if err != nil || checkGitHubHost(u) != nil {
		return nil, errors.New("repository must match the authenticated host")
	}
	var page []struct {
		Number int
		URL    string    `json:"html_url"`
		Pull   *struct{} `json:"pull_request"`
		Labels []struct{ Name string }
	}
	if err = githubRead(ctx, &page, "api", "--hostname", u.Host, "repos"+u.Path+"/issues?sort=created&direction=desc&state=all&per_page=100"); err != nil || page == nil {
		return nil, errors.New("issue feed unavailable")
	}
	out := make([]NewItem, 0, len(page))
	for _, r := range page {
		item := NewItem{Number: r.Number, URL: r.URL, Kind: "issue"}
		suffix := "issues"
		if r.Pull != nil {
			item.Kind, suffix = "pull", "pull"
		}
		if r.Number < 1 || !strings.EqualFold(r.URL, repo+"/"+suffix+"/"+strconv.Itoa(r.Number)) {
			return nil, errors.New("unexpected repository in issue feed")
		}
		for _, l := range r.Labels {
			item.Labels = append(item.Labels, l.Name)
		}
		out = append(out, item)
	}
	return out, nil
}
