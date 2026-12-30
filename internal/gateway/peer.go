package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/journal"
)

const wireVersion = 1

var ErrDisconnected = errors.New("remote confirmation unavailable")
var ErrWrongPeer = errors.New("environment identity mismatch")
var sshName = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]{0,63}@)?[A-Za-z0-9][A-Za-z0-9_.-]{0,252}$`)

type Endpoint struct {
	Host, LocalDirectory string `json:",omitempty"`
}

func (e Endpoint) Valid() bool {
	if e.LocalDirectory != "" {
		return e.Host == "" && filepath.IsAbs(e.LocalDirectory)
	}
	return sshName.MatchString(e.Host)
}

type welcome struct {
	Version            int
	Environment, Nonce string
}
type envelope struct {
	Nonce, From string
	Auth        access.Credential
	Request     Request
}
type message struct {
	Environment, Nonce, Error string
	Reply                     Reply
}
type Exchange func(context.Context, Endpoint, access.Credential, string, Request) (Reply, error)

func wireError(err error) string {
	if err == nil {
		return ""
	}
	for k, v := range peerErrors {
		if errors.Is(err, v) {
			return k
		}
	}
	return "rejected"
}

var peerErrors = map[string]error{
	"missing": ErrNotFound, "denied": access.ErrDenied, "grant-unavailable": access.ErrUnavailable,
	"unavailable": ErrUnavailable, "changed": ErrChanged, "budget": access.ErrBudget, "unsupported": ErrUnsupported,
	"rejected": errors.New("remote operation rejected"),
}

const peerPacket = 4 << 20

func readPacket(r *bufio.Reader, dst any) error {
	line, err := r.ReadSlice('\n')
	if err != nil || journal.Decode(line, dst) != nil {
		return ErrDisconnected
	}
	return nil
}

// ServePeer accepts exactly one hop over an authenticated stdio channel.
// The operator configured the destination root on the server. No packet
// can name another machine, start a shell, or select a local directory.
func (s Service) ServePeer(ctx context.Context, in io.Reader, out io.Writer) error {
	d, err := access.Identity(ctx, s.Root)
	if err != nil {
		return err
	}
	hello := welcome{Version: wireVersion, Environment: d.ID, Nonce: journal.ID()}
	enc := json.NewEncoder(out)
	if err = enc.Encode(hello); err != nil {
		return ErrDisconnected
	}
	var q envelope
	if err = readPacket(bufio.NewReaderSize(in, peerPacket), &q); err != nil {
		return err
	}
	if q.Nonce != hello.Nonce || q.From == "" || q.From != q.Auth.Peer || q.From == d.ID || q.Auth.Environment != d.ID {
		return access.ErrDenied
	}
	v, err := s.Do(ctx, q.Auth, "machine", q.Request)
	return enc.Encode(message{Environment: d.ID, Nonce: hello.Nonce, Reply: v, Error: wireError(err)})
}
func exchangeStream(in io.Reader, out io.Writer, c access.Credential, from string, q Request) (Reply, error) {
	reader := bufio.NewReaderSize(in, 1<<20)
	var hello welcome
	if err := readPacket(reader, &hello); err != nil {
		return Reply{}, err
	}
	if hello.Version != wireVersion || hello.Environment != c.Environment || len(hello.Nonce) != 32 || c.Peer != from || c.Kind != "machine" || from == "" || from == c.Environment {
		return Reply{}, ErrWrongPeer
	}
	data, err := json.Marshal(envelope{From: from, Nonce: hello.Nonce, Auth: c, Request: q})
	if err != nil || len(data) >= peerPacket || len(data) >= maxMessage && q.Operation != "transfer-receive" {
		return Reply{}, ErrUnsupported
	}
	if n, err := out.Write(append(data, '\n')); err != nil || n != len(data)+1 {
		return Reply{}, ErrDisconnected
	}
	var msg message
	if err = readPacket(reader, &msg); err != nil {
		return Reply{}, err
	}
	if msg.Environment != hello.Environment || msg.Nonce != hello.Nonce {
		return Reply{}, ErrWrongPeer
	}
	if msg.Error != "" {
		if known, ok := peerErrors[msg.Error]; ok {
			return Reply{}, known
		}
		return Reply{}, ErrDisconnected
	}
	return msg.Reply, nil
}

// Connect uses the user's existing SSH host verification. A local endpoint
// provides the same protocol for two explicitly selected isolated state roots.
func Connect(ctx context.Context, e Endpoint, c access.Credential, from string, q Request) (Reply, error) {
	if !e.Valid() || c.Peer != from || from == "" || from == c.Environment || c.Kind != "machine" {
		return Reply{}, ErrWrongPeer
	}
	if e.LocalDirectory != "" {
		peer := New(e.LocalDirectory)
		d, err := access.Identity(ctx, peer.Root)
		if err != nil {
			return Reply{}, ErrDisconnected
		}
		if d.ID != c.Environment {
			return Reply{}, ErrWrongPeer
		}
		return peer.Do(ctx, c, "machine", q)
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "PermitLocalCommand=no", "-o", "ConnectTimeout=8", "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=2", "--", e.Host, "mimori", "environment", "serve")
	cmd.Dir = "/"
	cmd.WaitDelay = time.Second
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		switch key {
		case "HOME", "USER", "LOGNAME", "PATH", "SSH_AUTH_SOCK", "LANG", "LC_ALL":
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "SSH_ASKPASS_REQUIRE=never")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Reply{}, ErrDisconnected
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Reply{}, ErrDisconnected
	}
	defer stdout.Close()
	if err = cmd.Start(); err != nil {
		return Reply{}, ErrDisconnected
	}
	stop := context.AfterFunc(ctx, func() { _ = stdin.Close(); _ = stdout.Close() })
	defer stop()
	v, err := exchangeStream(stdout, stdin, c, from, q)
	_ = stdin.Close()
	if err != nil {
		cancel()
	}
	if wait := cmd.Wait(); wait != nil && err == nil {
		return Reply{}, ErrDisconnected
	}
	return v, err
}
