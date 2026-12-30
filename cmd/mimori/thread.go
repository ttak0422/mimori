package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/artifact"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

const threadActions = `  capabilities  list  search  summary  status  lookup  children  task  questions
  read  history  activities  result  read-result  wait  stop  force-stop  stop-tree
  launch  batch  send  retry  queue  steer  answer  secret  allow  deny  resume-provider
  queue-list  queue-get  queue-edit  queue-move  unqueue  steer-queued  resume-queue
  prepare  attachment-list  discard  send-attachments  btw  branch  import  configure  organize
  rename  regenerate-title  titles  pin  archive  compact  rewind  move  checkpoint  snapshot-list  diff  restore
  artifact  discard-artifact
  background-start  background-read  background-list  background-update  background-stop  delete  purge  cancel-output`

const threadUsage = `usage: mimori thread ACTION [--state-dir DIR] [--provider codex|claude-code] [--input -|FILE]
` + threadActions + `
Use --id THREAD, --run RUN, --decision ITEM, --prompt TEXT or --stdin.
batch takes an array of launch requests, each with a distinct Token.
Output is JSON. wait exits 2 on timeout, 3 on input, 4 on unsuccessful completion.
Use ACTION --help for flags. Times are Unix milliseconds.`

type exitError struct {
	code    int
	message string
}

func (e exitError) Error() string { return e.message }

func limitedInput(name string, in io.Reader, n int64) ([]byte, error) {
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("expected a regular file")
		}
		in = f
	}
	b, err := io.ReadAll(io.LimitReader(in, n+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > n {
		return nil, fmt.Errorf("input exceeds %d bytes", n)
	}
	return b, nil
}

func strict(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("expected JSON data")
	}
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("expected exactly one JSON value")
	}
	return nil
}

func threadCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, threadUsage)
		return err
	}
	action := args[0]
	if !slices.Contains(strings.Fields(threadActions), action) {
		return errors.New(threadUsage)
	}
	f := flag.NewFlagSet("mimori thread "+action, flag.ContinueOnError)
	f.SetOutput(out)
	var q rt.Request
	var dir, provider, input, schema, file, answers string
	var stdin, scratch, human, jsonOut, show bool
	f.BoolVar(&show, "show", false, "open one selected figure with the private viewer")
	f.BoolVar(&human, "human", false, "format the response for reading")
	f.BoolVar(&jsonOut, "json", false, "emit JSON (default)")
	f.StringVar(&dir, "state-dir", "", "private state root")
	f.StringVar(&provider, "provider", "", "owning profile")
	f.StringVar(&input, "input", "", "JSON request file or -")
	f.StringVar(&schema, "schema", "", "JSON Schema file or -")
	f.StringVar(&answers, "answers", "", "answers by question ID as a JSON file or -")
	f.StringVar(&file, "file", "", "attachment file or - (prepare)")
	f.BoolVar(&scratch, "scratch", false, "launch in a private scratch directory")
	f.BoolVar(&stdin, "stdin", false, "read the message from stdin")
	for label, p := range map[string]*string{
		"instance": &q.Instance, "isolation": &q.Isolation, "workspace": &q.Workspace, "branch": &q.Branch, "trust": &q.Trust, "id": &q.ID, "run": &q.Run, "decision": &q.Decision, "token": &q.Token, "target": &q.Target, "project": &q.Project, "group": &q.Group, "query": &q.Query, "source": &q.Source,
		"expected": &q.Expected, "mode": &q.Mode, "field": &q.Field, "role": &q.Role, "base": &q.Base, "route": &q.Route, "cwd": &q.Cwd, "prompt": &q.Prompt, "reason": &q.Reason,
	} {
		f.StringVar(p, label, "", label)
	}
	for label, p := range map[string]**string{"model": &q.Model, "effort": &q.Effort, "title": &q.Title, "previous-title": &q.PreviousTitle, "before": &q.Before} {
		f.Func(label, label, func(s string) error { *p = &s; return nil })
	}
	for label, p := range map[string]**bool{"plan": &q.Plan, "reviews": &q.Reviews, "value": &q.Value} {
		f.Func(label, "true or false", func(s string) error { v, err := strconv.ParseBool(s); *p = &v; return err })
	}
	for label, p := range map[string]*bool{"all": &q.All, "remote": &q.Remote, "settled": &q.Settled, "until-output": &q.UntilOutput, "reverse": &q.Reverse, "history": &q.History, "first-notify": &q.FirstNotify, "new-session": &q.NewSession, "track-changes": &q.TrackChanges} {
		f.BoolVar(p, label, false, label)
	}
	f.Func("thread-ref", "thread ID or thread/run, reference only", func(s string) error {
		id, run, _ := strings.Cut(s, "/")
		q.References = append(q.References, rt.Reference{Kind: "thread", Thread: id, Run: run})
		return nil
	})
	f.Func("model-ref", "instance/model, reference only", func(s string) error {
		id, model, _ := strings.Cut(s, "/")
		q.References = append(q.References, rt.Reference{Kind: "model", Instance: id, Model: model})
		return nil
	})
	f.Func("attachment", "prepared file ID (repeatable)", func(s string) error { q.Attachments = append(q.Attachments, s); return nil })
	f.Int64Var(&q.ResumeUntil, "resume-until", 0, "allow resuming a provably unsent message until this deadline")
	f.Int64Var(&q.After, "after", 0, "an index revision")
	f.Int64Var(&q.Expires, "expires", 0, "retention deadline in milliseconds")
	f.Int64Var(&q.Until, "until", 0, "snooze until this time in milliseconds")
	f.IntVar(&q.Limit, "limit", 0, "page or excerpt size")
	f.IntVar(&q.Offset, "offset", 0, "page start")
	f.IntVar(&q.Timeout, "timeout-ms", 0, "wait timeout in milliseconds, maximum 45000")
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	if show && (action != "artifact" || q.Decision == "" || q.ID == "" || q.Run == "") {
		return errors.New("use artifact --id THREAD --run RUN --decision FIGURE --show")
	}
	if action == "batch" && input == "" {
		input = "-"
	}
	if input != "" {
		mixed := false
		f.Visit(func(a *flag.Flag) {
			switch a.Name {
			case "input", "state-dir", "provider", "human", "json":
			default:
				mixed = true
			}
		})
		if mixed {
			return errors.New("use either JSON input or action flags")
		}
	}
	if human && jsonOut {
		return errors.New("use --human or --json")
	}
	dir, err := stateDir(dir)
	if err != nil {
		return err
	}
	prepare := func(r *rt.Request) error {
		if r.Dir != "" || r.Op != "" || r.Protocol != 0 || r.Action != "" && r.Action != action && !(action == "batch" && r.Action == "launch") || r.Origin != "" || r.Cause != "" || r.Scope != nil || r.ExternalGrant != "" || r.Move != nil || r.ExpectedEpoch != nil {
			return errors.New("request cannot override transport, operation or sender")
		}
		if provider != "" && r.Provider != "" && r.Provider != provider {
			return errors.New("provider mismatch")
		}
		if r.Provider == "" {
			r.Provider = provider
		}
		if r.Provider == "" {
			r.Provider = "codex"
		}
		r.Dir, r.Protocol, r.Op, r.Action = dir, rt.ProtocolVersion, "thread", action
		if action == "batch" {
			r.Action = "launch"
		}
		if r.Action == "launch" && r.Cwd == "" && r.Project == "" && !scratch || r.Action == "capabilities" && r.Cwd == "" {
			cwd, e := os.Getwd()
			if e != nil {
				return e
			}
			r.Cwd = cwd
		}
		if r.Cwd != "" && !filepath.IsAbs(r.Cwd) {
			return errors.New("use an absolute --cwd")
		}
		if b, e := json.Marshal(r); e != nil || len(b) > 500<<10 {
			return errors.New("request exceeds the transport limit or contains invalid JSON")
		}
		return nil
	}
	if input != "" {
		data, e := limitedInput(input, in, 4<<20)
		if e != nil {
			return e
		}
		if action == "batch" {
			var rows []rt.Request
			if e = strict(data, &rows); e != nil {
				return e
			}
			if len(rows) < 1 || len(rows) > 64 {
				return errors.New("expected 1–64 launch requests")
			}
			seen := map[string]bool{}
			for _, v := range rows {
				if v.Token == "" || seen[v.Token] {
					return errors.New("a unique token is required for each batch item")
				}
				seen[v.Token] = true
			}
			results := make([]rt.Response, len(rows))
			failed := false
			for i := range rows {
				if e = prepare(&rows[i]); e == nil {
					results[i], e = rt.Call(rows[i])
				}
				if e != nil {
					results[i].Error = e.Error()
				}
				failed = failed || results[i].Error != ""
			}
			if human {
				for i, v := range results {
					fmt.Fprintf(out, "[%d] ", i)
					if e = displayThread(out, v); e != nil {
						return e
					}
				}
			} else if e = json.NewEncoder(out).Encode(results); e != nil {
				return e
			}
			if failed {
				return exitError{1, "one or more items failed, inspect each result before retrying"}
			}
			return nil
		}
		if err = strict(data, &q); err != nil {
			return err
		}
		if action == "queue-move" && q.Before == nil {
			// In JSON null explicitly selects the tail. Absence is an error.
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(data, &fields); err != nil {
				return err
			}
			for k, v := range fields {
				if strings.EqualFold(k, "before") && string(v) == "null" {
					q.Before = new("")
				}
			}
		}
	}
	if scratch && (action != "launch" || q.Cwd != "" || q.Project != "" || q.Isolation == "worktree" || q.Workspace != "") {
		return errors.New("scratch requires launch without a project, cwd or worktree")
	}
	stdinUses := 0
	for _, item := range []string{schema, file, answers} {
		if item == "-" {
			stdinUses++
		}
	}
	if stdin {
		stdinUses++
	}
	if stdinUses > 1 || stdin && q.Prompt != "" {
		return errors.New("ambiguous input")
	}
	if stdin {
		p, e := limitedInput("-", in, 65536)
		if e != nil {
			return e
		}
		if action == "secret" {
			q.Upload = base64.StdEncoding.EncodeToString(p)
			clear(p)
		} else {
			q.Prompt = string(p)
		}
	}
	if file != "" {
		if action != "prepare" && action != "secret" {
			return errors.New("use prepare to upload a file")
		}
		b, e := limitedInput(file, in, 48<<10)
		if e != nil {
			return e
		}
		if q.Field == "" && file != "-" {
			q.Field = filepath.Base(file)
		}
		q.Upload = base64.StdEncoding.EncodeToString(b)
	}
	if schema != "" {
		data, e := limitedInput(schema, in, 64<<10)
		if e != nil {
			return e
		}
		q.Schema = data
	}
	if answers != "" {
		data, e := limitedInput(answers, in, 64<<10)
		if e != nil {
			return e
		}
		if e = strict(data, &q.Answers); e != nil {
			return e
		}
	}
	if err = prepare(&q); err != nil {
		return err
	}
	if action == "secret" && (!stdin && file == "" || q.Prompt != "" || input != "") {
		return errors.New("provide a secret using --stdin or --file only")
	}
	if q.Provider == "all" {
		if !slices.Contains([]string{"list", "summary", "search", "capabilities"}, action) {
			return errors.New("select a provider for this operation")
		}
		all := map[string]rt.Response{}
		for _, p := range []string{"codex", "claude-code", "claude", "bedrock"} {
			q.Provider = p
			res, e := rt.Call(q)
			if e != nil {
				res.Error = e.Error()
			}
			all[p] = res
		}
		if human {
			for _, p := range []string{"codex", "claude-code", "claude", "bedrock"} {
				fmt.Fprintln(out, p)
				if err := displayThread(out, all[p]); err != nil {
					return err
				}
			}
			return nil
		}
		return json.NewEncoder(out).Encode(all)
	}
	res, err := rt.Call(q)
	if err != nil {
		return err
	}
	if show {
		if res.Error != "" {
			return errors.New(res.Error)
		}
		if len(res.Figures) != 1 || res.Figures[0].ID != q.Decision || res.Figures[0].Run != q.Run || res.Figures[0].Document == nil {
			return errors.New("figure is unavailable")
		}
		return artifact.Show(context.Background(), *res.Figures[0].Document)
	}
	if human {
		err = displayThread(out, res)
	} else {
		err = json.NewEncoder(out).Encode(res)
	}
	if err != nil {
		return err
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	if action == "wait" {
		if res.Timeout {
			return exitError{2, "timed out, run continues"}
		}
		if res.Reason == "input" || res.Reason == "needs_input" {
			return exitError{3, "input required"}
		}
		if res.Status == turn.Failed || res.Status == turn.Interrupted || res.Status == turn.Disconnected {
			return exitError{4, string(res.Status)}
		}
	}
	return nil
}

func displayThread(out io.Writer, v rt.Response) error {
	var b strings.Builder
	if v.Error != "" {
		fmt.Fprintln(&b, "error", v.Error)
	}
	if c := v.Capabilities; c != nil {
		fmt.Fprintln(&b, c.Provider, c.Environment, c.Unavailable)
		fmt.Fprintln(&b, strings.Join(c.Features, " "))
		for _, instance := range c.Instances {
			fmt.Fprintln(&b, "  ", instance.Instance, instance.Provider, instance.Unavailable)
		}
		for _, m := range c.Models {
			fmt.Fprintln(&b, m, strings.Join(c.Efforts[m], ", "))
		}
	}
	for _, s := range v.Threads {
		fmt.Fprintf(&b, "%s  %-14s  %s  %s\n", s.ID, s.Status, s.Title, s.Cwd)
		if s.PausedReason != "" {
			fmt.Fprintln(&b, "   ", s.PausedReason)
		}
	}
	if v.RunID != "" || v.RequestID != "" {
		fmt.Fprintln(&b, v.Route, v.Status, v.Reason, v.RunID, v.RequestID)
	}
	if v.Replayed {
		fmt.Fprintln(&b, "previously accepted")
	}
	if v.ResultRun != "" && v.ResultRun != v.RunID {
		fmt.Fprintln(&b, "result run", v.ResultRun)
	}
	if len(v.Task) > 0 {
		data, _ := json.MarshalIndent(v.Task, "", "  ")
		fmt.Fprintln(&b, string(data))
	}
	for _, change := range v.Titles {
		fmt.Fprintln(&b, change.At, change.Source, change.Previous, "→", change.Title)
	}
	for _, fig := range v.Figures {
		fmt.Fprintln(&b, "figure", fig.ID, fig.Run, fig.Title, "expires", fig.Expires)
	}
	for _, p := range v.Pending {
		data, _ := json.Marshal(p)
		fmt.Fprintln(&b, string(data))
	}
	for _, p := range v.Queue {
		fmt.Fprintln(&b, p.ID, p.RunID, p.Model, p.Prompt)
		if ver := v.QueueVersions[p.ID]; ver != "" {
			fmt.Fprintln(&b, "   version", ver)
		}
	}
	for _, job := range v.Jobs {
		fmt.Fprintln(&b, job.ID, job.Kind, job.Title, job.State, job.Reason)
		if job.Report != "" {
			fmt.Fprintln(&b, job.Report)
		}
	}
	for _, id := range v.Snapshots {
		fmt.Fprintln(&b, "checkpoint", id)
	}
	for _, f := range v.Files {
		fmt.Fprintln(&b, f.ID, f.Name, f.Bytes, f.SHA256)
	}
	for _, r := range v.Records {
		fmt.Fprintln(&b, r.ID, r.Origin, r.Driver, r.ActualModel, r.Status)
		for _, str := range []string{r.Input, r.Answer, r.Failure} {
			if str != "" {
				fmt.Fprintln(&b, str)
			}
		}
		for _, a := range r.Activities {
			fmt.Fprintln(&b, a.At, a.Text)
		}
	}
	if v.Output != nil && v.Output.Submitted != "" {
		fmt.Fprintln(&b, v.Output.Submitted, string(v.Output.Value))
	}
	for _, str := range []string{v.Text, v.Warning, v.Link} {
		if str != "" {
			fmt.Fprintln(&b, str)
		}
	}
	if v.Partial {
		fmt.Fprintln(&b, "next", v.Next)
	}
	// Don't allow titles or model output to send terminal controls.
	_, err := io.WriteString(out, strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (r < 32 || r >= 127 && r <= 159) {
			return -1
		}
		return r
	}, b.String()))
	return err
}
