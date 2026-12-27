package integration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

func linear(ctx context.Context, q Query, s service) (Result, error) {
	type row struct {
		Identifier, Title, URL, Description, UpdatedAt string
		State                                          struct{ Name string }
	}
	var result struct {
		Errors []json.RawMessage
		Data   struct {
			Issue  *row
			Issues struct {
				Nodes    []row
				PageInfo struct{ HasNextPage bool }
			}
		}
	}
	const fields = "identifier title url state { name } updatedAt"
	variables := map[string]any{}
	var query, key, workspace string
	if q.Target != "" {
		key = q.Target
		if strings.HasPrefix(key, "https://") {
			parts := strings.Split(strings.TrimPrefix(key, "https://linear.app/"), "/")
			if len(parts) < 3 || parts[1] != "issue" {
				return Result{}, errors.New("invalid Linear issue URL")
			}
			workspace, key = parts[0], parts[2]
		}
		if !keyPattern.MatchString(key) {
			return Result{}, errors.New("expected a Linear issue key or URL")
		}
		query = "query($id:String!){issue(id:$id){" + fields + " description}}"
		variables["id"] = key
	} else {
		query = "query($first:Int!,$filter:IssueFilter!){issues(first:$first,filter:$filter){nodes{" + fields + "} pageInfo{hasNextPage}}}"
		filter := map[string]any{}
		if q.Search != "" {
			filter["title"] = map[string]string{"containsIgnoreCase": q.Search}
		}
		variables["first"], variables["filter"] = q.Limit, filter
	}
	if err := s.read(ctx, "/graphql", nil, map[string]any{"query": query, "variables": variables}, &result); err != nil {
		return Result{}, err
	}
	if len(result.Errors) > 0 {
		return Result{}, errors.New("Linear GraphQL request failed; check the issue and workspace permissions")
	}
	rows := result.Data.Issues.Nodes
	if key != "" && result.Data.Issue != nil {
		rows = []row{*result.Data.Issue}
	}
	if rows == nil {
		return Result{}, errors.New("missing Linear issues")
	}
	r := Result{More: result.Data.Issues.PageInfo.HasNextPage}
	for _, row := range rows {
		parts := strings.Split(row.URL, "/")
		if len(parts) < 6 || parts[2] != "linear.app" || parts[4] != "issue" || parts[5] != row.Identifier || (key != "" && (!strings.EqualFold(row.Identifier, key) || (workspace != "" && parts[3] != workspace))) {
			return Result{}, errors.New("unexpected Linear issue or workspace")
		}
		r.Items = append(r.Items, Item{Reference: resource.Reference{Source: q.Source, Target: strings.Join(parts[:6], "/"), Title: row.Title}, Key: row.Identifier, State: row.State.Name, Body: row.Description, Updated: row.UpdatedAt})
	}
	return r, nil
}
