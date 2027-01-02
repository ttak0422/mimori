package runtime

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Titles are visible metadata. Regeneration uses only a completed public
// request retained by this user, never a transcript or provider reasoning.
type TitleChange struct {
	Title, Previous, Source, Run string
	At                           int64
}

func (s *session) rename(title, source, run string) {
	if s.Title == title {
		return
	}
	change := TitleChange{Title: title, Previous: s.Title, Source: source, Run: run, At: time.Now().UnixMilli()}
	s.titles = append(s.titles[max(0, len(s.titles)-63):], change)
	s.Title = title
}

func (m *manager) setPin(s *session, pin bool) {
	if !pin {
		s.Pinned, s.PinOrder = false, 0
		return
	}
	if s.Pinned && s.PinOrder > 0 {
		return
	}
	at := time.Now().UnixMilli()
	for _, x := range m.threads {
		if x.Pinned && x.PinOrder >= at {
			at = x.PinOrder + 1
		}
	}
	s.Pinned, s.PinOrder = true, at
}

func (s *session) busyForOrganization() bool {
	if s.active != nil || len(s.queue) > 0 || s.awaitingReview() || s.outbox != nil || s.output != nil && s.output.Submitted == "" || s.NeedInput || s.goal != nil && slices.Contains([]string{"armed", "running", "continuing"}, s.goal.State) {
		return true
	}
	for _, b := range s.background {
		if !b.ended() {
			return true
		}
	}
	return false
}
func (s *session) applyOrganization(mode string, value bool) {
	if value && (mode == "settled" && !s.Settled || mode == "archive" && !s.Archived) {
		s.WakeEpoch++
	}
	if mode == "settled" {
		if value && !s.Settled {
			s.SettledAt = time.Now().UnixMilli()
		} else if !value {
			s.SettledAt = 0
		}
		s.Settled = value
	} else {
		s.Archived = value
	}
	if value || s.OrganizeAfter == mode {
		s.OrganizeAfter, s.OrganizeRun = "", ""
	}
}

// A queued request belongs to a particular family of runs. Never hide a
// later user turn, an unexpected restart, or a failure that needs attention.
func (s *session) finishOrganization() bool {
	if s.OrganizeAfter == "" || s.active != nil {
		return false
	}
	if s.Status != turn.Completed || s.NeedInput || s.OrganizeRun != s.family.Turn {
		s.OrganizeAfter, s.OrganizeRun = "", ""
		return true
	}
	if s.busyForOrganization() {
		return false
	}
	s.applyOrganization(s.OrganizeAfter, true)
	return true
}

func (m *manager) metadata(s *session, q Request) error {
	switch q.Action {
	case "rename", "regenerate-title":
		if q.PreviousTitle == nil || *q.PreviousTitle != s.Title {
			return errors.New("title changed or previous title missing")
		}
		if q.Action == "rename" {
			title, err := (Request{Op: "rename", Title: q.Title}).requestedTitle()
			if err != nil {
				return err
			}
			s.rename(title, "manual", "")
			return nil
		}
		if q.Title != nil {
			return errors.New("select a saved request to regenerate its title")
		}
		rec := s.record(cmp.Or(q.Run, s.Result))
		if rec == nil || rec.Status != turn.Completed || !rec.Saved || rec.Superseded || rec.Partial || rec.Origin == "delegation-result" || rec.Cause != "" || strings.TrimSpace(rec.Input) == "" {
			return errors.New("a complete retained user request is required")
		}
		words := []rune(strings.Join(strings.Fields(rec.Input), " "))
		title := string(words[:min(len(words), titleLimit)])
		title, err := (Request{Op: "rename", Title: &title}).requestedTitle()
		if err != nil {
			return err
		}
		s.rename(title, "generated", rec.ID)
		return nil
	}
	switch q.Mode {
	case "group", "ungroup":
		name := strings.TrimSpace(q.Group)
		if q.Mode == "ungroup" {
			name = ""
		}
		if len(name) > 128 || strings.IndexFunc(q.Group, unicode.IsControl) >= 0 || strings.ContainsAny(name, "\u2028\u2029") {
			return errors.New("invalid group")
		}
		if q.Expected != "" && q.Expected != s.Group {
			return errors.New("group changed, refresh first")
		}
		if s.Group != "" && name != "" && s.Group != name {
			return errors.New("ungroup the thread before assigning another group")
		}
		s.Group = name
	case "snooze":
		if q.Until != 0 && q.Until <= time.Now().UnixMilli() {
			return errors.New("future snooze time required")
		}
		s.SnoozedUntil = q.Until
		s.Snoozed = q.Until == 0 && q.Value != nil && *q.Value
	case "unread", "pin", "settled", "archive":
		if q.Value == nil {
			return errors.New("explicit boolean value required")
		}
		switch q.Mode {
		case "unread":
			s.Unread = *q.Value
		case "pin":
			m.setPin(s, *q.Value)
		default:
			if *q.Value && s.busyForOrganization() {
				if q.Run == "" || q.Run != cmp.Or(s.Run, s.Result) || s.family.Turn == "" || s.TaskID != "" || s.ParentID != "" || len(s.queue) > 0 {
					return errors.New("finish pending work or select the current parent run to organize on success")
				}
				s.OrganizeAfter, s.OrganizeRun = q.Mode, s.family.Turn
			} else {
				if q.Run != "" && q.Run != cmp.Or(s.Run, s.Result) {
					return errors.New("turn changed")
				}
				s.applyOrganization(q.Mode, *q.Value)
			}
		}
	default:
		return errors.New("choose group, ungroup, settled, snooze, archive, pin or unread")
	}
	return nil
}

// Changing presentation while a provider is active must not rewrite the
// entire live session. Restore only metadata owned by this operation.
func (m *manager) organize(s *session, q Request) Response {
	prev := s.Summary
	titles := s.titles
	if err := m.metadata(s, q); err != nil {
		return Response{Error: err.Error()}
	}
	if q.Token != "" {
		s.receipts = append(s.receipts, Receipt{Key: digest(q.Token), Fingerprint: q.fingerprint, Route: cmp.Or(q.Mode, q.Action), Run: cmp.Or(s.Run, s.Result)})
	}
	if err := m.save(); err != nil {
		if q.Token != "" {
			s.receipts = s.receipts[:len(s.receipts)-1]
		}
		s.Title, s.titles, s.Group = prev.Title, titles, prev.Group
		s.OrganizeAfter, s.OrganizeRun, s.WakeEpoch = prev.OrganizeAfter, prev.OrganizeRun, prev.WakeEpoch
		s.Snoozed, s.SnoozedUntil = prev.Snoozed, prev.SnoozedUntil
		s.Settled, s.SettledAt = prev.Settled, prev.SettledAt
		s.Pinned, s.PinOrder, s.Archived, s.Unread = prev.Pinned, prev.PinOrder, prev.Archived, prev.Unread
		return Response{Error: err.Error()}
	}
	out := m.view(s)
	out.Route = cmp.Or(q.Mode, q.Action)
	return out
}
