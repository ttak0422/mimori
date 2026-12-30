// Package resource defines persistent identities shared by Work and integrations.
// Lookups may add a new title or status. Neither is part of an identity.
package resource

import (
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Reference struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Vault  string `json:"vault,omitempty"`
	Title  string `json:"title,omitempty"`
}

func (r Reference) Same(other Reference) bool {
	return r.Source == other.Source && r.Target == other.Target && r.Vault == other.Vault
}

var (
	delegationPath = regexp.MustCompile("^(codex|claude-code)/[a-f0-9]{32}/[a-f0-9]{32}$")
	repoPath       = regexp.MustCompile("^/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$")
	remotePaths    = map[string]*regexp.Regexp{
		"github-pr":    regexp.MustCompile("^/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+/pull/[1-9][0-9]*$"),
		"github-issue": regexp.MustCompile("^/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+/issues/[1-9][0-9]*$"),
		"linear":       regexp.MustCompile("^/[^/]+/issue/[a-zA-Z0-9_-]+(-[0-9]+)(/[^/]+)?$"),
		"jira":         regexp.MustCompile("^/browse/[a-zA-Z0-9_]+-[0-9]+$"),
		"confluence":   regexp.MustCompile("^/wiki/spaces/[^/]+/pages/[1-9][0-9]*(/[^/]+)?$"),
		"bitbucket":    regexp.MustCompile("^/[^/]+/[^/]+/pull-requests/[1-9][0-9]*$"),
	}
)

func text(s string) bool {
	return len(s) <= 4096 && strings.TrimSpace(s) == s && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (r Reference) Validate() error {
	if r.Target == "" || !text(r.Target) || !text(r.Vault) || !text(r.Title) || len(r.Title) > 1024 || (r.Source != "track" && r.Vault != "") {
		return errors.New("invalid reference fields")
	}
	switch r.Source {
	case "delegation":
		if !delegationPath.MatchString(r.Target) {
			return errors.New("expected provider/parent-thread/task for delegation")
		}
	case "track":
		n, err := strconv.ParseInt(r.Target, 10, 64)
		if err != nil || n < 1 || strconv.FormatInt(n, 10) != r.Target || !absolute(r.Vault) {
			return errors.New("Track requires a note ID and absolute vault path")
		}
	case "worktree":
		if !absolute(r.Target) {
			return errors.New("expected an absolute worktree root")
		}
	default:
		u, err := httpsURL(r.Target, remotePaths[r.Source])
		if err != nil {
			return err
		}
		switch r.Source {
		case "linear":
			if u.Host != "linear.app" {
				return errors.New("expected a linear.app issue")
			}
		case "bitbucket":
			if u.Host != "bitbucket.org" {
				return errors.New("expected a bitbucket.org pull request")
			}
		case "jira", "confluence":
			if !strings.HasSuffix(u.Host, ".atlassian.net") {
				return errors.New("expected an Atlassian Cloud site")
			}
		}
	}
	return nil
}

func absolute(s string) bool {
	return filepath.IsAbs(s) && filepath.Clean(s) == s
}

// GitHubRepository accepts a repository root for creating a draft PR.
func GitHubRepository(raw string) (*url.URL, error) {
	return httpsURL(raw, repoPath)
}

func httpsURL(raw string, pattern *regexp.Regexp) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || pattern == nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || !text(u.Path) ||
		strings.ContainsAny(u.Path, "\\?#") || strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") ||
		filepath.Clean(u.Path) != u.Path || !pattern.MatchString(u.Path) {
		return nil, errors.New("expected a canonical HTTPS URL for the selected service")
	}
	return u, nil
}
