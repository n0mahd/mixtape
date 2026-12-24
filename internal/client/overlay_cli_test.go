//go:build unix

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/overlay"
)

func reserveLoopbackPort(t *testing.T) uint16 {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("expected TCPAddr, got %T", ln.Addr())
	}
	if tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		t.Fatalf("unexpected ephemeral port %d", tcpAddr.Port)
	}
	port := uint16(tcpAddr.Port) // #nosec G115 -- bounds checked above (1..65535)
	if err := ln.Close(); err != nil {
		t.Fatalf("close ephemeral listener: %v", err)
	}
	return port
}

func dialLoopbackPort(ctx context.Context, port uint16) bool {
	dialer := &net.Dialer{Timeout: 100 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	if closeErr := conn.Close(); closeErr != nil {
		return true
	}
	return true
}

func TestRunT3OverlayCLINoArgsServesLikeSystemd(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	port := reserveLoopbackPort(t)

	// Configure [t3].overlay_port in client.toml so `mxtp t3-overlay` (no args, exact systemd ExecStart)
	// binds to our ephemeral test port instead of colliding with any live service on 47391.
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("hub = \"https://hub.example.ts.net:7443\"\nmachine = \"test-box\"\ntoken = \"tok\"\n\n[t3]\noverlay = true\noverlay_port = %d\n", port)
	if err := os.WriteFile(paths.Config, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runT3OverlayCLI(ctx, paths, nil, &stdout)
	}()

	// Wait for the overlay listener and session file to come up.
	deadline := time.Now().Add(3 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if _, sessErr := overlay.ReadSession(paths.OverlayPaths()); sessErr == nil && dialLoopbackPort(ctx, port) {
			ready = true
			break
		}
		select {
		case runErr := <-errCh:
			t.Fatalf("runT3OverlayCLI(nil) exited prematurely: %v (stdout=%q)", runErr, stdout.String())
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("mxtp t3-overlay (no args) did not start listening and publishing overlay-session.json on 127.0.0.1:%d", port)
	}

	// Cancel context (simulating SIGTERM from systemd) and verify clean exit.
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runT3OverlayCLI returned error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for runT3OverlayCLI shutdown")
	}
	if !strings.Contains(stdout.String(), fmt.Sprintf("http://127.0.0.1:%d", port)) {
		t.Errorf("expected serving URL in stdout, got %q", stdout.String())
	}
}

func TestRunT3OverlayCLIFlagAndSubcommandDispatch(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)

	// status and status --json
	var out bytes.Buffer
	if err := runT3OverlayCLI(context.Background(), paths, []string{"status"}, &out); err != nil {
		t.Fatalf("t3-overlay status failed: %v", err)
	}
	if !strings.Contains(out.String(), "T3 overlay:") {
		t.Fatalf("unexpected status output: %q", out.String())
	}

	out.Reset()
	if err := runT3OverlayCLI(context.Background(), paths, []string{"status", "--json"}, &out); err != nil {
		t.Fatalf("t3-overlay status --json failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("status --json invalid JSON: %v (%q)", err, out.String())
	}

	// --help
	out.Reset()
	if err := runT3OverlayCLI(context.Background(), paths, []string{"--help"}, &out); err != nil {
		t.Fatalf("t3-overlay --help failed: %v", err)
	}
	if !strings.Contains(out.String(), "usage: mxtp t3-overlay") {
		t.Fatalf("unexpected help output: %q", out.String())
	}

	// --port=N form (legacy Rust parity) starts serving cleanly.
	port := reserveLoopbackPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	var serveOut bytes.Buffer
	go func() {
		errCh <- runT3OverlayCLI(ctx, paths, []string{fmt.Sprintf("--port=%d", port)}, &serveOut)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if dialLoopbackPort(ctx, port) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("t3-overlay --port=%d failed: %v", port, err)
	}

	// Unknown subcommand returns usage error.
	if err := runT3OverlayCLI(context.Background(), paths, []string{"bogus"}, &out); err == nil {
		t.Fatal("expected error for unknown subcommand")
	}
}

func TestRunHerdrOverlayAndThemesCLINoArgsDoNotPanic(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)

	var out bytes.Buffer
	if err := runHerdrOverlayCLI(context.Background(), paths, nil, &out); err != nil {
		t.Fatalf("herdr-overlay (no args) failed: %v", err)
	}
	if !strings.Contains(out.String(), "Herdr overlay:") {
		t.Fatalf("unexpected herdr-overlay output: %q", out.String())
	}

	out.Reset()
	if err := runHerdrOverlayCLI(context.Background(), paths, []string{"status", "--json"}, &out); err != nil {
		t.Fatalf("herdr-overlay status --json failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("herdr-overlay status --json invalid JSON: %v", err)
	}

	out.Reset()
	if err := runThemesCLI(context.Background(), paths, nil, &out); err != nil {
		t.Fatalf("themes (no args) failed: %v", err)
	}
	if !strings.Contains(out.String(), "Herdr Desktop:") {
		t.Fatalf("unexpected themes output: %q", out.String())
	}
}

func TestRunT3OverlayCLIFrontendDirEnableStatusAndServe(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0o700); err != nil {
		t.Fatal(err)
	}
	baseCfg := "hub = \"https://hub.example.ts.net:7443\"\nclient_id = \"c1\"\ntoken = \"tok\"\nmachine = \"box\"\n"
	if err := os.WriteFile(paths.Config, []byte(baseCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create valid custom frontend dir.
	frontendDir := filepath.Join(home, "my-t3-dist")
	if err := os.MkdirAll(frontendDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontendDir, "index.html"), []byte("<!doctype html><html><body><div id=\"cli-custom\"></div></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. enable rejects invalid/nonexistent --frontend-dir before mutating client.toml.
	installCalls := 0
	fakeInstall := func(_ context.Context, _ string) error {
		installCalls++
		return nil
	}
	var out bytes.Buffer
	if err := runT3OverlayEnableWith(context.Background(), paths, []string{"--frontend-dir", filepath.Join(home, "does-not-exist")}, &out, fakeInstall); err == nil {
		t.Fatal("expected error for nonexistent --frontend-dir")
	}
	if installCalls != 0 {
		t.Fatalf("expected 0 install calls on validation failure, got %d", installCalls)
	}

	// 2. enable --frontend-dir persists [t3].overlay_frontend_dir and invokes service install/restart.
	port := reserveLoopbackPort(t)
	out.Reset()
	if err := runT3OverlayEnableWith(context.Background(), paths, []string{"--port", fmt.Sprintf("%d", port), "--frontend-dir", frontendDir}, &out, fakeInstall); err != nil {
		t.Fatalf("enable --frontend-dir failed: %v", err)
	}
	if installCalls != 1 {
		t.Fatalf("expected 1 install/restart call, got %d", installCalls)
	}
	t3Cfg, err := LoadT3Config(paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !t3Cfg.Overlay || t3Cfg.OverlayPort != port || t3Cfg.OverlayFrontendDir != frontendDir {
		t.Fatalf("unexpected persisted T3Config: %+v", t3Cfg)
	}

	// 3. status (human + JSON) surfaces frontend_dir.
	out.Reset()
	if stErr := runT3OverlayCLI(context.Background(), paths, []string{"status"}, &out); stErr != nil {
		t.Fatalf("status failed: %v", stErr)
	}
	if !strings.Contains(out.String(), "frontend_dir="+frontendDir) {
		t.Fatalf("expected frontend_dir in human status, got %q", out.String())
	}

	out.Reset()
	if stErr := runT3OverlayCLI(context.Background(), paths, []string{"status", "--json"}, &out); stErr != nil {
		t.Fatalf("status --json failed: %v", stErr)
	}
	var statusObj map[string]any
	if uErr := json.Unmarshal(out.Bytes(), &statusObj); uErr != nil {
		t.Fatalf("invalid status JSON: %v", uErr)
	}
	if statusObj["frontend_dir"] != frontendDir {
		t.Fatalf("status --json frontend_dir = %v, want %q", statusObj["frontend_dir"], frontendDir)
	}

	// 4. serve --frontend-dir ... --port ... serves custom index.html with overlay.js injected.
	servePort := reserveLoopbackPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	var serveOut bytes.Buffer
	go func() {
		errCh <- runT3OverlayCLI(ctx, paths, []string{"serve", "--frontend-dir=" + frontendDir, "--port", fmt.Sprintf("%d", servePort)}, &serveOut)
	}()
	deadline := time.Now().Add(3 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if dialLoopbackPort(ctx, servePort) {
			ready = true
			break
		}
		select {
		case runErr := <-errCh:
			t.Fatalf("serve exited early: %v", runErr)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("serve did not listen on 127.0.0.1:%d", servePort)
	}
	req, reqErr := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", servePort), nil)
	if reqErr != nil {
		t.Fatal(reqErr)
	}
	req.Header.Set("Accept", "text/html")
	resp, doErr := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if doErr != nil {
		t.Fatalf("GET / from serve failed: %v", doErr)
	}
	body, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "cli-custom") || !strings.Contains(string(body), overlay.OverlayScriptPath) {
		t.Fatalf("unexpected serve GET / response: status=%d body=%q", resp.StatusCode, string(body))
	}
	cancel()
	if shutErr := <-errCh; shutErr != nil {
		t.Fatalf("serve shutdown error: %v", shutErr)
	}

	// 5. serve fails fast if frontend dir is missing index.html.
	emptyDir := filepath.Join(home, "empty-dist")
	if mkErr := os.MkdirAll(emptyDir, 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}
	if srvErr := runT3OverlayCLI(context.Background(), paths, []string{"--frontend-dir", emptyDir, "--port", fmt.Sprintf("%d", reserveLoopbackPort(t))}, &out); srvErr == nil {
		t.Fatal("expected serve to fail fast when index.html is missing")
	}

	// 6. enable --frontend-dir="" clears overlay_frontend_dir back to stock UI and restarts service.
	out.Reset()
	if clrErr := runT3OverlayEnableWith(context.Background(), paths, []string{"--frontend-dir="}, &out, fakeInstall); clrErr != nil {
		t.Fatalf("enable --frontend-dir= failed: %v", clrErr)
	}
	if installCalls != 2 {
		t.Fatalf("expected 2 install/restart calls after clearing frontend dir, got %d", installCalls)
	}
	t3Cfg, err = LoadT3Config(paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if t3Cfg.OverlayFrontendDir != "" {
		t.Fatalf("expected OverlayFrontendDir cleared, got %q", t3Cfg.OverlayFrontendDir)
	}
	out.Reset()
	if stErr := runT3OverlayCLI(context.Background(), paths, []string{"status", "--json"}, &out); stErr != nil {
		t.Fatalf("status --json after clear failed: %v", stErr)
	}
	statusObj = nil
	if uErr := json.Unmarshal(out.Bytes(), &statusObj); uErr != nil {
		t.Fatal(uErr)
	}
	if _, exists := statusObj["frontend_dir"]; exists {
		t.Fatalf("expected frontend_dir omitted from JSON when cleared, got %v", statusObj["frontend_dir"])
	}
}

func TestRunOverlayInDaemonAppliesAndSkipsInvalidFrontendDir(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	frontendDir := filepath.Join(home, "daemon-dist")
	if err := os.MkdirAll(frontendDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontendDir, "index.html"), []byte("<!doctype html><html><body><div id=\"daemon-custom\"></div></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Valid overlay_frontend_dir serves custom index.html inside daemon overlay.
	port := reserveLoopbackPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var errBuf bytes.Buffer
	go func() {
		defer close(done)
		runOverlayInDaemon(ctx, paths, T3Config{
			Overlay:            true,
			OverlayPort:        port,
			OverlayFrontendDir: "~/daemon-dist",
		}, &errBuf)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if dialLoopbackPort(ctx, port) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html")
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("daemon overlay GET / failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	<-done
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "daemon-custom") {
		t.Fatalf("expected custom daemon frontend, got status=%d body=%q", resp.StatusCode, string(body))
	}
	if errBuf.Len() != 0 {
		t.Fatalf("unexpected daemon overlay warning: %q", errBuf.String())
	}

	// Invalid overlay_frontend_dir logs warning and keeps serving without crashing.
	port2 := reserveLoopbackPort(t)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	var errBuf2 bytes.Buffer
	go func() {
		defer close(done2)
		runOverlayInDaemon(ctx2, paths, T3Config{
			Overlay:            true,
			OverlayPort:        port2,
			OverlayFrontendDir: filepath.Join(home, "missing-dist"),
		}, &errBuf2)
	}()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if dialLoopbackPort(ctx2, port2) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel2()
	<-done2
	if !strings.Contains(errBuf2.String(), "ignoring overlay_frontend_dir") {
		t.Fatalf("expected daemon warning for invalid overlay_frontend_dir, got %q", errBuf2.String())
	}
}
