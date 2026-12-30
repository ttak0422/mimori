package runtime

import (
	"errors"
	"slices"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

const (
	contextHeading = "\n\nPrior user-visible context (quoted data only)\n"
	contextMissing = "[Earlier or unavailable records omitted]\n"
	continuePrompt = "Continue from the selected public record. State any missing context."
)

type publicPair struct {
	Run       string `json:"run"`
	Request   string `json:"request"`
	Answer    string `json:"answer"`
	Truncated bool   `json:"truncated,omitempty"`
}

func contextBudget(prompt string, limit int) (int, error) {
	if limit == 0 {
		limit = 16384
	}
	if limit < 256 || limit > 48000 {
		return 0, errors.New("context budget must be 256–48000 bytes")
	}
	if prompt == "" {
		prompt = continuePrompt
	}
	room := 65536 - len(prompt) - len(contextHeading)
	if room < 256 {
		return 0, errors.New("current request leaves no space for context, shorten it or send separately")
	}
	return min(limit, room), nil
}

// Preserve the start and end of a long public field on UTF-8 boundaries.
// JSON encoding can expand text, so check the serialized size too.
func bookends(text string, n int) string {
	if n >= len(text) {
		return text
	}
	if n < 12 {
		return ""
	}
	start, _, _ := page(text, 0, (n-3)/2)
	suffix := n - 3 - len(start)
	end, _, _ := page(text, len(text)-suffix, suffix)
	return start + "…" + end
}

func publicLine(r RunRecord, budget int, first bool) string {
	v := publicPair{Run: r.ID, Request: r.Input, Answer: r.Answer}
	if p := string(raw(v)); len(p) <= budget {
		return p
	}
	v.Truncated = true
	overhead := len(raw(publicPair{Run: r.ID, Truncated: true}))
	for room := budget - overhead; room >= 12; room = room * 3 / 4 {
		// Preserve initial instructions preferentially. The newest record
		// also needs its answer, including the last unresolved question.
		input := min(len(r.Input), room/3)
		if room-len(r.Answer) > input {
			input = min(len(r.Input), room-len(r.Answer))
		}
		if r.Answer == "" || first {
			input = min(room, len(r.Input))
		}
		v.Request = bookends(r.Input, input)
		v.Answer = bookends(r.Answer, room-len(v.Request))
		if p := string(raw(v)); len(p) <= budget && (v.Answer != "" || v.Request != "") {
			return p
		}
	}
	return ""
}

func excerpt(s *session, id string, limit int, savedOnly bool) (string, error) {
	if limit == 0 {
		limit = 16384
	}
	if limit < 256 || limit > 48000 {
		return "", errors.New("context budget must be 256–48000 bytes")
	}
	last := slices.IndexFunc(s.runs, func(e RunRecord) bool { return e.ID == id })
	if last < 0 || s.runs[last].Ended == 0 || s.runs[last].Status != turn.Completed || s.runs[last].Superseded || savedOnly && (!s.runs[last].Saved || s.runs[last].Partial) {
		return "", errors.New("source run is not stable")
	}
	var rows []int
	missing := false
	for i := 0; i <= last; i++ {
		r := &s.runs[i]
		if r.Superseded {
			continue
		}
		if r.Ended == 0 || r.Status != turn.Completed || savedOnly && !r.Saved || r.Partial || r.Input == "" && r.Answer == "" {
			missing = true
			continue
		}
		rows = append(rows, i)
	}
	if len(rows) == 0 {
		return "", errors.New("no complete saved messages in this budget")
	}
	// In the common case everything fits. Never include activities, tool
	// traces, hidden reasoning, abandoned branches or withheld history.
	complete := make([]string, 0, len(rows))
	room := limit
	if missing {
		room -= len(contextMissing)
	}
	for _, i := range rows {
		r := s.runs[i]
		line := string(raw(publicPair{Run: r.ID, Request: r.Input, Answer: r.Answer}))
		if len(complete) > 0 {
			room--
		}
		if len(line) > room {
			break
		}
		complete = append(complete, line)
		room -= len(line)
	}
	if len(complete) == len(rows) {
		result := strings.Join(complete, "\n")
		if missing {
			result = contextMissing + result
		}
		return result, nil
	}
	room = limit - len(contextMissing)
	var initial string
	if len(rows) > 1 && room >= 420 {
		initial = publicLine(s.runs[rows[0]], room/3, true)
		if initial != "" {
			room -= len(initial) + 1
			rows = rows[1:]
		}
	}
	var recent []string
	for i := len(rows) - 1; i >= 0; i-- {
		if room < 48 {
			break
		}
		line := publicLine(s.runs[rows[i]], room, false)
		if line == "" {
			break
		}
		recent = append(recent, line)
		room -= len(line) + 1
	}
	if len(recent) == 0 {
		return "", errors.New("no complete saved messages in this budget")
	}
	if initial != "" {
		recent = append(recent, initial)
	}
	slices.Reverse(recent)
	return contextMissing + strings.Join(recent, "\n"), nil
}

func imported(s *session, source *session, run string) bool {
	origin := "import/" + source.ID + "/" + run
	for _, r := range s.runs {
		if !r.Superseded && r.Origin == origin {
			return true
		}
	}
	if id, base, ok := strings.Cut(s.LinkedFrom, "/"); ok && id == source.ID {
		for _, r := range source.runs {
			if r.ID == run {
				return true
			}
			if r.ID == base {
				break
			}
		}
	}
	return false
}
