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

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/gateway"
)

const accessUsage = `usage: mimori environment init --name NAME | identity
       mimori access grant --kind mcp|machine --name NAME --provider NAME --project ID --scope read|plan|run --credential FILE --confirm [--peer DEVICE --ttl DURATION --max-runs N --history --include-existing --allow-transfer]
       mimori access list | revoke --id GRANT
       mimori mcp serve --credential FILE`

func accessCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 || args[1] == "--help" {
		_, err := fmt.Fprintln(out, accessUsage)
		return err
	}
	op := args[0] + " " + args[1]
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(out)
	var root, file, id string
	var confirm bool
	var req access.Request
	var ttl time.Duration
	f.StringVar(&root, "state-dir", "", "private state root")
	switch op {
	case "access grant":
		for name, p := range map[string]*string{"name": &req.Name, "peer": &req.Peer, "scope": &req.Scope, "kind": &req.Kind, "project": &req.Project, "provider": &req.Provider, "credential": &file} {
			f.StringVar(p, name, "", name)
		}
		f.BoolVar(&confirm, "confirm", false, "approve this scoped grant")
		f.DurationVar(&ttl, "ttl", 24*time.Hour, "grant lifetime")
		f.IntVar(&req.MaxRuns, "max-runs", 0, "total runs including follow-ups")
		f.BoolVar(&req.History, "history", false, "permit storing public conversation history")
		f.BoolVar(&req.ReadExisting, "include-existing", false, "also permit reading other conversations in the project")
		f.BoolVar(&req.AllowTransfer, "allow-transfer", false, "permit confirmed incoming conversation transfers")
	case "access revoke":
		f.StringVar(&id, "id", "", "grant identity")
	case "environment init":
		f.StringVar(&req.Name, "name", "", "device name")
	case "access list", "environment identity":
	case "mcp serve":
		f.StringVar(&file, "credential", "", "private file holding a local MCP credential")
	default:
		return errors.New(accessUsage)
	}
	if err := f.Parse(args[2:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New(accessUsage)
	}
	root, err := stateDir(root)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	emit := func(v any, err error) error {
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(v)
	}
	switch op {
	case "environment init":
		return emit(access.Init(ctx, root, req.Name))
	case "environment identity":
		return emit(access.Identity(ctx, root))
	case "access grant":
		if !confirm {
			return errors.New("confirm the scope, destination and lifetime with --confirm")
		}
		req.Expires = time.Now().Add(ttl).UnixMilli()
		return emit(access.Issue(ctx, root, req, file))
	case "access list":
		return emit(access.Inspect(ctx, root))
	case "access revoke":
		return emit(access.Revoke(ctx, root, id))
	case "mcp serve":
		c, err := access.ReadFile(file)
		if err != nil {
			return err
		}
		return gateway.New(root).MCP(ctx, c, in, out)
	default:
		return errors.New(accessUsage)
	}
}
