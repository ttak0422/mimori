package orchestration

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/ttak0422/mimori/v2/internal/state"
)

// The first writing provider hosts the root's single coordinator. Other
// daemons send short, versioned metadata operations over a private socket.
// No provider calls or waits for human input occur behind this lock. If the
// owner exits, the next write elects a new one using the same durable state.
type Coordinator struct {
	mu       sync.Mutex
	root     string
	closed   bool
	listener *net.UnixListener
	lock     *os.File
	db       *sql.DB
	workers  sync.WaitGroup
}

func New(root string) *Coordinator { return &Coordinator{root: root} }

const protocol = 2

type request struct {
	Version int
	Change  Change
}

type reply struct {
	Version int
	Review  Review
	Error   string
}

func (c *Coordinator) Apply(change Change) (Review, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return Review{}, errors.New("review coordinator closed")
	}
	if c.db != nil {
		return apply(c.db, change)
	}
	root, err := filepath.EvalSymlinks(c.root)
	if err != nil {
		return Review{}, err
	}
	if err = state.PrivateDir(root, false); err != nil {
		return Review{}, err
	}
	dir := state.SocketDir(root)
	path := filepath.Join(dir, "reviews.sock")
	lock, err := os.OpenFile(filepath.Join(root, "orchestration.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return Review{}, err
	}
	defer func() {
		if c.lock == nil {
			lock.Close()
		}
	}()
	for range 30 {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			if err = state.PrivateDir(dir, true); err != nil {
				return Review{}, err
			}
			if err = c.serve(root, path, lock); err != nil {
				os.Remove(dir)
				return Review{}, err
			}
			return apply(c.db, change)
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return Review{}, err
		}
		if err = state.PrivateDir(dir, false); errors.Is(err, os.ErrNotExist) {
			time.Sleep(10 * time.Millisecond)
			continue
		} else if err != nil {
			return Review{}, err
		}
		conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if err != nil {
			return Review{}, err
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		if err = json.NewEncoder(conn).Encode(request{protocol, change}); err != nil {
			return Review{}, err
		}
		// Once a write was attempted, never replay it on an uncertain reply.
		var res reply
		if err = json.NewDecoder(io.LimitReader(conn, 512<<10)).Decode(&res); err != nil {
			return Review{}, err
		}
		if res.Version != protocol {
			return Review{}, errors.New("incompatible review coordinator")
		}
		if res.Error != "" {
			return Review{}, errors.New(res.Error)
		}
		return res.Review, nil
	}
	return Review{}, errors.New("review coordinator unavailable")
}

// ApplyGroup claims all reports for one continuation atomically. Changes
// arriving after this claim retain Ready and belong to the next request.
func (c *Coordinator) ApplyGroup(action Action, group []Review) ([]Review, error) {
	if len(group) == 0 {
		return nil, errors.New("empty delivery group")
	}
	first, err := c.Apply(Change{Action: action, Review: group[0], Peers: group[1:]})
	if err != nil {
		return nil, err
	}
	results := []Review{first}
	for _, peer := range group[1:] {
		next, err := peer.next(Change{Action: action, Review: peer})
		if err != nil {
			return nil, err
		}
		if action == Resume {
			next.Resume = first.Resume
		}
		results = append(results, next)
	}
	return results, nil
}

func (c *Coordinator) serve(root, path string, lock *os.File) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	db, err := open(root, true)
	if err != nil {
		listener.Close()
		return err
	}
	c.listener, c.lock, c.db = listener, lock, db
	c.workers.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			c.workers.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				var q request
				if json.NewDecoder(io.LimitReader(conn, 512<<10)).Decode(&q) != nil {
					return
				}
				resp := reply{Version: protocol}
				if q.Version != protocol {
					resp.Error = "incompatible review coordinator"
				} else {
					var err error
					resp.Review, err = apply(db, q.Change)
					if err != nil {
						resp.Error = err.Error()
					}
				}
				json.NewEncoder(conn).Encode(resp)
			})
		}
	})
	return nil
}

func (c *Coordinator) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	if c.listener == nil {
		return
	}
	c.listener.Close()
	c.workers.Wait()
	c.db.Close()
	os.Remove(filepath.Dir(c.listener.Addr().String())) // Only if empty, while we still own the lock.
	c.lock.Close()
}
