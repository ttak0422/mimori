package orchestration

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/ttak0422/mimori/v2/internal/state"
)

const database = "orchestration.db"

// This file is separate from work.db and the per-provider thread indexes.
// Version 2 scopes retries to a request within a parent run.
const schema = `
CREATE TABLE environment(id TEXT NOT NULL);
INSERT INTO environment VALUES(lower(hex(randomblob(16))));
` + reviewTable + `
CREATE TABLE events(
  seq INTEGER PRIMARY KEY, task TEXT NOT NULL, version INTEGER NOT NULL,
  action TEXT NOT NULL, state TEXT NOT NULL, delivery TEXT NOT NULL,
  at INTEGER NOT NULL DEFAULT (unixepoch('subsec') * 1000),
  UNIQUE(task, version)
);
CREATE TABLE commands(
  task TEXT NOT NULL, kind TEXT NOT NULL, run TEXT NOT NULL,
  status TEXT NOT NULL, PRIMARY KEY(task, kind)
);
PRAGMA user_version = 2;`

const reviewTable = `CREATE TABLE reviews(
  id TEXT PRIMARY KEY, provider TEXT NOT NULL, parent TEXT NOT NULL,
  run TEXT NOT NULL, child TEXT NOT NULL, request BLOB NOT NULL,
  fingerprint BLOB NOT NULL, snapshot TEXT NOT NULL,
  UNIQUE(provider, parent, run, request)
);
CREATE INDEX child_history ON reviews(provider,child);`

func open(dir string, write bool) (*sql.DB, error) {
	mode := "ro"
	if write {
		mode = "rwc"
	}
	db, err := state.Database(dir, database, mode)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = checkSchema(db, write); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func checkSchema(db *sql.DB, write bool) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == 2 || (version == 1 && !write) {
		return nil
	}
	if version == 1 && write {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		// Rebuild atomically. Keep row order and all identities, including
		// pending commands. A v1 binary rejects a v2 database on open.
		if _, err = tx.Exec(`ALTER TABLE reviews RENAME TO old_reviews;` + reviewTable + `
			INSERT INTO reviews SELECT * FROM old_reviews ORDER BY rowid;
			DROP TABLE old_reviews; PRAGMA user_version=2;`); err != nil {
			return err
		}
		return tx.Commit()
	}
	if version == 0 && write {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var tables int
		if err = tx.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&tables); err != nil {
			return err
		}
		if tables == 0 {
			if _, err = tx.Exec(schema); err != nil {
				return err
			}
			return tx.Commit()
		}
	}
	return errors.New("unsupported orchestration database version")
}

func decode(b []byte) (Review, error) {
	var r Review
	if json.Unmarshal(b, &r) != nil || !r.Owner.valid() || !validKey(r.Child) || r.Child.Thread == r.Owner.Parent.Thread ||
		r.ID == "" || r.Attempt == "" || r.Environment == "" || r.Version < 1 {
		return Review{}, errors.New("invalid review record")
	}
	return r, nil
}

// List never starts a writer or initializes storage.
func List(dir, provider string) ([]Review, error) {
	if _, err := os.Lstat(filepath.Join(dir, database)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	db, err := open(dir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query("SELECT snapshot FROM reviews WHERE provider=? ORDER BY rowid", provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Review
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		r, err := decode(b)
		if err != nil {
			return nil, err
		}
		if r.Owner.Provider != provider {
			return nil, errors.New("review provider mismatch")
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func apply(db *sql.DB, c Change) (Review, error) {
	tx, err := db.Begin()
	if err != nil {
		return Review{}, err
	}
	defer tx.Rollback()
	if len(c.Peers) > 0 && (len(c.Peers) >= MaxSiblings || (c.Action != Resume && c.Action != Confirm && c.Action != Hold && c.Action != Recover)) {
		return Review{}, errors.New("invalid delivery batch")
	}
	r, err := applyOne(tx, c, Review{})
	if err != nil {
		return Review{}, err
	}
	for _, peer := range c.Peers {
		if peer.Owner != r.Owner || peer.Resume != c.Review.Resume || peer.ID == r.ID {
			return Review{}, errors.New("mixed delivery owners")
		}
		if _, err = applyOne(tx, Change{Action: c.Action, Review: peer}, r); err != nil {
			return Review{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Review{}, err
	}
	return r, nil
}

const MaxSiblings = 16

func applyOne(tx *sql.Tx, c Change, batch Review) (Review, error) {
	var err error
	var r Review
	var b []byte
	if c.Action == Accept {
		o := c.Review.Owner
		var fp []byte
		err = tx.QueryRow("SELECT fingerprint,snapshot FROM reviews WHERE provider=? AND parent=? AND run=? AND request=?",
			o.Provider, o.Parent.Thread, o.Parent.Turn, c.Request[:]).Scan(&fp, &b)
		if err == nil {
			if !bytes.Equal(fp, c.Fingerprint[:]) {
				return Review{}, errors.New("review request ID reused with different arguments")
			}
			existing, err := decode(b)
			if err == nil && existing.Owner != o {
				return Review{}, errors.New("review owner mismatch")
			}
			return existing, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Review{}, err
		}
		limit := c.Limit
		if limit == 0 {
			limit = 1
		}
		var count int
		if err = tx.QueryRow("SELECT count(*) FROM reviews WHERE provider=? AND parent=? AND run=?", o.Provider, o.Parent.Thread, o.Parent.Turn).Scan(&count); err != nil {
			return Review{}, err
		}
		if limit > MaxSiblings || count >= limit {
			return Review{}, errors.New("delegation limit for this run reached")
		}
		if r, err = c.admission(); err != nil {
			return Review{}, err
		}
		if r.Previous != "" {
			var prior []byte
			if err = tx.QueryRow("SELECT snapshot FROM reviews WHERE id=? AND parent=? AND provider=?", r.Previous, o.Parent.Thread, o.Provider).Scan(&prior); err != nil {
				return Review{}, errors.New("unknown previous delegation")
			}
			prev, err := decode(prior)
			if err != nil || prev.Owner.Project != o.Project || prev.Owner.Native != o.Native || prev.Target != r.Target || prev.State != Completed ||
				(prev.Delivery != Collected && prev.Delivery != Delivered) || prev.Role != r.Role || prev.Role == "review" || prev.Role == "" {
				return Review{}, errors.New("previous delegation is not reusable")
			}
			var latest string
			if err = tx.QueryRow("SELECT id FROM reviews WHERE provider=? AND child=? ORDER BY rowid DESC LIMIT 1", o.Provider, prev.Child.Thread).Scan(&latest); err != nil || latest != r.Previous {
				return Review{}, errors.New("follow-up already started")
			}
			r.Child.Thread = prev.Child.Thread
			r.Workspace, r.DirectoryID, r.Base = prev.Workspace, prev.DirectoryID, prev.Base
		}
		if err = tx.QueryRow("SELECT id FROM environment").Scan(&r.Environment); err != nil {
			return Review{}, err
		}
	} else {
		if err = tx.QueryRow("SELECT snapshot FROM reviews WHERE id=?", c.Review.ID).Scan(&b); err != nil {
			return Review{}, err
		}
		if r, err = decode(b); err != nil {
			return Review{}, err
		}
		if r, err = r.next(c); err != nil {
			return Review{}, err
		}
	}
	if batch.ID != "" && c.Action == Resume {
		r.Resume = batch.Resume
	}
	if b, err = json.Marshal(r); err != nil {
		return Review{}, err
	}
	if c.Action == Accept {
		_, err = tx.Exec("INSERT INTO reviews VALUES(?,?,?,?,?,?,?,?)", r.ID, r.Owner.Provider, r.Owner.Parent.Thread, r.Owner.Parent.Turn,
			r.Child.Thread, c.Request[:], c.Fingerprint[:], string(b))
	} else {
		_, err = tx.Exec("UPDATE reviews SET snapshot=? WHERE id=?", string(b), r.ID)
	}
	if err != nil {
		return Review{}, err
	}
	if _, err = tx.Exec("INSERT INTO events(task,version,action,state,delivery) VALUES(?,?,?,?,?)",
		r.ID, r.Version, c.Action, r.State, r.Delivery); err != nil {
		return Review{}, err
	}
	if err = recordCommands(tx, r, c); err != nil {
		return Review{}, err
	}
	return r, nil
}

// Claims are persisted before making provider calls. Recovery never issues
// a second command when the first one may have crossed a process boundary.
func recordCommands(tx *sql.Tx, r Review, c Change) error {
	move := func(kind, run string, from, to string) error {
		result, err := tx.Exec("UPDATE commands SET status=? WHERE task=? AND kind=? AND run=? AND status=?", to, r.ID, kind, run, from)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return errors.New("review command missing or already claimed")
		}
		return nil
	}
	switch c.Action {
	case Accept:
		_, err := tx.Exec("INSERT INTO commands VALUES(?, 'start', ?, 'pending')", r.ID, r.Child.Turn)
		return err
	case Start:
		return move("start", r.Child.Turn, "pending", "claimed")
	case Attach:
		return move("start", r.Child.Turn, "claimed", "attached")
	case Finish, Recover:
		// A failure before attachment or a crash before the launch claim
		// closes the pending command without authorizing a replacement.
		if c.Review.Active() && c.Review.Native == "" {
			from := "claimed"
			if c.Review.State == Accepted {
				from = "pending"
			}
			if err := move("start", r.Child.Turn, from, string(r.State)); err != nil {
				return err
			}
		}
		if r.Delivery == Ready {
			_, err := tx.Exec("INSERT INTO commands VALUES(?, 'deliver', ?, ?)", r.ID, r.Owner.Parent.Turn, Ready)
			return err
		}
	}
	if c.Review.Delivery != "" && c.Review.Delivery != r.Delivery {
		return move("deliver", r.Owner.Parent.Turn, string(c.Review.Delivery), string(r.Delivery))
	}
	return nil
}
