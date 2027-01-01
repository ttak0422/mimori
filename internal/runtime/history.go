package runtime

import (
	"context"
	"strings"
)

// Only a local, independent Codex conversation can supply its own transcript.
// Forks include their parent's conversation. Never pull that into a side chat.
func (s *session) canLoadHistory(provider string) bool {
	return !s.noHistoryImport && s.driver(provider) == "codex" && s.Native != "" && s.ParentID == "" &&
		s.TaskID == "" && s.ReviewID == "" && s.ExternalGrant == "" &&
		!s.Deleted && !s.Transferred && !s.TransferPending && !s.changing &&
		!s.WaitingStart && s.active == nil && s.outbox == nil && s.Run == "" &&
		s.text.String() == "" && s.recorded.String() == ""
}

func (m *manager) historyAllowed(s *session) bool {
	if !s.canLoadHistory(m.provider) || s.checkDirectory() != nil {
		return false
	}
	_, err := m.authorize(s.Summary, true)
	return err == nil
}

// Called under the manager lock on explicit selection only. Ordinary list
// requests report progress without starting a provider or retrying a failure.
func (m *manager) loadHistory(s *session, read func(context.Context, string, string) (string, error)) {
	if m.historyReads[s] != nil || !s.canLoadHistory(m.provider) {
		return
	}
	// Quick switches across a large archive must not spawn an unbounded
	// number of app servers. Reopening a conversation retries the read.
	if len(m.historyReads) >= 4 || !m.historyAllowed(s) {
		s.historyState = "unavailable"
		return
	}
	if m.historyReads == nil {
		m.historyReads = make(map[*session]context.CancelFunc)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.historyReads[s] = cancel
	cwd, native, result := s.Cwd, s.Native, s.Result
	s.historyState = "loading"
	m.turns.Go(func() {
		defer cancel()
		text, err := read(ctx, cwd, native)
		m.Lock()
		defer m.Unlock()
		delete(m.historyReads, s)
		s.historyState = ""
		// A send, purge, provider switch or workspace change can win this race.
		if m.closed || m.threads[s.ID] != s || s.Cwd != cwd || s.Native != native || s.Result != result {
			return
		}
		if err != nil || !m.historyAllowed(s) {
			s.historyState = "unavailable"
			return
		}
		if strings.TrimSpace(text) == "" {
			s.historyState = "empty"
			return
		}
		// Only restore the visible conversation. No fabricated run, result,
		// read receipt or new turn, and no change to the thread's ordering.
		s.text, s.recorded = transcript{restored: text}, transcript{restored: text}
		m.checkpoint()
	})
}
