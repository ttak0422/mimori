package runtime

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFileApproval(t *testing.T) {
	change := fields{"path": "old\nname", "kind": fields{"type": "update", "move_path": "new"}, "diff": "-old\n+new"}
	add := fields{"path": "extra", "kind": fields{"type": "add"}, "diff": "+extra"}
	patch := filePatch{text: renderChanges(raw([]fields{change, add}))}
	got := patch.approval(raw(fields{"reason": "write", "grantRoot": "/work"}))
	for _, part := range []string{`update "old\nname" → "new"`, "-old\n+new", `add "extra"`, "+extra", `"write"`, `"/work"`} {
		if !strings.Contains(got, part) {
			t.Fatalf("missing %q in %q", part, got)
		}
	}
	for _, data := range []json.RawMessage{
		nil, raw([]fields{}), raw([]fields{change, {}}),
		raw([]fields{{"path": "missing", "kind": fields{"type": "add"}}}),
		raw([]fields{{"path": "unknown", "kind": fields{"type": "other"}, "diff": "+x"}}),
		raw([]fields{{"path": "large", "kind": fields{"type": "add"}, "diff": strings.Repeat("x", maxApprovalText)}}),
	} {
		if text := renderChanges(data); text != "" {
			t.Fatalf("incomplete or invalid patch was eligible for approval: %.100q", text)
		}
	}
	if patch.approval(raw(fields{"reason": strings.Repeat("x", maxApprovalText)})) != "" {
		t.Fatal("oversized approval")
	}
}
