package integration

import (
	"strings"
	"testing"
)

func TestMonitorRejectsInconsistentHeadAndPartialObservations(t *testing.T) {
	url := "https://github.com/u/r/pull/3"
	b := `{"data":{"viewer":{"login":"alice"},"repository":{"pullRequest":{"url":"` + url + `","headRefOid":"` + headSHA + `","state":"OPEN","comments":{"totalCount":1,"nodes":[{"id":"1","updatedAt":"now","body":"INJECT"}]},"commits":{"nodes":[{"commit":{"oid":"` + headSHA + `","statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[{"id":"one","conclusion":"SUCCESS","isRequired":true},{"id":"two","state":"ERROR"},{"id":"three","conclusion":"ACTION_REQUIRED"}]}}}}]}}}}}`
	s, err := parseSnapshot(url, []byte(b))
	if err != nil || !s.RequiredPassed || !s.Waiting || !s.Failed || s.Passed != 1 || s.Total != 3 || s.Actor != "alice" || strings.Contains(s.Comments, "INJECT") {
		t.Fatal(s, err)
	}
	for _, bad := range []string{strings.Replace(b, "false", "true", 1), strings.Replace(b, headSHA, strings.Repeat("c", 40), 1), strings.Replace(b, "alice", "", 1), strings.Replace(b, "/pull/3", "/pull/9", 1), strings.Replace(b, `"data"`, `"errors":[{}],"data"`, 1)} {
		if _, err = parseSnapshot(url, []byte(bad)); err == nil {
			t.Error("incomplete response accepted")
		}
	}
}
