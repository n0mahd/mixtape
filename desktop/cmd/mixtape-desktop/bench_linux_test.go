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
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/app"
	"github.com/n0mahd/mixtape/desktop/internal/control"
	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/passkey"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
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
		line := sc.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "Rss:":
			if v, parseErr := strconv.ParseUint(fields[1], 10, 64); parseErr == nil {
				out.RSSKiB = v
			}
		case "Pss:":
			if v, parseErr := strconv.ParseUint(fields[1], 10, 64); parseErr == nil {
				out.PSSKiB = v
			}
		case "Pss_Anon:":
			if v, parseErr := strconv.ParseUint(fields[1], 10, 64); parseErr == nil {
				out.PSSAnonKiB = v
			}
		case "Pss_File:":
			if v, parseErr := strconv.ParseUint(fields[1], 10, 64); parseErr == nil {
				out.PSSFileKiB = v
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

type procMemRow struct {
	PID        int
	PPID       int
	Comm       string
	RSSKiB     uint64
	PSSKiB     uint64
	PSSAnonKiB uint64
	PSSFileKiB uint64
}

type subtreeTotals struct {
	RSSKiB     uint64
	PSSKiB     uint64
	PSSAnonKiB uint64
	PSSFileKiB uint64
}

func snapshotSubtreeMem(daemonPID int) (procMem, []procMemRow, subtreeTotals, error) {
	dMem, err := readProcMem(daemonPID)
	if err != nil {
		return procMem{}, nil, subtreeTotals{}, err
	}
	descs := descendantsOf(daemonPID)
	rows := make([]procMemRow, 0, len(descs))
	var totals subtreeTotals
	for _, p := range descs {
		m, mErr := readProcMem(p.PID)
		if mErr != nil {
			continue
		}
		rows = append(rows, procMemRow{
			PID:        p.PID,
			PPID:       p.PPID,
			Comm:       p.Comm,
			RSSKiB:     m.RSSKiB,
			PSSKiB:     m.PSSKiB,
			PSSAnonKiB: m.PSSAnonKiB,
			PSSFileKiB: m.PSSFileKiB,
		})
		totals.RSSKiB += m.RSSKiB
		totals.PSSKiB += m.PSSKiB
		totals.PSSAnonKiB += m.PSSAnonKiB
		totals.PSSFileKiB += m.PSSFileKiB
	}
	return dMem, rows, totals, nil
}

func formatSubtreeRows(rows []procMemRow) string {
	if len(rows) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		parts = append(parts, fmt.Sprintf("%s(%d): RSS=%.2f MiB PSS=%.2f MiB (anon=%.2f file=%.2f)",
			r.Comm, r.PID,
			float64(r.RSSKiB)/1024.0, float64(r.PSSKiB)/1024.0,
			float64(r.PSSAnonKiB)/1024.0, float64(r.PSSFileKiB)/1024.0))
	}
	return strings.Join(parts, "; ")
}

func hasWebKitSubprocess(rows []procMemRow) bool {
	for _, r := range rows {
		if strings.Contains(r.Comm, "WebKitWebProces") || strings.Contains(r.Comm, "WebKitNetworkPr") {
			return true
		}
	}
	return false
}

func TestRealWebKitHibernation(t *testing.T) {
	if os.Getenv("MIXTAPE_WEBVIEW_BENCH") != "1" {
		t.Skip("set MIXTAPE_WEBVIEW_BENCH=1 to run live headless WebKitGTK hibernation RSS/PSS benchmark")
	}
	broadwayBin, err := exec.LookPath("broadwayd")
	if err != nil {
		t.Skip("broadwayd not installed")
	}

	tmp, err := os.MkdirTemp("", "mxtp-hib-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("remove temp dir: %v", rmErr)
		}
	}()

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

	const broadwayDisplay = ":21"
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

	type hibReport struct {
		Phase        string `json:"phase"`
		LoadNum      int    `json:"loadNum"`
		ScrollY      int    `json:"scrollY"`
		ScrollHeight int    `json:"scrollHeight"`
		InnerHeight  int    `json:"innerHeight"`
		IdleAttr     string `json:"idleAttr"`
		SSETicks     int    `json:"sseTicks"`
		Cards        int    `json:"cards"`
	}
	reportCh := make(chan hibReport, 32)
	var (
		pageLoads    atomic.Int64
		cookieMu     sync.Mutex
		wakeCookieOK bool
	)

	var cardMarkup strings.Builder
	for i := 1; i <= 120; i++ {
		fmt.Fprintf(&cardMarkup,
			`<article class="card" data-idx="%d"><header class="card-head"><h3>Skill #%03d</h3><span class="pill">active</span></header><p class="card-body">Deterministic realistic catalog card simulating synced instructions, memory notes, and hook manifests for WebKitGTK RSS/PSS measurement.</p></article>`,
			i, i)
	}
	realisticCardsHTML := cardMarkup.String()

	const realisticCSS = `:root{--ground:#F5F2EB;--surface:#FFF;--ink:#17171A;--muted:#5C5866;--hair:#E4E0D7}
*{box-sizing:border-box}
body{margin:0;background:var(--ground);color:var(--ink);font:14px/1.5 system-ui,sans-serif}
.shell{display:grid;grid-template-columns:220px 1fr;min-height:100vh}
.rail{background:var(--surface);border-right:1px solid var(--hair);padding:16px}
.main{padding:20px}
.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(260px,1fr));gap:14px}
.card{background:var(--surface);border:1px solid var(--hair);border-radius:10px;padding:14px;box-shadow:0 1px 3px rgba(0,0,0,.04)}
.card-head{display:flex;justify-content:space-between;align-items:center;margin-bottom:8px}
.card-head h3{margin:0;font-size:15px}
.pill{font-size:11px;padding:2px 8px;border-radius:999px;background:#E8F4EC;color:#1D6A3B}
.card-body{margin:0;color:var(--muted);font-size:13px}`

	const realisticJS = `(function(){
  var loadNum = Number(document.body.getAttribute("data-load-num") || "1");
  var sseTicks = 0;
  var es = null;
  var reportedLoaded = false;
  var reportedIdle = false;
  var tickEl = document.getElementById("sse-ticks");

  function postReport(payload) {
    fetch("/_bench/report", {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify(payload)
    }).catch(function () {});
  }

  function reportLoaded() {
    if (reportedLoaded) return;
    reportedLoaded = true;
    window.scrollTo(0, 420);
    setTimeout(function () {
      postReport({
        phase: "loaded",
        loadNum: loadNum,
        scrollY: Math.round(window.scrollY || document.documentElement.scrollTop || 0),
        scrollHeight: document.documentElement.scrollHeight || 0,
        innerHeight: window.innerHeight || 0,
        sseTicks: sseTicks,
        cards: document.querySelectorAll(".card").length
      });
    }, 80);
  }

  function connectSSE() {
    if (es) return;
    es = new EventSource("/ui/events");
    es.addEventListener("state", function () {
      sseTicks += 1;
      if (tickEl) tickEl.textContent = String(sseTicks);
      if (loadNum === 1 && document.readyState === "complete") {
        reportLoaded();
      }
    });
  }

  function closeSSE() {
    if (es) {
      es.close();
      es = null;
    }
  }

  window.addEventListener("mixtape:window-idle", function (ev) {
    var isIdle = !!(ev && ev.detail && ev.detail.idle);
    if (isIdle) {
      closeSSE();
      if (!reportedIdle) {
        reportedIdle = true;
        postReport({
          phase: "soft_idle",
          loadNum: loadNum,
          scrollY: Math.round(window.scrollY || document.documentElement.scrollTop || 0),
          scrollHeight: document.documentElement.scrollHeight || 0,
          innerHeight: window.innerHeight || 0,
          idleAttr: (document.documentElement && document.documentElement.dataset.windowIdle) || "",
          sseTicks: sseTicks,
          cards: document.querySelectorAll(".card").length
        });
      }
    } else {
      connectSSE();
    }
  });

  window.addEventListener("load", function () {
    connectSSE();
    if (loadNum === 1) {
      setTimeout(reportLoaded, 120);
    } else if (loadNum >= 2) {
      setTimeout(function () {
        postReport({
          phase: "woken",
          loadNum: loadNum,
          scrollY: Math.round(window.scrollY || document.documentElement.scrollTop || 0),
          scrollHeight: document.documentElement.scrollHeight || 0,
          innerHeight: window.innerHeight || 0,
          sseTicks: sseTicks,
          cards: document.querySelectorAll(".card").length
        });
      }, 250);
    }
  });
})();`

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_bench/report":
			body, readErr := io.ReadAll(io.LimitReader(r.Body, 16*1024))
			if readErr == nil {
				var rep hibReport
				if uErr := json.Unmarshal(body, &rep); uErr == nil {
					reportCh <- rep
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case "/static/bench.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			if _, wErr := w.Write([]byte(realisticCSS)); wErr != nil {
				_ = wErr
			}
		case "/static/bench.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			if _, wErr := w.Write([]byte(realisticJS)); wErr != nil {
				_ = wErr
			}
		case "/ui/events":
			fl, ok := w.(http.Flusher)
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			gen := 1
			if _, wErr := fmt.Fprintf(w, "event: state\ndata: {\"gen\": %d}\n\n", gen); wErr != nil {
				return
			}
			fl.Flush()
			ticker := time.NewTicker(200 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case <-ticker.C:
					gen++
					if _, wErr := fmt.Fprintf(w, "event: state\ndata: {\"gen\": %d}\n\n", gen); wErr != nil {
						return
					}
					fl.Flush()
				}
			}
		case "/bench-page":
			n := pageLoads.Add(1)
			if n == 1 {
				http.SetCookie(w, &http.Cookie{ // #nosec G124 -- loopback HTTP httptest server
					Name:     "mixtape_hib_session",
					Value:    "alive-across-hibernation",
					Path:     "/",
					MaxAge:   3600,
					HttpOnly: true,
					SameSite: http.SameSiteLaxMode,
				})
			} else if c, cErr := r.Cookie("mixtape_hib_session"); cErr == nil && c.Value == "alive-across-hibernation" {
				cookieMu.Lock()
				wakeCookieOK = true
				cookieMu.Unlock()
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			page := fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/static/bench.css"></head><body data-load-num="%d"><div class="shell"><aside class="rail"><h2>Mixtape</h2><p>SSE ticks: <span id="sse-ticks">0</span></p></aside><main class="main"><h1>Catalog Benchmark</h1><div class="grid">%s</div></main></div><script src="/static/bench.js"></script></body></html>`, n, realisticCardsHTML)
			if _, wErr := w.Write([]byte(page)); wErr != nil {
				_ = wErr
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hubSrv.Close()
	hubOrigin := strings.Replace(hubSrv.URL, "127.0.0.1", "localhost", 1)

	sockPath := filepath.Join(rtDir, "mixtape-desktop-hib.sock")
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
		"MIXTAPE_IDLE_SECS=1",
		"MIXTAPE_HIBERNATE_SECS=2",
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

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Lstat(sockPath); statErr == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)

	// 1. Measure closed daemon (before open).
	closedBefore, _, _, err := snapshotSubtreeMem(daemonCmd.Process.Pid)
	if err != nil {
		t.Fatalf("snapshotSubtreeMem closedBefore: %v", err)
	}

	// 2. Open realistic page and wait for initial load + scroll.
	if !control.TryActivate(sockPath, control.Command{Kind: control.KindOpen, Path: "/bench-page"}) {
		t.Fatal("TryActivate(/bench-page) failed")
	}

	waitPhase := func(want string, timeout time.Duration) hibReport {
		t.Helper()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case rep := <-reportCh:
				if rep.Phase == want {
					return rep
				}
			case <-timer.C:
				t.Fatalf("timed out waiting for hibernation benchmark phase %q", want)
			}
		}
	}

	loadedRep := waitPhase("loaded", 12*time.Second)
	if loadedRep.Cards != 120 {
		t.Fatalf("unexpected loaded report: %+v", loadedRep)
	}
	scrolledOnLoad := loadedRep.InnerHeight > 0 && loadedRep.ScrollY >= 300

	activeDaemon, activeRows, activeSub, err := snapshotSubtreeMem(daemonCmd.Process.Pid)
	if err != nil {
		t.Fatalf("snapshotSubtreeMem active: %v", err)
	}
	var uiDirectPID int
	for _, r := range activeRows {
		if r.PPID == daemonCmd.Process.Pid {
			uiDirectPID = r.PID
		}
	}
	if uiDirectPID == 0 {
		t.Fatal("could not find mixtape-desktop-ui direct child PID")
	}
	if !hasWebKitSubprocess(activeRows) {
		t.Fatalf("expected active WebKit subprocesses in subtree, got: %s", formatSubtreeRows(activeRows))
	}

	// 3. Verify Stage 1 Soft Idle fires (MIXTAPE_IDLE_SECS=1).
	idleRep := waitPhase("soft_idle", 6*time.Second)
	if idleRep.IdleAttr != "1" {
		t.Fatalf("soft_idle report data-window-idle = %q, want \"1\"", idleRep.IdleAttr)
	}

	// 4. Wait for Stage 2 Deep Hibernation (MIXTAPE_HIBERNATE_SECS=2 -> WebKitWebProcess + WebKitNetworkProcess exit).
	var (
		hibDaemon procMem
		hibRows   []procMemRow
		hibSub    subtreeTotals
		hibDone   bool
	)
	hibDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(hibDeadline) {
		_, rows, _, snapErr := snapshotSubtreeMem(daemonCmd.Process.Pid)
		if snapErr == nil && !hasWebKitSubprocess(rows) {
			time.Sleep(250 * time.Millisecond)
			hibDaemon, hibRows, hibSub, err = snapshotSubtreeMem(daemonCmd.Process.Pid)
			if err != nil {
				t.Fatalf("snapshotSubtreeMem hibernated: %v", err)
			}
			hibDone = !hasWebKitSubprocess(hibRows)
			if hibDone {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !hibDone {
		t.Fatalf("Stage 2 hibernation did not terminate WebKit subprocesses in time; subtree: %s", formatSubtreeRows(hibRows))
	}

	// 5. Wake hibernated window via control socket Focus (`open /` -> EventFocus) and verify warm restore (same PID + cookie + scroll).
	if !control.TryActivate(sockPath, control.Command{Kind: control.KindOpen, Path: "/"}) {
		t.Fatal("TryActivate(open / -> EventFocus) wake failed")
	}
	wokenRep := waitPhase("woken", 12*time.Second)
	if wokenRep.LoadNum < 2 || wokenRep.Cards != 120 {
		t.Fatalf("unexpected woken report: %+v", wokenRep)
	}
	if scrolledOnLoad && wokenRep.ScrollY < 300 {
		t.Fatalf("woken page did not restore scroll position: scrollY=%d (want >= 300)", wokenRep.ScrollY)
	}
	cookieMu.Lock()
	gotWakeCookie := wakeCookieOK
	cookieMu.Unlock()
	if !gotWakeCookie {
		t.Errorf("FAIL: persistent session cookie was NOT preserved across Stage 2 hibernation and wake")
	}

	wokenDaemon, wokenRows, wokenSub, err := snapshotSubtreeMem(daemonCmd.Process.Pid)
	if err != nil {
		t.Fatalf("snapshotSubtreeMem woken: %v", err)
	}
	var wokenDirectPID int
	for _, r := range wokenRows {
		if r.PPID == daemonCmd.Process.Pid {
			wokenDirectPID = r.PID
		}
	}
	if wokenDirectPID != uiDirectPID {
		t.Fatalf("wake respawned mixtape-desktop-ui: before=%d after=%d", uiDirectPID, wokenDirectPID)
	}

	// 6. Close UI window cleanly and measure closed daemon (after).
	if kErr := syscall.Kill(uiDirectPID, syscall.SIGTERM); kErr != nil {
		t.Fatalf("SIGTERM ui child: %v", kErr)
	}
	lingering := waitZeroDescendants(t, daemonCmd.Process.Pid, 5*time.Second)
	time.Sleep(200 * time.Millisecond)
	closedAfter, _, _, err := snapshotSubtreeMem(daemonCmd.Process.Pid)
	if err != nil {
		t.Fatalf("snapshotSubtreeMem closedAfter: %v", err)
	}

	t.Logf("=== HIBERNATION BENCHMARK SUMMARY ===")
	t.Logf("Closed daemon (before): daemon RSS=%.2f MiB PSS=%.2f MiB (anon=%.2f file=%.2f)",
		float64(closedBefore.RSSKiB)/1024.0, float64(closedBefore.PSSKiB)/1024.0,
		float64(closedBefore.PSSAnonKiB)/1024.0, float64(closedBefore.PSSFileKiB)/1024.0)
	t.Logf("Active open window:     daemon RSS=%.2f MiB PSS=%.2f MiB | subtree RSS=%.2f MiB PSS=%.2f MiB (anon=%.2f file=%.2f) | total PSS=%.2f MiB | procs=[%s]",
		float64(activeDaemon.RSSKiB)/1024.0, float64(activeDaemon.PSSKiB)/1024.0,
		float64(activeSub.RSSKiB)/1024.0, float64(activeSub.PSSKiB)/1024.0,
		float64(activeSub.PSSAnonKiB)/1024.0, float64(activeSub.PSSFileKiB)/1024.0,
		float64(activeDaemon.PSSKiB+activeSub.PSSKiB)/1024.0, formatSubtreeRows(activeRows))
	t.Logf("Hibernated window:      daemon RSS=%.2f MiB PSS=%.2f MiB | subtree RSS=%.2f MiB PSS=%.2f MiB (anon=%.2f file=%.2f) | total PSS=%.2f MiB | procs=[%s]",
		float64(hibDaemon.RSSKiB)/1024.0, float64(hibDaemon.PSSKiB)/1024.0,
		float64(hibSub.RSSKiB)/1024.0, float64(hibSub.PSSKiB)/1024.0,
		float64(hibSub.PSSAnonKiB)/1024.0, float64(hibSub.PSSFileKiB)/1024.0,
		float64(hibDaemon.PSSKiB+hibSub.PSSKiB)/1024.0, formatSubtreeRows(hibRows))
	t.Logf("Woken window (scrollY=%d cookieOK=%t): daemon RSS=%.2f MiB PSS=%.2f MiB | subtree RSS=%.2f MiB PSS=%.2f MiB (anon=%.2f file=%.2f) | total PSS=%.2f MiB | procs=[%s]",
		wokenRep.ScrollY, gotWakeCookie,
		float64(wokenDaemon.RSSKiB)/1024.0, float64(wokenDaemon.PSSKiB)/1024.0,
		float64(wokenSub.RSSKiB)/1024.0, float64(wokenSub.PSSKiB)/1024.0,
		float64(wokenSub.PSSAnonKiB)/1024.0, float64(wokenSub.PSSFileKiB)/1024.0,
		float64(wokenDaemon.PSSKiB+wokenSub.PSSKiB)/1024.0, formatSubtreeRows(wokenRows))
	t.Logf("Closed daemon (after):  daemon RSS=%.2f MiB PSS=%.2f MiB (anon=%.2f file=%.2f) | lingering=%d",
		float64(closedAfter.RSSKiB)/1024.0, float64(closedAfter.PSSKiB)/1024.0,
		float64(closedAfter.PSSAnonKiB)/1024.0, float64(closedAfter.PSSFileKiB)/1024.0, lingering)

	const (
		maxClosedDaemonRSSKiB  = 22 * 1024
		minHibernatePSSDropKiB = 75 * 1024
		maxHibernatedAnonKiB   = 60 * 1024
	)
	if lingering != 0 {
		t.Errorf("FAIL: found %d lingering UI/WebKit PIDs after close", lingering)
	}
	if closedAfter.RSSKiB > maxClosedDaemonRSSKiB {
		t.Errorf("FAIL: closed daemon RSS = %.2f MiB (> 22 MiB target)", float64(closedAfter.RSSKiB)/1024.0)
	}
	if hibSub.PSSKiB >= activeSub.PSSKiB || (activeSub.PSSKiB-hibSub.PSSKiB) < minHibernatePSSDropKiB {
		t.Errorf("FAIL: hibernated subtree PSS (%.2f MiB) did not drop sharply from active subtree PSS (%.2f MiB; want >= 75 MiB drop)",
			float64(hibSub.PSSKiB)/1024.0, float64(activeSub.PSSKiB)/1024.0)
	}
	// On Linux, libwebkit2gtk-4.1.so + libjavascriptcoregtk-4.1.so + libLLVM.so + mixtape-desktop-ui
	// keep ~73 MiB of clean read-only file-backed code pages (Pss_File) mapped while GtkWindow stays open;
	// private anonymous heap (Pss_Anon) must drop and stay <= 60 MiB with zero WebKit subprocesses.
	if hibSub.PSSAnonKiB > maxHibernatedAnonKiB {
		t.Errorf("FAIL: hibernated subtree private anonymous PSS = %.2f MiB (> 60 MiB target)", float64(hibSub.PSSAnonKiB)/1024.0)
	}
}

func TestNativePasskeyPromptZeroWebKit(t *testing.T) {
	if os.Getenv("MIXTAPE_WEBVIEW_BENCH") != "1" {
		t.Skip("set MIXTAPE_WEBVIEW_BENCH=1 to run live native zero-WebKit passkey prompt benchmark")
	}
	broadwayBin, err := exec.LookPath("broadwayd")
	if err != nil {
		t.Skip("broadwayd not installed")
	}

	tmp, err := os.MkdirTemp("", "mxtp-pin-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("remove temp dir: %v", rmErr)
		}
	}()

	ctx := context.Background()
	uiBin := filepath.Join(tmp, "mixtape-desktop-ui")
	buildUI := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", uiBin, "../mixtape-desktop-ui") // #nosec G204 -- test binary build
	buildUI.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, bErr := buildUI.CombinedOutput(); bErr != nil {
		t.Fatalf("build mixtape-desktop-ui: %v\n%s", bErr, out)
	}

	rtDir := filepath.Join(tmp, "rt")
	ipcDir := filepath.Join(rtDir, "ipc")
	if mkErr := os.MkdirAll(ipcDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}

	const broadwayDisplay = ":23"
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

	const promptOrigin = "http://127.0.0.1:1"
	const promptURL = promptOrigin + "/passkey-prompt.html"

	d := app.NewDaemon(app.Config{
		Home:   tmp,
		UIBin:  uiBin,
		IPCDir: ipcDir,
	})
	defer d.Shutdown()
	pm := d.PromptManager()

	cleanEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmp,
		"XDG_RUNTIME_DIR=" + rtDir,
		"XDG_CACHE_HOME=" + filepath.Join(tmp, "cache"),
		"XDG_CONFIG_HOME=" + filepath.Join(tmp, "config"),
		"XDG_DATA_HOME=" + filepath.Join(tmp, "data"),
		"GDK_BACKEND=broadway",
		"BROADWAY_DISPLAY=" + broadwayDisplay,
		"MALLOC_ARENA_MAX=2",
	}

	runLivePrompt := func(name string, req passkey.PinPromptRequest, darkMode bool, closeBySignal bool) {
		t.Helper()
		promptID, resCh, beginErr := pm.Begin(req)
		if beginErr != nil {
			t.Fatalf("%s: PromptManager.Begin: %v", name, beginErr)
		}

		infoCalled := make(chan struct{}, 2)
		cancelCalled := make(chan struct{}, 2)
		ipcSrv, token, srvErr := ipc.NewServerWithConfig(ipc.ServerConfig{
			SocketDir:  ipcDir,
			Mode:       policy.ModePasskeyPrompt,
			MainOrigin: promptOrigin,
			Handler: func(method, pageURL string, params json.RawMessage) (any, error) {
				res, hErr := d.HandlePromptIPC(method, pageURL, params)
				if method == "passkey_prompt_info" && hErr == nil {
					select {
					case infoCalled <- struct{}{}:
					default:
					}
				}
				if method == "passkey_prompt_cancel" && hErr == nil {
					select {
					case cancelCalled <- struct{}{}:
					default:
					}
				}
				return res, hErr
			},
		})
		if srvErr != nil {
			t.Fatalf("%s: ipc.NewServerWithConfig: %v", name, srvErr)
		}
		defer func() {
			if cErr := ipcSrv.Close(); cErr != nil {
				_ = cErr
			}
		}()

		rPipe, pipeErr := ipc.NewBootstrapPipe(ipc.Bootstrap{
			IPCSocket:    ipcSrv.SocketPath(),
			Token:        token,
			WindowMode:   policy.ModePasskeyPrompt,
			MainOrigin:   promptOrigin,
			InitialURL:   promptURL,
			Title:        "Mixtape · Passkey",
			Width:        420,
			Height:       380,
			MinWidth:     380,
			MinHeight:    340,
			NonResizable: true,
			AlwaysOnTop:  true,
			DarkMode:     darkMode,
		})
		if pipeErr != nil {
			t.Fatalf("%s: NewBootstrapPipe: %v", name, pipeErr)
		}

		cmd := exec.CommandContext(ctx, uiBin, "--bootstrap-fd", "3") // #nosec G204 -- test native prompt child
		cmd.Env = cleanEnv
		cmd.ExtraFiles = []*os.File{rPipe}
		var childStderr strings.Builder
		cmd.Stderr = &childStderr
		if startErr := cmd.Start(); startErr != nil {
			if closeErr := rPipe.Close(); closeErr != nil {
				_ = closeErr
			}
			t.Fatalf("%s: start prompt child: %v", name, startErr)
		}
		if closeErr := rPipe.Close(); closeErr != nil {
			_ = closeErr
		}

		// 1. Wait for passkey_prompt_info IPC + live event subscriber.
		select {
		case <-infoCalled:
		case <-time.After(5 * time.Second):
			if killErr := cmd.Process.Kill(); killErr != nil {
				_ = killErr
			}
			if waitErr := cmd.Wait(); waitErr != nil {
				_ = waitErr
			}
			t.Fatalf("%s: timed out waiting for passkey_prompt_info (stderr: %s)", name, childStderr.String())
		}
		subDeadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(subDeadline) && !ipcSrv.HasSubscriber() {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(350 * time.Millisecond)

		// 2. Measure prompt RSS/PSS and verify ZERO WebKit subprocesses exist.
		pid := cmd.Process.Pid
		mem, memErr := readProcMem(pid)
		if memErr != nil {
			t.Fatalf("%s: readProcMem(%d): %v", name, pid, memErr)
		}
		descs := descendantsOf(pid)
		var webkitWebCount, webkitNetCount int
		var descNames []string
		for _, p := range descs {
			descNames = append(descNames, fmt.Sprintf("%s(%d)", p.Comm, p.PID))
			if strings.Contains(p.Comm, "WebKitWebProces") {
				webkitWebCount++
			}
			if strings.Contains(p.Comm, "WebKitNetworkPr") {
				webkitNetCount++
			}
		}

		t.Logf("NATIVE PASSKEY PROMPT [%s]: PID=%d RSS=%.2f MiB PSS=%.2f MiB (anon=%.2f file=%.2f) | WebKitWebProcess=%d WebKitNetworkProcess=%d | descendants=%d [%s]",
			name, pid,
			float64(mem.RSSKiB)/1024.0, float64(mem.PSSKiB)/1024.0,
			float64(mem.PSSAnonKiB)/1024.0, float64(mem.PSSFileKiB)/1024.0,
			webkitWebCount, webkitNetCount, len(descs), strings.Join(descNames, ", "))

		if webkitWebCount != 0 || webkitNetCount != 0 {
			t.Errorf("%s: FAIL expected 0 WebKitWebProcess and 0 WebKitNetworkProcess, got web=%d net=%d (%v)",
				name, webkitWebCount, webkitNetCount, descNames)
		}

		// 3. Close cleanly via EventClose or SIGTERM and verify exit 0 + PromptManager cancellation + 0 lingering PIDs.
		if closeBySignal {
			if sigErr := cmd.Process.Signal(syscall.SIGTERM); sigErr != nil {
				t.Fatalf("%s: SIGTERM prompt child: %v", name, sigErr)
			}
		} else {
			if !ipcSrv.SendEvent(ipc.ControlEvent{Kind: ipc.EventClose}) {
				t.Fatalf("%s: SendEvent(EventClose) returned false", name)
			}
		}

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- cmd.Wait()
		}()
		select {
		case wErr := <-waitDone:
			if wErr != nil {
				t.Fatalf("%s: prompt child exited with error: %v (stderr: %s)", name, wErr, childStderr.String())
			}
		case <-time.After(5 * time.Second):
			if killErr := cmd.Process.Kill(); killErr != nil {
				_ = killErr
			}
			if wErr := <-waitDone; wErr != nil {
				_ = wErr
			}
			t.Fatalf("%s: timed out waiting for prompt child clean exit 0 (stderr: %s)", name, childStderr.String())
		}

		select {
		case <-cancelCalled:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: prompt child did not send passkey_prompt_cancel before exit", name)
		}

		pin, waitErr := pm.Wait(promptID, resCh)
		if pin != nil {
			pin.Zero()
			t.Fatalf("%s: expected cancelled prompt, got PIN", name)
		}
		if waitErr == nil {
			t.Fatalf("%s: expected cancellation error from PromptManager.Wait", name)
		}
		if pm.IsActive() {
			t.Fatalf("%s: PromptManager still active after cancel", name)
		}
		if lingering := waitZeroDescendants(t, pid, 2*time.Second); lingering != 0 {
			t.Fatalf("%s: found %d lingering descendant PIDs after exit", name, lingering)
		}
	}

	runLivePrompt("create-first-pin-EventClose", passkey.PinPromptRequest{
		Kind:            passkey.PinPromptCreateFirstPin,
		Origin:          "https://hub.example.ts.net:7443",
		RPID:            "hub.example.ts.net",
		LinuxHelperHint: true,
	}, false, false)

	runLivePrompt("unlock-for-get-SIGTERM", passkey.PinPromptRequest{
		Kind:   passkey.PinPromptUnlockForGet,
		Origin: "https://hub.example.ts.net:7443",
		RPID:   "hub.example.ts.net",
	}, true, true)

	// 4. Verify full PromptManager IPC round-trip (info -> submit -> PromptManager.Wait -> fail-closed method guard).
	promptID, resCh, err := pm.Begin(passkey.PinPromptRequest{
		Kind:   passkey.PinPromptUnlockForCreate,
		Origin: "https://hub.example.ts.net:7443",
		RPID:   "hub.example.ts.net",
	})
	if err != nil {
		t.Fatalf("PromptManager.Begin round-trip: %v", err)
	}
	ipcSrv, token, err := ipc.NewServerWithConfig(ipc.ServerConfig{
		SocketDir:  ipcDir,
		Mode:       policy.ModePasskeyPrompt,
		MainOrigin: promptOrigin,
		Handler:    d.HandlePromptIPC,
	})
	if err != nil {
		t.Fatalf("round-trip ipc server: %v", err)
	}
	defer func() {
		if cErr := ipcSrv.Close(); cErr != nil {
			_ = cErr
		}
	}()
	client := ipc.NewClient(ipc.Bootstrap{
		IPCSocket:  ipcSrv.SocketPath(),
		Token:      token,
		WindowMode: policy.ModePasskeyPrompt,
		MainOrigin: promptOrigin,
	})
	defer client.Close()

	infoResp, err := client.Call("passkey_prompt_info", promptURL, nil)
	if err != nil || !infoResp.OK {
		t.Fatalf("passkey_prompt_info failed: %v", err)
	}
	var gotInfo passkey.PinPromptRequest
	if uErr := json.Unmarshal(infoResp.Result, &gotInfo); uErr != nil {
		t.Fatalf("unmarshal passkey_prompt_info: %v", uErr)
	}
	if gotInfo.Kind != passkey.PinPromptUnlockForCreate || gotInfo.RPID != "hub.example.ts.net" {
		t.Fatalf("unexpected prompt info: %+v", gotInfo)
	}

	// Non-prompt method and foreign origin must be rejected fail-closed.
	if _, badErr := client.CallRaw("get_status", promptURL, nil); badErr == nil {
		t.Fatal("ModePasskeyPrompt must reject get_status")
	}
	if _, badErr := client.CallRaw("passkey_prompt_info", "https://evil.example/passkey-prompt.html", nil); badErr == nil {
		t.Fatal("ModePasskeyPrompt must reject foreign origin")
	}

	// Submit valid PIN and verify PromptManager.Wait receives exact bytes.
	if resp, subErr := client.Call("passkey_prompt_submit", promptURL, json.RawMessage(`{"pin":"t172-secret-pin"}`)); subErr != nil || !resp.OK {
		t.Fatalf("passkey_prompt_submit failed: %v", subErr)
	}
	secretPIN, err := pm.Wait(promptID, resCh)
	if err != nil || secretPIN == nil {
		t.Fatalf("PromptManager.Wait failed: %v", err)
	}
	if string(secretPIN.Bytes()) != "t172-secret-pin" {
		secretPIN.Zero()
		t.Fatalf("received wrong PIN bytes")
	}
	secretPIN.Zero()
	if pm.IsActive() {
		t.Fatal("PromptManager still active after submit")
	}
}
