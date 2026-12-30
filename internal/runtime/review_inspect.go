package runtime

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Reviewers receive these capabilities only. No shell, user-supplied Git
// arguments, absolute paths, or writes are exposed to the model.
func (r *run) inspect(name string, args map[string]string) (any, error) {
	dir, path := r.s.Cwd, args["path"]
	if !filepath.IsLocal(path) || filepath.Clean(path) != path || len(path) > 4096 {
		return nil, errors.New("expected a relative checkout path")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || directoryID(info) != r.s.cwdID {
		return nil, turn.ErrIdentity
	}
	part := "."
	for _, component := range strings.Split(path, string(filepath.Separator)) {
		part = filepath.Join(part, component)
		st, err := root.Lstat(part)
		if strings.EqualFold(component, ".git") || err == nil && st.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("Git metadata and symbolic links are unavailable to the reviewer")
		}
	}
	switch name {
	case "mimori_list":
		f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		entries, err := f.ReadDir(513)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		names := []string{}
		for _, item := range entries[:min(512, len(entries))] {
			if item.Name() == ".git" || item.Type()&os.ModeSymlink != 0 {
				continue
			}
			if item.IsDir() {
				names = append(names, item.Name()+"/")
			} else {
				names = append(names, item.Name())
			}
		}
		return fields{"entries": names, "truncated": len(entries) > 512}, nil
	case "mimori_read":
		return readReviewFile(root, path, args["line"])
	case "mimori_review_commits":
		return r.reviewCommits(args["taskId"], path)
	case "mimori_diff":
		return r.reviewDiff(path)
	default:
		return nil, errors.New("inspection tool unavailable")
	}
}

func readReviewFile(root *os.Root, path, line string) (any, error) {
	start, err := strconv.Atoi(line)
	if err != nil || start < 1 {
		return nil, errors.New("expected a positive line number")
	}
	info, err := root.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular text file")
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !os.SameFile(info, st) || st.Size() > 8<<20 {
		return nil, errors.New("file changed or exceeds 8 MiB")
	}
	sc := bufio.NewScanner(io.LimitReader(f, 8<<20))
	var out strings.Builder
	for n := 1; sc.Scan(); n++ {
		if !utf8.Valid(sc.Bytes()) || bytes.IndexByte(sc.Bytes(), 0) >= 0 {
			return nil, errors.New("binary file")
		}
		if n < start {
			continue
		}
		if n > start && (n-start >= 400 || out.Len()+len(sc.Bytes()) > maxReviewResult) {
			return fields{"text": out.String(), "nextLine": n}, nil
		}
		fmt.Fprintf(&out, "%d\t%s\n", n, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return fields{"text": out.String()}, nil
}

type boundedOutput struct{ buf bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p)+b.buf.Len() > maxReviewResult {
		return 0, errors.New("output too large")
	}
	return b.buf.Write(p)
}

func (r *run) reviewDiff(path string) (any, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	git := func(args ...string) (string, error) {
		// Disallow helpers and optional index writes. Even status can run
		// filters while comparing working files, so check them first.
		command := []string{"--no-pager", "--no-optional-locks", "--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}
		cmd := exec.CommandContext(ctx, "git", append(command, args...)...)
		cmd.Dir = r.s.Cwd
		cmd.Env = append(env("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
		cmd.WaitDelay = 250 * time.Millisecond
		var out boundedOutput
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return "", err
		}
		return out.buf.String(), nil
	}
	var exit *exec.ExitError
	if _, err := git("config", "--get-regexp", `^filter\..*\.(clean|process)$`); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return nil, errors.New("Git is unavailable or configured to run content filters; inspect individual files")
	}
	out := fields{}
	for _, section := range []string{"status", "staged", "unstaged"} {
		args := []string{"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--no-color", "--relative"}
		if section == "status" {
			args = []string{"status", "--short", "--ignore-submodules=all", "--untracked-files=normal"}
		}
		if section == "staged" {
			args = append(args, "--cached")
		}
		text, err := git(append(args, "--", path)...)
		if err != nil {
			return nil, errors.New("cannot read Git changes or output exceeds 64 KiB; narrow the path or inspect individual files")
		}
		out[section] = text
	}
	return out, nil
}
