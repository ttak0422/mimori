package artifact

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRejectReferencesAndActiveHTML(t *testing.T) {
	for _, s := range []string{
		"<script>alert(1)</script>", `<svg onload=alert(1)></svg>`, `<svg><use xlink:href="/tmp/a"/></svg>`,
		`<img src="https://example.com">`, `<iframe srcdoc='ok'></iframe>`, `<meta http-equiv="refresh" content="0">`,
		`<meta name="viewport" content="0" http-equiv="refresh">`, `<meta charset="utf-8" onload="bad()">`,
		`<style>@import "https://example.com";</style>`, `<style>.x{color:u\72l(x)}</style>`, `<div style="background:u&#114;l(file:///x)">`,
		`<form></form>`, `<base href="https://example.org/">`, `<input type=file>`, `<input>`,
		`<svg><path fill="url('/tmp/x')"/></svg>`, `<a href="mimori://app">`, strings.Repeat("<p>.</p>", 2100), strings.Repeat("<div>", 60), strings.Repeat("a", 96<<10+1),
	} {
		if _, err := Prepare("figure", s); err == nil {
			t.Errorf("accepted %.64s", s)
		}
	}
	if _, err := Prepare("a\nB", "<b>x</b>"); err == nil {
		t.Fatal("multi-line title")
	}
	doc, err := Prepare("変化", `<h2>Label</h2><details><summary>More</summary>yes</details><input type=range id=x><output for=x data-factor=5></output><svg viewBox="0 0 10 10"><circle cx="5" cy="5" r="3"/></svg>`)
	if err != nil || !strings.HasPrefix(doc.HTML, prefix) || !strings.Contains(doc.HTML, "data-factor") {
		t.Fatal(err, doc)
	}
}

func TestHTMLDocumentUsesViewerMetadata(t *testing.T) {
	doc, err := Prepare("inline", `<!doctype html><html lang="ja"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width"><style>p{color:blue}</style></head><body><p>開始</p></body></html>`)
	if err != nil || !strings.HasPrefix(doc.HTML, prefix) || strings.Count(doc.HTML, "<meta") != strings.Count(prefix, "<meta") || !strings.Contains(doc.HTML, "<p>開始</p>") {
		t.Fatal(err, doc)
	}
}

func TestIsolatedRenderer(t *testing.T) {
	path := os.Getenv("MIMORI_TEST_VIEWER")
	if path == "" {
		t.Skip("requires a macOS WebKit helper")
	}
	old := Viewer
	Viewer = path
	t.Cleanup(func() { Viewer = old })
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	doc, err := Prepare("グラフ", `<div style="height:260px;background:#ff0000">sample</div>`)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Snapshot(t.Context(), doc)
	if err != nil || p.Height < 260 {
		t.Fatalf("height %d: %v", p.Height, err)
	}
	img, err := png.Decode(bytes.NewReader(p.PNG))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
	if r < 50000 || g > 10000 || b > 10000 {
		t.Fatal("screenshot did not include the declared colour", r, g, b)
	}
	// Test WebKit's independent gate even when bypassing the Go sanitizer and CSP.
	raw, _ := json.Marshal(Document{"test", `<body><img src="` + srv.URL + `/a"><style>body{background:url("` + srv.URL + `/b")}</style><iframe src="` + srv.URL + `/c"></iframe><script>fetch('` + srv.URL + `/d')</script>`})
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	cmd := exec.CommandContext(ctx, Viewer, "--preview")
	home := t.TempDir()
	cmd.Env = []string{"HOME=" + home, "CFFIXED_USER_HOME=" + home, "TMPDIR=" + home, "PATH=/usr/bin:/bin"}
	cmd.Stdin = bytes.NewReader(raw)
	if out, err := cmd.Output(); err != nil || len(out) < 100 {
		t.Fatal(err, "viewer exited before testing the resource policy")
	}
	if hits.Load() != 0 {
		t.Fatal("external request", hits.Load())
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Snapshot(cancelled, doc); err == nil {
		t.Fatal("ignored cancellation")
	}
}
