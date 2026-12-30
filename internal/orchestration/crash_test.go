package orchestration

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func killAt(t *testing.T, selected, stage string) {
	t.Helper()
	if selected != stage {
		return
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	t.Fatal("SIGKILL not delivered")
}

// Use the same transactional entry points as the live coordinator. Kill a
// separate process with the database, listener and locks still open.
func TestCoordinatorCrashWindows(t *testing.T) {
	q := proposal(t, "same request across every restart")
	if stage := os.Getenv("MIMORI_CRASH_WINDOW"); stage != "" {
		root, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if stage == "before-commit" {
			db, err := open(root, true)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = applyOne(tx, q, Review{}); err != nil {
				t.Fatal(err)
			}
			killAt(t, stage, "before-commit")
		}
		c := New(root)
		r := must(t, c, q)
		killAt(t, stage, "committed")
		r = must(t, c, Change{Action: Start, Review: r})
		killAt(t, stage, "launch-claimed")
		r = must(t, c, Change{Action: Attach, Review: r, Native: "worker"})
		killAt(t, stage, "launched")
		r = must(t, c, Change{Action: Finish, Review: r, State: Completed})
		killAt(t, stage, "result")
		r = must(t, c, Change{Action: Resume, Review: r})
		killAt(t, stage, "reserved")
		must(t, c, Change{Action: Confirm, Review: r})
		killAt(t, stage, "confirmed")
		t.Fatal("unexpected stage")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		stage           string
		original, final State
		delivery        Delivery
		commands        int
	}{
		{"before-commit", "", "", "", 0},
		{"committed", Accepted, NeedsInput, Held, 1},
		{"launch-claimed", Starting, Unknown, Held, 1},
		{"launched", Running, Unknown, Held, 1},
		{"result", Completed, Completed, Held, 2},
		{"reserved", Completed, Completed, Unconfirmed, 2},
		{"confirmed", Completed, Completed, Delivered, 2},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			root := private(t)
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestCoordinatorCrashWindows$")
			cmd.Dir = root
			cmd.Env = []string{"MIMORI_CRASH_WINDOW=" + tc.stage, "GORACE=atexit_sleep_ms=0"}
			if b, e := cmd.CombinedOutput(); e == nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatal(e, string(b))
			}
			var recovered Review
			for i := range 3 {
				items, err := List(root, "codex")
				if err != nil {
					t.Fatal(err)
				}
				if tc.stage == "before-commit" {
					if len(items) != 0 {
						t.Fatal("exposed uncommitted request")
					}
					db, err := open(root, false)
					if err != nil {
						t.Fatal(err)
					}
					for _, table := range []string{"reviews", "events", "commands"} {
						count(t, db, table, 0)
					}
					db.Close()
					continue
				}
				if len(items) != 1 || i == 0 && items[0].State != tc.original {
					t.Fatal(items)
				}
				c := New(root)
				r := must(t, c, q)
				if r != items[0] {
					t.Fatal("same request created another attempt")
				}
				if r.Lost() != r {
					r = must(t, c, Change{Action: Recover, Review: r})
				}
				if r.State != tc.final || r.Delivery != tc.delivery || i != 0 && r != recovered {
					t.Fatal(i, r)
				}
				if _, err = c.Apply(Change{Action: Start, Review: r}); err == nil {
					t.Fatal("repeated launch")
				}
				if _, err = c.Apply(Change{Action: Resume, Review: r}); err == nil {
					t.Fatal("repeated notification")
				}
				recovered = r
				count(t, c.db, "reviews", 1)
				count(t, c.db, "commands", tc.commands)
				if tc.commands == 2 {
					var status string
					if e := c.db.QueryRow("SELECT status FROM commands WHERE kind='deliver'").Scan(&status); e != nil || status != string(tc.delivery) {
						t.Fatal(status, e)
					}
				}
				c.Close()
			}
		})
	}
}

func TestFullDatabaseCannotLeaveACommandWithoutAReceipt(t *testing.T) {
	root := private(t)
	db, err := open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var pages int
	if err = db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(fmt.Sprintf("PRAGMA max_page_count=%d", pages)); err != nil {
		t.Fatal(err)
	}
	q := proposal(t, "must be accepted exactly once").WithAssignment(Assignment{Title: strings.Repeat("a", 64000)}, 2)
	if _, err = apply(db, q); err == nil || !strings.Contains(strings.ToLower(err.Error()), "full") {
		t.Fatal("expected SQLITE_FULL", err)
	}
	for _, table := range []string{"reviews", "commands", "events"} {
		count(t, db, table, 0)
	}
	if _, err = db.Exec("PRAGMA max_page_count=1024"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = apply(db, q); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"reviews", "commands", "events"} {
			count(t, db, table, 1)
		}
	}
}
