// Package turn tracks one provider turn under a single daemon event loop.
// The owner serializes input, persists state, and sends commands to providers.
package turn

import (
	"errors"
	"slices"
)

// Key scopes a provider turn to a unique daemon connection. Connection must
// change when the provider process is replaced, even across daemon restarts.
type Key struct {
	Connection string
	Thread     string
	Turn       string
}

type Status string

const (
	Running      Status = "running"
	Waiting      Status = "waiting"
	Stopping     Status = "stopping"
	Disconnected Status = "disconnected"
	Completed    Status = "completed"
	Failed       Status = "failed"
	Interrupted  Status = "interrupted"
)

var (
	ErrIdentity = errors.New("unknown or stale turn")
	ErrState    = errors.New("invalid turn transition")
	ErrRequest  = errors.New("invalid or expired approval request")
)

type Turn struct {
	key    Key
	status Status
	// Keep resolved IDs until the turn ends. Redelivery cannot reopen a prompt.
	requests map[string]bool
}

func Start(k Key) (*Turn, error) {
	if k.Connection == "" || k.Thread == "" || k.Turn == "" {
		return nil, ErrIdentity
	}
	return &Turn{key: k, status: Running, requests: make(map[string]bool)}, nil
}

type Snapshot struct {
	Key     Key
	Status  Status
	Pending []string
}

func (t *Turn) Snapshot() Snapshot {
	s := Snapshot{Key: t.key, Status: t.status}
	for id, pending := range t.requests {
		if pending {
			s.Pending = append(s.Pending, id)
		}
	}
	slices.Sort(s.Pending)
	return s
}

func (t *Turn) live(k Key) error {
	if t.key != k {
		return ErrIdentity
	}
	if t.status != Running && t.status != Waiting {
		return ErrState
	}
	return nil
}

func (t *Turn) Request(k Key, id string) error {
	if err := t.live(k); err != nil {
		return err
	}
	if _, seen := t.requests[id]; id == "" || seen {
		return ErrRequest
	}
	t.requests[id] = true
	t.status = Waiting
	return nil
}

// Claim reserves a decision for one delivery only. If delivery is ambiguous,
// disconnect and reconcile with the provider instead of replaying the answer.
func (t *Turn) Claim(k Key, id string) error {
	if err := t.live(k); err != nil {
		return err
	}
	if !t.requests[id] {
		return ErrRequest
	}
	t.requests[id] = false
	for _, pending := range t.requests {
		if pending {
			return nil
		}
	}
	t.status = Running
	return nil
}

// Stop invalidates pending decisions but does not predict the provider outcome.
func (t *Turn) Stop(k Key) error {
	if err := t.live(k); err != nil {
		return err
	}
	t.status = Stopping
	t.requests = nil
	return nil
}

// Disconnect freezes this connection. Recovery creates a new turn binding
// after the daemon obtains an authoritative provider snapshot.
func (t *Turn) Disconnect(k Key) error {
	if t.key != k {
		return ErrIdentity
	}
	switch t.status {
	case Running, Waiting, Stopping:
		t.status = Disconnected
		t.requests = nil
		return nil
	default:
		return ErrState
	}
}

// Finish consumes a provider outcome. Completion may win a cancellation race.
func (t *Turn) Finish(k Key, outcome Status) error {
	if t.key != k {
		return ErrIdentity
	}
	if outcome != Failed && outcome != Completed && outcome != Interrupted {
		return ErrState
	}
	switch t.status {
	case Running, Waiting, Stopping:
		t.status = outcome
		t.requests = nil
		return nil
	case outcome:
		return nil
	default:
		return ErrState
	}
}
