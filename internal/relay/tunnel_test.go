//go:build unix

package relay

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTunnelStatusTelemetryRelayLifecycleAndAuthRejection(t *testing.T) {
	const goodToken = "relay-super-secret-token-abcdef0123456789" // #nosec G101 -- synthetic test token
	const badToken = "relay-wrong-secret-token-9876543210fedcba"  // #nosec G101 -- synthetic test token

	tokens, err := NewTokenStore(map[string]string{
		"alice": HashTokenHex(goodToken),
	})
	if err != nil {
		t.Fatalf("NewTokenStore: %v", err)
	}
	relayCfg, err := NewConfig("hub.example.test", tokens)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	relayCfg.PingInterval = 200 * time.Millisecond
	relayCfg.PongTimeout = 2 * time.Second

	var lc net.ListenConfig
	relayLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen relay: %v", err)
	}
	relayBase := "http://" + relayLn.Addr().String()
	relayURL, err := url.Parse(relayBase)
	if err != nil {
		t.Fatalf("parse relayBase: %v", err)
	}

	relayCtx, relayCancel := context.WithCancel(context.Background())
	relaySrv := NewServer(relayCfg)
	relayDone := make(chan error, 1)
	go func() {
		relayDone <- relaySrv.Serve(relayCtx, relayLn)
	}()
	t.Cleanup(func() {
		relayCancel()
		if sErr := <-relayDone; sErr != nil {
			t.Errorf("relay Serve: %v", sErr)
		}
	})

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		mustWriteString(w, "hello-over-relay")
	}))
	t.Cleanup(backend.Close)
	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatalf("parse backend URL: %v", err)
	}

	// 1. Valid relay token transitions connecting -> connected -> stopped.
	tok, err := AdoptTunnelTokenBytes([]byte(goodToken))
	if err != nil {
		t.Fatalf("AdoptTunnelTokenBytes: %v", err)
	}
	pt := &PreparedTunnel{
		Provider:  ProviderRelay,
		RelayURL:  relayURL,
		Subdomain: "alice",
		Token:     tok,
	}
	t.Cleanup(pt.Close)

	var (
		mu          sync.Mutex
		events      []TunnelEvent
		connectedCh = make(chan struct{})
		stoppedCh   = make(chan struct{})
		connOnce    sync.Once
		stopOnce    sync.Once
	)
	tunCtx, tunCancel := context.WithCancel(context.Background())
	done := pt.StartWithObserver(tunCtx, backendURL.Host, func(ev TunnelEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
		if ev.State == TunnelStateConnected {
			connOnce.Do(func() { close(connectedCh) })
		}
		if ev.State == TunnelStateStopped {
			stopOnce.Do(func() { close(stoppedCh) })
		}
	})

	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for relay tunnel connected event")
	}

	// Verify real HTTP traffic passes through the relay to the loopback backend.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, relayBase+"/ping", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Host = "alice.hub.example.test"
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET via relay: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatalf("close resp body: %v", closeErr)
	}
	if readErr != nil || resp.StatusCode != http.StatusOK || string(body) != "hello-over-relay" {
		t.Fatalf("relay response = (%d, %q, %v), want (200, hello-over-relay, nil)", resp.StatusCode, string(body), readErr)
	}

	tunCancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("relay tunnel did not exit after cancel")
	}
	select {
	case <-stoppedCh:
	case <-time.After(time.Second):
		t.Fatal("expected TunnelStateStopped event on cancel")
	}

	mu.Lock()
	sawConnecting := false
	sawConnected := false
	for _, ev := range events {
		if ev.State == TunnelStateConnecting {
			sawConnecting = true
		}
		if ev.State == TunnelStateConnected && !ev.ConnectedAt.IsZero() && ev.Err == "" {
			sawConnected = true
		}
		if strings.Contains(ev.Err, goodToken) {
			t.Fatalf("tunnel event leaked raw token: %+v", ev)
		}
	}
	mu.Unlock()
	if !sawConnecting || !sawConnected {
		t.Fatalf("missing expected relay states: connecting=%v connected=%v", sawConnecting, sawConnected)
	}

	// 2. Rejected token transitions to TunnelStateError with sanitized error (no token leak).
	badTok, err := AdoptTunnelTokenBytes([]byte(badToken))
	if err != nil {
		t.Fatalf("AdoptTunnelTokenBytes(bad): %v", err)
	}
	badPT := &PreparedTunnel{
		Provider:  ProviderRelay,
		RelayURL:  relayURL,
		Subdomain: "alice",
		Token:     badTok,
	}
	t.Cleanup(badPT.Close)

	errCh := make(chan TunnelEvent, 4)
	badCtx, badCancel := context.WithCancel(context.Background())
	badDone := badPT.StartWithObserver(badCtx, backendURL.Host, func(ev TunnelEvent) {
		if ev.State == TunnelStateError {
			select {
			case errCh <- ev:
			default:
			}
		}
	})

	select {
	case ev := <-errCh:
		if ev.Err == "" {
			t.Fatal("expected sanitized error message on auth rejection")
		}
		if strings.Contains(ev.Err, badToken) || strings.Contains(ev.Err, goodToken) {
			t.Fatalf("auth rejection error leaked secret token: %q", ev.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth rejection error event")
	}
	badCancel()
	select {
	case <-badDone:
	case <-time.After(3 * time.Second):
		t.Fatal("rejected relay tunnel did not exit after cancel")
	}
}

func TestTunnelStatusTelemetryCloudflaredLifecycleAndRedaction(t *testing.T) {
	tmp := t.TempDir()
	const secretTok = "cf-secret-token-value-998877665544332211"

	// 1. Healthy fake cloudflared logs connection registration, then exits cleanly on SIGTERM.
	okScript := filepath.Join(tmp, "fake-cloudflared-ok.sh")
	scriptBody := "#!/bin/sh\n" +
		"trap 'exit 0' TERM INT\n" +
		"echo 'INF Registered tunnel connection connIndex=0'\n" +
		"sleep 30 &\n" +
		"wait $!\n"
	if err := os.WriteFile(okScript, []byte(scriptBody), 0o700); err != nil { // #nosec G306 -- test executable script
		t.Fatalf("write okScript: %v", err)
	}
	t.Setenv("MIXTAPE_CLOUDFLARED", okScript)

	found, resolved := DetectCloudflared()
	if !found || resolved == "" {
		t.Fatalf("DetectCloudflared() = (%v, %q), want found", found, resolved)
	}

	tok, err := AdoptTunnelTokenBytes([]byte(secretTok))
	if err != nil {
		t.Fatalf("AdoptTunnelTokenBytes: %v", err)
	}
	pt := &PreparedTunnel{
		Provider: ProviderCloudflare,
		Binary:   okScript,
		Token:    tok,
	}
	t.Cleanup(pt.Close)

	connectedCh := make(chan TunnelEvent, 2)
	stoppedCh := make(chan struct{}, 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := pt.StartWithObserver(ctx, "127.0.0.1:7443", func(ev TunnelEvent) {
		switch ev.State {
		case TunnelStateConnected:
			select {
			case connectedCh <- ev:
			default:
			}
		case TunnelStateStopped:
			select {
			case stoppedCh <- struct{}{}:
			default:
			}
		case TunnelStateConnecting, TunnelStateReconnecting, TunnelStateError:
		}
	})

	select {
	case ev := <-connectedCh:
		if ev.ConnectedAt.IsZero() {
			t.Fatal("expected non-zero ConnectedAt for cloudflared")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cloudflared connected event")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cloudflared supervisor did not stop after cancel")
	}
	select {
	case <-stoppedCh:
	case <-time.After(time.Second):
		t.Fatal("expected stopped event for cloudflared")
	}

	// 2. Failing fake cloudflared that tries to echo $TUNNEL_TOKEN + stack trace must be scrubbed.
	failScript := filepath.Join(tmp, "fake-cloudflared-fail.sh")
	failBody := "#!/bin/sh\n" +
		"echo 'goroutine 1 [running]:'\n" +
		"echo '/src/cloudflared/main.go:42 +0x1a'\n" +
		"echo \"ERR auth failed for TUNNEL_TOKEN=$TUNNEL_TOKEN Bearer $TUNNEL_TOKEN\"\n" +
		"exit 1\n"
	if wErr := os.WriteFile(failScript, []byte(failBody), 0o700); wErr != nil { // #nosec G306 -- test executable script
		t.Fatalf("write failScript: %v", wErr)
	}
	tok2, err := AdoptTunnelTokenBytes([]byte(secretTok))
	if err != nil {
		t.Fatalf("AdoptTunnelTokenBytes: %v", err)
	}
	ptFail := &PreparedTunnel{
		Provider: ProviderCloudflare,
		Binary:   failScript,
		Token:    tok2,
	}
	t.Cleanup(ptFail.Close)

	errCh := make(chan TunnelEvent, 4)
	failCtx, failCancel := context.WithCancel(context.Background())
	failDone := ptFail.StartWithObserver(failCtx, "127.0.0.1:7443", func(ev TunnelEvent) {
		if ev.State == TunnelStateError {
			select {
			case errCh <- ev:
			default:
			}
		}
	})

	select {
	case ev := <-errCh:
		if ev.Err == "" {
			t.Fatal("expected non-empty sanitized error")
		}
		if strings.Contains(ev.Err, secretTok) {
			t.Fatalf("LastError leaked raw TUNNEL_TOKEN: %q", ev.Err)
		}
		if strings.Contains(ev.Err, "goroutine ") || strings.Contains(ev.Err, ".go:42") {
			t.Fatalf("LastError leaked internal stack trace: %q", ev.Err)
		}
		if !strings.Contains(ev.Err, "<redacted>") {
			t.Fatalf("expected <redacted> marker in scrubbed error, got %q", ev.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cloudflared error event")
	}
	failCancel()
	select {
	case <-failDone:
	case <-time.After(3 * time.Second):
		t.Fatal("failing cloudflared supervisor did not stop cleanly")
	}
}

func TestValidateTunnelTokenBytesAndParsePublicURL(t *testing.T) {
	badBuf := []byte("bad\ntoken")
	if _, err := AdoptTunnelTokenBytes(badBuf); err == nil {
		t.Fatal("expected control-char token rejection")
	}
	if !bytes.Equal(badBuf, make([]byte, len(badBuf))) {
		t.Fatal("expected failed AdoptTunnelTokenBytes to wipe input buffer")
	}

	if err := ValidateTunnelTokenBytes(nil); err == nil {
		t.Fatal("expected empty token rejection")
	}
	if err := ValidateTunnelTokenBytes([]byte{0xff, 0xfe}); err == nil {
		t.Fatal("expected invalid UTF-8 token rejection")
	}

	// TOML parser accepts optional public_url in [tunnel] and still rejects plaintext token.
	cfCfg, err := ParseTunnelConfigTOML([]byte(`
[tunnel]
provider = "cloudflare"
public_url = "https://hub.example.test"
token_file = "/tmp/tunnel.token"
`))
	if err != nil {
		t.Fatalf("ParseTunnelConfigTOML(cloudflare with public_url): %v", err)
	}
	if cfCfg.PublicURL != "https://hub.example.test" || StatusProviderName(cfCfg.Provider) != "cloudflared" {
		t.Fatalf("unexpected cfCfg=%+v", cfCfg)
	}

	relayCfg, err := ParseTunnelConfigTOML([]byte(`
[tunnel]
provider = "relay"
public_url = "https://alice.hub.example.test"
relay_url = "https://relay.example.test"
subdomain = "alice"
token_file = "/tmp/tunnel.token"
`))
	if err != nil {
		t.Fatalf("ParseTunnelConfigTOML(relay with public_url): %v", err)
	}
	if relayCfg.PublicURL != "https://alice.hub.example.test" || StatusProviderName(relayCfg.Provider) != "relay" {
		t.Fatalf("unexpected relayCfg=%+v", relayCfg)
	}

	if _, err := ParseTunnelConfigTOML([]byte("[tunnel]\nprovider = \"cloudflare\"\ntoken = \"plaintext\"\n")); err == nil {
		t.Fatal("expected plaintext token in [tunnel] to be rejected")
	}
}
