package work

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

func TestDelegationAndVaultReferences(t *testing.T) {
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "state")
	w, err := Apply(ctx, dir, Change{Action: "start", Project: "mimori", Text: "review"}, "")
	if err != nil {
		t.Fatal(err)
	}
	update := func(c Change, ok bool) {
		t.Helper()
		c.ID = w.ID
		next, e := Apply(ctx, dir, c, "")
		if (e == nil) != ok {
			t.Fatal(c, e)
		}
		if ok {
			w = next
		}
	}
	update(Change{Action: "add", Text: "read the report"}, true)
	a := resource.Reference{Source: "delegation", Target: "codex/" + strings.Repeat("a", 32) + "/" + strings.Repeat("b", 32), Title: "my test"}
	update(Change{Action: "attach", Reference: &a}, true)
	update(Change{Action: "attach", Reference: &a}, false)
	other := a
	other.Target = "claude-code/" + strings.TrimPrefix(a.Target, "codex/")
	update(Change{Action: "attach", Reference: &other}, true)
	malformed := a
	malformed.Target = "codex/../" + strings.Repeat("b", 32)
	update(Change{Action: "attach", Reference: &malformed}, false)
	for _, v := range []string{"/one", "/two"} {
		update(Change{Action: "attach", Reference: &resource.Reference{Source: "track", Vault: v, Target: "123"}}, true)
	}
	if len(w.References) != 4 || w.Tasks[0].Done {
		t.Fatal(w)
	}
	update(Change{Action: "detach", Reference: &a}, true)
	update(Change{Action: "detach", Reference: &a}, false)
	update(Change{Action: "done", Task: "1"}, true)
	update(Change{Action: "complete"}, true)
	update(Change{Action: "attach", Reference: &a}, false)
}
