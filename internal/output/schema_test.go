package output

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestLocalReferencesPreserveNumbersAndLimits(t *testing.T) {
	s, err := Compile([]byte(`{"$defs":{"id":{"const":9007199254740993}},"type":"object","required":["number"],"properties":{"number":{"$ref":"#/$defs/id"}},"additionalProperties":false}`))
	if err != nil {
		t.Fatal(err)
	}
	valid := []byte(`{"number":9007199254740993}`)
	if err = Validate(s, valid); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{[]byte(`{"number":9007199254740992}`), []byte(`{"number":9007199254740993,"extra":"x"}`), []byte("null"), []byte("{} {}"), append(bytes.Repeat([]byte(" "), 65536), valid...)} {
		if err = Validate(s, data); err == nil {
			t.Fatalf("accepted %.80s", data)
		}
	}
	if _, err = Compile(append(bytes.Repeat([]byte(" "), 32768), []byte("true")...)); err == nil {
		t.Fatal("oversize schema")
	}
}
func TestRejectExternalSchemaReferences(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "true")
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte("true"), 0600); err != nil {
		t.Fatal(err)
	}
	file := url.URL{Scheme: "file", Path: path}
	for _, ref := range []string{srv.URL + "/schema", file.String(), "other.json"} {
		if _, err := Compile(fmt.Appendf(nil, `{"type":"array","items":{"$ref":%q}}`, ref)); err == nil {
			t.Fatalf("resolved %s", ref)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("schema fetched an external resource")
	}
}
