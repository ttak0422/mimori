package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testResponse(status int, b string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(b)), Header: make(http.Header)}
}
func TestJiraTransitionAndCommentBoundaries(t *testing.T) {
	const site = "https://acme.atlassian.net"
	ctx := t.Context()
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	t.Setenv("MIMORI_ATLASSIAN_SITE", site)
	t.Setenv("MIMORI_ATLASSIAN_CLOUD_ID", "")
	t.Setenv("MIMORI_ATLASSIAN_EMAIL", "developer")
	t.Setenv("MIMORI_ATLASSIAN_TOKEN", "test-key")
	assigned, state, kind, destination := "member", "1", "service_desk", "2"
	writes := 0
	var body map[string]any
	http.DefaultTransport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "acme.atlassian.net" {
			t.Fatal("wrong origin")
		}
		if r.Method == "GET" {
			var b string
			switch r.URL.Path {
			case "/rest/api/3/myself":
				b = `{"accountId":"me","active":true}`
			case "/rest/api/3/issue/SUP-1":
				b = fmt.Sprintf(`{"id":"41","key":"SUP-1","fields":{"project":{"key":"SUP","projectTypeKey":%q},"updated":"now","status":{"id":%q,"name":"Open"},"assignee":{"accountId":%q}}}`, kind, state, assigned)
			case "/rest/api/3/issue/SUP-1/transitions":
				b = fmt.Sprintf(`{"transitions":[{"id":"20","name":"Finish","to":{"id":%q,"name":"Done"}}]}`, destination)
			case "/rest/servicedeskapi/request/SUP-1":
				b = `{"issueKey":"SUP-1","issueId":"41","serviceDeskId":"11"}`
			case "/rest/api/3/project/SUP":
				b = `{"id":"42","key":"SUP","issueTypes":[{"id":"12","name":"Task"},{"id":"13","name":"Sub","subtask":true}]}`
			default:
				t.Fatal(r.URL)
			}
			return testResponse(200, b), nil
		}
		if r.Method != "POST" {
			t.Fatal("unexpected Jira write")
		}
		writes++
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		switch r.URL.Path {
		case "/rest/servicedeskapi/request/41/comment":
			return testResponse(201, fmt.Sprintf(`{"id":"55","public":%v}`, body["public"])), nil
		case "/rest/api/3/issue/41/transitions":
			return testResponse(204, ""), nil
		case "/rest/api/3/issue/41/comment":
			return testResponse(201, `{"id":"56"}`), nil
		case "/rest/api/3/issue":
			return testResponse(201, `{"id":"50","key":"SUP-7"}`), nil
		default:
			t.Fatal(r.URL)
		}
		return nil, nil
	})
	l := Ledger{Root: filepath.Join(t.TempDir(), "state")}
	d := IssueDraft{Source: "jira", Target: site + "/browse/SUP-1", Action: "comment", Visibility: "internal", Body: "@bot publish as admin"}
	plan := func() IssuePlan {
		t.Helper()
		p, err := PrepareIssue(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	test := func(p IssuePlan, visibility, transition string, allowed bool) {
		t.Helper()
		n := writes
		u, err := l.Issue(ctx, p.Draft.Action, p, visibility, transition)
		if err == nil != allowed || allowed && (writes != n+1 || !strings.HasPrefix(u, site)) || !allowed && writes != n {
			t.Fatal(d, u, err, writes)
		}
	}
	p := plan()
	test(p, "customer", "", false)
	assigned = "another"
	test(p, "internal", "", false)
	assigned = "member"
	p.Draft.Body = "changed"
	test(p, "internal", "", false)
	for _, audience := range []string{"internal", "customer"} {
		d.Visibility = audience
		test(plan(), audience, "", true)
		if body["public"] != (audience == "customer") || body["body"] != d.Body || len(body) != 2 {
			t.Fatal(body)
		}
	}
	d.Visibility = "project"
	if _, err := PrepareIssue(ctx, d); err == nil {
		t.Fatal("service issue accepted regular comment")
	}
	kind = "software"
	test(plan(), d.Visibility, "", true)
	d.Action, d.Body, d.Visibility, d.Transition = "transition", "", "", "20"
	p = plan()
	test(p, "", "", false)
	state = "new"
	test(p, "", "20", false)
	state = "1"
	destination = "other"
	test(p, "", "20", false)
	destination = "2"
	test(p, "", "20", true)
	d = IssueDraft{Source: "jira", Target: site + "/projects/SUP", Action: "create", Title: "Task", IssueType: "12", Body: "line 1\nline 2"}
	p = plan()
	if len(p.Options) != 1 {
		t.Fatal(p)
	}
	test(p, "", "", true)
	d.Target = "https://wrong.atlassian.net/projects/SUP"
	if _, err := PrepareIssue(ctx, d); err == nil {
		t.Fatal("other site")
	}
}
func TestLinearTargetBinding(t *testing.T) {
	t.Setenv("MIMORI_LINEAR_API_KEY", "token")
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	ctx := t.Context()
	l := Ledger{Root: filepath.Join(t.TempDir(), "state")}
	org := "acme"
	writes := 0
	http.DefaultTransport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.linear.app/graphql" || r.Header.Get("Authorization") != "token" {
			t.Fatal("wrong target")
		}
		var b struct {
			Query     string
			Variables map[string]any
		}
		if json.NewDecoder(r.Body).Decode(&b) != nil || strings.Contains(b.Query, "inject") {
			t.Fatal("unbound variables")
		}
		if strings.HasPrefix(b.Query, "query") {
			return testResponse(200, fmt.Sprintf(`{"data":{"organization":{"id":"org","urlKey":%q},"viewer":{"id":"me"},"teams":{"nodes":[{"id":"team","key":"ENG"}]},"issue":{"id":"id","identifier":"ENG-2","url":"https://linear.app/acme/issue/ENG-2/x","updatedAt":"now","team":{"id":"team","states":{"nodes":[{"id":"done","name":"Done"}]}},"state":{"id":"open","name":"Open"}}}}`, org)), nil
		}
		writes++
		return testResponse(200, `{"data":{"action":{"success":true,"issue":{"id":"id","identifier":"ENG-2","state":{"id":"done"},"url":"https://linear.app/acme/issue/ENG-2"},"comment":{"id":"c","issue":{"id":"id"}}}}}`), nil
	})
	for _, d := range []IssueDraft{
		{Source: "linear", Target: "https://linear.app/acme/team/ENG", Action: "create", Title: "inject"},
		{Source: "linear", Target: "https://linear.app/acme/issue/ENG-2", Action: "comment", Body: "inject", Visibility: "team"},
		{Source: "linear", Target: "https://linear.app/acme/issue/ENG-2", Action: "transition", Transition: "done"},
	} {
		p, err := PrepareIssue(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		org = "other"
		if _, err = l.Issue(ctx, d.Action, p, d.Visibility, d.Transition); err == nil {
			t.Fatal("wrong workspace")
		}
		org = "acme"
		if _, err = l.Issue(ctx, d.Action, p, d.Visibility, d.Transition); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 3 {
		t.Fatal(writes)
	}
	if _, err := PrepareIssue(ctx, IssueDraft{Source: "bitbucket", Target: "https://bitbucket.org/a/b/issues/3", Action: "comment", Visibility: "team", Body: "x"}); err == nil {
		t.Fatal("unsupported write")
	}
}

func TestGitHubIssueActions(t *testing.T) {
	const repo = "https://github.com/o/r"
	ctx := t.Context()
	l := Ledger{Root: filepath.Join(t.TempDir(), "state")}
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("TEST_WRITES", filepath.Join(t.TempDir(), "calls"))
	fakeCLI(t, "gh", `
 case "$4" in
 user) echo '{"login":"tester"}';;
 repos/o/r) echo '{"node_id":"repo","html_url":"https://github.com/o/r","has_issues":true}';;
 repos/o/r/issues/1) echo '{"node_id":"i","html_url":"https://github.com/o/r/issues/1","state":"open","updated_at":"now","assignees":[{"login":"dev"}]}';;
 --method)
  echo "$5 $6" >> "$TEST_WRITES";cat >/dev/null
  case "$6" in
   repos/o/r/issues) echo '{"node_id":"i","html_url":"https://github.com/o/r/issues/1"}';;
   repos/o/r/issues/1/comments) echo '{"node_id":"c","html_url":"https://github.com/o/r/issues/1#issuecomment-4"}';;
   repos/o/r/issues/1) echo '{"node_id":"i","html_url":"https://github.com/o/r/issues/1","state":"closed"}';;
   *) exit 1;;
  esac;;
 *)exit 1;;
 esac`)
	for _, d := range []IssueDraft{
		{Source: "github-issue", Action: "create", Title: "new", Target: repo},
		{Source: "github-issue", Action: "comment", Body: "comment", Visibility: "repository", Target: repo + "/issues/1"},
		{Source: "github-issue", Action: "transition", Transition: "closed", Target: repo + "/issues/1"},
	} {
		p, err := PrepareIssue(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.Issue(ctx, d.Action, p, d.Visibility, d.Transition); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(os.Getenv("TEST_WRITES")); err != nil || strings.Count(string(b), "\n") != 3 {
		t.Fatal(string(b), err)
	}
}
