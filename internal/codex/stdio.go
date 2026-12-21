// Package codex owns a single Codex App Server stdio connection.
// One reader drains frames continuously, including while a request is pending.
// The daemon owns request correlation and user decisions.
package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"sync"
)

type Config struct {
	Binary string
	Dir    string
	Env    []string
	// Overrides are individual key=value arguments for the local app server.
	Overrides []string
}

// Frame preserves string and integer IDs, including integers larger than 2^53.
// A method with an ID is a server request, not a reply to a client request.
type Frame struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

var ErrFrame = errors.New("invalid Codex frame")

func (f Frame) valid() bool {
	if len(f.ID) > 0 {
		var id any
		if json.Unmarshal(f.ID, &id) != nil {
			return false
		}
		switch id.(type) {
		case string:
		case float64:
			var n int64
			if json.Unmarshal(f.ID, &n) != nil {
				return false
			}
		default:
			return false
		}
	}
	if f.Method != "" {
		return f.Result == nil && f.Error == nil
	}
	return len(f.ID) > 0 && f.Params == nil && (f.Result != nil) != (f.Error != nil) && string(f.Error) != "null"
}

type Process struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	in     io.WriteCloser
	out    *bufio.Scanner
	write  sync.Mutex
	once   sync.Once
}

// Start requires an explicit environment so nil cannot inherit daemon credentials.
// The context is the connection lifetime, independent of any editor connection.
func Start(ctx context.Context, c Config) (*Process, error) {
	if c.Env == nil || !filepath.IsAbs(c.Dir) || !filepath.IsAbs(c.Binary) {
		return nil, errors.New("absolute binary, working directory and explicit environment required")
	}
	args := []string{"app-server", "--listen", "stdio://"}
	for _, v := range c.Overrides {
		args = append(args, "-c", v)
	}
	child, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(child, c.Binary, args...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		in.Close()
		out.Close()
		return nil, err
	}
	return &Process{cmd: cmd, cancel: cancel, in: in, out: scanner(out)}, nil
}

func scanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), 16<<20)
	return s
}

// Send serializes concurrent writers. A failed write ends the connection
// because the provider may have consumed part or all of the frame.
func (p *Process) Send(f Frame) error {
	if !f.valid() {
		return ErrFrame
	}
	p.write.Lock()
	defer p.write.Unlock()
	if err := json.NewEncoder(p.in).Encode(f); err != nil {
		p.cancel()
		return err
	}
	return nil
}

// Receive returns one frame in wire order. Any error is terminal. Call Close
// to reap the process and do not replay pending commands automatically.
func (p *Process) Receive() (Frame, error) {
	if !p.out.Scan() {
		if err := p.out.Err(); err != nil {
			return Frame{}, err
		}
		return Frame{}, io.EOF
	}
	var f Frame
	if json.Unmarshal(p.out.Bytes(), &f) != nil || !f.valid() {
		return Frame{}, ErrFrame
	}
	return f, nil
}

// Close can interrupt a blocked reader. The owner closes the connection
// when the daemon shuts down, not when an editor detaches.
func (p *Process) Close() {
	p.once.Do(func() { p.cancel(); p.in.Close(); p.cmd.Wait() })
}
