package runtime

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestSlowReadersAndWaitDisconnectDoNotStopOrBlockWork(t *testing.T) {
	m := claudeFixture(t)
	server := newSocketServer(m)
	// Small independent limits make it practical to fill every non-control lane.
	server.wait = make(chan struct{}, 1)
	server.detail = make(chan struct{}, 2)
	server.other = make(chan struct{}, 1)
	open := func(q Request) net.Conn {
		t.Helper()
		client, conn := net.Pipe()
		t.Cleanup(func() { client.Close() })
		server.accept(conn)
		q.Provider = m.provider
		if q.Action != "" {
			q.Op = "thread"
			q.Protocol = ProtocolVersion
		}
		client.SetDeadline(time.Now().Add(4 * time.Second))
		if err := json.NewEncoder(client).Encode(q); err != nil {
			t.Fatal(err)
		}
		return client
	}
	request := func(q Request) Response {
		t.Helper()
		client := open(q)
		defer client.Close()
		var res Response
		if err := json.NewDecoder(client).Decode(&res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	waitFor := func(lane chan struct{}, want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for len(lane) != want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if got := len(lane); got != want {
			t.Fatalf("lane occupancy %d, want %d", got, want)
		}
	}

	first := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "stay running", Options: Options{Token: "slow"}})
	awaitReview(t, m, first.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	second := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "approve", Options: Options{Token: "approval"}})
	approval := issue(t, m, "wait", second.ID, Request{Run: second.RunID, Options: Options{Timeout: 3000}})
	if len(approval.Pending) != 1 {
		t.Fatal(approval)
	}
	q := Request{ID: first.ID, Run: first.RunID, Options: Options{Action: "wait", Timeout: 45000}}
	waiting := open(q)
	waitFor(server.wait, 1)
	if res := request(q); !strings.Contains(res.Error, "concurrent") {
		t.Fatal(res)
	}
	waiting.Close()
	waitFor(server.wait, 0)
	waiting = open(q)
	waitFor(server.wait, 1)

	detail := Request{Op: "list", ID: first.ID}
	slow := []net.Conn{open(detail), open(detail), open(Request{ID: first.ID, Options: Options{Action: "status"}})}
	waitFor(server.detail, 2)
	waitFor(server.other, 1)
	if res := request(detail); !strings.Contains(res.Error, "concurrent") {
		t.Fatal(res)
	}
	if res := request(Request{ID: first.ID, Options: Options{Action: "read"}}); !strings.Contains(res.Error, "concurrent") {
		t.Fatal(res)
	}
	if summary := request(Request{Op: "list"}); summary.Error != "" || len(summary.Threads) != 2 || summary.Text != "" {
		t.Fatal(summary)
	}
	if res := request(Request{Op: "allow", ID: second.ID, Run: second.RunID, Decision: approval.Pending[0].ID}); res.Error != "" {
		t.Fatal(res)
	}
	complete(t, m, second.ID, second.RunID)
	if res := request(Request{Op: "stop", ID: first.ID, Run: first.RunID}); res.Error != "" {
		t.Fatal(res)
	}
	var done Response
	if err := json.NewDecoder(waiting).Decode(&done); err != nil || done.Status != turn.Interrupted || done.Timeout {
		t.Fatal(done, err)
	}
	waiting.Close()
	for _, c := range slow {
		c.Close()
	}
	waitFor(server.open, 0)
}
