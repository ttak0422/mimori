package flow

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/gateway"
	"github.com/ttak0422/mimori/v2/internal/journal"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestTransferDaemon(t *testing.T) {
	if dir := os.Getenv("MIMORI_TEST_TRANSFER_DIR"); dir != "" {
		if err := rt.Serve(dir, filepath.Base(dir)); err != nil {
			t.Fatal(err)
		}
	}
}
func isolatedDaemon(t *testing.T, root, driver string) func() {
	t.Helper()
	dir := filepath.Join(root, driver)
	if err := state.PrivateDir(dir, true); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	sock := state.SocketDir(real)
	cmd := exec.Command(os.Args[0], "-test.run=^TestTransferDaemon$")
	cmd.Env = append(os.Environ(), "MIMORI_TEST_TRANSFER_DIR="+dir, "GORACE=atexit_sleep_ms=0")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if cmd.ProcessState == nil {
			cmd.Process.Signal(syscall.SIGTERM)
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		}
		os.Remove(sock)
	}
	t.Cleanup(stop)
	for i := 0; i < 300; i++ {
		if c, err := net.DialTimeout("unix", filepath.Join(sock, "run.sock"), 50*time.Millisecond); err == nil {
			c.Close()
			return stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("daemon readiness")
	return stop
}
func transferFixtures(t *testing.T) (*paired, TransferSpec, string, func()) {
	t.Helper()
	h := pair(t, "run")
	gitTest(t, h.owner.Cwd, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitTest(t, h.owner.Cwd, "branch", "--set-upstream-to=origin/main", "main")
	parent, child, run := journal.ID(), journal.ID(), journal.ID()
	source := filepath.Join(h.Root, "codex")
	if err := state.PrivateDir(source, true); err != nil {
		t.Fatal(err)
	}
	records := []any{map[string]any{"ID": parent, "Title": "引き継ぎ", "Cwd": h.owner.Cwd, "Result": run, "Native": "private-session", "Transcript": "sensitive tool logs", "Status": turn.Completed,
		"Runs": []rt.RunRecord{{ID: run, Driver: "codex", Input: "依頼本文", Answer: strings.Repeat("結果", 106000), Saved: true, Phase: "finished", Status: turn.Completed, Started: 5, Ended: 6, Activities: []rt.Activity{{Kind: "tool", Text: "private activity"}}}}},
		map[string]any{"ID": child, "Title": "Child", "ParentID": parent, "Cwd": h.owner.Cwd, "Status": "idle"}}
	if err := state.WriteJSON(filepath.Join(source, "threads.json"), records); err != nil {
		t.Fatal(err)
	}
	stop := isolatedDaemon(t, h.Root, "codex")
	stopOther := isolatedDaemon(t, h.other.Root, "claude-code")
	h.Call, h.other.Call = rt.Call, rt.Call
	q := TransferSpec{Provider: "codex", Thread: parent, Machine: h.link.ID}
	_, err := h.PutSchedule(h.ctx, ScheduleSpec{ID: "bound", Timing: Timing{Kind: "once", At: h.Now() + 3600000}, Target: &Target{Provider: "codex", Thread: child, Cwd: h.owner.Cwd, Mode: "continue"}, Prompt: "scheduled"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return h, q, child, func() {
		stop()
		stopOther()
		h.restart()
		isolatedDaemon(t, h.Root, "codex")
		isolatedDaemon(t, h.other.Root, "claude-code")
	}
}
func TestTransferLostReceipt(t *testing.T) {
	h, q, child, restart := transferFixtures(t)
	p, err := h.InspectTransfer(h.ctx, q)
	if err != nil || p.Proof == "" || len(p.Sources) != 2 || p.Bytes < 512<<10 || fmt.Sprint(p.Pause) != "[schedule/bound]" {
		t.Fatal(p, err)
	}
	if _, err = h.StartTransfer(h.ctx, q, p.Proof, false); err == nil {
		t.Fatal("no confirmation")
	}
	wrong := q
	wrong.Summary = "substituted after confirmation"
	if _, err = h.StartTransfer(h.ctx, wrong, p.Proof, true); err == nil {
		t.Fatal("stale proof")
	}
	receives := 0
	h.Exchange = func(ctx context.Context, ep gateway.Endpoint, c access.Credential, from string, req gateway.Request) (gateway.Reply, error) {
		v, err := h.exchange(ctx, ep, c, from, req)
		if req.Operation == "transfer-receive" {
			receives++
			if err != nil || v.ID == "" {
				t.Fatalf("receiver: %v %v", v, err)
			}
			return gateway.Reply{}, gateway.ErrDisconnected
		}
		return v, err
	}
	x, err := h.StartTransfer(h.ctx, q, p.Proof, true)
	if !errors.Is(err, gateway.ErrDisconnected) || x.Status != "sending" {
		t.Fatal(x, err)
	}
	restart()
	for _, id := range []string{child, q.Thread} {
		if row, err := h.ownerState(id); err != nil || !row.TransferPending || !row.Transferred {
			t.Fatal(row, err)
		}
		if _, err = h.thread("codex", "pin", id, rt.Request{}); err == nil {
			t.Fatal("write allowed on reserved source")
		}
	}
	final, err := h.ResumeTransfer(h.ctx, x.ID, x.Rev, false, "")
	if err != nil || final.Status != "completed" || receives != 1 || final.DestinationThread == "" {
		t.Fatal(final, err, receives)
	}
	for _, id := range []string{child, q.Thread} {
		if row, err := h.ownerState(id); err != nil || row.TransferPending || !row.Transferred || row.TransferThread != final.DestinationThread {
			t.Fatal(row, err)
		}
	}
	timer, err := h.Schedule(h.ctx, "bound")
	if err != nil || timer.Status != "paused" {
		t.Fatal(timer, err)
	}
	data, err := os.ReadFile(filepath.Join(h.other.Root, "claude-code", "threads.json"))
	if err != nil || strings.Contains(string(data), "private-session") || strings.Contains(string(data), "tool logs") || strings.Contains(string(data), "private activity") || !strings.Contains(string(data), "依頼本文") {
		t.Fatal("unexpected history", err)
	}
	res, err := rt.Call(rt.Request{Provider: "claude-code", Protocol: rt.ProtocolVersion, Dir: h.other.Root, Op: "thread", Options: rt.Options{Action: "list"}})
	if err != nil || len(res.Threads) != 1 || res.Threads[0].ID != final.DestinationThread || res.Threads[0].Native != "" || res.Threads[0].Run != "" || res.Threads[0].ContextRun == "" || res.Threads[0].ExternalGrant != "" {
		t.Fatal(res, err)
	}
}
func (h *paired) ownerState(id string) (rt.Summary, error) { return h.Engine.owner("codex", id) }
func TestTransferAbortLatePacket(t *testing.T) {
	h, q, _, _ := transferFixtures(t)
	q.Summary = "この要約だけを移す"
	p, err := h.InspectTransfer(h.ctx, q)
	if err != nil || p.Proof == "" || !p.SummaryOnly || p.Turns != 0 || p.Omitted != 1 {
		t.Fatal(p, err)
	}
	var delayed gateway.Request
	h.Exchange = func(ctx context.Context, ep gateway.Endpoint, c access.Credential, from string, req gateway.Request) (gateway.Reply, error) {
		if req.Operation == "transfer-receive" {
			delayed = req
			return gateway.Reply{}, gateway.ErrDisconnected
		}
		return h.exchange(ctx, ep, c, from, req)
	}
	x, err := h.StartTransfer(h.ctx, q, p.Proof, true)
	if err == nil || x.Status != "sending" {
		t.Fatal(x, err)
	}
	h.offline = true
	x, err = h.ResumeTransfer(h.ctx, x.ID, x.Rev, true, "")
	if err == nil || x.Status != "withdrawing" {
		t.Fatal(x, err)
	}
	h.offline = false
	x, err = h.ResumeTransfer(h.ctx, x.ID, x.Rev, true, "")
	if err != nil || x.Status != "cancelled" {
		t.Fatal(x, err)
	}
	if row, err := h.ownerState(q.Thread); err != nil || row.Transferred || row.TransferPending {
		t.Fatal(row, err)
	}
	c, err := access.ReadFile(h.file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.other.Do(h.ctx, c, "machine", delayed); !errors.Is(err, access.ErrDenied) {
		t.Fatal("delayed transfer", err)
	}
	timer, err := h.Schedule(h.ctx, "bound")
	if err != nil || timer.Status != "enabled" {
		t.Fatal(timer, err)
	}
}
