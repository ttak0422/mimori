package orchestration

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func private(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func proposal(t *testing.T, task string) Change {
	t.Helper()
	o := Owner{Provider: "codex", Project: "dev:inode", Native: "native", Parent: turn.Key{Thread: "parent", Turn: "turn", Connection: "conn"}}
	c, err := NewReview(o, "private-token", task, "m", "high", true)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func must(t *testing.T, c *Coordinator, q Change) Review {
	t.Helper()
	r, err := c.Apply(q)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func count(t *testing.T, db *sql.DB, table string, n int) {
	t.Helper()
	var got int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&got); err != nil || got != n {
		t.Fatalf("%s: have %d, want %d (%v)", table, got, n, err)
	}
}

func TestConcurrentAdmissionHandoffAndPrivacy(t *testing.T) {
	dir := private(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	a, b := New(dir), New(alias)
	defer a.Close()
	defer b.Close()
	q := proposal(t, "private-review-task")
	var wg sync.WaitGroup
	var results [16]Review
	for i := range results {
		wg.Go(func() {
			r, err := []*Coordinator{a, b}[i%2].Apply(q)
			if err != nil {
				t.Error(err)
			}
			results[i] = r
		})
	}
	wg.Wait()
	original := results[0]
	for _, r := range results {
		if original != r || r.State != Accepted {
			t.Fatalf("different receipt: %+v", r)
		}
	}
	if (a.db != nil) == (b.db != nil) {
		t.Fatal("expected one owner")
	}
	if a.db == nil {
		a, b = b, a
	}
	count(t, a.db, "reviews", 1)
	count(t, a.db, "events", 1)
	count(t, a.db, "commands", 1)
	if _, err := b.Apply(proposal(t, "changed")); err == nil {
		t.Fatal("conflicting request accepted")
	}
	other := q
	other.Request[0] ^= 1
	if _, err := b.Apply(other); err == nil {
		t.Fatal("second review accepted for one parent turn")
	}
	a.Close()
	if got := must(t, b, q); got != original || b.db == nil {
		t.Fatal("receipt lost at handoff")
	}
	if list, err := List(dir, "claude-code"); err != nil || len(list) != 0 {
		t.Fatalf("wrong provider: %+v %v", list, err)
	}
	if list, err := List(alias, "codex"); err != nil || len(list) != 1 || list[0] != original {
		t.Fatalf("receipt not readable: %+v %v", list, err)
	}
	b.Close()
	for _, name := range []string{database, database + "-journal", database + "-wal"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && (name == database || !os.IsNotExist(err)) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("private-review-task")) || bytes.Contains(data, []byte("private-token")) {
			t.Fatal("private body persisted")
		}
	}
}

func TestAdmissionRollsBackWithOutbox(t *testing.T) {
	dir := private(t)
	db, err := open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TRIGGER fail BEFORE INSERT ON commands BEGIN SELECT RAISE(ABORT,'injected failure'); END"); err != nil {
		t.Fatal(err)
	}
	q := proposal(t, "task")
	if _, err = apply(db, q); err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, table := range []string{"reviews", "events", "commands"} {
		count(t, db, table, 0)
	}
	if _, err = db.Exec("DROP TRIGGER fail"); err != nil {
		t.Fatal(err)
	}
	if _, err = apply(db, q); err != nil {
		t.Fatal(err)
	}
}

func TestGuardedTransitionsAndRecovery(t *testing.T) {
	for _, point := range []Action{Accept, Start, Attach, Wait, Finish, Resume} {
		t.Run(string(point), func(t *testing.T) {
			dir := private(t)
			c := New(dir)
			defer c.Close()
			q := proposal(t, "task")
			r := must(t, c, q)
			for _, action := range []Action{Accept, Start, Attach, Wait, Continue, Finish, Resume} {
				if action != Accept {
					next := Change{Action: action, Review: r, Native: "reviewer", State: Completed}
					r = must(t, c, next)
					if _, err := c.Apply(next); err == nil {
						t.Fatal("replayed transition accepted")
					}
				}
				if action == point {
					break
				}
			}
			c.Close()
			after := New(dir)
			defer after.Close()
			if got := must(t, after, q); got != r {
				t.Fatal("receipt changed on restart")
			}
			lost := r.Lost()
			reconciled := must(t, after, Change{Action: Recover, Review: r})
			lost.Version++
			if lost != reconciled || lost.Active() || lost.Delivery == Ready {
				t.Fatalf("unsafe recovery: %+v", reconciled)
			}
			if point == Accept && lost.State != NeedsInput || point == Start && lost.State != Unknown || point == Resume && lost.Delivery != Unconfirmed {
				t.Fatal("recovery lost uncertainty")
			}
			if _, err := after.Apply(Change{Action: Start, Review: reconciled}); err == nil {
				t.Fatal("restarted an uncertain command")
			}
			count(t, after.db, "events", reconciled.Version)
		})
	}
}

func TestOnlyOneResultConsumer(t *testing.T) {
	dir := private(t)
	c, d := New(dir), New(dir)
	defer c.Close()
	defer d.Close()
	r := must(t, c, proposal(t, "task"))
	r = must(t, c, Change{Action: Start, Review: r})
	forged := r
	forged.Owner.Parent.Connection = "stale"
	if _, err := d.Apply(Change{Action: Attach, Review: forged, Native: "child"}); err == nil {
		t.Fatal("stale connection")
	}
	r = must(t, d, Change{Action: Attach, Review: r, Native: "child"})
	r = must(t, c, Change{Action: Finish, Review: r, State: Completed, ActualModel: "m2"})
	var wg sync.WaitGroup
	results := make(chan Review, 2)
	for i, op := range []Action{Collect, Resume} {
		wg.Go(func() {
			if got, err := []*Coordinator{c, d}[i].Apply(Change{Action: op, Review: r}); err == nil {
				results <- got
			}
		})
	}
	wg.Wait()
	if len(results) != 1 {
		t.Fatalf("consumers: %d", len(results))
	}
	winner := <-results
	if winner.Delivery == Resuming {
		winner = must(t, d, Change{Action: Confirm, Review: winner})
	}
	if (winner.Delivery != Delivered && winner.Delivery != Collected) || winner.ActualModel != "m2" || winner.Model != "m" {
		t.Fatalf("incorrect delivery: %+v", winner)
	}
	count(t, c.db, "commands", 2)
}

func TestReadOnlyAndVersion(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	if list, err := List(dir, "codex"); err != nil || len(list) > 0 {
		t.Fatal(list, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("created state on list")
	}
	dir = private(t)
	db, err := open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("PRAGMA user_version=99"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	c := New(dir)
	defer c.Close()
	if _, err = c.Apply(proposal(t, "task")); err == nil {
		t.Fatal("wrote to newer version")
	}
	if _, err = List(dir, "codex"); err == nil {
		t.Fatal("read incompatible version")
	}
}

func TestMissingOrConsumedCommandPreventsDispatch(t *testing.T) {
	for _, op := range []Action{Start, Resume, Collect} {
		t.Run(string(op), func(t *testing.T) {
			dir := private(t)
			c := New(dir)
			defer c.Close()
			q := proposal(t, "task")
			r := must(t, c, q)
			if op != Start {
				r = must(t, c, Change{Action: Start, Review: r})
				r = must(t, c, Change{Action: Finish, Review: r, State: Failed})
			}
			if _, err := c.db.Exec("DELETE FROM commands"); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Apply(Change{Action: op, Review: r}); err == nil {
				t.Fatal("dispatched without a command")
			}
			if got := must(t, c, q); got != r {
				t.Fatal("receipt changed despite rollback")
			}
			count(t, c.db, "events", r.Version)
		})
	}
}

func TestFailedLaunchBeforeNativeID(t *testing.T) {
	c := New(private(t))
	defer c.Close()
	r := must(t, c, proposal(t, "task"))
	r = must(t, c, Change{Action: Start, Review: r})
	r = must(t, c, Change{Action: Finish, Review: r, State: Failed})
	r = must(t, c, Change{Action: Recover, Review: r})
	if r.Native != "" || r.Delivery != Held {
		t.Fatal("failure lost", r)
	}
}

func TestReviewScopeAcrossStateRootsAndProviders(t *testing.T) {
	a, b := New(private(t)), New(private(t))
	defer a.Close()
	defer b.Close()
	q := proposal(t, "same")
	one, two := must(t, a, q), must(t, b, q)
	if one.Environment == two.Environment || one.ID == two.ID {
		t.Fatal("two environments shared a receipt")
	}
	if _, err := b.Apply(Change{Action: Start, Review: one}); err == nil {
		t.Fatal("wrong environment accepted a claim")
	}
	owner := q.Review.Owner
	owner.Provider = "claude-code"
	other, err := NewReview(owner, "private-token", "same", "m", "high", true)
	if err != nil {
		t.Fatal(err)
	}
	three := must(t, a, other)
	if one.Environment != three.Environment || one.ID == three.ID || one.Child == three.Child {
		t.Fatal("provider identities conflated")
	}
}

func TestLostReplyAndAbruptExit(t *testing.T) {
	q := proposal(t, "single launch")
	if os.Getenv("MIMORI_TEST_REVIEW_CRASH") == "1" {
		root, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		c := New(root)
		r := must(t, c, q)
		// Disconnect after sending a claim but before reading its receipt.
		conn, err := net.DialTimeout("unix", filepath.Join(state.SocketDir(root), "reviews.sock"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.NewEncoder(conn).Encode(request{protocol, Change{Action: Start, Review: r}}); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			items, err := List(root, "codex")
			if err != nil {
				t.Fatal(err)
			}
			if len(items) == 1 && items[0].State == Starting {
				// Simulate an owner disappearing without Close or socket cleanup.
				os.Exit(23)
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("launch claim was not persisted")
	}
	root := private(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestLostReplyAndAbruptExit$")
	cmd.Dir = root
	cmd.Env = []string{"MIMORI_TEST_REVIEW_CRASH=1", "GORACE=atexit_sleep_ms=0"}
	if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 23 {
		t.Fatalf("expected simulated crash: %v %s", err, out)
	}
	c := New(root)
	defer c.Close()
	got := must(t, c, q)
	if got.State != Starting || got.Version != 2 {
		t.Fatal("lost claim", got)
	}
	if _, err = c.Apply(Change{Action: Start, Review: got}); err == nil {
		t.Fatal("repeated a launch after losing the reply")
	}
	after := must(t, c, Change{Action: Recover, Review: got})
	if after.State != Unknown || after.Delivery != Held {
		t.Fatal("ambiguous launch replayed", after)
	}
	count(t, c.db, "reviews", 1)
	count(t, c.db, "commands", 1)
	count(t, c.db, "events", 3)
}
