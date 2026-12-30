// Package job runs an explicitly supplied command without a shell or
// inherited provider credentials. It never accepts a PID from a client.
package job

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Result struct {
	Exit        int
	Text        string
	Truncated   bool
	Stopped     bool
	Unconfirmed bool
}
type tail struct {
	sync.Mutex
	data      []byte
	truncated bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.Lock()
	defer t.Unlock()
	n := len(p)
	const maxSize = 64 << 10
	if len(p) > maxSize {
		p = p[n-maxSize:]
		t.truncated = true
	}
	if len(t.data)+len(p) > maxSize {
		keep := maxSize - len(p)
		copy(t.data, t.data[len(t.data)-keep:])
		t.data = t.data[:keep]
		t.truncated = true
	}
	t.data = append(t.data, p...)
	return n, nil
}

type identity struct {
	parent int
	birth  string
}

// ps is asked only for identity, never command lines or environment.
func identities() map[int]identity {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-ax", "-o", "pid=,ppid=,lstart=")
	cmd.Env = []string{"LC_ALL=C"}
	b, e := cmd.Output()
	if e != nil {
		return nil
	}
	out := map[int]identity{}
	for line := range bytes.Lines(b) {
		fields := strings.Fields(string(line))
		if len(fields) < 7 {
			continue
		}
		pid, e := strconv.Atoi(fields[0])
		if e != nil || pid < 2 {
			continue
		}
		p, e := strconv.Atoi(fields[1])
		if e != nil {
			continue
		}
		out[pid] = identity{p, strings.Join(fields[2:], " ")}
	}
	return out
}

func descendants(root int, tree map[int]identity) map[int]string {
	owned := map[int]string{}
	if _, ok := tree[root]; !ok {
		return owned
	}
	owned[root] = tree[root].birth
	for {
		added := false
		for pid, item := range tree {
			if _, seen := owned[pid]; seen {
				continue
			}
			if _, ok := owned[item.parent]; ok {
				owned[pid] = item.birth
				added = true
			}
		}
		if !added {
			break
		}
	}
	return owned
}
func signalOwned(owned map[int]string, signal syscall.Signal) bool {
	if len(owned) == 0 {
		return true
	}
	next := identities()
	if next == nil {
		return false
	}
	done := true
	for pid, birth := range owned {
		if entry, ok := next[pid]; ok && entry.birth == birth && pid != os.Getpid() {
			done = false
			if signal != 0 {
				_ = syscall.Kill(pid, signal)
			}
		}
	}
	return done
}

// Each job has a private process group. Before terminating the leader,
// snapshot descendant identities to cover helpers that changed groups.
// If a helper cannot be confirmed gone, callers see "unconfirmed".
func Run(ctx context.Context, cwd string, argv []string, onStart func()) (Result, error) {
	return execute(ctx, cwd, os.Getenv("HOME"), argv, onStart, nil)
}

// Execute sends machine data on stdin; stderr must not contaminate a JSON value.
func Execute(ctx context.Context, cwd string, argv []string, input []byte) (Result, error) {
	if len(input) > 2<<20 {
		return Result{}, errors.New("step input too large")
	}
	return execute(ctx, cwd, os.Getenv("HOME"), argv, nil, bytes.NewReader(input))
}

// Initialize runs inside the workspace with an isolated home. Diagnostics
// stay out of the reservation, even on a failed bootstrap.
func Initialize(ctx context.Context, cwd, home string, argv []string) error {
	if !filepath.IsAbs(home) {
		return errors.New("expected a private absolute home")
	}
	r, err := execute(ctx, cwd, home, argv, nil, bytes.NewReader(nil))
	if r.Unconfirmed {
		return errors.New("initialization processes may still be running")
	}
	return err
}

func execute(ctx context.Context, cwd, home string, argv []string, onStart func(), input *bytes.Reader) (Result, error) {
	var result Result
	if !filepath.IsAbs(cwd) || len(argv) < 1 || len(argv) > 128 || !filepath.IsAbs(argv[0]) || len(strings.Join(argv, "\x00")) > 65536 || slices.ContainsFunc(argv, func(s string) bool { return strings.IndexByte(s, 0) >= 0 }) {
		return result, errors.New("expected a bounded argv with an absolute executable")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LANG=" + os.Getenv("LANG"), "PWD=" + cwd, "GIT_TERMINAL_PROMPT=0"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	buf := &tail{}
	cmd.Stdout, cmd.Stderr = buf, buf
	if input != nil {
		cmd.Stdin = input
		cmd.Stderr = nil
	}
	if err := cmd.Start(); err != nil {
		return result, errors.New("cannot start command")
	}
	if onStart != nil {
		onStart()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		result.Stopped = true
		err, result.Unconfirmed = stop(cmd, done)
	}
	result.Text = strings.ToValidUTF8(string(buf.data), "�")
	result.Truncated = buf.truncated
	result.Exit = cmd.ProcessState.ExitCode()
	if result.Stopped {
		return result, ctx.Err()
	}
	return result, err
}

func stop(cmd *exec.Cmd, done <-chan error) (error, bool) {
	var err error
	pid := cmd.Process.Pid
	tree := identities()
	owned := descendants(pid, tree)
	// The process handle checks liveness before signaling a group.
	if cmd.Process.Signal(syscall.Signal(0)) == nil {
		if pg, e := syscall.Getpgid(pid); e == nil && pg == pid {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	signalOwned(owned, syscall.SIGTERM)
	select {
	case err = <-done:
	case <-time.After(400 * time.Millisecond):
		signalOwned(owned, syscall.SIGKILL)
		_ = cmd.Process.Kill()
		err = <-done
	}
	if !signalOwned(owned, syscall.SIGKILL) {
		for end := time.Now().Add(1200 * time.Millisecond); time.Now().Before(end); {
			if signalOwned(owned, 0) {
				break
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	return err, tree == nil || !signalOwned(owned, 0)
}

func Fingerprint(cwd string, argv []string) (string, error) {
	if len(argv) == 0 || len(argv) > 128 || !filepath.IsAbs(argv[0]) || len(strings.Join(argv, "\x00")) > 65536 || slices.ContainsFunc(argv, func(a string) bool { return strings.ContainsRune(a, 0) }) {
		return "", errors.New("expected bounded argv with an absolute executable")
	}
	st, err := os.Stat(cwd)
	if err != nil || !st.IsDir() {
		return "", errors.New("working directory missing")
	}
	dir := st.Sys().(*syscall.Stat_t)
	info, err := os.Stat(argv[0])
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 || info.Size() > 512<<20 {
		return "", errors.New("invalid executable")
	}
	f, err := os.Open(argv[0])
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err = io.Copy(sum, io.LimitReader(f, 512<<20)); err != nil {
		return "", err
	}
	b, err := json.Marshal([]any{cwd, dir.Dev, dir.Ino, argv, sum.Sum(nil)})
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:]), err
}

// Interact owns a short-lived line protocol. The caller selects every
// environment key. The child's stderr never shares its response stream.
func Interact(ctx context.Context, cwd string, argv, environment []string, trust string, exchange func(io.Reader, io.Writer) error) error {
	hash, err := Fingerprint(cwd, argv)
	if err != nil || hash != trust {
		return errors.New("approved program changed")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "PWD=" + cwd, "LANG=" + os.Getenv("LANG")}, environment...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	reader, out, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	defer out.Close()
	in, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer in.Close()
	defer writer.Close()
	cmd.Stdin, cmd.Stdout = in, out
	if err = cmd.Start(); err != nil {
		return errors.New("cannot start approved server")
	}
	in.Close()
	out.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	result := make(chan error, 1)
	go func() { result <- exchange(reader, writer) }()
	select {
	case err = <-result:
		writer.Close()
		reader.Close()
		select {
		case <-done:
			return err
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
		}
	case <-ctx.Done():
		writer.Close()
		reader.Close()
		err = ctx.Err()
		<-result
	}
	if _, uncertain := stop(cmd, done); uncertain {
		return errors.New("server shutdown unconfirmed")
	}
	return err
}
