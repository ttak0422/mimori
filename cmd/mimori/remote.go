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
	"github.com/ttak0422/mimori/v2/internal/gateway"
)

const remoteUsage = `usage: mimori environment connect --credential FILE (--host SSH_ALIAS | --local-dir ABSOLUTE_ROOT) --confirm
       mimori environment list|show|probe|disconnect [--id LINK --revision N]
       mimori environment threads|read|result --id LINK [--thread THREAD --run RUN]
       mimori environment serve
       mimori remote start --input FILE
       mimori remote list|show|send|answer|cancel|choose|sync [--id TASK --revision N --input FILE]`

func remoteCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 || args[1] == "--help" {
		_, err := fmt.Fprintln(out, remoteUsage)
		return err
	}
	op := args[0] + " " + args[1]
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(out)
	var root, file, credential string
	var manual, confirm bool
	var endpoint gateway.Endpoint
	var q gateway.Request
	var user flow.RemoteControl
	var spec flow.RemoteSpec
	f.StringVar(&root, "state-dir", "", "state root")
	switch op {
	case "environment serve", "environment list", "remote list":
	case "environment connect":
		f.StringVar(&credential, "credential", "", "private grant file")
		f.StringVar(&endpoint.Host, "host", "", "SSH alias with a trusted host key")
		f.StringVar(&endpoint.LocalDirectory, "local-dir", "", "different local state directory")
		f.BoolVar(&confirm, "confirm", false, "confirm this exact connection")
	case "environment show", "environment probe", "environment disconnect", "environment threads", "environment read", "environment result", "remote show":
		f.StringVar(&user.ID, "id", "", "connection or task identity")
		if op == "environment disconnect" {
			f.Int64Var(&user.Rev, "revision", 0, "link revision")
		}
		if op == "environment threads" || op == "environment read" || op == "environment result" {
			f.StringVar(&q.ID, "thread", "", "remote thread")
			f.StringVar(&q.Run, "run", "", "remote run")
			f.IntVar(&q.Offset, "offset", 0, "page offset")
			f.IntVar(&q.Limit, "limit", 0, "page size")
		}
	case "remote start", "remote send", "remote answer", "remote cancel", "remote choose", "remote sync":
		f.StringVar(&file, "input", "", "request JSON file or -")
		f.BoolVar(&manual, "manual", false, "use a separate foreground coordinator")
		if op != "remote start" {
			f.Int64Var(&user.Rev, "revision", 0, "observed remote task revision")
			f.StringVar(&user.ID, "id", "", "task identity")
			f.StringVar(&user.Repository, "repository", "", "selected repository identity")
		}
		if op == "remote choose" {
			f.BoolVar(&confirm, "confirm", false, "confirm repository selection")
		}
	default:
		return errors.New(remoteUsage)
	}
	if err := f.Parse(args[2:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New(remoteUsage)
	}
	root, err := stateDir(root)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if op == "environment serve" {
		return gateway.New(root).ServePeer(ctx, in, out)
	}
	if op == "remote start" && file == "" {
		file = "-"
	}
	if file != "" {
		b, err := limitedInput(file, in, 200<<10)
		if err != nil {
			return err
		}
		if op == "remote start" {
			err = strict(b, &spec)
		} else {
			if user.ID != "" || user.Rev != 0 || user.Repository != "" {
				return errors.New("use one complete request or flags")
			}
			err = strict(b, &user)
		}
		if err != nil {
			return err
		}
	}
	if (op == "environment connect" || op == "remote choose") && !confirm {
		return errors.New("confirm the destination with --confirm")
	}
	readonly := args[1] == "list" || args[1] == "show"
	e, err := flow.Open(root, !readonly)
	if err != nil {
		return err
	}
	defer e.Close()
	var result any
	switch op {
	case "environment connect":
		result, err = e.Connect(ctx, endpoint, credential)
	case "environment list":
		result, err = e.Machines(ctx)
	case "environment show":
		result, err = e.Machine(ctx, user.ID)
	case "environment probe":
		result, err = e.Probe(ctx, user.ID)
	case "environment disconnect":
		result, err = e.Disconnect(ctx, user.ID, user.Rev)
	case "environment threads", "environment read", "environment result":
		q.Operation = args[1]
		if q.Operation == "threads" {
			q.Operation = "list"
		}
		result, err = e.RemoteRead(ctx, user.ID, q)
	case "remote start":
		result, err = e.RemoteStart(ctx, spec)
	case "remote list":
		result, err = e.Remotes(ctx)
	case "remote show":
		result, err = e.Remote(ctx, user.ID)
	default:
		result, err = e.RemoteControl(ctx, args[1], user)
	}
	if err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(result); err != nil {
		return err
	}
	if !manual && args[0] == "remote" && !readonly {
		_, err = flow.Ensure(ctx, root)
	}
	return err
}
