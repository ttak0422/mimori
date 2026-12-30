package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ttak0422/mimori/v2/internal/job"
	"path/filepath"
	"slices"

	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/output"
)

func targetOK(t *Target) error {
	if t == nil || (t.Provider != "codex" && t.Provider != "claude-code") {
		return errors.New("expected a supported provider")
	}
	if t.Mode == "" || t.Mode == "new" {
		if t.Thread != "" || t.Project == "" && !filepath.IsAbs(t.Cwd) {
			return errors.New("new thread requires a project or absolute cwd")
		}
	} else if (t.Mode != "continue" && t.Mode != "reset") || t.Thread == "" || t.Isolation != "" || t.Workspace != "" || t.Base != "" || t.Branch != "" || t.Role != "" || t.Instance != "" || t.Reviews != nil {
		return errors.New("continue or reset requires an existing thread with unchanged workspace and permissions")
	}
	if t.Cwd != "" && !filepath.IsAbs(t.Cwd) || t.Role != "" && t.Role != "review" || t.Isolation != "" && t.Isolation != "shared" && t.Isolation != "worktree" {
		return errors.New("invalid agent configuration")
	}
	return nil
}

func (d Definition) check() error {
	if !name.MatchString(d.Name) || !name.MatchString(d.Version) || len(d.Steps) < 1 || len(d.Steps) > 64 || d.Limit < 0 || d.Limit > 16 || len(encoded(d)) > 512<<10 || len(d.Tags) > 32 {
		return errors.New("expected a named version with 1–64 steps and at most 16 parallel workers")
	}
	for _, tag := range d.Tags {
		if !name.MatchString(tag) {
			return errors.New("invalid tag")
		}
	}
	for _, raw := range []json.RawMessage{d.Input, d.Returns} {
		if len(raw) > 0 {
			if _, err := output.Compile(raw); err != nil {
				return err
			}
		}
	}
	seen := map[string]bool{}
	final := false
	for i, s := range d.Steps {
		if !name.MatchString(s.Name) || seen[s.Name] || s.Name == "input" || s.Resource != "" && !name.MatchString(s.Resource) {
			return errors.New("invalid or duplicate step or resource")
		}
		if final && !s.Finally {
			return errors.New("cleanup steps must come last")
		}
		final = s.Finally
		deps := dependencies(d, i)
		for _, n := range deps {
			if !seen[n] {
				return fmt.Errorf("%s depends on an unknown or later step", s.Name)
			}
		}
		if s.When != nil && (s.When.From != "input" && !slices.Contains(deps, s.When.From) || len(s.When.Path) > 512 || validateValue(s.When.Equals, 65536) != nil) {
			return errors.New("condition must refer to input or an explicit dependency")
		}
		if s.Timeout < 0 || s.Timeout > MaxRetention || s.Quiet < 0 || s.Quiet > 0 && (s.Kind != "agent" || len(s.Returns) == 0 || s.Quiet < 1000 || s.Timeout > 0 && s.Quiet >= s.Timeout) {
			return errors.New("invalid deadline or quiet period")
		}
		if len(s.Returns) > 0 {
			if _, err := output.Compile(s.Returns); err != nil {
				return err
			}
		}
		if s.Kind != "code" && (len(s.Command) > 0 || len(s.Reconcile) > 0 || s.Cwd != "" || len(s.Retry) > 0) || s.Kind != "agent" && (s.Target != nil || s.Settled) || s.Kind != "child" && (s.Definition != "" || s.Version != "") || s.Kind != "approval" && len(s.Choices) > 0 || s.Kind != "wait" && s.Address != "" || s.Kind != "sleep" && (s.Delay != 0 || s.Until != 0) {
			return fmt.Errorf("settings do not apply to step %s", s.Name)
		}
		switch s.Kind {
		case "code":
			if len(s.Command) == 0 || !filepath.IsAbs(s.Cwd) || len(s.Retry) > 8 {
				return errors.New("expected a trusted command, cwd and up to 8 retry delays")
			}
			for _, delay := range s.Retry {
				if delay < 100 || delay > Day {
					return errors.New("retry delay must be between 100 ms and one day")
				}
			}
		case "agent":
			if err := targetOK(s.Target); err != nil {
				return err
			}
			if !text(s.Prompt, 48000) || s.Settled && len(s.Returns) == 0 || s.Target.Role == "review" && len(s.Returns) != 0 {
				return errors.New("agent needs a prompt and a return schema when waiting for descendants. Read-only reviewers use text")
			}
		case "child":
			if !name.MatchString(s.Definition) || !name.MatchString(s.Version) || s.Definition == d.Name {
				return errors.New("expected another pinned child workflow")
			}
		case "approval":
			if !text(s.Prompt, 4096) || len(s.Choices) < 1 || len(s.Choices) > 32 || s.Finally {
				return errors.New("approval requires a question and choices before cleanup")
			}
			for i, choice := range s.Choices {
				if !text(choice, 256) || slices.Contains(s.Choices[:i], choice) {
					return errors.New("invalid or duplicate choice")
				}
			}
		case "wait":
			if s.Address != "" && !name.MatchString(s.Address) {
				return errors.New("invalid signal address")
			}
		case "sleep":
			if (s.Delay > 0) == (s.Until > 0) || s.Delay > MaxRetention || s.Delay < 0 || s.Until < 0 {
				return errors.New("expected either positive delay or absolute time")
			}
		case "return", "skip", "value":
			if s.Kind == "return" && s.Finally {
				return errors.New("cleanup cannot return early")
			}
			if s.Kind == "value" && len(s.Value) == 0 {
				return errors.New("missing value")
			}
		default:
			return fmt.Errorf("unknown step kind %q", s.Kind)
		}
		if len(s.Value) > 0 && validateValue(s.Value, 65536) != nil {
			return errors.New("invalid step value")
		}
		seen[s.Name] = true
	}
	if d.Result != "" && !seen[d.Result] {
		return errors.New("unknown result step")
	}
	return nil
}

func dependencies(d Definition, i int) []string {
	s := d.Steps[i]
	if s.After == nil && i > 0 {
		return []string{d.Steps[i-1].Name}
	}
	return s.After
}

// A local user signs off on the immutable argv, executable contents and
// actual working directory. Trigger data can only be read from stdin.
func program(cwd string, argv []string) (string, error) { return job.Fingerprint(cwd, argv) }

func plan(d Definition) (map[string]string, string, error) {
	if err := d.check(); err != nil {
		return nil, "", err
	}
	trusted := map[string]string{}
	for _, s := range d.Steps {
		if s.Kind != "code" {
			continue
		}
		for k, args := range map[string][]string{s.Name: s.Command, s.Name + "/reconcile": s.Reconcile} {
			if len(args) == 0 {
				continue
			}
			digest, e := program(s.Cwd, args)
			if e != nil {
				return nil, "", e
			}
			trusted[k] = digest
		}
	}
	return trusted, journal.Hash([]any{d, trusted}), nil
}
func Plan(d Definition) (string, error) { _, key, err := plan(d); return key, err }

func loadDefinition(tx *journal.Tx, n, v string) (version, error) {
	var x version
	_, err := tx.Get("version", definitionID(n, v), &x)
	if err == nil && (x.Definition.Name != n || x.Definition.Version != v) {
		err = errors.New("definition identity mismatch")
	}
	return x, err
}
func checkChildren(tx *journal.Tx, d Definition, chain, locks []string) error {
	if len(chain) >= 8 || slices.Contains(chain, d.Name) {
		return errors.New("workflow cycle or depth limit")
	}
	for _, s := range d.Steps {
		if s.Resource != "" && slices.Contains(locks, s.Resource) {
			return errors.New("child would wait for a resource held by the calling step")
		}
		if s.Kind != "child" {
			continue
		}
		child, err := loadDefinition(tx, s.Definition, s.Version)
		if err != nil {
			return fmt.Errorf("child version unavailable: %w", err)
		}
		if err := checkChildren(tx, child.Definition, append(chain, d.Name), append(locks, s.Resource)); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) Define(ctx context.Context, d Definition, trust string) error {
	trusted, key, err := plan(d)
	if err != nil {
		return err
	}
	if err = e.policy(len(trusted) > 0); err != nil {
		return err
	}
	if len(trusted) > 0 && trust != key {
		return errors.New("run workflow plan and confirm the exact definition and executable digest")
	}
	return e.write(ctx, func(tx *journal.Tx) error {
		if err := checkChildren(tx, d, nil, nil); err != nil {
			return err
		}
		key := definitionID(d.Name, d.Version)
		if prior, err := loadDefinition(tx, d.Name, d.Version); err == nil {
			if journal.Hash(prior.Definition) == journal.Hash(d) && journal.Hash(prior.Trusted) == journal.Hash(nonempty(trusted)) {
				return nil
			}
			return errors.New("immutable workflow version already exists")
		} else if !errors.Is(err, missing) {
			return err
		}
		if err = tx.Save(journal.Object{Kind: "version", ID: key, Status: "defined"}, version{d, nonempty(trusted), tx.Now}, "defined"); err != nil {
			return err
		}
		h, err := tx.Get("definition", d.Name, nil)
		if errors.Is(err, missing) {
			h = journal.Object{Kind: "definition", ID: d.Name, Status: "enabled"}
		} else if err != nil {
			return err
		}
		return tx.Save(h, d.Version, "published")
	})
}
func nonempty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}
func (e *Engine) SetEnabled(ctx context.Context, key string, enable bool) error {
	return e.write(ctx, func(tx *journal.Tx) error {
		var v string
		h, err := tx.Get("definition", key, &v)
		if err != nil {
			return err
		}
		h.Status = "disabled"
		if enable {
			h.Status = "enabled"
		}
		return tx.Save(h, v, h.Status)
	})
}
func (e *Engine) Definition(ctx context.Context, key, v string) (Definition, error) {
	tx := e.read(ctx)
	if v == "" {
		if _, err := tx.Get("definition", key, &v); err != nil {
			return Definition{}, err
		}
	}
	x, err := loadDefinition(tx, key, v)
	return x.Definition, err
}
