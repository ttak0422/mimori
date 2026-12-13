package turn

import (
	"slices"
	"testing"
)

var key = Key{"connection", "thread", "turn"}

func require(t *testing.T, got, want error) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}
func fresh(t *testing.T) *Turn {
	t.Helper()
	tr, err := Start(key)
	require(t, err, nil)
	return tr
}
func expect(t *testing.T, tr *Turn, status Status, ids ...string) {
	t.Helper()
	s := tr.Snapshot()
	if s.Key != key || s.Status != status || !slices.Equal(s.Pending, ids) {
		t.Fatalf("unexpected snapshot %+v", s)
	}
}
func TestDecisions(t *testing.T) {
	tr := fresh(t)
	expect(t, tr, Running)
	require(t, tr.Request(key, ""), ErrRequest)
	require(t, tr.Request(key, "b"), nil)
	require(t, tr.Request(key, "a"), nil)
	require(t, tr.Request(key, "a"), ErrRequest)
	tr.Snapshot().Pending[0] = "forged"
	expect(t, tr, Waiting, "a", "b")
	require(t, tr.Claim(key, "a"), nil)
	require(t, tr.Claim(key, "a"), ErrRequest)
	require(t, tr.Request(key, "a"), ErrRequest)
	expect(t, tr, Waiting, "b")
	require(t, tr.Claim(key, "b"), nil)
	expect(t, tr, Running)
}
func TestIdentity(t *testing.T) {
	tr := fresh(t)
	require(t, tr.Request(key, "id"), nil)
	for _, k := range []Key{{"other", key.Thread, key.Turn}, {key.Connection, "other", key.Turn}, {key.Connection, key.Thread, "other"}} {
		require(t, tr.Claim(k, "id"), ErrIdentity)
		require(t, tr.Request(k, "new"), ErrIdentity)
		require(t, tr.Stop(k), ErrIdentity)
		require(t, tr.Disconnect(k), ErrIdentity)
		require(t, tr.Finish(k, Completed), ErrIdentity)
	}
	expect(t, tr, Waiting, "id")
	for _, k := range []Key{{"", key.Thread, key.Turn}, {key.Connection, "", key.Turn}, {key.Connection, key.Thread, ""}} {
		_, err := Start(k)
		require(t, err, ErrIdentity)
	}
}
func TestStopRace(t *testing.T) {
	for _, end := range []Status{Completed, Interrupted, Failed} {
		tr := fresh(t)
		require(t, tr.Request(key, "id"), nil)
		require(t, tr.Stop(key), nil)
		require(t, tr.Stop(key), ErrState)
		require(t, tr.Claim(key, "id"), ErrState)
		require(t, tr.Finish(key, Running), ErrState)
		expect(t, tr, Stopping)
		require(t, tr.Finish(key, end), nil)
		require(t, tr.Finish(key, end), nil)
		require(t, tr.Disconnect(key), ErrState)
		if end != Completed {
			require(t, tr.Finish(key, Completed), ErrState)
		}
		expect(t, tr, end)
	}
}
func TestDisconnect(t *testing.T) {
	for _, stop := range []bool{false, true} {
		tr := fresh(t)
		require(t, tr.Request(key, "id"), nil)
		if stop {
			require(t, tr.Stop(key), nil)
		}
		require(t, tr.Disconnect(key), nil)
		require(t, tr.Claim(key, "id"), ErrState)
		require(t, tr.Finish(key, Completed), ErrState)
		expect(t, tr, Disconnected)
		next := key
		next.Connection = "replacement"
		resumed, err := Start(next)
		require(t, err, nil)
		require(t, resumed.Request(next, "id"), nil)
		require(t, resumed.Claim(key, "id"), ErrIdentity)
		require(t, resumed.Claim(next, "id"), nil)
	}
}
