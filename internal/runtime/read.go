package runtime

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func readOnly(q Request) bool {
	switch q.Op {
	case "list", "capabilities":
		return true
	case "thread":
		switch q.Action {
		case "list", "titles", "read", "search", "wait", "queue-list", "queue-get", "capabilities", "result", "status", "children", "task", "summary", "history", "attachment-list", "snapshot-list", "diff", "artifact", "activities", "questions", "lookup", "background-list", "background-read", "goal-status", "transfer-inspect":
			return true
		}
	}
	return false
}

func (m *manager) projection(s *session) Summary {
	row := s.Summary
	if g := s.goal; g != nil {
		row.GoalState, row.GoalReason, row.GoalID, row.GoalTurns, row.GoalRevision = g.State, g.Reason, g.ID, g.Turns, g.Revision
	}
	row.FamilyRun = s.family.Turn
	if row.Directory == "" {
		row.Directory = s.cwdID
	}
	for _, b := range s.background {
		if b.ended() {
			continue
		}
		row.Background++
		if b.Wait {
			row.WaitingJobs++
		}
		if b.State == "unknown" {
			row.UnknownChildren++
		}
		if b.State == "input" {
			row.PendingChildren++
		}
		if b.Kind == "codex-agent" || b.Kind == "claude-agent" {
			row.NativeChildren++
		}
	}
	s.projectReview(&row)
	m.descendants(s, &row)
	row.Queued = len(s.queue)
	row.RetryAt = m.retryAt[providerKey(s.driver(m.provider), s.Instance)]
	if s.active != nil {
		row.CanSteer = s.active.canSteer()
		for _, p := range s.active.pending {
			if len(p.Questions) > 0 {
				row.Questions++
			} else {
				row.Approvals++
			}
		}
	}
	return row
}

func (m *manager) view(s *session) Response {
	row := m.projection(s)
	if s.active != nil && row.Started > 0 {
		row.ElapsedMS = max(0, time.Now().UnixMilli()-row.Started)
	}
	res := Response{Protocol: ProtocolVersion, ID: s.ID, Threads: []Summary{row}, Warning: m.warning}
	res.Status = row.Status
	res.Figures = s.figureList("")
	res.Revision = m.revision
	res.RunID = cmp.Or(s.Run, s.Result)
	res.Link = fmt.Sprintf("mimori://%s/%s/%s", digest(m.stateRoot())[:16], m.provider, s.ID)
	res.Output = s.outputFor("")
	if s.active != nil {
		for _, id := range s.active.state.Snapshot().Pending {
			res.Pending = append(res.Pending, s.active.pending[id].Approval)
		}
	}
	return res
}

func (m *manager) summaries(sessions []*session) []Summary {
	out := make([]Summary, len(sessions))
	for i, s := range sessions {
		out[i] = m.projection(s)
	}
	return out
}

func (m *manager) search(q Request) Response {
	if q.Offset < 0 || q.Limit < 0 {
		return Response{Error: "negative offset or limit"}
	}
	list := make([]*session, 0, len(m.threads))
	term := strings.ToLower(strings.TrimSpace(q.Query))
	for _, s := range m.threads {
		if !q.Scope.matches(s) || s.Deleted && !q.All || q.Project != "" && s.Project != q.Project || q.Group != "" && s.Group != q.Group || q.Action == "children" && (q.ID == "" || s.ParentID != q.ID) {
			continue
		}
		match := term == "" || strings.Contains(strings.ToLower(s.Title+" "+s.ID+" "+s.Cwd+" "+s.Group), term)
		if !match && q.Action == "search" {
			match = strings.Contains(strings.ToLower(s.text.String()), term)
			for _, rec := range s.runs {
				if !q.All && rec.Superseded {
					continue
				}
				if match {
					break
				}
				match = strings.Contains(strings.ToLower(rec.Answer), term) || strings.Contains(strings.ToLower(rec.Input), term)
			}
		}
		if match {
			list = append(list, s)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Updated == b.Updated {
			return a.ID < b.ID
		}
		return a.Updated > b.Updated
	})
	if q.Reverse {
		slices.Reverse(list)
	}
	out := Response{Protocol: ProtocolVersion, Warning: m.warning}
	out.Revision = m.revision
	size := q.Limit
	if size == 0 {
		size = 100
	}
	start := min(q.Offset, len(list))
	end := min(len(list), start+min(size, 500))
	out.Threads = m.summaries(list[start:end])
	out.Partial = end < len(list)
	if out.Partial {
		out.Next = strconv.Itoa(end)
	}
	return out
}

func (m *manager) readTask(q Request, s *session) Response {
	res := m.view(s)
	if q.Action == "queue-get" || q.Action == "queue-list" {
		res.QueueVersions = map[string]string{}
		for _, p := range s.queue {
			res.QueueVersions[p.ID] = digest(p)
		}
	}
	if q.Offset < 0 || q.Limit < 0 {
		return Response{Error: "negative offset or limit"}
	}
	switch q.Action {
	case "questions":
		if q.Run != "" && q.Run != s.Run {
			return Response{Error: "turn has changed"}
		}
		res.Pending = slices.DeleteFunc(res.Pending, func(p Approval) bool {
			return !p.PublicQuestion() || q.Decision != "" && q.Decision != p.ID
		})
		if q.Decision != "" && len(res.Pending) != 1 {
			return Response{Error: "question unavailable or already answered"}
		}
		res.Output = nil
	case "read":
		text := s.text.String()
		if q.Run != "" {
			rec := s.record(q.Run)
			if rec == nil {
				return Response{Error: "unknown run"}
			}
			if q.Field == "input" {
				text = rec.Input
			} else {
				text = rec.Answer
			}
			res.RunID = rec.ID
			if text == "" && rec.Ended != 0 {
				res.Reason = "body unavailable or empty"
			}
		}
		var next int
		res.Text, next, res.Partial = page(text, q.Offset, q.Limit)
		if res.Partial {
			res.Next = strconv.Itoa(next)
		}
	case "history", "activities", "result":
		from := s.runs
		if q.Run == "" && !q.All && slices.ContainsFunc(from, func(r RunRecord) bool { return r.Superseded }) {
			from = slices.DeleteFunc(slices.Clone(from), func(r RunRecord) bool { return r.Superseded })
		}
		if q.Action == "result" && q.Run == "" {
			q.Run = s.Result
		}
		if q.Run != "" {
			rec := s.record(q.Run)
			if rec == nil {
				return Response{Error: "unknown run"}
			}
			from = []RunRecord{*rec}
			res.RunID, res.ResultRun, res.Status = rec.ID, rec.ID, rec.Status
			res.Output = s.outputFor(rec.ID)
			if res.Output != nil && res.Output.Submitted != "" {
				res.ResultRun = res.Output.Submitted
			}
		}
		if q.Reverse {
			from = slices.Clone(from)
			slices.Reverse(from)
		}
		size := q.Limit
		if size == 0 {
			size = 20
		}
		first := min(q.Offset, len(from))
		last := min(len(from), first+min(100, size))
		res.Records = snapshotRecords(from[first:last])
		if q.Action == "activities" {
			for i := range res.Records {
				res.Records[i].Input = ""
				res.Records[i].Answer = ""
				res.Records[i].MessageRole, res.Records[i].ContentType, res.Records[i].Final = "", "", false
			}
		}
		if last < len(from) {
			res.Partial = true
			res.Next = strconv.Itoa(last)
		}
	case "queue-list":
		first := min(q.Offset, len(s.queue))
		last := len(s.queue)
		if q.Limit > 0 {
			last = min(first+min(queueLimit, q.Limit), last)
		}
		res.Queue = slices.Clone(s.queue[first:last])
		if last < len(s.queue) {
			res.Partial = true
			res.Next = strconv.Itoa(last)
		}
	case "queue-get":
		for _, p := range s.queue {
			if (p.ID == q.Decision && (q.Run == "" || q.Run == p.RunID)) || q.Run != "" && p.RunID == q.Run && q.Decision == "" {
				if q.Expected != "" && q.Expected != digest(p) {
					return Response{Error: "queued message changed"}
				}
				res.QueueVersions = map[string]string{p.ID: digest(p)}
				res.RunID = p.RunID
				res.Queue = []QueuedPrompt{p}
				return res
			}
		}
		return Response{Error: "queued item not found"}
	}
	return res
}

// Locate unresolved input at any depth without revealing an unrelated
// conversation. The actual personal decision stays bound to the child.
func (m *manager) pendingBelow(s *session) *session {
	if s.active != nil && len(s.active.pending) > 0 {
		return s
	}
	for _, v := range s.children {
		if !v.Active() {
			continue
		}
		child := m.threads[v.Child.Thread]
		if child != nil && child.review == v && child.Depth > s.Depth {
			if found := m.pendingBelow(child); found != nil {
				return found
			}
		}
	}
	return nil
}
func (m *manager) waitState(s *session, q Request) (Response, bool) {
	row := m.view(s)
	row.RunID = q.Run
	row.Output = s.outputFor(q.Run)
	rec := s.record(q.Run)
	if rec == nil && q.Run != s.Run && q.Run != s.Result {
		for _, p := range s.queue {
			if p.RunID != q.Run {
				continue
			}
			row.Route, row.Reason, row.RequestID = "queue", "queued", p.ID
			if s.active == nil || p.Unconfirmed || s.NeedInput {
				row.Reason = "needs_input"
				return row, true
			}
			if target := m.pendingBelow(s); target != nil {
				row = m.view(target)
				row.Reason = "input"
				return row, true
			}
			return row, false
		}
		return Response{Error: "run does not belong to the selected thread"}, true
	}
	done := q.Run != s.Run
	if rec != nil {
		done = rec.Ended != 0
		row.Status = rec.Status
	}
	if !done || q.Settled || q.UntilOutput {
		if target := m.pendingBelow(s); target != nil && (target != s || s.Run == q.Run || q.Settled || q.UntilOutput) {
			row = m.view(target)
			row.Reason = "input"
			return row, true
		}
	}
	if q.Settled {
		if id, needs := s.blockedBackground(q.Run); needs {
			row.Reason = "needs_input"
			row.RequestID = id
			return row, true
		}
		if pending, _ := s.waitingBackground(q.Run); pending {
			done = false
		}
		for _, v := range s.children {
			if v.Owner.Parent.Turn != q.Run {
				continue
			}
			if v.Active() || v.Delivery == "ready" || v.Delivery == "resuming" {
				done = false
			}
			if v.Resume.Turn != "" {
				if continuation := s.record(v.Resume.Turn); continuation != nil {
					if continuation.Ended == 0 {
						done = false
					}
					row.ResultRun = continuation.ID
					row.Status = continuation.Status
				}
			}
		}
	}
	if q.UntilOutput {
		c := row.Output
		if c == nil || c.Requested != q.Run {
			return Response{Error: "no matching output contract"}, true
		}
		if c.Submitted == "" {
			if len(c.Schema) == 0 || s.NeedInput || row.Status == turn.Interrupted || row.Status == turn.Failed || row.Status == turn.Disconnected {
				row.Reason = "needs_input"
				return row, true
			}
			done = false
		} else {
			row.ResultRun = c.Submitted
			if sub := s.record(c.Submitted); sub != nil {
				row.Status = sub.Status
				if q.Settled && sub.Ended == 0 {
					done = false
				}
			}
		}
	}
	if done && row.ResultRun == "" {
		row.ResultRun = q.Run
	}
	return row, done
}

func (m *manager) wait(q Request) Response {
	if q.Timeout < 0 || q.Timeout > 45000 {
		return Response{Error: "timeout must be 1–45000 ms"}
	}
	if q.Timeout == 0 {
		q.Timeout = 30000
	}
	timer := time.NewTimer(time.Duration(q.Timeout) * time.Millisecond)
	defer timer.Stop()
	for {
		m.Lock()
		s := m.threads[q.ID]
		if m.closed || s == nil || s.Deleted || !q.Scope.matches(s) {
			m.Unlock()
			return Response{Error: "thread unavailable"}
		}
		if q.Run == "" {
			q.Run = cmp.Or(s.Run, s.Result)
		}
		if q.Run == "" {
			res := m.view(s)
			res.Reason = "idle"
			m.Unlock()
			return res
		}
		res, done := m.waitState(s, q)
		ch := m.changed()
		m.Unlock()
		if done || res.Error != "" {
			return res
		}
		select {
		case <-q.disconnected:
			return Response{Error: "wait client disconnected"}
		case <-timer.C:
			res.Timeout = true
			res.Reason = "timeout"
			return res
		case <-ch:
		}
	}
}

func (s *session) queueChange(q Request) error {
	i := slices.IndexFunc(s.queue, func(p QueuedPrompt) bool { return p.ID == q.Decision })
	if i < 0 || s.active != nil && s.active.steering != nil && s.active.steering.queued == q.Decision {
		return errors.New("queued message changed or is being steered")
	}
	p := s.queue[i]
	if q.Expected != "" && q.Expected != digest(p) {
		return errors.New("queued message changed")
	}
	switch q.Action {
	case "queue-edit":
		if err := q.checkPrompt(); err != nil {
			return err
		}
		if q.Model != nil || q.Effort != nil || q.Plan != nil {
			return errors.New("an edit preserves the queued configuration")
		}
		for j, other := range s.queue {
			if j != i && q.Prompt == other.Prompt && p.Model == other.Model && p.Plan == other.Plan && p.Effort == other.Effort {
				return errors.New("message already queued")
			}
		}
		s.queue[i].Prompt = q.Prompt
	case "queue-move":
		if q.Before == nil {
			return errors.New("specify before, or an empty value for the end")
		}
		if *q.Before == p.ID {
			return nil
		}
		next := slices.Delete(slices.Clone(s.queue), i, i+1)
		j := len(next)
		if *q.Before != "" {
			j = slices.IndexFunc(next, func(v QueuedPrompt) bool { return v.ID == *q.Before })
			if j < 0 {
				return errors.New("unknown destination")
			}
		}
		s.queue = slices.Insert(next, j, p)
	case "unqueue":
		s.queue = slices.Delete(s.queue, i, i+1)
	default:
		return errors.New("invalid queue action")
	}
	return nil
}
