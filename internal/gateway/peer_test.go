package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/journal"
)

func TestPeerRequiresPinnedIdentityBeforeSendingCredential(t *testing.T) {
	h := setup(t, "plan")
	ctx := t.Context()
	from := journal.ID()
	path := filepath.Join(h.Root, "other")
	grant, err := access.Issue(ctx, h.Root, access.Request{Name: "linked", Scope: "plan", Provider: "codex", Project: "visible", Kind: "machine", Peer: from, Expires: time.Now().Add(time.Hour).UnixMilli()}, path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := access.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range []welcome{{wireVersion, from, journal.ID()}, {wireVersion + 1, grant.Environment, journal.ID()}, {wireVersion, journal.ID(), journal.ID()}} {
		var in, out bytes.Buffer
		_ = json.NewEncoder(&in).Encode(peer)
		if _, err = exchangeStream(&in, &out, c, from, Request{Operation: "info"}); !errors.Is(err, ErrWrongPeer) || out.Len() != 0 {
			t.Fatal("credential sent to wrong peer")
		}
	}
	roundtrip := func(q Request) (Reply, error) {
		req, w := io.Pipe()
		r, res := io.Pipe()
		defer w.Close()
		defer r.Close()
		finished := make(chan error, 1)
		go func() { defer res.Close(); defer req.Close(); finished <- h.ServePeer(ctx, req, res) }()
		v, err := exchangeStream(r, w, c, from, q)
		if failure := <-finished; failure != nil {
			t.Fatal(failure)
		}
		return v, err
	}
	v, err := roundtrip(Request{Operation: "info"})
	if err != nil || v.Info == nil || v.Info.Device.ID != grant.Environment || len(v.Info.Repositories) != 1 {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), c.Secret) || strings.Contains(string(b), h.Root) {
		t.Fatal("credential or directory leak")
	}
	if _, err = roundtrip(Request{Operation: "remote"}); !errors.Is(err, ErrUnsupported) {
		t.Fatal("nested delegation allowed")
	}
	if v, err = roundtrip(Request{Operation: "withdraw", Key: "stopped"}); err != nil || v.Status != "cancelled" {
		t.Fatal(err, v)
	}
	if _, err = roundtrip(Request{Operation: "launch", Key: "stopped", Repository: h.r.Location.Repository, Head: h.r.Location.Head, Prompt: "late"}); !errors.Is(err, access.ErrDenied) {
		t.Fatal("late launch not withdrawn", err)
	}
	for _, s := range []string{"-oControlPath=/tmp/x", "client;date", "client user", "target:port", "a@b@host", "a\ncmd"} {
		if (Endpoint{Host: s}).Valid() {
			t.Error("unexpected SSH argument", s)
		}
	}
}
