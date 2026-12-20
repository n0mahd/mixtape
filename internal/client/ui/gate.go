// Package ui implements Local Mixtape (`mxtp ui`), a loopback-only web UI
// served on 127.0.0.1 with a per-start URL path secret, strict Host/Origin/CSRF
// checks, strict CSP headers, and zero innerHTML.
package ui

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// AliveSentinel is returned by GET /alive so another `mxtp ui` invocation can
// verify the running listener is still Local Mixtape.
const AliveSentinel = "local-mixtape"

// CSPHeader is the strict Content-Security-Policy applied to every Local Mixtape response.
const CSPHeader = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// Gate holds the per-start loopback address, URL path secret, CSRF token, and
// idle activity clock for one Local Mixtape server instance.
type Gate struct {
	port     uint16
	secret   string
	csrf     string
	lastSeen atomic.Int64
}

// NewGate generates fresh 256-bit cryptographically random path and CSRF tokens
// for a Local Mixtape listener bound to 127.0.0.1:port.
func NewGate(port uint16) (*Gate, error) {
	sec, err := randomHex32()
	if err != nil {
		return nil, err
	}
	csrf, err := randomHex32()
	if err != nil {
		return nil, err
	}
	g := &Gate{
		port:   port,
		secret: sec,
		csrf:   csrf,
	}
	g.Touch()
	return g, nil
}

func randomHex32() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// Host returns the exact required Host header (`127.0.0.1:<port>`).
func (g *Gate) Host() string {
	return fmt.Sprintf("127.0.0.1:%d", g.port)
}

// Origin returns the exact required Origin header (`http://127.0.0.1:<port>`).
func (g *Gate) Origin() string {
	return fmt.Sprintf("http://127.0.0.1:%d", g.port)
}

// Base returns the path prefix `/<secret>/` shared by every link and form action.
func (g *Gate) Base() string {
	return "/" + g.secret + "/"
}

// Address returns the full authenticated loopback URL (`http://127.0.0.1:<port>/<secret>/`).
func (g *Gate) Address() string {
	return g.Origin() + g.Base()
}

// CSRF returns the per-start CSRF token embedded in POST forms.
func (g *Gate) CSRF() string {
	return g.csrf
}

// CSRFOK checks sent against the gate's CSRF token in constant time.
func (g *Gate) CSRFOK(sent string) bool {
	return constantTimeStringEqual(sent, g.csrf)
}

// Touch updates the last-request timestamp for idle shutdown tracking.
func (g *Gate) Touch() {
	g.lastSeen.Store(time.Now().Unix())
}

// IdleSeconds returns how many seconds have elapsed since the last valid request.
func (g *Gate) IdleSeconds() int64 {
	now := time.Now().Unix()
	last := g.lastSeen.Load()
	if now <= last {
		return 0
	}
	return now - last
}

// SameOrigin verifies that a state-changing request carries either the exact
// loopback Origin header or `Sec-Fetch-Site: same-origin` when Origin is absent.
func (g *Gate) SameOrigin(h http.Header) bool {
	if origin := h.Get("Origin"); origin != "" {
		return origin == g.Origin()
	}
	return h.Get("Sec-Fetch-Site") == "same-origin"
}

// StripSecret validates that reqPath starts with `/<secret>` (in constant time)
// and returns the inner route path starting with `/`.
func (g *Gate) StripSecret(reqPath string) (string, bool) {
	rest, ok := strings.CutPrefix(reqPath, "/")
	if !ok {
		return "", false
	}
	first, after, hasSlash := strings.Cut(rest, "/")
	if !constantTimeStringEqual(first, g.secret) {
		return "", false
	}
	if !hasSlash || after == "" {
		return "/", true
	}
	return "/" + after, true
}

// Wrap protects next with strict Host, URL-secret, SameOrigin, and security headers.
func (g *Gate) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != g.Host() {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		innerPath, ok := g.StripSecret(r.URL.Path)
		if !ok {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !g.SameOrigin(r.Header) {
				http.Error(w, "Changes are accepted only from Local Mixtape's own page.", http.StatusForbidden)
				return
			}
		}
		g.Touch()

		isStatic := strings.HasPrefix(innerPath, "/static/")
		setSecurityHeaders(w.Header(), isStatic)

		r2 := r.Clone(r.Context())
		u2 := *r.URL
		u2.Path = innerPath
		u2.RawPath = ""
		r2.URL = &u2
		next.ServeHTTP(w, r2)
	})
}

func setSecurityHeaders(h http.Header, isStatic bool) {
	h.Set("Content-Security-Policy", CSPHeader)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), interest-cohort=()")
	if isStatic {
		h.Set("Cache-Control", "no-cache")
	} else {
		h.Set("Cache-Control", "no-store")
	}
}

func constantTimeStringEqual(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// WellFormedLocalAddress checks that addr matches `http://127.0.0.1:<port>/<64-hex>/`.
func WellFormedLocalAddress(addr string) bool {
	rest, ok := strings.CutPrefix(addr, "http://127.0.0.1:")
	if !ok {
		return false
	}
	portStr, tail, ok := strings.Cut(rest, "/")
	if !ok || portStr == "" || len(portStr) > 5 {
		return false
	}
	portVal := 0
	for i := 0; i < len(portStr); i++ {
		c := portStr[i]
		if c < '0' || c > '9' {
			return false
		}
		portVal = portVal*10 + int(c-'0')
	}
	if portVal < 1 || portVal > 65535 {
		return false
	}
	sec, ok := strings.CutSuffix(tail, "/")
	if !ok || len(sec) != 64 {
		return false
	}
	for i := 0; i < len(sec); i++ {
		c := sec[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
