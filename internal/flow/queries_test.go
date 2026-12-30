package flow

import (
	"fmt"
	"testing"
)

func TestWorkflowCursorQuestionAndValues(t *testing.T) {
	h := fixture(t)
	h.define(Definition{Name: "approval", Version: "v1", Steps: []Step{{Kind: "approval", Name: "confirm", Prompt: "Ship?", Choices: []string{"yes", "no"}}}})
	ids := []string{}
	for i := 0; i < 5; i++ {
		r, err := h.Start(h.ctx, Start{Definition: "approval", Key: fmt.Sprint(i), Subject: "first", Tags: []string{"tag"}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	q := Query{Limit: 2, Tag: "tag"}
	p, err := h.List(h.ctx, "run", q)
	if err != nil || len(p) != 2 || p[0].ID != ids[4] || p[1].ID != ids[3] {
		t.Fatal(err, p)
	}
	q.Before = p[1].ID
	h.start("new", "approval")
	x := ids[0]
	for i, v := range []any{false, 0, ""} {
		h.control("set", Control{ID: x, Step: fmt.Sprint("slot", i), Key: fmt.Sprint("store", i), Value: encoded(v)})
	}
	h.control("set", Control{ID: ids[3], Step: "slot1", Value: encoded("other")})
	p, err = h.List(h.ctx, "run", q)
	if err != nil || len(p) != 2 || p[0].ID != ids[2] || p[1].ID != ids[1] {
		t.Fatal(err, p)
	}
	h.restart()
	values, err := h.Values(h.ctx, Query{ID: x, Prefix: "slot"})
	if err != nil || len(values) != 3 || string(values[2].Value) != "false" || string(values[1].Value) != "0" {
		t.Fatal(err, values)
	}
	h.control("unset", Control{ID: x, Step: "slot1", Key: "delete"})
	if v, err := h.Values(h.ctx, Query{ID: x, Prefix: "slot", Before: "slot2"}); err != nil || len(v) != 1 || v[0].Key != "slot0" {
		t.Fatal(err, v)
	}
	if _, err := h.Control(h.ctx, "unset", Control{ID: x, Step: "slot"}); err == nil {
		t.Fatal("prefix deletion")
	}
	h.until(x, "confirm", "approval")
	qs, err := h.Questions(h.ctx, Query{ID: x, Kind: "approval"})
	if err != nil || len(qs) != 1 || len(qs[0].Questions) != 1 || len(qs[0].Questions[0].Choices) != 2 {
		t.Fatal(err, qs)
	}
	issue := qs[0].Questions[0]
	if issue.Ticket == "" || issue.Prompt != "Ship?" {
		t.Fatal(issue)
	}
	h.control("withdraw", Control{ID: x, Step: "confirm", Key: "withdrawn", Expected: issue.Ticket, Reason: "no longer needed"})
	h.restart()
	a := h.until(x, "", "paused")
	if decisions := a.Nodes["confirm"].Decisions; len(decisions) == 0 || decisions[0].State != "withdrawn-unanswered" {
		t.Fatal(decisions)
	}
	if qs, err = h.Questions(h.ctx, Query{ID: x}); err != nil || len(qs) != 0 {
		t.Fatal(err, qs)
	}
}

func TestAddressScopedToDefinitionAndEarlyDelivery(t *testing.T) {
	h := fixture(t)
	for _, id := range []string{"one", "two"} {
		h.define(Definition{Name: id, Version: "1", Steps: []Step{{Name: "receive", Kind: "wait", Address: "shared"}}})
	}
	_, err := h.Signal(h.ctx, Control{Definition: "two", Address: "shared", Key: "early", Value: encoded("two")})
	if err != nil {
		t.Fatal(err)
	}
	a := h.start("a", "one")
	h.until(a.ID, "receive", "waiting")
	b := h.start("b", "two")
	if got := h.until(b.ID, "", "completed"); string(got.Nodes["receive"].Output) != `"two"` {
		t.Fatal(got)
	}
	if v := h.tick(a.ID); v.Nodes["receive"].State != "waiting" {
		t.Fatal(v)
	}
}
