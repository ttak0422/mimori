package runtime

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Same IDs on disk, including /btw relations. An envelope keeps an older
// daemon (which expects a JSON array) from dropping newly managed fields.
type threadIndex struct {
	Version  int
	Revision int64
	Threads  []storedThread
	RetryAt  map[string]int64 `json:",omitempty"`
}
type Activity struct {
	At         int64
	Kind, Text string
}
type RunRecord struct {
	// Only a confirmed provider answer gets renderable message metadata.
	MessageRole, ContentType string `json:",omitempty"`
	Final                    bool   `json:",omitempty"`

	Superseded                                                                          bool   `json:",omitempty"`
	ActivitiesPartial                                                                   bool   `json:",omitempty"`
	Family, ExpectedHead, Cause                                                         string `json:",omitempty"`
	Head                                                                                string `json:",omitempty"`
	Before, After, FileError                                                            string `json:",omitempty"`
	ID, Connection, Attempt, Phase, Origin, Model, ActualModel, Task, Driver, MessageID string `json:",omitempty"`
	Request, Fingerprint                                                                string `json:",omitempty"`
	Started, Ended, Tokens                                                              int64  `json:",omitempty"`
	Status                                                                              turn.Status
	Input, Answer, Failure                                                              string     `json:",omitempty"`
	Activities                                                                          []Activity `json:",omitempty"`
	Saved                                                                               bool       `json:",omitempty"`
	Partial                                                                             bool       `json:",omitempty"`
}
type Receipt struct {
	Key, Fingerprint, Run, Route, Item string
	State                              string `json:",omitempty"`
}

func digest(v any) string { return fmt.Sprintf("%x", sha256.Sum256(raw(v))) }

func readIndex(path string, preserveLegacy bool) (threadIndex, []byte, error) {
	var idx threadIndex
	f, err := state.OpenPrivateFile(path, -1)
	if err != nil {
		return idx, nil, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	first, err := d.Token()
	if err != nil {
		return idx, nil, err
	}
	legacy := first == json.Delim('[')
	switch first {
	case json.Delim('['):
		err = idx.readRows(d)
	case json.Delim('{'):
		d.DisallowUnknownFields()
		seen := map[string]bool{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return idx, nil, err
			}
			name, ok := k.(string)
			if !ok || seen[name] {
				return idx, nil, errors.New("invalid or repeated thread index field")
			}
			seen[name] = true
			switch name {
			case "Version":
				err = d.Decode(&idx.Version)
			case "Revision":
				err = d.Decode(&idx.Revision)
			case "RetryAt":
				err = d.Decode(&idx.RetryAt)
			case "Threads":
				var delim json.Token
				delim, err = d.Token()
				if err == nil && delim != json.Delim('[') {
					return idx, nil, errors.New("expected an array of threads")
				}
				if err == nil {
					err = idx.readRows(d)
				}
			default:
				return idx, nil, errors.New("unknown thread index field")
			}
			if err != nil {
				return idx, nil, err
			}
		}
		_, err = d.Token()
		if idx.Version != ProtocolVersion || idx.Revision < 0 || idx.Threads == nil {
			return idx, nil, errors.New("unsupported or incomplete thread index")
		}
	default:
		return idx, nil, errors.New("expected a thread index")
	}
	if err != nil {
		return idx, nil, err
	}
	if _, err = d.Token(); err != io.EOF {
		return idx, nil, errors.New("unexpected data after thread index")
	}
	if !legacy || !preserveLegacy {
		return idx, nil, nil
	}
	// The first migration keeps an exact copy including any old formatting.
	// Use the same open inode, even if a writer concurrently replaces it.
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return idx, nil, err
	}
	data, err := io.ReadAll(f)
	return idx, data, err
}

func (idx *threadIndex) readRows(d *json.Decoder) error {
	idx.Threads = []storedThread{}
	for d.More() {
		var row storedThread
		if err := d.Decode(&row); err != nil {
			return err
		}
		idx.Threads = append(idx.Threads, row)
	}
	_, err := d.Token()
	return err
}

// writeIndex streams one thread at a time into the atomic replacement file.
// An active turn should not require an extra in-memory copy of every dormant
// transcript for each checkpoint. Values are always encoded as JSON.
func (m *manager) writeIndex(w io.Writer) error {
	buf := bufio.NewWriterSize(w, 128<<10)
	if _, err := fmt.Fprintf(buf, `{"Version":%d,"Revision":%d,"Threads":[`, ProtocolVersion, m.revision+1); err != nil {
		return err
	}
	enc := json.NewEncoder(buf)
	first := true
	for _, s := range m.threads {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		if err := m.writeThread(buf, enc, s); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	if len(m.retryAt) > 0 {
		buf.WriteString(`,"RetryAt":`)
		if err := enc.Encode(m.retryAt); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return buf.Flush()
}

// A checkpoint saves every thread. Reuse JSON only for the unchanged text
// loaded from disk. Metadata, expiry decisions and filtered runs always come
// from the current snapshot. Limit extra storage to 128 full transcripts
// per daemon, even when thousands of conversations have been archived.
func (m *manager) writeThread(w *bufio.Writer, enc *json.Encoder, s *session) error {
	const budget = 128 * (128 << 10)
	row := s.persistent()
	t := &s.recorded
	if t.quoted == nil && t.restored != "" && m.quotedBytes+len(t.restored) <= budget {
		quoted, err := json.Marshal(t.restored)
		if err != nil {
			return err
		}
		if m.quotedBytes+len(quoted) <= budget {
			t.quoted = quoted
			m.quotedBytes += len(quoted)
		} else {
			// Escaping exhausted the remaining capacity. Skip future
			// attempts to encode the same string twice per checkpoint.
			m.quotedBytes = budget
		}
	}
	if t.quoted == nil {
		return enc.Encode(row)
	}
	row.Transcript = ""
	meta, err := json.Marshal(row)
	if err != nil {
		return err
	}
	// Both fragments come from encoding/json. Append the omitted field
	// before the closing brace of the nonempty storedThread object.
	w.Write(meta[:len(meta)-1])
	w.WriteString(`,"Transcript":`)
	w.Write(t.quoted)
	return w.WriteByte('}')
}

func backupLegacy(path string, data []byte) error {
	// Write to a new inode before linking. Never replace a previous backup
	// with an advanced index if a migration is retried after a crash.
	backup := filepath.Join(filepath.Dir(path), "threads.v1.json")
	if file, err := state.OpenPrivateFile(backup, int64(len(data))); err == nil {
		defer file.Close()
		prior, err := io.ReadAll(io.LimitReader(file, int64(len(data))+1))
		if err != nil {
			return err
		}
		if !bytes.Equal(prior, data) {
			return errors.New("legacy backup already exists with different content")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".index-v1-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Link(tmp.Name(), backup)
}

func (s *session) persistent() storedThread {
	row := s.Summary
	row.Activity = ""
	st := storedThread{CodexOutput: s.Native != "" && s.codexOutput, RetiredTasks: s.retiredTasks, Titles: s.titles, Objective: s.goal.clone(), Jobs: s.backgroundRows(true), Manual: s.manual, Summary: row, CwdID: s.cwdID, Transcript: s.recorded.String(), Receipts: s.receipts, Outbox: s.outbox}
	st.NoHistoryImport = s.noHistoryImport
	for _, ev := range s.runs {
		if !ev.Saved {
			ev.Input, ev.Answer, ev.Failure, ev.Activities = "", "", "", nil
		}
		st.Runs = append(st.Runs, ev)
	}
	for _, item := range s.queue {
		if item.Expires > time.Now().UnixMilli() && item.ID != s.promoting {
			st.SavedQueue = append(st.SavedQueue, item)
		} else if item.ID != s.promoting {
			st.Volatile++
		}
	}
	for i := range s.outputs {
		st.Outputs = append(st.Outputs, *s.outputs[i].saved())
	}
	if s.output != nil {
		st.Output = s.output.saved()
	}
	return st
}

func (s *session) record(run string) *RunRecord {
	for i := len(s.runs) - 1; i >= 0; i-- {
		if s.runs[i].ID == run {
			return &s.runs[i]
		}
	}
	return nil
}
func (s *session) current() *RunRecord {
	if s.Run != "" {
		return s.record(s.Run)
	}
	return s.record(s.Result)
}

func (s *session) beginRecord(q Request, k turn.Key, origin string) {
	entry := RunRecord{ExpectedHead: q.ExpectedHead, Cause: q.Cause, ID: k.Turn, Connection: k.Connection, Attempt: uid(), Task: s.TaskID, Origin: origin, Started: s.Started,
		Phase: "accepted", Status: turn.Running, Model: s.Model, Driver: q.Provider, MessageID: uid(), Saved: q.History, Input: cmp.Or(q.userText, q.Prompt)}
	entry.Family = k.Turn
	if origin == "delegation-result" {
		entry.Family = s.family.Turn
	}
	if q.Token != "" {
		entry.Request, entry.Fingerprint = digest(q.Token), q.fingerprint
		s.receipts = append(s.receipts, Receipt{Key: entry.Request, Fingerprint: q.fingerprint, Run: k.Turn, Route: "send"})
	}
	s.runs = append(s.runs, entry)
}

func (r *run) endRecord(err error) {
	s := r.s
	rec := s.record(r.key.Turn)
	if rec == nil {
		return
	}
	rec.Ended = time.Now().UnixMilli()
	rec.Phase = "finished"
	rec.Status = s.Status
	rec.Tokens = r.tokens
	rec.ActualModel = s.ActualModel
	if err != nil {
		rec.Failure, _, _ = page(err.Error(), 0, 2048)
	}
	if s.Status == turn.Completed {
		rec.Answer, _, rec.Partial = page(r.report, 0, 128<<10)
	}
	// Retain metadata and request IDs. Bound bodies separately from the
	// live, flat transcript. Never reconstruct answers from transcript labels.
	budget := 512 << 10
	for i := len(s.runs) - 1; i >= 0; i-- {
		e := &s.runs[i]
		budget -= len(e.Input) + len(e.Answer) + len(e.Failure) + len(e.Activities)*512
		if budget < 0 {
			e.Input, e.Answer, e.Failure, e.Activities, e.Partial = "", "", "", nil, true
		}
	}
}

func page(text string, offset, limit int) (string, int, bool) {
	if offset < 0 || offset > len(text) {
		return "", len(text), false
	}
	if limit <= 0 || limit > 128<<10 {
		limit = 128 << 10
	}
	for offset < len(text) && !utf8.RuneStart(text[offset]) {
		offset++
	}
	end := min(len(text), offset+max(limit, 4))
	for end > offset && end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[offset:end], end, end < len(text)
}
func snapshotRecords(entries []RunRecord) []RunRecord {
	out := slices.Clone(entries)
	for i := range out {
		rec := &out[i]
		rec.Activities = slices.Clone(rec.Activities)
		rec.Final = rec.Status == turn.Completed && rec.Ended > 0 && rec.MessageID != "" && rec.Answer != "" && !rec.Partial
		if rec.Final {
			rec.MessageRole, rec.ContentType = "assistant", "text/markdown"
		} else {
			rec.MessageRole, rec.ContentType = "", ""
		}
	}
	return out
}

func (r *run) addActivityLocked(text string) {
	if r.s.active != r {
		return
	}
	r.s.Activity = text
	rec := r.s.record(r.key.Turn)
	if rec == nil {
		return
	}
	brief, _, _ := page(strings.ToValidUTF8(text, "�"), 0, 512)
	if n := len(rec.Activities); n > 0 && rec.Activities[n-1].Text == brief {
		return
	}
	rec.note(Activity{At: time.Now().UnixMilli(), Kind: "provider", Text: brief})
}
func (rec *RunRecord) note(v Activity) {
	if len(rec.Activities) >= 64 {
		rec.Activities = slices.Clone(rec.Activities[1:])
		rec.ActivitiesPartial = true
	}
	rec.Activities = append(rec.Activities, v)
}
