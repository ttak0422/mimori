package application

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

func (s service) peer(ctx context.Context, c call, action string, q rt.Request) (rt.Response, error) {
	if ctx.Err() != nil {
		return rt.Response{}, ctx.Err()
	}
	q.Dir, q.Provider, q.Protocol, q.Op, q.Action = c.Root, c.Provider, rt.ProtocolVersion, "thread", action
	if action != "launch" {
		q.Scope = &rt.ThreadScope{Project: c.Project, Directory: c.Directory, DirectoryID: c.DirectoryID, Except: c.Thread}
	}
	result, err := s.thread(q)
	if err != nil {
		return rt.Response{}, err
	}
	if result.Error != "" {
		return rt.Response{}, errors.New(result.Error)
	}
	if result.Protocol != rt.ProtocolVersion {
		return rt.Response{}, errors.New("incompatible thread protocol")
	}
	// A control acknowledgement must not return the legacy full snapshot.
	switch action {
	case "stop", "answer", "force-stop", "stop-tree":
		return rt.Response{ID: q.ID, Details: rt.Details{RunID: q.Run, Route: action}}, nil
	}
	if action == "questions" {
		result.Pending = slices.DeleteFunc(result.Pending, func(p rt.Approval) bool { return !p.PublicQuestion() || q.Decision != "" && p.ID != q.Decision })
	} else {
		result.Pending = nil
	}
	switch action {
	case "queue-list", "queue-get":
		// Only an explicit confirmed read of one item discloses its text.
		// Never copy referenced file contents or private upload handles.
		for i := range result.Queue {
			result.Queue[i].Payload = ""
			if action == "queue-list" {
				result.Queue[i].Prompt = ""
			}
		}
	default:
		result.Queue, result.QueueVersions = nil, nil
	}
	result.Removed, result.Files, result.Figures = nil, nil, nil
	result.Draft = ""
	if action != "wait" && action != "result" {
		result.Output = nil
	}
	for i := range result.Threads {
		result.Threads[i].Native = ""
		result.Threads[i].Registration = ""
	}
	return result, nil
}

func (s service) threads() rt.Application {
	type launch struct {
		Title                                    *string `json:",omitempty"`
		Prompt, Isolation, Base, Branch, Role    string  `json:",omitempty"`
		Model, Effort                            *string `json:",omitempty"`
		Plan, History, FirstNotify, TrackChanges bool
		Schema                                   json.RawMessage `json:",omitempty"`
		Expires                                  int64           `json:",omitempty"`
	}
	type list struct {
		Query         string
		Offset, Limit int
	}
	type page struct {
		ID, Run, Field string `json:",omitempty"`
		Offset, Limit  int    `json:",omitempty"`
		Reverse        bool   `json:",omitempty"`
	}
	type send struct {
		ID, Run, Prompt, Route string
		History                bool
		Schema                 json.RawMessage `json:",omitempty"`
		Expires                int64           `json:",omitempty"`
	}
	type wait struct {
		ID, Run              string
		Timeout              int
		Settled, UntilOutput bool
	}
	type turn struct{ ID, Run string }
	type question struct {
		ID, Run, Decision string
	}
	type response struct {
		ID, Run, Decision string
		Answers           map[string][]string
	}
	type queuePage struct {
		ID            string
		Offset, Limit int
	}
	type itemRead struct{ ID, Decision, Run, Expected string }
	type update struct {
		ID, Run, Decision, Expected string
		Before                      *string `json:",omitempty"`
		Prompt                      string  `json:",omitempty"`
	}
	type organize struct {
		ID, Mode, Group string
		Value           *bool `json:",omitempty"`
		Until           int64 `json:",omitempty"`
	}
	ops := rt.Application{
		bind("thread.launch", "Create an independent thread in this project with this provider, optionally in a new worktree. Omit Prompt to start idle.", "Title?, Prompt?, Isolation? shared/worktree, Base?, Branch?, Role? review, Model?, Effort?, Plan?, History?, TrackChanges?, FirstNotify?, Schema? JSON, Expires? epoch ms", write, func(ctx context.Context, c call, a launch) (rt.Response, error) {
			q := rt.Request{Title: a.Title, Cwd: c.Directory, Prompt: a.Prompt, Model: a.Model, Effort: a.Effort, Plan: &a.Plan, History: a.History}
			q.Target, q.Project, q.Instance, q.Token = c.Driver, c.Project, c.Instance, c.Key
			q.Isolation, q.Base, q.Branch, q.Role = a.Isolation, a.Base, a.Branch, a.Role
			q.Schema, q.Expires, q.FirstNotify, q.TrackChanges = a.Schema, a.Expires, a.FirstNotify, a.TrackChanges
			return s.peer(ctx, c, "launch", q)
		}),
		bind("thread.list", "Find other independent local conversations in the same checkout and project.", "Query? (title or ID), Offset?, Limit?", inspect, func(ctx context.Context, c call, a list) (rt.Response, error) {
			q := rt.Request{}
			q.Query, q.Offset, q.Limit = a.Query, a.Offset, a.Limit
			return s.peer(ctx, c, "list", q)
		}),
		bind("thread.send", "Send a message to an independent thread in this checkout. Auto queues when busy.", "ID, Prompt, Run? (current), Route? auto/send/queue, Schema? JSON, History?, Expires? epoch ms", write, func(ctx context.Context, c call, a send) (rt.Response, error) {
			q := rt.Request{ID: a.ID, Run: a.Run, Prompt: a.Prompt, History: a.History}
			q.Route, q.Token, q.Schema, q.Expires = a.Route, c.Key, a.Schema, a.Expires
			return s.peer(ctx, c, "send", q)
		}),
		bind("thread.wait", "Wait for an independent thread, its descendants or structured output. A timeout leaves the run active.", "ID, Run?, Settled?, UntilOutput?, Timeout? ms up to 45000", inspect, func(ctx context.Context, c call, a wait) (rt.Response, error) {
			q := rt.Request{ID: a.ID, Run: a.Run}
			q.Timeout, q.Settled, q.UntilOutput = a.Timeout, a.Settled, a.UntilOutput
			return s.peer(ctx, c, "wait", q)
		}),
		bind("thread.search", "Search other local conversations in this checkout, including saved messages.", "Query, Offset?, Limit?", inspect, func(ctx context.Context, c call, a list) (rt.Response, error) {
			if a.Query == "" {
				return rt.Response{}, errors.New("a search term is required")
			}
			q := rt.Request{}
			q.Query, q.Offset, q.Limit = a.Query, a.Offset, a.Limit
			return s.peer(ctx, c, "search", q)
		}),
		bind("thread.questions", "List non-sensitive questions in another thread, or read one by Decision. Execution approvals always stay local.", "ID, Run?, Decision?", inspect, func(ctx context.Context, c call, a question) (rt.Response, error) {
			return s.peer(ctx, c, "questions", rt.Request{ID: a.ID, Run: a.Run, Decision: a.Decision})
		}),
		bind("thread.answer", "Answer the selected non-sensitive question in an independent thread. Cannot authorize execution or answer secret fields.", "ID, Run, Decision, Answers (question ID to array of strings)", write, func(ctx context.Context, c call, a response) (rt.Response, error) {
			if a.Run == "" || a.Decision == "" || len(a.Answers) == 0 {
				return rt.Response{}, errors.New("current run, decision and answers are required")
			}
			return s.peer(ctx, c, "answer", rt.Request{ID: a.ID, Run: a.Run, Decision: a.Decision, Answers: a.Answers})
		}),
		bind("thread.queue-list", "Read queued IDs, versions and settings in order, excluding private prompt and attachment contents.", "ID, Offset?, Limit?", inspect, func(ctx context.Context, c call, a queuePage) (rt.Response, error) {
			q := rt.Request{ID: a.ID}
			q.Offset, q.Limit = a.Offset, a.Limit
			return s.peer(ctx, c, "queue-list", q)
		}),
		bind("thread.queue-get", "Read the unsent text of one selected queued message, without attached file contents.", "ID, Decision (queue item ID) or Run (reserved run), Expected? (version)", inspect, func(ctx context.Context, c call, a itemRead) (rt.Response, error) {
			if (a.Decision == "") == (a.Run == "") {
				return rt.Response{}, errors.New("select one queued item by ID or reserved run")
			}
			q := rt.Request{ID: a.ID, Decision: a.Decision, Run: a.Run}
			q.Expected = a.Expected
			return s.peer(ctx, c, "queue-get", q)
		}),
		bind("thread.stop", "Interrupt a specific current run in another independent thread.", "ID, Run", write, func(ctx context.Context, c call, a turn) (rt.Response, error) {
			return s.peer(ctx, c, "stop", rt.Request{ID: a.ID, Run: a.Run})
		}),
		bind("thread.organize", "Organize an independent thread in this checkout.", "ID, Mode (group, snooze, settled, unread, pin, archive), Group?, Until? epoch ms, Value? boolean", write, func(ctx context.Context, c call, a organize) (rt.Response, error) {
			q := rt.Request{ID: a.ID, Value: a.Value}
			q.Group, q.Mode, q.Until = a.Group, a.Mode, a.Until
			return s.peer(ctx, c, "organize", q)
		}),
	}
	for _, action := range []string{"stop-tree", "force-stop"} {
		ops = append(ops, bind("thread."+action, "Request "+action+" on another conversation. A family stop also stops active descendants. Force requires a prior stop on the same run.", "ID, Run (family root for stop-tree)", write, func(ctx context.Context, c call, a turn) (rt.Response, error) {
			if a.Run == "" {
				return rt.Response{}, errors.New("an exact run ID is required")
			}
			return s.peer(ctx, c, action, rt.Request{ID: a.ID, Run: a.Run})
		}))
	}
	for _, action := range []string{"queue-edit", "queue-move", "unqueue", "steer-queued", "resume-queue"} {
		ops = append(ops, bind("thread."+action, "Apply "+action+" to the exact queued message. Preserve its settings and attachments.", "ID, Decision (item), Expected (QueueVersions entry), Prompt for edit, Before for move (empty string for end), Run for steer", write, func(ctx context.Context, c call, a update) (rt.Response, error) {
			if a.Decision == "" || a.Expected == "" || (action == "queue-edit") != (a.Prompt != "") || (action == "queue-move") != (a.Before != nil) || (action == "steer-queued") != (a.Run != "") {
				return rt.Response{}, errors.New("missing version or invalid queued message arguments")
			}
			q := rt.Request{ID: a.ID, Run: a.Run, Decision: a.Decision, Prompt: a.Prompt}
			q.Expected, q.Before = a.Expected, a.Before
			return s.peer(ctx, c, action, q)
		}))
	}
	for _, action := range []string{"read", "status", "result", "history", "activities", "diff", "titles"} {
		ops = append(ops, bind("thread."+action, "Read "+action+" from another independent conversation in this checkout.", "ID, Run?, Field? input/answer, Offset?, Limit?, Reverse?", inspect, func(ctx context.Context, c call, a page) (rt.Response, error) {
			q := rt.Request{ID: a.ID, Run: a.Run}
			q.Field, q.Offset, q.Limit, q.Reverse = a.Field, a.Offset, a.Limit, a.Reverse
			return s.peer(ctx, c, action, q)
		}))
	}
	return ops
}
