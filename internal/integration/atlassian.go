package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

// Jira and Confluence use Atlassian Document Format. This is a read-only
// text projection, never a representation suitable for publishing an edit.
type document struct {
	Type, Text string
	Content    []document
}

func (d document) plain(b *strings.Builder) {
	switch d.Type {
	case "text":
		b.WriteString(d.Text)
	case "hardBreak":
		b.WriteByte('\n')
	case "listItem":
		b.WriteString("- ")
	case "media", "inlineCard", "mention", "extension", "inlineExtension", "bodiedExtension":
		b.WriteString("[" + d.Type + "]")
	}
	for _, node := range d.Content {
		node.plain(b)
	}
	switch d.Type {
	case "paragraph", "heading", "codeBlock", "tableRow":
		b.WriteByte('\n')
	}
}

func (d *document) body() string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	d.plain(&b)
	return strings.TrimSpace(b.String())
}

func jira(ctx context.Context, q Query, s service, site string) (Result, error) {
	type issue struct {
		Key    string
		Fields struct {
			Summary, Updated string
			Description      *document
			Status           struct{ Name string }
		}
	}
	var r Result
	var rows []issue
	if q.Target != "" {
		key := strings.ToUpper(strings.TrimPrefix(q.Target, site+"/browse/"))
		if !keyPattern.MatchString(key) {
			return r, errors.New("expected a Jira key or URL")
		}
		var row issue
		if err := s.read(ctx, "/rest/api/3/issue/"+key, url.Values{"fields": {"summary,status,updated,description"}}, nil, &row); err != nil {
			return r, err
		}
		if row.Key != key {
			return r, errors.New("Jira key changed; select the issue again")
		}
		rows = []issue{row}
	} else {
		jql := "assignee = currentUser() AND statusCategory != Done"
		if q.Search != "" {
			jql = "text ~ " + quoted(q.Search)
		}
		params := url.Values{"jql": {jql + " ORDER BY updated DESC"}, "maxResults": {strconv.Itoa(q.Limit)}, "fields": {"summary,status,updated"}}
		var page struct {
			Issues        []issue
			NextPageToken string
		}
		if err := s.read(ctx, "/rest/api/3/search/jql", params, nil, &page); err != nil {
			return r, err
		}
		if page.Issues == nil {
			return r, errors.New("missing Jira issues")
		}
		rows, r.More = page.Issues, page.NextPageToken != ""
	}
	for _, row := range rows {
		r.Items = append(r.Items, Item{Reference: resource.Reference{Source: "jira", Target: site + "/browse/" + row.Key, Title: row.Fields.Summary}, Key: row.Key,
			State: row.Fields.Status.Name, Updated: row.Fields.Updated, Body: row.Fields.Description.body()})
	}
	return r, nil
}

func confluence(ctx context.Context, q Query, s service, site string) (Result, error) {
	type page struct {
		ID, Title, Status string
		Links             struct{ WebUI string } `json:"_links"`
		Body              struct {
			ADF struct{ Value string } `json:"atlas_doc_format"`
		}
		Version struct{ CreatedAt string }
	}
	var r Result
	var rows []page
	if q.Target != "" {
		id := q.Target
		if strings.HasPrefix(id, "https://") {
			parts := strings.Split(strings.TrimPrefix(id, site+"/wiki/spaces/"), "/")
			if len(parts) < 3 {
				return r, errors.New("invalid Confluence page link")
			}
			id = parts[2]
		}
		if !positive(id) {
			return r, errors.New("expected a Confluence page ID or URL")
		}
		var row page
		if err := s.read(ctx, "/wiki/api/v2/pages/"+id, url.Values{"body-format": {"atlas_doc_format"}}, nil, &row); err != nil {
			return r, err
		}
		if row.ID != id {
			return r, errors.New("unexpected Confluence page")
		}
		rows = []page{row}
	} else {
		cql := "type=page"
		if q.Search != "" {
			cql += " AND text ~ " + quoted(q.Search)
		}
		params := url.Values{"cql": {cql + " ORDER BY lastmodified DESC"}, "limit": {strconv.Itoa(q.Limit)}}
		var pages struct {
			Results []page
			Links   struct{ Next string } `json:"_links"`
		}
		if err := s.read(ctx, "/wiki/rest/api/content/search", params, nil, &pages); err != nil {
			return r, err
		}
		if pages.Results == nil {
			return r, errors.New("missing Confluence pages")
		}
		rows, r.More = pages.Results, pages.Links.Next != ""
	}
	for _, row := range rows {
		// The display slug changes on rename. Keep the site, space and ID.
		path := strings.TrimPrefix(row.Links.WebUI, "/wiki")
		parts := strings.Split(path, "/")
		if len(parts) < 5 || parts[0] != "" || parts[1] != "spaces" || parts[3] != "pages" || parts[4] != row.ID {
			return r, errors.New("unexpected Confluence link")
		}
		target := site + "/wiki" + strings.Join(parts[:5], "/")
		item := Item{Reference: resource.Reference{Source: "confluence", Target: target, Title: row.Title}, Key: row.ID, State: row.Status, Updated: row.Version.CreatedAt}
		if q.Target != "" {
			var adf document
			if json.Unmarshal([]byte(row.Body.ADF.Value), &adf) != nil || adf.Type != "doc" {
				r.Warnings = append(r.Warnings, "Page content unavailable. Open the original page in Confluence.")
			} else {
				item.Body = adf.body()
			}
		}
		r.Items = append(r.Items, item)
	}
	return r, nil
}

func bitbucket(ctx context.Context, q Query, s service) (Result, error) {
	type pull struct {
		ID                        int
		Title, State, Description string
		Updated                   string `json:"updated_on"`
		Source                    struct {
			Branch struct{ Name string }
			Commit struct{ Hash string }
		}
	}
	var r Result
	repo, id := strings.ToLower(os.Getenv("MIMORI_BITBUCKET_REPO")), q.Target
	if strings.HasPrefix(q.Target, "https://") {
		parts := strings.Split(strings.TrimPrefix(q.Target, "https://bitbucket.org/"), "/")
		if len(parts) != 4 {
			return r, errors.New("invalid Bitbucket Cloud URL")
		}
		repo, id = parts[0]+"/"+parts[1], parts[3]
	}
	if !slugPattern.MatchString(repo) {
		return r, errors.New("set MIMORI_BITBUCKET_REPO to workspace/repository or supply a pull request URL")
	}
	path := "/repositories/" + repo + "/pullrequests"
	var rows []pull
	if id != "" {
		if !positive(id) {
			return r, errors.New("expected a Bitbucket pull request number or URL")
		}
		var row pull
		if err := s.read(ctx, path+"/"+id, nil, nil, &row); err != nil {
			return r, err
		}
		if strconv.Itoa(row.ID) != id {
			return r, errors.New("unexpected Bitbucket pull request")
		}
		rows = []pull{row}
	} else {
		params := url.Values{"pagelen": {strconv.Itoa(q.Limit)}, "state": {"OPEN"}}
		if q.Search != "" {
			params.Set("q", "title ~ "+quoted(q.Search))
		}
		var page struct {
			Values []pull
			Next   string
		}
		if err := s.read(ctx, path, params, nil, &page); err != nil {
			return r, err
		}
		if page.Values == nil {
			return r, errors.New("missing Bitbucket pull requests")
		}
		rows, r.More = page.Values, page.Next != ""
	}
	for _, row := range rows {
		n := strconv.Itoa(row.ID)
		item := Item{Reference: resource.Reference{Source: "bitbucket", Target: "https://bitbucket.org/" + repo + "/pull-requests/" + n, Title: row.Title}, Key: "#" + n, State: row.State,
			Head: row.Source.Commit.Hash, Branch: row.Source.Branch.Name, Updated: row.Updated}
		if q.Target != "" {
			item.Body = row.Description
		}
		r.Items = append(r.Items, item)
	}
	return r, nil
}
