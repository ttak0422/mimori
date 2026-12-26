package codex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

// TestAppServer uses the actual CLI and local model endpoint, never a user profile.
func TestAppServer(t *testing.T) {
	if os.Getenv("MIMORI_CODEX_TEST") != "1" {
		t.Skip("set MIMORI_CODEX_TEST=1 to run against Codex CLI")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		io.Copy(io.Discard, r.Body)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-ctx.Done():
		}
	}))
	defer server.Close()
	defer cancel()
	var thread string
	for pass := 0; pass < 2; pass++ {
		func() {
			p, err := Start(ctx, Config{
				Binary: binary, Dir: home, Env: []string{"HOME=" + home, "CODEX_HOME=" + home, "PATH=" + os.Getenv("PATH")},
				Overrides: []string{`model_provider="fixture"`, `model_providers.fixture.name="fixture"`, `model_providers.fixture.base_url="` + server.URL + `/v1"`, `model_providers.fixture.wire_api="responses"`, `model="gpt-5.4"`},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			var id int
			var ended bool
			type data struct {
				Thread struct{ ID string }
				Turn   struct{ ID, Status string }
				TurnID string
			}
			read := func() Frame {
				f, err := p.Receive()
				if err != nil {
					t.Fatal(err)
				}
				if f.Method == "turn/completed" {
					var event data
					if json.Unmarshal(f.Params, &event) != nil || event.Turn.Status != "interrupted" {
						t.Fatal("expected interrupted outcome")
					}
					ended = true
				}
				if f.Method != "" && f.ID != nil {
					t.Fatal("unexpected server request", f.Method)
				}
				return f
			}
			call := func(method, params string) data {
				id++
				n := strconv.Itoa(id)
				if err := p.Send(Frame{Method: method, ID: json.RawMessage(n), Params: json.RawMessage(params)}); err != nil {
					t.Fatal(err)
				}
				for {
					f := read()
					if string(f.ID) != n {
						continue
					}
					var out data
					if f.Error != nil || json.Unmarshal(f.Result, &out) != nil {
						t.Fatal(method, "failed")
					}
					return out
				}
			}
			call("initialize", `{"clientInfo":{"name":"mimori_test","version":"0.1"}}`)
			if err := p.Send(Frame{Method: "initialized"}); err != nil {
				t.Fatal(err)
			}
			if pass == 1 {
				if call("thread/resume", `{"threadId":"`+thread+`"}`).Thread.ID != thread {
					t.Fatal("resumed different thread")
				}
				return
			}
			thread = call("thread/start", `{"approvalPolicy":"on-request","sandbox":"read-only"}`).Thread.ID
			if thread == "" {
				t.Fatal("missing thread ID")
			}
			turn := call("turn/start", `{"threadId":"`+thread+`","input":[{"type":"text","text":"fixture"}]}`).Turn.ID
			if turn == "" {
				t.Fatal("missing turn ID")
			}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("no local request")
			}
			receipt := call("turn/steer", `{"threadId":"`+thread+`","expectedTurnId":"`+turn+`","input":[{"type":"text","text":"correct the fixture"}]}`)
			if receipt.TurnID != turn {
				t.Fatal("steer did not target the same turn")
			}
			call("turn/interrupt", `{"threadId":"`+thread+`","turnId":"`+turn+`"}`)
			for !ended {
				read()
			}
		}()
	}
}
