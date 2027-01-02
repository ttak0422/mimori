package runtime

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/artifact"
)

func TestFigureScopeAndLifetime(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	data := raw(artifact.Preview{Height: 200, PNG: buf.Bytes()})
	fake := filepath.Join(t.TempDir(), "preview")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ncat >/dev/null\necho '"+string(data)+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	old := artifact.Viewer
	artifact.Viewer = fake
	t.Cleanup(func() { artifact.Viewer = old })
	r := reviewParent(t)
	if _, err := r.toolArguments("mimori_html_render", raw(fields{"id": "x", "html": "swap"})); err == nil {
		t.Fatal("allowed swapping html")
	}
	args := map[string]string{"title": "demo", "html": "<h1>PrivateExample433</h1>"}
	result := r.figureTool("mimori_html_preview", args)
	var resp struct {
		ID     string
		Height int
	}
	if !result.Success || len(result.Image) == 0 || json.Unmarshal([]byte(result.Text), &resp) != nil || resp.ID == "" || resp.Height != 200 {
		t.Fatal(result.Text)
	}
	id := r.key.Thread
	if got := issue(t, r.manager, "artifact", id, Request{}); len(got.Figures) != 0 {
		t.Fatal("unconfirmed figure was exposed")
	}
	preview := Request{Decision: resp.ID, Run: r.key.Turn, Options: Options{Field: "preview"}}
	if control(r.manager, "artifact", id, preview).Error == "" {
		t.Fatal("unconfirmed preview was exposed")
	}
	attach := map[string]string{"id": resp.ID}
	r.Lock()
	f := r.s.figures[resp.ID]
	other := f
	other.Run = "foreign"
	r.s.figures[resp.ID] = other
	r.Unlock()
	if r.figureTool("mimori_html_render", attach).Success {
		t.Fatal("other run")
	}
	r.Lock()
	r.s.figures[resp.ID] = f
	r.Unlock()
	for range 2 {
		if !r.figureTool("mimori_html_render", attach).Success {
			t.Fatal("attach")
		}
	}
	list := issue(t, r.manager, "artifact", id, Request{})
	if len(list.Figures) != 1 || list.Figures[0].Document != nil || list.Figures[0].PNG != nil {
		t.Fatal("unsafe listing")
	}
	q := Request{Decision: resp.ID, Run: r.key.Turn}
	detail := issue(t, r.manager, "artifact", id, q)
	if len(detail.Figures) != 1 || detail.Figures[0].Document == nil || detail.Figures[0].PNG != nil {
		t.Fatal("document missing")
	}
	pngOnly := issue(t, r.manager, "artifact", id, preview)
	if len(pngOnly.Figures) != 1 || pngOnly.Figures[0].Document != nil || !bytes.Equal(pngOnly.Figures[0].PNG, buf.Bytes()) {
		t.Fatal("expected only the checked snapshot")
	}
	q.Run = "past"
	if control(r.manager, "artifact", id, q).Error == "" {
		t.Fatal("wrong run")
	}
	q.Field = "preview"
	if control(r.manager, "artifact", id, q).Error == "" {
		t.Fatal("preview from another run")
	}
	poll := Request{Op: "list", ID: id, Provider: r.provider}
	lastLine := func() int {
		t.Helper()
		out := r.handle(poll)
		want := strings.Count(strings.TrimSuffix(out.Text, "\n"), "\n") + 1
		if len(out.Figures) != 1 || out.Figures[0].Line != want || out.Figures[0].PNG != nil || out.Figures[0].Document != nil {
			t.Fatalf("expected figure metadata after line %d, got %+v", want, out.Figures)
		}
		return want
	}
	r.write("first line\n")
	first := lastLine()
	r.write("You\ncodex")
	if lastLine() != first+2 {
		t.Fatal("figure did not follow the stream")
	}
	finishParent(t, r)
	complete(t, r.manager, id, r.key.Turn)
	end := lastLine()
	next := issue(t, r.manager, "send", id, Request{Prompt: "next"})
	complete(t, r.manager, id, next.RunID)
	if out := r.handle(poll); len(out.Figures) != 1 || out.Figures[0].Line != end {
		t.Fatal("figure moved to the next turn")
	}
	if r.figureTool("mimori_html_render", attach).Success {
		t.Fatal("late render")
	}
	b, err := os.ReadFile(r.file)
	if err != nil || bytes.Contains(b, []byte("PrivateExample433")) || bytes.Contains(b, []byte(resp.ID)) || bytes.Contains(b, raw(buf.Bytes())) {
		t.Fatal("history leaked", err)
	}
	r.Lock()
	r.s.expireFigures(time.Now().Add(2 * time.Hour).UnixMilli())
	r.Unlock()
	if len(issue(t, r.manager, "artifact", id, Request{}).Figures) != 0 {
		t.Fatal("expired")
	}
	if control(r.manager, "artifact", id, preview).Error == "" {
		t.Fatal("expired preview")
	}
}

func TestFigureTranscriptTruncation(t *testing.T) {
	var text transcript
	text.append("old\n")
	text.followFigure("old")
	text.pinFigure("old")
	text.append(strings.Repeat("行\n", 24000) + "retained\n")
	text.followFigure("retained")
	text.pinFigure("retained")
	text.followFigure("live")
	text.append(strings.Repeat("次\n", 10000) + "stream")
	lines := strings.Split(text.String(), "\n")
	if line := text.figureLine("retained"); line < 1 || line > len(lines) || lines[line-1] != "retained" {
		t.Fatalf("incorrect position after trimming: %d", line)
	}
	if text.figureLine("old") != -1 || text.figureLine("live") != len(lines) {
		t.Fatal("trimmed or active figure misplaced")
	}
	text.append(strings.Repeat("巨大\n", 20000))
	if text.figureLine("retained") != -1 || text.figureLine("live") != strings.Count(text.String(), "\n") {
		t.Fatal("incorrect placement after a single oversized delta")
	}
	text = transcript{restored: text.String()}
	if text.figureLine("live") != -1 {
		t.Fatal("reused stale position after rewind")
	}
}

func TestFigureClippedAtRuneBoundary(t *testing.T) {
	var text transcript
	text.append(strings.Repeat("図", 13000) + "\n")
	text.followFigure("first")
	text.pinFigure("first")
	// Only the last byte of the final rune and the newline fit in the tail.
	text.append(strings.Repeat("x", (96<<10)-2))
	if text.figureLine("first") != -1 {
		t.Fatal("a lone newline should not hold a figure")
	}
}
