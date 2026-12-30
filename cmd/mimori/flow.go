package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/ttak0422/mimori/v2/internal/flow"
	"github.com/ttak0422/mimori/v2/internal/journal"
)

const flowUsage = `usage: mimori workflow plan|define|enable|disable|definitions|definition|start|list|show|history|questions|signal|approve|withdraw|pause|resume|cancel|resolve|store|set|unset
       mimori schedule add|update|list|show|pause|resume|run|delete|hook-key
       mimori coordinator status|start|serve|stop|dashboard|events
       mimori webhook serve --listen 127.0.0.1:PORT
Use --state-dir DIR for an isolated state root. Definitions, schedules, starts and
signals accept --input FILE or - for stdin. hook-key reads a secret only from stdin.
Use --manual to leave accepted work for a foreground coordinator. Times are Unix ms.`

func flowCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 || args[1] == "--help" || args[1] == "-h" {
		_, err := fmt.Fprintln(out, flowUsage)
		return err
	}
	group, op := args[0], args[1]
	f := flag.NewFlagSet(group+" "+op, flag.ContinueOnError)
	f.SetOutput(out)
	var c flow.Control
	var q flow.Query
	var dir, input, trust, version, listen string
	var rev int64
	var manual, keep bool
	f.StringVar(&dir, "state-dir", "", "private state directory")
	f.StringVar(&input, "input", "", "JSON input file or - for stdin")
	f.StringVar(&trust, "trust", "", "reviewed workflow plan digest")
	f.StringVar(&listen, "listen", "", "loopback receiver address")
	f.StringVar(&version, "version", "", "pinned workflow version")
	f.Int64Var(&rev, "revision", 0, "required revision for changing a schedule")
	f.Int64Var(&q.After, "after", 0, "event cursor")
	f.StringVar(&q.Before, "before", "", "last ID (or store key) from the preceding page")
	f.StringVar(&q.Kind, "kind", "", "approval, child, or agent question")
	f.StringVar(&q.Prefix, "prefix", "", "shared value key prefix")
	f.StringVar(&c.Expected, "expected", "", "exact question ticket")
	f.StringVar(&c.Definition, "definition", "", "scope an address to a workflow name")
	f.IntVar(&q.Limit, "limit", 100, "page size")
	f.BoolVar(&manual, "manual", false, "commit only, skip coordinator activation")
	f.BoolVar(&keep, "keep", false, "keep a foreground coordinator listening while idle")
	for k, p := range map[string]*string{"id": &c.ID, "step": &c.Step, "key": &c.Key, "address": &c.Address, "choice": &c.Choice, "reason": &c.Reason, "external-id": &c.ExternalID, "name": &q.Name, "tag": &q.Tag, "subject": &q.Subject, "status": &q.Status, "query": &q.Search, "question": &q.Question, "value-key": &q.Key} {
		f.StringVar(p, k, "", k)
	}
	if err := f.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New(flowUsage)
	}
	root, err := stateDir(dir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	emit := func(data any, err error) error {
		if err != nil {
			if errors.Is(err, journal.Missing) {
				return errors.New("no such record")
			}
			return err
		}
		return json.NewEncoder(out).Encode(data)
	}
	read := func(dst any) error {
		if input == "" {
			input = "-"
		}
		b, err := limitedInput(input, in, 1024<<10)
		if err != nil {
			return err
		}
		return strict(b, dst)
	}
	if group == "coordinator" {
		switch op {
		case "status", "stop":
			return emit(flow.Service(root, op))
		case "start":
			return emit(flow.Ensure(ctx, root))
		case "events", "dashboard", "serve":
		default:
			return errors.New(flowUsage)
		}
	}
	if group == "workflow" && op == "plan" {
		var d flow.Definition
		if err = read(&d); err != nil {
			return err
		}
		digest, err := flow.Plan(d)
		return emit(map[string]any{"Trust": digest, "Definition": d}, err)
	}
	var control, write, wake bool
	var def flow.Definition
	var req flow.Start
	var sched flow.ScheduleSpec
	switch group {
	case "workflow":
		switch op {
		case "show", "list", "definition", "definitions", "history", "questions", "store":
		case "enable", "disable":
			write = true
		case "define":
			write = true
			err = read(&def)
		case "start":
			write, wake = true, true
			if input != "" {
				if q.Name != "" || c.Key != "" || version != "" {
					return errors.New("use JSON input or start options")
				}
				err = read(&req)
			} else {
				req = flow.Start{Definition: q.Name, Version: version, Key: c.Key, Subject: q.Subject}
			}
		case "approve", "withdraw", "cancel", "resume", "pause", "signal", "resolve", "set", "unset":
			write, wake, control = true, true, true
		default:
			return errors.New(flowUsage)
		}
	case "schedule":
		switch op {
		case "list", "show":
		case "add", "update":
			write, wake = true, true
			if (op == "update") != (rev > 0) {
				return errors.New("update requires the displayed revision. add requires no revision")
			}
			err = read(&sched)
		case "run", "pause", "resume", "delete":
			write, wake, control = true, true, true
		case "hook-key":
			if input != "" || rev <= 0 || c.ID == "" {
				return errors.New("use --id and --revision, with key on stdin")
			}
			write = true
		default:
			return errors.New(flowUsage)
		}
	case "coordinator":
		write = op == "serve"
	case "webhook":
		if op != "serve" || listen == "" {
			return errors.New(flowUsage)
		}
		write = true
	default:
		return errors.New(flowUsage)
	}
	if err != nil {
		return err
	}
	if control && input != "" {
		if c.ID != "" || c.Step != "" || c.Key != "" || c.Address != "" || c.Reason != "" || c.Expected != "" || c.Definition != "" || c.Choice != "" || c.ExternalID != "" {
			return errors.New("supply either control flags or a JSON control")
		}
		if err = read(&c); err != nil {
			return err
		}
	}
	q.ID, q.Step = c.ID, c.Step
	e, err := flow.Open(root, write)
	if err != nil {
		return err
	}
	defer e.Close()
	var data any
	switch group {
	case "coordinator":
		switch op {
		case "serve":
			return e.Serve(ctx, keep)
		case "dashboard":
			return emit(e.Dashboard(ctx))
		case "events":
			return emit(e.History(ctx, q))
		}
	case "webhook":
		return e.Listen(ctx, listen)
	case "workflow":
		switch op {
		case "define":
			err = e.Define(ctx, def, trust)
			data = map[string]string{"Name": def.Name, "Version": def.Version}
		case "enable", "disable":
			err = e.SetEnabled(ctx, q.Name, op == "enable")
			data = map[string]string{"Action": op, "Name": q.Name}
		case "definition":
			return emit(e.Definition(ctx, q.Name, version))
		case "definitions":
			return emit(e.List(ctx, "definition", q))
		case "list":
			return emit(e.List(ctx, "run", q))
		case "show":
			return emit(e.Run(ctx, c.ID))
		case "questions":
			return emit(e.Questions(ctx, q))
		case "store":
			return emit(e.Values(ctx, q))
		case "start":
			data, err = e.Start(ctx, req)
		case "history":
			q.Name = "run"
			return emit(e.History(ctx, q))
		case "signal":
			var id string
			id, err = e.Signal(ctx, c)
			data = map[string]string{"Delivery": id}
		default:
			data, err = e.Control(ctx, op, c)
		}
	case "schedule":
		switch op {
		case "list":
			return emit(e.List(ctx, "schedule", q))
		case "show":
			return emit(e.Schedule(ctx, c.ID))
		case "add", "update":
			data, err = e.PutSchedule(ctx, sched, rev)
		case "hook-key":
			raw, err := limitedInput("-", in, 1025)
			if err != nil {
				return err
			}
			defer clear(raw)
			return emit(e.SetHook(ctx, c.ID, bytes.TrimSuffix(raw, []byte("\n")), rev))
		default:
			data, err = e.ManageSchedule(ctx, op, c, rev)
		}
	}
	if err != nil {
		return err
	}
	if err = emit(data, nil); err != nil {
		return err
	}
	if wake && !manual {
		if _, err = flow.Ensure(ctx, root); err != nil {
			return fmt.Errorf("saved, but coordinator is unavailable: %w", err)
		}
	}
	return nil
}
func flowGroup(s string) bool {
	return slices.Contains(strings.Fields("workflow schedule coordinator webhook"), s)
}
