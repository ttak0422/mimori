package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ttak0422/mimori/v2/internal/state"
)

func TestProjectChangeRetainsNameAndSupportsExplicitClearing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	change := func(action string, req Request) Registry {
		t.Helper()
		reg, err := Change(t.Context(), root, action, req)
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}
	target, instance, model, effort, clear := "codex", "private", "current", "high", ""
	change("instance", Request{Instance: Instance{ID: instance, Provider: target, Models: []string{model}, Tools: map[string]bool{"mimori_call": false}}})
	current := change("defaults", Request{Settings: Settings{Target: &target, Instance: &instance, Model: &model, Effort: &effort, Tools: map[string]bool{"no": false}}})
	req := Request{ID: "example", Name: "名前を維持", Paths: []string{filepath.Join(t.TempDir(), "folder")}, Revision: current.Revision, Settings: Settings{Tools: map[string]bool{"no": true}}}
	lock, err := state.Lock(filepath.Join(root, "projects.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Change(t.Context(), root, "create", req); err == nil {
		t.Fatal("ignored registration lock")
	}
	lock.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Change(ctx, root, "create", req); err == nil {
		t.Fatal("ignored cancellation")
	}
	if _, err := os.Stat(req.Paths[0]); !os.IsNotExist(err) {
		t.Fatal("created a stray project folder")
	}
	reg := change("create", req)
	first, _ := reg.Find(req.ID)
	data, err := reg.Effective(req.ID)
	if err != nil || data.Tools["no"] || *data.Effort != "high" || *data.Instance != instance || reg.Check(req.ID, instance, target, model, "mimori_call") == nil {
		t.Fatal(data, err)
	}
	newPath := t.TempDir()
	reg = change("update", Request{ID: req.ID, Folders: []string{newPath}, Settings: Settings{Model: &clear}})
	p, err := reg.Find(req.ID)
	if err != nil || p.Name != req.Name || p.Registration == first.Registration {
		t.Fatal("lost title or retained stale authority", p)
	}
	data, err = reg.Effective(req.ID)
	if err != nil || data.Effort != nil || data.Model == nil || *data.Model != "" {
		t.Fatal(data, err)
	}
	if _, err := Change(t.Context(), root, "unregister", Request{ID: req.ID, Revision: current.Revision}); err == nil {
		t.Fatal("accepted stale revision")
	}
	change("unregister", Request{ID: req.ID, Revision: reg.Revision})
	for _, dir := range []string{req.Paths[0], newPath} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatal(err)
		}
	}
}
func TestProviderFiltersAndCorruptRegistryFailClosed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	for _, models := range [][]string{{""}, {"-flag"}, {"space here"}, {"x", "x"}} {
		if _, err := Change(t.Context(), root, "instance", Request{Instance: Instance{ID: "one", Provider: "codex", Models: models}}); err == nil {
			t.Fatal(models)
		}
	}
	r, err := Change(t.Context(), root, "instance", Request{Instance: Instance{ID: "one", Provider: "codex", Models: []string{}}})
	if err != nil || r.Check("", "one", "codex", "any", "") == nil {
		t.Fatal(err)
	}
	r, err = Read(root)
	if err != nil || r.Check("", "one", "codex", "any", "") == nil {
		t.Fatal("empty filter became unlimited", err)
	}
	r.Instances = append(r.Instances, r.Instances[0])
	if err = state.WriteJSON(filepath.Join(root, "projects.json"), r); err != nil {
		t.Fatal(err)
	}
	if _, err = Read(root); err == nil {
		t.Fatal("duplicate instance was silently selected")
	}
}
