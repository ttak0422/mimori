package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/ttak0422/mimori/v2/internal/resource"
	"github.com/ttak0422/mimori/v2/internal/state"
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

// Pre-check clients would otherwise drop every condition when serializing
// a snapshot, including on "done". Only protect records that opted in.
const protectChecks = `
CREATE TRIGGER IF NOT EXISTS require_work_checks BEFORE UPDATE OF snapshot ON works
WHEN json_type(OLD.snapshot,'$.checks') = 'object'
 AND json_type(NEW.snapshot,'$.checks') IS NOT 'object'
BEGIN
    SELECT RAISE(ABORT, 'this work requires a version of mimori with verification support');
END;`

// Only start may initialize storage. Read-only calls never create a directory,
// file or schema, even when the editor is the first client.
func open(dir, mode string) (*sql.DB, error) {
	return state.Database(dir, "work.db", mode)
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
	if err := w.validateChecks(); err != nil {
		return Work{}, err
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
		// Resolve an identical retry above before comparing the snapshot.
		if c.IfSeq != "" && c.IfSeq != strconv.FormatInt(w.Recent[0].Sequence, 10) {
			return Work{}, errors.New("work changed, refresh before recording verification")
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
	if c.Action == "expect" {
		if _, err := tx.ExecContext(ctx, protectChecks); err != nil {
			return Work{}, err
		}
	}
	// New event kinds keep structured data in the existing activity log.
	// Recent is a five-line summary. Never duplicate proof text there.
	body := a.Text
	if a.Verification != nil {
		raw, err := json.Marshal(a.Verification)
		if err != nil {
			return Work{}, err
		}
		body = string(raw)
		a.Verification = nil
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO activity(work_id,kind,text,at,token,request) VALUES(?,?,?,?,?,?)",
		w.ID, a.Kind, body, a.At, key, request)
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
	return list(ctx, dir, project, limit, nil)
}

// Linked is the detail view behind one board row. Match the whole session
// key in SQL so unrelated work and evidence never reach the editor.
func Linked(ctx context.Context, dir string, session Session) ([]Work, error) {
	if !valid(session.Provider) || !valid(session.ID) {
		return nil, errors.New("provider and session required")
	}
	return list(ctx, dir, "", -1, &session)
}

func list(ctx context.Context, dir, project string, limit int, session *Session) ([]Work, error) {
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
	if session != nil {
		query += ` WHERE json_extract(snapshot,'$.status') IN ('active','blocked') AND EXISTS (
			SELECT 1 FROM json_each(snapshot,'$.sessions') AS s
			WHERE json_extract(s.value,'$.provider')=? AND json_extract(s.value,'$.id')=?)`
		args = append(args, session.Provider, session.ID)
	} else if project != "" {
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

// BoardEntry contains only explicit associations. A thread's completion and
// the lifetime of its work are independent.
type BoardEntry struct {
	Project      string               `json:"project"`
	Sessions     []Session            `json:"sessions"`
	References   []resource.Reference `json:"references"`
	Blocked      string               `json:"blocked,omitempty"`
	Verification *CheckCounts         `json:"verification,omitempty"`
}

type CheckCounts struct {
	Total    int `json:"total"`
	Passed   int `json:"passed"`
	Failed   int `json:"failed"`
	Repeated int `json:"repeated"`
}

// Board reads the current block reason, even when it has rolled out of
// Recent. Keep tasks, reports and completed projects out of the editor.
func Board(ctx context.Context, dir, project string) ([]BoardEntry, error) {
	if project != "" && !valid(project) {
		return nil, errors.New("invalid project")
	}
	db, err := open(dir, "ro")
	if errors.Is(err, os.ErrNotExist) {
		return []BoardEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `
		SELECT project, json_extract(snapshot,'$.sessions'), coalesce(json_extract(snapshot,'$.references'),'[]'),
			CASE WHEN json_extract(snapshot,'$.status') = 'blocked' THEN
				(SELECT text FROM activity WHERE work_id=works.id AND kind='block' ORDER BY seq DESC LIMIT 1)
			ELSE '' END, json_extract(snapshot,'$.checks')
		FROM works WHERE (?='' OR project=?) AND json_extract(snapshot,'$.status') IN ('active','blocked')
			AND json_array_length(snapshot,'$.sessions') > 0
		ORDER BY json_extract(snapshot,'$.status')='blocked' DESC, seq DESC`, project, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BoardEntry{}
	for rows.Next() {
		var entry BoardEntry
		var sessions, refs, raw []byte
		if err := rows.Scan(&entry.Project, &sessions, &refs, &entry.Blocked, &raw); err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			var checks map[string]Check
			if err := json.Unmarshal(raw, &checks); err != nil {
				return nil, err
			}
			counts := &CheckCounts{Total: len(checks)}
			for _, check := range checks {
				if !check.valid() {
					return nil, errors.New("invalid Work verification")
				}
				if check.passed() {
					counts.Passed++
				} else if check.Latest != nil && check.Latest.Result == "fail" {
					counts.Failed++
					if check.Failures >= 2 {
						counts.Repeated++
					}
				}
			}
			entry.Verification = counts
		}
		if err := json.Unmarshal(sessions, &entry.Sessions); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(refs, &entry.References); err != nil {
			return nil, err
		}
		for i, ref := range entry.References {
			if err := ref.Validate(); err != nil {
				return nil, err
			}
			entry.References[i].Title = ""
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func History(ctx context.Context, dir, id string) ([]Activity, error) {
	return history(ctx, dir, id, "")
}

// VerificationHistory retrieves one task's checks across condition changes.
// Unrelated reports and other tasks' evidence stay out of the response.
func VerificationHistory(ctx context.Context, dir, id, task string) ([]Activity, error) {
	if !valid(task) {
		return nil, errors.New("task id required")
	}
	return history(ctx, dir, id, task)
}

func history(ctx context.Context, dir, id, task string) ([]Activity, error) {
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
	query := "SELECT seq,kind,text,at FROM activity WHERE work_id=?"
	if task != "" {
		query += " AND kind IN ('expect','verify')"
	}
	rows, err := db.QueryContext(ctx, query+" ORDER BY seq", id)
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
		if a.Kind == "expect" || a.Kind == "verify" {
			var event Verification
			if json.Unmarshal([]byte(a.Text), &event) != nil || !valid(event.Task) || !event.Check.valid() ||
				(a.Kind == "verify") != (event.Check.Latest != nil) {
				return nil, errors.New("invalid Work verification history")
			}
			a.Verification, a.Text = &event, event.label()
			if task != "" && event.Task != task {
				continue
			}
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		if task != "" {
			return nil, errors.New("no verification history for this task")
		}
		return nil, ErrNotFound
	}
	return out, nil
}
