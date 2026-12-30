package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/ttak0422/mimori/v2/internal/flow"
)

const watchUsage = `usage: mimori link add|batch|remove|list [--provider NAME --thread ID --source SOURCE --target URL --position N --review-only]
       mimori link batch --provider NAME --thread ID --input FILE|-
       mimori watch start|stop|list|show --id LINK [--revision N] [--interval-ms MS]`

func watchCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 || args[1] == "--help" {
		_, err := fmt.Fprintln(out, watchUsage)
		return err
	}
	f := flag.NewFlagSet(args[0]+" "+args[1], flag.ContinueOnError)
	f.SetOutput(out)
	var dir, id, input string
	f.StringVar(&input, "input", "", "JSON list of links or -")
	var interval, rev int64
	var q flow.LinkSpec
	var manual bool
	f.StringVar(&dir, "state-dir", "", "private state directory")
	f.StringVar(&id, "id", "", "link identity")
	f.StringVar(&q.Provider, "provider", "", "parent provider")
	f.StringVar(&q.Thread, "thread", "", "parent thread ID")
	f.StringVar(&q.Source, "source", "", "github-pr, github-issue, linear, jira, bitbucket")
	f.StringVar(&q.Target, "target", "", "canonical URL")
	f.BoolVar(&q.ReviewOnly, "review-only", false, "keep a review-only link")
	f.IntVar(&q.Position, "position", 0, "stack order")
	f.Int64Var(&interval, "interval-ms", 120000, "poll interval in milliseconds")
	f.Int64Var(&rev, "revision", 0, "observed link or watch revision")
	f.BoolVar(&manual, "manual", false, "leave for a foreground coordinator")
	if err := f.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New(watchUsage)
	}
	op := args[0] + " " + args[1]
	switch op {
	case "link list", "link batch", "link add", "link remove", "watch list", "watch start", "watch stop", "watch show":
	default:
		return errors.New(watchUsage)
	}
	root, err := stateDir(dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	e, err := flow.Open(root, args[1] != "list" && args[1] != "show")
	if err != nil {
		return err
	}
	defer e.Close()
	var result any
	switch op {
	case "link list":
		result, err = e.Links(ctx, q.Provider, q.Thread)
	case "link batch":
		var paths []flow.LinkInput
		if input == "" {
			input = "-"
		}
		b, err := limitedInput(input, in, 256<<10)
		if err != nil {
			return err
		}
		if err = strict(b, &paths); err != nil {
			return err
		}
		records, err := e.AttachBatch(ctx, q.Provider, q.Thread, paths)
		if err != nil {
			return err
		}
		result = records
	case "link add":
		result, err = e.Attach(ctx, q, rev)
	case "link remove":
		err = e.Detach(ctx, id, rev)
		result = map[string]string{"Unlinked": id}
	case "watch start":
		result, err = e.StartWatch(ctx, id, interval)
	case "watch list":
		result, err = e.List(ctx, "watch", flow.Query{})
	case "watch stop":
		result, err = e.StopWatch(ctx, id, rev)
	case "watch show":
		result, err = e.Watch(ctx, id)
	}
	if err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(result); err != nil {
		return err
	}
	if !manual && op == "watch start" {
		_, err = flow.Ensure(ctx, root)
	}
	return err
}
