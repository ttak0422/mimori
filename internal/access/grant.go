// Package access owns the local identities and non-transitive grants used
// by external clients. A grant never confers the ability to mint a grant.
package access

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/state"
)

const book = "access.db"

var identifier = regexp.MustCompile("^[a-f0-9]{32}$")
var ErrDenied = errors.New("access denied or expired")
var ErrUnavailable = errors.New("authorization store unavailable")
var ErrBudget = errors.New("grant run limit reached")

type Device struct{ ID, Name string }
type Request struct {
	Name, Kind, Peer, Scope, Provider, Project string
	Expires                                    int64
	MaxRuns                                    int
	ReadExisting, History, AllowTransfer       bool
}
type Grant struct {
	Request
	ID, Environment, Status string
	Created                 int64
	Used                    int
}
type record struct {
	Grant
	Digest, ProjectKey string
}
type Credential struct {
	Grant, Environment, Peer, Kind, Secret string
}

func Identity(ctx context.Context, root string) (Device, error) {
	var device Device
	db, err := journal.Open(root, book, false)
	if err != nil {
		return device, err
	}
	defer db.Close()
	_, err = db.Read(ctx, time.Now().UnixMilli()).Get("device", "local", &device)
	if errors.Is(err, journal.Missing) {
		return device, errors.New("initialize the local environment first")
	}
	return device, err
}

func validName(name string) bool {
	return strings.TrimSpace(name) != "" && len(name) <= 100 && strings.IndexFunc(name, unicode.IsControl) < 0
}
func Init(ctx context.Context, root, name string) (Device, error) {
	var d Device
	if !validName(name) {
		return d, errors.New("expected an environment name")
	}
	db, err := journal.Open(root, book, true)
	if err != nil {
		return d, err
	}
	defer db.Close()
	err = db.Update(ctx, time.Now().UnixMilli(), func(tx *journal.Tx) error {
		_, err := tx.Get("device", "local", &d)
		if err == nil {
			if d.Name != name {
				return errors.New("this environment is already initialized")
			}
			return nil
		}
		if !errors.Is(err, journal.Missing) {
			return err
		}
		d = Device{ID: journal.ID(), Name: name}
		return tx.Save(journal.Object{Kind: "device", ID: "local", Status: "ready"}, d, "initialized")
	})
	return d, err
}

func resolve(root, id string) (string, error) {
	reg, err := project.Read(root)
	if err != nil {
		return "", ErrUnavailable
	}
	p, err := reg.Find(id)
	if err != nil || len(p.Repositories) == 0 {
		return "", ErrDenied
	}
	// A re-registration or a replaced repository invalidates prior approval.
	ids := []string{p.ID, p.Registration}
	for _, r := range p.Repositories {
		ids = append(ids, r.Location.Repository, r.Location.Identity, r.Origin)
	}
	return journal.Hash(ids), nil
}

func Issue(ctx context.Context, root string, q Request, file string) (Grant, error) {
	var g Grant
	d, err := Identity(ctx, root)
	if err != nil {
		return g, err
	}
	now := time.Now().UnixMilli()
	if !validName(q.Name) || q.Kind != "mcp" && q.Kind != "machine" || q.Kind == "machine" && (!identifier.MatchString(q.Peer) || q.Peer == d.ID) || q.Kind == "mcp" && (q.Peer != "" || q.AllowTransfer) ||
		!slices.Contains([]string{"read", "plan", "run"}, q.Scope) || q.Provider != "codex" && q.Provider != "claude-code" || q.Expires <= now || q.Expires > now+30*86400000 || q.MaxRuns < 0 || q.MaxRuns > 4096 || q.Scope == "read" && (q.AllowTransfer || q.MaxRuns > 0 || q.History) || q.AllowTransfer && !q.History {
		return g, errors.New("check grant type, peer, provider, project, access scope, retention and expiry (up to 30 days)")
	}
	if q.Scope == "read" {
		q.ReadExisting = true
	} else if q.MaxRuns == 0 {
		q.MaxRuns = 16
	}
	projectKey, err := resolve(root, q.Project)
	if err != nil {
		return g, err
	}
	if !filepath.IsAbs(file) || state.PrivateDir(filepath.Dir(file), false) != nil {
		return g, errors.New("choose a new credential file in a private directory")
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return g, errors.New("cannot exclusively create the credential file")
	}
	ok := false
	defer func() {
		f.Close()
		if !ok {
			_ = os.Remove(file)
		}
	}()
	g = Grant{ID: journal.ID(), Request: q, Environment: d.ID, Created: now, Status: "granted"}
	c := Credential{Grant: g.ID, Peer: q.Peer, Environment: d.ID, Kind: q.Kind, Secret: journal.ID() + journal.ID()}
	if err = json.NewEncoder(f).Encode(c); err != nil {
		return Grant{}, err
	}
	if err = f.Sync(); err != nil {
		return Grant{}, err
	}
	db, err := journal.Open(root, book, true)
	if err != nil {
		return Grant{}, err
	}
	defer db.Close()
	err = db.Update(ctx, now, func(tx *journal.Tx) error {
		return tx.Save(journal.Object{Kind: "grant", ID: g.ID, Status: g.Status, Expires: q.Expires}, record{g, journal.Hash(c), projectKey}, "granted")
	})
	if err != nil {
		return Grant{}, err
	}
	ok = true
	return g, nil
}
func ReadFile(path string) (Credential, error) {
	var c Credential
	if state.ReadJSON(path, &c) != nil || !identifier.MatchString(c.Grant) || !identifier.MatchString(c.Environment) || len(c.Secret) != 64 {
		return Credential{}, ErrDenied
	}
	return c, nil
}
func Inspect(ctx context.Context, root string) ([]Grant, error) {
	db, err := journal.Open(root, book, false)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx := db.Read(ctx, time.Now().UnixMilli())
	all, err := tx.List("grant")
	if err != nil {
		return nil, err
	}
	out := []Grant{}
	for _, o := range all {
		var rec record
		if err := journal.Decode(o.Body, &rec); err != nil {
			return nil, err
		}
		if rec.Status == "granted" && rec.Expires <= tx.Now {
			rec.Status = "expired"
		}
		out = append(out, rec.Grant)
	}
	return out, nil
}
func Revoke(ctx context.Context, root, id string) (Grant, error) {
	var rec record
	db, err := journal.Open(root, book, true)
	if err != nil {
		return Grant{}, err
	}
	defer db.Close()
	err = db.Update(ctx, time.Now().UnixMilli(), func(tx *journal.Tx) error {
		o, err := tx.Get("grant", id, &rec)
		if err != nil {
			return err
		}
		if rec.Status == "revoked" {
			return nil
		}
		o.Status, rec.Status, rec.Digest = "revoked", "revoked", ""
		return tx.Save(o, rec, "revoked")
	})
	return rec.Grant, err
}

func valid(tx *journal.Tx, root, id string, c *Credential) (record, error) {
	var v record
	_, err := tx.Get("grant", id, &v)
	if err != nil && !errors.Is(err, journal.Missing) {
		return v, ErrUnavailable
	}
	if err != nil || v.ID != id || v.Status != "granted" || v.Expires <= tx.Now || c != nil && subtle.ConstantTimeCompare([]byte(v.Digest), []byte(journal.Hash(*c))) != 1 {
		return record{}, ErrDenied
	}
	var d Device
	if _, err = tx.Get("device", "local", &d); err != nil {
		return record{}, ErrUnavailable
	}
	key, err := resolve(root, v.Project)
	if err != nil {
		return record{}, err
	}
	if v.Environment != d.ID || v.ProjectKey != key {
		return record{}, ErrDenied
	}
	return v, nil
}
func read(ctx context.Context, root, id string, c *Credential) (Grant, error) {
	db, err := journal.Open(root, book, false)
	if err != nil {
		return Grant{}, ErrUnavailable
	}
	defer db.Close()
	rec, err := valid(db.Read(ctx, time.Now().UnixMilli()), root, id, c)
	return rec.Grant, err
}
func Authenticate(ctx context.Context, root string, c Credential, kind string) (Grant, error) {
	if c.Kind != kind || !identifier.MatchString(c.Grant) || len(c.Secret) != 64 {
		return Grant{}, ErrDenied
	}
	return read(ctx, root, c.Grant, &c)
}

// Bound checks the ceiling again at provider dispatch and at approval. It
// cannot authenticate a new client. Only the local runtime uses this path.
func Bound(ctx context.Context, root, id, provider, projectID string, plan, reviews, history bool) error {
	g, err := read(ctx, root, id, nil)
	if err != nil {
		return err
	}
	if g.Project != projectID || g.Provider != provider || g.Scope == "read" || g.Scope == "plan" && !plan || reviews || history && !g.History {
		return ErrDenied
	}
	return nil
}

// Reserve spends at most one unit for an identical request, including after
// a transport loss. A refused dispatch cannot be used to reset the ceiling.
func Reserve(ctx context.Context, root string, c Credential, key string, payload any) error {
	db, err := journal.Open(root, book, true)
	if err != nil {
		return ErrUnavailable
	}
	defer db.Close()
	return db.Update(ctx, time.Now().UnixMilli(), func(tx *journal.Tx) error {
		v, err := valid(tx, root, c.Grant, &c)
		if err != nil {
			return err
		}
		if v.Scope == "read" {
			return ErrDenied
		}
		if _, err = tx.Get("withdrawn", journal.Hash(Token(c.Grant, key)), nil); err == nil {
			return ErrDenied
		} else if !errors.Is(err, journal.Missing) {
			return ErrUnavailable
		}
		_, seen, err := tx.Reserve("grant/"+c.Grant, key, payload, "run", journal.ID())
		if err != nil || seen {
			return err
		}
		if v.Used >= v.MaxRuns {
			return ErrBudget
		}
		v.Used++
		o, err := tx.Get("grant", c.Grant, nil)
		if err != nil {
			return err
		}
		return tx.Save(o, v, "reserved")
	})
}

// A cancellation can reach the receiver before the request it names. Mark
// it durably so a delayed launch cannot win after a negative lookup.
func Token(id, key string) string { return "gateway/" + id + "/" + journal.Hash(key) }
func Withdraw(ctx context.Context, root string, c Credential, key string) error {
	db, err := journal.Open(root, book, true)
	if err != nil {
		return ErrUnavailable
	}
	defer db.Close()
	return db.Update(ctx, time.Now().UnixMilli(), func(tx *journal.Tx) error {
		r, err := valid(tx, root, c.Grant, &c)
		if err != nil {
			return err
		}
		if r.Scope == "read" || r.Kind != "machine" {
			return ErrDenied
		}
		id := journal.Hash(Token(r.ID, key))
		if _, err = tx.Get("withdrawn", id, nil); err == nil {
			return nil
		} else if !errors.Is(err, journal.Missing) {
			return err
		}
		return tx.Save(journal.Object{Kind: "withdrawn", ID: id, Status: "cancelled", Expires: r.Expires}, struct{}{}, "withdrawn")
	})
}
func IsWithdrawn(ctx context.Context, root, digest string) error {
	db, err := journal.Open(root, book, false)
	if err != nil {
		return ErrUnavailable
	}
	defer db.Close()
	_, err = db.Read(ctx, time.Now().UnixMilli()).Get("withdrawn", digest, nil)
	if err == nil {
		return ErrDenied
	}
	if !errors.Is(err, journal.Missing) {
		return ErrUnavailable
	}
	return nil
}

// TransferBound checks the single-hop permission at import commit, after
// checkout resolution. It is narrower than ordinary remote execution.
func TransferBound(ctx context.Context, root, id, peer, provider, projectID string, plan bool) error {
	g, err := read(ctx, root, id, nil)
	if err != nil {
		return err
	}
	if g.Kind != "machine" || g.Peer != peer || !g.AllowTransfer || !g.History || g.Project != projectID || g.Provider != provider || g.Scope == "read" || g.Scope == "plan" && !plan {
		return ErrDenied
	}
	return nil
}
