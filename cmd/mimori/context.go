package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ttak0422/mimori/v2/internal/integration"
)

const contextUsage = "usage: mimori context {github-pr|github-issue|worktree|linear|jira|bitbucket|track|confluence} [--list | --query TEXT | --target ID_OR_URL] [--vault NAME_OR_PATH] [--limit N] [--summary | --graph]"

func readContext(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(contextUsage)
	}
	if args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, contextUsage)
		return err
	}
	q := integration.Query{Source: args[0]}
	fs := flag.NewFlagSet("mimori context", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&q.Target, "target", "", "item ID, URL or path")
	fs.StringVar(&q.Search, "query", "", "search terms")
	fs.BoolVar(&q.List, "list", false, "list items")
	fs.BoolVar(&q.Summary, "summary", false, "read PR status and checks without discussion")
	fs.BoolVar(&q.Graph, "graph", false, "follow the open PRs connected to this GitHub PR URL")
	fs.IntVar(&q.Limit, "limit", 20, "maximum results (1–50)")
	fs.StringVar(&q.Vault, "vault", os.Getenv("MIMORI_TRACK_VAULT"), "Track registry name or absolute path")
	fs.StringVar(&q.ExpectedVault, "expect-vault", "", "refuse a different vault root")
	if q.Source != "track" {
		q.Vault = ""
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fs.Usage()
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(contextUsage)
	}
	var invalid string
	fs.Visit(func(f *flag.Flag) {
		if f.Value.String() == "" {
			invalid = f.Name
		}
	})
	if invalid != "" {
		return fmt.Errorf("--%s cannot be empty", invalid)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	result, err := integration.Fetch(ctx, q)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
