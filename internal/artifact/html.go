// Package artifact validates self-contained, bounded HTML for the isolated
// viewer. It never reads a model-supplied file path.
package artifact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

var Viewer string // optional build-time path to the dedicated helper

type Document struct {
	Title string `json:"title"`
	HTML  string `json:"html"`
}

type Preview struct {
	Height int    `json:"height"`
	PNG    []byte `json:"png"`
}

func Available() bool {
	if !filepath.IsAbs(Viewer) {
		return false
	}
	info, err := os.Stat(Viewer)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

func words(s string) map[string]bool {
	result := map[string]bool{}
	for _, v := range strings.Fields(s) {
		result[strings.ToLower(v)] = true
	}
	return result
}

var tags = words("html head body title style main section article nav header footer aside div p span b strong i em u sub sup small code pre kbd blockquote br hr time h1 h2 h3 h4 h5 h6 ol ul li dl dt dd table caption thead tbody tfoot tr td th col colgroup details summary label output input meter progress figure figcaption mark samp var s del ins abbr svg g rect circle ellipse path polygon polyline line text tspan desc defs linearGradient stop radialGradient clipPath")
var attrs = words("lang dir id class title role style hidden data-factor data-bar colspan rowspan scope open for type name checked min max step value low high optimum width height x y x1 x2 y1 y2 dx dy d rx ry r cx cy points viewBox fill fill-opacity fill-rule stroke stroke-linecap stroke-linejoin stroke-width stroke-dasharray stroke-dashoffset stroke-opacity font-size font-weight text-anchor dominant-baseline font-family transform opacity offset stop-color stop-opacity preserveAspectRatio xmlns")
var controls = words("range radio checkbox")

func cleanStyle(v string) bool {
	v = strings.ToLower(v)
	for _, s := range []string{"url", "@import", "@font", "expression", "image-set", "image(", "behavior", "-moz-binding", "-webkit-user-modify", "javascript:", "data:", "file:", "/*", "\\", "<"} {
		if strings.Contains(v, s) {
			return false
		}
	}
	return true
}

const prefix = `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-src 'none'; object-src 'none'"><meta name="referrer" content="no-referrer"><style>html{font:15px -apple-system,system-ui,sans-serif;background:#fff;color:#20252a}body{margin:20px;overflow-wrap:anywhere}svg{max-width:100%}table{border-collapse:collapse}td,th{padding:4px 10px;text-align:left}input{max-width:100%}pre{white-space:pre-wrap}*{animation:none!important;transition:none!important}</style>`

func Prepare(title, source string) (Document, error) {
	var zero Document
	if strings.TrimSpace(source) == "" || len(source) > 96<<10 || !utf8.ValidString(source) || strings.ContainsRune(source, 0) {
		return zero, errors.New("expected up to 96 KiB of inline HTML")
	}
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > 120 || strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return zero, errors.New("short, single-line figure title required")
	}
	dom, e := html.Parse(strings.NewReader(source))
	if e != nil {
		return zero, e
	}
	var head, body *html.Node
	n := 0
	var check func(*html.Node, int) error
	check = func(node *html.Node, depth int) error {
		n++
		if n > 4096 || depth > 48 {
			return errors.New("document exceeds tree size limit")
		}
		if node.Type == html.ElementNode {
			tag := strings.ToLower(node.Data)
			// A complete HTML example may specify its own UTF-8 encoding
			// or viewport. Omit these when rebuilding the viewer's head.
			if tag == "meta" && node.Parent == head && layoutMetadata(node.Attr) {
				return nil
			}
			if !tags[tag] {
				return fmt.Errorf("unsupported HTML element %q", tag)
			}
			if tag == "head" {
				head = node
			}
			if tag == "body" {
				body = node
			}
			inputOK := tag != "input"
			for _, a := range node.Attr {
				key := strings.ToLower(a.Key)
				if a.Namespace != "" || !attrs[key] && !strings.HasPrefix(key, "aria-") {
					return fmt.Errorf("unsupported HTML attribute %q", key)
				}
				if key == "type" && tag == "input" {
					inputOK = controls[strings.ToLower(a.Val)]
				}
				if key == "style" || key == "stroke" || key == "fill" || key == "font-family" {
					if !cleanStyle(a.Val) {
						return errors.New("non-local styles are unavailable")
					}
				}
			}
			if !inputOK {
				return errors.New("only radio, checkbox and range controls are available")
			}
		}
		if node.Type == html.TextNode && node.Parent != nil && node.Parent.Data == "style" && !cleanStyle(node.Data) {
			return errors.New("stylesheet references and escapes are disabled")
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if err := check(c, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(dom, 0); err != nil {
		return zero, err
	}
	if head == nil || body == nil {
		return zero, errors.New("document has no body")
	}
	var b bytes.Buffer
	b.WriteString(prefix)
	for v := head.FirstChild; v != nil; v = v.NextSibling {
		if v.Type == html.ElementNode && v.Data == "meta" {
			continue
		}
		if err := html.Render(&b, v); err != nil {
			return zero, err
		}
	}
	b.WriteString("</head>")
	if err := html.Render(&b, body); err != nil {
		return zero, err
	}
	b.WriteString("</html>")
	if b.Len() > 160<<10 {
		return zero, errors.New("document too large after normalization")
	}
	return Document{Title: title, HTML: b.String()}, nil
}

func layoutMetadata(attrs []html.Attribute) bool {
	var viewport bool
	for _, a := range attrs {
		switch a.Key {
		case "charset":
			return len(attrs) == 1 && strings.EqualFold(a.Val, "utf-8")
		case "name":
			viewport = strings.EqualFold(a.Val, "viewport")
		case "content":
		default:
			return false
		}
	}
	return viewport
}

func command(ctx context.Context, doc Document, mode string) (*exec.Cmd, func(), error) {
	if !Available() {
		return nil, nil, errors.New("isolated HTML viewer unavailable")
	}
	if !strings.HasPrefix(doc.HTML, prefix) {
		return nil, nil, errors.New("expected a checked document")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil || buf.Len() > 256<<10 {
		return nil, nil, errors.New("encoded document too large")
	}
	home, err := os.MkdirTemp("", "mimori-view-")
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, Viewer, mode)
	cmd.Stdin = &buf
	cmd.Dir = home
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + home, "CFFIXED_USER_HOME=" + home, "LANG=en_US.UTF-8"}
	cmd.WaitDelay = time.Second
	return cmd, func() { _ = os.RemoveAll(home) }, nil
}

func Snapshot(ctx context.Context, doc Document) (Preview, error) {
	var v Preview
	timeout, cancel := context.WithTimeout(ctx, 11*time.Second)
	defer cancel()
	cmd, cleanup, err := command(timeout, doc, "--preview")
	if err != nil {
		return v, err
	}
	defer cleanup()
	b, err := cmd.Output()
	if err != nil || len(b) > 2<<20 || json.Unmarshal(b, &v) != nil || v.Height < 1 || v.Height > 4200 || len(v.PNG) > 1<<20 {
		if timeout.Err() != nil {
			return Preview{}, timeout.Err()
		}
		return Preview{}, errors.New("isolated preview failed or exceeded its size limit")
	}
	size, err := png.DecodeConfig(bytes.NewReader(v.PNG))
	if err != nil || size.Width < 1 || size.Width > 2048 || size.Height < 1 || size.Height > 8400 {
		return Preview{}, errors.New("invalid preview bitmap")
	}
	return v, nil
}
func Show(ctx context.Context, doc Document) error {
	cmd, cleanup, err := command(ctx, doc, "--show")
	if err != nil {
		return err
	}
	defer cleanup()
	return cmd.Run()
}
