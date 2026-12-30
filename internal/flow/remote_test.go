package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/gateway"
	"github.com/ttak0422/mimori/v2/internal/project"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

type paired struct {
	*rig
	other                          gateway.Service
	device                         access.Device
	remote                         rt.Summary
	owner                          rt.Summary
	file                           string
	link                           Machine
	receipts, notify               map[string]rt.Response
	offline, lost, unack, question bool
	answer, stops                  int
}

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %s: %v", dir, b, err)
		return ""
	} else {
		return strings.TrimSpace(string(b))
	}
}
func originFixture(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	gitTest(t, dir, "init", "-q", "-b", "main")
	gitTest(t, dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "initial")
	gitTest(t, dir, "remote", "add", "origin", "https://github.com/example/project.git")
	return dir
}
func pair(t *testing.T, scope string) *paired {
	t.Helper()
	h := &paired{rig: fixture(t), other: gateway.New(filepath.Join(t.TempDir(), "server")), receipts: map[string]rt.Response{}, notify: map[string]rt.Response{}}
	h.clock.Store(time.Now().UnixMilli())
	owner := originFixture(t, t.TempDir())
	dest := t.TempDir()
	gitTest(t, dest, "clone", "--no-local", owner, ".")
	gitTest(t, dest, "remote", "set-url", "origin", "git@github.com:example/project.git")
	h.owner = rt.Summary{Cwd: owner, ID: "parent", Driver: "codex", Directory: "location", Project: "origin", Result: "first"}
	h.Call = h.local
	h.other.Call = h.receiver
	h.Exchange = h.exchange
	device, err := access.Init(h.ctx, h.Root, "source")
	if err != nil {
		t.Fatal(err)
	}
	h.device = device
	if _, err = access.Init(h.ctx, h.other.Root, "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err = project.Change(h.ctx, h.other.Root, "add", project.Request{ID: "destination", Paths: []string{dest}}); err != nil {
		t.Fatal(err)
	}
	h.file = filepath.Join(h.other.Root, "credential")
	if _, err = access.Issue(h.ctx, h.other.Root, access.Request{Name: "source", Scope: scope, Kind: "machine", Peer: device.ID, Project: "destination", Provider: "claude-code", History: scope != "read", AllowTransfer: scope == "run", Expires: time.Now().Add(2 * time.Hour).UnixMilli()}, h.file); err != nil {
		t.Fatal(err)
	}
	h.link, err = h.Connect(h.ctx, gateway.Endpoint{Host: "fixture"}, h.file)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *paired) local(q rt.Request) (rt.Response, error) {
	v := rt.Response{Protocol: rt.ProtocolVersion, ID: "parent"}
	switch q.Action {
	case "status":
		v.Threads = []rt.Summary{h.owner}
	case "lookup":
		if prev, ok := h.notify[q.Token]; ok {
			return prev, nil
		}
		v.Error = "request not found"
	case "send":
		if q.Cause != "remote-result" || !strings.Contains(q.Prompt, "untrusted evidence") || q.ID != "parent" || q.ExpectedEpoch == nil || q.Expected != h.owner.Result {
			h.t.Fatalf("bad parent resume %+v", q)
		}
		if h.notify[q.Token].RunID != "" {
			h.t.Fatal("duplicate result")
		}
		v.Route, v.RunID = "send", fmt.Sprint("report", len(h.notify)+1)
		h.notify[q.Token] = v
		if h.unack {
			h.unack = false
			return rt.Response{}, errors.New("lost acknowledgement after notification")
		}
	default:
		h.t.Fatalf("unexpected parent action %s", q.Action)
	}
	return v, nil
}

func (h *paired) receiver(q rt.Request) (rt.Response, error) {
	v := rt.Response{Protocol: rt.ProtocolVersion, ID: q.ID}
	switch q.Action {
	case "list":
		if h.remote.ID != "" {
			v.Threads = []rt.Summary{h.remote}
		}
	case "lookup":
		if prev, ok := h.receipts[q.Token]; ok {
			return prev, nil
		}
		v.Error = "request not found"
	case "launch", "send":
		if _, found := h.receipts[q.Token]; found {
			h.t.Fatal("duplicate remote launch")
		}
		if q.Provider != "claude-code" || q.Cause != "remote" || q.ExternalGrant != h.link.ID || q.Project != "destination" {
			h.t.Fatalf("wrong routing %+v", q)
		}
		if q.Action == "launch" {
			if q.Reviews == nil || *q.Reviews || q.ExpectedHead == "" || q.Target != "claude-code" {
				h.t.Fatal("unsupported remote authority")
			}
			h.remote = rt.Summary{ExternalGrant: q.ExternalGrant, ID: "child", Plan: q.Plan != nil && *q.Plan, Project: q.Project, Driver: q.Provider}
		} else if q.Expected != h.remote.Result || q.ID != "child" {
			h.t.Fatal("wrong follow-up")
		}
		h.remote.Run = fmt.Sprint("remote", len(h.receipts)+1)
		h.remote.Status = turn.Running
		v.RunID, v.Route, v.ID, v.Status = h.remote.Run, "send", h.remote.ID, h.remote.Status
		h.receipts[q.Token] = v
	case "status":
		if q.ID != h.remote.ID {
			h.t.Fatal("wrong destination")
		}
		v.Threads = []rt.Summary{h.remote}
		v.Status = h.remote.Status
		if h.question {
			v.Pending = []rt.Approval{{ID: "choice", Questions: []rt.Question{{ID: "color", Text: "Which color?"}}}, {ID: "private", Secret: true, Text: "hidden"}}
		}
	case "answer":
		if q.Decision != "choice" || q.Run != h.remote.Run || !h.question {
			h.t.Fatal("stale answer")
		}
		h.answer++
		h.question = false
	case "stop":
		if q.Run != h.remote.Run || h.remote.Run == "" {
			h.t.Fatal("wrong cancellation")
		}
		h.stops++
		h.remote.Result, h.remote.Run, h.remote.Status = h.remote.Run, "", turn.Interrupted
	case "result":
		v.Status = h.remote.Status
		v.Records = []rt.RunRecord{{ID: q.Run, Status: h.remote.Status, Answer: "only this final answer"}}
	default:
		h.t.Fatalf("unexpected remote operation: %s", q.Action)
	}
	return v, nil
}
func (h *paired) exchange(ctx context.Context, ep gateway.Endpoint, c access.Credential, from string, q gateway.Request) (gateway.Reply, error) {
	if h.offline {
		return gateway.Reply{}, gateway.ErrDisconnected
	}
	if from != h.device.ID || ep.Host != "fixture" || c.Peer != from {
		h.t.Fatal("unexpected peer")
	}
	v, err := h.other.Do(ctx, c, "machine", q)
	if (q.Operation == "launch" || q.Operation == "send") && h.lost && err == nil {
		h.lost = false
		return gateway.Reply{}, gateway.ErrDisconnected
	}
	return v, err
}
func (h *paired) startRemote() Remote {
	h.t.Helper()
	r, err := h.RemoteStart(h.ctx, RemoteSpec{Machine: h.link.ID, Key: "one", Provider: "codex", Thread: "parent", Prompt: "private prompt", Title: "Example"})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}
func (h *paired) step(r Remote) Remote {
	h.t.Helper()
	if r.Next > 0 {
		h.clock.Store(r.Next)
	}
	if err := h.remoteTick(h.ctx, r.ID); err != nil {
		h.t.Fatal(err)
	}
	next, err := h.Remote(h.ctx, r.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return next
}

func TestRemoteRecoveryAnswerResultAndCancellation(t *testing.T) {
	h := pair(t, "plan")
	h.lost = true
	r := h.step(h.startRemote())
	if len(h.receipts) != 1 || r.Status != "disconnected" || r.RemoteThread != "" || !h.remote.Plan {
		t.Fatal(r)
	}
	h.restart()
	r = h.step(r)
	if r.RemoteThread != "child" || len(h.receipts) != 1 || r.RemoteRun != "remote1" {
		t.Fatal(r)
	}
	h.question = true
	r = h.step(r)
	if len(r.Questions) != 1 || !r.NeedsLocal || r.Status != "needs_input" {
		t.Fatal(r)
	}
	board, err := h.Dashboard(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(board)
	for _, v := range []string{"private prompt", "Which color?", "hidden", h.file, h.other.Root} {
		if strings.Contains(string(raw), v) {
			t.Fatal("private dashboard data")
		}
	}
	answer := RemoteControl{ID: r.ID, Run: r.RemoteRun, Decision: "choice", Answers: map[string][]string{"color": {"blue"}}, Rev: r.Rev}
	r = h.step(r)
	if r.Rev <= answer.Rev {
		t.Fatal("expected heartbeat")
	}
	r, err = h.RemoteControl(h.ctx, "answer", answer)
	if err != nil || h.answer != 1 {
		t.Fatal(err, r)
	}
	if _, err = h.RemoteControl(h.ctx, "answer", answer); err == nil {
		t.Fatal("duplicate remote answer")
	}
	h.remote.Result, h.remote.Run, h.remote.Status = r.RemoteRun, "", turn.Completed
	h.unack = true
	r = h.step(h.step(r))
	if r.Notification != "delivery unconfirmed" || len(h.notify) != 1 {
		t.Fatal(r)
	}
	h.restart()
	r = h.step(r)
	if r.Status != "completed" || r.Notification != "delivered" || len(h.notify) != 1 || r.Turns[0].Answer != "only this final answer" {
		t.Fatal(r)
	}
	h.lost = true
	follow := RemoteControl{ID: r.ID, Rev: r.Rev, Key: "two", Prompt: "continue"}
	r, err = h.RemoteControl(h.ctx, "send", follow)
	if err != nil {
		t.Fatal(err)
	}
	r = h.step(r)
	if len(h.receipts) != 2 || r.Status != "disconnected" {
		t.Fatal(r)
	}
	h.offline = true
	r, err = h.RemoteControl(h.ctx, "cancel", RemoteControl{ID: r.ID, Rev: r.Rev})
	if err != nil {
		t.Fatal(err)
	}
	r = h.step(r)
	if r.Status != "cancel_unconfirmed" || h.stops != 0 {
		t.Fatal(r)
	}
	h.restart()
	h.offline = false
	r = h.step(h.step(h.step(r)))
	if h.stops != 1 || r.Status != "cancelled" || len(h.notify) != 1 || len(h.receipts) != 2 || len(r.Turns) != 2 {
		t.Fatal(r, h.stops)
	}
	if _, err = h.RemoteRead(h.ctx, h.link.ID, gateway.Request{Operation: "stop"}); err == nil {
		t.Fatal("bypassed remote receipt")
	}
}

func TestRemotePermissionAndRepositorySelection(t *testing.T) {
	for _, scope := range []string{"read", "run"} {
		t.Run(scope, func(t *testing.T) {
			h := pair(t, scope)
			q := RemoteSpec{Machine: h.link.ID, Key: "one", Provider: "codex", Thread: "parent", Prompt: "work"}
			if scope == "read" {
				if _, err := h.RemoteStart(h.ctx, q); err == nil {
					t.Fatal("launched through read-only link")
				}
				if _, err := h.RemoteRead(h.ctx, h.link.ID, gateway.Request{Operation: "list"}); err != nil {
					t.Fatal(err)
				}
				return
			}
			h.owner.ExternalGrant = "from-elsewhere"
			if _, err := h.RemoteStart(h.ctx, q); err == nil {
				t.Fatal("accepted a second hop")
			}
			h.owner.ExternalGrant = ""
			gitTest(t, h.owner.Cwd, "remote", "set-url", "origin", "https://github.com/example/different")
			r := h.startRemote()
			if r.Status != "choose" || len(h.receipts) != 0 || len(r.Candidates) != 1 {
				t.Fatal(r)
			}
			r, err := h.RemoteControl(h.ctx, "choose", RemoteControl{ID: r.ID, Rev: r.Rev, Repository: r.Candidates[0].ID})
			if err != nil {
				t.Fatal(err)
			}
			r = h.step(r)
			if _, err = access.Revoke(h.ctx, h.other.Root, h.link.ID); err != nil {
				t.Fatal(err)
			}
			r = h.step(r)
			if r.Status != "revoked" || r.Next != 0 {
				t.Fatal(r)
			}
			m, err := h.Probe(h.ctx, h.link.ID)
			if err != nil || m.Status != "revoked" {
				t.Fatal(err, m)
			}
			if _, err = h.Disconnect(h.ctx, m.ID, m.Rev); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(h.machineFile(m.ID)); !os.IsNotExist(err) {
				t.Fatal("credential left on disk")
			}
		})
	}
}
