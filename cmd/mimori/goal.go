package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

const goalUsage = `usage: mimori goal set|status|pause|resume|resume-limit|clear --provider NAME --id THREAD
       set reads a condition from --input FILE or stdin. Use --max-turns N --max-tokens N --expires UNIX_MS to limit continued work.`

func goalCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" {
		_, err := fmt.Fprintln(out, goalUsage)
		return err
	}
	op := args[0]
	q := rt.Request{Op: "thread", Protocol: rt.ProtocolVersion, Options: rt.Options{Action: "goal-" + op}}
	f := flag.NewFlagSet("goal "+op, flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&q.Dir, "state-dir", "", "private state root")
	f.StringVar(&q.Provider, "provider", "", "provider profile")
	f.StringVar(&q.ID, "id", "", "conversation ID")
	var input string
	switch op {
	case "status":
	case "set":
		f.StringVar(&input, "input", "-", "goal condition or stdin")
	case "pause", "resume", "resume-limit", "clear":
		f.StringVar(&q.Expected, "goal", "", "observed goal identity")
		f.Int64Var(&q.GoalRevision, "revision", 0, "observed goal revision")
	default:
		return errors.New(goalUsage)
	}
	if op == "set" || op == "resume" || op == "resume-limit" {
		f.IntVar(&q.MaxTurns, "max-turns", 0, "total attempt limit")
		f.Int64Var(&q.MaxTokens, "max-tokens", 0, "total token limit")
		f.Int64Var(&q.Expires, "expires", 0, "end time in Unix milliseconds")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 || q.Provider == "" || q.ID == "" {
		return errors.New(goalUsage)
	}
	var err error
	q.Dir, err = stateDir(q.Dir)
	if err != nil {
		return err
	}
	if op == "set" {
		b, err := limitedInput(input, in, 8192)
		if err != nil {
			return err
		}
		q.Prompt = strings.TrimSpace(string(b))
	}
	call := func(q rt.Request) (rt.Response, error) {
		v, err := rt.Call(q)
		if err != nil {
			return v, err
		}
		if v.Error != "" {
			return v, errors.New(v.Error)
		}
		if v.Protocol != rt.ProtocolVersion {
			return v, errors.New("incompatible goal service")
		}
		return v, nil
	}
	if op != "status" && op != "set" && q.Expected == "" && q.GoalRevision == 0 {
		req := q
		req.Action = "goal-status"
		prev, err := call(req)
		if err != nil {
			return err
		}
		if prev.Goal == nil {
			return errors.New("no goal for this conversation")
		}
		q.Expected, q.GoalRevision = prev.Goal.ID, prev.Goal.Revision
	}
	v, err := call(q)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(v.Goal)
}
