// Package journal stores independently versioned records and a small public
// change feed. A write transaction is always over before contacting a provider.
package journal

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/state"
)

const schema = `
 CREATE TABLE IF NOT EXISTS objects(
   kind TEXT NOT NULL, id TEXT NOT NULL, rev INTEGER NOT NULL, status TEXT NOT NULL,
   due INTEGER NOT NULL, expires INTEGER NOT NULL, body BLOB NOT NULL,
   PRIMARY KEY(kind,id));
 CREATE INDEX IF NOT EXISTS wake ON objects(due,kind) WHERE due>0;
 CREATE INDEX IF NOT EXISTS expiry ON objects(expires,kind) WHERE expires>0;
 CREATE TABLE IF NOT EXISTS events(
   seq INTEGER PRIMARY KEY AUTOINCREMENT, stamp INTEGER NOT NULL, kind TEXT NOT NULL,
   id TEXT NOT NULL, rev INTEGER NOT NULL, status TEXT NOT NULL, action TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS history ON events(kind,id,seq);
 CREATE TABLE IF NOT EXISTS receipts(
   key TEXT PRIMARY KEY, stamp INTEGER NOT NULL, fingerprint TEXT NOT NULL,
   kind TEXT NOT NULL, id TEXT NOT NULL);
 PRAGMA user_version=1;`

type Store struct {
	db       *sql.DB
	writable bool
}
type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}
type Tx struct {
	ctx context.Context
	q   reader
	tx  *sql.Tx
	Now int64
}
type Object struct {
	Kind, ID, Status  string
	Rev, Due, Expires int64
	Body              json.RawMessage `json:",omitempty"`
}
type Event struct {
	Seq, Stamp     int64
	Kind, ID       string
	Rev            int64
	Status, Action string
}

var Missing = sql.ErrNoRows
var Conflict = errors.New("record changed, refresh before retrying")

func ID() string        { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func Hash(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func Decode(data []byte, dst any) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("null record")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}
func Open(root, name string, write bool) (*Store, error) {
	mode := "ro"
	if write {
		mode = "rwc"
	}
	db, err := state.Database(root, name, mode)
	if errors.Is(err, os.ErrNotExist) && !write {
		return &Store{}, nil
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err == nil {
		switch {
		case version == 1:
		case version == 0 && write:
			var tx *sql.Tx
			tx, err = db.Begin()
			if err == nil {
				defer tx.Rollback()
				if _, err = tx.Exec(schema); err == nil {
					err = tx.Commit()
				}
			}
		default:
			err = errors.New("unsupported journal version")
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db, write}, nil
}
func (s *Store) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}
func (s *Store) Read(ctx context.Context, now int64) *Tx {
	t := &Tx{ctx: ctx, Now: now}
	if s.db != nil {
		t.q = s.db
	}
	return t
}
func (s *Store) Update(ctx context.Context, now int64, fn func(*Tx) error) error {
	if !s.writable {
		return errors.New("read-only journal")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Re-check while holding the write reservation. An older actor cannot
	// quietly overwrite records from a newer binary.
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		return errors.New("journal is incompatible")
	}
	if err = fn(&Tx{ctx, tx, tx, now}); err != nil {
		return err
	}
	return tx.Commit()
}

const cols = "kind,id,rev,status,due,expires,body"

func (t *Tx) Get(kind, id string, dst any) (Object, error) {
	var o Object
	if t.q == nil {
		return o, Missing
	}
	err := t.q.QueryRowContext(t.ctx, "SELECT "+cols+" FROM objects WHERE kind=? AND id=?", kind, id).Scan(&o.Kind, &o.ID, &o.Rev, &o.Status, &o.Due, &o.Expires, &o.Body)
	if err == nil && dst != nil {
		err = Decode(o.Body, dst)
	}
	return o, err
}
func (t *Tx) List(kind string) ([]Object, error) {
	return t.selectObjects("WHERE kind=? ORDER BY rowid", kind)
}
func (t *Tx) Due(limit int) ([]Object, error) {
	return t.selectObjects("WHERE due>0 AND due<=? ORDER BY due,rowid LIMIT ?", t.Now, limit)
}
func (t *Tx) Expired(limit int) ([]Object, error) {
	return t.selectObjects("WHERE expires>0 AND expires<=? ORDER BY expires,rowid LIMIT ?", t.Now, limit)
}
func (t *Tx) Next() (int64, error) {
	if t.q == nil {
		return 0, nil
	}
	var next int64
	err := t.q.QueryRowContext(t.ctx, "SELECT coalesce(min(n),0) FROM (SELECT min(due) n FROM objects WHERE due>0 UNION ALL SELECT min(expires) n FROM objects WHERE expires>0)").Scan(&next)
	return next, err
}
func (t *Tx) selectObjects(where string, args ...any) ([]Object, error) {
	var out []Object
	if t.q == nil {
		return out, nil
	}
	rows, err := t.q.QueryContext(t.ctx, "SELECT "+cols+" FROM objects "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Object
		if err = rows.Scan(&v.Kind, &v.ID, &v.Rev, &v.Status, &v.Due, &v.Expires, &v.Body); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (t *Tx) Events(after int64, kind, id string, limit int) ([]Event, error) {
	if t.q == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := "SELECT seq,stamp,kind,id,rev,status,action FROM events WHERE seq>?"
	args := []any{after}
	if kind != "" {
		query += " AND kind=?"
		args = append(args, kind)
	}
	if id != "" {
		query += " AND id=?"
		args = append(args, id)
	}
	rows, err := t.q.QueryContext(t.ctx, query+" ORDER BY seq LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err = rows.Scan(&e.Seq, &e.Stamp, &e.Kind, &e.ID, &e.Rev, &e.Status, &e.Action); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
func (t *Tx) Save(o Object, body any, action string) error {
	if t.tx == nil || o.Kind == "" || o.ID == "" || o.Rev < 0 || o.Due < 0 || o.Expires < 0 {
		return errors.New("invalid record or read-only store")
	}
	data, err := json.Marshal(body)
	if err != nil || len(data) > 8<<20 {
		return errors.New("unsupported record or record too large")
	}
	var res sql.Result
	if o.Rev == 0 {
		res, err = t.tx.ExecContext(t.ctx, "INSERT OR IGNORE INTO objects("+cols+") VALUES (?,?,1,?,?,?,?)", o.Kind, o.ID, o.Status, o.Due, o.Expires, data)
	} else {
		res, err = t.tx.ExecContext(t.ctx, "UPDATE objects SET rev=rev+1,status=?,due=?,expires=?,body=? WHERE kind=? AND id=? AND rev=?", o.Status, o.Due, o.Expires, data, o.Kind, o.ID, o.Rev)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Conflict
	}
	return t.event(o, action)
}
func (t *Tx) Delete(o Object, action string) error {
	if t.tx == nil {
		return errors.New("read-only journal")
	}
	res, err := t.tx.ExecContext(t.ctx, "DELETE FROM objects WHERE kind=? AND id=? AND rev=?", o.Kind, o.ID, o.Rev)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Conflict
	}
	o.Status = "deleted"
	return t.event(o, action)
}
func (t *Tx) event(o Object, action string) error {
	if action == "" {
		return nil
	}
	_, err := t.tx.ExecContext(t.ctx, "INSERT INTO events(stamp,kind,id,rev,status,action) VALUES(?,?,?,?,?,?)", t.Now, o.Kind, o.ID, o.Rev+1, o.Status, action)
	return err
}

// Reserve binds a retry token to both the canonical arguments and the
// destination in the same transaction as the first durable pending record.
func (t *Tx) Reserve(scope, token string, payload any, kind, id string) (string, bool, error) {
	if t.tx == nil || strings.TrimSpace(token) == "" || len(token) > 512 || id == "" {
		return "", false, errors.New("a bounded request key is required")
	}
	key, fp := Hash([]string{scope, token}), Hash(payload)
	var prior, was, original string
	err := t.tx.QueryRowContext(t.ctx, "SELECT fingerprint,kind,id FROM receipts WHERE key=?", key).Scan(&prior, &was, &original)
	if err == nil {
		if was != kind || prior != fp {
			return "", false, errors.New("request key reused with different arguments")
		}
		return original, true, nil
	}
	if !errors.Is(err, Missing) {
		return "", false, err
	}
	_, err = t.tx.ExecContext(t.ctx, "INSERT INTO receipts(key,stamp,fingerprint,kind,id) VALUES(?,?,?,?,?)", key, t.Now, fp, kind, id)
	return id, false, err
}

func (t *Tx) Active(kind string) ([]Object, error) {
	return t.selectObjects("WHERE kind=? AND status NOT IN ('failed','completed','cancelled','expired','skipped') ORDER BY rowid", kind)
}

// Page walks the insertion order of surviving objects. Revisions of an
// existing record do not move it ahead of the cursor.
func (t *Tx) Page(kind, before string, limit int) ([]Object, error) {
	if limit < 1 || limit > 500 {
		return nil, errors.New("invalid page size")
	}
	if t.q == nil {
		return nil, nil
	}
	if before == "" {
		return t.selectObjects("WHERE kind=? AND (expires=0 OR expires>?) ORDER BY rowid DESC LIMIT ?", kind, t.Now, limit)
	}
	var row int64
	if err := t.q.QueryRowContext(t.ctx, "SELECT rowid FROM objects WHERE kind=? AND id=?", kind, before).Scan(&row); err != nil {
		return nil, fmt.Errorf("page cursor missing: %w", err)
	}
	return t.selectObjects("WHERE kind=? AND rowid<? AND (expires=0 OR expires>?) ORDER BY rowid DESC LIMIT ?", kind, row, t.Now, limit)
}

// Recent returns active records and a tail of finished ones. Select the
// row IDs in SQLite first so old retained bodies never enter the dashboard.
func (t *Tx) Recent(kind string, ended []string, tail int) ([]Object, error) {
	if len(ended) == 0 || tail < 0 {
		return nil, errors.New("missing end states or invalid history limit")
	}
	states := "(" + strings.TrimSuffix(strings.Repeat("?,", len(ended)), ",") + ")"
	args := []any{kind, t.Now}
	for _, v := range ended {
		args = append(args, v)
	}
	args = append(args, kind, t.Now)
	for _, v := range ended {
		args = append(args, v)
	}
	args = append(args, tail)
	return t.selectObjects("WHERE kind=? AND (expires=0 OR expires>?) AND (status NOT IN "+states+" OR rowid IN (SELECT rowid FROM objects WHERE kind=? AND (expires=0 OR expires>?) AND status IN "+states+" ORDER BY rowid DESC LIMIT ?)) ORDER BY rowid", args...)
}
