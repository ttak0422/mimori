package runtime

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTranscriptSnapshotsAndHistory(t *testing.T) {
	dir := t.TempDir()
	m, err := load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	s := &session{Summary: Summary{ID: "chat"}}
	m.threads[s.ID] = s
	poll := Request{Op: "list", ID: s.ID, Provider: "codex"}
	s.appendText("記録", true)
	s.appendText("（非公開）", false)
	before := m.handle(poll)
	s.appendText("済み", true)
	full := m.handle(poll)
	s.appendText(strings.Repeat("返答", 30000), false)
	if before.Text != "記録（非公開）" || full.Text != "記録（非公開）済み" {
		t.Fatal("a previous response was mutated")
	}
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	m, err = load(dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	restored := m.handle(poll)
	m.threads[s.ID].appendText("!", true)
	if restored.Text != "記録済み" || m.handle(poll).Text != "記録済み!" {
		t.Fatal("incorrect history after restoring and resuming")
	}
}

func TestTranscriptTruncation(t *testing.T) {
	s := &session{Summary: Summary{ID: "chat"}}
	m := &manager{threads: map[string]*session{s.ID: s}}
	var want string
	for i, chunk := range []string{
		strings.Repeat("x", 32<<10), "界", strings.Repeat("y", (96<<10)-3),
		"z", strings.Repeat("日本語", 12000), strings.Repeat("🎉", 40000), "end",
	} {
		s.appendText(chunk, true)
		want += chunk
		if len(want) > 128<<10 {
			tail := want[len(want)-(96<<10):]
			want = "…\n" + strings.TrimLeftFunc(tail, func(r rune) bool { return r == utf8.RuneError })
		}
		got := m.handle(Request{Op: "list", ID: s.ID}).Text
		if got != want || !utf8.ValidString(got) {
			t.Fatalf("chunk %d: got %d bytes, want %d", i, len(got), len(want))
		}
	}
}

func BenchmarkTranscriptStream(b *testing.B) {
	const chunk = "0123456789abcdef0123456789abcdef"
	const count = 5120
	b.SetBytes(count * int64(len(chunk)))
	b.ReportAllocs()
	for b.Loop() {
		var s session
		for range count {
			s.appendText(chunk, true)
		}
	}
}
