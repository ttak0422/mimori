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
}

func (t *transcript) String() string {
	if t.restored != "" {
		return t.restored
	}
	return t.buf.String()
}

func (t *transcript) append(chunk string) {
	t.quoted = nil
	const limit, keep = 128 << 10, 96 << 10
	current := t.String()
	if len(current)+len(chunk) > limit {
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
		t.restored = ""
		t.buf.Reset()
		t.buf.Grow(limit)
		t.buf.WriteString("…\n")
	} else if t.restored != "" {
		t.buf.Grow(len(t.restored) + len(chunk))
		t.buf.WriteString(t.restored)
		t.restored = ""
	}
	t.buf.WriteString(chunk)
}
