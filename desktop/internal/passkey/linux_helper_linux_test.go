//go:build linux

package passkey

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRunPipedWithReaperNormal(t *testing.T) {
	var reaped atomic.Bool
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "cat; echo err-line >&2")
	res, err := runPipedWithReaper(cmd, []byte("hello-passkey"), 1024, 5*time.Second, func() {
		reaped.Store(true)
	})
	if err != nil {
		t.Fatalf("runPipedWithReaper normal failed: %v", err)
	}
	if res.exitCode != 0 || string(res.stdout) != "hello-passkey" || string(res.stderr) != "err-line\n" {
		t.Fatalf("unexpected piped result: %+v", res)
	}
	if !reaped.Load() {
		t.Fatal("expected onReaped callback to run on normal exit")
	}
}

func TestRunPipedWithReaperKillableTimeout(t *testing.T) {
	var reaped atomic.Bool
	start := time.Now()
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "sleep 10")
	_, err := runPipedWithReaper(cmd, nil, 1024, 60*time.Millisecond, func() {
		reaped.Store(true)
	})
	elapsed := time.Since(start)
	if !errors.Is(err, errPipedTimedOut) {
		t.Fatalf("expected errPipedTimedOut, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("killable timeout took too long: %v", elapsed)
	}
	if !reaped.Load() {
		t.Fatal("expected onReaped callback to run synchronously after killable timeout")
	}
}

func TestRunPipedWithReaperEPERMDetachedReaperHoldsGuard(t *testing.T) {
	var reaped atomic.Bool
	start := time.Now()
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "sleep 0.3")
	_, err := runPipedWithReaperKill(
		cmd,
		[]byte("policy-payload"),
		1024,
		50*time.Millisecond,
		func() { reaped.Store(true) },
		func(*os.Process) error { return syscall.EPERM },
	)
	elapsed := time.Since(start)
	if !errors.Is(err, errPipedTimedOut) {
		t.Fatalf("expected errPipedTimedOut on EPERM timeout, got %v", err)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("EPERM timeout deadlocked waiting for unkillable child: elapsed=%v", elapsed)
	}
	if reaped.Load() {
		t.Fatal("onReaped (install guard release) fired BEFORE unkillable child exited")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !reaped.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	if !reaped.Load() {
		t.Fatal("background reaper did not invoke onReaped after unkillable child exited")
	}
}
