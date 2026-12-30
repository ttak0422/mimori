package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLedgerCrashAndUnconfirmedPublication(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprint(crash), func(t *testing.T) {
			ctx := t.Context()
			l := Ledger{Root: filepath.Join(t.TempDir(), "state"), Key: "first"}
			q := intent{actor: "tester", action: "comment", version: headSHA, target: "https://github.com/a/b/pull/3", payload: "not-stored"}
			count := 0
			func() {
				defer func() {
					if recover() != nil && !crash {
						t.Error("unexpected crash")
					}
				}()
				_, err := l.apply(ctx, q, func() (string, error) {
					count++
					if crash {
						panic("process lost after POST")
					}
					return "", errors.New("unknown")
				})
				if err == nil {
					t.Fatal("unconfirmed result reported as successful")
				}
			}()
			for _, key := range []string{"first", "other", ""} {
				l.Key = key
				if _, err := l.apply(ctx, q, func() (string, error) { count++; return q.target, nil }); err == nil || count != 1 {
					t.Fatal(err, count)
				}
			}
			receipts, err := l.History(ctx, q.target)
			if err != nil || len(receipts) != 1 || strings.Contains(fmt.Sprint(receipts), "not-stored") {
				t.Fatal(receipts, err)
			}
			id := receipts[0].ID
			if _, err = l.Resolve(ctx, id, "https://elsewhere.invalid", "checked", false); err == nil {
				t.Fatal("unexpected host")
			}
			r, err := l.Resolve(ctx, id, q.target+"#comment", "verified comment", false)
			if err != nil || r.Status != "completed" {
				t.Fatal(r, err)
			}
			l.Key = "first"
			if link, err := l.apply(ctx, q, func() (string, error) { count++; return "", nil }); err != nil || link != r.External || count != 1 {
				t.Fatal(err, link, count)
			}
			q.payload = "other"
			if _, err = l.apply(ctx, q, func() (string, error) { count++; return "", nil }); err == nil || count != 1 {
				t.Fatal("changed intent accepted")
			}
		})
	}
}
func TestPublicationConcurrentReconciliation(t *testing.T) {
	l := Ledger{Root: filepath.Join(t.TempDir(), "state")}
	ctx := t.Context()
	q := intent{actor: "tester", action: "comment", version: headSHA, target: "https://github.com/a/b/pull/3", payload: "text"}
	_, err := l.apply(ctx, q, func() (string, error) {
		history, err := l.History(ctx, q.target)
		if err != nil || len(history) != 1 {
			t.Fatal(history, err)
		}
		if _, err = l.Resolve(ctx, history[0].ID, "", "not observed", true); err == nil {
			t.Error("reconciled during active write")
		}
		return "", errors.New("unknown")
	})
	if err == nil {
		t.Fatal("unconfirmed write")
	}
	history, _ := l.History(ctx, "")
	if _, err = l.Resolve(ctx, history[0].ID, "", "not observed", true); err != nil {
		t.Fatal(err)
	}
	l.Key = "new-after-reconciliation"
	if _, err = l.apply(ctx, q, func() (string, error) { return q.target, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestPullActionsAndGuide(t *testing.T) {
	const root = "https://github.com/o/r"
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	upper := strings.Repeat("c", 40)
	t.Setenv("TEST_HEAD", head)
	t.Setenv("TEST_BASE", base)
	t.Setenv("TEST_UPPER", upper)
	t.Setenv("GH_HOST", "github.com")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	write := filepath.Join(tmp, "writes")
	t.Setenv("TEST_WRITE", write)
	t.Setenv("TEST_QUEUED", filepath.Join(tmp, "queued"))
	fakeCLI(t, "gh", `
 case "$1/$2" in
 pr/view)
   if [ "$3" = "https://github.com/o/r/pull/3" ]; then
     printf '{"url":"%s","headRefName":"upper","headRefOid":"%s","baseRefName":"topic","baseRefOid":"%s","state":"OPEN"}' "$3" "$TEST_UPPER" "$TEST_HEAD"
   else
     printf '{"url":"%s","headRefName":"topic","headRefOid":"%s","baseRefName":"main","baseRefOid":"%s","state":"OPEN"}' "$3" "$TEST_HEAD" "$TEST_BASE"
   fi;;
 pr/diff)
   printf '%s\n' 'diff --git a/demo_test.go b/demo_test.go' '--- a/demo_test.go' '+++ b/demo_test.go' '@@ -1 +1 @@ test' '-old' '+new';;
 pr/merge)
   test "$4" = --auto && test "$5" = --match-head-commit && test "$6" = "$TEST_HEAD" && test "$7" = --squash || exit 1
   touch "$TEST_QUEUED";;
 api/--hostname)
   case "$4" in
    user) echo '{"login":"dev"}';;
    graphql)
      queued=false
      if [ -f "$TEST_QUEUED" ];then queued=true;fi
      printf '{"data":{"viewer":{"login":"dev"},"repository":{"pullRequest":{"url":"https://github.com/o/r/pull/2","headRefOid":"%s","baseRefOid":"%s","state":"OPEN","isInMergeQueue":%s,"commits":{"nodes":[{"commit":{"oid":"%s"}}]}}}}}' "$TEST_HEAD" "$TEST_BASE" "$queued" "$TEST_HEAD";;
    repos/o/r/actions/jobs/3) printf '{"id":3,"run_id":2,"head_sha":"%s","conclusion":"failure"}' "$TEST_HEAD";;
    --method)
      printf '%s %s ' "$5" "$6" >> "$TEST_WRITE"
      cat >> "$TEST_WRITE"; echo >> "$TEST_WRITE"
      case "$6" in
       repos/o/r/pulls/2/update-branch) echo '{"message":"accepted"}';;
       repos/o/r/pulls/2/merge) printf '{"merged":true,"sha":"%s"}' "$TEST_UPPER";;
       repos/o/r/pulls/2) printf '{"html_url":"https://github.com/o/r/pull/2","head":{"sha":"%s"}}' "$TEST_HEAD";;
       repos/o/r/actions/jobs/3/rerun) echo '{}';;
       *) exit 1;;
      esac;;
    *) exit 1;;
   esac;;
 run/view) printf 'TOKEN=pass\nfailed\n';;
 *) exit 1;;
 esac`)
	ctx := t.Context()
	l := Ledger{Root: filepath.Join(tmp, "state")}
	stack, err := Stack(ctx, []string{root + "/pull/2", root + "/pull/3"})
	if err != nil {
		t.Fatal(err)
	}
	p := stack[0]
	if _, err = Stack(ctx, []string{stack[1].Target, p.Target}); err == nil {
		t.Fatal("reverse order")
	}
	g, err := PullGuide(ctx, p.Target, head)
	if err != nil || !strings.Contains(g.Summary, "demo_test.go") || len(g.Sections) != 2 {
		t.Fatal(g, err)
	}
	if list, _ := filepath.Glob(filepath.Join(tmp, "mimori-guide-*")); len(list) != 0 {
		t.Fatal("guide retained")
	}
	for _, q := range []Publication{
		{Plan: p, Action: "edit", Title: "New title"},
		{Plan: p, Action: "update-branch", Stack: stack},
		{Plan: p, Action: "merge", Stack: stack, Method: "merge"},
		{Plan: p, Action: "queue", Method: "squash"},
	} {
		if v, err := l.Publish(ctx, q); err != nil || v != p.Target {
			t.Fatal(q.Action, v, err)
		}
	}
	if _, err = l.Publish(ctx, Publication{Plan: stack[1], Action: "merge", Stack: stack, Method: "merge"}); err == nil {
		t.Fatal("upper layer merged")
	}
	job := root + "/actions/runs/2/job/3"
	if v, err := FailedLog(ctx, p.Target, p.Version, job); err != nil || strings.Contains(v, "pass") || !strings.Contains(v, "failed") {
		t.Fatal(v, err)
	}
	if _, err = FailedLog(ctx, p.Target, p.Version, strings.Replace(job, "runs/2", "runs/4", 1)); err == nil {
		t.Fatal("wrong run")
	}
	for n := range 4 {
		l.Key = fmt.Sprint(n)
		_, err := l.Publish(ctx, Publication{Plan: p, Action: "rerun", Job: job, Reason: "network outage"})
		if (err != nil) != (n == 3) {
			t.Fatal(n, err)
		}
	}
	receipts, err := l.History(ctx, p.Target)
	if err != nil || receipts[0].Attempt != 3 || receipts[0].Reason != "network outage" {
		t.Fatal(receipts, err)
	}
	b, _ := os.ReadFile(write)
	if !strings.Contains(string(b), `"expected_head_sha":"`+head) || !strings.Contains(string(b), `"sha":"`+head) || strings.Count(string(b), "/rerun") != 3 {
		t.Fatal(string(b))
	}
	t.Setenv("TEST_HEAD", upper)
	if _, err = l.Publish(ctx, Publication{Plan: p, Action: "rerun", Job: job, Reason: "again"}); err == nil {
		t.Fatal("advanced head")
	}
}
func TestLogRedactionAndSize(t *testing.T) {
	s := boundedLog([]byte("-----BEGIN OPENSSH PRIVATE KEY-----\n" + strings.Repeat("x", 150000) + "\n-----END OPENSSH PRIVATE KEY-----\n\x1b[31mSECRET_KEY=hidden\nTOKEN=hidden\nAuthorization: Bearer hidden\nhttps://hidden@server/\nghp_hiddenhidden\n::add-mask::hidden\nhttps://host/foo?key=hidden\nfailed\n"))
	if strings.Contains(s, "hidden") || strings.Contains(s, "\x1b") || !strings.Contains(s, "failed") || len(s) > 300 {
		t.Fatal("unsafe log output", len(s))
	}
	if v := boundedLog([]byte(strings.Repeat("失敗", 90000) + "\nend")); len(v) > 132000 || !strings.HasSuffix(v, "end") || !strings.HasPrefix(v, "[Earlier output omitted]") {
		t.Error(len(v))
	}
}
func TestFailedLogStream(t *testing.T) {
	var w logTail
	write := func(s string) {
		t.Helper()
		if n, e := w.Write([]byte(s)); e != nil || n != len(s) {
			t.Fatal(n, e)
		}
	}
	write("-----BEGIN OPEN")
	write("SSH PRIVATE KEY-----\n")
	for range 1024 {
		write(strings.Repeat("HIDE", 4096) + "\n")
	}
	write("-----END OPENSSH PRIV")
	write("ATE KEY-----\n")
	for range 20 {
		write(strings.Repeat("失敗", 4096) + "\n")
	}
	write("TOKEN=HIDE\nAuthorization: Bear")
	write("er HIDE\n" + strings.Repeat("too long HIDE", 20000) + "\n最終行")
	result := w.result()
	if !strings.HasPrefix(result, "[Earlier output omitted]") || !strings.HasSuffix(result, "最終行") || strings.Contains(result, "HIDE") || len(result) > 132000 {
		t.Fatal(len(result))
	}
}
