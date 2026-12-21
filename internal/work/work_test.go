package work

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestProgress(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	apply := func(c Change, key string) Work {
		t.Helper()
		w, err := Apply(ctx, dir, c, key)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	start := Change{Action: "start", Project: "p", Text: "調査"}
	w := apply(start, "start")
	if w.ID == "" || apply(start, "start").ID != w.ID {
		t.Fatal("duplicate start")
	}
	add := Change{Action: "add", ID: w.ID, Text: "test"}
	if _, err := Apply(ctx, dir, add, "start"); err == nil {
		t.Fatal("token conflict")
	}
	apply(add, "task")
	if _, err := Apply(ctx, dir, Change{ID: w.ID, Action: "complete"}, ""); err == nil {
		t.Fatal("unfinished")
	}
	apply(Change{Action: "done", ID: w.ID, Task: "1"}, "")
	link := Change{Action: "link", ID: w.ID, Provider: "codex", Session: "s"}
	apply(link, "")
	if _, err := Apply(ctx, dir, link, ""); err == nil {
		t.Fatal("accepted duplicate link")
	}
	apply(Change{Action: "block", ID: w.ID, Text: "確認待ち"}, "")
	apply(Change{Action: "start", Project: "other", Text: "separate"}, "")
	apply(Change{Action: "start", Project: "p", Text: "another"}, "")
	list, err := List(ctx, dir, "p", 20)
	if err != nil || len(list) != 2 || list[0].ID != w.ID || list[0].Status != "blocked" || !list[0].Tasks[0].Done || list[0].Sessions[0].ID != "s" {
		t.Fatalf("%+v %v", list, err)
	}
	apply(Change{Action: "resume", ID: w.ID}, "")
	apply(Change{Action: "report", ID: w.ID, Text: "ok"}, "")
	done := apply(Change{Action: "complete", ID: w.ID}, "")
	if _, err := Apply(ctx, dir, add, ""); err == nil {
		t.Fatal("edited completed work")
	}
	if retry := apply(add, "task"); retry.Status != "completed" || len(retry.Tasks) != 1 {
		t.Fatalf("retry lost subsequent changes: %+v", retry)
	}
	history, err := History(ctx, dir, w.ID)
	if err != nil || len(history) != 8 || len(done.Recent) != 5 || done.Recent[0] != history[7] {
		t.Fatal(history, err)
	}
	list, err = List(ctx, dir, "", 1)
	if err != nil || len(list) != 1 || list[0].Title != "another" {
		t.Fatal("expected newest active work first", list, err)
	}
	if resumed := apply(Change{Action: "resume", ID: w.ID}, ""); resumed.Status != "active" {
		t.Fatal(resumed)
	}
}

func TestConcurrent(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	w, err := Apply(ctx, dir, Change{Action: "start", Project: "p", Text: "a"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			_, err := Apply(ctx, dir, Change{Action: "add", ID: w.ID, Text: fmt.Sprint(i)}, "")
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	list, err := List(ctx, dir, "", 20)
	if err != nil || len(list) != 1 || len(list[0].Tasks) != 8 {
		t.Fatal(list, err)
	}
}

func TestConcurrentRetry(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			_, err := Apply(ctx, dir, Change{Action: "start", Project: "p", Text: "a"}, "same-request")
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	list, err := List(ctx, dir, "", -1)
	if err != nil || len(list) != 1 || len(list[0].Recent) != 1 {
		t.Fatal(list, err)
	}
}

func TestPrivateStorage(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "space #?% + 日本語")
	if _, err := History(ctx, dir, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := Apply(ctx, dir, Change{Action: "resume", ID: "missing"}, ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for _, title := range []string{" ", "line\nbreak", "\xff", strings.Repeat("あ", 342)} {
		if _, err := Apply(ctx, dir, Change{Action: "start", Project: "p", Text: title}, ""); err == nil {
			t.Fatal("accepted invalid title")
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected initialization: %v", err)
	}
	alias := dir + "-alias"
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := List(ctx, alias, "", -1); err == nil {
		t.Fatal("treated a broken state alias as an empty list")
	}
	start := Change{Action: "start", Project: "p", Text: "a"}
	if _, err := Apply(ctx, dir, start, ""); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "work.db")
	for name, perm := range map[string]os.FileMode{dir: 0700, file: 0600} {
		if st, err := os.Stat(name); err != nil || st.Mode().Perm() != perm {
			t.Fatal(name, st, err)
		}
		if err := os.Chmod(name, perm|0044); err != nil {
			t.Fatal(err)
		}
		if _, err := List(ctx, dir, "", -1); err == nil {
			t.Fatal("read non-private state", name)
		}
		if _, err := Apply(ctx, dir, start, ""); err == nil {
			t.Fatal("wrote non-private state", name)
		}
		if err := os.Chmod(name, perm); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(file, file+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file+".bak", file); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ctx, dir, start, ""); err == nil {
		t.Fatal("followed a database symlink")
	}
}

func TestInconsistentSnapshot(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	w, err := Apply(ctx, dir, Change{Action: "start", Project: "p", Text: "a"}, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := open(dir, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE works SET snapshot=json_remove(snapshot,'$.tasks')"); err != nil {
		t.Fatal(err)
	}
	if list, err := List(ctx, dir, "", -1); err == nil || list != nil {
		t.Fatal("returned damaged work", list, err)
	}
	if _, err := Apply(ctx, dir, Change{Action: "complete", ID: w.ID}, ""); err == nil {
		t.Fatal("completed work with missing task data")
	}
	if history, err := History(ctx, dir, w.ID); err != nil || len(history) != 1 {
		t.Fatal(history, err)
	}
}
