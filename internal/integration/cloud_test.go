package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestCloud(t *testing.T) {
	t.Setenv("MIMORI_LINEAR_API_KEY", "linear-key")
	t.Setenv("MIMORI_ATLASSIAN_SITE", "https://acme.atlassian.net")
	t.Setenv("MIMORI_ATLASSIAN_EMAIL", "dev@example.org")
	t.Setenv("MIMORI_ATLASSIAN_TOKEN", "secret")
	t.Setenv("MIMORI_ATLASSIAN_CLOUD_ID", "")
	t.Setenv("MIMORI_BITBUCKET_EMAIL", "")
	t.Setenv("MIMORI_BITBUCKET_TOKEN", "token")
	t.Setenv("MIMORI_BITBUCKET_REPO", "team/repo")
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	count, code := 0, 200
	var reply string
	http.DefaultTransport = transport(func(req *http.Request) (*http.Response, error) {
		count++
		switch req.URL.Host {
		case "api.linear.app":
			if req.Method != "POST" || req.Header.Get("Authorization") != "linear-key" || req.URL.Path != "/graphql" {
				t.Fatal("bad graphql request")
			}
			var v struct {
				Query     string
				Variables map[string]any
			}
			if json.NewDecoder(req.Body).Decode(&v) != nil || strings.Contains(v.Query, "quoted") || !strings.HasPrefix(v.Query, "query(") {
				t.Fatal("unbound variables")
			}
		case "acme.atlassian.net", "api.atlassian.com":
			name, token, ok := req.BasicAuth()
			if req.Method != "GET" || !ok || name != "dev@example.org" || token != "secret" {
				t.Fatal("bad Atlassian request")
			}
			if v := req.URL.Query().Get("jql"); v != "" && !strings.Contains(v, `text ~ "quoted\"word"`) {
				t.Fatal(v)
			}
		case "api.bitbucket.org":
			if req.Method != "GET" || req.Header.Get("Authorization") != "Bearer token" || !strings.HasPrefix(req.URL.Path, "/2.0/repositories/team/repo/pullrequests") {
				t.Fatal("bad Bitbucket request")
			}
		default:
			t.Fatalf("unexpected host %s", req.URL.Host)
		}
		h := http.Header{}
		if code == 302 {
			h.Set("Location", "https://other.example.org")
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(reply)), Header: h, Request: req}, nil
	})
	for _, test := range []struct{ source, list, detail, key, body string }{
		{"linear", `{"data":{"issues":{"nodes":[{"identifier":"APP-2","title":"Login","url":"https://linear.app/acme/issue/APP-2/login","state":{"name":"Open"}}],"pageInfo":{"hasNextPage":true}}}}`, `{"data":{"issue":{"identifier":"APP-2","url":"https://linear.app/acme/issue/APP-2/renamed","title":"Login","description":"Details"}}}`, "APP-2", "Details"},
		{"jira", `{"issues":[{"key":"APP-2","fields":{"summary":"Login"}}],"nextPageToken":"opaque"}`, `{"key":"APP-2","fields":{"summary":"Login","description":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"First"},{"type":"hardBreak"},{"type":"text","text":"Second"}]}]}}}`, "APP-2", "First\nSecond"},
		{"confluence", `{"results":[{"id":"23","title":"Login","_links":{"webui":"/spaces/TEAM/pages/23/Title"}}],"_links":{"next":"opaque"}}`, `{"id":"23","title":"Login","body":{"atlas_doc_format":{"value":"{\"type\":\"doc\",\"content\":[{\"type\":\"text\",\"text\":\"Wiki\"}]}"}},"_links":{"webui":"/wiki/spaces/TEAM/pages/23/Renamed"}}`, "23", "Wiki"},
		{"bitbucket", `{"values":[{"id":4,"title":"Login"}],"next":"opaque"}`, `{"id":4,"title":"Login","description":"Diff","state":"OPEN"}`, "#4", "Diff"},
	} {
		q := Query{Source: test.source, Search: "quoted\"word", Limit: 1}
		reply = test.list
		r, err := Fetch(t.Context(), q)
		if err != nil || len(r.Items) != 1 || r.Items[0].Key != test.key || !r.More {
			t.Fatalf("%s list: %+v %v", q.Source, r, err)
		}
		q.Search, q.Target = "", r.Items[0].Target
		reply = test.detail
		r, err = Fetch(t.Context(), q)
		if err != nil || len(r.Items) != 1 || r.Items[0].Body != test.body || r.Items[0].Target != q.Target {
			t.Fatalf("%s detail: %+v %v", q.Source, r, err)
		}
		reply = "{}"
		if _, err = Fetch(t.Context(), q); err == nil {
			t.Fatal("accepted empty response", q.Source)
		}
	}
	before := count
	for _, q := range []Query{
		{Source: "jira", Target: "https://other.atlassian.net/browse/A-1", Limit: 1},
		{Source: "bitbucket", Target: "https://redirect.example.com/owner/repo/pull-requests/1", Limit: 1},
		{Source: "linear", Target: "https://login@linear.app/owner/issue/A-2", Limit: 1},
		{Source: "confluence", Target: "https://evil.example.org/wiki/spaces/A/pages/2", Limit: 1},
	} {
		if _, err := Fetch(t.Context(), q); err == nil || count != before {
			t.Fatal("attempted a wrong-host request")
		}
	}
	q := Query{Source: "jira", Target: "A-1", Limit: 1}
	for _, s := range []int{302, 401, 403, 404, 429, 503} {
		reply, code = "secret", s
		if _, err := Fetch(t.Context(), q); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal(s, err)
		}
	}
	if count != before+6 {
		t.Fatal("retried or followed redirect")
	}
}
