package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
)

func publicationIntent(q Publication) intent {
	return intent{action: q.Action, actor: q.Plan.Actor, target: q.Plan.Target, version: q.Plan.Version, subject: q.Job, reason: q.Reason, payload: q}
}
func checkPublication(q Publication) error {
	if q.Action != "rerun" && (q.Job != "" || q.Reason != "") || q.Action != "reply" && q.ReplyTo != 0 || q.Action != "merge" && q.Action != "queue" && q.Method != "" ||
		q.Action != "update-branch" && q.Action != "merge" && q.Action != "queue" && len(q.Stack) > 0 {
		return errors.New("unexpected fields for this action")
	}
	if q.Action == "rerun" && (q.Job == "" || strings.TrimSpace(q.Reason) == "") {
		return errors.New("select a failed job and supply a reason")
	}
	if q.Action == "edit" && (q.Title == "" && q.Body == "" || oneLine(q.Title) != q.Title) {
		return errors.New("supply a single-line title or a body")
	}
	if q.Action == "merge" || q.Action == "queue" {
		if !slices.Contains([]string{"merge", "squash", "rebase"}, q.Method) || q.Plan.Draft {
			return errors.New("select a non-draft PR and an explicit merge method")
		}
		if len(q.Stack) > 0 && q.Stack[0] != q.Plan {
			return errors.New("merge only the bottom layer, then refresh the stack")
		}
	}
	if (q.Action == "ready" || q.Action == "rerun" || q.Action == "merge" || q.Action == "queue" || q.Action == "update-branch") && (q.Body != "" || q.Title != "") {
		return errors.New("unexpected pull request text")
	}
	return nil
}

// Stack returns the exact bottom-to-top sequence the caller reviewed. Each
// mutation accepts a single layer. Subsequent layers require a fresh read.
func Stack(ctx context.Context, targets []string) ([]Plan, error) {
	if len(targets) < 2 || len(targets) > 32 {
		return nil, errors.New("expected two to 32 pull requests")
	}
	var plans []Plan
	var repo string
	for i, t := range targets {
		u, err := githubTarget("github-pr", t)
		if err != nil {
			return nil, err
		}
		prefix := u.Host + strings.Split(u.Path, "/pull/")[0]
		p, err := Prepare(ctx, t)
		if err != nil || p.State != "OPEN" || p.Fork || p.Branch == "" || p.Base == "" || !sha.MatchString(p.BaseVersion) || slices.Contains(plans, p) {
			return nil, errors.New("expected current, distinct branches in a single repository")
		}
		if i > 0 && (repo != prefix || p.Actor != plans[0].Actor || plans[i-1].Branch != p.Base || plans[i-1].Version != p.BaseVersion) {
			return nil, errors.New("stack order, lower head or account changed")
		}
		repo = prefix
		plans = append(plans, p)
	}
	return plans, nil
}

func (l Ledger) changePull(ctx context.Context, in Publication, u *url.URL, base, number string) (string, error) {
	p := in.Plan
	path := base + "/pulls/" + number
	if in.Action == "rerun" {
		j, err := jobAt(ctx, p.Target, p.Version, in.Job)
		if err != nil {
			return "", err
		}
		if again, err := Prepare(ctx, p.Target); err != nil || again != p {
			return "", errors.New("pull request changed before rerun")
		}
		return l.apply(ctx, publicationIntent(in), func() (string, error) {
			_, err := gh(ctx, nil, "api", "--hostname", u.Host, "--method", "POST", base+"/actions/jobs/"+j.id+"/rerun")
			return in.Job, err
		})
	}
	if in.Action == "ready" && !p.Draft {
		return "", errors.New("expected a draft PR")
	}
	if in.Action == "merge" || in.Action == "queue" {
		s, err := PullSnapshot(ctx, p.Target)
		if err != nil || s.Actor != p.Actor || s.Head != p.Version || s.Base != p.BaseVersion || s.Draft || s.Queued || s.Auto || s.Conflict || s.State != "OPEN" || s.Review == "CHANGES_REQUESTED" {
			return "", errors.New("recheck the head, review and merge queue")
		}
	}
	return l.apply(ctx, publicationIntent(in), func() (string, error) {
		switch in.Action {
		case "queue", "ready":
			args := []string{"pr", "ready", p.Target}
			if in.Action == "queue" {
				args = []string{"pr", "merge", p.Target, "--auto", "--match-head-commit", p.Version, "--" + in.Method}
			}
			if _, err := gh(ctx, nil, args...); err != nil {
				return "", err
			}
			s, err := PullSnapshot(ctx, p.Target)
			if err != nil || s.Head != p.Version || s.Actor != p.Actor || in.Action == "queue" && !(s.Auto || s.Queued || s.State == "MERGED") || in.Action == "ready" && s.Draft {
				return "", errors.New("cannot verify PR operation")
			}
			return p.Target, nil
		}
		method := "PUT"
		payload := map[string]string{}
		switch in.Action {
		case "edit":
			method = "PATCH"
			if in.Title != "" {
				payload["title"] = in.Title
			}
			if in.Body != "" {
				payload["body"] = in.Body
			}
		case "update-branch":
			path += "/update-branch"
			payload["expected_head_sha"] = p.Version
		case "merge":
			path += "/merge"
			payload["sha"] = p.Version
			payload["merge_method"] = in.Method
		default:
			return "", errors.New("unhandled PR operation")
		}
		raw, _ := json.Marshal(payload)
		response, err := gh(ctx, bytes.NewReader(raw), "api", "--hostname", u.Host, "--method", method, path, "--input", "-")
		var result struct {
			URL          string `json:"html_url"`
			Merged       bool
			SHA, Message string
			Head         struct{ SHA string }
		}
		if err != nil || json.Unmarshal(response, &result) != nil {
			return "", errors.New("invalid PR response")
		}
		switch in.Action {
		case "merge":
			if !result.Merged || !sha.MatchString(result.SHA) {
				return "", errors.New("merge unconfirmed")
			}
		case "update-branch":
			if result.Message == "" || result.URL != "" && result.URL != p.Target {
				return "", errors.New("branch update unconfirmed")
			}
		case "edit":
			if result.URL != p.Target || result.Head.SHA != p.Version {
				return "", errors.New("PR identity changed")
			}
		}
		return p.Target, nil
	})
}
