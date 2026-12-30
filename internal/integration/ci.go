package integration

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	ansi       = regexp.MustCompile("\\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\\x07\\n]*(?:\\x07|$))")
	privateKey = regexp.MustCompile(`(?s)-----BEGIN [^\n-]*PRIVATE KEY-----.*?(?:-----END [^\n-]*PRIVATE KEY-----|$)`)
	assignment = regexp.MustCompile(`(?im)(?:\b[A-Z0-9_-]*(?:password|passwd|token|secret|authorization|api[_-]?key|private[_-]?key|session[_-]?id|cookie|credential|access[_-]?key)[A-Z0-9_-]*["']?\s*[:=]\s*|::add-mask::|\b(?:bearer|basic)\s+)[^\n]+`)
	opaque     = regexp.MustCompile(`(?:\b(?:gh[pousr]_|github_pat_|sk-|xox[baprs]-)[a-zA-Z0-9_\-]{6,}|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b|\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+|https?://[^\s/@]+@|https?://[^\s?]+\?[^\s]+)`)
)

func redact(s string) string {
	s = ansi.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r == 127 {
			return -1
		}
		return r
	}, s)
	s = privateKey.ReplaceAllString(s, "[private key redacted]")
	s = assignment.ReplaceAllString(s, "[redacted]")
	return opaque.ReplaceAllString(s, "[redacted]")
}
func boundedLog(data []byte) string {
	s := redact(string(data))
	const max = 128 << 10
	if len(s) > max {
		s = s[len(s)-max:]
		if i := strings.IndexByte(s, '\n'); i >= 0 && i < 1024 {
			s = s[i+1:]
		}
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
		s = "[Earlier output omitted]\n" + s
	}
	return s
}

type checkedJob struct{ host, repo, id, run string }

func jobAt(ctx context.Context, pr, head, check string) (checkedJob, error) {
	var j checkedJob
	u, err := githubTarget("github-pr", pr)
	if err != nil {
		return j, err
	}
	base := strings.Split(u.Path, "/")
	repo := base[1] + "/" + base[2]
	job, err := url.Parse(check)
	if err != nil || job.Scheme != "https" || job.User != nil || job.Host != u.Host || !sha.MatchString(head) || job.RawPath != "" || job.RawQuery != "" || job.Fragment != "" {
		return j, errors.New("expected a GitHub Actions job link")
	}
	parts := strings.Split(job.Path, "/")
	if len(parts) != 8 || parts[1]+"/"+parts[2] != repo || parts[3] != "actions" || parts[4] != "runs" || !positive(parts[5]) || parts[6] != "job" || !positive(parts[7]) {
		return j, errors.New("expected a GitHub Actions job on this repository")
	}
	j = checkedJob{host: u.Host, repo: repo, id: parts[7], run: parts[5]}
	var result struct {
		SHA        string `json:"head_sha"`
		ID         int64
		Run        int64 `json:"run_id"`
		Conclusion string
	}
	if err = githubRead(ctx, &result, "api", "--hostname", u.Host, "repos/"+repo+"/actions/jobs/"+j.id); err != nil {
		return j, errors.New("cannot verify selected job")
	}
	if result.SHA != head || strconv.FormatInt(result.ID, 10) != j.id || strconv.FormatInt(result.Run, 10) != j.run || result.Conclusion != "failure" && result.Conclusion != "timed_out" {
		return j, errors.New("job does not match a failed check on the selected revision")
	}
	return j, nil
}
func FailedLog(ctx context.Context, pr, head, check string) (string, error) {
	p, err := Prepare(ctx, pr)
	if err != nil || p.Version != head || p.Source != "github-pr" {
		return "", errors.New("pull request head changed, refresh checks")
	}
	j, err := jobAt(ctx, pr, head, check)
	if err != nil {
		return "", err
	}
	cmd := cliCommand(ctx, "gh", []string{"run", "view", "--repo", j.host + "/" + j.repo, "--job", j.id, "--log-failed"}, ghEnvironment(), nil)
	var logs logTail
	cmd.Stdout = &logs
	if err := cmd.Run(); err != nil || !logs.received {
		return "", errors.New("cannot read failed job steps")
	}
	if current, err := Prepare(ctx, pr); err != nil || current != p {
		return "", errors.New("pull request or account changed during log read")
	}
	return logs.result(), nil
}

// GitHub can return far more than a normal JSON response for a failed job.
// Keep whole recent lines, never a suffix cut from the middle of a secret.
// Track private-key blocks even when their opening line has left the window.
type logTail struct {
	line, recent                         []byte
	received, skipLine, private, omitted bool
}

const logWindow = 128 << 10

func (w *logTail) Write(b []byte) (int, error) {
	n := len(b)
	if n != 0 {
		w.received = true
	}
	for len(b) > 0 {
		line, rest, end := bytes.Cut(b, []byte{'\n'})
		if !w.skipLine {
			if len(w.line)+len(line) > logWindow {
				w.skipLine, w.omitted = true, true
				w.line = nil
			} else {
				w.line = append(w.line, line...)
			}
		}
		if end {
			w.flush(true)
		}
		b = rest
	}
	return n, nil
}
func (w *logTail) flush(newline bool) {
	defer func() { w.line = w.line[:0]; w.skipLine = false }()
	if w.skipLine {
		return
	}
	// Escape sequences can otherwise split the delimiter around a key.
	line := w.line
	if bytes.IndexByte(line, 27) >= 0 {
		line = ansi.ReplaceAll(line, nil)
	}
	if bytes.Contains(line, []byte("PRIVATE KEY-----")) {
		if bytes.Contains(line, []byte("-----BEGIN ")) {
			w.private = true
		}
		if bytes.Contains(line, []byte("-----END ")) {
			w.private = false
		}
		line = []byte("[private key redacted]")
	} else if w.private {
		return
	}
	w.recent = append(w.recent, line...)
	if newline {
		w.recent = append(w.recent, '\n')
	}
	if len(w.recent) > 2*logWindow {
		w.omitted = true
		cut := len(w.recent) - logWindow
		if i := bytes.IndexByte(w.recent[cut:], '\n'); i >= 0 {
			cut += i + 1
		}
		w.recent = append(w.recent[:0], w.recent[cut:]...)
	}
}
func (w *logTail) result() string {
	if len(w.line) > 0 {
		w.flush(false)
	}
	log := boundedLog(w.recent)
	if w.omitted && !strings.HasPrefix(log, "[Earlier output omitted]") {
		return "[Earlier output omitted]\n" + log
	}
	return log
}
