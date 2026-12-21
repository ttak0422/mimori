package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ttak0422/mimori/v2/internal/turn"
)

// Both transports use a local shell child. Never invoke installed harnesses.
func cancellationRun(t *testing.T, provider, script string) (*run, func(string) (turn.Status, error)) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	m, err := load(dir, provider)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r := &run{manager: m, ctx: ctx, cancel: cancel, s: &session{Summary: Summary{Cwd: dir}}}
	child := filepath.Join(dir, provider)
	if err := os.WriteFile(child, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	if provider == "codex" {
		return r, r.codex
	}
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("MIMORI_BEDROCK_MODEL", "fixture")
	oldNode, oldBridge := node, bridge
	t.Cleanup(func() { node, bridge = oldNode, oldBridge })
	node, bridge = "/bin/sh", child
	return r, r.claude
}

func TestCancelledBeforeDispatch(t *testing.T) {
	for _, provider := range []string{"codex", "bedrock"} {
		t.Run(provider, func(t *testing.T) {
			r, runProvider := cancellationRun(t, provider, `: > started
IFS= read -r line || exit 1
printf '%s' "$line" > received
echo '{"kind":"end","status":"interrupted"}'
`)
			r.cancel()
			if status, err := runProvider("fixture prompt"); status != turn.Interrupted || err != nil {
				t.Fatalf("expected interrupted, got %s, %v", status, err)
			}
			for _, name := range []string{"started", "received"} {
				if _, err := os.Stat(filepath.Join(r.s.Cwd, name)); !os.IsNotExist(err) {
					t.Errorf("cancelled before dispatch but child wrote %s", name)
				}
			}
		})
	}
}

func waitForChild(t *testing.T, r *run, name string) {
	t.Helper()
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		if st, err := os.Stat(filepath.Join(r.s.Cwd, name)); err == nil && st.Size() > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("child never wrote %s", name)
}

func TestStopDuringBlockedWrite(t *testing.T) {
	for _, bin := range []string{"dd", "sleep"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatal(err)
		}
	}
	oldGrace := interruptGrace
	t.Cleanup(func() { interruptGrace = oldGrace })
	interruptGrace = 100 * time.Millisecond
	for _, provider := range []string{"codex", "bedrock"} {
		t.Run(provider, func(t *testing.T) {
			// Read one byte to prove the prompt write has started, then stall.
			script := `dd of=received bs=1 count=1 2>/dev/null || exit 1
exec sleep 5
`
			if provider == "codex" {
				script = `while IFS= read -r line; do
 ticket=${line%%,*}
 case "$line" in
 *'"id":"init"'*) echo '{"id":"init","result":{}}';;
 *'"method":"thread/start"'*) echo "$ticket"',"result":{"thread":{"id":"native"}}}'; break;;
 esac
done
` + script
			}
			r, runProvider := cancellationRun(t, provider, script)
			done := make(chan turn.Status, 1)
			go func() {
				// HTML escaping expands a valid 64 KiB prompt beyond pipe capacity.
				status, _ := runProvider(strings.Repeat("<", 65536))
				done <- status
			}()
			waitForChild(t, r, "received")
			r.cancel()
			select {
			case status := <-done:
				if status != turn.Disconnected {
					t.Fatalf("partial delivery should be disconnected, got %s", status)
				}
			case <-time.After(2 * time.Second):
				t.Error("stop did not break the blocked write")
				<-done
			}
		})
	}
}

func TestGracefulClaudeInterrupt(t *testing.T) {
	r, runProvider := cancellationRun(t, "bedrock", `IFS= read -r line || exit 1
printf '%s' "$line" > received
IFS= read -r line || exit 1
[ "$line" = '{"stop":true}' ] || exit 1
echo '{"kind":"end","status":"interrupted"}'
`)
	done := make(chan turn.Status, 1)
	go func() {
		status, _ := runProvider("fixture prompt")
		done <- status
	}()
	waitForChild(t, r, "received")
	r.cancel()
	if status := <-done; status != turn.Interrupted {
		t.Fatalf("lost the interrupt acknowledgement: %s", status)
	}
}
