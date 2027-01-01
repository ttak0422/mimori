package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestHistorySelection(t *testing.T) {
	m := reviewManager(t, "codex")
	s := &session{Summary: Summary{ID: "chat", Native: "native", Cwd: t.TempDir(), Result: "last", Status: turn.Completed, Unread: true}}
	m.threads[s.ID] = s
	if r := m.handle(Request{Op: "list", Provider: m.provider}); r.Text != "" || r.HistoryState != "" {
		t.Fatal("dashboard exposed conversation details", r)
	}
	poll := Request{Op: "list", ID: s.ID, Provider: m.provider}
	if r := m.handle(poll); r.HistoryState != "available" {
		t.Fatal(r)
	}
	q := Request{Op: "load-history", ID: s.ID, Provider: m.provider}
	if m.handle(q).Error == "" {
		t.Fatal("loaded without permission to save")
	}
	before := s.Summary
	release := make(chan struct{})
	m.Lock()
	m.loadHistory(s, func(ctx context.Context, cwd, native string) (string, error) {
		if cwd != before.Cwd || native != before.Native {
			t.Error("wrong history source")
		}
		select {
		case <-release:
			return "saved answer", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	m.Unlock()
	q.History = true
	for _, req := range []Request{q, poll} {
		if got := m.handle(req); got.HistoryState != "loading" || got.Text != "" || got.Error != "" {
			t.Fatal("concurrent read did not observe the pending import", got)
		}
	}
	if r := m.handle(Request{Op: "send", ID: s.ID, Provider: m.provider, Prompt: "early", History: true}); !strings.Contains(r.Error, "loading") {
		t.Fatal("reply overtook the current history read", r)
	}
	close(release)
	m.turns.Wait()
	if got := m.handle(q); got.Text != "saved answer" || got.HistoryState != "" || s.Summary != before || len(s.runs) != 0 {
		t.Fatal("loading changed thread metadata or repeated a read", got)
	}
	s.appendText("\nnext reply", true)
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	restored, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	if got := restored.handle(poll); got.Text != "saved answer\nnext reply" || got.HistoryState != "" {
		t.Fatal("restored the wrong history", got)
	}
}

func TestHistorySelectionGuards(t *testing.T) {
	s := session{Summary: Summary{Native: "native"}}
	for _, restrict := range []func(*session){
		func(s *session) { s.Native = "" },
		func(s *session) { s.Driver = "claude-code" },
		func(s *session) { s.ParentID = "parent" },
		func(s *session) { s.ReviewID = "review" },
		func(s *session) { s.TaskID = "task" },
		func(s *session) { s.ExternalGrant = "foreign" },
		func(s *session) { s.Transferred = true },
		func(s *session) { s.Run = "running" },
		func(s *session) { s.text.restored = "newer" },
	} {
		other := s
		restrict(&other)
		if other.canLoadHistory("codex") {
			t.Fatalf("history must stay isolated: %+v", other.Summary)
		}
	}
}

func TestHistorySelectionRechecks(t *testing.T) {
	for _, scenario := range []string{"new text", "purge", "policy", "directory", "empty"} {
		t.Run(scenario, func(t *testing.T) {
			m := reviewManager(t, "codex")
			s := &session{Summary: Summary{ID: "chat", Native: "native", Cwd: t.TempDir()}}
			m.threads[s.ID] = s
			m.Lock()
			m.loadHistory(s, func(context.Context, string, string) (string, error) {
				if scenario == "empty" {
					return "", nil
				}
				return "stale", nil
			})
			switch scenario {
			case "new text":
				s.appendText("new", true)
			case "purge":
				s.Native = ""
			case "policy":
				if err := os.WriteFile(filepath.Join(m.stateRoot(), "policy.json"), []byte(`{"DisableHistory":true}`), 0600); err != nil {
					t.Error(err)
				}
			case "directory":
				s.cwdID = "changed"
			}
			m.Unlock()
			m.turns.Wait()
			r := m.handle(Request{Op: "list", ID: s.ID, Provider: m.provider})
			if m.revision != 0 || strings.Contains(r.Text, "stale") || scenario == "new text" && r.Text != "new" ||
				scenario == "empty" && r.HistoryState != "empty" {
				t.Fatal("late or empty history was applied", r)
			}
		})
	}
}

func TestHistorySelectionAfterPrivateTurn(t *testing.T) {
	installCodexFixture(t)
	m := reviewManager(t, "codex")
	a := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "finish before ack", History: false})
	complete(t, m, a.ID, a.RunID)
	restarted, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.close()
	r := restarted.handle(Request{Op: "load-history", Provider: m.provider, ID: a.ID, History: true})
	if r.Text != "" || r.HistoryState != "" || r.Error != "" || r.Threads[0].Native == "" {
		t.Fatal("a previously private turn could be imported", r)
	}
}
