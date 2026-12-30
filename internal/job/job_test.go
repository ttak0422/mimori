package job

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestGroupFixture(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-1] != "mimori-job-fixture" {
		t.Skip("subprocess only")
	}
	if os.Args[len(os.Args)-2] == "help" {
		os.WriteFile("helper.pid", []byte(strconv.Itoa(os.Getpid())), 0600)
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "-test.run=TestGroupFixture", "help", "mimori-job-fixture")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		fmt.Println(err)
	}
	os.Exit(0)
}

func TestCancellationDoesNotTerminateUnrelatedProcesses(t *testing.T) {
	if identities() == nil {
		t.Skip("process inventory unavailable in sandbox")
	}
	root := t.TempDir()
	exe, _ := os.Executable()
	unrelated := exec.Command(exe, "-test.run=TestGroupFixture", "help", "mimori-job-fixture")
	unrelated.Dir = t.TempDir()
	if e := unrelated.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { unrelated.Process.Kill(); unrelated.Wait() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan Result, 1)
	go func() {
		r, _ := Run(ctx, root, []string{exe, "-test.run=TestGroupFixture", "root", "mimori-job-fixture"}, nil)
		done <- r
	}()
	var pid int
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		if b, err := os.ReadFile(filepath.Join(root, "helper.pid")); err == nil {
			pid, _ = strconv.Atoi(string(b))
			if pid > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid < 2 {
		t.Fatal("separate-group helper not started")
	}
	cancel()
	res := <-done
	if !res.Stopped || res.Unconfirmed || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		t.Fatal("helper remains or stop not confirmed", res)
	}
	if unrelated.Process.Signal(syscall.Signal(0)) != nil {
		t.Fatal("unrelated process killed")
	}
}
