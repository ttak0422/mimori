// Package integration reads development context without starting an agent,
// creating Work records or publishing anything to a service.
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

type Query struct {
	Source, Target, Search, Vault, ExpectedVault string
	List, Summary, Graph                         bool
	Limit                                        int
}

type Result struct {
	Items    []Item     `json:"items"`
	Graph    *PullGraph `json:"graph,omitempty"`
	More     bool       `json:"more,omitempty"`
	Warnings []string   `json:"warnings,omitempty"`
}

type Item struct {
	resource.Reference
	Key      string    `json:"key,omitempty"`
	State    string    `json:"state,omitempty"`
	Body     string    `json:"body,omitempty"`
	Path     string    `json:"path,omitempty"`
	Line     int       `json:"line,omitempty"`
	Head     string    `json:"head,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Review   string    `json:"review,omitempty"`
	Updated  string    `json:"updated,omitempty"`
	Checks   []Check   `json:"checks,omitempty"`
	Comments []Comment `json:"comments,omitempty"`
	Pull     *PullNode `json:"pull,omitempty"`
}

type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	URL    string `json:"url,omitempty"`
}

type Comment struct {
	Author string `json:"author"`
	Body   string `json:"body"`
	State  string `json:"state,omitempty"`
	Path   string `json:"path,omitempty"`
	Line   int    `json:"line,omitempty"`
	ID     int64  `json:"id,omitempty"`
}

func Fetch(ctx context.Context, q Query) (Result, error) {
	if q.Limit < 1 || q.Limit > 50 {
		return Result{}, errors.New("limit must be between 1 and 50")
	}
	if (q.Target != "" && (q.Search != "" || q.List)) || (q.List && q.Search != "") {
		return Result{}, errors.New("choose a target or a list/search")
	}
	if q.Summary && (q.Source != "github-pr" || q.Target == "") {
		return Result{}, errors.New("summary requires a GitHub PR target")
	}
	if q.Graph && (q.Source != "github-pr" || q.Summary || q.Target == "") {
		return Result{}, errors.New("graph requires a GitHub PR URL without --summary")
	}
	if (q.Vault != "" || q.ExpectedVault != "") && q.Source != "track" {
		return Result{}, errors.New("vault is only valid for Track")
	}
	if len(q.Target) > 4096 || len(q.Search) > 2048 || strings.IndexFunc(q.Search+q.Target, unicode.IsControl) >= 0 {
		return Result{}, errors.New("expected a single line query or target")
	}

	var r Result
	var err error
	switch q.Source {
	case "github-pr", "github-issue":
		r, err = github(ctx, q)
	case "track":
		r, err = track(ctx, q)
	case "worktree":
		r, err = worktrees(ctx, q)
	case "linear", "jira", "confluence", "bitbucket":
		r, err = cloud(ctx, q)
	default:
		return Result{}, errors.New("unknown source")
	}
	if err != nil {
		return Result{}, err
	}
	if r.Items == nil {
		r.Items = []Item{}
	}
	if len(r.Items) > q.Limit {
		r.More = true
		r.Items = r.Items[:q.Limit]
	}
	for i := range r.Items {
		v := &r.Items[i]
		v.Title = oneLine(v.Title)
		if v.Source != q.Source || v.Title == "" {
			return Result{}, fmt.Errorf("%s: incomplete result", q.Source)
		}
		if err := v.Validate(); err != nil {
			return Result{}, fmt.Errorf("%s: %w", q.Source, err)
		}
	}
	if q.Target != "" && !q.Graph && len(r.Items) != 1 {
		return Result{}, fmt.Errorf("%s: target unavailable", q.Source)
	}
	return r, nil
}

func oneLine(s string) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsControl), " ")
	s = strings.TrimSpace(s)
	if len(s) <= 1024 {
		return s
	}
	s = s[:1020]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

func positive(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

const maxResponse = 8 << 20

type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		b.overflow = true
		return 0, errors.New("response too large")
	}
	return b.buf.Write(p)
}

type directoryKey struct{}

// WithDirectory binds a tool invocation to its owning thread's verified
// checkout. A daemon may serve many checkouts and must never call os.Chdir.
func WithDirectory(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, directoryKey{}, path)
}

// Execute an argv directly. Bound output, do not allow interactive prompts,
// and reap stalled children even when the editor goes away.
func cliCommand(ctx context.Context, name string, args []string, env []string, input io.Reader) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, _ = ctx.Value(directoryKey{}).(string)
	if env == nil {
		env = environment()
	}
	cmd.Env = env
	cmd.Stdin = input
	cmd.WaitDelay = time.Second
	return cmd
}

func command(ctx context.Context, name string, args []string, env []string, input io.Reader) ([]byte, error) {
	cmd := cliCommand(ctx, name, args, env, input)
	out, diag := limitedBuffer{limit: maxResponse}, limitedBuffer{limit: 8192}
	cmd.Stdout, cmd.Stderr = &out, &diag
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s: %w", name, ctx.Err())
		}
		if out.overflow || diag.overflow {
			return nil, fmt.Errorf("%s: response too large", name)
		}
		msg := oneLine(redact(diag.buf.String()))
		if name == "track" {
			var failure struct{ Error string }
			if json.Unmarshal(out.buf.Bytes(), &failure) == nil && failure.Error != "" {
				msg = oneLine(redact(failure.Error))
			}
		}
		if msg != "" {
			return nil, fmt.Errorf("%s: %s", name, msg)
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return out.buf.Bytes(), nil
}

func environment(exclude ...string) []string {
	// Do not export credentials for other services to git, gh or track.
	exclude = append(exclude, "MIMORI_LINEAR_API_KEY=", "MIMORI_ATLASSIAN_TOKEN=", "MIMORI_BITBUCKET_TOKEN=", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY=", "AWS_SECRET_ACCESS_KEY=", "AWS_SESSION_TOKEN=", "MIMORI_SECRET_", "MIMORI_MCP_")
	var env []string
next:
	for _, kv := range os.Environ() {
		for _, prefix := range exclude {
			if strings.HasPrefix(kv, prefix) {
				continue next
			}
		}
		env = append(env, kv)
	}
	return env
}
