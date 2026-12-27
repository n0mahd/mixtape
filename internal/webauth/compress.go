package webauth

import (
	"bytes"
	"compress/gzip"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// MinCompressSize is the minimum response payload size eligible for dynamic
// compression (1 KiB), matching crates/mixtape-web/src/compress.rs.
const MinCompressSize = 1024

// DefaultCSP is the Hub's strict Content-Security-Policy matching
// crates/mixtape-web/src/lib.rs.
const DefaultCSP = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; " +
	"img-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// FramesSelfCSP is DefaultCSP extended with frame-src 'self' for the artifact
// preview host page (/artifacts/{slug}).
const FramesSelfCSP = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; " +
	"img-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-src 'self'; frame-ancestors 'none'"

// DefaultPermissionsPolicy restricts browser hardware/tracking APIs.
const DefaultPermissionsPolicy = "camera=(), microphone=(), geolocation=(), interest-cohort=()"

var compressibleMIMEKinds = []string{
	"text/html",
	"application/json",
	"text/plain",
	"image/svg+xml",
	"text/css",
	"application/javascript",
	"text/javascript",
}

var neverCompressPrefixes = []string{
	"/gateway/",
	"/api/source/",
	"/install/",
	"/setup/",
	"/mcp/approve/",
	"/mcp/connect/",
	"/board/preview/",
	"/api/board/preview/",
}

var neverCompressExact = map[string]struct{}{
	"/gateway":                {},
	"/oauth/authorize":        {},
	"/oauth/register":         {},
	"/oauth/token":            {},
	"/api/events":             {},
	"/ui/events":              {},
	"/install":                {},
	"/api/pair":               {},
	"/api/cookies/sync":       {},
	"/api/gateway/token":      {},
	"/api/admin/pair-code":    {},
	"/settings/tokens":        {},
	"/settings/tunnel":        {},
	"/machines/pair":          {},
	"/api/ui/action":          {},
	"/preview/markdown":       {},
	"/auth/recovery/generate": {},
	"/auth/recovery/redeem":   {},
}

// NeverCompressPath reports whether path must never be compressed regardless
// of headers (secrets, tokens, streaming endpoints, pre-compressed packs).
func NeverCompressPath(path string) bool {
	if _, exact := neverCompressExact[path]; exact {
		return true
	}
	for _, prefix := range neverCompressPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// TrustedOriginForCompression enforces the BREACH origin wall:
//   - Sec-Fetch-Site: same-origin or none -> allowed
//   - any other Sec-Fetch-Site (cross-site, same-site, etc.) -> refused
//   - absent Sec-Fetch-Site -> allowed ONLY if no session cookie (__Host-mixtape
//     or mixtape) is present on the request
func TrustedOriginForCompression(h http.Header) bool {
	sfs := h.Values("Sec-Fetch-Site")
	if len(sfs) > 0 {
		if len(sfs) != 1 {
			return false
		}
		return sfs[0] == "same-origin" || sfs[0] == "none"
	}
	for _, rawCookie := range h.Values("Cookie") {
		for pair := range strings.SplitSeq(rawCookie, ";") {
			k, _, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if ok && (k == CookieName || k == LocalCookieName) {
				return false
			}
		}
	}
	return true
}

// MayCompress reports whether a request to path with headers h passes the
// BREACH gate and may receive a dynamically compressed response.
func MayCompress(path string, h http.Header) bool {
	return !NeverCompressPath(path) && TrustedOriginForCompression(h)
}

// IsCompressibleContentType reports whether ct (ignoring parameters such as
// "; charset=utf-8") is on Mixtape's dynamic text allowlist.
func IsCompressibleContentType(ct string) bool {
	kind, _, _ := strings.Cut(ct, ";")
	kind = strings.TrimSpace(kind)
	for _, allowed := range compressibleMIMEKinds {
		if strings.EqualFold(kind, allowed) {
			return true
		}
	}
	return false
}

// Compressor defines a pluggable HTTP content-encoding compressor. GzipEncoder
// is provided using Go stdlib compress/gzip; Brotli or another encoder can be
// plugged in later without changing go.mod here.
type Compressor interface {
	Encoding() string
	NewWriter(w io.Writer) (io.WriteCloser, error)
}

// GzipEncoder compresses responses with stdlib compress/gzip at level 5
// (matching Rust's CompressionLevel::Precise(5)).
type GzipEncoder struct {
	Level int
}

// DefaultGzipEncoder returns a GzipEncoder configured at compression level 5.
func DefaultGzipEncoder() GzipEncoder {
	return GzipEncoder{Level: 5}
}

// Encoding returns "gzip".
func (GzipEncoder) Encoding() string { return "gzip" }

var gzipLevel5Pool = sync.Pool{
	New: func() any {
		zw, err := gzip.NewWriterLevel(io.Discard, 5)
		if err != nil {
			return nil
		}
		return zw
	},
}

type pooledGzipWriter struct {
	zw     *gzip.Writer
	pool   *sync.Pool
	closed atomic.Bool
	failed atomic.Bool
}

func (p *pooledGzipWriter) Write(b []byte) (int, error) {
	if p.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	n, err := p.zw.Write(b)
	if err != nil {
		p.failed.Store(true)
	}
	return n, err
}

func (p *pooledGzipWriter) Close() error {
	if !p.closed.CompareAndSwap(false, true) {
		return nil
	}
	zw := p.zw
	p.zw = nil
	if zw == nil {
		return nil
	}
	err := zw.Close()
	if err == nil && !p.failed.Load() {
		zw.Reset(io.Discard)
		p.pool.Put(zw)
	}
	return err
}

// NewWriter creates or reuses a pooled gzip writer wrapping w.
func (g GzipEncoder) NewWriter(w io.Writer) (io.WriteCloser, error) {
	level := g.Level
	if level == 0 {
		level = 5
	}
	if level == 5 {
		if v := gzipLevel5Pool.Get(); v != nil {
			if zw, ok := v.(*gzip.Writer); ok && zw != nil {
				zw.Reset(w)
				return &pooledGzipWriter{zw: zw, pool: &gzipLevel5Pool}, nil
			}
		}
	}
	return gzip.NewWriterLevel(w, level)
}

// ArtifactPassthroughMarker is implemented by security-header response writers
// so sandboxed artifact and Work Board preview handlers can keep their own CSP
// and security headers untouched.
type ArtifactPassthroughMarker interface {
	SetArtifactPassthrough()
}

// MarkArtifactPassthrough marks w so the hub's security-headers middleware
// preserves handler-set sandbox headers (stripping HSTS only on localhost).
func MarkArtifactPassthrough(w http.ResponseWriter) {
	for range 32 {
		if w == nil {
			return
		}
		if m, ok := w.(ArtifactPassthroughMarker); ok {
			m.SetArtifactPassthrough()
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// NoCompressMarker is implemented by response writers wrapped with
// CompressMiddleware so handlers showing one-time secrets or streaming bodies
// can opt out of compression dynamically.
type NoCompressMarker interface {
	SetNoCompress()
}

// MarkNoCompress marks w as never compressible (equivalent to Rust's
// NoCompress response extension). Safe to call on any http.ResponseWriter,
// including wrappers implementing Unwrap() http.ResponseWriter.
func MarkNoCompress(w http.ResponseWriter) {
	for range 32 {
		if w == nil {
			return
		}
		if m, ok := w.(NoCompressMarker); ok {
			m.SetNoCompress()
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// acceptsEncoding checks whether Accept-Encoding permits encoding with q > 0.
func acceptsEncoding(h http.Header, encoding string) bool {
	for _, headerVal := range h.Values("Accept-Encoding") {
		for item := range strings.SplitSeq(headerVal, ",") {
			token, params, hasParams := strings.Cut(strings.TrimSpace(item), ";")
			if !strings.EqualFold(strings.TrimSpace(token), encoding) {
				continue
			}
			if !hasParams {
				return true
			}
			return qualityAllows(params)
		}
	}
	return false
}

// qualityAllows parses RFC 9110 q= parameters and reports whether the resulting
// quality value is strictly positive (and valid, <= 1). Absent q= defaults to 1.
func qualityAllows(params string) bool {
	allowed := true
	for param := range strings.SplitSeq(params, ";") {
		param = strings.TrimSpace(param)
		if param == "" {
			continue
		}
		k, v, ok := strings.Cut(param, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(q) || q <= 0 || q > 1 {
			return false
		}
		allowed = true
	}
	return allowed
}

// CompressMiddleware applies Mixtape's BREACH-safe compression gate and
// compresses eligible responses >= MinCompressSize using enc (defaults to
// DefaultGzipEncoder() if nil).
//
// Streaming responses (those calling Flush before MinCompressSize bytes, or
// marked via MarkNoCompress, or on NeverCompressPath) are never compressed.
func CompressMiddleware(enc Compressor) func(http.Handler) http.Handler {
	if enc == nil {
		enc = DefaultGzipEncoder()
	}
	encoding := enc.Encoding()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/sw.js" {
				// Static assets handle their own precompressed gzip negotiation.
				next.ServeHTTP(w, r)
				return
			}
			if !MayCompress(r.URL.Path, r.Header) || !acceptsEncoding(r.Header, encoding) {
				// Strip Accept-Encoding downstream so nothing else compresses.
				rCopy := r.Clone(r.Context())
				rCopy.Header.Del("Accept-Encoding")
				next.ServeHTTP(w, rCopy)
				return
			}
			cw := &compressResponseWriter{
				ResponseWriter: w,
				enc:            enc,
				encoding:       encoding,
				status:         http.StatusOK,
			}
			defer func() {
				if err := cw.finish(); err != nil {
					_ = err
				}
			}()
			next.ServeHTTP(cw, r)
		})
	}
}

type compressResponseWriter struct {
	http.ResponseWriter
	enc         Compressor
	encoding    string
	status      int
	wroteHeader bool
	noCompress  bool
	decided     bool
	compressing bool
	buf         bytes.Buffer
	zw          io.WriteCloser
}

func (w *compressResponseWriter) SetNoCompress() {
	w.noCompress = true
}

func (w *compressResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *compressResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status = code
	w.wroteHeader = true
	if code == http.StatusNoContent || code == http.StatusNotModified || (code >= 100 && code < 200) {
		w.noCompress = true
		w.decided = true
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *compressResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	if w.decided {
		if w.compressing && w.zw != nil {
			return w.zw.Write(p)
		}
		return w.ResponseWriter.Write(p)
	}
	if w.noCompress || w.Header().Get("Content-Encoding") != "" {
		w.startPlain()
		return w.ResponseWriter.Write(p)
	}
	if _, err := w.buf.Write(p); err != nil {
		return 0, err
	}
	if w.buf.Len() < MinCompressSize {
		return len(p), nil
	}
	if !w.shouldCompressNow() {
		w.startPlain()
		if _, err := w.ResponseWriter.Write(w.buf.Bytes()); err != nil { // #nosec G705 -- transparent compression middleware passthrough
			return 0, err
		}
		w.buf.Reset()
		return len(p), nil
	}
	if err := w.startCompressed(); err != nil {
		// Fall back to identity if compressor init fails.
		w.startPlain()
		if _, wErr := w.ResponseWriter.Write(w.buf.Bytes()); wErr != nil { // #nosec G705 -- transparent compression middleware passthrough
			return 0, wErr
		}
		w.buf.Reset()
		return len(p), nil
	}
	if _, err := w.zw.Write(w.buf.Bytes()); err != nil {
		return 0, err
	}
	w.buf.Reset()
	return len(p), nil
}

// Flush immediately disables compression for streaming responses (such as SSE)
// and flushes buffered bytes unmodified.
func (w *compressResponseWriter) Flush() {
	if !w.decided {
		w.noCompress = true
		w.startPlain()
		if w.buf.Len() > 0 {
			if _, err := w.ResponseWriter.Write(w.buf.Bytes()); err != nil {
				_ = err
			}
			w.buf.Reset()
		}
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *compressResponseWriter) shouldCompressNow() bool {
	if w.noCompress || w.Header().Get("Content-Encoding") != "" {
		return false
	}
	ct := w.Header().Get("Content-Type")
	if ct == "" {
		ct = http.DetectContentType(w.buf.Bytes())
	}
	return IsCompressibleContentType(ct)
}

func (w *compressResponseWriter) startPlain() {
	if w.decided {
		return
	}
	w.decided = true
	w.compressing = false
	w.ResponseWriter.WriteHeader(w.status)
}

func (w *compressResponseWriter) startCompressed() error {
	zw, err := w.enc.NewWriter(w.ResponseWriter)
	if err != nil {
		return err
	}
	w.decided = true
	w.compressing = true
	w.zw = zw
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Encoding", w.encoding)
	appendVary(w.Header(), "Accept-Encoding")
	w.ResponseWriter.WriteHeader(w.status)
	return nil
}

func (w *compressResponseWriter) finish() error {
	if w.compressing && w.zw != nil {
		err := w.zw.Close()
		w.zw = nil
		return err
	}
	if !w.decided && (w.wroteHeader || w.buf.Len() > 0) {
		w.startPlain()
		if w.buf.Len() > 0 {
			_, err := w.ResponseWriter.Write(w.buf.Bytes())
			w.buf.Reset()
			return err
		}
	}
	return nil
}

func appendVary(h http.Header, value string) {
	for _, existing := range h.Values("Vary") {
		for part := range strings.SplitSeq(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}
	h.Add("Vary", value)
}

// ---------------------------------------------------------------- security headers

// SecurityHeadersOptions configures per-response security header overrides.
type SecurityHeadersOptions struct {
	// EmitHSTS sets Strict-Transport-Security: max-age=31536000 (disable on http://localhost).
	EmitHSTS bool
	// FramesSelf switches CSP from DefaultCSP to FramesSelfCSP.
	FramesSelf bool
	// FormActionOrigin optionally appends one safe http/https origin to form-action.
	FormActionOrigin string
	// Immutable prevents setting Cache-Control: no-store on immutable/static responses.
	Immutable bool
	// ArtifactPassthrough preserves artifact-specific headers and only strips HSTS when !EmitHSTS.
	ArtifactPassthrough bool
}

// IsSafeCSPOrigin validates an origin before interpolating it into a CSP
// directive (matches crates/mixtape-web/src/lib.rs is_safe_csp_origin).
func IsSafeCSPOrigin(origin string) bool {
	if !strings.HasPrefix(origin, "https://") && !strings.HasPrefix(origin, "http://") {
		return false
	}
	for i := range len(origin) {
		b := origin[i]
		alnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		allowed := alnum || b == '.' || b == ':' || b == '/' || b == '[' || b == ']' || b == '-'
		if !allowed {
			return false
		}
	}
	return true
}

// ApplySecurityHeaders applies Mixtape's exact security headers to h.
func ApplySecurityHeaders(h http.Header, opts SecurityHeadersOptions) {
	if opts.ArtifactPassthrough {
		if !opts.EmitHSTS {
			h.Del("Strict-Transport-Security")
		}
		return
	}

	csp := DefaultCSP
	if opts.FormActionOrigin != "" && IsSafeCSPOrigin(opts.FormActionOrigin) {
		csp = strings.Replace(DefaultCSP, "form-action 'self'", "form-action 'self' "+opts.FormActionOrigin, 1)
	} else if opts.FramesSelf {
		csp = FramesSelfCSP
	}

	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Permissions-Policy", DefaultPermissionsPolicy)
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if opts.EmitHSTS {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	} else {
		h.Del("Strict-Transport-Security")
	}
	if !opts.Immutable {
		h.Set("Cache-Control", "no-store")
	}
}

// SecurityHeadersMiddleware wraps next to apply Mixtape's exact security
// headers on every response (skipping Cache-Control: no-store on /static/* and
// /sw.js).
func SecurityHeadersMiddleware(emitHSTS bool) func(http.Handler) http.Handler {
	return SecurityHeadersMiddlewareDynamic(func() bool { return emitHSTS })
}

// SecurityHeadersMiddlewareDynamic wraps next to apply Mixtape's exact security
// headers on every response, evaluating emitHSTS dynamically per request so
// live origin migrations (e.g. http://localhost -> https://<host>) take effect
// immediately.
func SecurityHeadersMiddlewareDynamic(emitHSTS func() bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			isStatic := strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/sw.js"
			hsts := true
			if emitHSTS != nil {
				hsts = emitHSTS()
			}
			ApplySecurityHeaders(w.Header(), SecurityHeadersOptions{
				EmitHSTS:  hsts,
				Immutable: isStatic,
			})
			next.ServeHTTP(w, r)
		})
	}
}
