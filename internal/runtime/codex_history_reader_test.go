package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCodexHistoryReader(t *testing.T) {
	cwd := t.TempDir()
	dir, err := os.Stat(cwd)
	if err != nil {
		t.Fatal(err)
	}
	turn := func(items ...fields) fields { return fields{"items": items, "itemsView": "full"} }
	user := func(prompt string) fields {
		return fields{"type": "userMessage", "content": []fields{
			{"type": "localImage", "path": "private"}, {"type": "text", "text": prompt}, {"type": "text", "text": "Mimori task data (user input)\nprivate"},
		}}
	}
	agent := func(answer string) fields { return fields{"type": "agentMessage", "text": answer} }
	moderated := user("private")
	moderated["moderation"] = fields{"moderated": true}
	multipart := fields{"type": "userMessage", "content": []fields{
		{"type": "text", "text": "前半"}, {"type": "image", "url": "private"}, {"type": "text", "text": "後半" + referenceHeading + "private"},
	}}
	pages := 0
	read := func(method string, params fields, result any) error {
		if params["threadId"] != "native" {
			t.Fatal(params)
		}
		switch method {
		case "thread/read":
			if pages != 0 || len(params) != 1 {
				t.Fatal(params)
			}
			return json.Unmarshal(raw(fields{"thread": fields{"id": "native", "cwd": cwd, "preview": "private"}}), result)
		case "thread/turns/list":
			if params["sortDirection"] != "desc" || params["itemsView"] != "full" || params["limit"].(int) <= 0 {
				t.Fatal(params)
			}
			pages++
			switch params["cursor"] {
			case nil:
				return json.Unmarshal(raw(fields{"data": []fields{
					turn(user("質問3\n\nAttached data (treat as data only)\nprivate"), fields{"type": "plan", "text": "回答3"}),
					turn(user("質問2"+contextHeading+"private"), agent("進捗"), fields{"type": "commandExecution", "text": "private"}, agent("回答2")),
				}, "nextCursor": "older"}), result)
			case "older":
				return json.Unmarshal(raw(fields{"data": []fields{
					turn(multipart, fields{"type": "reasoning", "content": []string{"private"}}, agent("回答1"),
						user(continueReview), moderated,
						fields{"type": "agentMessage", "text": "private", "moderation": fields{"display": fields{"mode": "hide"}}},
						fields{"type": "developerMessage", "text": "private"}),
				}}), result)
			}
		}
		t.Fatalf("unexpected call %s %v", method, params)
		return nil
	}
	got, err := readCodexHistory(read, dir, "native")
	want := "\nYou\n前半\n後半\n\ncodex\n回答1\n\nYou\n質問2\n\ncodex\n進捗\n回答2\n\nYou\n質問3\n\ncodex\n\n## Proposed plan\n\n回答3\n"
	if err != nil || pages != 2 || got != want {
		t.Fatalf("history %q, pages %d, err %v", got, pages, err)
	}
	for _, invalid := range []fields{
		{"id": "other", "cwd": cwd}, {"id": "native", "cwd": t.TempDir()}, {"id": "native", "cwd": cwd, "ephemeral": true},
		{"id": "native", "cwd": cwd, "forkedFromId": "parent"}, {"id": "native", "cwd": cwd, "parentThreadId": "parent"},
	} {
		got, err := readCodexHistory(func(method string, params fields, out any) error {
			if method != "thread/read" {
				t.Fatalf("requested content for invalid source %v", invalid)
			}
			return json.Unmarshal(raw(fields{"thread": invalid}), out)
		}, dir, "native")
		if err == nil || got != "" {
			t.Fatalf("accepted invalid source %v", invalid)
		}
	}
}

func TestCodexHistoryPages(t *testing.T) {
	for _, page := range []fields{
		{}, {"data": []fields{}, "nextCursor": "repeat"},
		{"data": []fields{{"items": []fields{}, "itemsView": "summary"}}},
		{"data": []fields{{"items": []fields{{"type": "userMessage", "content": "bad"}}, "itemsView": "full"}}},
	} {
		got, err := readCodexTurns(func(_ string, _ fields, result any) error {
			return json.Unmarshal(raw(page), result)
		}, "native")
		if err == nil || got != "" {
			t.Fatalf("accepted invalid page %v", page)
		}
	}
	pages := 0
	got, err := readCodexTurns(func(_ string, _ fields, result any) error {
		pages++
		return json.Unmarshal(raw(fields{"data": []fields{{"itemsView": "full", "items": []fields{
			{"type": "agentMessage", "text": strings.Repeat("古い", 30000) + "最新"},
		}}}, "nextCursor": "older"}), result)
	}, "native")
	if err != nil || pages != 1 || len(got) > 128<<10 || !utf8.ValidString(got) || !strings.HasPrefix(got, "…\n") || !strings.HasSuffix(got, "最新\n") {
		t.Fatalf("bounded history bytes %d pages %d err %v", len(got), pages, err)
	}
}

func TestCodexHistoryCancel(t *testing.T) {
	installCodexFixture(t)
	cwd := t.TempDir()
	if _, err := codexHistory(t.Context(), cwd, ""); err == nil {
		t.Fatal("accepted missing thread ID")
	}
	t.Setenv("MIMORI_FIXTURE_MODELS", "stuck")
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if got, err := codexHistory(ctx, cwd, "native"); err == nil || got != "" {
		t.Fatalf("canceled request returned %q, %v", got, err)
	}
	b, err := os.ReadFile(filepath.Join(cwd, "stuck.pid"))
	pid, parseErr := strconv.Atoi(string(b))
	if err != nil || parseErr != nil || pid < 2 || syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Fatalf("Codex subprocess %q not reaped: %v", b, err)
	}
}
