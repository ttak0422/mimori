package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func graphPR(number int, base, head string) graphPull {
	return graphPull{
		githubItem: githubItem{Number: number, Title: fmt.Sprint("Layer ", number),
			URL: fmt.Sprintf("https://github.com/u/repo/pull/%d", number), State: "OPEN",
			HeadRefName: head, HeadRefOid: "oid-" + head},
		IsCrossRepository: new(bool), BaseRefName: base, BaseRefOid: "oid-" + base,
	}
}

func graphPage(focus graphPull, branches ...[]graphPull) map[string]any {
	repo := map[string]any{"defaultBranchRef": map[string]any{"name": "main"}, "focus": focus}
	for i, nodes := range branches {
		repo[fmt.Sprintf("b%d", i)] = map[string]any{"nodes": nodes, "pageInfo": map[string]bool{"hasNextPage": false}}
	}
	return map[string]any{"data": map[string]any{"viewer": map[string]string{"login": "me"}, "repository": repo}}
}

func graphPages(t *testing.T, responses ...map[string]any) string {
	t.Helper()
	t.Setenv("GH_HOST", "github.com")
	dir := t.TempDir()
	t.Setenv("GRAPH_DIR", dir)
	for i, response := range responses {
		b, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i+1)), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return fakeCLI(t, "gh", `
test "$*" = "api --hostname github.com graphql --input -"
cat >> "$TEST_LOG"
echo >> "$TEST_LOG"
n=$(wc -l < "$TEST_LOG")
cat "$GRAPH_DIR/$((n))"
`)
}

func TestPullGraph(t *testing.T) {
	base := "part/$base"
	parent, focus := graphPR(8, "main", base), graphPR(9, base, "side")
	parent.Author.Login = "me"
	focus.Author.Login = "other"
	focus.CI.State = "FAILURE"
	focus.Mergeable = "CONFLICTING"
	focus.ViewerLatestReview.SubmittedAt = "2026-08-09T12:34:00Z"
	focus.ReviewRequests.Nodes = append(focus.ReviewRequests.Nodes, struct{ RequestedReviewer struct{ Login string } }{})
	focus.ReviewRequests.Nodes[0].RequestedReviewer.Login = "me"
	fork := graphPR(33, "main", base)
	*fork.IsCrossRepository = true
	sibling := graphPR(10, base, "other")
	sibling.Assignees.Nodes = []struct{ Login string }{{"Me"}}
	sibling.IsDraft = true
	none := []graphPull{}
	log := graphPages(t,
		graphPage(focus),
		graphPage(focus, []graphPull{parent, fork}, none),
		graphPage(focus, []graphPull{focus, sibling}),
		graphPage(focus, none))
	q := Query{Source: "github-pr", Graph: true, Target: focus.URL, Limit: 20}
	r, err := Fetch(t.Context(), q)
	if err != nil || len(r.Items) != 3 || r.More || r.Graph.Focus != q.Target || r.Graph.Default != "main" {
		t.Fatal(r, err)
	}
	first, second, third := r.Items[0].Pull, r.Items[1].Pull, r.Items[2].Pull
	if !first.Requested || !first.Reviewed || !first.Conflict || first.CI != "FAILURE" || !second.Authored ||
		!third.Assigned || r.Items[2].State != "DRAFT" || !slices.Equal(first.Parents, []string{"#8"}) ||
		!slices.Equal(third.Parents, []string{"#8"}) || len(second.Parents) != 0 {
		t.Fatal(first, second, third)
	}
	calls, err := os.ReadFile(log)
	if err != nil || strings.Count(string(calls), "query Stack") != 4 {
		t.Fatal(err, string(calls))
	}
	for _, raw := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		var request struct{ Query string }
		if json.Unmarshal([]byte(raw), &request) != nil || strings.Contains(request.Query, base) ||
			strings.Contains(request.Query, "body") || strings.Contains(request.Query, "comments") {
			t.Fatalf("branch interpolation or unexpected fields: %s", raw)
		}
	}
}

func TestPullGraphBoundaries(t *testing.T) {
	focus := graphPR(11, "main", "base")
	q := Query{Source: "github-pr", Graph: true, Target: focus.URL, Limit: 20}
	t.Run("cycle", func(t *testing.T) {
		a, b := graphPR(11, "two", "one"), graphPR(12, "one", "two")
		graphPages(t, graphPage(a), graphPage(a, []graphPull{b}, []graphPull{b}), graphPage(a, []graphPull{a}, []graphPull{a}))
		r, err := Fetch(t.Context(), q)
		if err != nil || len(r.Items) != 2 || r.More || r.Items[0].Pull.Parents[0] != "#12" || r.Items[1].Pull.Parents[0] != "#11" {
			t.Fatal(r, err)
		}
	})
	t.Run("limit", func(t *testing.T) {
		graphPages(t, graphPage(focus))
		tiny := q
		tiny.Limit = 1
		r, err := Fetch(t.Context(), tiny)
		if err != nil || len(r.Items) != 1 || !r.More {
			t.Fatal(r, err)
		}
	})
	t.Run("closed", func(t *testing.T) {
		closed := focus
		closed.State = "MERGED"
		graphPages(t, graphPage(closed))
		r, err := Fetch(t.Context(), q)
		if err != nil || len(r.Items) != 1 || r.More {
			t.Fatal(r, err)
		}
	})
	for _, mode := range []string{"wrong repo", "wrong branch", "changed oid", "focus advanced", "partial", "missing batch"} {
		t.Run(mode, func(t *testing.T) {
			child := graphPR(12, "base", "topic")
			again := focus
			switch mode {
			case "wrong repo":
				child.URL = "https://github.com/other/repo/pull/12"
			case "wrong branch":
				child.BaseRefName = "other"
			case "changed oid":
				child.BaseRefOid = "new"
			case "focus advanced":
				again.HeadRefOid = "new"
			}
			reply := graphPage(again, []graphPull{child})
			if mode == "partial" {
				reply["errors"] = []string{"not authorized"}
			} else if mode == "missing batch" {
				reply = graphPage(again)
			}
			graphPages(t, graphPage(focus), reply)
			if r, err := Fetch(t.Context(), q); err == nil || len(r.Items) != 0 {
				t.Fatal("accepted partial or inconsistent graph", r)
			}
		})
	}
}
