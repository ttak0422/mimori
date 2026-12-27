package resource

import "testing"

func TestReference(t *testing.T) {
	for _, r := range []Reference{
		{Source: "github-pr", Target: "https://github.com/team/repo/pull/12"},
		{Source: "github-issue", Target: "https://github.example.org/team/r.x/issues/3"},
		{Source: "bitbucket", Target: "https://bitbucket.org/team/repo/pull-requests/1"},
		{Source: "linear", Target: "https://linear.app/team/issue/ISS-1"},
		{Source: "jira", Target: "https://team.atlassian.net/browse/EX-13"},
		{Source: "confluence", Target: "https://team.atlassian.net/wiki/spaces/DEV/pages/19"},
		{Source: "track", Target: "100", Vault: "/vault 日本語"},
		{Source: "worktree", Target: "/dir with spaces"},
	} {
		if err := r.Validate(); err != nil {
			t.Errorf("reject %v: %v", r, err)
		}
	}
	for _, r := range []Reference{
		{Source: "github-pr", Target: "https://github.com/o/r/issues/3"},
		{Source: "github-issue", Target: "https://github.com/o/r/issues/3?token=secret"},
		{Source: "github-pr", Target: "https://user@github.com/o/r/pull/1"},
		{Source: "github-pr", Target: "https://github.com/../r/pull/1"},
		{Source: "github-pr", Target: "https://github.com/o/r/pull/1#token"},
		{Source: "github-pr", Target: "http://github.com/o/r/pull/1"},
		{Source: "jira", Target: "https://abc.atlassian.net.fake/browse/AA-12"},
		{Source: "confluence", Target: "https://site.atlassian.net/wiki/spaces/S/pages/0"},
		{Source: "linear", Target: "https://evil.com/team/issue/L-42"},
		{Source: "linear", Target: "https://linear.app/team%2Fissue%2FL-42"},
		{Source: "track", Target: "99", Vault: "../bad"},
		{Source: "track", Target: "-1", Vault: "/vault"},
		{Source: "track", Target: "01", Vault: "/vault"},
		{Source: "track", Target: "9223372036854775808", Vault: "/vault"},
		{Source: "track", Target: "1", Vault: "/vault", Title: "hi\nx"},
		{Source: "worktree", Target: "/tmp/work", Vault: "/vault"},
		{Source: "worktree", Target: "/tmp/../abc"},
	} {
		if err := r.Validate(); err == nil {
			t.Errorf("accepted %v", r)
		}
	}
}
