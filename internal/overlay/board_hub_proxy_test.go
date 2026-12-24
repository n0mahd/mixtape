//go:build unix

package overlay

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newHubBoardProxyTestState(t *testing.T, hubBaseURL string, hubClient *http.Client) (*State, uint16) {
	t.Helper()
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0o700); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	cfg := "hub = \"https://hub.example.test\"\nclient_id = \"cid-local-1\"\nmachine = \"Local Laptop\"\n"
	if err := os.WriteFile(paths.Config, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write client.toml: %v", err)
	}
	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		t.Fatalf("LoadOrCreateIdentity: %v", err)
	}
	const port uint16 = 47399
	st := NewStateWithParts(paths, id, NewUpstreamFromHome(home, port), port)
	st.T3UserdataOverride = filepath.Join(home, ".t3", "userdata")
	st.HubBoardBaseURLOverride = hubBaseURL
	st.HubBoardHTTPClient = hubClient
	st.HubBoardProbeTimeout = 300 * time.Millisecond
	return st, port
}

func randomOverlayChallenge(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return hex.EncodeToString(b[:])
}

func TestValidateHubBoardBaseURL(t *testing.T) {
	t.Parallel()
	good := []struct {
		in   string
		want string
	}{
		{"https://hub.example.test", "https://hub.example.test"},
		{"https://hub.example.test/", "https://hub.example.test"},
		{"https://hub.example.test:8443", "https://hub.example.test:8443"},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"http://localhost:47390/", "http://localhost:47390"},
		{"http://[::1]:8080", "http://[::1]:8080"},
	}
	for _, tc := range good {
		got, ok := validateHubBoardBaseURL(tc.in)
		if !ok || got != tc.want {
			t.Errorf("validateHubBoardBaseURL(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}
	bad := []string{
		"",
		"http://hub.example.test",
		"http://10.0.0.1:8080",
		"https://user:pass@hub.example.test",
		"https://hub.example.test/board",
		"https://hub.example.test?a=1",
		"https://hub.example.test#frag",
		"javascript:alert(1)",
		"https://hub.example.test\r\nX-Injected: 1",
		"file:///etc/passwd",
	}
	for _, raw := range bad {
		if got, ok := validateHubBoardBaseURL(raw); ok || got != "" {
			t.Errorf("validateHubBoardBaseURL(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
		}
	}
}

func TestHubBoardLiveProxySuccessAndSigning(t *testing.T) {
	t.Parallel()

	var (
		gotEmbedBase  string
		gotMachineHdr string
		gotClientHdr  string
		gotCookie     string
		gotQuery      string
		gotAcceptEnc  string
	)
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/board" {
			http.NotFound(w, r)
			return
		}
		gotEmbedBase = r.Header.Get(hubBoardEmbedBaseHeader)
		gotMachineHdr = r.Header.Get(hubBoardOverlayMachineHeader)
		gotClientHdr = r.Header.Get(hubBoardOverlayClientHeader)
		gotCookie = r.Header.Get("Cookie")
		gotQuery = r.URL.RawQuery
		gotAcceptEnc = r.Header.Get("Accept-Encoding")

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Set-Cookie", "__Host-mixtape=secret-session; HttpOnly; Secure")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		if _, err := io.WriteString(w, `<!doctype html><html class="board-embed" data-theme="dark"><body data-base="/__mixtape__/hub-board"><div id="board-root" data-board-embed="1">LIVE HUB BOARD</div></body></html>`); err != nil {
			_ = err
		}
	}))
	defer hubSrv.Close()

	st, port := newHubBoardProxyTestState(t, hubSrv.URL, hubSrv.Client())
	h := st.Handler()

	challenge := randomOverlayChallenge(t)
	reqURL := fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/board?embed=1&theme=dark&tab=running", port)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, reqURL, nil)
	req.Header.Set(DesktopFrontendHeader, challenge)
	req.Header.Set("Cookie", "browser_secret=must-never-forward")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /__mixtape__/board status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(OverlayBoardSourceHeader) != "hub" {
		t.Errorf("X-Mixtape-Board-Source = %q, want hub", rec.Header().Get(OverlayBoardSourceHeader))
	}
	if rec.Header().Get("Content-Security-Policy") != OverlayBoardCSP {
		t.Errorf("CSP = %q, want OverlayBoardCSP", rec.Header().Get("Content-Security-Policy"))
	}
	if rec.Header().Get("Set-Cookie") != "" {
		t.Errorf("Set-Cookie must be stripped, got %q", rec.Header().Get("Set-Cookie"))
	}
	if rec.Header().Get("X-Frame-Options") != "" {
		t.Errorf("upstream X-Frame-Options must be stripped, got %q", rec.Header().Get("X-Frame-Options"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", rec.Header().Get("X-Content-Type-Options"))
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", rec.Header().Get("Referrer-Policy"))
	}
	if rec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("CORP = %q, want same-origin", rec.Header().Get("Cross-Origin-Resource-Policy"))
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if !strings.Contains(rec.Body.String(), "LIVE HUB BOARD") || !strings.Contains(rec.Body.String(), `data-base="/__mixtape__/hub-board"`) {
		t.Errorf("expected live Hub HTML body, got %q", rec.Body.String())
	}

	// Verify ML-DSA-44 response signature over the proxied HTML bytes.
	proof := rec.Header().Get(DesktopFrontendProof)
	if proof == "" {
		t.Fatalf("missing ML-DSA-44 proof header")
	}
	if rec.Header().Get(DesktopFrontendHeader) != st.Identity.Instance() {
		t.Errorf("DesktopFrontendHeader = %q, want %q", rec.Header().Get(DesktopFrontendHeader), st.Identity.Instance())
	}
	wantProof, err := st.Identity.SignResponse(challenge, "/__mixtape__/board?embed=1&theme=dark&tab=running", http.StatusOK, "text/html; charset=utf-8", rec.Body.Bytes())
	if err != nil {
		t.Fatalf("SignResponse: %v", err)
	}
	if proof != wantProof {
		t.Errorf("ML-DSA-44 response proof mismatch")
	}

	// Verify upstream Hub saw exact allowlisted headers and zero cookies.
	if gotEmbedBase != OverlayHubBoardPrefix {
		t.Errorf("upstream X-Mixtape-Embed-Base = %q, want %q", gotEmbedBase, OverlayHubBoardPrefix)
	}
	if gotClientHdr != "cid-local-1" {
		t.Errorf("upstream X-Mixtape-Overlay-Client = %q, want cid-local-1", gotClientHdr)
	}
	if gotMachineHdr != "local-laptop" {
		t.Errorf("upstream X-Mixtape-Overlay-Machine = %q, want local-laptop", gotMachineHdr)
	}
	if gotCookie != "" {
		t.Errorf("upstream must NEVER receive Cookie header, got %q", gotCookie)
	}
	if gotAcceptEnc != "identity" {
		t.Errorf("upstream Accept-Encoding = %q, want identity", gotAcceptEnc)
	}
	if !strings.Contains(gotQuery, "embed=1") || !strings.Contains(gotQuery, "theme=dark") || !strings.Contains(gotQuery, "tab=running") {
		t.Errorf("unexpected forwarded query: %q", gotQuery)
	}
}

func TestHubBoardAutomaticLocalFallbackCases(t *testing.T) {
	t.Parallel()

	t.Run("redirect_signin_never_followed", func(t *testing.T) {
		t.Parallel()
		var signinHits atomic.Int32
		hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/signin" {
				signinHits.Add(1)
				w.Header().Set("Content-Type", "text/html")
				if _, err := io.WriteString(w, `<div id="board-root">SHOULD NEVER FOLLOW</div>`); err != nil {
					_ = err
				}
				return
			}
			http.Redirect(w, r, "/signin?next=/board", http.StatusFound)
		}))
		defer hubSrv.Close()

		st, port := newHubBoardProxyTestState(t, hubSrv.URL, hubSrv.Client())
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/board?embed=1", port), nil)
		rec := httptest.NewRecorder()
		st.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 local fallback", rec.Code)
		}
		if rec.Header().Get(OverlayBoardSourceHeader) != "local" {
			t.Errorf("X-Mixtape-Board-Source = %q, want local", rec.Header().Get(OverlayBoardSourceHeader))
		}
		if signinHits.Load() != 0 {
			t.Errorf("proxy followed redirect to /signin (%d hits)!", signinHits.Load())
		}
		if !strings.Contains(rec.Body.String(), `id="board-root"`) || strings.Contains(rec.Body.String(), "SHOULD NEVER FOLLOW") {
			t.Errorf("expected local board HTML fallback")
		}
	})

	t.Run("hub_500_falls_back_to_local", func(t *testing.T) {
		t.Parallel()
		hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer hubSrv.Close()

		st, port := newHubBoardProxyTestState(t, hubSrv.URL, hubSrv.Client())
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/board?embed=1", port), nil)
		rec := httptest.NewRecorder()
		st.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Header().Get(OverlayBoardSourceHeader) != "local" {
			t.Fatalf("expected 200 local fallback on 500, got %d source=%q", rec.Code, rec.Header().Get(OverlayBoardSourceHeader))
		}
	})

	t.Run("hub_unreachable_falls_back_to_local", func(t *testing.T) {
		t.Parallel()
		// Start and immediately close a server to get an unreachable loopback port.
		closedSrv := httptest.NewServer(http.NotFoundHandler())
		closedURL := closedSrv.URL
		closedSrv.Close()

		st, port := newHubBoardProxyTestState(t, closedURL, nil)
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/board?embed=1", port), nil)
		rec := httptest.NewRecorder()
		st.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Header().Get(OverlayBoardSourceHeader) != "local" {
			t.Fatalf("expected 200 local fallback when Hub unreachable, got %d source=%q", rec.Code, rec.Header().Get(OverlayBoardSourceHeader))
		}
	})

	t.Run("local_query_param_forces_local", func(t *testing.T) {
		t.Parallel()
		var hubHits atomic.Int32
		hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hubHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			if _, err := io.WriteString(w, `<div id="board-root">HUB</div>`); err != nil {
				_ = err
			}
		}))
		defer hubSrv.Close()

		st, port := newHubBoardProxyTestState(t, hubSrv.URL, hubSrv.Client())
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/board?embed=1&local=1", port), nil)
		rec := httptest.NewRecorder()
		st.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Header().Get(OverlayBoardSourceHeader) != "local" {
			t.Fatalf("expected 200 local on ?local=1, got %d source=%q", rec.Code, rec.Header().Get(OverlayBoardSourceHeader))
		}
		if hubHits.Load() != 0 {
			t.Errorf("?local=1 must not contact Hub, got %d hits", hubHits.Load())
		}
	})

	t.Run("hub_board_subroute_falls_back_mid_session", func(t *testing.T) {
		t.Parallel()
		closedSrv := httptest.NewServer(http.NotFoundHandler())
		closedURL := closedSrv.URL
		closedSrv.Close()

		st, port := newHubBoardProxyTestState(t, closedURL, nil)
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/hub-board/board?embed=1", port), nil)
		rec := httptest.NewRecorder()
		st.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Header().Get(OverlayBoardSourceHeader) != "local" {
			t.Fatalf("expected /__mixtape__/hub-board/board to fall back to local, got %d source=%q", rec.Code, rec.Header().Get(OverlayBoardSourceHeader))
		}
	})
}

func TestHubBoardStrictPathAllowlistAndMethods(t *testing.T) {
	t.Parallel()

	var hubHits atomic.Int32
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hubHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer hubSrv.Close()

	st, port := newHubBoardProxyTestState(t, hubSrv.URL, hubSrv.Client())
	h := st.Handler()

	// Disallowed paths under /__mixtape__/hub-board/ -> strictly 404.
	for _, p := range []string{
		"/__mixtape__/hub-board",
		"/__mixtape__/hub-board/settings",
		"/__mixtape__/hub-board/cookies",
		"/__mixtape__/hub-board/api/status",
		"/__mixtape__/hub-board/board/action",
		"/__mixtape__/hub-board/machines",
		"/__mixtape__/hub-board/signin",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, p), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}

	// Traversal / encoded separators / bad preview params -> strictly 400.
	for _, p := range []string{
		"/__mixtape__/hub-board/..",
		"/__mixtape__/hub-board/../settings",
		"/__mixtape__/hub-board/static/../settings",
		"/__mixtape__/hub-board/static/a%2fb",
		"/__mixtape__/hub-board/static//a.js",
		"/__mixtape__/hub-board/board/preview/bad%20machine/shot.png",
		"/__mixtape__/hub-board/board/preview/studio-mac/not-valid.exe",
		"/__mixtape__/hub-board/board/preview/studio-mac/a/b.png",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, p), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", p, rec.Code)
		}
	}

	// Mutations -> strictly 405 Method Not Allowed.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		for _, p := range []string{
			"/__mixtape__/hub-board/board",
			"/__mixtape__/hub-board/static/v1/board.js",
			"/__mixtape__/hub-board/board/preview/studio-mac/chart-1.html",
			"/__mixtape__/hub-board/ui/events",
		} {
			req := httptest.NewRequestWithContext(context.Background(), method, fmt.Sprintf("http://127.0.0.1:%d%s", port, p), nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s = %d, want 405", method, p, rec.Code)
			}
			if rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("%s %s Allow = %q, want \"GET, HEAD\"", method, p, rec.Header().Get("Allow"))
			}
		}
	}

	// Bad Host header -> 403.
	badHost := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://evil.example/__mixtape__/hub-board/board", nil)
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badHost)
	if badRec.Code != http.StatusForbidden {
		t.Errorf("bad Host status = %d, want 403", badRec.Code)
	}

	if hubHits.Load() != 0 {
		t.Errorf("rejected requests must never hit Hub upstream, got %d hits", hubHits.Load())
	}
}

func TestHubBoardProxyStaticAndPreviewCSP(t *testing.T) {
	t.Parallel()

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Errorf("cookie leaked to Hub on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/static/v123/board.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.Header().Set("ETag", `"abc123"`)
			w.Header().Set("Set-Cookie", "evil=1")
			if _, err := io.WriteString(w, "console.log('board');"); err != nil {
				_ = err
			}
		case "/board/preview/studio-mac/chart-1.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Set-Cookie", "preview_cookie=nope")
			w.Header().Set("Content-Security-Policy", "default-src *") // must be replaced with BoardPreviewCSP
			if _, err := io.WriteString(w, "<!doctype html><p>preview</p>"); err != nil {
				_ = err
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer hubSrv.Close()

	st, port := newHubBoardProxyTestState(t, hubSrv.URL, hubSrv.Client())
	h := st.Handler()

	// 1. Static asset proxy.
	staticReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/hub-board/static/v123/board.js", port), nil)
	staticReq.Header.Set("Cookie", "must-not-forward=1")
	staticRec := httptest.NewRecorder()
	h.ServeHTTP(staticRec, staticReq)

	if staticRec.Code != http.StatusOK {
		t.Fatalf("static proxy status = %d", staticRec.Code)
	}
	if staticRec.Header().Get("Content-Type") != "text/javascript; charset=utf-8" {
		t.Errorf("static Content-Type = %q", staticRec.Header().Get("Content-Type"))
	}
	if staticRec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("static Cache-Control = %q", staticRec.Header().Get("Cache-Control"))
	}
	if staticRec.Header().Get("Set-Cookie") != "" {
		t.Errorf("static Set-Cookie must be stripped")
	}
	if staticRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("static missing nosniff")
	}
	if staticRec.Body.String() != "console.log('board');" {
		t.Errorf("static body = %q", staticRec.Body.String())
	}

	// 2. Preview proxy strictly enforces BoardPreviewCSP (no allow-same-origin) and strips Set-Cookie.
	prevReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/hub-board/board/preview/studio-mac/chart-1.html", port), nil)
	prevReq.Header.Set("Cookie", "must-not-forward=1")
	prevRec := httptest.NewRecorder()
	h.ServeHTTP(prevRec, prevReq)

	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview proxy status = %d", prevRec.Code)
	}
	csp := prevRec.Header().Get("Content-Security-Policy")
	if csp != BoardPreviewCSP || strings.Contains(csp, "allow-same-origin") {
		t.Errorf("preview CSP = %q, want BoardPreviewCSP without allow-same-origin", csp)
	}
	if prevRec.Header().Get("Set-Cookie") != "" {
		t.Errorf("preview Set-Cookie must be stripped")
	}
	if prevRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("preview missing nosniff")
	}
	if prevRec.Body.String() != "<!doctype html><p>preview</p>" {
		t.Errorf("preview body = %q", prevRec.Body.String())
	}
}

func TestHubBoardProxySSEStreamingAndCleanCancellation(t *testing.T) {
	t.Parallel()

	upstreamDone := make(chan struct{})
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ui/events" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Set-Cookie", "never=1")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", "never=1")
		w.WriteHeader(http.StatusOK)
		fl, okFl := w.(http.Flusher)
		if _, err := io.WriteString(w, "event: state\ndata: {\"gen\":42,\"topic\":\"board\"}\n\n"); err != nil {
			_ = err
		}
		if okFl && fl != nil {
			fl.Flush()
		}
		<-r.Context().Done()
		close(upstreamDone)
	}))
	defer hubSrv.Close()

	st, _ := newHubBoardProxyTestState(t, hubSrv.URL, hubSrv.Client())
	ovSrv := httptest.NewServer(st.Handler())
	defer ovSrv.Close()
	// Bind actual port so hostAllowed passes.
	var boundPort uint16
	if _, err := fmt.Sscanf(ovSrv.URL, "http://127.0.0.1:%d", &boundPort); err != nil {
		t.Fatalf("parse ovSrv port from %q: %v", ovSrv.URL, err)
	}
	st.SetPort(boundPort)

	// 1. HEAD auth probe works and strips Set-Cookie.
	headReq, err := http.NewRequestWithContext(context.Background(), http.MethodHead, ovSrv.URL+"/__mixtape__/hub-board/ui/events", nil)
	if err != nil {
		t.Fatalf("new HEAD request: %v", err)
	}
	headResp, err := ovSrv.Client().Do(headReq)
	if err != nil {
		t.Fatalf("HEAD /ui/events: %v", err)
	}
	if cErr := headResp.Body.Close(); cErr != nil {
		t.Fatalf("close HEAD body: %v", cErr)
	}
	if headResp.StatusCode != http.StatusOK || headResp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("HEAD /ui/events status=%d set-cookie=%q", headResp.StatusCode, headResp.Header.Get("Set-Cookie"))
	}

	// 2. GET streams SSE frames immediately and cancels cleanly on client disconnect.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ovSrv.URL+"/__mixtape__/hub-board/ui/events", nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	sseResp, err := ovSrv.Client().Do(sseReq)
	if err != nil {
		t.Fatalf("GET /ui/events: %v", err)
	}
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /ui/events status = %d", sseResp.StatusCode)
	}
	if sseResp.Header.Get("Set-Cookie") != "" {
		t.Errorf("SSE Set-Cookie must be stripped")
	}
	if !strings.Contains(sseResp.Header.Get("Cache-Control"), "no-store") {
		t.Errorf("SSE Cache-Control = %q, want no-store", sseResp.Header.Get("Cache-Control"))
	}

	scanner := bufio.NewScanner(sseResp.Body)
	var lines []string
	for scanner.Scan() {
		line := scanner.Text()
		lines = append(lines, line)
		if line == "" {
			break
		}
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, `event: state`) || !strings.Contains(joined, `"gen":42`) {
		t.Errorf("unexpected SSE frame: %q", joined)
	}

	// Closing client cancels upstream SSE cleanly.
	cancel()
	if cErr := sseResp.Body.Close(); cErr != nil {
		t.Fatalf("close SSE body: %v", cErr)
	}

	select {
	case <-upstreamDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("upstream SSE handler did not exit after client disconnect")
	}
}
