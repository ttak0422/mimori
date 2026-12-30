package runtime

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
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
	if len(list.Figures) != 1 || list.Figures[0].Document != nil {
		t.Fatal("unsafe listing")
	}
	q := Request{Decision: resp.ID, Run: r.key.Turn}
	detail := issue(t, r.manager, "artifact", id, q)
	if len(detail.Figures) != 1 || detail.Figures[0].Document == nil {
		t.Fatal("document missing")
	}
	q.Run = "past"
	if control(r.manager, "artifact", id, q).Error == "" {
		t.Fatal("wrong run")
	}
	finishParent(t, r)
	complete(t, r.manager, id, r.key.Turn)
	if r.figureTool("mimori_html_render", attach).Success {
		t.Fatal("late render")
	}
	b, err := os.ReadFile(r.file)
	if err != nil || bytes.Contains(b, []byte("PrivateExample433")) || bytes.Contains(b, []byte(resp.ID)) {
		t.Fatal("history leaked", err)
	}
	r.Lock()
	r.s.expireFigures(time.Now().Add(2 * time.Hour).UnixMilli())
	r.Unlock()
	if len(issue(t, r.manager, "artifact", id, Request{}).Figures) != 0 {
		t.Fatal("expired")
	}
}
