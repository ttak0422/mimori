package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

type trackResponse struct {
	Error       string            `json:"error"`
	Unavailable []json.RawMessage `json:"unavailable"`
	ReadState   struct {
		Partial bool `json:"partial"`
	} `json:"read_state"`
}

func track(ctx context.Context, q Query) (Result, error) {
	if q.Target == "" && strings.TrimSpace(q.Search) == "" {
		return Result{}, errors.New("Track requires --query or --target NOTE_ID")
	}
	if q.Target != "" && !positive(q.Target) {
		return Result{}, errors.New("invalid Track note ID")
	}
	var current struct{ Name, Path string }
	if filepath.IsAbs(q.Vault) {
		current.Path = q.Vault
	} else {
		args := []string{"vault", "current"}
		if q.Vault != "" {
			args = append([]string{"--vault=" + q.Vault}, args...)
		}
		b, err := command(ctx, "track", args, nil, nil)
		if err != nil {
			return Result{}, err
		}
		if json.Unmarshal(b, &current) != nil || !filepath.IsAbs(current.Path) || (q.Vault != "" && current.Name != q.Vault) {
			return Result{}, errors.New("Track did not identify the selected vault")
		}
	}
	root, err := filepath.EvalSymlinks(current.Path)
	if err != nil {
		return Result{}, fmt.Errorf("Track vault: %w", err)
	}
	if q.ExpectedVault != "" && root != q.ExpectedVault {
		return Result{}, errors.New("Track vault changed; select the vault that owns this reference")
	}
	var env, prefix []string
	if current.Name != "" {
		prefix = []string{"--vault=" + current.Name}
	} else {
		// TRACK_VAULT by itself does not restrict federated search. Provide
		// an empty registry for an unregistered or explicitly selected path.
		f, err := os.CreateTemp("", "mimori-track-*.yml")
		if err != nil {
			return Result{}, err
		}
		defer os.Remove(f.Name())
		if err := f.Close(); err != nil {
			return Result{}, err
		}
		env = append(environment("TRACK_CONFIG=", "TRACK_VAULT=", "TRACK_VAULTS_", "TRACK_VAULT_DIR=", "TRACK_DEFAULT_VAULT="),
			"TRACK_CONFIG="+f.Name(), "TRACK_VAULT="+root)
	}

	var result Result
	run := func(dest any, args ...string) error {
		b, err := command(ctx, "track", append(prefix, args...), env, nil)
		if err != nil {
			return err
		}
		var meta trackResponse
		if err := json.Unmarshal(b, &meta); err != nil {
			return fmt.Errorf("Track: %w", err)
		}
		if meta.Error != "" {
			return errors.New("Track: " + oneLine(meta.Error))
		}
		if len(meta.Unavailable) > 0 || meta.ReadState.Partial {
			result.Warnings = append(result.Warnings, "Track returned partial data. Check the vault and refresh.")
		}
		return json.Unmarshal(b, dest)
	}

	var search struct {
		Results []struct {
			ID                          int64 `json:"note_id"`
			Title, Path, Snippet, Vault string
			Line                        int
		}
		Truncated bool
	}
	scope, query := "all", q.Search
	if q.Target != "" {
		scope, query = "path", q.Target
	}
	// Keep user text attached to the flag. Track recognizes global --vault
	// flags anywhere in argv, including a separate query argument.
	if err := run(&search, "search", "--query="+query, "--scope="+scope, "--limit="+strconv.Itoa(q.Limit)); err != nil {
		return Result{}, err
	}
	if search.Results == nil {
		return Result{}, errors.New("missing Track search results")
	}
	result.More = search.Truncated
	seen := map[int64]bool{}
	for _, hit := range search.Results {
		id := strconv.FormatInt(hit.ID, 10)
		if hit.ID < 1 || (q.Target != "" && id != q.Target) || (hit.Vault != "" && hit.Vault != current.Name) {
			return Result{}, errors.New("Track returned a different note or vault")
		}
		path, err := filepath.EvalSymlinks(hit.Path)
		if err != nil {
			return Result{}, fmt.Errorf("Track hit: %w", err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			return Result{}, errors.New("Track path outside the selected vault")
		}
		if seen[hit.ID] {
			continue
		}
		seen[hit.ID] = true
		item := Item{Reference: resource.Reference{Source: "track", Target: id, Vault: root, Title: hit.Title}, Key: id, Path: path, Line: hit.Line, Body: hit.Snippet}
		if item.Title == "" {
			item.Title = rel
		}
		result.Items = append(result.Items, item)
	}
	if q.Target == "" || len(result.Items) != 1 {
		return result, nil
	}
	var citation struct {
		ID    int64 `json:"note_id"`
		Title string
		Body  *string
	}
	if err := run(&citation, "cite", "--id="+q.Target); err != nil {
		return Result{}, err
	}
	if citation.Body == nil || strconv.FormatInt(citation.ID, 10) != q.Target {
		return Result{}, errors.New("Track returned an invalid citation")
	}
	if citation.Title != "" {
		result.Items[0].Title = citation.Title
	}
	result.Items[0].Body = *citation.Body
	return result, nil
}
