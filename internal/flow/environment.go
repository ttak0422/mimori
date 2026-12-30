package flow

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/gateway"
	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/state"
)

type Machine struct {
	ID, Local, Status, Reason string
	Endpoint                  gateway.Endpoint
	Info                      gateway.Info
	Rev, Checked              int64
}

func (e *Engine) machineFile(id string) string { return filepath.Join(e.Root, "peers", id+".json") }
func (e *Engine) Machine(ctx context.Context, id string) (Machine, error) {
	var m Machine
	if !name.MatchString(id) {
		return m, errors.New("invalid link identity")
	}
	o, err := e.read(ctx).Get("machine", id, &m)
	if err != nil {
		return m, err
	}
	if m.ID != id || m.Rev != o.Rev || m.Info.Grant.ID != id {
		return Machine{}, errors.New("invalid connection record")
	}
	if m.Status != "disconnected" && m.Status != "revoked" && m.Info.Grant.Expires <= e.Now() {
		m.Status = "expired"
		m.Reason = "the remote grant expired"
	}
	return m, nil
}
func (e *Engine) Machines(ctx context.Context) ([]Machine, error) {
	objects, err := e.read(ctx).List("machine")
	if err != nil {
		return nil, err
	}
	rows := []Machine{}
	for _, o := range objects {
		m, err := e.Machine(ctx, o.ID)
		if err != nil {
			return nil, err
		}
		rows = append(rows, m)
	}
	return rows, nil
}
func (m *Machine) save(tx *journal.Tx, action string) error {
	o := journal.Object{Kind: "machine", ID: m.ID, Status: m.Status, Rev: m.Rev}
	m.Rev = o.Rev + 1
	m.Checked = tx.Now
	return tx.Save(o, m, action)
}
func checkPeer(info *gateway.Info, c access.Credential) error {
	if info == nil || info.Device.ID != c.Environment || info.Grant.Environment != c.Environment || info.Grant.ID != c.Grant || info.Grant.Peer != c.Peer || info.Grant.Kind != "machine" || info.Grant.Status != "granted" {
		return gateway.ErrWrongPeer
	}
	return nil
}

func (e *Engine) Connect(ctx context.Context, endpoint gateway.Endpoint, credential string) (Machine, error) {
	var m Machine
	if !endpoint.Valid() {
		return m, errors.New("choose one SSH host alias or an absolute local state directory")
	}
	self, err := access.Identity(ctx, e.Root)
	if err != nil {
		return m, err
	}
	c, err := access.ReadFile(credential)
	if err != nil {
		return m, err
	}
	if c.Peer != self.ID || c.Kind != "machine" || c.Environment == self.ID {
		return m, gateway.ErrWrongPeer
	}
	r, err := e.Exchange(ctx, endpoint, c, self.ID, gateway.Request{Operation: "info"})
	if err != nil {
		return m, err
	}
	if err = checkPeer(r.Info, c); err != nil {
		return m, err
	}
	if r.Info.Grant.Expires <= e.Now() {
		return m, access.ErrDenied
	}
	m = Machine{ID: c.Grant, Local: self.ID, Endpoint: endpoint, Status: "connected", Info: *r.Info}
	path := e.machineFile(c.Grant)
	if err = state.PrivateDir(filepath.Dir(path), true); err != nil {
		return Machine{}, err
	}
	err = e.write(ctx, func(tx *journal.Tx) error {
		var prev Machine
		_, err := tx.Get("machine", c.Grant, &prev)
		if err == nil {
			if prev.Status != "disconnected" && prev.Endpoint != endpoint {
				return errors.New("disconnect this link before changing its endpoint")
			}
			m.Rev = prev.Rev
		} else if !errors.Is(err, missing) {
			return err
		}
		if err = state.WriteJSON(path, c); err != nil {
			return err
		}
		return m.save(tx, "connected")
	})
	return m, err
}

func (e *Engine) peer(ctx context.Context, id string, q gateway.Request) (gateway.Reply, error) {
	m, err := e.Machine(ctx, id)
	if err != nil {
		return gateway.Reply{}, err
	}
	if m.Status == "expired" || m.Status == "revoked" {
		return gateway.Reply{}, access.ErrDenied
	}
	if m.Status == "disconnected" {
		return gateway.Reply{}, gateway.ErrDisconnected
	}
	self, err := access.Identity(ctx, e.Root)
	if err != nil || self.ID != m.Local {
		return gateway.Reply{}, gateway.ErrWrongPeer
	}
	c, err := access.ReadFile(e.machineFile(id))
	if err != nil || c.Peer != self.ID || c.Grant != id || c.Kind != "machine" || c.Environment != m.Info.Device.ID {
		return gateway.Reply{}, gateway.ErrWrongPeer
	}
	reply, exchangeErr := e.Exchange(ctx, m.Endpoint, c, self.ID, q)
	if exchangeErr == nil && q.Operation == "info" {
		exchangeErr = checkPeer(reply.Info, c)
	}
	status, reason := "connected", ""
	switch {
	case errors.Is(exchangeErr, access.ErrDenied):
		// A single denied write need not mean revocation. Probe with no side effects.
		if q.Operation == "info" {
			status, reason = "revoked", "remote grant rejected"
		}
	case errors.Is(exchangeErr, gateway.ErrWrongPeer):
		status, reason = "mismatch", "check environment identity"
	case errors.Is(exchangeErr, gateway.ErrDisconnected), errors.Is(exchangeErr, access.ErrUnavailable), errors.Is(exchangeErr, gateway.ErrUnavailable):
		status, reason = "offline", "waiting for a connection"
	}
	if exchangeErr == nil && q.Operation == "info" {
		if m.Info.Grant.Project != reply.Info.Grant.Project || m.Info.Grant.Provider != reply.Info.Grant.Provider || m.Info.Grant.Scope != reply.Info.Grant.Scope {
			return gateway.Reply{}, gateway.ErrWrongPeer
		}
		m.Info = *reply.Info
	}
	if q.Operation == "info" || m.Status != status {
		m.Status, m.Reason = status, reason
		if err = e.write(ctx, func(tx *journal.Tx) error { return m.save(tx, status) }); err != nil && !errors.Is(err, journal.Conflict) {
			return gateway.Reply{}, err
		}
	}
	return reply, exchangeErr
}
func (e *Engine) Probe(ctx context.Context, id string) (Machine, error) {
	_, err := e.peer(ctx, id, gateway.Request{Operation: "info"})
	m, readErr := e.Machine(ctx, id)
	if readErr != nil {
		return m, readErr
	}
	if err != nil && m.Reason == "" {
		return m, err
	}
	return m, nil
}

func (e *Engine) Disconnect(ctx context.Context, id string, rev int64) (Machine, error) {
	m, err := e.Machine(ctx, id)
	if err != nil {
		return m, err
	}
	if m.Rev != rev {
		return m, journal.Conflict
	}
	m.Status, m.Reason = "disconnected", "local authorization removed"
	err = e.write(ctx, func(tx *journal.Tx) error {
		if err := m.save(tx, "disconnected"); err != nil {
			return err
		}
		if err := os.Remove(e.machineFile(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
	return m, err
}

// Direct navigation is read-only. Mutations must go through the local
// remote-task receipt so loss and cancellation can be reconciled.
func (e *Engine) RemoteRead(ctx context.Context, id string, q gateway.Request) (gateway.Reply, error) {
	switch q.Operation {
	case "list", "status", "read", "result", "questions":
		return e.peer(ctx, id, q)
	}
	return gateway.Reply{}, gateway.ErrUnsupported
}
