package work

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

func TestWorkReferences(t *testing.T) {
	ctx, root := t.Context(), filepath.Join(t.TempDir(), "state")
	start := Change{Action: "start", Project: "app", Text: "login"}
	// Existing databases use these exact bytes for idempotent retries.
	if got, _ := json.Marshal(start); string(got) != `{"Action":"start","ID":"","Project":"app","Text":"login","Task":"","Provider":"","Session":""}` {
		t.Fatalf("changed request encoding: %s", got)
	}
	w, err := Apply(ctx, root, start, "request")
	if err != nil {
		t.Fatal(err)
	}
	a := resource.Reference{Source: "track", Target: "47", Vault: "/notes/a", Title: "Design"}
	b := a
	b.Vault = "/notes/b"
	c := resource.Reference{Source: "github-pr", Target: "https://github.com/org/repo/pull/43"}
	change := func(action string, ref resource.Reference, token string, fail bool) Work {
		t.Helper()
		got, err := Apply(ctx, root, Change{Action: action, ID: w.ID, Reference: &ref}, token)
		if (err != nil) != fail {
			t.Fatalf("unexpected %s %v: %v", action, ref, err)
		}
		return got
	}
	change("attach", a, "a", false)
	change("attach", b, "b", false)
	change("attach", c, "c", false)
	change("attach", b, "a", true)
	renamed := a
	renamed.Title = "New title"
	change("attach", renamed, "", true)
	if got := change("detach", renamed, "remove", false); len(got.References) != 2 || got.References[0] != b || got.References[1] != c {
		t.Fatalf("wrong removal: %+v", got)
	}
	change("detach", a, "", true)
	change("attach", resource.Reference{Source: "github-pr", Target: "https://token@github.com/a/b/pull/3"}, "", true)
	change("attach", resource.Reference{Source: "track", Target: "47"}, "", true)
	if _, err := Apply(ctx, root, Change{Action: "complete", ID: w.ID}, ""); err != nil {
		t.Fatal(err)
	}
	change("detach", b, "", true)
	if got := change("attach", a, "a", false); got.Status != "completed" || len(got.References) != 2 {
		t.Fatal(got)
	}
	rows, err := List(ctx, root, "app", 20)
	if err != nil || len(rows) != 1 || len(rows[0].References) != 2 || rows[0].References[0] != b || len(rows[0].Sessions) != 0 {
		t.Fatal(rows, err)
	}
	if log, err := History(ctx, root, w.ID); err != nil || len(log) != 6 || log[4].Kind != "detach" {
		t.Fatal(log, err)
	}
}

func TestOlderWriterKeepsReferences(t *testing.T) {
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "state")
	w, err := Apply(ctx, dir, Change{Action: "start", Project: "p", Text: "test"}, "")
	if err != nil {
		t.Fatal(err)
	}
	ref := resource.Reference{Source: "track", Target: "12", Vault: "/vault"}
	db, err := open(dir, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, action := range []string{"attach", "detach"} {
		if _, err = Apply(ctx, dir, Change{Action: action, ID: w.ID, Reference: &ref}, ""); err != nil {
			t.Fatal(err)
		}
		// A pre-context version writes the snapshot without this field.
		if _, err = db.Exec("UPDATE works SET snapshot=json_remove(snapshot,'$.references')"); err != nil {
			t.Fatal(err)
		}
		list, err := List(ctx, dir, "", 20)
		if err != nil || len(list) != 1 || list[0].References == nil || (len(list[0].References) == 1) != (action == "attach") {
			t.Fatal(action, list, err)
		}
	}
}
