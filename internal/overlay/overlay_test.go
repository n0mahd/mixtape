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
					"subagents":            1,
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

func TestOverlayCoreGroupBoardWorkWaitingAndSubagents(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed in test environment")
	}

	absCore, err := filepath.Abs(filepath.Join("assets", "overlay-core.js"))
	if err != nil {
		t.Fatal(err)
	}

	script := `
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
const { groupBoardWork } = await import(pathToFileURL(process.argv[1]).href);

const board = {
  machine_name: "devbox",
  environment_id: "env-1",
  collected_at: 1800000000,
  projects: [{ project_id: "p1", title: "Mixtape", repo_name: "mixtape" }],
  threads: [
    {
      thread_id: "thr-completed-subagents",
      project_id: "p1",
      title: "Coordinator with running subagents",
      status: "completed",
      unsettled: true,
      updated_at: "2026-12-20T01:10:00Z",
      subagent_counts: { running: 2, completed: 1, failed: 0, total: 3 },
      pull_requests: [{ number: 101, state: "open", url: "https://github.com/n0mahd/mixtape/pull/101" }],
    },
    {
      thread_id: "thr-waiting",
      project_id: "p1",
      title: "Waiting thread",
      status: "waiting",
      updated_at: "2026-12-20T01:11:00Z",
    },
    {
      thread_id: "thr-waiting-children",
      project_id: "p1",
      title: "Waiting for children thread",
      status: "waiting_for_children",
      updated_at: "2026-12-20T01:12:00Z",
    },
    {
      thread_id: "thr-unsettled-idle",
      project_id: "p1",
      title: "Unsettled idle thread",
      status: "idle",
      unsettled: true,
      updated_at: "2026-12-20T01:20:00Z",
    },
    {
      thread_id: "thr-completed-clean",
      project_id: "p1",
      title: "Completed clean thread",
      status: "completed",
      updated_at: "2026-12-20T01:05:00Z",
      subagent_counts: { running: 0, completed: 2, failed: 0, total: 2 },
    },
    {
      thread_id: "thr-merged-unsettled",
      project_id: "p1",
      title: "Merged awaiting deploy",
      status: "completed",
      unsettled: true,
      updated_at: "2026-12-20T01:15:00Z",
      subagent_counts: { running: 1, completed: 0, failed: 0, total: 1 },
      pull_requests: [{ number: 102, state: "merged", url: "https://github.com/n0mahd/mixtape/pull/102" }],
    },
  ],
};

const model = groupBoardWork(board, { nowMs: Date.parse("2026-12-20T02:00:00Z") });
const workingIds = model.groups.working.map((it) => it.threadId);
assert.deepEqual(
  workingIds,
  ["thr-waiting-children", "thr-waiting", "thr-completed-subagents", "thr-unsettled-idle"],
  "waiting/waiting_for_children/running-subagents threads must land in groups.working at rank 2 ahead of unsettled idle rank 3",
);
assert.deepEqual(
  model.groups.done.map((it) => it.threadId),
  ["thr-completed-clean"],
  "completed thread without running subagents must remain in groups.done",
);
assert.deepEqual(
  model.groups.mergedAwaitingDeploy.map((it) => it.threadId),
  ["thr-merged-unsettled"],
  "Merged != Done invariant must still hold for merged PR threads",
);
assert.equal(model.groups.readyForReview.length, 0);
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	//nolint:gosec // G204: test invokes local node binary with fixed inline module script and checked-in asset path.
	cmd := exec.CommandContext(ctx, nodeBin, "--input-type=module", "-e", script, absCore)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("overlay-core.js groupBoardWork test failed: %v\n%s", err, string(out))
	}
}
