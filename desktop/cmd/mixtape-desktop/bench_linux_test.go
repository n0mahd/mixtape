//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/control"
)

type procMem struct {
	RSSKiB uint64
	PSSKiB uint64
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
		line := sc.Text()
		if strings.HasPrefix(line, "Rss:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, parseErr := strconv.ParseUint(fields[1], 10, 64); parseErr == nil {
					out.RSSKiB = v
				}
			}
		} else if strings.HasPrefix(line, "Pss:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, parseErr := strconv.ParseUint(fields[1], 10, 64); parseErr == nil {
					out.PSSKiB = v
				}
			}
		}
	}
	return out, sc.Err()
}

type procInfo struct {
	PID  int
	PPID int
	Comm string
}

func snapshotProcs() []procInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []procInfo
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(data)
		openParen := strings.IndexByte(s, '(')
		closeParen := strings.LastIndexByte(s, ')')
		if openParen < 0 || closeParen <= openParen || closeParen+2 >= len(s) {
			continue
		}
		comm := s[openParen+1 : closeParen]
		rest := strings.Fields(s[closeParen+2:])
		if len(rest) < 2 {
			continue
		}
		ppid, err := strconv.Atoi(rest[1])
		if err != nil {
			continue
		}
		out = append(out, procInfo{PID: pid, PPID: ppid, Comm: comm})
	}
	return out
}

func descendantsOf(rootPID int) []procInfo {
	all := snapshotProcs()
	children := make(map[int][]procInfo)
	for _, p := range all {
		children[p.PPID] = append(children[p.PPID], p)
	}
	var result []procInfo
	queue := []int{rootPID}
	seen := map[int]bool{rootPID: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if !seen[ch.PID] {
				seen[ch.PID] = true
				result = append(result, ch)
				queue = append(queue, ch.PID)
			}
		}
	}
	return result
}

func TestRealWebKitOpenCloseCycles(t *testing.T) {
	if os.Getenv("MIXTAPE_WEBVIEW_BENCH") != "1" {
		t.Skip("set MIXTAPE_WEBVIEW_BENCH=1 to run live headless WebKitGTK RSS/leak benchmark")
	}
	broadwayBin, err := exec.LookPath("broadwayd")
	if err != nil {
		t.Skip("broadwayd not installed")
	}

	tmp, err := os.MkdirTemp("", "mxtp-wk-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("remove temp dir: %v", rmErr)
		}
	}()

	// Build stripped binaries just like production.
	daemonBin := filepath.Join(tmp, "mixtape-desktop")
	uiBin := filepath.Join(tmp, "mixtape-desktop-ui")

	ctx := context.Background()
	b1 := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", daemonBin, ".") // #nosec G204 -- test binary build
	b1.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, bErr := b1.CombinedOutput(); bErr != nil {
		t.Fatalf("build daemon: %v\n%s", bErr, out)
	}
	b2 := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", uiBin, "../mixtape-desktop-ui") // #nosec G204 -- test binary build
	b2.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, bErr := b2.CombinedOutput(); bErr != nil {
		t.Fatalf("build ui: %v\n%s", bErr, out)
	}

	rtDir := filepath.Join(tmp, "rt")
	if mkErr := os.MkdirAll(rtDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}

	// Start isolated GTK Broadway headless display server (never touches user's live desktop!).
	const broadwayDisplay = ":19"
	broadwayCmd := exec.CommandContext(ctx, broadwayBin, "--address=127.0.0.1", broadwayDisplay) // #nosec G204 -- test broadwayd
	broadwayCmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmp,
		"XDG_RUNTIME_DIR=" + rtDir,
	}
	if startErr := broadwayCmd.Start(); startErr != nil {
		t.Fatalf("start broadwayd: %v", startErr)
	}
	defer func() {
		if kErr := broadwayCmd.Process.Kill(); kErr != nil {
			_ = kErr
		}
		if wErr := broadwayCmd.Wait(); wErr != nil {
			_ = wErr
		}
	}()
	time.Sleep(300 * time.Millisecond)

	type jsReport struct {
		Path            string         `json:"path"`
		UA              string         `json:"ua"`
		HasBridge       bool           `json:"hasBridge"`
		Status          map[string]any `json:"status,omitempty"`
		Update          map[string]any `json:"update,omitempty"`
		RawAttemptError string         `json:"rawAttemptError,omitempty"`
		Error           string         `json:"error,omitempty"`
	}
	reportCh := make(chan jsReport, 32)
	var mu sync.Mutex
	var hubOrigin string

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_bench/report":
			body, readErr := io.ReadAll(io.LimitReader(r.Body, 16*1024))
			if readErr == nil {
				var rep jsReport
				if uErr := json.Unmarshal(body, &rep); uErr == nil {
					reportCh <- rep
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case "/settings":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, wErr := w.Write([]byte(`<!doctype html><html><body><h1>Settings</h1><script>
(async function () {
  var rep = { path: location.pathname, ua: navigator.userAgent, hasBridge: !!window.__MIXTAPE_DESKTOP__ };
  try {
    rep.update = await window.__MIXTAPE_DESKTOP__.getUpdateStatus();
    rep.status = { hasOpenLocal: typeof window.__MIXTAPE_DESKTOP__.openLocal === "function" };
  } catch (e) {
    rep.error = String(e && e.message ? e.message : e);
  }
  await fetch("/_bench/report", { method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(rep) });
  if (window.__MIXTAPE_DESKTOP__ && typeof window.__MIXTAPE_DESKTOP__.openLocal === "function") {
    window.__MIXTAPE_DESKTOP__.openLocal("/_desktop/this-machine").catch(function () {});
  }
})();
</script></body></html>`)); wErr != nil {
				_ = wErr
			}
		case "/a/untrusted":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, wErr := w.Write([]byte(`<!doctype html><html><body><h1>Untrusted Artifact</h1><script>
(function () {
  var rep = { path: location.pathname, ua: navigator.userAgent, hasBridge: !!window.__MIXTAPE_DESKTOP__ || !!window.__MIXTAPE_NATIVE_PASSKEY__ || !!window.__MIXTAPE_IPC_RESOLVE__ || !!window.__MIXTAPE_PASSKEY_BUSY__ };
  try {
    // Even if an untrusted artifact tries to call the raw native handler directly,
    // __MIXTAPE_IPC_RESOLVE__ is NOT installed and the native Go handler MUST refuse /a/untrusted!
    if (window.webkit && window.webkit.messageHandlers && window.webkit.messageHandlers.mixtape) {
      window.webkit.messageHandlers.mixtape.postMessage(JSON.stringify({ id: "evil1", method: "get_update_status", params: {} }));
    }
  } catch (e) {
    rep.rawAttemptError = String(e);
  }
  setTimeout(function () {
    fetch("/_bench/report", { method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(rep) });
  }, 150);
})();
</script></body></html>`)); wErr != nil {
				_ = wErr
			}
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, wErr := w.Write([]byte(`<!doctype html><html><body>OK</body></html>`)); wErr != nil {
				_ = wErr
			}
		}
	}))
	defer hubSrv.Close()
	mu.Lock()
	hubOrigin = strings.Replace(hubSrv.URL, "127.0.0.1", "localhost", 1)
	mu.Unlock()

	sockPath := filepath.Join(rtDir, "mixtape-desktop.sock")

	// Filter out live WAYLAND_DISPLAY/DISPLAY/DBUS so we stay 100% isolated in Broadway.
	cleanEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmp,
		"XDG_RUNTIME_DIR=" + rtDir,
		"XDG_CACHE_HOME=" + filepath.Join(tmp, "cache"),
		"XDG_CONFIG_HOME=" + filepath.Join(tmp, "config"),
		"XDG_DATA_HOME=" + filepath.Join(tmp, "data"),
		"GDK_BACKEND=broadway",
		"BROADWAY_DISPLAY=" + broadwayDisplay,
		"WEBKIT_DISABLE_COMPOSITING_MODE=1",
		"WEBKIT_DISABLE_DMABUF_RENDERER=1",
	}

	daemonCmd := exec.CommandContext(ctx, daemonBin, // #nosec G204 -- test daemon binary
		"--socket", sockPath,
		"--hub", hubOrigin,
		"--client-id", "a1b2c3d4e5f60708",
		"--ui-bin", uiBin,
		"--no-tray",
		"--start-hidden",
	)
	daemonCmd.Env = cleanEnv
	var daemonStderr strings.Builder
	daemonCmd.Stderr = &daemonStderr
	if startErr := daemonCmd.Start(); startErr != nil {
		t.Fatalf("start daemon: %v", startErr)
	}
	defer func() {
		if sigErr := daemonCmd.Process.Signal(syscall.SIGTERM); sigErr != nil {
			_ = sigErr
		}
		if wErr := daemonCmd.Wait(); wErr != nil {
			_ = wErr
		}
		if t.Failed() {
			t.Logf("daemon stderr:\n%s", daemonStderr.String())
		}
	}()

	// Wait for control socket.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Lstat(sockPath); statErr == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(250 * time.Millisecond)

	beforeMem, err := readProcMem(daemonCmd.Process.Pid)
	if err != nil {
		t.Fatalf("readProcMem before: %v", err)
	}
	t.Logf("BEFORE cycles: daemon PID=%d VmRSS=%.2f MiB PSS=%.2f MiB",
		daemonCmd.Process.Pid, float64(beforeMem.RSSKiB)/1024.0, float64(beforeMem.PSSKiB)/1024.0)

	// Step A: Verify untrusted /a/untrusted receives NO bridge and cannot call IPC.
	if !control.TryActivate(sockPath, control.Command{Kind: control.KindOpen, Path: "/a/untrusted"}) {
		t.Fatal("TryActivate(/a/untrusted) failed")
	}
	select {
	case rep := <-reportCh:
		if rep.Path != "/a/untrusted" {
			t.Fatalf("unexpected report path %q", rep.Path)
		}
		if rep.HasBridge {
			t.Fatal("SECURITY FAILURE: /a/untrusted received desktop/passkey JS bridge!")
		}
		t.Logf("UNTRUSTED /a/untrusted verified: hasBridge=false UA=%q", rep.UA)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for /a/untrusted report")
	}
	// Close the /a/untrusted UI child cleanly.
	for _, ch := range descendantsOf(daemonCmd.Process.Pid) {
		if ch.PPID == daemonCmd.Process.Pid {
			if kErr := syscall.Kill(ch.PID, syscall.SIGTERM); kErr != nil {
				_ = kErr
			}
		}
	}
	waitZeroDescendants(t, daemonCmd.Process.Pid, 5*time.Second)

	// Step B: Run 10 consecutive open -> load -> Hub+Local IPC & openLocal -> close cycles!
	const cycles = 10
	var (
		latenciesMS       []int64
		openWindowRSSKiB  []uint64
		openWindowPSSKiB  []uint64
		duringDaemonRSS   []uint64
		maxLingeringAfter int
	)

	for i := 1; i <= cycles; i++ {
		t0 := time.Now()
		if !control.TryActivate(sockPath, control.Command{Kind: control.KindOpen, Path: "/settings"}) {
			t.Fatalf("cycle %d: TryActivate failed", i)
		}

		var rep jsReport
		select {
		case rep = <-reportCh:
		case <-time.After(10 * time.Second):
			t.Fatalf("cycle %d: timed out waiting for WebKitGTK IPC report", i)
		}
		elapsedMS := time.Since(t0).Milliseconds()
		latenciesMS = append(latenciesMS, elapsedMS)

		if rep.Error != "" {
			t.Fatalf("cycle %d: JS IPC error: %s", i, rep.Error)
		}
		if !strings.Contains(rep.UA, "MixtapeDesktop/2 MixtapeClient/a1b2c3d4e5f60708") {
			t.Fatalf("cycle %d: unexpected User-Agent: %q", i, rep.UA)
		}
		if rep.Update["state"] != "idle" && rep.Update["state"] != "up_to_date" && rep.Update["state"] != "unsupported" {
			t.Fatalf("cycle %d: unexpected update status: %+v", i, rep.Update)
		}

		// Allow openLocal("/_desktop/this-machine") transition to settle inside the same window.
		time.Sleep(120 * time.Millisecond)

		// Measure resident daemon + total UI subtree (mixtape-desktop-ui + WebKit* procs) while open!
		dOpen, dOpenErr := readProcMem(daemonCmd.Process.Pid)
		if dOpenErr != nil {
			t.Fatalf("cycle %d: readProcMem during open: %v", i, dOpenErr)
		}
		duringDaemonRSS = append(duringDaemonRSS, dOpen.RSSKiB)

		descs := descendantsOf(daemonCmd.Process.Pid)
		var uiRSS, uiPSS uint64
		var uiDirectPID int
		var procNames []string
		for _, p := range descs {
			if p.PPID == daemonCmd.Process.Pid {
				uiDirectPID = p.PID
			}
			m, mErr := readProcMem(p.PID)
			if mErr == nil {
				uiRSS += m.RSSKiB
				uiPSS += m.PSSKiB
			}
			procNames = append(procNames, fmt.Sprintf("%s(%d)", p.Comm, p.PID))
		}
		openWindowRSSKiB = append(openWindowRSSKiB, uiRSS)
		openWindowPSSKiB = append(openWindowPSSKiB, uiPSS)

		// Verify single-window switching back to Hub (/settings) keeps the EXACT same mixtape-desktop-ui PID!
		if i == 1 {
			if !control.TryActivate(sockPath, control.Command{Kind: control.KindOpen, Path: "/settings"}) {
				t.Fatalf("cycle 1: TryActivate(/settings) switch failed")
			}
			select {
			case rep2 := <-reportCh:
				if rep2.Error != "" {
					t.Fatalf("cycle 1 switch: JS IPC error: %s", rep2.Error)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("cycle 1 switch: timed out waiting for second /settings report")
			}
			var switchedDirectPID int
			for _, p := range descendantsOf(daemonCmd.Process.Pid) {
				if p.PPID == daemonCmd.Process.Pid {
					switchedDirectPID = p.PID
				}
			}
			if switchedDirectPID != uiDirectPID {
				t.Fatalf("single-window Local<->Hub switch respawned UI child: before=%d after=%d", uiDirectPID, switchedDirectPID)
			}
			t.Logf("SINGLE-WINDOW Local<->Hub switch verified: exact same mixtape-desktop-ui PID=%d", uiDirectPID)
		}

		// Cleanly close the UI window (SIGTERM -> GTK gtk_widget_destroy -> gtk_main_quit -> os.Exit(0)).
		if uiDirectPID == 0 {
			t.Fatalf("cycle %d: could not find direct mixtape-desktop-ui child PID", i)
		}
		if kErr := syscall.Kill(uiDirectPID, syscall.SIGTERM); kErr != nil {
			t.Fatalf("cycle %d: SIGTERM ui child: %v", i, kErr)
		}
		lingering := waitZeroDescendants(t, daemonCmd.Process.Pid, 5*time.Second)
		if lingering > maxLingeringAfter {
			maxLingeringAfter = lingering
		}

		// Let daemon reap + FreeOSMemory settle briefly.
		time.Sleep(150 * time.Millisecond)
		dAfter, dAfterErr := readProcMem(daemonCmd.Process.Pid)
		if dAfterErr != nil {
			t.Fatalf("cycle %d: readProcMem after close: %v", i, dAfterErr)
		}

		t.Logf("cycle %02d/%02d: open+IPC=%dms | openSubtree RSS=%.2f MiB PSS=%.2f MiB (%s) | daemonAfter RSS=%.2f MiB PSS=%.2f MiB | lingering=%d",
			i, cycles, elapsedMS,
			float64(uiRSS)/1024.0, float64(uiPSS)/1024.0, strings.Join(procNames, ", "),
			float64(dAfter.RSSKiB)/1024.0, float64(dAfter.PSSKiB)/1024.0, lingering)
	}

	finalMem, err := readProcMem(daemonCmd.Process.Pid)
	if err != nil {
		t.Fatalf("readProcMem final: %v", err)
	}

	var sumLat int64
	for _, l := range latenciesMS {
		sumLat += l
	}
	var maxOpenRSS, maxOpenPSS, maxDuringRSS uint64
	for i := range openWindowRSSKiB {
		if openWindowRSSKiB[i] > maxOpenRSS {
			maxOpenRSS = openWindowRSSKiB[i]
		}
		if openWindowPSSKiB[i] > maxOpenPSS {
			maxOpenPSS = openWindowPSSKiB[i]
		}
		if duringDaemonRSS[i] > maxDuringRSS {
			maxDuringRSS = duringDaemonRSS[i]
		}
	}

	t.Logf("=== SUMMARY (%d cycles) ===", cycles)
	t.Logf("Daemon BEFORE: RSS=%.2f MiB, PSS=%.2f MiB", float64(beforeMem.RSSKiB)/1024.0, float64(beforeMem.PSSKiB)/1024.0)
	t.Logf("Daemon DURING max: RSS=%.2f MiB", float64(maxDuringRSS)/1024.0)
	t.Logf("Daemon AFTER:  RSS=%.2f MiB, PSS=%.2f MiB", float64(finalMem.RSSKiB)/1024.0, float64(finalMem.PSSKiB)/1024.0)
	t.Logf("Open UI subtree max: RSS=%.2f MiB, PSS=%.2f MiB", float64(maxOpenRSS)/1024.0, float64(maxOpenPSS)/1024.0)
	t.Logf("Cold-open+IPC latency: min=%dms avg=%dms max=%dms", minI64(latenciesMS), sumLat/int64(len(latenciesMS)), maxI64(latenciesMS))
	t.Logf("Lingering UI/WebKit PIDs after close: %d", maxLingeringAfter)

	if maxLingeringAfter != 0 {
		t.Errorf("FAIL: found %d lingering UI/WebKit PIDs after close", maxLingeringAfter)
	}
	const maxDaemonRSSKiB = 22 * 1024
	if finalMem.RSSKiB > maxDaemonRSSKiB {
		t.Errorf("FAIL: resident daemon RSS after %d cycles = %.2f MiB (> 22 MiB target)", cycles, float64(finalMem.RSSKiB)/1024.0)
	}
}

func waitZeroDescendants(t *testing.T, rootPID int, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		d := descendantsOf(rootPID)
		if len(d) == 0 {
			return 0
		}
		time.Sleep(40 * time.Millisecond)
	}
	return len(descendantsOf(rootPID))
}

func minI64(xs []int64) int64 {
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

func maxI64(xs []int64) int64 {
	m := xs[0]
	for _, x := range xs[1:] {
		if x > m {
			m = x
		}
	}
	return m
}
