package runtime

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

func TestOrganizeTitlePinOrderAndGroup(t *testing.T) {
	m := claudeFixture(t)
	q := Request{Cwd: t.TempDir(), Prompt: "日本語の保存済み依頼\nの続き", History: true}
	a := issue(t, m, "launch", "", q)
	complete(t, m, a.ID, a.RunID)
	b := issue(t, m, "launch", "", Request{Cwd: q.Cwd})
	rename := Request{Title: new("手動"), PreviousTitle: new(a.Threads[0].Title), Options: Options{Token: "title"}}
	issue(t, m, "rename", a.ID, rename)
	if !issue(t, m, "rename", a.ID, rename).Replayed {
		t.Fatal("title receipt")
	}
	rename.Title = new("changed")
	if control(m, "rename", a.ID, rename).Error == "" {
		t.Fatal("conflicting rename")
	}
	issue(t, m, "regenerate-title", a.ID, Request{PreviousTitle: new("手動"), Run: a.RunID})
	for _, id := range []string{a.ID, b.ID, a.ID} {
		issue(t, m, "organize", id, Request{Value: new(true), Options: Options{Mode: "pin"}})
	}
	group := Request{Options: Options{Mode: "group", Group: "候補"}}
	issue(t, m, "organize", a.ID, group)
	group.Group = "別"
	if control(m, "organize", a.ID, group).Error == "" {
		t.Fatal("overwrote group")
	}
	issue(t, m, "organize", a.ID, Request{Options: Options{Mode: "ungroup", Expected: "候補"}})
	issue(t, m, "organize", a.ID, group)
	issue(t, m, "organize", a.ID, Request{Value: new(true), Options: Options{Mode: "snooze"}})
	cold, err := load(filepath.Dir(m.file), m.provider)
	if err != nil {
		t.Fatal(err)
	}
	history := issue(t, cold, "titles", a.ID, Request{})
	row := history.Threads[0]
	if !row.Pinned || row.PinOrder <= 0 || row.PinOrder >= cold.threads[b.ID].PinOrder || row.Group != "別" || !row.Snoozed || row.SnoozedUntil != 0 || row.Title != "日本語の保存済み依頼 の続き" {
		t.Fatal(row)
	}
	if len(history.Titles) != 2 || history.Titles[0].Source != "manual" || history.Titles[1].Source != "generated" || history.Titles[1].Run != a.RunID {
		t.Fatal(history.Titles)
	}
	later := time.Now().Add(time.Minute).UnixMilli()
	snoozed := issue(t, cold, "organize", a.ID, Request{Options: Options{Mode: "snooze", Until: later}})
	if snoozed.Threads[0].Snoozed || snoozed.Threads[0].SnoozedUntil != later {
		t.Fatal(snoozed)
	}
}
func TestOrganizeAfterSuccessAndStop(t *testing.T) {
	m := claudeFixture(t)
	for _, stop := range []bool{true, false} {
		a := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "stay running"})
		awaitReview(t, m, a.ID, func(s Summary, _ Response) bool { return s.CanSteer })
		schedule := Request{Run: a.RunID, Value: new(true), Options: Options{Mode: "settled"}}
		early := issue(t, m, "organize", a.ID, schedule)
		if early.Threads[0].Settled || early.Threads[0].OrganizeAfter != "settled" {
			t.Fatal(early)
		}
		if stop {
			issue(t, m, "stop", a.ID, Request{Run: a.RunID})
		} else {
			issue(t, m, "steer", a.ID, Request{Run: a.RunID, Prompt: "done"})
		}
		res := issue(t, m, "wait", a.ID, Request{Run: a.RunID, Options: Options{Timeout: 3500}})
		row := res.Threads[0]
		if res.Timeout || row.Settled == stop || row.OrganizeAfter != "" || !stop && (row.WakeEpoch == 0 || row.Status != turn.Completed) {
			t.Fatal(res)
		}
	}
}
