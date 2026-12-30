package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Conversation is deliberately smaller than a storedThread. In particular it
// cannot carry executable settings, provider sessions, approvals or files.
type Conversation struct {
	Thread, Title, Driver string
	Plan                  bool
	Turns                 []Exchange
	Summary               string `json:",omitempty"`
}
type Exchange struct {
	Input, Answer  string
	Started, Ended int64
}
type TransferPart struct {
	ID, Parent, Title, Cwd, Directory, Branch, Repository, Result string
	Epoch, Updated                                                int64
	Runs                                                          int
}
type TransferView struct {
	Parts          []TransferPart
	Problems       []string `json:",omitempty"`
	Digest         string
	Omitted, Bytes int
	Data           Conversation
}

const MaxConversation = 3 << 20

var moveID = regexp.MustCompile("^[0-9a-f]{32}$")

func (v Conversation) Validate() error {
	if !moveID.MatchString(v.Thread) || v.Driver != "codex" && v.Driver != "claude-code" || len(raw(v)) > MaxConversation ||
		len(v.Turns) > 4096 || len(v.Summary) > 16384 || strings.ContainsRune(v.Summary, 0) || v.Summary != "" && (len(v.Turns) > 0 || strings.TrimSpace(v.Summary) == "") {
		return errors.New("invalid or oversized conversation. Use a summary of up to 16384 bytes")
	}
	if _, err := (Request{Op: "rename", Title: &v.Title}).requestedTitle(); err != nil {
		return err
	}
	for _, x := range v.Turns {
		if x.Started < 0 || x.Ended <= 0 || x.Ended < x.Started || x.Input == "" && x.Answer == "" || strings.ContainsRune(x.Input, 0) || strings.ContainsRune(x.Answer, 0) {
			return errors.New("invalid saved turn. Supply a summary")
		}
	}
	return nil
}

func (m *manager) familyOf(root *session) []*session {
	children := map[string][]*session{}
	for _, t := range m.threads {
		if !t.Deleted && t.ParentID != "" {
			children[t.ParentID] = append(children[t.ParentID], t)
		}
	}
	group := []*session{root}
	seen := map[string]bool{root.ID: true}
	for i := 0; i < len(group); i++ {
		next := children[group[i].ID]
		slices.SortFunc(next, func(a, b *session) int { return strings.Compare(a.ID, b.ID) })
		for _, child := range next {
			if !seen[child.ID] {
				seen[child.ID] = true
				group = append(group, child)
			}
		}
	}
	return group
}

func (m *manager) transferView(group []*session, q Request) *TransferView {
	root := group[0]
	v := &TransferView{Data: Conversation{Thread: root.ID, Title: root.Title, Driver: root.driver(m.provider), Plan: root.Plan, Summary: q.Prompt}}
	for _, s := range group {
		problem := func(reason string) { v.Problems = append(v.Problems, s.ID+": "+reason) }
		v.Parts = append(v.Parts, TransferPart{ID: s.ID, Parent: s.ParentID, Title: s.Title, Cwd: s.Cwd, Directory: s.Directory, Branch: s.Branch, Repository: s.Repository, Result: s.Result, Epoch: s.WakeEpoch, Updated: s.Updated, Runs: len(s.runs)})
		if s.Transferred && (!s.TransferPending || s.TransferID != q.Decision || s.TransferTarget != q.Target) {
			problem("already transferred or reserved by another transfer")
		}
		if s.ExternalGrant != "" || s.changing || s.active != nil || s.Run != "" || s.awaitingReview() || s.previewing || s.NeedInput || s.PausedReason != "" {
			problem("active, externally owned or unresolved work")
		}
		if len(s.queue) != 0 || s.outbox != nil || s.promoting != "" || s.failedDraft != "" || len(s.attachments) > 0 {
			problem("unsent input, files or unacknowledged dispatch")
		}
		if s.output != nil && s.output.Submitted == "" {
			problem("structured output pending")
		}
		if s.goal != nil && (s.goal.State == "running" || s.goal.State == "continuing" || s.goal.State == "armed") {
			problem("pause the goal before transferring")
		}
		for _, b := range s.background {
			if !b.ended() {
				problem("unfinished or unconfirmed background task")
				break
			}
		}
		if err := s.checkDirectory(); err != nil {
			problem("working directory changed")
		}
	}
	for _, r := range root.runs {
		if q.Prompt == "" && !r.Superseded && r.Status == turn.Completed && r.Ended > 0 && r.Saved && !r.Partial && (r.Input != "" || r.Answer != "") {
			v.Data.Turns = append(v.Data.Turns, Exchange{Input: r.Input, Answer: r.Answer, Started: r.Started, Ended: r.Ended})
		} else {
			v.Omitted++
		}
	}
	if q.Prompt == "" && (v.Omitted > 0 || len(root.runs) == 0 && (root.Native != "" || root.text.String() != "")) {
		v.Problems = append(v.Problems, "some turns cannot be exported. Supply a summary or resolve missing history")
	}
	v.Bytes = len(raw(v.Data))
	if err := v.Data.Validate(); err != nil {
		v.Problems = append(v.Problems, err.Error())
	}
	v.Digest = digest(v)
	if v.Bytes > MaxConversation {
		v.Data.Turns = nil
	}
	return v
}

// All members are frozen in one index replacement. Transferred closes every
// write path immediately, including late wakeups and legacy editor commands.
func (m *manager) transferControl(s *session, q Request) Response {
	fail := func(message string) Response { return Response{Error: message} }
	if s.ParentID != "" || s.TaskID != "" || s.ReviewID != "" || s.ExternalGrant != "" {
		return fail("select an owned root conversation")
	}
	group := m.familyOf(s)
	out := Response{Protocol: ProtocolVersion, ID: s.ID}
	if q.Action == "transfer-inspect" {
		out.Transfer = m.transferView(group, q)
		return out
	}
	if !moveID.MatchString(q.Decision) || !moveID.MatchString(q.Target) {
		return fail("a transfer identity and endpoint are required")
	}
	switch q.Action {
	case "transfer-freeze":
		v := m.transferView(group, q)
		if len(v.Problems) != 0 || q.Expected != v.Digest {
			return fail("transfer conditions changed. Inspect the source again")
		}
		out.Transfer = v
		if s.TransferPending {
			return out
		}
	case "transfer-abort", "transfer-commit":
		if q.Action == "transfer-commit" && !moveID.MatchString(q.Reason) {
			return fail("a destination receipt is required")
		}
		for _, t := range group {
			if !t.Transferred || t.TransferID != q.Decision || t.TransferTarget != q.Target || !t.TransferPending && (q.Action != "transfer-commit" || t.TransferThread != q.Reason) {
				return fail("the transfer reservation changed")
			}
		}
		if !s.TransferPending {
			return out
		}
	default:
		return fail("unknown transfer operation")
	}
	prior := make([]Summary, len(group))
	for i, t := range group {
		prior[i] = t.Summary
		switch q.Action {
		case "transfer-freeze":
			t.Transferred, t.TransferPending, t.TransferID, t.TransferTarget = true, true, q.Decision, q.Target
		case "transfer-commit":
			t.TransferPending, t.TransferThread = false, q.Reason
			t.WakeEpoch++
		case "transfer-abort":
			t.Transferred, t.TransferPending, t.TransferID, t.TransferTarget = false, false, "", ""
		}
	}
	if err := m.save(); err != nil {
		for i, t := range group {
			t.Summary = prior[i]
		}
		return fail(err.Error())
	}
	return out
}

func (m *manager) receive(s *session, q Request) error {
	if q.Move == nil || q.Token == "" || !strings.HasPrefix(q.Token, "gateway/"+q.Source+"/") || !moveID.MatchString(q.Decision) || !moveID.MatchString(q.Source) || q.Prompt != "" || q.Cause != "" || q.Role != "" || q.Isolation != "" || s.Project == "" || s.Reviews || s.ExternalGrant != "" || !q.History || q.Move.Plan && !s.Plan {
		return errors.New("invalid transfer envelope")
	}
	if err := q.Move.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if q.Expected != digest(q.Move) || q.ExpectedHead == "" || s.Branch != q.MoveBranch || s.Base != q.ExpectedHead {
		return errors.New("destination repository changed")
	}
	if err := access.TransferBound(ctx, m.stateRoot(), q.Source, q.Decision, m.provider, s.Project, s.Plan); err != nil {
		return err
	}
	if err := access.IsWithdrawn(ctx, m.stateRoot(), digest(q.Token)); err != nil {
		return err
	}
	if _, err := m.authorize(s.Summary, true); err != nil {
		return err
	}
	s.LinkedFrom = "machine/" + q.Decision + "/" + q.Move.Thread
	now := time.Now().UnixMilli()
	add := func(t Exchange) {
		id := uid()
		s.runs = append(s.runs, RunRecord{ID: id, Driver: q.Move.Driver, Origin: "transfer", MessageID: uid(), Phase: "finished", Started: t.Started, Ended: t.Ended, Input: t.Input, Answer: t.Answer, Status: turn.Completed, Saved: true})
		if t.Input != "" {
			s.recorded.append("> " + t.Input + "\n\n")
		}
		if t.Answer != "" {
			s.recorded.append(t.Answer + "\n\n")
		}
		s.Result, s.Status, s.ContextRun, s.ContextLimit = id, turn.Completed, id, 48000
	}
	for _, t := range q.Move.Turns {
		add(t)
	}
	if q.Move.Summary != "" {
		add(Exchange{Input: "[Handoff summary]\n" + q.Move.Summary, Started: now, Ended: now})
	}
	if s.ContextRun != "" {
		if _, err := excerpt(s, s.ContextRun, s.ContextLimit, true); err != nil {
			return fmt.Errorf("cannot resume context: %w", err)
		}
	}
	s.text = transcript{restored: s.recorded.String()}
	s.Unread = true
	s.receipts = append(s.receipts, Receipt{Key: digest(q.Token), Fingerprint: q.fingerprint, Route: "transfer", Item: cmp.Or(q.Expected, s.ID), Run: s.Result})
	return nil
}
