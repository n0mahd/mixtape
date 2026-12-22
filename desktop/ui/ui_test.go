package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedUIServerHeadersAndIsolation(t *testing.T) {
	ctx := context.Background()
	mainHandler := NewHandler(false)
	for _, path := range []string{"/", "/index.html", "/app.css", "/app.js", "/theme.js", "/mark.svg", "/passkey-prompt.html", "/passkey-prompt.js"} {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mainHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != StrictCSP {
			t.Fatalf("GET %s CSP = %q, want %q", path, got, StrictCSP)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("GET %s X-Content-Type-Options = %q", path, got)
		}
		if strings.Contains(rec.Body.String(), "innerHTML") || strings.Contains(rec.Body.String(), "outerHTML") {
			t.Fatalf("embedded asset %s contains forbidden innerHTML/outerHTML", path)
		}
	}

	// Non-GET/HEAD methods refused.
	postReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/index.html", nil)
	postRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /index.html = %d, want 405", postRec.Code)
	}

	// promptOnly server blocks onboarding index.html & app.js while serving passkey-prompt.html.
	promptHandler := NewHandler(true)
	for _, blocked := range []string{"/", "/index.html", "/app.js"} {
		rec := httptest.NewRecorder()
		promptHandler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, blocked, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("promptOnly GET %s = %d, want 404", blocked, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	promptHandler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/passkey-prompt.html", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("promptOnly GET /passkey-prompt.html = %d, want 200", rec.Code)
	}
}

func TestEmbeddedUIServerHostPinning(t *testing.T) {
	ctx := context.Background()
	srv, err := Start(false)
	if err != nil {
		t.Fatalf("Start(false) failed: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Logf("close ui server: %v", closeErr)
		}
	})

	client := &http.Client{}

	// Matching Host header succeeds.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL("/index.html"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET matching host failed: %v", err)
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET matching host = %d, want 200", resp.StatusCode)
	}

	// Mismatched Host headers (DNS rebinding / wrong port) are rejected with 421.
	for _, badHost := range []string{"evil.example:80", "localhost:8080", "127.0.0.1:1"} {
		badReq, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL("/index.html"), nil)
		if err != nil {
			t.Fatal(err)
		}
		badReq.Host = badHost
		badResp, err := client.Do(badReq)
		if err != nil {
			t.Fatalf("GET with Host=%q failed: %v", badHost, err)
		}
		if closeErr := badResp.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if badResp.StatusCode != http.StatusMisdirectedRequest {
			t.Fatalf("GET with Host=%q = %d, want 421", badHost, badResp.StatusCode)
		}
	}
}

func TestMainRailMatchesLiveHubOrder(t *testing.T) {
	ctx := context.Background()
	rec := httptest.NewRecorder()
	NewHandler(false).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/index.html", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /index.html = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	wantPaths := []string{
		`data-hub-path="/"`,
		`data-hub-path="/board"`,
		`data-hub-path="/skills"`,
		`data-hub-path="/instructions"`,
		`data-hub-path="/memory"`,
		`data-hub-path="/hooks"`,
		`data-hub-path="/mcp"`,
		`data-hub-path="/cookies"`,
		`data-hub-path="/machines"`,
		`data-hub-path="/artifacts"`,
		`data-hub-path="/settings"`,
	}
	prev := -1
	for _, needle := range wantPaths {
		idx := strings.Index(body, needle)
		if idx == -1 {
			t.Fatalf("index.html missing rail entry %s", needle)
		}
		if idx <= prev {
			t.Fatalf("index.html rail entry %s appeared out of order (idx=%d <= prev=%d)", needle, idx, prev)
		}
		prev = idx
	}
}

func TestAppJSInitialHashFocusAppUpdates(t *testing.T) {
	ctx := context.Background()
	rec := httptest.NewRecorder()
	NewHandler(false).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/app.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /app.js = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, needle := range []string{
		`window.location.hash === "#app-updates"`,
		`focusAppUpdates();`,
	} {
		if !strings.Contains(body, needle) {
			t.Fatalf("app.js missing %q for initial #app-updates focus", needle)
		}
	}
}
