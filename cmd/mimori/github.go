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

const githubUsage = `usage: mimori github prepare [PR_OR_ISSUE_URL] | prepare-push | stack URL URL... | guide PR_URL HEAD
       mimori github publish --confirm [--state-dir DIR --key KEY] < request.json
       mimori github logs PR_URL HEAD CHECK_URL
       mimori github writes [--target URL] | resolve --id ID --reason TEXT (--external URL | --absent) --confirm`

func githubCommand(args []string, input io.Reader, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	emit := func(data any, err error) error {
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(data)
	}
	switch {
	case len(args) == 1 && (args[0] == "--help" || args[0] == "-h"):
		_, err := fmt.Fprintln(out, githubUsage)
		return err
	case (len(args) == 1 || len(args) == 2 && args[1] != "") && args[0] == "prepare":
		target := ""
		if len(args) == 2 {
			target = args[1]
		}
		return emit(integration.Prepare(ctx, target))
	case len(args) == 1 && args[0] == "prepare-push":
		return emit(integration.PreparePush(ctx))
	case len(args) >= 3 && args[0] == "stack":
		return emit(integration.Stack(ctx, args[1:]))
	case len(args) == 3 && args[0] == "guide":
		return emit(integration.PullGuide(ctx, args[1], args[2]))
	case len(args) == 4 && args[0] == "logs":
		log, err := integration.FailedLog(ctx, args[1], args[2], args[3])
		return emit(map[string]string{"log": log}, err)
	case len(args) > 0 && (args[0] == "publish" || args[0] == "writes" || args[0] == "resolve"):
		f := flag.NewFlagSet("github "+args[0], flag.ContinueOnError)
		f.SetOutput(out)
		var dir, key, id, reason, external, target string
		var confirm, absent bool
		f.StringVar(&dir, "state-dir", "", "private receipt directory")
		if args[0] != "writes" {
			f.BoolVar(&confirm, "confirm", false, "confirm this exact operation")
		}
		switch args[0] {
		case "publish":
			f.StringVar(&key, "key", "", "request key")
		case "writes":
			f.StringVar(&target, "target", "", "destination filter")
		case "resolve":
			f.StringVar(&id, "id", "", "write identity")
			f.StringVar(&reason, "reason", "", "observed evidence")
			f.StringVar(&external, "external", "", "confirmed result URL")
			f.BoolVar(&absent, "absent", false, "confirmed that the write did not take effect")
		}
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() > 0 || args[0] != "writes" && !confirm {
			return errors.New(githubUsage)
		}
		root, err := stateDir(dir)
		if err != nil {
			return err
		}
		ledger := integration.Ledger{Root: root, Key: key}
		if args[0] == "writes" {
			return emit(ledger.History(ctx, target))
		}
		if args[0] == "resolve" {
			return emit(ledger.Resolve(ctx, id, external, reason, absent))
		}
		data, err := limitedInput("-", input, 512<<10)
		if err != nil {
			return err
		}
		var q integration.Publication
		if strict(data, &q) != nil || q.Plan.Actor == "" {
			return errors.New("expected one publication with a verified plan")
		}
		link, err := ledger.Publish(ctx, q)
		if err != nil {
			return err
		}
		if err = json.NewEncoder(out).Encode(map[string]string{"url": link}); err != nil {
			return errors.New("GitHub write succeeded. Check the receipt before retrying")
		}
		return nil
	default:
		return errors.New(githubUsage)
	}
}
