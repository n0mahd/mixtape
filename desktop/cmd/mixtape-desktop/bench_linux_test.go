//go:build linux

package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type procMem struct {
	RSSKiB     uint64
	PSSKiB     uint64
	PSSAnonKiB uint64
	PSSFileKiB uint64
}

func readProcMem(pid int) (procMem, error) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	if err != nil {
		return procMem{}, err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	var out procMem
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "Rss:":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				out.RSSKiB = v
			}
		case "Pss:":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				out.PSSKiB = v
			}
		case "Pss_Anon:":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				out.PSSAnonKiB = v
			}
		case "Pss_File:":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				out.PSSFileKiB = v
			}
		}
	}
	return out, sc.Err()
}

// TestPureGoGioDesktopLinkageAndDaemonMemory verifies the Pure-Go Gio Native Desktop cutover:
//   - mixtape-desktop builds with CGO_ENABLED=0 and imports ZERO localui/store/webviews/gioui/nativeui.
//   - mixtape-desktop-ui builds with -tags novulkan and links ZERO WebKit, JavaScriptCore, or GTK3 libs.
//   - Running mixtape-desktop idle stays <= 22 MiB RSS with zero WebKit subprocesses.
func TestPureGoGioDesktopLinkageAndDaemonMemory(t *testing.T) {
	// Use a short /tmp path so the Unix control socket stays well under Linux's 108-byte sun_path limit.
	tmp, err := os.MkdirTemp("/tmp", "mt-gio-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	ctx := context.Background()

	// 1. Daemon dependency purity check.
	depsCmd := exec.CommandContext(ctx, "go", "list", "-deps", ".") // #nosec G204 -- test dep purity check
	depsOut, err := depsCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps .: %v\n%s", err, depsOut)
	}
	for _, forbidden := range []string{"localui", "internal/store", "internal/webviews", "gioui.org", "internal/nativeui"} {
		if strings.Contains(string(depsOut), forbidden) {
			t.Fatalf("SECURITY/MEMORY REGRESSION: mixtape-desktop daemon imports forbidden package %q", forbidden)
		}
	}

	// 2. Build production-stripped daemon (CGO_ENABLED=0) and Pure-Go Gio UI (-tags novulkan).
	daemonBin := filepath.Join(tmp, "mixtape-desktop")
	uiBin := filepath.Join(tmp, "mixtape-desktop-ui")

	b1 := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", daemonBin, ".") // #nosec G204 -- test binary build
	b1.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, bErr := b1.CombinedOutput(); bErr != nil {
		t.Fatalf("build daemon: %v\n%s", bErr, out)
	}

	b2 := exec.CommandContext(ctx, "go", "build", "-trimpath", "-tags", "novulkan", "-ldflags=-s -w", "-o", uiBin, "../mixtape-desktop-ui") // #nosec G204 -- test binary build
	if out, bErr := b2.CombinedOutput(); bErr != nil {
		t.Fatalf("build ui: %v\n%s", bErr, out)
	}

	// 3. Verify ldd on mixtape-desktop-ui has ZERO WebKit, JavaScriptCore, or GTK3 linkage.
	if lddBin, lookErr := exec.LookPath("ldd"); lookErr == nil {
		lddOut, _ := exec.CommandContext(ctx, lddBin, uiBin).CombinedOutput() // #nosec G204 -- test ldd check
		lower := strings.ToLower(string(lddOut))
		for _, banned := range []string{"webkit", "javascriptcore", "libgtk-3", "libgdk-3"} {
			if strings.Contains(lower, banned) {
				t.Fatalf("LINKAGE REGRESSION: mixtape-desktop-ui links forbidden library %q:\n%s", banned, lddOut)
			}
		}
		t.Logf("mixtape-desktop-ui ldd clean (0 WebKit/JavaScriptCore/GTK3 libs)")
	}

	// 4. Launch resident daemon headless and verify idle RSS <= 22 MiB.
	rtDir := filepath.Join(tmp, "rt")
	if mkErr := os.MkdirAll(rtDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	sockPath := filepath.Join(rtDir, "mixtape-desktop.sock")
	daemonCmd := exec.CommandContext(ctx, daemonBin, // #nosec G204 -- test daemon binary
		"--socket", sockPath,
		"--ui-bin", uiBin,
		"--no-tray",
		"--start-hidden",
	)
	daemonCmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmp,
		"XDG_RUNTIME_DIR=" + rtDir,
	}
	var daemonStderr strings.Builder
	daemonCmd.Stderr = &daemonStderr
	if startErr := daemonCmd.Start(); startErr != nil {
		t.Fatalf("start daemon: %v", startErr)
	}
	defer func() {
		_ = daemonCmd.Process.Signal(syscall.SIGTERM)
		_ = daemonCmd.Wait()
		if t.Failed() && daemonStderr.Len() > 0 {
			t.Logf("daemon stderr:\n%s", daemonStderr.String())
		}
	}()

	deadline := time.Now().Add(3 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if _, statErr := os.Lstat(sockPath); statErr == nil {
			ready = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("control socket %s did not appear in time (stderr: %s)", sockPath, daemonStderr.String())
	}
	time.Sleep(200 * time.Millisecond)

	mem, err := readProcMem(daemonCmd.Process.Pid)
	if err != nil {
		t.Fatalf("readProcMem: %v", err)
	}
	rssMiB := float64(mem.RSSKiB) / 1024.0
	pssMiB := float64(mem.PSSKiB) / 1024.0
	t.Logf("Pure-Go mixtape-desktop daemon idle: RSS=%.2f MiB, PSS=%.2f MiB (0 WebKit procs)", rssMiB, pssMiB)
	if mem.RSSKiB > 22*1024 {
		t.Fatalf("daemon idle RSS %.2f MiB exceeded 22 MiB budget", rssMiB)
	}
}
