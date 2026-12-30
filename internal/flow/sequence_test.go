package flow

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

// A real provider process and the normal Unix socket, with no external
// service. The fixture changes only a disposable repository on the fix turn.
func TestSequenceProvider(t *testing.T) {
	log := os.Getenv("MIMORI_TEST_SEQUENCE")
	if log == "" {
		return
	}
	type fields = map[string]any
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	in.UseNumber()
	for {
		var q struct {
			ID     any
			Method string
			Params struct {
				Cwd, ThreadID, Sandbox, ApprovalPolicy string
				IsolatedDynamicTools                   bool
				Input                                  []struct{ Text string }
				SandboxPolicy                          struct{ Type string }
			}
		}
		if err := in.Decode(&q); err == io.EOF {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		p := q.Params
		switch q.Method {
		case "initialize":
			out.Encode(fields{"id": q.ID, "result": fields{}})
		case "initialized":
		case "thread/start":
			id := "fix"
			if p.IsolatedDynamicTools {
				if p.ApprovalPolicy != "never" || p.Sandbox != "read-only" {
					t.Fatal("review escaped its mode")
				}
				id = "review"
			} else if p.ApprovalPolicy != "on-request" || p.Sandbox != "workspace-write" {
				t.Fatal("fix startup mode changed")
			}
			result := fields{"thread": fields{"id": id}, "model": "test"}
			if id == "review" {
				result["cwd"], result["isolatedDynamicTools"], result["approvalPolicy"] = p.Cwd, true, "never"
				result["sandbox"] = fields{"type": "readOnly", "networkAccess": false}
			}
			out.Encode(fields{"id": q.ID, "result": result})
		case "turn/start":
			id := p.ThreadID
			turn := id + "-turn"
			out.Encode(fields{"id": q.ID, "result": fields{"turn": fields{"id": turn}}})
			file, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			file.WriteString(id + "\n")
			file.Close()
			prompt := p.Input[0].Text
			var report string
			switch id {
			case "fix":
				if !strings.HasPrefix(prompt, "Fix the fixture") || p.SandboxPolicy.Type != "" && p.SandboxPolicy.Type != "workspaceWrite" {
					t.Fatal("fix mode or prompt changed")
				}
				if err := os.WriteFile("verified.txt", []byte("修正\n"), 0600); err != nil {
					t.Fatal(err)
				}
				gitTest(t, ".", "add", "verified.txt")
				gitTest(t, ".", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-qm", "fix")
				report = gitTest(t, ".", "rev-parse", "HEAD")
			case "review":
				sha := gitTest(t, ".", "rev-parse", "HEAD")
				if !strings.HasPrefix(prompt, "Inspect the commit") || p.SandboxPolicy.Type != "readOnly" || !strings.Contains(prompt, sha) || gitTest(t, ".", "show", "HEAD:verified.txt") != "修正" {
					t.Fatal("review lost the exact change")
				}
				report = "確認済み " + sha
			default:
				t.Fatal("unexpected thread")
			}
			out.Encode(fields{"method": "item/completed", "params": fields{"threadId": id, "turnId": turn, "item": fields{"type": "agentMessage", "id": "msg", "text": report}}})
			out.Encode(fields{"method": "turn/completed", "params": fields{"threadId": id, "turn": fields{"id": turn, "status": "completed"}}})
		default:
			t.Fatal(q.Method)
		}
	}
}

func TestScheduledFixReviewRestartAndSinglePublication(t *testing.T) {
	h := fixture(t)
	h.clock.Store(time.Now().UnixMilli())
	repo := originFixture(t, t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexec \"$MIMORI_SEQUENCE_BINARY\" -test.run=^TestSequenceProvider$\n"), 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(bin, "actions")
	t.Setenv("MIMORI_SEQUENCE_BINARY", exe)
	t.Setenv("MIMORI_TEST_SEQUENCE", log)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	stop := isolatedDaemon(t, h.Root, "codex")
	d := Definition{Name: "verify", Version: "1", Steps: []Step{
		{Name: "fix", Kind: "agent", Prompt: "Fix the fixture", Target: &Target{Provider: "codex", Cwd: repo, History: true}},
		{Name: "review", Kind: "agent", Prompt: "Inspect the commit", Target: &Target{Provider: "codex", Cwd: repo, Role: "review", History: true}},
		{Name: "confirm", Kind: "approval", Prompt: "Publish?", Choices: []string{"yes", "no"}},
		{Name: "publish", Kind: "code", When: &Condition{From: "confirm", Path: "choice", Equals: encoded("yes")},
			Command: []string{"/bin/sh", "-c", `printf 'written\n' >> issued; printf '"issue-17"'`}, Cwd: bin},
	}}
	h.define(d)
	schedule, err := h.PutSchedule(h.ctx, ScheduleSpec{ID: "check", Definition: d.Name, Version: d.Version, Timing: Timing{Kind: "once", At: h.Now() + 100}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Add(101)
	if err := h.w.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	schedule, err = h.Schedule(h.ctx, schedule.ID)
	if err != nil || schedule.LastRun == "" {
		t.Fatal(schedule, err)
	}
	id := schedule.LastRun
	// The Git and provider processes use wall time. Do not race them with
	// the synthetic clock used for pure scheduler tests.
	var pending Run
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		pending = h.tick(id)
		if pending.Status == "paused" || pending.Nodes["confirm"].State == "approval" {
			break
		}
		h.clock.Add(100)
		h.w.Wait(h.ctx, 10*time.Millisecond)
	}
	if pending.Nodes["confirm"].State != "approval" {
		t.Fatalf("approval not reached: %.1800s", encoded(pending))
	}
	review := pending.Nodes["review"]
	hash := gitTest(t, repo, "rev-parse", "HEAD")
	if string(review.Output) != string(encoded("確認済み "+hash)) || review.ResultRun == "" || review.Thread == pending.Nodes["fix"].Thread {
		t.Fatal(review)
	}
	if _, err := os.Stat(filepath.Join(bin, "issued")); !os.IsNotExist(err) {
		t.Fatal("publication before approval", err)
	}
	stop()
	h.restart()
	isolatedDaemon(t, h.Root, "codex")
	h.clock.Add(1000)
	if after := h.tick(id); after.Nodes["review"].Run != review.Run || after.Nodes["confirm"].State != "approval" {
		t.Fatal(after)
	}
	result, err := h.thread("codex", "result", review.Thread, rt.Request{Run: review.ResultRun})
	if err != nil || len(result.Records) != 1 || result.Records[0].Answer != "確認済み "+hash {
		t.Fatal(result, err)
	}
	answer := Control{ID: id, Step: "confirm", Key: "operator", Choice: "yes", Reason: "checked commit"}
	h.control("approve", answer)
	h.control("approve", answer)
	h.restart()
	finished := h.until(id, "", "completed")
	if string(finished.Nodes["publish"].Output) != `"issue-17"` {
		t.Fatal(finished)
	}
	h.restart()
	h.clock.Add(60000)
	h.tick(id)
	check := func(path, want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatal(path, string(data), err)
		}
	}
	check(log, "fix\nreview\n")
	check(filepath.Join(bin, "issued"), "written\n")
	if final, err := h.Schedule(h.ctx, schedule.ID); err != nil || final.LastRun != id || final.Status != "done" || final.LastResult != "completed" {
		t.Fatal(final, err)
	}
}
