package work

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestCheckLifecycle(t *testing.T) {
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "state")
	w, err := Apply(ctx, dir, Change{Action: "start", Project: "editor", Text: "Board"}, "")
	if err != nil {
		t.Fatal(err)
	}
	act := func(c Change, token string, wantErr bool) {
		t.Helper()
		c.ID = w.ID
		next, err := Apply(ctx, dir, c, token)
		if (err != nil) != wantErr {
			t.Fatalf("%s: got %v", c.Action, err)
		}
		if err == nil {
			w = next
		}
	}
	seq := func() string { return strconv.FormatInt(w.Recent[0].Sequence, 10) }
	done := Change{Action: "done", Task: "1"}
	complete := Change{Action: "complete"}
	observe := func(value string) Change {
		return Change{Action: "verify", Task: "1", Observation: &Observation{After: value, By: "private source", Text: "private reproduction"}}
	}
	act(Change{Action: "link", Provider: "codex", Session: "one"}, "", false)
	act(Change{Action: "add", Text: "private task"}, "", false)
	act(observe("10"), "", true)
	act(done, "", false)
	expect := Change{Action: "expect", Task: "1", Goal: &Goal{Expect: "private criterion", Before: "300", AtMost: "200", Unit: "ms"}}
	act(expect, "goal", false)
	act(expect, "", true)
	if w.Tasks[0].Done {
		t.Fatal("new requirement left task done")
	}
	act(done, "", true)
	act(complete, "", true)
	board := func(want CheckCounts) {
		t.Helper()
		list, err := Board(ctx, dir, "editor")
		if err != nil || len(list) != 1 || list[0].Verification == nil || *list[0].Verification != want {
			t.Fatalf("board = %+v, %v", list, err)
		}
		out, _ := json.Marshal(list)
		if strings.Contains(string(out), "private") {
			t.Fatalf("leaked proof: %s", out)
		}
	}
	board(CheckCounts{Total: 1})
	measured := observe("220")
	measured.IfSeq = seq()
	act(measured, "trial1", false)
	act(measured, "trial1", false)
	act(measured, "stale", true)
	act(observe("199"), "trial1", true)
	act(done, "", true)
	board(CheckCounts{Total: 1, Failed: 1})
	act(observe("210"), "trial2", false)
	board(CheckCounts{Total: 1, Failed: 1, Repeated: 1})
	act(observe("200.0"), "trial3", false)
	if w.Tasks[0].Done || w.Checks["1"].Failures != 2 || w.Checks["1"].Attempts != 3 {
		t.Fatal("passing run closed task or erased failures", w)
	}
	board(CheckCounts{Total: 1, Passed: 1})
	act(complete, "", true)
	act(done, "", false)
	act(Change{Action: "verify", Task: "1", Observation: &Observation{Result: "unchecked", By: "local", Text: "no device"}}, "", false)
	if w.Tasks[0].Done {
		t.Fatal("unchecked still done")
	}
	board(CheckCounts{Total: 1})
	act(observe("198"), "trial4", false)
	act(done, "", false)
	act(observe("201"), "trial5", false)
	act(complete, "", true)
	old := observe("99")
	old.IfSeq = seq()
	act(Change{Action: "expect", Task: "1", Goal: &Goal{Expect: "private revised"}}, "goal2", false)
	if c := w.Checks["1"]; c.Latest != nil || c.Failures != 0 || w.Tasks[0].Done {
		t.Fatal(c)
	}
	act(old, "stale", true)
	act(observe("99"), "", true)
	act(Change{Action: "verify", Task: "1", Observation: &Observation{Result: "pass", By: "QA", Text: "checked on phone"}}, "phone", false)
	act(done, "", false)
	act(complete, "", false)
	act(measured, "trial1", false)
	if w.Status != "completed" || w.Checks["1"].Latest.By != "QA" {
		t.Fatal("retry rolled back", w)
	}
	act(observe("1"), "", true)
	log, err := History(ctx, dir, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var evidence []Verification
	for _, a := range log {
		if a.Verification != nil && a.Kind == "verify" {
			evidence = append(evidence, *a.Verification)
		}
	}
	if len(evidence) != 7 || evidence[0].Task != "1" || evidence[0].Check.AtMost != "200" || evidence[0].Check.Latest.After != "220" || evidence[0].Check.Latest.Result != "fail" || evidence[2].Check.Latest.Result != "pass" || evidence[6].Check.Expect != "private revised" {
		t.Fatal(evidence)
	}
}

func TestConcurrentEvidenceForOneSnapshot(t *testing.T) {
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "state")
	w, err := Apply(ctx, dir, Change{Action: "start", Project: "project", Text: "two tasks"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, goal := range []string{"keeps focus", "preserves the draft"} {
		w, err = Apply(ctx, dir, Change{ID: w.ID, Action: "expect", Goal: &Goal{Expect: goal}}, "")
		if err != nil {
			t.Fatal(err)
		}
	}
	first := Change{Action: "verify", ID: w.ID, Task: "1", IfSeq: strconv.FormatInt(w.Recent[0].Sequence, 10), Observation: &Observation{By: "editor 1", Result: "pass", Text: "uia-42"}}
	second := first
	second.Observation = &Observation{By: "editor 2", Result: "fail", Text: "uia-43"}
	for _, test := range []struct {
		changes []Change
		tokens  []string
		stale   int
	}{
		{[]Change{first, second}, []string{"one", "two"}, 1},
		{[]Change{first, first}, []string{"three", "three"}, 0},
	} {
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for i, change := range test.changes {
			change.IfSeq = strconv.FormatInt(w.Recent[0].Sequence, 10)
			wg.Go(func() {
				_, err := Apply(ctx, dir, change, test.tokens[i])
				errs <- err
			})
		}
		wg.Wait()
		close(errs)
		stale := 0
		for err := range errs {
			if err != nil {
				if !strings.Contains(err.Error(), "work changed") {
					t.Fatal(err)
				}
				stale++
			}
		}
		list, err := List(ctx, dir, "", -1)
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		if stale != test.stale || list[0].Checks["1"].Attempts != w.Checks["1"].Attempts+1 {
			t.Fatalf("stale=%d work=%+v", stale, list[0])
		}
		w = list[0]
	}
	events, err := VerificationHistory(ctx, dir, w.ID, "2")
	if err != nil || len(events) != 1 || events[0].Verification.Check.Expect != "preserves the draft" {
		t.Fatal(events, err)
	}
}

func TestCheckBounds(t *testing.T) {
	behavior := Goal{Expect: "checkout remains visible"}
	metric := Goal{Expect: "throughput", Unit: "req/s", Before: "0", AtLeast: "10000000000000000.01"}
	for _, bad := range []Goal{
		{}, {Expect: "a\nb"}, {Expect: "test", AtLeast: "10"},
		{Expect: "test", Unit: "ms", Before: "8", AtMost: "3", AtLeast: "5"},
		{Expect: "test", Unit: "ms", Before: "3ms", AtMost: "1"},
		{Expect: "test", Unit: "ms", Before: "1", AtMost: "2e15"},
	} {
		if err := bad.validate(); err == nil {
			t.Fatalf("accepted goal %+v", bad)
		}
	}
	for _, test := range []struct {
		g    Goal
		o    Observation
		want string
	}{
		{metric, Observation{After: "10000000000000000.009"}, "fail"},
		{metric, Observation{After: "10000000000000000.010"}, "pass"},
		{metric, Observation{Result: "pass"}, ""},
		{metric, Observation{After: "12", Result: "fail"}, ""},
		{metric, Observation{Result: "unchecked"}, "unchecked"},
		{behavior, Observation{Result: "pass"}, "pass"},
		{behavior, Observation{Result: "fail"}, "fail"},
		{behavior, Observation{Result: "ok"}, ""},
		{behavior, Observation{After: "0", Result: "pass"}, ""},
	} {
		got, err := test.g.outcome(test.o)
		if got != test.want || (err != nil) != (test.want == "") {
			t.Fatalf("%v: %s %v", test, got, err)
		}
	}
	for _, s := range []string{"", "NaN", "1e10", "5/6", "Inf", " 3", "2\n", strings.Repeat("3", 65)} {
		if _, ok := number(s); ok {
			t.Errorf("accepted value %q", s)
		}
	}
}

func TestChecksSurviveOldWritersAndRejectCorruption(t *testing.T) {
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "state")
	w, err := Apply(ctx, dir, Change{Action: "start", Project: "p", Text: "a"}, "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = Apply(ctx, dir, Change{Action: "expect", ID: w.ID, Goal: &Goal{Expect: "load", Before: "40", Unit: "ms", AtMost: "10"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := open(dir, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("UPDATE works SET snapshot=json_remove(snapshot,'$.checks')"); err == nil {
		t.Fatal("legacy write dropped a check")
	}
	if _, err = Apply(ctx, dir, Change{Action: "link", ID: w.ID, Provider: "codex", Session: "s"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = Apply(ctx, dir, Change{Action: "verify", ID: w.ID, Task: "1", Observation: &Observation{After: "22", By: "ci", Text: "run 27"}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE works SET snapshot=json_set(snapshot,'$.checks."1".latest.result','pass')`); err != nil {
		t.Fatal(err)
	}
	if _, err = List(ctx, dir, "", -1); err == nil {
		t.Fatal("reported a false pass")
	}
	if _, err = Board(ctx, dir, ""); err == nil {
		t.Fatal("board reported a false pass")
	}
	if _, err = Apply(ctx, dir, Change{Action: "done", ID: w.ID, Task: "1"}, ""); err == nil {
		t.Fatal("accepted false pass")
	}
}
