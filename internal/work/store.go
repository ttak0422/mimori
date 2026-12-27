package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"github.com/ttak0422/mimori/v2/internal/resource"
	"github.com/ttak0422/mimori/v2/internal/state"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("work not found")

// Keep the original work.db tables and retry keys. The work log is independent
// of provider directories, thread history, and the lifetime of any daemon.
const schema = `
CREATE TABLE IF NOT EXISTS works(
    id TEXT PRIMARY KEY, project TEXT NOT NULL, seq INTEGER NOT NULL, snapshot TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS work_project ON works(project,seq);
CREATE TABLE IF NOT EXISTS activity(
    seq INTEGER PRIMARY KEY, work_id TEXT NOT NULL, kind TEXT NOT NULL, text TEXT NOT NULL,
    at TEXT NOT NULL, token TEXT UNIQUE, request TEXT
);
CREATE INDEX IF NOT EXISTS work_history ON activity(work_id,seq);`

// Older CLIs serialize the whole snapshot on every report and omit unknown
// fields. Install this only when attaching a reference. Detaching the last
// one writes an explicit empty array, distinct from a legacy update.
const preserveReferences = `
CREATE TRIGGER IF NOT EXISTS keep_work_references AFTER UPDATE OF snapshot ON works
WHEN json_type(NEW.snapshot, '$.references') IS NULL
 AND json_array_length(OLD.snapshot, '$.references') > 0
BEGIN
    UPDATE works SET snapshot = json_set(NEW.snapshot, '$.references',
        json_extract(OLD.snapshot, '$.references')) WHERE id = NEW.id;
END;`

// Only start may initialize storage. Read-only calls never create a directory,
// file or schema, even when the editor is the first client.
func open(dir, mode string) (*sql.DB, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("absolute state path required")
	}
	if mode == "rwc" {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	// Editors may use different aliases for the same private state root.
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		// A broken alias is a configuration failure, not a new project.
		// Returning an empty list would replace the editor's last good view.
		if errors.Is(err, os.ErrNotExist) {
			if st, statErr := os.Lstat(filepath.Clean(dir)); statErr == nil && st.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("state directory alias has no target: %s", dir)
			}
		}
		return nil, err
	}
	if err := state.PrivateDir(root, false); err != nil {
		return nil, err
	}
	file := filepath.Join(root, "work.db")
	if mode == "rwc" {
		f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if err := f.Close(); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return nil, fmt.Errorf("expected private file (0600): %s", file)
	}
	// Serialize the entire read-modify-write, including a token lookup.
	u := url.URL{Scheme: "file", Path: file, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(1500)&_txlock=immediate"}
	return sql.Open("sqlite", u.String())
}

func snapshot(row interface{ Scan(...any) error }) (Work, error) {
	var id, project string
	var seq int64
	var raw []byte
	if err := row.Scan(&id, &project, &seq, &raw); err != nil {
		return Work{}, err
	}
	var w Work
	if err := json.Unmarshal(raw, &w); err != nil {
		return Work{}, err
	}
	if w.ID != id || w.Project != project || w.Tasks == nil || w.Sessions == nil ||
		len(w.Recent) == 0 || w.Recent[0].Sequence != seq ||
		(w.Status != "active" && w.Status != "blocked" && w.Status != "completed") {
		return Work{}, errors.New("inconsistent work snapshot")
	}
	if w.References == nil {
		w.References = []resource.Reference{}
	}
	for _, ref := range w.References {
		if err := ref.Validate(); err != nil {
			return Work{}, fmt.Errorf("invalid stored reference: %w", err)
		}
	}
	return w, nil
}

func get(ctx context.Context, tx *sql.Tx, id string) (Work, error) {
	w, err := snapshot(tx.QueryRowContext(ctx, "SELECT id,project,seq,snapshot FROM works WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Work{}, ErrNotFound
	}
	return w, err
}

// Apply commits the activity and its summary together. An identical retry
// returns the current summary, even if later changes have already landed.
func Apply(ctx context.Context, dir string, c Change, token string) (Work, error) {
	if err := c.validate(); err != nil {
		return Work{}, err
	}
	if token != "" && !valid(token) {
		return Work{}, errors.New("invalid token")
	}
	mode := "rw"
	if c.Action == "start" {
		mode = "rwc"
	}
	db, err := open(dir, mode)
	if errors.Is(err, os.ErrNotExist) && c.Action != "start" {
		return Work{}, ErrNotFound
	}
	if err != nil {
		return Work{}, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Work{}, err
	}
	defer tx.Rollback()
	if c.Action == "start" {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return Work{}, err
		}
	}
	var key, request any
	if token != "" {
		b, err := json.Marshal(c)
		if err != nil {
			return Work{}, err
		}
		key, request = token, string(b)
		var id, prev string
		err = tx.QueryRowContext(ctx, "SELECT work_id,request FROM activity WHERE token=?", token).Scan(&id, &prev)
		if err == nil {
			if prev != request {
				return Work{}, errors.New("token used for another change")
			}
			return get(ctx, tx, id)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Work{}, err
		}
	}

	var w Work
	if c.Action != "start" {
		w, err = get(ctx, tx, c.ID)
		if err != nil {
			return Work{}, fmt.Errorf("work lookup: %w", err)
		}
	}
	a, err := w.apply(c)
	if err != nil {
		return Work{}, err
	}
	if c.Action == "attach" {
		if _, err := tx.ExecContext(ctx, preserveReferences); err != nil {
			return Work{}, err
		}
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO activity(work_id,kind,text,at,token,request) VALUES(?,?,?,?,?,?)",
		w.ID, a.Kind, a.Text, a.At, key, request)
	if err != nil {
		return Work{}, err
	}
	a.Sequence, err = result.LastInsertId()
	if err != nil {
		return Work{}, err
	}
	w.Recent = append([]Activity{a}, w.Recent[:min(4, len(w.Recent))]...)
	raw, err := json.Marshal(w)
	if err != nil {
		return Work{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO works(id,project,seq,snapshot) VALUES(?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET seq=excluded.seq,snapshot=excluded.snapshot`, w.ID, w.Project, a.Sequence, string(raw))
	if err != nil {
		return Work{}, err
	}
	if err := tx.Commit(); err != nil {
		return Work{}, err
	}
	return w, nil
}

// List returns blocked, active, then completed work, newest changes first.
// An empty project includes all projects and a negative limit returns all rows.
func List(ctx context.Context, dir, project string, limit int) ([]Work, error) {
	if project != "" && !valid(project) {
		return nil, errors.New("invalid project")
	}
	db, err := open(dir, "ro")
	if errors.Is(err, os.ErrNotExist) {
		return []Work{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	query := "SELECT id,project,seq,snapshot FROM works"
	var args []any
	if project != "" {
		query += " WHERE project=?"
		args = append(args, project)
	}
	query += ` ORDER BY CASE json_extract(snapshot,'$.status') WHEN 'blocked' THEN 0 WHEN 'active' THEN 1 ELSE 2 END, seq DESC LIMIT ?`
	rows, err := db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Work{}
	for rows.Next() {
		w, err := snapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func History(ctx context.Context, dir, id string) ([]Activity, error) {
	if !valid(id) {
		return nil, errors.New("work id required")
	}
	db, err := open(dir, "ro")
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT seq,kind,text,at FROM activity WHERE work_id=? ORDER BY seq", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Activity
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.Sequence, &a.Kind, &a.Text, &a.At); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}
