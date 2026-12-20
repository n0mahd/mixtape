// Package hubapi implements the non-HTML programmatic, machine sync, Core MCP
// (35 tools), Admin JSON, Artifacts, Cookie Sync, Live Work Board, Gateway
// mount, and OAuth 2.1 Authorization Server subsystems of Mixtape Hub in pure Go.
//
// It also owns the shared Hub runtime composition struct ([State] / [Writer]),
// sliced snapshot cache ([Slices]), transactional git change pipeline
// ([CommitAs]), owner-only SHA-256 flag dismissals ([FlagAcks]), and Dreaming
// policy/run store ([DreamRuns]) so both programmatic APIs and the HTML UI
// layer share one authoritative state.
package hubapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// DefaultMaxJSONBody caps small JSON API request bodies (2 MiB).
	DefaultMaxJSONBody int64 = 2 << 20
	// DefaultMaxSmallJSONBody caps control/admin JSON bodies (256 KiB).
	DefaultMaxSmallJSONBody int64 = 256 * 1024
)

// ErrBodyTooLarge is returned by readBoundedBody when a request body exceeds maxBytes.
var ErrBodyTooLarge = errors.New("request body exceeds maximum allowed size")

// nowUnix returns the current Unix timestamp in seconds.
func nowUnix() uint64 {
	now := time.Now().Unix()
	if now < 0 {
		return 0
	}
	return uint64(now)
}

// randomHex returns 2*n lowercase hex characters from crypto/rand.
func randomHex(nBytes int) (string, error) {
	if nBytes <= 0 {
		return "", errors.New("hubapi: invalid random byte length")
	}
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("OS randomness unavailable: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// readBoundedBody reads at most maxBytes from r.Body, returning ErrBodyTooLarge
// if more bytes are present.
func readBoundedBody(r *http.Request, maxBytes int64) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxJSONBody
	}
	lr := io.LimitReader(r.Body, maxBytes+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, ErrBodyTooLarge
	}
	return data, nil
}

// decodeBoundedJSON reads and JSON-decodes a bounded request body into dst.
func decodeBoundedJSON(r *http.Request, maxBytes int64, dst any) error {
	data, err := readBoundedBody(r, maxBytes)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("empty request body")
	}
	return json.Unmarshal(data, dst)
}

// ignoreErr explicitly marks a genuinely best-effort error (e.g. writing an
// HTTP response after headers are sent or closing a read-only handle) as ignored.
func ignoreErr(_ error) {}

// writeJSON writes a JSON response with status code and Content-Type.
func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to encode response.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, wErr := w.Write(data)
	ignoreErr(wErr)
}

// writeJSONNoCompress writes a JSON response marked NoCompress and Cache-Control: no-store.
func writeJSONNoCompress(w http.ResponseWriter, status int, v any) {
	webauth.MarkNoCompress(w)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, v)
}

type errorPayload struct {
	Error string `json:"error"`
}

// writeJSONError writes `{"error": message}` with status.
func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorPayload{Error: message})
}

// writePlain writes a plain-text UTF-8 response with status.
func writePlain(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, wErr := io.WriteString(w, text) // #nosec G705 -- plain-text response with nosniff
	ignoreErr(wErr)
}

// requestHost extracts the host cleanly from r.Host (Go's net/http promotes the
// Host header to r.Host and removes it from r.Header).
func requestHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Host)
}

// bearerFromHeader parses an "Authorization: Bearer <token>" header.
func bearerFromHeader(h http.Header) (string, bool) {
	raw := strings.TrimSpace(h.Get("Authorization"))
	if len(raw) < 7 || !strings.EqualFold(raw[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(raw[7:])
	if tok == "" {
		return "", false
	}
	return tok, true
}

// wantsJSON reports whether the request's Accept header prefers application/json.
func wantsJSON(h http.Header) bool {
	for _, val := range h.Values("Accept") {
		if strings.Contains(strings.ToLower(val), "application/json") {
			return true
		}
	}
	return false
}

// csrfHeader returns the X-Mixtape-CSRF header value, if present.
func csrfHeader(h http.Header) string {
	return strings.TrimSpace(h.Get("X-Mixtape-CSRF"))
}

// cleanControl strips control characters and trims to at most maxRunes.
func cleanControl(text string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range text {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if maxRunes > 0 && count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// formatDay formats a Unix timestamp (seconds) as YYYY-MM-DD in UTC.
func formatDay(ts uint64) string {
	if ts == 0 || ts > math.MaxInt64 {
		return "unknown"
	}
	return time.Unix(int64(ts), 0).UTC().Format("2006-01-02")
}
