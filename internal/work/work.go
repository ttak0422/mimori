// Package work records explicit progress across threads and editor sessions.
package work

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Task struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

type Session struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

type Activity struct {
	Sequence int64  `json:"sequence"`
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	At       string `json:"at"`
}

type Work struct {
	ID       string     `json:"id"`
	Project  string     `json:"project"`
	Title    string     `json:"title"`
	Status   string     `json:"status"`
	Updated  string     `json:"updated"`
	Tasks    []Task     `json:"tasks"`
	Sessions []Session  `json:"sessions"`
	Recent   []Activity `json:"recent"`
}

type Change struct {
	Action, ID, Project, Text, Task, Provider, Session string
}

func valid(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 1024 && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (c Change) validate() error {
	if c.Action != "start" && !valid(c.ID) {
		return errors.New("work id required")
	}
	switch c.Action {
	case "start":
		if !valid(c.Project) || !valid(c.Text) || c.ID != "" {
			return errors.New("start requires project and title, without id")
		}
	case "add", "report", "block":
		if !valid(c.Text) {
			return errors.New("single line text required (max 1024 bytes)")
		}
	case "link":
		if !valid(c.Provider) || !valid(c.Session) || !valid(c.Provider+" "+c.Session) {
			return errors.New("provider and session required (max 1024 bytes combined)")
		}
	case "done":
		if !valid(c.Task) {
			return errors.New("task id required")
		}
	case "resume", "complete":
	default:
		return errors.New("unknown work action")
	}
	return nil
}

func (w *Work) apply(c Change) (Activity, error) {
	if w.Status == "completed" && c.Action != "resume" {
		return Activity{}, errors.New("resume completed work before editing")
	}
	text := c.Text
	switch c.Action {
	case "start":
		var id [16]byte
		rand.Read(id[:])
		*w = Work{ID: hex.EncodeToString(id[:]), Project: c.Project, Title: text, Status: "active", Tasks: []Task{}, Sessions: []Session{}}
	case "report":
	case "block":
		w.Status = "blocked"
	case "resume":
		w.Status = "active"
		text = "Resumed"
	case "complete":
		for _, t := range w.Tasks {
			if !t.Done {
				return Activity{}, errors.New("unfinished tasks")
			}
		}
		w.Status = "completed"
		text = "Completed"
	case "add":
		w.Tasks = append(w.Tasks, Task{ID: fmt.Sprint(len(w.Tasks) + 1), Title: text})
	case "done":
		text = ""
		for i, t := range w.Tasks {
			if t.ID == c.Task && !t.Done {
				w.Tasks[i].Done = true
				text = t.Title
				break
			}
		}
		if text == "" {
			return Activity{}, errors.New("unknown or completed task")
		}
	case "link":
		s := Session{Provider: c.Provider, ID: c.Session}
		for _, old := range w.Sessions {
			if old == s {
				return Activity{}, errors.New("already linked")
			}
		}
		w.Sessions = append(w.Sessions, s)
		text = c.Provider + " " + c.Session
	}
	w.Updated = time.Now().UTC().Format(time.RFC3339Nano)
	return Activity{Kind: c.Action, Text: text, At: w.Updated}, nil
}
