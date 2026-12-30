package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ttak0422/mimori/v2/internal/state"
)

type ServiceStatus struct {
	Protocol int
	Running  bool
	PID      int    `json:",omitempty"`
	Next     int64  `json:",omitempty"`
	Warning  string `json:",omitempty"`
}

func endpoint(root string, create bool) (string, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if err = state.PrivateDir(real, false); err != nil {
		return "", err
	}
	dir := state.SocketDir(real)
	if err = state.PrivateDir(dir, create); err != nil {
		return "", err
	}
	return filepath.Join(dir, "coordinate.sock"), nil
}
func Service(root, op string) (ServiceStatus, error) {
	var v ServiceStatus
	path, err := endpoint(root, false)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	c, err := net.DialTimeout("unix", path, time.Second)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	if err = json.NewEncoder(c).Encode(op); err != nil {
		return v, err
	}
	if err = json.NewDecoder(c).Decode(&v); err != nil {
		return v, err
	}
	if v.Protocol != 1 {
		return v, errors.New("incompatible coordinator")
	}
	return v, nil
}
func Ensure(ctx context.Context, root string) (ServiceStatus, error) {
	v, err := Service(root, "wake")
	if err == nil && v.Running {
		return v, nil
	}
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return v, err
	}
	exe, err := os.Executable()
	if err != nil {
		return v, err
	}
	cmd := exec.Command(exe, "coordinator", "serve", "--state-dir", root)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return v, err
	}
	go cmd.Wait()
	for range 100 {
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
		if v, err = Service(root, "wake"); err == nil && v.Running {
			return v, nil
		}
	}
	return v, errors.New("coordinator unavailable. Start coordinator serve to diagnose the accepted request")
}
func (e *Engine) Serve(ctx context.Context, keep bool) error {
	w, err := Acquire(e)
	if err != nil {
		return err
	}
	defer w.Close()
	path, err := endpoint(e.Root, true)
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type request struct {
		op    string
		reply chan ServiceStatus
	}
	query := make(chan request)
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			var op string
			if json.NewDecoder(c).Decode(&op) == nil && (op == "status" || op == "wake" || op == "stop") {
				req := request{op, make(chan ServiceStatus, 1)}
				select {
				case query <- req:
					select {
					case v := <-req.reply:
						_ = json.NewEncoder(c).Encode(v)
					case <-ctx.Done():
					}
				case <-time.After(time.Second):
				case <-ctx.Done():
				}
			}
			_ = c.Close()
			if op == "stop" {
				cancel()
				return
			}
		}
	}()
	idle := time.Now()
	v := ServiceStatus{Protocol: 1, Running: true, PID: os.Getpid()}
	for ctx.Err() == nil {
		if err = w.Tick(ctx); err != nil && ctx.Err() == nil {
			v.Warning = fmt.Sprintf("waiting for storage recovery (%T)", err)
		} else {
			v.Warning = ""
		}
		v.Next, err = w.Next(ctx)
		if err != nil && ctx.Err() == nil {
			v.Warning = "cannot read next deadline"
		}
		if v.Next > 0 || len(w.external) > 0 || len(w.active) > 0 || v.Warning != "" {
			idle = time.Now()
		}
		if !keep && time.Since(idle) > 5*time.Second {
			return nil
		}
		delay := time.Second
		if v.Next > 0 {
			delay = time.Duration(max(int64(15), min(int64(5000), v.Next-e.Now()))) * time.Millisecond
		}
		if len(w.external) > 0 && delay < 250*time.Millisecond {
			delay = 250 * time.Millisecond
		}
		if v.Warning != "" {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case req := <-query:
			if req.op == "wake" {
				idle = time.Now()
			}
			req.reply <- v
		case <-w.ready:
		case <-time.After(delay):
		}
	}
	return nil
}
