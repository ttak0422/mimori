package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/ttak0422/mimori/v2/internal/integration"
)

const issueUsage = `usage: mimori issue capabilities
       mimori issue search|get --source github-issue|linear|jira --query TEXT|--target URL
       mimori issue prepare --input DRAFT.json
       mimori issue create|comment|transition --input PREVIEW.json --confirm [--visibility AUDIENCE | --transition ID]
       mimori issue writes|resolve [receipt options]`

func issueCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" {
		_, err := fmt.Fprintln(out, issueUsage)
		return err
	}
	op := args[0]
	if op == "writes" || op == "resolve" {
		return githubCommand(args, in, out)
	}
	if op == "capabilities" && len(args) == 1 {
		return json.NewEncoder(out).Encode(integration.IssueCapabilities())
	}
	f := flag.NewFlagSet("issue "+op, flag.ContinueOnError)
	f.SetOutput(out)
	var source, target, query, file, root, key, visibility, transition string
	var limit int
	var confirm bool
	switch op {
	case "get", "search":
		f.StringVar(&source, "source", "", "issue provider")
		f.StringVar(&target, "target", "", "issue URL or key")
		f.StringVar(&query, "query", "", "text query")
		f.IntVar(&limit, "limit", 20, "maximum results")
	case "create", "transition", "comment":
		f.BoolVar(&confirm, "confirm", false, "confirm this reviewed issue operation")
		f.StringVar(&root, "state-dir", "", "private receipt directory")
		f.StringVar(&key, "key", "", "request key")
		f.StringVar(&visibility, "visibility", "", "confirmed comment audience")
		f.StringVar(&transition, "transition", "", "confirmed destination ID")
		fallthrough
	case "prepare":
		f.StringVar(&file, "input", "-", "input JSON or stdin")
	default:
		return errors.New(issueUsage)
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New(issueUsage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	emit := func(data any, err error) error {
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(data)
	}
	if op == "get" || op == "search" {
		return emit(integration.IssueRead(ctx, op, source, target, query, limit))
	}
	if op != "prepare" && !confirm {
		return errors.New("explicit confirmation is required")
	}
	b, err := limitedInput(file, in, 256<<10)
	if err != nil {
		return err
	}
	if op == "prepare" {
		var d integration.IssueDraft
		if err = strict(b, &d); err != nil {
			return err
		}
		return emit(integration.PrepareIssue(ctx, d))
	}
	var p integration.IssuePlan
	if err = strict(b, &p); err != nil {
		return err
	}
	root, err = stateDir(root)
	if err != nil {
		return err
	}
	link, err := (integration.Ledger{Root: root, Key: key}).Issue(ctx, op, p, visibility, transition)
	return emit(map[string]string{"url": link}, err)
}
