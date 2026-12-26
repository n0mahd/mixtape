//go:build linux && cgo

package webview

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

func TestPrepareCookiePathPermissionsAndSymlinkRefusal(t *testing.T) {
	tmp := t.TempDir()

	// 1. ModeMain and ModePasskeyPrompt must NEVER create or attach a persistent cookie jar.
	for _, mode := range []policy.WindowMode{policy.ModeMain, policy.ModePasskeyPrompt} {
		dir := filepath.Join(tmp, string(mode))
		got, err := prepareCookiePath(mode, dir)
		if err != nil {
			t.Fatalf("prepareCookiePath(%s) error = %v", mode, err)
		}
		if got != "" {
			t.Fatalf("prepareCookiePath(%s) = %q, want empty", mode, got)
		}
		if _, statErr := os.Lstat(dir); !os.IsNotExist(statErr) {
			t.Fatalf("prepareCookiePath(%s) unexpectedly created %s", mode, dir)
		}
	}

	// 2. ModeHub with CookieDir creates 0700 dir and 0600 cookies.sqlite.
	cookieDir := filepath.Join(tmp, "jar")
	cookiePath, err := prepareCookiePath(policy.ModeHub, cookieDir)
	if err != nil {
		t.Fatalf("prepareCookiePath(ModeHub) error = %v", err)
	}
	wantPath := filepath.Join(cookieDir, "cookies.sqlite")
	if cookiePath != wantPath {
		t.Fatalf("cookiePath = %q, want %q", cookiePath, wantPath)
	}
	dirInfo, err := os.Lstat(cookieDir)
	if err != nil {
		t.Fatalf("lstat dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("cookie dir mode = %04o, want 0700", dirInfo.Mode().Perm())
	}
	fileInfo, err := os.Lstat(cookiePath)
	if err != nil {
		t.Fatalf("lstat cookies.sqlite: %v", err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Errorf("cookies.sqlite mode = %04o, want 0600", fileInfo.Mode().Perm())
	}

	// 3. Pre-existing looser permissions are tightened back to 0700 / 0600.
	if chmodErr := os.Chmod(cookieDir, 0o755); chmodErr != nil { // #nosec G302 -- intentionally testing permission tightening
		t.Fatal(chmodErr)
	}
	if chmodErr := os.Chmod(cookiePath, 0o644); chmodErr != nil { // #nosec G302 -- intentionally testing permission tightening
		t.Fatal(chmodErr)
	}
	if _, prepErr := prepareCookiePath(policy.ModeHub, cookieDir); prepErr != nil {
		t.Fatalf("prepareCookiePath tighten error = %v", prepErr)
	}
	tightDirInfo, statErr := os.Lstat(cookieDir)
	if statErr != nil || tightDirInfo.Mode().Perm() != 0o700 {
		t.Errorf("tightened dir mode = %v (err=%v), want 0700", tightDirInfo, statErr)
	}
	tightFileInfo, statErr := os.Lstat(cookiePath)
	if statErr != nil || tightFileInfo.Mode().Perm() != 0o600 {
		t.Errorf("tightened file mode = %v (err=%v), want 0600", tightFileInfo, statErr)
	}

	// 4. Symlinked directory is refused fail-closed.
	realDir := filepath.Join(tmp, "real-dir")
	if mkErr := os.MkdirAll(realDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	symDir := filepath.Join(tmp, "sym-dir")
	if symErr := os.Symlink(realDir, symDir); symErr != nil {
		t.Fatal(symErr)
	}
	if _, prepErr := prepareCookiePath(policy.ModeHub, symDir); prepErr == nil {
		t.Fatal("prepareCookiePath accepted symlinked cookie directory, want error")
	}

	// 5. Symlinked cookies.sqlite file is refused fail-closed.
	symFileDir := filepath.Join(tmp, "sym-file-dir")
	if mkErr := os.MkdirAll(symFileDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	targetFile := filepath.Join(tmp, "target.sqlite")
	if wErr := os.WriteFile(targetFile, nil, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if symErr := os.Symlink(targetFile, filepath.Join(symFileDir, "cookies.sqlite")); symErr != nil {
		t.Fatal(symErr)
	}
	if _, prepErr := prepareCookiePath(policy.ModeHub, symFileDir); prepErr == nil {
		t.Fatal("prepareCookiePath accepted symlinked cookies.sqlite, want error")
	}

	// 6. Symlinked SQLite WAL sidecar is refused fail-closed.
	symWalDir := filepath.Join(tmp, "sym-wal-dir")
	if mkErr := os.MkdirAll(symWalDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if symErr := os.Symlink(targetFile, filepath.Join(symWalDir, "cookies.sqlite-wal")); symErr != nil {
		t.Fatal(symErr)
	}
	if _, prepErr := prepareCookiePath(policy.ModeHub, symWalDir); prepErr == nil {
		t.Fatal("prepareCookiePath accepted symlinked cookies.sqlite-wal, want error")
	}

	// 7. Relative CookieDir overrides are refused fail-closed.
	for _, rel := range []string{"relative/jar", "./jar", "../jar", "jar"} {
		if _, prepErr := prepareCookiePath(policy.ModeHub, rel); prepErr == nil {
			t.Errorf("prepareCookiePath(ModeHub, %q) = nil error, want refusal for relative path", rel)
		}
	}

	// 8. XDG_DATA_HOME resolution when CookieDir override is empty.
	xdg := filepath.Join(tmp, "xdg-data")
	t.Setenv("XDG_DATA_HOME", xdg)
	xdgPath, err := prepareCookiePath(policy.ModeHub, "")
	if err != nil {
		t.Fatalf("prepareCookiePath(XDG_DATA_HOME) error = %v", err)
	}
	wantXDG := filepath.Join(xdg, policy.StartupWMClass, "cookies.sqlite")
	if xdgPath != wantXDG {
		t.Fatalf("XDG cookiePath = %q, want %q", xdgPath, wantXDG)
	}
}

func TestHeadlessWebKitCookiePersistenceAcrossRuns(t *testing.T) {
	broadwayBin, err := exec.LookPath("broadwayd")
	if err != nil {
		t.Skip("broadwayd not installed")
	}

	tmp, err := os.MkdirTemp("/tmp", "mt-ck-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("remove temp dir: %v", rmErr)
		}
	})

	ctx := context.Background()
	uiBin := filepath.Join(tmp, "mixtape-desktop-ui")
	build := exec.CommandContext(ctx, "go", "build", "-o", uiBin, "../../cmd/mixtape-desktop-ui") // #nosec G204 -- test binary build
	build.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, bErr := build.CombinedOutput(); bErr != nil {
		t.Fatalf("build mixtape-desktop-ui: %v\n%s", bErr, out)
	}

	rtDir := filepath.Join(tmp, "rt")
	if mkErr := os.MkdirAll(rtDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	display := fmt.Sprintf(":%d", 20+(os.Getpid()%70))
	bd := exec.CommandContext(ctx, broadwayBin, "--address=127.0.0.1", display) // #nosec G204 -- test broadwayd
	bd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmp,
		"XDG_RUNTIME_DIR=" + rtDir,
	}
	if startErr := bd.Start(); startErr != nil {
		t.Fatalf("start broadwayd: %v", startErr)
	}
	defer func() {
		if kErr := bd.Process.Kill(); kErr != nil {
			_ = kErr
		}
		if wErr := bd.Wait(); wErr != nil {
			_ = wErr
		}
	}()
	time.Sleep(300 * time.Millisecond)

	var (
		mu             sync.Mutex
		setVisited     bool
		checkVisited   bool
		receivedCookie string
	)
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{ // #nosec G124 -- loopback HTTP httptest server cannot set Secure
				Name:     "mixtape_persist_test",
				Value:    "persisted-ok-42",
				Path:     "/",
				MaxAge:   3600,
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
			})
			mu.Lock()
			setVisited = true
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, wErr := w.Write([]byte("<!doctype html><html><body>Cookie set</body></html>")); wErr != nil {
				_ = wErr
			}
		case "/check":
			var val string
			if c, cerr := r.Cookie("mixtape_persist_test"); cerr == nil {
				val = c.Value
			}
			mu.Lock()
			checkVisited = true
			receivedCookie = val
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, wErr := w.Write([]byte("<!doctype html><html><body>Cookie checked</body></html>")); wErr != nil {
				_ = wErr
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hubSrv.Close()

	hubOrigin := strings.Replace(hubSrv.URL, "127.0.0.1", "localhost", 1)
	ipcDir := filepath.Join(tmp, "ipc")
	if mkErr := os.MkdirAll(ipcDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	cookieDir := filepath.Join(tmp, "cookies")

	runChild := func(path string) {
		t.Helper()
		srv, token, sErr := ipc.NewServerWithConfig(ipc.ServerConfig{
			SocketDir: ipcDir,
			Mode:      policy.ModeHub,
			HubOrigin: hubOrigin,
			Handler: func(_ string, _ string, _ json.RawMessage) (any, error) {
				return map[string]bool{"ok": true}, nil
			},
		})
		if sErr != nil {
			t.Fatalf("NewServerWithConfig: %v", sErr)
		}
		defer func() {
			if closeErr := srv.Close(); closeErr != nil {
				t.Logf("close ipc server: %v", closeErr)
			}
		}()

		rPipe, pErr := ipc.NewBootstrapPipe(ipc.Bootstrap{
			IPCSocket:       srv.SocketPath(),
			Token:           token,
			WindowMode:      policy.ModeHub,
			HubOrigin:       hubOrigin,
			InitialURL:      hubOrigin + path,
			AutoCloseTestMS: 1800,
			CookieDir:       cookieDir,
		})
		if pErr != nil {
			t.Fatalf("NewBootstrapPipe: %v", pErr)
		}
		defer func() {
			if closeErr := rPipe.Close(); closeErr != nil {
				t.Logf("close bootstrap pipe: %v", closeErr)
			}
		}()

		cmd := exec.CommandContext(ctx, uiBin, "--bootstrap-fd", "3") // #nosec G204 -- test ui binary
		cmd.ExtraFiles = []*os.File{rPipe}
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + tmp,
			"XDG_RUNTIME_DIR=" + rtDir,
			"XDG_CACHE_HOME=" + filepath.Join(tmp, "cache"),
			"XDG_CONFIG_HOME=" + filepath.Join(tmp, "config"),
			"XDG_DATA_HOME=" + filepath.Join(tmp, "data"),
			"GDK_BACKEND=broadway",
			"BROADWAY_DISPLAY=" + display,
			"WEBKIT_DISABLE_COMPOSITING_MODE=1",
			"WEBKIT_DISABLE_DMABUF_RENDERER=1",
		}
		out, runErr := cmd.CombinedOutput()
		if runErr != nil {
			t.Fatalf("mixtape-desktop-ui (%s) failed: %v\n%s", path, runErr, string(out))
		}
	}

	// Run 1: receive Set-Cookie and flush SQLite jar on clean exit.
	runChild("/set")
	mu.Lock()
	gotSet := setVisited
	mu.Unlock()
	if !gotSet {
		t.Fatal("run 1 did not request /set")
	}

	cookieFile := filepath.Join(cookieDir, "cookies.sqlite")
	info, err := os.Lstat(cookieFile)
	if err != nil {
		t.Fatalf("cookies.sqlite missing after run 1: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cookies.sqlite mode = %04o, want 0600", info.Mode().Perm())
	}
	if info.Size() == 0 {
		t.Errorf("cookies.sqlite is empty after Set-Cookie in run 1")
	}
	if dirInfo, dErr := os.Lstat(cookieDir); dErr != nil {
		t.Errorf("lstat cookieDir: %v", dErr)
	} else if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("cookieDir mode = %04o, want 0700", dirInfo.Mode().Perm())
	}

	// Run 2: fresh mixtape-desktop-ui process must send the persisted cookie back!
	runChild("/check")
	mu.Lock()
	gotCheck := checkVisited
	gotCookie := receivedCookie
	mu.Unlock()
	if !gotCheck {
		t.Fatal("run 2 did not request /check")
	}
	if gotCookie != "persisted-ok-42" {
		t.Fatalf("run 2 received cookie = %q, want %q (SQLite cookie jar did not persist across runs)", gotCookie, "persisted-ok-42")
	}
	// Verify g_set_prgname("mixtape-desktop") kept WebKit cache under mixtape-desktop, never mixtape-desktop-ui.
	if _, uiCacheErr := os.Lstat(filepath.Join(tmp, "cache", "mixtape-desktop-ui")); uiCacheErr == nil {
		t.Errorf("unexpected cache directory under mixtape-desktop-ui (g_set_prgname parity regression)")
	}
	t.Logf("verified persistent cookies.sqlite (%d bytes, mode 0600) across 2 mixtape-desktop-ui runs", info.Size())
}

func TestLinuxTrayReloadRecovery(t *testing.T) {
	testClearLastValidURL()
	t.Cleanup(testClearLastValidURL)

	// Without a recorded URL, reload recovery returns empty (normal reload).
	if got := testResolveReloadURL("about:blank"); got != "" {
		t.Fatalf("empty state resolveReloadURL(about:blank) = %q, want empty", got)
	}

	// Non-http(s) URIs must be rejected even when no prior URL is recorded.
	disallowed := []string{
		"",
		"about:blank",
		"ABOUT:blank",
		"About:srcdoc",
		"javascript:alert(1)",
		"JAVASCRIPT:void(0)",
		"data:text/html,<h1>hi</h1>",
		"DATA:text/plain,hello",
		"blob:https://hub.example.ts.net/550e8400-e29b-41d4-a716-446655440000",
		"BLOB:null/1234",
		"file:///etc/passwd",
		"FILE:///tmp/test.html",
		"http://",
		"https://",
	}
	for _, bad := range disallowed {
		testRecordLastValidURL(bad)
		if got := testGetLastValidURL(); got != "" {
			t.Fatalf("record(%q) populated lastValidURL = %q, want empty", bad, got)
		}
	}

	// Recording a valid https:// URL persists it; disallowed URIs do NOT overwrite it.
	const validURL = "https://hub.example.ts.net:7443/skills"
	testRecordLastValidURL(validURL)
	if got := testGetLastValidURL(); got != validURL {
		t.Fatalf("lastValidURL = %q, want %q", got, validURL)
	}
	for _, ignored := range disallowed {
		testRecordLastValidURL(ignored)
		if got := testGetLastValidURL(); got != validURL {
			t.Fatalf("record(%q) overwrote lastValidURL to %q", ignored, got)
		}
	}

	// Empty or about:* current URI recovers to g_last_valid_url.
	for _, broken := range []string{"", "about:blank", "ABOUT:error", "about:srcdoc"} {
		if got := testResolveReloadURL(broken); got != validURL {
			t.Errorf("resolveReloadURL(%q) = %q, want %q", broken, got, validURL)
		}
	}

	// Non-about current URI uses normal webkit_web_view_reload (returns empty recovery target).
	if got := testResolveReloadURL("https://hub.example.ts.net:7443/memory"); got != "" {
		t.Errorf("resolveReloadURL(valid) = %q, want empty", got)
	}

	// Updating to a newer valid http:// or mixed-case HTTP(S):// URL replaces the previous one.
	const nextURL = "http://127.0.0.1:41234/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/"
	testRecordLastValidURL(nextURL)
	if got := testResolveReloadURL("about:blank"); got != nextURL {
		t.Fatalf("resolveReloadURL after update = %q, want %q", got, nextURL)
	}
	const upperHTTPS = "HTTPS://hub.example.ts.net:7443/memory"
	testRecordLastValidURL(upperHTTPS)
	if got := testGetLastValidURL(); got != upperHTTPS {
		t.Fatalf("lastValidURL for uppercase HTTPS = %q, want %q", got, upperHTTPS)
	}
	const upperHTTP = "HTTP://127.0.0.1:41234/skills"
	testRecordLastValidURL(upperHTTP)
	if got := testGetLastValidURL(); got != upperHTTP {
		t.Fatalf("lastValidURL for uppercase HTTP = %q, want %q", got, upperHTTP)
	}
}

func TestLinuxWatchdogRateLimiter(t *testing.T) {
	testWatchdogReset()
	t.Cleanup(testWatchdogReset)

	const sec = int64(1_000_000)
	// First two recoveries within 60s are allowed.
	if !testWatchdogAllow(10 * sec) {
		t.Fatal("1st recovery at 10s denied, want allowed")
	}
	if !testWatchdogAllow(25 * sec) {
		t.Fatal("2nd recovery at 25s denied, want allowed")
	}
	// Third recovery within the same 60s window is rate-limited.
	if testWatchdogAllow(40 * sec) {
		t.Fatal("3rd recovery at 40s allowed, want rate-limited")
	}
	if testWatchdogAllow(69 * sec) {
		t.Fatal("recovery at 69s (59s after 1st) allowed, want rate-limited")
	}
	// Once the 1st recovery ages past 60s, a new auto-recovery is permitted.
	if !testWatchdogAllow(71 * sec) {
		t.Fatal("recovery at 71s (61s after 1st) denied, want allowed")
	}
	// Two recoveries now exist at 25s and 71s, so 80s is rate-limited again.
	if testWatchdogAllow(80 * sec) {
		t.Fatal("recovery at 80s allowed with 25s & 71s active, want rate-limited")
	}
}
