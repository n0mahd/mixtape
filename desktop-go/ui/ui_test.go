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
