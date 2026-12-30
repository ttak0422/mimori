package runtime

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestContextBudgetPreservesPublicInstructionsAndLatestAnswer(t *testing.T) {
	const hidden = "must never be quoted"
	s := &session{}
	for i := range 20 {
		r := RunRecord{ID: uid(), Status: turn.Completed, Ended: 1, Saved: true, Input: "お願い" + strings.Repeat("中", 200), Answer: strings.Repeat("作業", 500), Activities: []Activity{{Text: hidden}}}
		if i == 0 {
			r.Input = "最初の依頼" + strings.Repeat("長い", 700) + "制約を守る"
		}
		if i == 1 {
			r.Saved = false
			r.Input = hidden
		}
		if i == 2 {
			r.Superseded = true
			r.Answer = hidden
		}
		if i == 3 {
			r.Status = turn.Failed
			r.Failure = hidden
			r.Answer = hidden
		}
		if i == 19 {
			r.Input = "最新"
			r.Answer = "結果" + strings.Repeat("引用\\\" < & >", 2000) + "未解決の問題"
		}
		s.runs = append(s.runs, r)
	}
	last := s.runs[19].ID
	for _, limit := range []int{256, 369, 512, 1024, 4096, 16384, 48000} {
		v, err := excerpt(s, last, limit, true)
		if err != nil || len(v) > limit || strings.Contains(v, hidden) || !utf8.ValidString(v) || !strings.HasPrefix(v, contextMissing) {
			t.Fatal(limit, len(v), err)
		}
		for _, line := range strings.Split(strings.TrimPrefix(v, contextMissing), "\n") {
			var record publicPair
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatal(limit, err)
			}
		}
		if limit >= 1024 {
			for _, want := range []string{"最初の依頼", "制約を守る", "最新", "未解決の問題"} {
				if !strings.Contains(v, want) {
					t.Fatal(limit, want, v)
				}
			}
		}
	}
	prompt := strings.Repeat("新", 21500)
	n, err := contextBudget(prompt, 48000)
	if err != nil || len(prompt)+len(contextHeading)+n > 65536 {
		t.Fatal(n, err)
	}
	if _, e := contextBudget(strings.Repeat("x", 65500), 1024); e == nil {
		t.Fatal("silently omitted the entire context")
	}
}

func TestPurgeDropsSessionAndGoal(t *testing.T) {
	m := claudeFixture(t)
	first := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "old private material", History: true})
	complete(t, m, first.ID, first.RunID)
	m.Lock()
	s := m.threads[first.ID]
	s.goal = &Goal{ID: "current", State: "paused", Condition: "old private material"}
	m.Unlock()
	issue(t, m, "purge", first.ID, Request{Options: Options{Expected: first.RunID}})
	m.Lock()
	if s.Native != "" || s.goal != nil || s.claude != nil || !s.WaitingStart || strings.Contains(string(raw(s.persistent())), "old private material") {
		m.Unlock()
		t.Fatal("purged context still resumable")
	}
	m.Unlock()
}
func TestRateLimitOnlyPausesSpecificInstance(t *testing.T) {
	m := claudeFixture(t)
	spec := project.Instance{Provider: m.provider, ID: "analyst"}
	if _, err := project.Change(t.Context(), m.stateRoot(), "instance", project.Request{Instance: spec}); err != nil {
		t.Fatal(err)
	}
	s := Summary{Driver: m.provider, Instance: spec.ID}
	m.recordLimit(&run{manager: m, s: &session{Summary: s}}, errors.New("rate limit"))
	if _, err := m.authorize(s, false); err == nil {
		t.Fatal("limit ignored")
	}
	if _, err := m.authorize(Summary{Driver: m.provider}, false); err != nil {
		t.Fatal("other instance paused", err)
	}
	if res := control(m, "capabilities", "", Request{Options: Options{Instance: s.Instance}}); res.Capabilities == nil || res.Capabilities.RetryAt <= time.Now().UnixMilli() {
		t.Fatal(res)
	}
	if control(m, "resume-provider", "", Request{}).Error == "" {
		t.Fatal("unscoped manual resume")
	}
	issue(t, m, "resume-provider", "", Request{Options: Options{Instance: s.Instance}})
	if _, err := m.authorize(s, false); err != nil {
		t.Fatal(err)
	}
}
