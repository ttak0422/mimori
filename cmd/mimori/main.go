// Command mimori records explicit work progress independently of running threads.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ttak0422/mimori/v2/internal/resource"
	"github.com/ttak0422/mimori/v2/internal/work"
)

const usage = "usage: mimori work {start|list|add|done|report|block|resume|complete|link|attach|detach|history} [flags]\n       mimori context <source> [flags]\n       " + githubUsage

func main() {
	syscall.Umask(0077)
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mimori:", err)
		os.Exit(1)
	}
}

// Match stdpath("state") for the editor's default setup. An explicit
// directory is independent of the launching shell's editor and home.
func stateDir(dir string) (string, error) {
	if dir == "" {
		dir = os.Getenv("MIMORI_STATE_DIR")
	}
	if dir == "" {
		base := os.Getenv("XDG_STATE_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			base = filepath.Join(home, ".local", "state")
		}
		app := os.Getenv("NVIM_APPNAME")
		if app == "" {
			app = "nvim"
		}
		app = strings.TrimRight(app, "/")
		if app == "." || !fs.ValidPath(app) {
			return "", errors.New("NVIM_APPNAME must be a name or relative path without '..'")
		}
		dir = filepath.Join(base, app, "mimori-v2")
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("expected an absolute state directory")
	}
	return dir, nil
}

func run(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "github" {
		return githubCommand(args[1:], os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "context" {
		return readContext(args[1:], out)
	}
	help := func(arg string) bool { return arg == "--help" || arg == "-h" }
	if (len(args) == 1 && help(args[0])) || (len(args) == 2 && args[0] == "work" && help(args[1])) {
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	if len(args) < 2 || args[0] != "work" {
		return errors.New(usage)
	}
	c := work.Change{Action: args[1]}
	f := flag.NewFlagSet("mimori work "+c.Action, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	// Empty values from shell expansion must not silently change the target
	// or turn off idempotency on a retry.
	bind := func(dst *string, name, usage string) {
		f.Func(name, usage, func(value string) error {
			if value == "" || *dst != "" {
				return errors.New("expected a single non-empty value")
			}
			*dst = value
			return nil
		})
	}
	var dir, token string
	bind(&dir, "state-dir", "absolute private state directory")
	write := c.Action != "list" && c.Action != "history"
	if write {
		bind(&token, "token", "unique retry key for this change")
	}
	if c.Action != "list" && c.Action != "start" {
		bind(&c.ID, "id", "work ID")
	}
	if c.Action == "list" || c.Action == "start" {
		bind(&c.Project, "project", "project name")
	}
	switch c.Action {
	case "start", "add", "report", "block":
		bind(&c.Text, "text", "title, progress or reason")
	case "done":
		bind(&c.Task, "task", "task ID")
	case "link":
		bind(&c.Provider, "provider", "provider")
		bind(&c.Session, "session", "session ID")
	case "attach", "detach":
		c.Reference = &resource.Reference{}
		bind(&c.Reference.Source, "source", "context source")
		bind(&c.Reference.Target, "target", "canonical URL, Track note ID or worktree root")
		bind(&c.Reference.Vault, "vault", "absolute vault directory for a Track reference")
		if c.Action == "attach" {
			bind(&c.Reference.Title, "title", "optional display title")
		}
	case "list", "history", "resume", "complete":
	default:
		return errors.New(usage)
	}
	if err := f.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			f.SetOutput(out)
			f.Usage()
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	root, err := stateDir(dir)
	if err != nil {
		return err
	}
	ctx := context.Background()
	var result any
	switch c.Action {
	case "list":
		result, err = work.List(ctx, root, c.Project, -1)
	case "history":
		result, err = work.History(ctx, root, c.ID)
	default:
		result, err = work.Apply(ctx, root, c, token)
	}
	if errors.Is(err, work.ErrNotFound) {
		return fmt.Errorf("%w in %s", err, root)
	}
	if err != nil {
		return err
	}
	err = json.NewEncoder(out).Encode(result)
	if err != nil && write {
		return fmt.Errorf("work saved but output failed, check 'mimori work list' before retrying: %w", err)
	}
	return err
}
