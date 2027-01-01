package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/ttak0422/mimori/v2/internal/state"
)

func endpoint(dir, provider string, create bool) (stateDir, socketPath string, err error) {
	if provider != "codex" && provider != "claude-code" && provider != "bedrock" && provider != "claude" {
		return "", "", errors.New("unknown provider")
	}
	if err := state.PrivateDir(dir, create); err != nil {
		return dir, "", err
	}
	// The lock and socket must agree even if editors spell the same state
	// root differently (for example /var and /private/var on macOS).
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return dir, "", err
	}
	root := state.SocketDir(real)
	if err := state.PrivateDir(root, create); err != nil {
		return real, "", err
	}
	return real, filepath.Join(root, "run.sock"), nil
}

func Call(q Request) (Response, error) {
	var result Response
	if q.Op == "models" {
		return listModels(q.Provider, q.Cwd)
	}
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
	read := readOnly(q)
	dir, path, err := endpoint(filepath.Join(q.Dir, q.Provider), q.Provider, !read)
	if err != nil && !(read && errors.Is(err, os.ErrNotExist)) {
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
		if read {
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
		command := "serve"
		if q.Op == "load-history" {
			command = "serve-history"
		}
		cmd := exec.Command(exe, command, dir, q.Provider)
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
	deadline := 4 * time.Second
	if q.Op == "thread" {
		deadline = 52 * time.Second
	}
	conn.SetDeadline(time.Now().Add(deadline))
	if err := json.NewEncoder(conn).Encode(q); err != nil {
		return result, err
	}
	err = json.NewDecoder(io.LimitReader(conn, 16<<20)).Decode(&result)
	if err == nil && q.Op == "thread" && result.Error == "" && result.Protocol != ProtocolVersion {
		return Response{}, errors.New("incompatible daemon, inspect the request before retrying")
	}
	return result, err
}

func Serve(dir, provider string) error { return ServeWith(dir, provider, nil) }
func ServeWith(dir, provider string, app Application) error {
	return serve(dir, provider, app, false)
}

// Opening an old conversation needs the daemon's single-writer lock for
// caching, but must not dispatch pending work in this or any other thread.
func ServeForHistory(dir, provider string, app Application) error {
	return serve(dir, provider, app, true)
}

func serve(dir, provider string, app Application, forHistory bool) error {
	dir, path, err := endpoint(dir, provider, true)
	if err != nil {
		return err
	}
	lock, err := state.Lock(filepath.Join(dir, "daemon.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	m, err := loadThreads(dir, provider, true)
	if err != nil {
		return err
	}
	defer m.close()
	m.application = app
	m.clearStaleSecrets()
	server := newSocketServer(m)
	if forHistory {
		server.beforeWrite = sync.OnceFunc(m.recoverAccepted)
	} else {
		m.recoverAccepted()
	}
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
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.Lock()
				if !m.closed {
					m.sweep(time.Now().UnixMilli())
				}
				m.Unlock()
			case <-done:
				return
			}
		}
	}()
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
					for _, b := range s.background {
						if !b.ended() && b.stop != nil {
							busy = true
						}
					}
					if s.active != nil || len(s.queue) > 0 {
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
		server.accept(conn)
	}
}

// Each request gets a separate connection. Reserve capacity for interventions
// even while editors are blocked reading large histories or waiting for turns.
type socketServer struct {
	manager                                     *manager
	beforeWrite                                 func()
	open, wait, detail, summary, control, other chan struct{}
}

func newSocketServer(m *manager) *socketServer {
	s := &socketServer{manager: m,
		wait: make(chan struct{}, 64), detail: make(chan struct{}, 8),
		summary: make(chan struct{}, 8), control: make(chan struct{}, 16), other: make(chan struct{}, 24)}
	// Limit undecoded frames too, allowing a burst of 16 new connections.
	s.open = make(chan struct{}, cap(s.wait)+cap(s.detail)+cap(s.summary)+cap(s.control)+cap(s.other)+16)
	return s
}

func (s *socketServer) accept(conn net.Conn) {
	select {
	case s.open <- struct{}{}:
		go func() {
			defer func() { <-s.open }()
			s.serve(conn)
		}()
	default:
		conn.Close()
	}
}

func (s *socketServer) lane(q Request) chan struct{} {
	op := q.Op
	if op == "thread" {
		op = q.Action
		if op == "wait" {
			return s.wait
		}
	}
	switch op {
	case "stop", "stop-tree", "force-stop", "answer", "secret", "allow", "deny", "background-stop":
		return s.control
	case "list":
		if q.ID == "" {
			return s.summary
		}
		return s.detail
	case "summary", "children":
		return s.summary
	case "read", "history", "search", "diff", "activities", "artifact", "result", "background-read", "transfer-inspect", "queue-list", "queue-get":
		return s.detail
	}
	return s.other
}

func (s *socketServer) serve(conn net.Conn) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	var q Request
	if err := json.NewDecoder(io.LimitReader(conn, 4<<20)).Decode(&q); err != nil {
		return
	}
	lane := s.lane(q)
	select {
	case lane <- struct{}{}:
		defer func() { <-lane }()
	default:
		json.NewEncoder(conn).Encode(Response{Protocol: ProtocolVersion, Error: "too many concurrent requests of this kind, retry later"})
		return
	}
	if q.Op == "thread" {
		conn.SetDeadline(time.Now().Add(51 * time.Second))
	}
	if lane == s.wait {
		// Only the subscription ends on disconnect. The turn belongs to
		// the provider daemon, independent of every observer.
		disconnected := make(chan struct{})
		q.disconnected = disconnected
		go func() {
			var buf [1]byte
			conn.Read(buf[:])
			close(disconnected)
		}()
	}
	if s.beforeWrite != nil && q.Op != "load-history" && !readOnly(q) {
		s.beforeWrite()
	}
	json.NewEncoder(conn).Encode(s.manager.handle(q))
}
