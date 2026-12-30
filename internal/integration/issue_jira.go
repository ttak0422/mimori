package integration

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var jiraProject = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func (p *IssuePlan) jira(ctx context.Context) error {
	d := p.Draft
	s, site, err := atlassianService("jira", d.Target)
	if err != nil {
		return err
	}
	if s.origin != site {
		var info struct{ BaseURL string }
		if err = s.read(ctx, "/rest/api/3/serverInfo", nil, nil, &info); err != nil || strings.TrimSuffix(info.BaseURL, "/") != site {
			return errors.New("the configured cloud ID does not identify this Jira site")
		}
	}
	var user struct {
		AccountID string
		Active    bool
	}
	if err = s.read(ctx, "/rest/api/3/myself", nil, nil, &user); err != nil || !user.Active {
		return errors.New("verify the active Jira account")
	}
	p.Actor = user.AccountID
	if d.Action == "create" {
		prefix := site + "/projects/"
		key := strings.TrimPrefix(d.Target, prefix)
		if !strings.HasPrefix(d.Target, prefix) || !jiraProject.MatchString(key) {
			return errors.New("use the configured Jira site followed by /projects/KEY")
		}
		var project struct {
			Key, ID    string
			IssueTypes []struct {
				ID, Name string
				Subtask  bool
			}
		}
		if err = s.read(ctx, "/rest/api/3/project/"+key, nil, nil, &project); err != nil || project.Key != key || !positive(project.ID) {
			return errors.New("cannot verify Jira project")
		}
		p.Project, p.ID, p.Version = key, project.ID, project.ID
		for _, v := range project.IssueTypes {
			if !v.Subtask && positive(v.ID) {
				p.Options = append(p.Options, IssueChoice{v.ID, v.Name})
			}
		}
		if len(p.Options) == 0 {
			return errors.New("no creatable issue types")
		}
		return nil
	}
	key := strings.TrimPrefix(d.Target, site+"/browse/")
	if !keyPattern.MatchString(key) {
		return errors.New("expected Jira issue URL for this site")
	}
	var item struct {
		ID, Key string
		Fields  struct {
			Updated  string
			Project  struct{ Key, ProjectTypeKey string }
			Assignee struct{ AccountID string }
			Status   struct{ ID, Name string }
		}
	}
	path := "/rest/api/3/issue/" + key
	if err = s.read(ctx, path, url.Values{"fields": {"updated,assignee,status,project"}}, nil, &item); err != nil || item.Key != key || !positive(item.ID) || item.Fields.Project.ProjectTypeKey == "" || item.Fields.Status.ID == "" {
		return errors.New("Jira issue identity or project unavailable")
	}
	p.ID, p.Project, p.Version, p.State, p.Assignee = item.ID, item.Fields.Project.Key, item.Fields.Updated, item.Fields.Status.ID+" · "+item.Fields.Status.Name, item.Fields.Assignee.AccountID
	if d.Action == "transition" {
		var available struct {
			Transitions []struct {
				ID, Name  string
				To        struct{ ID, Name string }
				HasScreen bool
			}
		}
		if err = s.read(ctx, path+"/transitions", nil, nil, &available); err != nil {
			return err
		}
		for _, v := range available.Transitions {
			if positive(v.ID) && v.To.ID != "" && v.To.Name != "" {
				p.Options = append(p.Options, IssueChoice{v.ID, v.Name + " → " + v.To.Name + " (" + v.To.ID + ")"})
			}
		}
		return nil
	}
	if item.Fields.Project.ProjectTypeKey == "service_desk" {
		if d.Visibility != "internal" && d.Visibility != "customer" {
			return errors.New("choose internal or customer for a Jira Service Management request")
		}
		var request struct{ IssueKey, IssueID, ServiceDeskID string }
		if err = s.read(ctx, "/rest/servicedeskapi/request/"+key, nil, nil, &request); err != nil || request.IssueKey != key || request.IssueID != item.ID || request.ServiceDeskID == "" {
			return errors.New("cannot verify the Jira Service Management request")
		}
		p.Destination = "service desk " + request.ServiceDeskID + " · " + d.Visibility
	} else if d.Visibility != "project" {
		return errors.New("use project visibility on a standard Jira issue")
	}
	return nil
}

func plainDocument(text string) any {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	content := make([]any, 0, len(lines))
	for _, line := range lines {
		item := map[string]any{"type": "paragraph"}
		if line != "" {
			item["content"] = []any{map[string]any{"type": "text", "text": line}}
		}
		content = append(content, item)
	}
	return map[string]any{"type": "doc", "version": 1, "content": content}
}

func (p IssuePlan) applyJira(ctx context.Context) (string, error) {
	d := p.Draft
	s, site, err := atlassianService("jira", d.Target)
	if err != nil {
		return "", err
	}
	const root = "/rest/api/3/issue"
	path := root + "/" + p.ID
	switch d.Action {
	case "create":
		fields := map[string]any{"project": map[string]string{"id": p.ID}, "issuetype": map[string]string{"id": d.IssueType}, "summary": d.Title}
		if d.Body != "" {
			fields["description"] = plainDocument(d.Body)
		}
		var item struct{ Key, ID string }
		err = s.exchange(ctx, "POST", root, nil, map[string]any{"fields": fields}, &item, 201)
		if err != nil || !positive(item.ID) || !keyPattern.MatchString(item.Key) || !strings.HasPrefix(item.Key, p.Project+"-") {
			return "", errors.New("unexpected Jira creation response")
		}
		return site + "/browse/" + item.Key, nil
	case "transition":
		payload := map[string]any{"transition": map[string]string{"id": d.Transition}}
		return d.Target, s.exchange(ctx, "POST", path+"/transitions", nil, payload, nil, 204)
	default:
		var result struct {
			ID     string
			Public *bool
		}
		if d.Visibility == "project" {
			err = s.exchange(ctx, "POST", path+"/comment", nil, map[string]any{"body": plainDocument(d.Body)}, &result, 201)
		} else {
			public := d.Visibility == "customer"
			err = s.exchange(ctx, "POST", "/rest/servicedeskapi/request/"+p.ID+"/comment", nil, map[string]any{"public": public, "body": d.Body}, &result, 201)
			if result.Public == nil || *result.Public != public {
				return "", errors.New("comment audience not confirmed")
			}
		}
		if err != nil || !positive(result.ID) {
			return "", errors.New("Jira comment not confirmed")
		}
		return d.Target + "#comment-" + result.ID, nil
	}
}
