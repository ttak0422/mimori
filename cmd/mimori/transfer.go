package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/flow"
)

const transferUsage = `usage: mimori transfer inspect --provider NAME --thread ID --machine ID [--repository ID --summary-file FILE]
       mimori transfer start (same selection) --proof SHA256 --confirm
       mimori transfer list|show [--id TRANSFER]
       mimori transfer resume|abort --id TRANSFER --revision N [--summary-file FILE]`

func transferCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" {
		_, err := fmt.Fprintln(out, transferUsage)
		return err
	}
	op := args[0]
	f := flag.NewFlagSet("transfer "+op, flag.ContinueOnError)
	f.SetOutput(out)
	var root, file, proof, id string
	var confirm bool
	var rev int64
	var q flow.TransferSpec
	f.StringVar(&root, "state-dir", "", "state root")
	switch op {
	case "inspect", "start":
		f.StringVar(&q.Provider, "provider", "", "source provider")
		f.StringVar(&q.Thread, "thread", "", "root conversation")
		f.StringVar(&q.Repository, "repository", "", "destination repository identity")
		f.StringVar(&q.Machine, "machine", "", "approved link")
		if op == "start" {
			f.StringVar(&proof, "proof", "", "approved transfer plan")
			f.BoolVar(&confirm, "confirm", false, "transfer the approved conversation")
		}
	case "list":
	case "show", "resume", "abort":
		f.StringVar(&id, "id", "", "transfer identity")
		if op != "show" {
			f.Int64Var(&rev, "revision", 0, "observed revision")
		}
	default:
		return errors.New(transferUsage)
	}
	if op == "inspect" || op == "start" || op == "resume" {
		f.StringVar(&file, "summary-file", "", "send only this UTF-8 handoff text instead of turns (- for stdin)")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New(transferUsage)
	}
	if file != "" {
		b, err := limitedInput(file, in, 16384)
		if err != nil {
			return err
		}
		if len(b) == 0 || !utf8.Valid(b) {
			return errors.New("expected a nonempty UTF-8 summary")
		}
		q.Summary = string(b)
	}
	root, err := stateDir(root)
	if err != nil {
		return err
	}
	e, err := flow.Open(root, op != "show" && op != "list")
	if err != nil {
		return err
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var data any
	switch op {
	case "inspect":
		data, err = e.InspectTransfer(ctx, q)
	case "start":
		data, err = e.StartTransfer(ctx, q, proof, confirm)
	case "list":
		data, err = e.Transfers(ctx)
	case "show":
		data, err = e.Transfer(ctx, id)
	default:
		data, err = e.ResumeTransfer(ctx, id, rev, op == "abort", q.Summary)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(data)
}
