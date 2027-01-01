package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Reading a saved thread must not subscribe to it, replay its tools or
// resume generation. Verify the session before requesting its contents.
func codexHistory(ctx context.Context, cwd, native string) (string, error) {
	if !validChildID(native) || !filepath.IsAbs(cwd) {
		return "", errors.New("invalid Codex history request")
	}
	dir, err := os.Stat(cwd)
	if err != nil || !dir.IsDir() {
		return "", errors.New("working directory unavailable")
	}
	return withCodexReader(ctx, cwd, func(read codexRead) (string, error) {
		return readCodexHistory(read, dir, native)
	})
}

func readCodexHistory(read codexRead, dir os.FileInfo, native string) (string, error) {
	var result struct {
		Thread struct {
			ID, Cwd, ForkedFromID, ParentThreadID string
			Ephemeral                             bool
		}
	}
	if err := read("thread/read", fields{"threadId": native}, &result); err != nil {
		return "", err
	}
	t := result.Thread
	if t.ID != native || t.Ephemeral || t.ForkedFromID != "" || t.ParentThreadID != "" || !filepath.IsAbs(t.Cwd) {
		return "", errors.New("unexpected Codex history source")
	}
	if actual, err := os.Stat(t.Cwd); err != nil || !os.SameFile(dir, actual) {
		return "", errors.New("Codex history belongs to a different directory")
	}
	return readCodexTurns(read, native)
}

type codexHistoryItem struct {
	Type, Text string
	Content    json.RawMessage // reasoning and userMessage have different shapes
	Moderation struct {
		Moderated bool
		Display   struct{ Mode string }
	}
}

// Both legacy and paginated sessions support thread/turns/list. Turns
// arrive newest first, but each turn's items are already chronological.
func readCodexTurns(read codexRead, native string) (string, error) {
	const pageSize, maxPages = 5, 20
	params := fields{"threadId": native, "sortDirection": "desc", "limit": pageSize, "itemsView": "full"}
	cursors := map[string]bool{}
	var turns []string
	total := 0
	for {
		var page struct {
			Data []struct {
				Items     []codexHistoryItem
				ItemsView string
			}
			NextCursor string
		}
		if err := read("thread/turns/list", params, &page); err != nil {
			return "", err
		}
		if page.Data == nil || len(page.Data) > pageSize || len(page.NextCursor) > 4096 || cursors[page.NextCursor] {
			return "", errors.New("invalid Codex history page")
		}
		for _, turn := range page.Data {
			if turn.Items == nil || turn.ItemsView != "full" {
				return "", errors.New("incomplete Codex history")
			}
			text, err := codexTurnText(turn.Items)
			if err != nil {
				return "", err
			}
			turns = append(turns, text)
			total += len(text)
			if total > 128<<10 {
				break
			}
		}
		if total > 128<<10 || page.NextCursor == "" {
			break
		}
		if len(cursors)+1 >= maxPages {
			if total > 0 {
				turns = append(turns, "…\n")
			}
			break
		}
		cursors[page.NextCursor] = true
		params["cursor"] = page.NextCursor
	}
	slices.Reverse(turns)
	var display transcript
	display.append(strings.Join(turns, ""))
	return display.String(), nil
}

func codexTurnText(items []codexHistoryItem) (string, error) {
	var b strings.Builder
	agent := false
	for _, item := range items {
		mode := item.Moderation.Display.Mode
		if item.Moderation.Moderated || mode != "" && mode != "show" {
			continue
		}
		switch item.Type {
		case "userMessage":
			text, err := codexPromptText(item.Content)
			if err != nil {
				return "", err
			}
			if text != "" {
				b.WriteString("\nYou\n")
				b.WriteString(text)
				b.WriteByte('\n')
				agent = false
			}
		case "agentMessage", "plan":
			if strings.TrimSpace(item.Text) == "" {
				continue
			}
			if !agent {
				b.WriteString("\ncodex\n")
				agent = true
			}
			if item.Type == "plan" {
				b.WriteString("\n## Proposed plan\n\n")
			}
			b.WriteString(item.Text)
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

// Mimori can append attachments, context excerpts and task data to the
// outgoing message. Keep the original prompt in the visible transcript.
func codexPromptText(content json.RawMessage) (string, error) {
	var parts []struct{ Type, Text string }
	if json.Unmarshal(content, &parts) != nil || parts == nil {
		return "", errors.New("invalid Codex user message")
	}
	var text []string
	for _, part := range parts {
		if part.Type == "text" {
			text = append(text, part.Text)
		}
	}
	prompt := strings.Join(text, "\n")
	for _, heading := range []string{contextHeading, referenceHeading, attachmentHeading, taskDataHeading} {
		if before, _, ok := strings.Cut(prompt, heading); ok {
			prompt = strings.TrimSuffix(before, "\n")
		}
	}
	if prompt == continueReview || strings.TrimSpace(prompt) == "" {
		return "", nil
	}
	return prompt, nil
}
