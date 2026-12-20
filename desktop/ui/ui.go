// Package ui embeds Mixtape Desktop's unpaired onboarding, offline fallback, and
// isolated Tier B passkey PIN prompt HTML/CSS/JS assets, serving them strictly over an
// ephemeral 127.0.0.1 loopback listener with strict CSP and zero innerHTML.
package ui

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed index.html app.css app.js passkey-prompt.html passkey-prompt.js theme.js mark.svg
var assets embed.FS

// StrictCSP locks local onboarding and passkey-prompt pages to same-origin static assets
// with zero inline scripts, zero network fetch/XHR, and zero framing.
const StrictCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'none'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'"

var allowedFiles = map[string]struct {
	file        string
	contentType string
}{
	"/":                    {file: "index.html", contentType: "text/html; charset=utf-8"},
	"/index.html":          {file: "index.html", contentType: "text/html; charset=utf-8"},
	"/passkey-prompt.html": {file: "passkey-prompt.html", contentType: "text/html; charset=utf-8"},
	"/app.css":             {file: "app.css", contentType: "text/css; charset=utf-8"},
	"/app.js":              {file: "app.js", contentType: "application/javascript; charset=utf-8"},
	"/passkey-prompt.js":   {file: "passkey-prompt.js", contentType: "application/javascript; charset=utf-8"},
	"/theme.js":            {file: "theme.js", contentType: "application/javascript; charset=utf-8"},
	"/mark.svg":            {file: "mark.svg", contentType: "image/svg+xml"},
}

// Server serves the embedded local desktop UI assets over an ephemeral 127.0.0.1 port.
type Server struct {
	origin   string
	listener net.Listener
	httpSrv  *http.Server
	mu       sync.Mutex
	closed   bool
}

// NewHandler returns an http.Handler serving the allowlisted embedded UI files with strict CSP.
// When promptOnly is true, only passkey-prompt assets are served (isolating the PIN modal).
func NewHandler(promptOnly bool) http.Handler {
	return NewHandlerWithHost(promptOnly, "")
}

// NewHandlerWithHost returns an http.Handler like NewHandler that also pins r.Host
// to expectedHost (e.g. "127.0.0.1:<port>") when non-empty, rejecting mismatched
// Host headers with 421 Misdirected Request to defend against DNS rebinding.
func NewHandlerWithHost(promptOnly bool, expectedHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if expectedHost != "" && r.Host != expectedHost {
			http.Error(w, "misdirected host", http.StatusMisdirectedRequest)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := r.URL.Path
		if promptOnly && (p == "/" || p == "/index.html" || p == "/app.js") {
			http.NotFound(w, r)
			return
		}
		entry, ok := allowedFiles[p]
		if !ok {
			http.NotFound(w, r)
			return
		}
		data, err := assets.ReadFile(entry.file)
		if err != nil {
			http.Error(w, "asset unavailable", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", entry.contentType)
		h.Set("Content-Security-Policy", StrictCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			if _, wErr := w.Write(data); wErr != nil {
				_ = wErr
			}
		}
	})
}

// Start binds an ephemeral 127.0.0.1:0 HTTP server for the embedded local UI assets.
func Start(promptOnly bool) (*Server, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("bind local UI server: %w", err)
	}
	boundHost := ln.Addr().String()
	origin := "http://" + boundHost
	srv := &http.Server{
		Handler:           NewHandlerWithHost(promptOnly, boundHost),
		ReadHeaderTimeout: 5 * time.Second,
	}
	s := &Server{
		origin:   origin,
		listener: ln,
		httpSrv:  srv,
	}
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			_ = serveErr
		}
	}()
	return s, nil
}

// Origin returns the canonical http://127.0.0.1:<port> origin of this local UI server.
func (s *Server) Origin() string {
	if s == nil {
		return ""
	}
	return s.origin
}

// URL builds a full URL for path (e.g. "/index.html" or "/passkey-prompt.html").
func (s *Server) URL(path string) string {
	if s == nil {
		return ""
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return s.origin + path
}

// Close shuts down the local UI server cleanly.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.httpSrv.Shutdown(ctx)
}
