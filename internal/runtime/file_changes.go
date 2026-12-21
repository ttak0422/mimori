package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Codex sends individual file snapshots separately from approval requests.
// One map belongs to one active thread/turn. Only a pending decision exposes
// the patch to the editor; the transcript and index never need a copy.
type filePatches map[string]filePatch

type filePatch struct {
	text, request, local string
}

func (p filePatch) waiting(a *approvals) bool {
	return p.local != "" && a.pending[p.request] == p.local
}

func (p filePatch) approval(params json.RawMessage) string {
	var meta struct{ Reason, GrantRoot string }
	if p.text == "" || json.Unmarshal(params, &meta) != nil {
		return ""
	}
	text := "File changes"
	if meta.Reason != "" {
		text += fmt.Sprintf("\nReason: %q", meta.Reason)
	}
	if meta.GrantRoot != "" {
		text += fmt.Sprintf("\nRequests write access under %q for the session", meta.GrantRoot)
	}
	text += "\n" + p.text
	if len(text) > maxApprovalText {
		return ""
	}
	return text
}

func renderChanges(data json.RawMessage) string {
	var changes []struct {
		Path string
		Kind struct {
			Type string
			Move string `json:"move_path"`
		}
		Diff string
	}
	if len(data) > 128<<10 || json.Unmarshal(data, &changes) != nil {
		return ""
	}
	var text strings.Builder
	for _, change := range changes {
		if strings.TrimSpace(change.Path) == "" || (change.Diff == "" && change.Kind.Move == "") {
			return ""
		}
		switch change.Kind.Type {
		case "add", "update", "delete":
			fmt.Fprintf(&text, "\n%s %q", change.Kind.Type, change.Path)
		default:
			return ""
		}
		if change.Kind.Move != "" {
			fmt.Fprintf(&text, " → %q", change.Kind.Move)
		}
		fmt.Fprintf(&text, "\n%s\n", change.Diff)
		if text.Len() > maxApprovalText {
			return ""
		}
	}
	return text.String()
}

// A changed patch invalidates the decision the user was shown, including a
// queued answer for the old local ID. Decline it and require a fresh request.
func (patches filePatches) update(r *run, a *approvals, item string, data json.RawMessage) string {
	if item == "" {
		return ""
	}
	prev := patches[item]
	text := renderChanges(data)
	if text == prev.text {
		return ""
	}
	if text == "" {
		delete(patches, item)
	} else {
		patches[item] = filePatch{text: text}
	}
	if prev.waiting(a) {
		a.expire(r, prev.request)
		return prev.request
	}
	return ""
}
