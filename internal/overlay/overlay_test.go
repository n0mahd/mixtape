//go:build unix

package overlay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/webviews"
)

type t3OverlayParityVector struct {
	SeedHex       string `json:"seed_hex"`
	SPKIDERB64URL string `json:"spki_der_b64url"`
	Fingerprint   string `json:"fingerprint"`
	Challenge     string `json:"challenge"`
	Instance      string `json:"instance"`
	Handshake     struct {
		PayloadUTF8     string `json:"payload_utf8"`
		SignatureB64URL string `json:"signature_b64url"`
	} `json:"handshake"`
	Response struct {
		URL             string `json:"url"`
		Status          uint16 `json:"status"`
		ContentType     string `json:"content_type"`
		BodyUTF8        string `json:"body_utf8"`
		BodySHA256Hex   string `json:"body_sha256_hex"`
		PayloadUTF8     string `json:"payload_utf8"`
		SignatureB64URL string `json:"signature_b64url"`
	} `json:"response"`
	NegativeCases struct {
		TamperedPayloadUTF8    string `json:"tampered_payload_utf8"`
		FlippedSignatureB64URL string `json:"flipped_signature_b64url"`
		WrongPrefixSPKIB64URL  string `json:"wrong_prefix_spki_b64url"`
	} `json:"negative_cases"`
}

func TestMLDSA44ParityAndEndToEndSignedHTTPProxy(t *testing.T) {
	vecBytes, err := os.ReadFile("../../testdata/go-parity/t3_overlay.json")
	if err != nil {
		t.Fatalf("read parity vector: %v", err)
	}
	var vec t3OverlayParityVector
	if unmarshalErr := json.Unmarshal(vecBytes, &vec); unmarshalErr != nil {
		t.Fatalf("parse parity vector: %v", unmarshalErr)
	}
	seed, err := hex.DecodeString(vec.SeedHex)
	if err != nil {
		t.Fatalf("decode seed: %v", err)
	}

	id, err := NewIdentityFromSeedWithInstance(seed, vec.Instance)
	if err != nil {
		t.Fatalf("NewIdentityFromSeedWithInstance: %v", err)
	}
	defer id.Zero()

	if id.PublicKeyB64URL() != vec.SPKIDERB64URL {
		t.Fatal("SPKI DER base64url mismatch vs Rust parity vector")
	}
	if id.Fingerprint() != vec.Fingerprint {
		t.Fatalf("fingerprint = %q, want %q", id.Fingerprint(), vec.Fingerprint)
	}

	// Verify exact deterministic signatures match Rust vector byte-for-byte.
	hsSig, err := id.SignHandshake(vec.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	if hsSig != vec.Handshake.SignatureB64URL {
		t.Fatal("handshake signature does not match Rust parity vector byte-for-byte")
	}
	if !crypto.VerifyT3OverlayProof(vec.SPKIDERB64URL, []byte(vec.Handshake.PayloadUTF8), hsSig) {
		t.Fatal("VerifyT3OverlayProof failed on handshake")
	}
	if crypto.VerifyT3OverlayProof(vec.SPKIDERB64URL, []byte(vec.NegativeCases.TamperedPayloadUTF8), hsSig) {
		t.Fatal("tampered payload must fail verification")
	}
	if crypto.VerifyT3OverlayProof(vec.SPKIDERB64URL, []byte(vec.Handshake.PayloadUTF8), vec.NegativeCases.FlippedSignatureB64URL) {
		t.Fatal("flipped signature must fail verification")
	}
	if crypto.VerifyT3OverlayProof(vec.NegativeCases.WrongPrefixSPKIB64URL, []byte(vec.Handshake.PayloadUTF8), hsSig) {
		t.Fatal("wrong SPKI prefix must fail verification")
	}

	// Start a mock stock T3 upstream serving the exact parity vector body (no </body> so no injection changes digest).
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", vec.Response.ContentType)
			w.WriteHeader(int(vec.Response.Status))
			if _, wErr := io.WriteString(w, vec.Response.BodyUTF8); wErr != nil {
				t.Errorf("write upstream body: %v", wErr)
			}
		case "/app":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'nonce-N0nc3Val'")
			if _, wErr := io.WriteString(w, "<!doctype html><html><body><div id=\"root\"></div></body></html>"); wErr != nil {
				t.Errorf("write app html: %v", wErr)
			}
		case "/gzipped":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Encoding", "gzip")
			if _, wErr := w.Write([]byte{0x1f, 0x8b, 0x08}); wErr != nil {
				t.Errorf("write gzipped: %v", wErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstreamSrv.Close()

	// Serve overlay via ServeWithSession on an ephemeral loopback port.
	tmp := t.TempDir()
	paths := NewPaths(tmp)
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("expected TCPAddr")
	}
	port := uint16(tcpAddr.Port) //nolint:gosec

	state := NewStateWithParts(paths, id, NewFixedUpstream(upstreamSrv.URL, port), port)
	state.Heartbeat = 50 * time.Millisecond
	state.StartupRetryBudget = 200 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- state.ServeWithSession(ctx, ln)
	}()

	// Wait briefly for overlay-session.json to appear.
	var sess Session
	for range 50 {
		if s, sErr := ReadSession(paths); sErr == nil {
			sess = s
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sess.Port != port || !sameSecret(sess.Token.Bytes(), id.APIToken().Bytes()) {
		t.Fatalf("overlay-session.json mismatch: %+v", sess)
	}

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	httpClient := &http.Client{Timeout: 5 * time.Second}

	// 1. Handshake SSE endpoint returns exact parity proof and streams `: connected`.
	watchCtx, watchCancel := context.WithCancel(context.Background())
	watchReq, err := http.NewRequestWithContext(watchCtx, http.MethodGet, baseURL+DesktopFrontendWatchPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	watchReq.Header.Set(DesktopFrontendHeader, vec.Challenge)
	watchResp, err := httpClient.Do(watchReq)
	if err != nil {
		t.Fatalf("watch request failed: %v", err)
	}
	if watchResp.StatusCode != http.StatusOK {
		t.Fatalf("watch status = %d", watchResp.StatusCode)
	}
	if gotKey := watchResp.Header.Get(DesktopFrontendKey); gotKey != vec.SPKIDERB64URL {
		t.Fatalf("watch key mismatch")
	}
	if gotInst := watchResp.Header.Get(DesktopFrontendHeader); gotInst != vec.Instance {
		t.Fatalf("watch instance = %q, want %q", gotInst, vec.Instance)
	}
	if gotProof := watchResp.Header.Get(DesktopFrontendProof); gotProof != vec.Handshake.SignatureB64URL {
		t.Fatalf("watch proof mismatch vs Rust parity vector")
	}
	br := bufio.NewReader(watchResp.Body)
	firstLine, err := br.ReadString('\n')
	if err != nil || firstLine != ": connected\n" {
		t.Fatalf("expected ': connected\\n', got (%q, %v)", firstLine, err)
	}
	watchCancel()
	if closeErr := watchResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}

	// 2. Proxied GET /?tab=skills&view=compact matches parity vector response signature byte-for-byte.
	// Note: vec.Response.BodyUTF8 has </body>, wait: check if it has </body>!
	// If it has </body>, overlay injects script, so let's verify signature against the ACTUAL returned body!
	respReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+vec.Response.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	respReq.Header.Set(DesktopFrontendHeader, vec.Challenge)
	proxiedResp, err := httpClient.Do(respReq)
	if err != nil {
		t.Fatal(err)
	}
	proxiedBody, err := io.ReadAll(proxiedResp.Body)
	if closeErr := proxiedResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if proxiedResp.StatusCode != http.StatusOK {
		t.Fatalf("proxied status = %d", proxiedResp.StatusCode)
	}
	if !strings.Contains(string(proxiedBody), `<script type="module" src="/__mixtape__/overlay.js"></script>`) {
		t.Fatalf("expected overlay.js script tag injected into HTML: %s", string(proxiedBody))
	}
	proofHdr := proxiedResp.Header.Get(DesktopFrontendProof)
	payload, err := crypto.T3ResponseProofPayload(
		vec.Challenge, vec.Instance, vec.Response.URL,
		http.StatusOK, proxiedResp.Header.Get("Content-Type"), crypto.SHA256Hex(proxiedBody),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !crypto.VerifyT3OverlayProof(vec.SPKIDERB64URL, payload, proofHdr) {
		t.Fatal("proxied response ML-DSA-44 proof failed verification")
	}

	// Also verify SignResponse directly on raw vec.Response.BodyUTF8 matches Rust parity vector byte-for-byte!
	exactRespSig, err := id.SignResponse(vec.Challenge, vec.Response.URL, vec.Response.Status, vec.Response.ContentType, []byte(vec.Response.BodyUTF8))
	if err != nil {
		t.Fatal(err)
	}
	if exactRespSig != vec.Response.SignatureB64URL {
		t.Fatal("SignResponse signature does not match Rust parity vector byte-for-byte")
	}

	// 3. CSP nonce is preserved without weakening CSP, and matching nonce is added to injected script tag.
	appReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+"/app", nil)
	if err != nil {
		t.Fatal(err)
	}
	appResp, err := httpClient.Do(appReq)
	if err != nil {
		t.Fatal(err)
	}
	appBody, err := io.ReadAll(appResp.Body)
	if closeErr := appResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if gotCSP := appResp.Header.Get("Content-Security-Policy"); gotCSP != "default-src 'self'; script-src 'nonce-N0nc3Val'" {
		t.Fatalf("CSP altered or dropped: %q", gotCSP)
	}
	if !strings.Contains(string(appBody), `<script type="module" nonce="N0nc3Val" src="/__mixtape__/overlay.js"></script>`) {
		t.Fatalf("expected nonce-matched script tag, got: %s", string(appBody))
	}

	// 4. Fail-closed on unexpected Content-Encoding: gzip -> 502.
	gzReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+"/gzipped", nil)
	if err != nil {
		t.Fatal(err)
	}
	gzResp, err := httpClient.Do(gzReq)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := gzResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if gzResp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 for unexpected Content-Encoding, got %d", gzResp.StatusCode)
	}

	// 5. Overlay assets reject cross-site fetch, accept same-origin, and embed ephemeral token.
	crossReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+OverlayScriptPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	crossReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossResp, err := httpClient.Do(crossReq)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := crossResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site overlay.js must return 403, got %d", crossResp.StatusCode)
	}

	sameReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+OverlayScriptPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	sameReq.Header.Set("Sec-Fetch-Site", "same-origin")
	sameResp, err := httpClient.Do(sameReq)
	if err != nil {
		t.Fatal(err)
	}
	jsBytes, err := io.ReadAll(sameResp.Body)
	if closeErr := sameResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if sameResp.StatusCode != http.StatusOK || !strings.Contains(string(jsBytes), id.APIToken().Expose()) {
		t.Fatalf("same-origin overlay.js failed: status=%d", sameResp.StatusCode)
	}

	// Graceful shutdown removes overlay-session.json cleanly.
	cancel()
	if shutErr := <-doneCh; shutErr != nil {
		t.Fatalf("ServeWithSession shutdown error: %v", shutErr)
	}
	if _, statErr := os.Stat(SessionPath(paths)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected overlay-session.json removed on shutdown, got %v", statErr)
	}
}

func TestWebSocketHijackProxyBidirectionalAndCSWSHGate(t *testing.T) {
	// Spin up a raw loopback TCP server implementing an HTTP/1.1 101 WebSocket echo server.
	upLn, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(upLn)

	var upWG sync.WaitGroup
	upWG.Add(1)
	go func() {
		defer upWG.Done()
		for {
			conn, accErr := upLn.Accept()
			if accErr != nil {
				return
			}
			upWG.Add(1)
			go func(c net.Conn) {
				defer upWG.Done()
				defer closeQuietly(c)
				br := bufio.NewReader(c)
				req, rErr := http.ReadRequest(br)
				if rErr != nil {
					return
				}
				if req.URL.Path != "/ws/live" || !strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
					if _, wErr := io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"); wErr != nil {
						_ = wErr
					}
					return
				}
				if _, wErr := io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: fake-accept\r\n\r\n"); wErr != nil {
					return
				}
				// Echo payload back until EOF.
				if _, cErr := io.Copy(c, br); cErr != nil {
					_ = cErr
				}
			}(conn)
		}
	}()

	tmp := t.TempDir()
	paths := NewPaths(tmp)
	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		t.Fatal(err)
	}
	defer id.Zero()

	ovLn, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ovTCPAddr, okAddr := ovLn.Addr().(*net.TCPAddr)
	if !okAddr {
		t.Fatal("expected TCPAddr")
	}
	ovPort := uint16(ovTCPAddr.Port) //nolint:gosec
	state := NewStateWithParts(paths, id, NewFixedUpstream("http://"+upLn.Addr().String(), ovPort), ovPort)

	ctx, cancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- state.ServeWithSession(ctx, ovLn)
	}()

	// Wait until overlay accepts connections.
	time.Sleep(25 * time.Millisecond)

	// 1. Cross-site Origin must be rejected (403) before dialing upstream (CSWSH protection).
	badConn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "tcp", ovLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, wErr := fmt.Fprintf(badConn, "GET /ws/live HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nOrigin: https://evil.example\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", ovPort); wErr != nil {
		t.Fatal(wErr)
	}
	badResp, err := http.ReadResponse(bufio.NewReader(badConn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := badResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	closeQuietly(badConn)
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin WS upgrade, got %d", badResp.StatusCode)
	}

	// 2. Internal /__mixtape__ path rejected (404).
	intConn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "tcp", ovLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, wErr := fmt.Fprintf(intConn, "GET /__mixtape__/ws HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nOrigin: %s\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", ovPort, T3DesktopOrigin); wErr != nil {
		t.Fatal(wErr)
	}
	intResp, err := http.ReadResponse(bufio.NewReader(intConn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := intResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	closeQuietly(intConn)
	if intResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for internal WS path, got %d", intResp.StatusCode)
	}

	// 3. Valid WebSocket upgrade echoes bidirectionally and closes cleanly with zero goroutine leak.
	beforeGoroutines := runtime.NumGoroutine()
	wsConn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "tcp", ovLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, wErr := fmt.Fprintf(wsConn, "GET /ws/live HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nOrigin: %s\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", ovPort, T3DesktopOrigin); wErr != nil {
		t.Fatal(wErr)
	}
	wsReader := bufio.NewReader(wsConn)
	wsResp, err := http.ReadResponse(wsReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := wsResp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if wsResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 Switching Protocols, got %d", wsResp.StatusCode)
	}
	msg := "hello-over-hijacked-ws-stream!"
	if _, writeErr := io.WriteString(wsConn, msg); writeErr != nil {
		t.Fatal(writeErr)
	}
	// Signal client EOF write-half so echo server finishes cleanly.
	if tc, okTC := wsConn.(*net.TCPConn); okTC {
		if cwErr := tc.CloseWrite(); cwErr != nil {
			t.Fatal(cwErr)
		}
	}
	echoed, err := io.ReadAll(wsReader)
	if err != nil {
		t.Fatal(err)
	}
	closeQuietly(wsConn)
	if string(echoed) != msg {
		t.Fatalf("echoed = %q, want %q", string(echoed), msg)
	}

	// Allow proxy goroutines to exit and check goroutine count stays bounded.
	time.Sleep(50 * time.Millisecond)
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > beforeGoroutines+2 {
		t.Fatalf("possible goroutine leak after WS close: before=%d after=%d", beforeGoroutines, afterGoroutines)
	}

	cancel()
	if shutErr := <-srvDone; shutErr != nil {
		t.Fatalf("shutdown err: %v", shutErr)
	}
	closeQuietly(upLn)
	upWG.Wait()
}

func TestUpstreamValidationAndReloadSecurity(t *testing.T) {
	for _, tc := range [][2]string{
		{"http://127.0.0.1:3773/", "http://127.0.0.1:3773"},
		{"http://127.0.0.2:3773", "http://127.0.0.2:3773"},
		{"http://localhost:3773", "http://127.0.0.1:3773"},
		{"http://LOCALHOST:3773", "http://127.0.0.1:3773"},
		{"http://[::1]:3773", "http://[::1]:3773"},
	} {
		got, err := ValidateOrigin(tc[0], 47391)
		if err != nil || got != tc[1] {
			t.Fatalf("ValidateOrigin(%q) = (%q, %v), want (%q, nil)", tc[0], got, err, tc[1])
		}
	}
	for _, bad := range []string{
		"http://127.0.0.1:47391",
		"http://example.com:3773",
		"http://localhost.localdomain:3773",
		"https://127.0.0.1:3773",
		"http://127.0.0.1:0",
		"http://127.0.0.1:3773/extra",
		"http://user@127.0.0.1:3773",
		"http://127.0.0.1:3773?q=1",
		"http://127.0.0.1:3773#frag",
		"http://198.51.100.1:3773",
		"http://0.0.0.0:3773",
		"http://[::]:3773",
		"http://[::ffff:0.0.0.0]:3773",
		"http://224.0.0.1:3773",
		"http://[ff02::1]:3773",
		"http://255.255.255.255:3773",
		"http://[127.0.0.1]:3773",
		"http://[fe80::1%eth0]:3773",
	} {
		if got, err := ValidateOrigin(bad, 47391); err == nil {
			t.Fatalf("expected SSRF/bad origin %q to fail, got %q", bad, got)
		}
	}

	localV4 := netip.MustParseAddr("100.64.1.2")
	got, err := validateOriginWith("http://100.64.1.2:3773/", 47391, func(ip netip.Addr) bool { return ip == localV4 })
	if err != nil || got != "http://100.64.1.2:3773" {
		t.Fatalf("local interface allow failed: (%q, %v)", got, err)
	}
	if _, errDeny := validateOriginWith("http://100.64.1.2:3773", 47391, func(netip.Addr) bool { return false }); errDeny == nil {
		t.Fatal("non-local IP must be rejected")
	}

	// Reload from server-runtime.json never leaks unrelated fields in errors.
	tmp := t.TempDir()
	rtFile := filepath.Join(tmp, "server-runtime.json")
	if err := os.WriteFile(rtFile, []byte(`{"origin":"http://127.0.0.1:3773","secretToken":"super-secret-value"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	up := NewUpstreamFromPath(rtFile, 47391)
	if orig, gErr := up.Get(); gErr != nil || orig != "http://127.0.0.1:3773" {
		t.Fatalf("Get() = (%q, %v)", orig, gErr)
	}
	if err := os.WriteFile(rtFile, []byte(`{"secret":"do-not-leak"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, rErr := up.Reload(); rErr == nil || strings.Contains(rErr.Error(), "do-not-leak") {
		t.Fatalf("corrupt JSON must fail without leaking raw content: %v", rErr)
	}
}

func TestValidateProxyPathNormalizationAndBlocking(t *testing.T) {
	for _, p := range []string{
		"/api", "/api/v1", "/API/v1", "/oauth/cb", "/.well-known/openid",
		"/ws", "/mcp/test", "/%61pi/threads", "/%77s",
		"/@t3code/desktop-frontend", "/__mixtape__/api/status",
		"/__mixtape__/board-preview/~1700000300.abc/att_1.html",
	} {
		if st := ValidateProxyPath(p); st != http.StatusNotFound {
			t.Fatalf("ValidateProxyPath(%q) = %d, want 404", p, st)
		}
	}
	for _, p := range []string{
		"/x/../api/threads", "//api/threads", "/./api/threads",
		"/%2e%2e/api/threads", "/foo%2fbar", `/foo\bar`, "/%zz",
	} {
		if st := ValidateProxyPath(p); st != http.StatusBadRequest {
			t.Fatalf("ValidateProxyPath(%q) = %d, want 400", p, st)
		}
	}
	for _, okPath := range []string{"/", "/index.html", "/threads/abc-123", "/assets/app.js", "/apiv2"} {
		if st := ValidateProxyPath(okPath); st != 0 {
			t.Fatalf("ValidateProxyPath(%q) = %d, want 0", okPath, st)
		}
	}
}

func TestAPIGateRoutesAndPreviewGrants(t *testing.T) {
	// Mock /gateway/mixtape MCP server.
	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gateway/mixtape" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		if decErr := json.NewDecoder(r.Body).Decode(&req); decErr != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		params, okP := req["params"].(map[string]any)
		if !okP {
			params = map[string]any{}
		}
		toolName, okName := params["name"].(string)
		if !okName {
			toolName = ""
		}
		var payload any
		switch toolName {
		case "mixtape_status":
			payload = map[string]any{
				"latest_update": 12,
				"counts": map[string]any{
					"skills":               map[string]any{"total": 2},
					"instructions":         1,
					"memory":               3,
					"hooks":                1,
					"mcp_servers":          map[string]any{"total": 2},
					"pending_review_items": map[string]any{"total": 0},
				},
			}
		case "list_review_items":
			payload = map[string]any{"hub": "hub", "count": 0, "items": []any{}, "next_step": nil}
		case "list_skills":
			payload = map[string]any{"skills": []any{map[string]any{"name": "demo"}}}
		case "read_artifact":
			payload = map[string]any{"slug": "demo-art", "title": "Demo"}
		case "list_artifact_comments":
			payload = map[string]any{"comments": []any{map[string]any{"id": "c1", "resolved": false}}}
		default:
			payload = map[string]any{"ok": true, "tool": toolName}
		}
		payloadBytes, mErr := json.Marshal(payload)
		if mErr != nil {
			t.Errorf("marshal payload: %v", mErr)
			return
		}
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": string(payloadBytes)}},
				"isError": false,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		if encErr := json.NewEncoder(w).Encode(resp); encErr != nil {
			t.Errorf("encode gw resp: %v", encErr)
		}
	}))
	defer gwSrv.Close()

	tmp := t.TempDir()
	paths := NewPaths(tmp)
	// Seed last-update.json with benign requires skips (must stay synced & absent from review).
	if err := saveLastUpdate(paths.LastUpdate, LastUpdate{
		Number: 12,
		At:     1_700_000_000,
		Problems: []string{
			"MCP server cua-driver isn't set up on this machine: a path it requires is missing",
			"skill apple-release skipped here: requires xcodebuild (not installed)",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed a board preview attachment.
	attDir := filepath.Join(tmp, ".t3", "userdata", "attachments")
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "att-html-01.html"), []byte("<h1>Safe Preview</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}

	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		t.Fatal(err)
	}
	defer id.Zero()

	const port uint16 = 47391
	state := NewStateWithParts(paths, id, NewFixedUpstream("http://127.0.0.1:1", port), port)
	state.GatewayOverride = &GatewayOverride{HubURL: gwSrv.URL, Token: NewSecretToken("atg_test_token")}
	state.DisableLocalSync = true
	fixedNow := time.Unix(1_700_000_000, 0).UTC()
	state.Now = func() time.Time { return fixedNow }
	handler := state.Handler()

	doReq := func(method, target string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != nil {
			rBody = bytes.NewReader(body)
		}
		req := httptest.NewRequestWithContext(context.Background(), method, "http://127.0.0.1:47391"+target, rBody)
		req.Host = "127.0.0.1:47391"
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	authHdr := map[string]string{
		"Origin":        T3DesktopOrigin,
		"Authorization": "Bearer " + id.APIToken().Expose(),
	}

	// 1. Security gate checks: wrong Host, wrong Origin, missing Bearer, valid PNA OPTIONS preflight.
	badHostReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://evil.com/__mixtape__/api/status", nil)
	badHostReq.Host = "evil.com"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, badHostReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong Host expected 403, got %d", rec.Code)
	}

	if r := doReq(http.MethodGet, "/__mixtape__/api/status", nil, map[string]string{"Origin": "https://evil.example", "Authorization": "Bearer " + id.APIToken().Expose()}); r.Code != http.StatusForbidden {
		t.Fatalf("wrong Origin expected 403, got %d", r.Code)
	}
	if r := doReq(http.MethodGet, "/__mixtape__/api/status", nil, map[string]string{"Origin": T3DesktopOrigin}); r.Code != http.StatusUnauthorized {
		t.Fatalf("missing Bearer expected 401, got %d", r.Code)
	}

	optRec := doReq(http.MethodOptions, "/__mixtape__/api/status", nil, map[string]string{
		"Origin":                                 T3DesktopOrigin,
		"Access-Control-Request-Method":          "GET",
		"Access-Control-Request-Private-Network": "true",
	})
	if optRec.Code != http.StatusNoContent ||
		optRec.Header().Get("Access-Control-Allow-Origin") != T3DesktopOrigin ||
		optRec.Header().Get("Access-Control-Allow-Private-Network") != "true" {
		t.Fatalf("unexpected OPTIONS response: code=%d hdrs=%v", optRec.Code, optRec.Header())
	}

	// 2. /status filters benign requires skips and stays "synced".
	stRec := doReq(http.MethodGet, "/__mixtape__/api/status", nil, authHdr)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status code = %d body=%s", stRec.Code, stRec.Body.String())
	}
	var stMap map[string]any
	if err := json.Unmarshal(stRec.Body.Bytes(), &stMap); err != nil {
		t.Fatal(err)
	}
	if stMap["state"] != "synced" {
		t.Fatalf("expected synced, got %v", stMap)
	}

	// 3. /skills, /artifacts/{slug} (merges comments), /mcp/secret-link validation, /sync.
	if r := doReq(http.MethodGet, "/__mixtape__/api/skills", nil, authHdr); r.Code != http.StatusOK {
		t.Fatalf("GET /skills = %d", r.Code)
	}
	artRec := doReq(http.MethodGet, "/__mixtape__/api/artifacts/demo-art", nil, authHdr)
	if artRec.Code != http.StatusOK || !strings.Contains(artRec.Body.String(), `"unresolved_comments":1`) {
		t.Fatalf("GET /artifacts/demo-art = %d %s", artRec.Code, artRec.Body.String())
	}
	if r := doReq(http.MethodPost, "/__mixtape__/api/mcp/secret-link", []byte(`{"key_name":"BAD KEY!"}`), authHdr); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid key_name expected 400, got %d", r.Code)
	}
	if r := doReq(http.MethodPost, "/__mixtape__/api/sync", nil, authHdr); r.Code != http.StatusOK {
		t.Fatalf("POST /sync = %d", r.Code)
	}

	// 4. /board/preview-grant/{file} -> /__mixtape__/board-preview/~{grant}/{file} enforces sandbox CSP & HMAC.
	grantRec := doReq(http.MethodGet, "/__mixtape__/api/board/preview-grant/att-html-01.html", nil, authHdr)
	if grantRec.Code != http.StatusOK {
		t.Fatalf("preview-grant = %d %s", grantRec.Code, grantRec.Body.String())
	}
	var grantResp struct {
		URL           string `json:"url"`
		ExpiresInSecs uint64 `json:"expires_in_secs"`
	}
	if err := json.Unmarshal(grantRec.Body.Bytes(), &grantResp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(grantResp.URL, "/__mixtape__/board-preview/~") {
		t.Fatalf("unexpected grant URL: %q", grantResp.URL)
	}

	prevRec := doReq(http.MethodGet, grantResp.URL, nil, nil)
	if prevRec.Code != http.StatusOK || prevRec.Body.String() != "<h1>Safe Preview</h1>" {
		t.Fatalf("granted preview = %d %q", prevRec.Code, prevRec.Body.String())
	}
	csp := prevRec.Header().Get("Content-Security-Policy")
	if csp != BoardPreviewCSP || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("unsafe preview CSP: %q", csp)
	}

	// Wrong file with same grant token is rejected (403).
	wrongFileURL := strings.Replace(grantResp.URL, "att-html-01.html", "att-html-02.html", 1)
	if r := doReq(http.MethodGet, wrongFileURL, nil, nil); r.Code != http.StatusForbidden {
		t.Fatalf("wrong file grant expected 403, got %d", r.Code)
	}

	// Expired grant is rejected (403).
	fixedNow = fixedNow.Add(BoardPreviewGrantTTLSecs*time.Second + time.Second)
	if r := doReq(http.MethodGet, grantResp.URL, nil, nil); r.Code != http.StatusForbidden {
		t.Fatalf("expired grant expected 403, got %d", r.Code)
	}

	// 5. /board/action enforces 32 KiB cap.
	oversized := bytes.Repeat([]byte("a"), MaxBoardActionBodyBytes+1)
	if r := doReq(http.MethodPost, "/__mixtape__/api/board/action", oversized, authHdr); r.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized board action expected 413, got %d", r.Code)
	}
}

func TestEmbeddedAssetsIntegrity(t *testing.T) {
	expected := []string{
		"overlay-core.js",
		"t3-overlay/overlay.js",
		"t3-overlay/alfa-slab-one.woff2",
		"t3-themes/mixtape.json",
		"herdr-themes/mixtape-light.json",
		"herdr-themes/mixtape-dark.json",
		"herdr-overlay/mod.json",
		"herdr-overlay/main.js",
		"herdr-look/layouts/mixtape.json",
		"herdr-look/mods/mixtape/kit.js",
		"herdr-look/mods/mixtape/main.js",
		"herdr-look/mods/mixtape/mark.svg",
		"herdr-look/mods/mixtape/mod.json",
		"herdr-look/mods/mixtape/pane.js",
		"herdr-look/mods/mixtape/preview.svg",
		"herdr-look/mods/mixtape/side.js",
		"herdr-look/mods/mixtape/sidebar.js",
		"herdr-look/mods/mixtape/tabs.js",
	}
	for _, rel := range expected {
		goPath := filepath.Join("assets", filepath.FromSlash(rel))
		//nolint:gosec // G304: test reads checked-in relative asset paths for integrity verification.
		goBytes, err := os.ReadFile(goPath)
		if err != nil {
			t.Fatalf("read Go asset %s: %v", goPath, err)
		}
		if len(goBytes) == 0 {
			t.Fatalf("asset %s is empty", rel)
		}
		switch filepath.Ext(rel) {
		case ".woff2":
			if !bytes.HasPrefix(goBytes, []byte("wOF2")) {
				t.Fatalf("font %s missing wOF2 header", rel)
			}
		case ".json":
			if !json.Valid(goBytes) {
				t.Fatalf("json asset %s is not valid JSON", rel)
			}
		case ".js":
			if !utf8.Valid(goBytes) {
				t.Fatalf("js asset %s is not valid UTF-8", rel)
			}
		case ".svg":
			if !strings.Contains(string(goBytes), "<svg") {
				t.Fatalf("svg asset %s missing <svg", rel)
			}
		}
	}

	if err := harness.ValidateThemeJSON(BuiltinT3DualThemeJSON); err != nil {
		t.Fatalf("BuiltinT3DualThemeJSON failed harness validation: %v", err)
	}
	const wantSHA = "9d80bf586b77958b25d47f2696b2faabfe6aea1cc625875b426db6c6896c2dbb"
	if got := crypto.SHA256Hex([]byte(BuiltinT3DualThemeJSON)); got != wantSHA {
		t.Fatalf("BuiltinT3DualThemeJSON sha256 = %s, want %s", got, wantSHA)
	}
}

func TestSecretRedactionValueReceivers(t *testing.T) {
	tmp := t.TempDir()
	paths := NewPaths(tmp)
	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		t.Fatal(err)
	}
	defer id.Zero()

	rawTok := id.APIToken().Expose()
	for _, formatted := range []string{
		fmt.Sprint(*id),
		fmt.Sprintf("%#v", *id),
		fmt.Sprint(id.APIToken()),
		fmt.Sprintf("%#v", id.APIToken()),
	} {
		if strings.Contains(formatted, rawTok) || !strings.Contains(formatted, "<redacted>") {
			t.Fatalf("secret leaked in formatted output: %q", formatted)
		}
	}
	if _, err := json.Marshal(*id); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("Identity MarshalJSON expected ErrSecretSerialization, got %v", err)
	}
	if _, err := json.Marshal(id.APIToken()); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("SecretToken MarshalJSON expected ErrSecretSerialization, got %v", err)
	}
}

func TestInjectOverlayScriptUnicodeCaseFolding(t *testing.T) {
	const wantTag = `<script type="module" src="/__mixtape__/overlay.js"></script>`

	// U+023A (Ⱥ, 2 UTF-8 bytes) expands to U+2C65 (ⱥ, 3 UTF-8 bytes) under Unicode
	// strings.ToLower, which previously panicked with slice-bounds out of range.
	expanding := strings.Repeat("\u023a", 15)
	for _, closing := range []string{"</body>", "</BODY>", "</BoDy>"} {
		in := "<!doctype html><html><body><p>" + expanding + "</p>" + closing + "</html>"
		got := InjectOverlayScript(in, "")
		want := "<!doctype html><html><body><p>" + expanding + "</p>" + wantTag + "\n" + closing + "</html>"
		if !utf8.ValidString(got) {
			t.Fatalf("output for %s is not valid UTF-8", closing)
		}
		if got != want {
			t.Fatalf("InjectOverlayScript(U+023A, %s) mismatch:\ngot:  %q\nwant: %q", closing, got, want)
		}
	}

	// U+212A (K, 3 UTF-8 bytes) shrinks to 'k' (1 byte) under Unicode strings.ToLower,
	// which previously shifted byte offsets and corrupted surrounding UTF-8/HTML.
	shrinking := strings.Repeat("\u212a", 12)
	inShrink := "<!doctype html><html><body><p>" + shrinking + "Ω</p></body></html>"
	gotShrink := InjectOverlayScript(inShrink, "script-src 'nonce-abc123'")
	wantShrink := "<!doctype html><html><body><p>" + shrinking + `Ω</p><script type="module" nonce="abc123" src="/__mixtape__/overlay.js"></script>` + "\n</body></html>"
	if !utf8.ValidString(gotShrink) {
		t.Fatal("output for U+212A is not valid UTF-8")
	}
	if gotShrink != wantShrink {
		t.Fatalf("InjectOverlayScript(U+212A) mismatch:\ngot:  %q\nwant: %q", gotShrink, wantShrink)
	}
}

func TestDuplicateOriginAndWebSocketURIValidation(t *testing.T) {
	const port uint16 = 47391

	// Duplicate Origin headers must always be rejected even when every value is allowlisted.
	dupHdr := http.Header{"Origin": []string{T3DesktopOrigin, T3DesktopOrigin}}
	if _, ok := allowedOrigin(dupHdr, port); ok {
		t.Fatal("allowedOrigin must reject duplicate Origin headers")
	}
	smuggledHdr := http.Header{"Origin": []string{"", T3DesktopOrigin}}
	if _, ok := allowedOrigin(smuggledHdr, port); ok {
		t.Fatal("allowedOrigin must reject empty+valid duplicate Origin headers")
	}

	// Verify both API gate and WebSocket upgrade reject duplicate Origin headers with 403.
	tmp := t.TempDir()
	paths := NewPaths(tmp)
	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		t.Fatal(err)
	}
	defer id.Zero()

	state := NewStateWithParts(paths, id, NewFixedUpstream("http://127.0.0.1:1", port), port)
	handler := state.Handler()

	apiReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:47391/__mixtape__/api/status", nil)
	apiReq.Host = "127.0.0.1:47391"
	apiReq.Header.Add("Origin", T3DesktopOrigin)
	apiReq.Header.Add("Origin", "https://evil.example")
	apiReq.Header.Set("Authorization", "Bearer "+id.APIToken().Expose())
	apiRec := httptest.NewRecorder()
	handler.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusForbidden {
		t.Fatalf("API duplicate Origin expected 403, got %d", apiRec.Code)
	}

	wsReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:47391/ws/live", nil)
	wsReq.Host = "127.0.0.1:47391"
	wsReq.Header.Set("Upgrade", "websocket")
	wsReq.Header.Set("Connection", "Upgrade")
	wsReq.Header.Add("Origin", T3DesktopOrigin)
	wsReq.Header.Add("Origin", T3DesktopOrigin)
	wsRec := httptest.NewRecorder()
	handler.ServeHTTP(wsRec, wsReq)
	if wsRec.Code != http.StatusForbidden {
		t.Fatalf("WS duplicate Origin expected 403, got %d", wsRec.Code)
	}

	// writeWebSocketUpgradeRequest must reject CR, LF, or space in reqURI.
	for _, badURI := range []string{"", "/ws HTTP/1.1", "/ws\r\nX-Injected: 1", "/ws\nX-Injected: 1"} {
		var buf bytes.Buffer
		if err := writeWebSocketUpgradeRequest(&buf, wsReq, "127.0.0.1:3773", badURI); err == nil {
			t.Fatalf("writeWebSocketUpgradeRequest(%q) expected error, got nil", badURI)
		}
	}
}

func TestOverlaySharedEmbeddedWorkBoardAndBuildID(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		t.Fatal(err)
	}
	defer id.Zero()

	st := NewStateWithParts(paths, id, NewUpstreamFromHome(home, 47391), 47391)
	st.Heartbeat = 50 * time.Millisecond
	handler := st.Handler()

	// 1. Deterministic build_id on /__mixtape__/api/status and /@t3code/desktop-frontend watch SSE.
	buildID := BuildID()
	if len(buildID) != 16 {
		t.Fatalf("BuildID() = %q, want 16-char hex", buildID)
	}
	if BuildID() != buildID {
		t.Fatalf("BuildID() must be deterministic")
	}

	stReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:47391/__mixtape__/api/status", nil)
	stReq.Host = "127.0.0.1:47391"
	stReq.Header.Set("Origin", T3DesktopOrigin)
	stReq.Header.Set("Authorization", "Bearer "+id.APIToken().Expose())
	stRec := httptest.NewRecorder()
	handler.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /__mixtape__/api/status: %d %s", stRec.Code, stRec.Body.String())
	}
	var stJSON map[string]any
	if unmErr := json.Unmarshal(stRec.Body.Bytes(), &stJSON); unmErr != nil {
		t.Fatalf("unmarshal status: %v", unmErr)
	}
	if stJSON["build_id"] != buildID {
		t.Fatalf("status build_id = %v, want %q", stJSON["build_id"], buildID)
	}

	// Watch SSE includes build_id in ready event.
	srv := httptest.NewServer(handler)
	defer srv.Close()
	_, portStr, splitErr := net.SplitHostPort(srv.Listener.Addr().String())
	if splitErr != nil {
		t.Fatalf("split host/port: %v", splitErr)
	}
	var boundPort uint16
	if _, scanErr := fmt.Sscanf(portStr, "%d", &boundPort); scanErr != nil {
		t.Fatalf("parse port: %v", scanErr)
	}
	st.SetPort(boundPort)

	watchCtx, watchCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer watchCancel()
	watchReq, err := http.NewRequestWithContext(watchCtx, http.MethodGet, srv.URL+DesktopFrontendWatchPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	watchReq.Header.Set(DesktopFrontendHeader, strings.Repeat("a", 32))
	watchResp, err := http.DefaultClient.Do(watchReq)
	if err != nil {
		t.Fatalf("watch GET: %v", err)
	}
	defer closeQuietly(watchResp.Body)
	scanner := bufio.NewScanner(watchResp.Body)
	var watchLines []string
	for scanner.Scan() {
		line := scanner.Text()
		watchLines = append(watchLines, line)
		if strings.Contains(line, buildID) {
			break
		}
		if len(watchLines) > 10 {
			break
		}
	}
	watchCancel()
	if !strings.Contains(strings.Join(watchLines, "\n"), buildID) {
		t.Fatalf("watch SSE missing build_id %q, got:\n%s", buildID, strings.Join(watchLines, "\n"))
	}

	// 2. GET /__mixtape__/board renders full v2 Work Board HTML (chromeless, strict CSP + frame-ancestors, signed).
	challenge := strings.Repeat("b", 32)
	boardReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/board?embed=1&theme=dark", boundPort), nil)
	boardReq.Host = fmt.Sprintf("127.0.0.1:%d", boundPort)
	boardReq.Header.Set(DesktopFrontendHeader, challenge)
	boardRec := httptest.NewRecorder()
	handler.ServeHTTP(boardRec, boardReq)
	if boardRec.Code != http.StatusOK {
		t.Fatalf("GET /__mixtape__/board: %d %s", boardRec.Code, boardRec.Body.String())
	}
	body := boardRec.Body.String()
	csp := boardRec.Header().Get("Content-Security-Policy")
	for _, wantCSP := range []string{
		"style-src 'self'",
		"script-src 'self'",
		"frame-ancestors 'self' t3code://app t3code-dev://app http://127.0.0.1:* http://localhost:*",
	} {
		if !strings.Contains(csp, wantCSP) {
			t.Errorf("/__mixtape__/board CSP missing %q, got %q", wantCSP, csp)
		}
	}
	if boardRec.Header().Get(DesktopFrontendProof) == "" {
		t.Errorf("expected ML-DSA-44 response proof header on /__mixtape__/board")
	}
	for _, wantHTML := range []string{
		`<html lang="en" class="board-embed" data-theme="dark">`,
		`data-board-embed="1"`,
		`data-board-events-url="/__mixtape__/board/events"`,
		`Needs you`,
		`Running`,
		`Done`,
		`data-board-new-chat`,
		`/__mixtape__/static/`,
	} {
		if !strings.Contains(body, wantHTML) {
			t.Errorf("/__mixtape__/board HTML missing %q", wantHTML)
		}
	}
	for _, forbid := range []string{`id="nav-rail"`, `class="mobile-bar"`, `style=`} {
		if strings.Contains(body, forbid) {
			t.Errorf("/__mixtape__/board HTML must not contain %q", forbid)
		}
	}

	// 3. GET /__mixtape__/static/<ver>/board.js serves immutable embedded webviews assets.
	boardJSAsset := webviews.LookupAsset("board.js")
	if boardJSAsset == nil {
		t.Fatalf("missing board.js asset")
	}
	staticURL := fmt.Sprintf("http://127.0.0.1:%d/__mixtape__%s", boundPort, boardJSAsset.URL)
	staticReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, staticURL, nil)
	staticReq.Host = fmt.Sprintf("127.0.0.1:%d", boundPort)
	staticRec := httptest.NewRecorder()
	handler.ServeHTTP(staticRec, staticReq)
	if staticRec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", staticURL, staticRec.Code)
	}
	if cc := staticRec.Header().Get("Cache-Control"); cc != webviews.CacheImmutable {
		t.Errorf("static Cache-Control = %q, want %q", cc, webviews.CacheImmutable)
	}
	if !strings.Contains(staticRec.Body.String(), "mixtape-board:action") {
		t.Errorf("served board.js missing postMessage bridge")
	}

	// 4. GET /__mixtape__/board/events emits state frame with gen and build_id.
	evCtx, evCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer evCancel()
	evReq, err := http.NewRequestWithContext(evCtx, http.MethodGet, srv.URL+OverlayBoardEventsPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatalf("board events GET: %v", err)
	}
	defer closeQuietly(evResp.Body)
	evScan := bufio.NewScanner(evResp.Body)
	var evLines []string
	for evScan.Scan() {
		line := evScan.Text()
		evLines = append(evLines, line)
		if strings.HasPrefix(line, "data:") {
			break
		}
	}
	evCancel()
	evJoined := strings.Join(evLines, "\n")
	if !strings.Contains(evJoined, "event: state") || !strings.Contains(evJoined, buildID) {
		t.Fatalf("board events SSE missing state/build_id, got:\n%s", evJoined)
	}

	// 5. RefreshHerdrOverlayIfInstalledWithEnv refreshes stale files when installed, no-ops when absent.
	env := ThemeEnv{
		Home:         home,
		HerdrAppHome: filepath.Join(home, ".config", "herdr-app"),
	}
	if refreshed, rErr := RefreshHerdrOverlayIfInstalledWithEnv(env); rErr != nil || refreshed {
		t.Fatalf("expected no-op when Herdr overlay not installed, got (%v, %v)", refreshed, rErr)
	}
	modDir := herdrOverlayModDir(env)
	if mkErr := os.MkdirAll(modDir, 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}
	for _, f := range HerdrOverlayFiles {
		if wErr := os.WriteFile(filepath.Join(modDir, f.Name), []byte("old"), 0o600); wErr != nil {
			t.Fatal(wErr)
		}
	}
	if refreshed, rErr := RefreshHerdrOverlayIfInstalledWithEnv(env); rErr != nil || !refreshed {
		t.Fatalf("expected Herdr overlay refresh to succeed, got (%v, %v)", refreshed, rErr)
	}
	gotCore, err := os.ReadFile(filepath.Join(modDir, "overlay-core.js")) // #nosec G304 -- test temp dir path
	if err != nil || string(gotCore) != OverlayCoreJS {
		t.Fatalf("expected refreshed overlay-core.js to match embedded asset")
	}

	// 6. Verify overlay.js mounts the shared iframe host (retired duplicate v1 board renderer).
	if !strings.Contains(OverlayJSTemplate, "/__mixtape__/board?embed=1") {
		t.Errorf("overlay.js must embed /__mixtape__/board?embed=1")
	}
	if strings.Contains(OverlayJSTemplate, "groupBoardWork") {
		t.Errorf("overlay.js must not reference retired v1 groupBoardWork helper")
	}
}

func TestT3ConfigOverlayFrontendDirRoundTripAndValidation(t *testing.T) {
	home := t.TempDir()

	// Valid ParseT3Config forms: double-quoted, single-quoted, ~/..., empty.
	for _, tc := range []struct {
		name string
		toml string
		want string
	}{
		{
			name: "absent",
			toml: "[t3]\noverlay = true\n",
			want: "",
		},
		{
			name: "double_quoted_abs",
			toml: "[t3]\noverlay = true\noverlay_frontend_dir = \"/opt/t3/dist\"\n",
			want: "/opt/t3/dist",
		},
		{
			name: "single_quoted_tilde",
			toml: "[t3]\noverlay = true\noverlay_frontend_dir = '~/custom-t3/dist'\n",
			want: "~/custom-t3/dist",
		},
		{
			name: "empty_string",
			toml: "[t3]\noverlay = true\noverlay_frontend_dir = \"\"\n",
			want: "",
		},
	} {
		t.Run("parse/"+tc.name, func(t *testing.T) {
			cfg, err := ParseT3Config(tc.toml)
			if err != nil {
				t.Fatalf("ParseT3Config(%q) unexpected error: %v", tc.name, err)
			}
			if cfg.OverlayFrontendDir != tc.want {
				t.Fatalf("OverlayFrontendDir = %q, want %q", cfg.OverlayFrontendDir, tc.want)
			}
		})
	}

	// Invalid ParseT3Config values must be rejected.
	for _, bad := range []string{
		`overlay_frontend_dir = "relative/dist"`,
		`overlay_frontend_dir = "./dist"`,
		`overlay_frontend_dir = "/"`,
		`overlay_frontend_dir = "///"`,
		`overlay_frontend_dir = "/."`,
		`overlay_frontend_dir = "~"`,
		`overlay_frontend_dir = "~/"`,
		`overlay_frontend_dir = "/opt/../etc"`,
		`overlay_frontend_dir = "~/a/../b"`,
		`overlay_frontend_dir = '/opt/a\b'`,
		`overlay_frontend_dir = "/opt/a\\b"`,
		"overlay_frontend_dir = \"/opt/a\x00b\"",
		`overlay_frontend_dir = "/opt/a\nb"`,
		"overlay_frontend_dir = '/opt/a\tb'",
		`overlay_frontend_dir = /opt/unquoted`,
	} {
		if _, err := ParseT3Config("[t3]\noverlay = true\n" + bad + "\n"); err == nil {
			t.Fatalf("expected ParseT3Config to reject %q", bad)
		}
	}

	// ResolveFrontendDir expansion and rejection checks.
	if got, err := ResolveFrontendDir(home, ""); err != nil || got != "" {
		t.Fatalf("ResolveFrontendDir(empty) = (%q, %v)", got, err)
	}
	if got, err := ResolveFrontendDir(home, "~/apps/web/dist/"); err != nil || got != filepath.Join(home, "apps", "web", "dist") {
		t.Fatalf("ResolveFrontendDir(tilde) = (%q, %v)", got, err)
	}
	if got, err := ResolveFrontendDir(home, "/opt/t3/dist/"); err != nil || got != "/opt/t3/dist" {
		t.Fatalf("ResolveFrontendDir(abs) = (%q, %v)", got, err)
	}
	for _, bad := range []string{"relative", "./dist", "/", "~", "~/", "/a/../b", "~/a/../b", `/a\b`, "/a\x00b", "/a\nb"} {
		if got, err := ResolveFrontendDir(home, bad); err == nil {
			t.Fatalf("ResolveFrontendDir(%q) expected error, got %q", bad, got)
		}
	}

	// UpdateT3Config preserves comments, sibling sections, and port while setting/updating/clearing overlay_frontend_dir.
	cfgPath := filepath.Join(home, ".config", "mixtape", "client.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	initial := "# top comment\nhub = \"https://hub.example.ts.net:7443\"\n\n[t3]\n# keep this t3 comment\noverlay = true\noverlay_port = 47399\n\n[cookies]\nsource = false\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	// Set overlay_frontend_dir.
	updated, err := UpdateT3Config(cfgPath, func(c *T3Config) {
		c.OverlayFrontendDir = "~/custom/dist"
	})
	if err != nil {
		t.Fatalf("UpdateT3Config(set): %v", err)
	}
	if updated.OverlayFrontendDir != "~/custom/dist" || updated.OverlayPort != 47399 {
		t.Fatalf("unexpected updated config: %+v", updated)
	}
	raw, err := os.ReadFile(cfgPath) //nolint:gosec // test temp path
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# top comment", "# keep this t3 comment", "overlay_port = 47399", `overlay_frontend_dir = "~/custom/dist"`, "[cookies]"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %q after set:\n%s", want, string(raw))
		}
	}

	// Toggle overlay without losing overlay_frontend_dir.
	if _, updErr := UpdateT3Config(cfgPath, func(c *T3Config) { c.Overlay = false }); updErr != nil {
		t.Fatalf("UpdateT3Config(toggle): %v", updErr)
	}
	parsed, err := LoadT3Config(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Overlay || parsed.OverlayPort != 47399 || parsed.OverlayFrontendDir != "~/custom/dist" {
		t.Fatalf("LoadT3Config after toggle = %+v", parsed)
	}

	// Update overlay_frontend_dir to a new path.
	if _, updErr := UpdateT3Config(cfgPath, func(c *T3Config) { c.OverlayFrontendDir = "/opt/t3-v2/dist" }); updErr != nil {
		t.Fatalf("UpdateT3Config(update): %v", updErr)
	}
	parsed, err = LoadT3Config(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.OverlayFrontendDir != "/opt/t3-v2/dist" {
		t.Fatalf("LoadT3Config after update = %+v", parsed)
	}

	// Clear overlay_frontend_dir removes the line cleanly.
	if _, updErr := UpdateT3Config(cfgPath, func(c *T3Config) { c.OverlayFrontendDir = "" }); updErr != nil {
		t.Fatalf("UpdateT3Config(clear): %v", updErr)
	}
	raw, err = os.ReadFile(cfgPath) //nolint:gosec // test temp path
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "overlay_frontend_dir") {
		t.Fatalf("expected overlay_frontend_dir removed when cleared:\n%s", string(raw))
	}
	if !strings.Contains(string(raw), "# keep this t3 comment") || !strings.Contains(string(raw), "overlay_port = 47399") {
		t.Fatalf("expected sibling comment and port preserved after clear:\n%s", string(raw))
	}
}

func TestFrontendDirLayeringProxy(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	frontendDir := filepath.Join(home, "custom-dist")
	if err := os.MkdirAll(filepath.Join(frontendDir, "assets"), 0o750); err != nil {
		t.Fatal(err)
	}
	customIndex := "<!doctype html><html><head><title>Custom T3</title></head><body><div id=\"custom-root\"></div></body></html>"
	if err := os.WriteFile(filepath.Join(frontendDir, "index.html"), []byte(customIndex), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontendDir, "assets", "app.js"), []byte("console.log('custom-app');"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontendDir, "page.html"), []byte("<html><body><p>Custom Page</p></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create outside secret file + directory and symlinks inside frontendDir to test refusal.
	outsideDir := filepath.Join(home, "outside-secret")
	if err := os.MkdirAll(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("TOP_SECRET_OUTSIDE_FRONTEND"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(frontendDir, "leak.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(frontendDir, "sublink")); err != nil {
		t.Fatal(err)
	}

	// Live mock T3 upstream server handling HTTP API/assets AND raw WebSocket upgrade.
	upLn, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(upLn)

	var upWG sync.WaitGroup
	upWG.Add(1)
	go func() {
		defer upWG.Done()
		for {
			conn, accErr := upLn.Accept()
			if accErr != nil {
				return
			}
			upWG.Add(1)
			go func(c net.Conn) {
				defer upWG.Done()
				defer closeQuietly(c)
				br := bufio.NewReader(c)
				req, rErr := http.ReadRequest(br)
				if rErr != nil {
					return
				}
				if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") && req.URL.Path == "/ws" {
					if _, wErr := io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: fake\r\n\r\n"); wErr != nil {
						return
					}
					if _, cErr := io.Copy(c, br); cErr != nil {
						_ = cErr
					}
					return
				}
				var statusLine, ct, body string
				switch req.URL.Path {
				case "/api/version":
					statusLine = "200 OK"
					ct = "application/json"
					body = `{"version":"live-t3-1.2.3"}`
				case "/custom-endpoint":
					statusLine = "200 OK"
					ct = "application/json"
					body = `{"ok":true,"source":"upstream"}`
				case "/assets/upstream-only.png":
					statusLine = "200 OK"
					ct = "image/png"
					body = "UPSTREAM_PNG_BYTES"
				default:
					statusLine = "404 Not Found"
					ct = "text/plain"
					body = "upstream-404"
				}
				resp := fmt.Sprintf("HTTP/1.1 %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
					statusLine, ct, len(body), body)
				if _, wErr := io.WriteString(c, resp); wErr != nil {
					_ = wErr
				}
			}(conn)
		}
	}()

	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		t.Fatal(err)
	}
	defer id.Zero()

	ovLn, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ovTCPAddr, ok := ovLn.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("expected TCPAddr")
	}
	ovPort := uint16(ovTCPAddr.Port) //nolint:gosec

	state := NewStateWithParts(paths, id, NewFixedUpstream("http://"+upLn.Addr().String(), ovPort), ovPort)
	state.FrontendDir = frontendDir
	state.Heartbeat = 50 * time.Millisecond
	state.StartupRetryBudget = 200 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- state.ServeWithSession(ctx, ovLn)
	}()
	time.Sleep(25 * time.Millisecond)

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", ovPort)
	httpClient := &http.Client{Timeout: 5 * time.Second}
	challenge := "0123456789abcdef0123456789abcdef"

	type capturedResp struct {
		statusCode int
		header     http.Header
		body       []byte
	}

	verifySigned := func(t *testing.T, resp capturedResp, rawURL string) {
		t.Helper()
		proof := resp.header.Get(DesktopFrontendProof)
		if proof == "" {
			t.Fatalf("missing %s header for %s", DesktopFrontendProof, rawURL)
		}
		if gotInst := resp.header.Get(DesktopFrontendHeader); gotInst != id.Instance() {
			t.Fatalf("instance header = %q, want %q", gotInst, id.Instance())
		}
		if gotCC := resp.header.Get("Cache-Control"); gotCC != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", gotCC)
		}
		payload, pErr := crypto.T3ResponseProofPayload(
			challenge, id.Instance(), rawURL,
			uint16(resp.statusCode), //nolint:gosec
			resp.header.Get("Content-Type"),
			crypto.SHA256Hex(resp.body),
		)
		if pErr != nil {
			t.Fatal(pErr)
		}
		if !crypto.VerifyT3OverlayProof(id.PublicKeyB64URL(), payload, proof) {
			t.Fatalf("ML-DSA-44 proof verification failed for %s", rawURL)
		}
	}

	doGET := func(path, accept string) capturedResp {
		req, rErr := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+path, nil)
		if rErr != nil {
			t.Fatal(rErr)
		}
		req.Header.Set(DesktopFrontendHeader, challenge)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, dErr := httpClient.Do(req)
		if dErr != nil {
			t.Fatalf("GET %s failed: %v", path, dErr)
		}
		body, bErr := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
		if bErr != nil {
			t.Fatal(bErr)
		}
		return capturedResp{
			statusCode: resp.StatusCode,
			header:     resp.Header.Clone(),
			body:       body,
		}
	}

	// 1. GET / serves custom index.html with overlay.js injected and valid ML-DSA-44 signature.
	resp := doGET("/", "text/html")
	if resp.statusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, body = %s", resp.statusCode, string(resp.body))
	}
	if !strings.Contains(string(resp.body), "custom-root") || !strings.Contains(string(resp.body), `<script type="module" src="/__mixtape__/overlay.js"></script>`) {
		t.Fatalf("GET / body missing custom root or overlay script: %s", string(resp.body))
	}
	verifySigned(t, resp, "/")

	// 2. GET /assets/app.js serves custom static JS with correct MIME type and ML-DSA-44 signature.
	resp = doGET("/assets/app.js", "*/*")
	if resp.statusCode != http.StatusOK || string(resp.body) != "console.log('custom-app');" {
		t.Fatalf("GET /assets/app.js = %d %q", resp.statusCode, string(resp.body))
	}
	if ct := resp.header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("GET /assets/app.js Content-Type = %q, want javascript", ct)
	}
	verifySigned(t, resp, "/assets/app.js")

	// 3. GET /page.html injects overlay.js into custom HTML file.
	resp = doGET("/page.html", "text/html")
	if resp.statusCode != http.StatusOK || !strings.Contains(string(resp.body), "Custom Page") || !strings.Contains(string(resp.body), OverlayScriptPath) {
		t.Fatalf("GET /page.html = %d %q", resp.statusCode, string(resp.body))
	}
	verifySigned(t, resp, "/page.html")

	// 4. GET /threads/abc with Accept: text/html serves SPA fallback index.html with overlay.js injected.
	resp = doGET("/threads/abc", "text/html,application/xhtml+xml")
	if resp.statusCode != http.StatusOK || !strings.Contains(string(resp.body), "custom-root") || !strings.Contains(string(resp.body), OverlayScriptPath) {
		t.Fatalf("GET /threads/abc SPA fallback = %d %q", resp.statusCode, string(resp.body))
	}
	verifySigned(t, resp, "/threads/abc")

	// 5. GET /api/version (even with Accept: text/html) proxies to live T3 upstream.
	resp = doGET("/api/version", "text/html")
	if resp.statusCode != http.StatusOK || string(resp.body) != `{"version":"live-t3-1.2.3"}` {
		t.Fatalf("GET /api/version = %d %q", resp.statusCode, string(resp.body))
	}
	verifySigned(t, resp, "/api/version")

	// 6. GET /custom-endpoint with Accept: application/json proxies to live T3 upstream.
	resp = doGET("/custom-endpoint", "application/json")
	if resp.statusCode != http.StatusOK || string(resp.body) != `{"ok":true,"source":"upstream"}` {
		t.Fatalf("GET /custom-endpoint = %d %q", resp.statusCode, string(resp.body))
	}
	verifySigned(t, resp, "/custom-endpoint")

	// 7. GET /assets/upstream-only.png proxies to live T3 upstream.
	resp = doGET("/assets/upstream-only.png", "image/png,*/*")
	if resp.statusCode != http.StatusOK || string(resp.body) != "UPSTREAM_PNG_BYTES" {
		t.Fatalf("GET /assets/upstream-only.png = %d %q", resp.statusCode, string(resp.body))
	}
	verifySigned(t, resp, "/assets/upstream-only.png")

	// 8. WebSocket upgrade (/ws) proxies bidirectionally to live T3 upstream.
	wsConn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "tcp", ovLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, wErr := fmt.Fprintf(wsConn, "GET /ws HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nOrigin: %s\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", ovPort, T3DesktopOrigin); wErr != nil {
		t.Fatal(wErr)
	}
	wsReader := bufio.NewReader(wsConn)
	wsResp, err := http.ReadResponse(wsReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := wsResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if wsResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("WS /ws expected 101, got %d", wsResp.StatusCode)
	}
	if _, wErr := io.WriteString(wsConn, "ping-ws"); wErr != nil {
		t.Fatal(wErr)
	}
	if tc, okTC := wsConn.(*net.TCPConn); okTC {
		if cwErr := tc.CloseWrite(); cwErr != nil {
			t.Fatal(cwErr)
		}
	}
	echoed, err := io.ReadAll(wsReader)
	if err != nil {
		t.Fatal(err)
	}
	closeQuietly(wsConn)
	if string(echoed) != "ping-ws" {
		t.Fatalf("WS echoed = %q, want ping-ws", string(echoed))
	}

	// 9. Symlink escape (file and symlinked subdir) MUST be refused (403) and never leak outside content.
	for _, symPath := range []string{"/leak.txt", "/sublink/secret.txt", "/sublink/"} {
		resp = doGET(symPath, "text/html")
		if resp.statusCode != http.StatusForbidden {
			t.Fatalf("symlink path %q status = %d, want 403 (body=%q)", symPath, resp.statusCode, string(resp.body))
		}
		if strings.Contains(string(resp.body), "TOP_SECRET_OUTSIDE_FRONTEND") {
			t.Fatalf("symlink path %q leaked outside secret!", symPath)
		}
		verifySigned(t, resp, symPath)
	}

	// 10. Traversal, %2f, and backslash rejected with 400.
	for _, rawBad := range []string{"/assets/../index.html", "/%2e%2e/outside-secret/secret.txt", "/assets%2fapp.js", `/assets\app.js`} {
		conn, dErr := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "tcp", ovLn.Addr().String())
		if dErr != nil {
			t.Fatal(dErr)
		}
		if _, wErr := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", rawBad, ovPort); wErr != nil {
			t.Fatal(wErr)
		}
		badResp, rErr := http.ReadResponse(bufio.NewReader(conn), nil)
		if rErr != nil {
			t.Fatal(rErr)
		}
		if closeErr := badResp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
		closeQuietly(conn)
		if badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("raw path %q status = %d, want 400", rawBad, badResp.StatusCode)
		}
	}

	// 11. Missing index.html returns signed 502 Bad Gateway.
	if rmErr := os.Remove(filepath.Join(frontendDir, "index.html")); rmErr != nil {
		t.Fatal(rmErr)
	}
	resp = doGET("/", "text/html")
	if resp.statusCode != http.StatusBadGateway {
		t.Fatalf("missing index.html expected 502, got %d (%q)", resp.statusCode, string(resp.body))
	}
	verifySigned(t, resp, "/")

	cancel()
	if shutErr := <-srvDone; shutErr != nil {
		t.Fatalf("shutdown err: %v", shutErr)
	}
	closeQuietly(upLn)
	upWG.Wait()
}

func TestOverlayCoreLayoutAndAssets(t *testing.T) {
	// 1. Static asset invariants: top-left brand button is tape-only (no .mx-home-brand-word),
	// drawer header wordmark (.mx-wordmark + "MIXTAPE") and Alfa Slab One font remain intact,
	// and overlay-core.js stays zero-DOM / QuickJS-pure.
	if strings.Contains(OverlayJSTemplate, "mx-home-brand-word") {
		t.Fatal("overlay.js must not contain .mx-home-brand-word (top-left brand button is tape-only)")
	}
	if !strings.Contains(OverlayJSTemplate, `cassetteMarkSvg("mx-home-brand-mark", 16)`) {
		t.Fatal("overlay.js must render 16px cassetteMarkSvg in top-left home brand button")
	}
	if !strings.Contains(OverlayJSTemplate, `class: "mx-wordmark" }, "MIXTAPE"`) {
		t.Fatal("overlay.js must preserve drawer header .mx-wordmark MIXTAPE wordmark")
	}
	if len(AlfaSlabOneWOFF2) == 0 {
		t.Fatal("AlfaSlabOneWOFF2 embedded font must remain intact")
	}
	for _, want := range []string{"mixtape-board:insets", "mixtape-board:ready", "postBoardInsets"} {
		if !strings.Contains(OverlayJSTemplate, want) {
			t.Fatalf("overlay.js must include %q for embedded Work Board clearance", want)
		}
	}
	if a := webviews.LookupAsset("board.js"); a == nil || !strings.Contains(string(a.Raw), "mixtape-board:insets") || !strings.Contains(string(a.Raw), "mixtape-board:ready") {
		t.Fatal("board.js must handle mixtape-board:insets and emit mixtape-board:ready in embed mode")
	}
	if a := webviews.LookupAsset("mixtape.css"); a == nil || !strings.Contains(string(a.Raw), "--mx-embed-pad-right") || !strings.Contains(string(a.Raw), "--mx-embed-pad-left") {
		t.Fatal("mixtape.css must apply --mx-embed-pad-left and --mx-embed-pad-right on html.board-embed .board-top-strip")
	}
	for _, forbidden := range []string{"window.", "document.", "getComputedStyle", "HTMLElement", "node:"} {
		if strings.Contains(OverlayCoreJS, forbidden) {
			t.Fatalf("overlay-core.js must remain DOM-free and QuickJS-pure; found %q", forbidden)
		}
	}

	// 2. Pure layout solver unit tests via node (computeDockPillLayout + computeBrandSlotLayout).
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping JS layout solver unit tests")
	}

	tmpDir := t.TempDir()
	corePath := filepath.Join(tmpDir, "overlay-core.mjs")
	if wErr := os.WriteFile(corePath, []byte(OverlayCoreJS), 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	testScript := `
import assert from "node:assert/strict";
import { computeBrandSlotLayout, computeDockPillLayout, computeHomeStageLayout } from "./overlay-core.mjs";

const pillWidths = { full: 132, compact: 64, micro: 36 };

// 1. Layer 1 (flex ::after slot): wide t3-openbot WorkspacePageHeader -> full mode, reserves space cleanly.
{
  const res = computeDockPillLayout({
    viewportWidth: 1280,
    barRect: { left: 240, right: 1280, top: 0, bottom: 52, width: 1040, height: 52 },
    headerPadRight: 112,
    headerBorderRight: 0,
    reservedSlotAvailable: true,
    headerContentMinWidth: 420,
    pillWidths,
    externalObstacles: [{ left: 1180, right: 1270 }],
    headerObstacles: [],
    fallbackInset: 112,
  });
  assert.equal(res.useFlexSlot, true);
  assert.equal(res.mode, "full");
  assert.equal(res.rightEdge, 1168);
  assert.equal(res.reserveWidth, 140);
  assert.equal(res.top, 13);
}

// 2. Layer 1: medium pane steps down smoothly to compact mode.
{
  const res = computeDockPillLayout({
    viewportWidth: 780,
    barRect: { left: 240, right: 780, top: 0, bottom: 52, width: 540, height: 52 },
    headerPadRight: 16,
    headerBorderRight: 0,
    reservedSlotAvailable: true,
    headerContentMinWidth: 430,
    pillWidths,
    externalObstacles: [],
    headerObstacles: [],
    fallbackInset: 16,
  });
  assert.equal(res.useFlexSlot, true);
  assert.equal(res.mode, "compact");
  assert.equal(res.rightEdge, 764);
  assert.equal(res.reserveWidth, 72);
}

// 3. Layer 1: narrow pane steps down to micro mode and still reserves space.
{
  const res = computeDockPillLayout({
    viewportWidth: 500,
    barRect: { left: 0, right: 500, top: 0, bottom: 52, width: 500, height: 52 },
    headerPadRight: 16,
    headerBorderRight: 0,
    reservedSlotAvailable: true,
    headerContentMinWidth: 460,
    pillWidths,
    externalObstacles: [],
    headerObstacles: [],
    fallbackInset: 16,
  });
  assert.equal(res.useFlexSlot, true);
  assert.equal(res.mode, "micro");
  assert.equal(res.reserveWidth, 44);
  assert.equal(res.rightEdge, 484);
}

// 4. Layer 1 with intruding external fixed titlebar control: shifts pill left and adds extraShift to reserveWidth.
{
  const res = computeDockPillLayout({
    viewportWidth: 1280,
    barRect: { left: 240, right: 1280, top: 0, bottom: 52, width: 1040, height: 52 },
    headerPadRight: 12,
    headerBorderRight: 0,
    reservedSlotAvailable: true,
    headerContentMinWidth: 380,
    pillWidths,
    externalObstacles: [{ left: 1180, right: 1272 }],
    headerObstacles: [],
    fallbackInset: 12,
  });
  assert.equal(res.useFlexSlot, true);
  assert.equal(res.mode, "full");
  assert.equal(res.rightEdge, 1172);
  assert.ok(res.rightEdge <= 1180 - 8, "must clear external obstacle by >= 8px");
  assert.ok(res.reserveWidth >= 132 + (1268 - 1172) + 8);
}

// 5. Layer 2 (fallback when ::after occupied or justify-between): avoids nav/Skills/Pin obstacles without barCenter blind spot.
{
  const res = computeDockPillLayout({
    viewportWidth: 900,
    barRect: { left: 240, right: 900, top: 0, bottom: 52, width: 660, height: 52 },
    headerPadRight: 12,
    headerBorderRight: 0,
    reservedSlotAvailable: false,
    headerContentMinWidth: 0,
    pillWidths,
    externalObstacles: [{ left: 820, right: 892 }],
    headerObstacles: [
      { left: 256, right: 360 }, // title
      { left: 560, right: 720 }, // nav (Chat | Files | Skills)
      { left: 732, right: 764 }, // Pin button
    ],
    fallbackInset: 12,
  });
  assert.equal(res.useFlexSlot, false);
  assert.equal(res.mode, "full");
  // Rightmost gap [764, 820] has usable 56-16=40px (< 132), so full picks [360, 560] with rightEdge = 560 - 8 = 552.
  assert.equal(res.rightEdge, 552);
  assert.ok(res.rightEdge <= 560 - 8);
  assert.ok(res.rightEdge - pillWidths.full >= 360 + 8);
}

// 6. Layer 2: tight header where only compact fits between left title and right nav+pin.
{
  const res = computeDockPillLayout({
    viewportWidth: 680,
    barRect: { left: 240, right: 680, top: 0, bottom: 52, width: 440, height: 52 },
    headerPadRight: 12,
    headerBorderRight: 0,
    reservedSlotAvailable: false,
    headerContentMinWidth: 0,
    pillWidths,
    externalObstacles: [],
    headerObstacles: [
      { left: 256, right: 380 }, // title
      { left: 470, right: 660 }, // nav + pin
    ],
    fallbackInset: 12,
  });
  assert.equal(res.useFlexSlot, false);
  assert.equal(res.mode, "compact");
  assert.equal(res.rightEdge, 462);
  assert.equal(res.maxWidth, 74);
}

// 7. Layer 2: ultra-narrow header where only micro fits and maxWidth clamps cleanly.
{
  const res = computeDockPillLayout({
    viewportWidth: 500,
    barRect: { left: 0, right: 500, top: 0, bottom: 52, width: 500, height: 52 },
    headerPadRight: 12,
    headerBorderRight: 0,
    reservedSlotAvailable: false,
    headerContentMinWidth: 0,
    pillWidths,
    externalObstacles: [],
    headerObstacles: [
      { left: 16, right: 200 },
      { left: 256, right: 484 },
    ],
    fallbackInset: 12,
  });
  assert.equal(res.useFlexSlot, false);
  assert.equal(res.mode, "micro");
  assert.equal(res.rightEdge, 248);
  assert.equal(res.maxWidth, 40);
}

// 8. computeBrandSlotLayout expanded vs collapsed parity.
{
  const exp = computeBrandSlotLayout({
    expanded: true,
    logoRect: { left: 12, top: 12, width: 28, height: 28 },
    brandHeight: 26,
    viewportWidth: 1280,
  });
  assert.equal(exp.mode, "expanded");
  assert.equal(exp.left, 12);
  assert.equal(exp.top, 13);

  const col = computeBrandSlotLayout({
    expanded: false,
    controlRect: { left: 10, right: 38, top: 12, width: 28, height: 28 },
    brandHeight: 26,
    viewportWidth: 900,
  });
  assert.equal(col.mode, "collapsed");
  assert.equal(col.left, 44);
  assert.equal(col.top, 13);
}

// 9. computeHomeStageLayout: wide expanded clears pillRect by >= 12px and keeps standard left padding.
{
  const res = computeHomeStageLayout({
    insetRect: { left: 240, top: 0, width: 1200, height: 900 },
    viewportWidth: 1440,
    viewportHeight: 900,
    collapsed: false,
    brandRect: { left: 12, right: 38, top: 13, width: 26, height: 26 },
    pillRect: { left: 1280, right: 1428, top: 13, width: 148, height: 26 },
    topbarHeight: 52,
  });
  assert.equal(res.left, 240);
  assert.equal(res.width, 1200);
  assert.equal(res.padLeft, 18);
  assert.equal(res.padRight, 172); // 1440 - 1280 + 12
  assert.ok(res.left + res.width - res.padRight <= 1280 - 12, "must clear pillRect.left by >= 12px");
  assert.equal(res.topbarHeight, 52);
}

// 10. computeHomeStageLayout: collapsed sidebar clears both top-left brand button and top-right pill.
{
  const res = computeHomeStageLayout({
    insetRect: { left: 0, top: 0, width: 1280, height: 800 },
    viewportWidth: 1280,
    viewportHeight: 800,
    collapsed: true,
    brandRect: { left: 44, right: 88, top: 13, width: 44, height: 26 },
    pillRect: { left: 1120, right: 1268, top: 13, width: 148, height: 26 },
    topbarHeight: 52,
  });
  assert.equal(res.padLeft, 102); // 88 - 0 + 14
  assert.ok(res.left + res.padLeft >= 88 + 8, "must clear brandRect.right by >= 8px");
  assert.equal(res.padRight, 172); // 1280 - 1120 + 12
  assert.ok(res.left + res.width - res.padRight <= 1120 - 12, "must clear pillRect.left by >= 12px");
}

// 11. computeHomeStageLayout: narrow window clamps padRight safely up to 50% while guaranteeing >= 12px pill clearance.
{
  const res = computeHomeStageLayout({
    insetRect: { left: 0, top: 0, width: 440, height: 800 },
    viewportWidth: 440,
    viewportHeight: 800,
    collapsed: true,
    brandRect: { left: 44, right: 70, top: 13, width: 26, height: 26 },
    pillRect: { left: 230, right: 428, top: 13, width: 198, height: 26 },
    topbarHeight: 52,
  });
  assert.equal(res.padRight, 220); // 440 - 230 + 12 = 222 clamped to floor(440 * 0.5) = 220
  assert.equal(res.compactHeader, true);

  const compactPill = computeHomeStageLayout({
    insetRect: { left: 0, top: 0, width: 680, height: 800 },
    viewportWidth: 680,
    viewportHeight: 800,
    collapsed: true,
    brandRect: { left: 44, right: 70, top: 13, width: 26, height: 26 },
    pillRect: { left: 604, right: 668, top: 13, width: 64, height: 26 },
    topbarHeight: 52,
  });
  assert.equal(compactPill.padRight, 88); // 680 - 604 + 12
  assert.ok(compactPill.left + compactPill.width - compactPill.padRight <= 604 - 12);
}

console.log("overlay-core layout tests passed");
`
	testScriptPath := filepath.Join(tmpDir, "test_layout.mjs")
	if wErr := os.WriteFile(testScriptPath, []byte(testScript), 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	cmd := exec.CommandContext(context.Background(), nodePath, testScriptPath) // #nosec G204 -- node binary from LookPath running test temp script
	cmd.Dir = tmpDir
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("node overlay-core layout tests failed: %v\n%s", runErr, string(out))
	}
}

func TestRenderServiceUnitsPATHAndHardening(t *testing.T) {
	unit := RenderSystemdUnit()
	wantSystemd := []string{
		`Environment="PATH=%h/.local/bin:%h/.t3/bin:/usr/local/bin:/usr/bin:/bin"`,
		`ExecStart="%h/.local/bin/mxtp" t3-overlay`,
		"NoNewPrivileges=yes",
		"PrivateTmp=yes",
		"ProtectSystem=strict",
		"LockPersonality=yes",
		"RestrictRealtime=yes",
		"ProtectKernelTunables=yes",
		"SystemCallArchitectures=native",
	}
	for _, want := range wantSystemd {
		if !strings.Contains(unit, want) {
			t.Fatalf("systemd unit missing %q:\n%s", want, unit)
		}
	}

	plist, err := RenderLaunchdPlist("/Users/alice")
	if err != nil {
		t.Fatalf("RenderLaunchdPlist failed: %v", err)
	}
	wantPath := "<string>/Users/alice/.local/bin:/Users/alice/.t3/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>"
	if !strings.Contains(plist, wantPath) {
		t.Fatalf("launchd plist missing expected PATH %q:\n%s", wantPath, plist)
	}

	escapedPlist, err := RenderLaunchdPlist("/Users/a&b<c>")
	if err != nil {
		t.Fatalf("RenderLaunchdPlist with special chars failed: %v", err)
	}
	wantEscapedPath := "<string>/Users/a&amp;b&lt;c&gt;/.local/bin:/Users/a&amp;b&lt;c&gt;/.t3/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>"
	if !strings.Contains(escapedPlist, wantEscapedPath) {
		t.Fatalf("launchd plist did not escape PATH home:\n%s", escapedPlist)
	}
}

func TestResolveLocalMachineName(t *testing.T) {
	tmp := t.TempDir()
	paths := NewPaths(tmp)
	st, err := NewState(paths, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Without client.toml, falls back to hostname (non-empty on standard Unix hosts).
	if host, hErr := os.Hostname(); hErr == nil && strings.TrimSpace(host) != "" {
		if got := st.resolveLocalMachineName(); got != strings.TrimSpace(host) {
			t.Fatalf("fallback machine name = %q, want hostname %q", got, strings.TrimSpace(host))
		}
	}

	// With client.toml machine configured, prefers cfg.machine.
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Config, []byte("hub = \"https://hub.example.ts.net\"\nmachine = \"studio-mac\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := st.resolveLocalMachineName(); got != "studio-mac" {
		t.Fatalf("configured machine name = %q, want %q", got, "studio-mac")
	}
}
