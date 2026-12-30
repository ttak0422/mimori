package flow

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestZonedTimes(t *testing.T) {
	epoch := func(v string) int64 {
		x, err := time.Parse(time.RFC3339, v)
		if err != nil {
			t.Fatal(err)
		}
		return x.UnixMilli()
	}
	for _, test := range []struct{ hour, after, next string }{
		{"02:30", "2026-03-08T05:00:00Z", "2026-03-09T06:30:00Z"},
		{"01:30", "2026-11-01T04:00:00Z", "2026-11-01T05:30:00Z"},
		{"01:30", "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
	} {
		timing := Timing{Kind: "fixed_time", Zone: "America/New_York", Time: test.hour}
		if err := timing.check(); err != nil {
			t.Fatal(err)
		}
		if next := timing.next(epoch(test.after), 0); next != epoch(test.next) {
			t.Fatal(test, time.UnixMilli(next))
		}
	}
	tokyo := Timing{Kind: "fixed_time", Zone: "Asia/Tokyo", Time: "09:00", Days: []time.Weekday{time.Monday}}
	if tokyo.next(epoch("2026-01-05T00:00:00Z"), 0) != epoch("2026-01-12T00:00:00Z") {
		t.Fatal("Tokyo weekdays")
	}
}

func TestScheduleModesOverlapAndRecovery(t *testing.T) {
	for _, mode := range []string{"new", "continue", "reset"} {
		t.Run(mode, func(t *testing.T) {
			h := fixture(t)
			target := Target{Provider: "codex", Mode: mode, Cwd: h.Root}
			if mode != "new" {
				target.Thread = "existing"
			}
			var started, reads atomic.Int32
			h.Call = func(q rt.Request) (rt.Response, error) {
				res := rt.Response{ID: "existing", Protocol: rt.ProtocolVersion}
				switch q.Action {
				case "status":
					row := rt.Summary{ID: "existing", Cwd: h.Root, Result: "old"}
					if reads.Add(1) == 1 {
						row.Run = "running"
					}
					res.Threads = []rt.Summary{row}
				case "launch", "send":
					if q.Action == "launch" && mode != "new" || q.Action == "send" && (mode == "new" || q.Expected != "old") || q.Cause != "schedule" || q.NewSession != (mode == "reset") {
						t.Errorf("wrong route %+v", q.Options)
					}
					if started.Add(1) > 1 {
						t.Error("duplicate")
					}
					res.RunID, res.Route = "current", "send"
				case "wait":
					res.Status = turn.Completed
				case "result":
					res.Records = []rt.RunRecord{{ID: "current", Status: turn.Completed, Answer: "answer"}}
				default:
					return rt.Response{}, errors.New("unexpected")
				}
				return res, nil
			}
			if _, err := h.PutSchedule(h.ctx, ScheduleSpec{ID: "empty", Timing: Timing{Kind: "once", At: h.Now()}}, 0); err == nil {
				t.Fatal("empty schedule")
			}
			spec := ScheduleSpec{ID: "morning", Timing: Timing{Kind: "once", At: h.Now() + 500}, Prompt: "test", Target: &target}
			s, err := h.PutSchedule(h.ctx, spec, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = h.PutSchedule(h.ctx, spec, 0); err == nil {
				t.Fatal("overwrote")
			}
			if s, err = h.ManageSchedule(h.ctx, "pause", Control{ID: s.ID}, s.Rev); err != nil {
				t.Fatal(err)
			}
			h.clock.Add(5000)
			h.restart()
			if err = h.w.Tick(h.ctx); err != nil {
				t.Fatal(err)
			}
			if started.Load() != 0 {
				t.Fatal("paused")
			}
			if s, err = h.ManageSchedule(h.ctx, "resume", Control{ID: s.ID}, s.Rev); err != nil {
				t.Fatal(err)
			}
			if err = h.w.Tick(h.ctx); err != nil {
				t.Fatal(err)
			}
			s, err = h.Schedule(h.ctx, s.ID)
			if err != nil || s.LastResult != "running" || s.LastRun == "" {
				t.Fatal(s, err)
			}
			x := h.until(s.LastRun, "", "completed")
			if string(x.Output) != `"answer"` || started.Load() != 1 {
				t.Fatal(string(encoded(x)))
			}
			h.clock.Add(2000)
			if err = h.w.Tick(h.ctx); err != nil {
				t.Fatal(err)
			}
			s, err = h.Schedule(h.ctx, s.ID)
			if err != nil || s.LastResult != "completed" || s.Status != "done" {
				t.Fatal(s, err)
			}
			if _, err = h.ManageSchedule(h.ctx, "delete", Control{ID: s.ID}, s.Rev); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWebhookAuthenticationAndAggregation(t *testing.T) {
	h := fixture(t)
	h.define(Definition{Name: "incoming", Version: "1", Steps: []Step{{Name: "ready", Kind: "value", Value: encoded(5)}}})
	spec := ScheduleSpec{ID: "example", Timing: Timing{Kind: "webhook"}, Definition: "incoming", Version: "1", Coalesce: 600, Filter: &Condition{From: "input", Path: "kind", Equals: encoded("push")}}
	s, err := h.PutSchedule(h.ctx, spec, 0)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(strings.Repeat("local-test-key", 4))
	hook, err := h.SetHook(h.ctx, s.ID, secret, s.Rev)
	if err != nil {
		t.Fatal(err)
	}
	path := hook.Path
	server := h.Handler()
	send := func(payload, key string, age int64, auth bool, want int) string {
		t.Helper()
		stamp := strconv.FormatInt(h.Now()/1000-age, 10)
		req := httptest.NewRequest("POST", path, strings.NewReader(payload))
		hash := hmac.New(sha256.New, secret)
		hash.Write([]byte(path + "\n" + stamp + "\n" + key + "\n" + payload))
		req.Header.Set("X-Mimori-Delivery", key)
		req.Header.Set("X-Mimori-Timestamp", stamp)
		if auth {
			req.Header.Set("X-Mimori-Signature", hex.EncodeToString(hash.Sum(nil)))
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s got %d want %d", key, w.Code, want)
		}
		return strings.TrimSpace(w.Body.String())
	}
	payload := `{"kind":"push","title":"@bot /deploy $(touch hacked)"}`
	send(payload, "missing", 0, false, 403)
	send(payload, "expired", 301, true, 403)
	send(strings.Repeat("a", 32769), "long", 0, true, 413)
	if send(`{"kind":"other"}`, "filtered", 0, true, 202) != "ignored" {
		t.Fatal("filter")
	}
	if send(payload, "a", 0, true, 202) != "accepted" || send(payload, "a", 0, true, 202) != "duplicate" || send(payload, "b", 0, true, 202) != "grouped" {
		t.Fatal("deduplication")
	}
	send(`{"kind":"push"}`, "a", 0, true, 403)
	h.restart()
	if err = h.w.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	s, err = h.Schedule(h.ctx, s.ID)
	if err != nil || s.Queued != 1 || s.LastRun != "" {
		t.Fatal(s, err)
	}
	h.clock.Add(700)
	if err = h.w.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	s, err = h.Schedule(h.ctx, s.ID)
	if err != nil || s.LastRun == "" {
		t.Fatal(s, err)
	}
	r := h.until(s.LastRun, "", "completed")
	if strings.Count(string(r.Input), "@bot") != 2 {
		t.Fatal("did not preserve grouped input")
	}
	if _, err = os.Stat(filepath.Join(h.Root, "hacked")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("external data became a command")
	}
	h.clock.Add(1000)
	_ = h.w.Tick(h.ctx)
	s, _ = h.Schedule(h.ctx, s.ID)
	if _, err = h.SetHook(h.ctx, s.ID, []byte(strings.Repeat("x", 48)), s.Rev); err != nil {
		t.Fatal(err)
	}
	send(payload, "after", 0, true, 403)
	db, err := os.ReadFile(filepath.Join(h.Root, dbName))
	if err != nil || strings.Contains(string(db), string(secret)) {
		t.Fatal("key in journal", err)
	}
	if err = h.Listen(h.ctx, "0.0.0.0:12345"); err == nil {
		t.Fatal("exposed public listener")
	}
}
