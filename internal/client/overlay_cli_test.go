//go:build unix

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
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
