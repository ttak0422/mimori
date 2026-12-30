package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/ttak0422/mimori/v2/internal/connector"
)

const connectorUsage = `usage: mimori mcp list
       mimori mcp plan --input FILE
       mimori mcp set --input FILE --trust SHA256 --revision N
       mimori mcp remove --server ID [--project ID --instance ID] --trust SHA256 --revision N
       mimori mcp tools --server ID [--project ID --instance ID] --trust SHA256
       mimori mcp call --server ID [--project ID --instance ID] --trust SHA256 --tool NAME --input FILE --key KEY --confirm
       mimori mcp serve --credential FILE`

func connectorCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" {
		_, err := fmt.Fprintln(out, connectorUsage)
		return err
	}
	op := args[0]
	f := flag.NewFlagSet("mcp "+op, flag.ContinueOnError)
	f.SetOutput(out)
	var root, file, trust, tool, key string
	var confirm bool
	var rev int64
	var c connector.Config
	f.StringVar(&root, "state-dir", "", "state root")
	switch op {
	case "list":
	case "set", "plan":
		f.StringVar(&file, "input", "-", "connection description as JSON")
	case "remove", "tools", "call":
		f.StringVar(&c.ID, "server", "", "server ID")
		f.StringVar(&c.Project, "project", "", "project scope")
		f.StringVar(&c.Instance, "instance", "", "provider instance scope")
		if op == "call" {
			f.StringVar(&file, "input", "-", "tool arguments as JSON")
			f.StringVar(&tool, "tool", "", "allowed tool name")
			f.StringVar(&key, "key", "", "idempotency key")
			f.BoolVar(&confirm, "confirm", false, "approve this invocation")
		}
	default:
		return errors.New(connectorUsage)
	}
	if op != "list" && op != "plan" {
		f.StringVar(&trust, "trust", "", "approved settings digest")
	}
	if op == "set" || op == "remove" {
		f.Int64Var(&rev, "revision", -1, "settings revision")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New(connectorUsage)
	}
	root, err := stateDir(root)
	if err != nil {
		return err
	}
	var b []byte
	if file != "" {
		b, err = limitedInput(file, in, 128<<10)
		if err != nil {
			return err
		}
		if op != "call" {
			if err = strict(b, &c); err != nil {
				return err
			}
		}
	}
	ctx := context.Background()
	var result any
	switch op {
	case "list":
		result, err = connector.List(root)
	case "set", "remove":
		result, err = connector.Change(root, c, rev, trust, op == "remove")
	case "plan":
		result, err = connector.Plan(root, c)
	case "call", "tools":
		if len(trust) != 64 || op == "call" && !confirm {
			return errors.New("review and approve the connection and operation first")
		}
		client, e := connector.Open(root, c.Scope, trust)
		if e != nil {
			return e
		}
		if op == "call" {
			result, err = client.CallOnce(ctx, key, tool, b, nil)
		} else {
			result, err = client.Tools(ctx)
		}
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
