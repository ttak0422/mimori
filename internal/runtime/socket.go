package runtime

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func private(dir string, create bool) error {
	if !filepath.IsAbs(dir) {
		return errors.New("absolute state path required")
	}
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return fmt.Errorf("expected private directory (0700): %s", dir)
	}
	return nil
}

func endpoint(dir, provider string, create bool) (stateDir, socketPath string, err error) {
	if provider != "codex" && provider != "claude-code" && provider != "bedrock" && provider != "claude" {
		return "", "", errors.New("unknown provider")
	}
	if err := private(dir, create); err != nil {
		return dir, "", err
	}
	// The lock and socket must agree even if editors spell the same state
	// root differently (for example /var and /private/var on macOS).
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return dir, "", err
	}
	// Darwin limits the sockaddr path to 104 bytes.
	root := fmt.Sprintf("/tmp/mimori-%d-%x", os.Getuid(), sha256.Sum256([]byte(real)))
	if err := private(root, create); err != nil {
		return real, "", err
	}
	return real, filepath.Join(root, "run.sock"), nil
}

func Call(q Request) (Response, error) {
	var result Response
	if q.Op == "probe" {
		switch q.Provider {
		case "codex":
			if _, err := exec.LookPath("codex"); err != nil {
				return result, errors.New("codex is not on PATH")
			}
		case "claude-code":
			if node == "" || bridge == "" {
				return result, errors.New("this build does not include the Claude SDK")
			}
			_, err := claudeCLI()
			return result, err
		default:
			return result, errors.New("unknown provider")
		}
		return result, nil
	}
	if !filepath.IsAbs(q.Dir) {
		return result, errors.New("missing state directory")
	}
	// A list covers every supported adapter, including ones never used here.
	// Read existing sessions without creating state or starting a daemon.
	dir, path, err := endpoint(filepath.Join(q.Dir, q.Provider), q.Provider, q.Op != "list")
	if err != nil && !(q.Op == "list" && errors.Is(err, os.ErrNotExist)) {
		return result, err
	}
	dial := func() (net.Conn, error) { return net.DialTimeout("unix", path, 300*time.Millisecond) }
	var conn net.Conn
	if err == nil {
		conn, err = dial()
	}
	if err != nil {
		if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
			return result, err
		}
		// Opening a sidebar must not start a provider or pin a daemon environment.
		if q.Op == "list" {
			m, e := load(dir, q.Provider)
			if e != nil {
				return result, e
			}
			return m.handle(q), nil
		}
		exe, err := os.Executable()
		if err != nil {
			return result, err
		}
		cmd := exec.Command(exe, "serve", dir, q.Provider)
		cmd.Dir = "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return result, err
		}
		go cmd.Wait()
		for range 60 {
			time.Sleep(25 * time.Millisecond)
			conn, err = dial()
			if err == nil {
				break
			}
		}
		if err != nil {
			return result, fmt.Errorf("cannot start Mimori; check %s/threads.json: %w", dir, err)
		}
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	if err := json.NewEncoder(conn).Encode(q); err != nil {
		return result, err
	}
	err = json.NewDecoder(io.LimitReader(conn, 16<<20)).Decode(&result)
	return result, err
}

func Serve(dir, provider string) error {
	dir, path, err := endpoint(dir, provider, true)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	m, err := load(dir, provider)
	if err != nil {
		return err
	}
	defer m.close()
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(stop)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-stop:
			listener.Close()
		case <-done:
		}
	}()
	for {
		listener.SetDeadline(time.Now().Add(30 * time.Minute))
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			if e, ok := err.(net.Error); ok && e.Timeout() {
				m.Lock()
				busy := false
				for _, s := range m.threads {
					if s.active != nil {
						busy = true
						break
					}
				}
				m.Unlock()
				if busy {
					continue
				}
				return nil
			}
			return err
		}
		go func() {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			var q Request
			if json.NewDecoder(io.LimitReader(conn, 512<<10)).Decode(&q) == nil {
				result := m.handle(q)
				json.NewEncoder(conn).Encode(result)
			}
		}()
	}
}
