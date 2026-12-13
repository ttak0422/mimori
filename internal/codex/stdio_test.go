package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestInterleavedFrames(t *testing.T) {
	p := Process{out: scanner(strings.NewReader(`{"method":"turn/started","params":{}}
{"method":"item/fileChange/requestApproval","id":1,"params":{}}
{"id":1,"result":{}}
{"method":"item/commandExecution/requestApproval","id":"r1","params":{}}
{"id":9007199254740993,"error":{"code":-1,"message":"example"}}
`))}
	for _, want := range []struct{ method, id string }{{"turn/started", ""}, {"item/fileChange/requestApproval", "1"}, {"", "1"}, {"item/commandExecution/requestApproval", `"r1"`}, {"", "9007199254740993"}} {
		f, err := p.Receive()
		if err != nil || f.Method != want.method || string(f.ID) != want.id {
			t.Fatal(f, err)
		}
	}
	if _, err := p.Receive(); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}
func TestMalformedFrames(t *testing.T) {
	for _, raw := range []string{`{}`, `{"result":null}`, `{"id":1.2,"result":{}}`, `{"id":1,"error":{},"result":{}}`, `{"method":"note","result":{}}`, `{"id":null,"result":{}}`, `not-json`} {
		p := Process{out: scanner(strings.NewReader(raw))}
		if _, err := p.Receive(); !errors.Is(err, ErrFrame) {
			t.Errorf("accepted %s", raw)
		}
	}
}
func TestRejectImplicitEnvironment(t *testing.T) {
	if p, err := Start(context.Background(), Config{Dir: t.TempDir(), Binary: "/bin/echo"}); err == nil {
		p.Close()
		t.Fatal("inherited environment")
	}
}
func TestReply(t *testing.T) {
	r, w := io.Pipe()
	p := Process{in: w, out: scanner(r)}
	defer w.Close()
	defer r.Close()
	done := make(chan error, 1)
	go func() {
		done <- p.Send(Frame{ID: json.RawMessage(`"r1"`), Result: json.RawMessage(`{"decision":"decline"}`)})
	}()
	f, err := p.Receive()
	if err != nil || string(f.Result) != `{"decision":"decline"}` {
		t.Fatal(err, f)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
