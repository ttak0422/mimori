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
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ttak0422/mimori/v2/internal/application"
	"github.com/ttak0422/mimori/v2/internal/artifact"
	"github.com/ttak0422/mimori/v2/internal/resource"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/work"
)

const usage = "usage: mimori project <action> [flags]\n       mimori workspace <action> [flags]\n       mimori thread <action> [flags]\n       mimori work {start|list|add|expect|verify|done|report|block|resume|complete|link|attach|detach|history} [flags]\n       mimori context <source> [flags]\n       " + githubUsage + "\n" + flowUsage + "\n" + watchUsage + "\n" + issueUsage + "\n" + goalUsage + "\n" + accessUsage + "\n" + remoteUsage + "\n" + transferUsage + "\n" + connectorUsage

func main() {
	syscall.Umask(0077)
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mimori:", err)
		var e exitError
		if errors.As(err, &e) {
			os.Exit(e.code)
		}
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

func previewHTML(in io.Reader, out io.Writer) error {
	source, err := limitedInput("-", in, 96<<10)
	if err != nil {
		return err
	}
	doc, err := artifact.Prepare("Inline HTML", string(source))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	preview, err := artifact.Snapshot(ctx, doc)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(preview)
}

func run(args []string, out io.Writer) error {
	if len(args) == 3 && args[0] == "serve" {
		return rt.ServeWith(args[1], args[2], application.Operations())
	}
	if len(args) == 3 && args[0] == "serve-history" {
		return rt.ServeForHistory(args[1], args[2], application.Operations())
	}
	if len(args) > 0 && args[0] == "preview-html" {
		if len(args) != 1 {
			return errors.New("preview-html accepts only HTML on stdin")
		}
		return previewHTML(os.Stdin, out)
	}
	if len(args) > 0 && (args[0] == "link" || args[0] == "watch") {
		return watchCommand(args, os.Stdin, out)
	}
	if len(args) > 0 && flowGroup(args[0]) {
		return flowCommand(args, os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "workspace" {
		return workspaceCommand(args[1:], os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "project" {
		return projectCommand(args[1:], os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "thread" {
		return threadCommand(args[1:], os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "transfer" {
		return transferCommand(args[1:], os.Stdin, out)
	}
	if len(args) > 0 && (args[0] == "remote" || args[0] == "environment" && len(args) > 1 && args[1] != "init" && args[1] != "identity") {
		return remoteCommand(args, os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "mcp" && (len(args) == 1 || args[1] != "serve") {
		return connectorCommand(args[1:], os.Stdin, out)
	}
	if len(args) > 0 && (args[0] == "access" || args[0] == "environment" || args[0] == "mcp") {
		return accessCommand(args, os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "goal" {
		return goalCommand(args[1:], os.Stdin, out)
	}
	if len(args) > 0 && args[0] == "issue" {
		return issueCommand(args[1:], os.Stdin, out)
	}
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
	var board bool
	bind(&dir, "state-dir", "absolute private state directory")
	if c.Action == "list" {
		f.BoolVar(&board, "board", false, "links, blockers and verification counts for unfinished work")
		bind(&c.Provider, "provider", "filter unfinished work by provider and session")
		bind(&c.Session, "session", "session ID for the provider filter")
	}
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
	if c.Action == "expect" || c.Action == "verify" || c.Action == "done" {
		bind(&c.IfSeq, "if-seq", "require this latest Work activity sequence")
	}
	switch c.Action {
	case "start", "add", "report", "block":
		bind(&c.Text, "text", "title, progress or reason")
	case "done":
		bind(&c.Task, "task", "task ID")
	case "expect":
		c.Goal = &work.Goal{}
		bind(&c.Task, "task", "existing task ID (omit to add a task)")
		bind(&c.Goal.Expect, "text", "observable acceptance condition")
		bind(&c.Goal.Before, "before", "measured baseline")
		bind(&c.Goal.Unit, "unit", "measurement unit, e.g. ms")
		bind(&c.Goal.AtMost, "at-most", "inclusive maximum for a measurement")
		bind(&c.Goal.AtLeast, "at-least", "inclusive minimum for a measurement")
	case "verify":
		c.Observation = &work.Observation{}
		bind(&c.Task, "task", "task ID with an acceptance condition")
		bind(&c.Observation.By, "by", "source of evidence, e.g. a tester or CI run")
		bind(&c.Observation.Text, "text", "evidence, reproduction steps or reason a check was skipped")
		bind(&c.Observation.Result, "result", "pass, fail or unchecked (measurements use --after)")
		bind(&c.Observation.After, "after", "new measurement in the baseline unit")
	case "link":
		bind(&c.Provider, "provider", "provider")
		bind(&c.Session, "session", "session ID")
	case "attach", "detach":
		c.Reference = &resource.Reference{}
		bind(&c.Reference.Source, "source", "context source")
		bind(&c.Reference.Target, "target", "canonical URL, Track note ID, worktree root or delegation provider/parent-thread/task")
		bind(&c.Reference.Vault, "vault", "absolute vault directory for a Track reference")
		if c.Action == "attach" {
			bind(&c.Reference.Title, "title", "optional display title")
		}
	case "history":
		bind(&c.Task, "task", "only this task's conditions and observations")
	case "list", "resume", "complete":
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
		if c.Provider != "" || c.Session != "" {
			if board || c.Project != "" {
				return errors.New("use --provider and --session without --board or --project")
			}
			result, err = work.Linked(ctx, root, work.Session{Provider: c.Provider, ID: c.Session})
		} else if board {
			result, err = work.Board(ctx, root, c.Project)
		} else {
			result, err = work.List(ctx, root, c.Project, -1)
		}
	case "history":
		if c.Task != "" {
			result, err = work.VerificationHistory(ctx, root, c.ID, c.Task)
		} else {
			result, err = work.History(ctx, root, c.ID)
		}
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
