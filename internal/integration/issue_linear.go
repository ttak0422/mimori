package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

var linearTeam = regexp.MustCompile(`^https://linear[.]app/([a-zA-Z0-9_-]+)/team/([a-zA-Z0-9_-]+)$`)

type linearPlanTeam struct {
	ID, Key string
	States  struct {
		Nodes    []IssueChoice
		PageInfo struct{ HasNextPage bool }
	}
}

func linearAPI(ctx context.Context, query string, variables any, dst any) error {
	s := service{origin: "https://api.linear.app", token: os.Getenv("MIMORI_LINEAR_API_KEY")}
	if s.token == "" {
		return errors.New("set MIMORI_LINEAR_API_KEY")
	}
	var result struct {
		Errors []json.RawMessage
		Data   json.RawMessage
	}
	if err := s.read(ctx, "/graphql", nil, map[string]any{"query": query, "variables": variables}, &result); err != nil {
		return err
	}
	if len(result.Errors) > 0 || json.Unmarshal(result.Data, dst) != nil {
		return errors.New("Linear request failed. Check the workspace and permissions")
	}
	return nil
}
func (p *IssuePlan) linear(ctx context.Context) error {
	d := p.Draft
	var v struct {
		Viewer       struct{ ID string }
		Organization struct{ ID, URLKey string }
		Teams        struct{ Nodes []linearPlanTeam }
		Issue        struct {
			ID, URL, Identifier, UpdatedAt string
			Team                           linearPlanTeam
			Assignee                       struct{ ID string }
			State                          IssueChoice
		}
	}
	const owner = "viewer{id} organization{id urlKey}"
	var ws string
	if d.Action == "create" {
		parts := linearTeam.FindStringSubmatch(d.Target)
		if len(parts) != 3 {
			return errors.New("use https://linear.app/WORKSPACE/team/KEY")
		}
		ws = parts[1]
		err := linearAPI(ctx, "query($key:String!){"+owner+" teams(first:2,filter:{key:{eq:$key}}){nodes{id key}}}", map[string]string{"key": parts[2]}, &v)
		if err != nil {
			return err
		}
		if len(v.Teams.Nodes) != 1 || v.Teams.Nodes[0].Key != parts[2] || v.Teams.Nodes[0].ID == "" {
			return errors.New("expected a unique Linear team")
		}
		team := v.Teams.Nodes[0]
		p.Project, p.ID, p.Version = team.Key, team.ID, team.ID
	} else {
		parts := strings.Split(d.Target, "/")
		ws = parts[3]
		key := parts[5]
		fields := "id key"
		if d.Action == "transition" {
			fields += " states(first:100){nodes{id name} pageInfo{hasNextPage}}"
		}
		query := "query($id:String!){" + owner + " issue(id:$id){id url identifier updatedAt state{id name} assignee{id} team{" + fields + "}}}"
		if err := linearAPI(ctx, query, map[string]string{"id": key}, &v); err != nil {
			return err
		}
		item := v.Issue
		canonical := strings.Join(parts[:6], "/")
		if item.Identifier != key || item.URL != canonical && !strings.HasPrefix(item.URL, canonical+"/") || item.Team.ID == "" || item.State.ID == "" || item.Team.States.PageInfo.HasNextPage {
			return errors.New("Linear workspace, state or issue mismatch")
		}
		p.ID, p.Assignee, p.Version, p.Project = item.ID, item.Assignee.ID, item.UpdatedAt, item.Team.ID
		p.State = item.State.ID + " · " + item.State.Name
		if d.Action == "transition" {
			for _, choice := range item.Team.States.Nodes {
				if choice.ID != item.State.ID {
					p.Options = append(p.Options, choice)
				}
			}
		}
	}
	if v.Organization.ID == "" || v.Organization.URLKey != ws || v.Viewer.ID == "" {
		return errors.New("check the active Linear workspace and account")
	}
	p.Actor = v.Organization.ID + "/" + v.Viewer.ID
	return nil
}
func (p IssuePlan) applyLinear(ctx context.Context) (string, error) {
	d := p.Draft
	var v struct {
		Action struct {
			Success bool
			Issue   struct {
				ID, Identifier, URL string
				State               struct{ ID string }
			}
			Comment struct {
				ID    string
				Issue struct{ ID string }
			}
		}
	}
	var query string
	args := map[string]any{}
	switch d.Action {
	case "create":
		query = "mutation($input:IssueCreateInput!){action:issueCreate(input:$input){success issue{id identifier url}}}"
		args["input"] = map[string]string{"teamId": p.ID, "title": d.Title, "description": d.Body}
	case "comment":
		query = "mutation($input:CommentCreateInput!){action:commentCreate(input:$input){success comment{id issue{id}}}}"
		args["input"] = map[string]string{"issueId": p.ID, "body": d.Body}
	case "transition":
		query = "mutation($id:String!,$input:IssueUpdateInput!){action:issueUpdate(id:$id,input:$input){success issue{id identifier url state{id}}}}"
		args["id"] = p.ID
		args["input"] = map[string]string{"stateId": d.Transition}
	}
	if err := linearAPI(ctx, query, args, &v); err != nil {
		return "", err
	}
	a := v.Action
	if !a.Success {
		return "", errors.New("Linear write not confirmed")
	}
	if d.Action == "comment" {
		if a.Comment.ID == "" || a.Comment.Issue.ID != p.ID {
			return "", errors.New("unknown Linear comment target")
		}
		return d.Target + "#comment-" + a.Comment.ID, nil
	}
	item := a.Issue
	if err := (resource.Reference{Source: "linear", Target: item.URL}).Validate(); err != nil || item.ID == "" || strings.Split(item.URL, "/")[3] != strings.Split(d.Target, "/")[3] || strings.Split(item.URL, "/")[5] != item.Identifier {
		return "", errors.New("unexpected Linear issue URL")
	}
	if d.Action == "transition" && (item.ID != p.ID || item.State.ID != d.Transition) || d.Action == "create" && !strings.HasPrefix(item.Identifier, p.Project+"-") {
		return "", errors.New("Linear issue or destination changed")
	}
	return item.URL, nil
}
