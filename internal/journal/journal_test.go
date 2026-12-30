package journal

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAtomicAdmission(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	ctx, now := t.Context(), time.Now().UnixMilli()
	empty, e := Open(root, "workflows.db", false)
	if e != nil {
		t.Fatal(e)
	}
	if rows, err := empty.Read(ctx, now).List("test"); err != nil || len(rows) > 0 {
		t.Fatal(rows, err)
	}
	empty.Close()
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read made a directory")
	}
	s, e := Open(root, "workflows.db", true)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	abort := errors.New("abort")
	submit := func(fail bool) (bool, error) {
		var new bool
		e := s.Update(ctx, now, func(tx *Tx) error {
			id, duplicate, e := tx.Reserve("run", "start", "same", "test", ID())
			if e != nil || duplicate {
				return e
			}
			new = true
			if err := tx.Save(Object{Kind: "test", ID: id, Status: "queued", Due: now}, map[string]string{"ok": "yes"}, "accepted"); err != nil {
				return err
			}
			if fail {
				return abort
			}
			return nil
		})
		return new, e
	}
	if _, e = submit(true); !errors.Is(e, abort) {
		t.Fatal(e)
	}
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			new, e := submit(false)
			if e != nil {
				t.Error(e)
			}
			if new {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("accepted", count.Load())
	}
	if e = s.Update(ctx, now, func(tx *Tx) error { _, _, e := tx.Reserve("run", "start", "changed", "test", "x"); return e }); e == nil {
		t.Fatal("changed payload accepted")
	}
	tx := s.Read(ctx, now)
	rows, err := tx.Due(10)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if events, e := tx.Events(0, "", "", 10); e != nil || len(events) != 1 {
		t.Fatal(events, e)
	}
	var body map[string]string
	o, err := tx.Get("test", rows[0].ID, &body)
	if err != nil || body["ok"] != "yes" {
		t.Fatal(body, err)
	}
	if e = s.Update(ctx, now, func(t *Tx) error { return t.Delete(o, "done") }); e != nil {
		t.Fatal(e)
	}
	if e = s.Update(ctx, now, func(t *Tx) error { return t.Save(o, body, "revive") }); !errors.Is(e, Conflict) {
		t.Fatal(e)
	}
	if _, e = s.db.Exec("PRAGMA user_version=9"); e != nil {
		t.Fatal(e)
	}
	if _, e = submit(false); e == nil {
		t.Fatal("downgrade")
	}
}
