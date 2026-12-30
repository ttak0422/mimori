package runtime

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSecretIsOneShotAndSeparate(t *testing.T) {
	m := claudeFixture(t)
	run := issue(t, m, "launch", "", Request{Cwd: t.TempDir(), Prompt: "stay running", History: true})
	awaitReview(t, m, run.ID, func(s Summary, _ Response) bool { return s.CanSteer })
	m.Lock()
	r := m.threads[run.ID].active
	m.Unlock()
	if _, err := r.requestSecret("expire", time.Millisecond); err == nil {
		t.Fatal("secret did not expire")
	}
	begin := func() (Request, <-chan fields) {
		result := make(chan fields, 1)
		go func() { item, _ := r.requestSecret("credential for test", time.Second*3); result <- item }()
		got := issue(t, m, "wait", run.ID, Request{Run: run.RunID, Options: Options{Timeout: 1500}})
		if len(got.Pending) != 1 || !got.Pending[0].Secret || len(got.Pending[0].Questions) != 0 {
			t.Fatal(got)
		}
		return Request{Run: run.RunID, Decision: got.Pending[0].ID}, result
	}
	q, res := begin()
	if control(m, "answer", run.ID, q).Error == "" || control(m, "allow", run.ID, q).Error == "" {
		t.Fatal("answered a secret as an ordinary request")
	}
	issue(t, m, "deny", run.ID, q)
	if <-res != nil {
		t.Fatal("declined request issued a path")
	}
	q, res = begin()
	secret := []byte("TEST-input-unavailable-in-output")
	q.Upload = base64.StdEncoding.EncodeToString(secret)
	result := issue(t, m, "secret", run.ID, q)
	if bytes.Contains(raw(result), secret) || strings.Contains(string(raw(result)), q.Upload) {
		t.Fatal("reflected value")
	}
	if control(m, "secret", run.ID, q).Error == "" {
		t.Fatal("same decision accepted twice")
	}
	path := (<-res)["path"].(string)
	if s, e := os.Lstat(path); e != nil || s.Mode()&os.ModeNamedPipe == 0 || s.Mode().Perm()&0077 != 0 {
		t.Fatal("not private", e)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, secret) {
		t.Fatal("secret not delivered", err)
	}
	if _, e := os.Lstat(path); !os.IsNotExist(e) {
		t.Fatal("secret path retained")
	}
	q, res = begin()
	q.Upload = base64.StdEncoding.EncodeToString(secret)
	issue(t, m, "secret", run.ID, q)
	cancelled := (<-res)["path"].(string)
	issue(t, m, "stop", run.ID, Request{Run: run.RunID})
	issue(t, m, "wait", run.ID, Request{Run: run.RunID})
	m.turns.Wait()
	if _, e := os.Lstat(cancelled); !os.IsNotExist(e) {
		t.Fatal("unread secret survived stop")
	}
	if b, _ := os.ReadFile(m.file); bytes.Contains(b, secret) || bytes.Contains(b, []byte(q.Upload)) || bytes.Contains(b, []byte(path)) {
		t.Fatal("saved secret content or delivery path")
	}
}
