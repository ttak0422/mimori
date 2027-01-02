package runtime

import (
	"strings"
	"unicode/utf8"
)

// Inactive threads share their restored string between display and history.
// Once a stream starts, Builder.String returns immutable poll snapshots even
// as new deltas arrive or the builder is reset to trim old text.
type transcript struct {
	restored string
	quoted   []byte // JSON for the immutable restored history, never for a live draft.
	buf      strings.Builder

	// Only the live transcript has figures. Replacing it (e.g. rewind)
	// invalidates all positions, even if the replacement text is identical.
	figureLines map[string]int // Zero follows the stream until the turn ends.
	newlines    int
}

func (t *transcript) String() string {
	if t.restored != "" {
		return t.restored
	}
	return t.buf.String()
}

func (t *transcript) followFigure(id string) {
	if len(t.figureLines) == 0 {
		t.figureLines = make(map[string]int)
		t.newlines = strings.Count(t.String(), "\n")
	}
	t.figureLines[id] = 0
}

func (t *transcript) pinFigure(id string) {
	if line := t.figureLine(id); line > 0 {
		t.figureLines[id] = line
	} else {
		delete(t.figureLines, id)
	}
}

func (t *transcript) figureLine(id string) int {
	line, ok := t.figureLines[id]
	if !ok {
		return -1
	}
	if line != 0 {
		return line
	}
	text := t.String()
	if text == "" {
		return -1
	}
	if strings.HasSuffix(text, "\n") {
		return t.newlines
	}
	return t.newlines + 1
}

func (t *transcript) trimFigures(current string, cut int) {
	removed := strings.Count(current[:min(cut, len(current))], "\n")
	for id, line := range t.figureLines {
		if line == 0 {
			continue
		}
		// A cut immediately before the newline also removes the answer.
		if cut >= len(current) || line <= removed || line == removed+1 && current[cut] == '\n' {
			delete(t.figureLines, id)
		} else {
			t.figureLines[id] = line - removed + 1 // Leading ellipsis.
		}
	}
	t.newlines = 1
}

func (t *transcript) append(chunk string) {
	t.quoted = nil
	const limit, keep = 128 << 10, 96 << 10
	current := t.String()
	total := len(current) + len(chunk)
	if total > limit {
		// A provider can send an entire response as a single delta. Copy
		// at most the retained tail, including when it spans two deltas.
		if len(chunk) >= keep {
			chunk = chunk[len(chunk)-keep:]
		} else {
			chunk = current[len(current)-(keep-len(chunk)):] + chunk
		}
		for len(chunk) > 0 && !utf8.RuneStart(chunk[0]) {
			chunk = chunk[1:]
		}
		if len(t.figureLines) > 0 {
			t.trimFigures(current, total-len(chunk))
		}
		t.restored = ""
		t.buf.Reset()
		t.buf.Grow(limit)
		t.buf.WriteString("…\n")
	} else if t.restored != "" {
		t.buf.Grow(len(t.restored) + len(chunk))
		t.buf.WriteString(t.restored)
		t.restored = ""
	}
	if len(t.figureLines) > 0 {
		t.newlines += strings.Count(chunk, "\n")
	}
	t.buf.WriteString(chunk)
}
