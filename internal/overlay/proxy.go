//go:build unix

package overlay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/internal/board"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// T3 Code custom-frontend protocol constants matching crates/mixtape-client/src/t3_overlay/proxy.rs.
const (
	DesktopFrontendHeader     = "x-t3code-desktop-frontend"
	DesktopFrontendKey        = "x-t3code-frontend-key"
	DesktopFrontendProof      = "x-t3code-frontend-proof"
	DesktopFrontendWatchPath  = "/@t3code/desktop-frontend"
	DesktopFrontendHeartbeat  = 15 * time.Second
	DefaultStartupRetryBudget = 4 * time.Second
	DesktopFrontendMaxBytes   = 64 * 1024 * 1024
	OverlayScriptPath         = "/__mixtape__/overlay.js"
	OverlayCoreScriptPath     = "/__mixtape__/overlay-core.js"
	OverlayFontPath           = "/__mixtape__/fonts/alfa-slab-one.woff2"
)

var devProxiedPathPrefixes = [...]string{"/api", "/oauth", "/.well-known", "/ws", "/mcp"}

var frontendBackendPrefixes = [...]string{
	"/api",
	"/attachments",
	"/auth",
	"/rpc",
	"/trpc",
	"/health",
	"/oauth",
	"/.well-known",
	"/mcp",
	"/ws",
}

// DesktopOpenConfig optionally overrides desktop socket/binary detection for /__mixtape__/api/open-hub.
type DesktopOpenConfig struct {
	SocketCandidates []string
	BinaryCandidates []string
	SearchPath       bool

	environFn        func() []string
	systemdShowEnvFn func(ctx context.Context) (string, error)
}

// GatewayOverride supplies an explicit (hubURL, gatewayToken) pair bypassing local config files.
type GatewayOverride struct {
	HubURL string
	Token  SecretToken
}

type boardCacheEntry struct {
	at        time.Time
	collected board.CollectedBoard
}

type boardCacheState struct {
	generation uint64
	entry      *boardCacheEntry
}

// State holds shared server state for the T3 Code overlay reverse proxy and loopback API.
type State struct {
	Paths                   Paths
	Identity                *Identity
	Upstream                *UpstreamOrigin
	FrontendDir             string
	HTTPClient              *http.Client
	Heartbeat               time.Duration
	StartupRetryBudget      time.Duration
	MaxBytes                int
	GatewayOverride         *GatewayOverride
	DesktopOpenOverride     *DesktopOpenConfig
	DisableLocalSync        bool
	T3UserdataOverride      string
	BoardT3BinOverride      string
	BoardSQLite3BinOverride string
	BoardCacheTTL           time.Duration
	BoardPreviewGrantTTL    time.Duration
	HubBoardBaseURLOverride string
	HubBoardHTTPClient      *http.Client
	HubBoardProbeTimeout    time.Duration
	Now                     func() time.Time

	port               atomic.Uint32
	syncing            atomic.Bool
	boardMu            sync.Mutex
	boardCache         boardCacheState
	boardSubs          map[chan uint64]struct{}
	hubBoardClientOnce sync.Once
	hubBoardTransport  *http.Transport
	shutdownCh         chan struct{}
	closeOnce          sync.Once
}

// NewState initializes production overlay state for paths bound on 127.0.0.1:<port>.
func NewState(paths Paths, port uint16) (*State, error) {
	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		return nil, err
	}
	upstream := NewUpstreamFromHome(paths.Home, port)
	return NewStateWithParts(paths, id, upstream, port), nil
}

// NewStateWithParts constructs overlay State from explicit dependencies (used in tests and NewState).
func NewStateWithParts(paths Paths, identity *Identity, upstream *UpstreamOrigin, port uint16) *State {
	transport := &http.Transport{
		Proxy: nil, // loopback-only, never route through system proxy
		DialContext: (&net.Dialer{
			Timeout: 5 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: 20 * time.Second,
		DisableCompression:    true,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	s := &State{
		Paths:                paths,
		Identity:             identity,
		Upstream:             upstream,
		HTTPClient:           client,
		Heartbeat:            DesktopFrontendHeartbeat,
		StartupRetryBudget:   DefaultStartupRetryBudget,
		MaxBytes:             DesktopFrontendMaxBytes,
		BoardCacheTTL:        2 * time.Second,
		BoardPreviewGrantTTL: BoardPreviewGrantTTLSecs * time.Second,
		Now:                  time.Now,
		shutdownCh:           make(chan struct{}),
	}
	s.port.Store(uint32(port))
	return s
}

// Port returns the actual bound loopback port.
func (s *State) Port() uint16 {
	return uint16(s.port.Load()) //nolint:gosec // port is always stored from a uint16.
}

// SetPort updates the bound loopback port (e.g. after binding port 0 in tests).
func (s *State) SetPort(port uint16) {
	s.port.Store(uint32(port))
	if s.Upstream != nil {
		s.Upstream.SetSelfPort(port)
	}
}

// SignalShutdown closes the shutdown channel so open SSE streams and WebSocket proxies terminate cleanly.
func (s *State) SignalShutdown() {
	s.closeOnce.Do(func() {
		close(s.shutdownCh)
	})
}

func (s *State) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Handler returns the complete HTTP handler for the overlay proxy, static assets,
// granted board previews, and Host/Origin/Bearer-gated /__mixtape__/api/* routes.
func (s *State) Handler() http.Handler {
	apiHandler := s.apiHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == DesktopFrontendWatchPath:
			s.handleWatch(w, r)
		case p == OverlayScriptPath:
			s.handleOverlayJS(w, r)
		case p == OverlayCoreScriptPath:
			s.handleOverlayCoreJS(w, r)
		case p == OverlayFontPath:
			s.handleOverlayFont(w, r)
		case strings.HasPrefix(p, OverlayStaticPrefix):
			s.handleStaticAsset(w, r)
		case p == OverlayBoardPath:
			s.handleBoardPage(w, r)
		case p == OverlayBoardEventsPath:
			s.handleBoardEvents(w, r)
		case p == OverlayHubBoardPrefix || strings.HasPrefix(p, OverlayHubBoardPrefix+"/"):
			s.handleHubBoardProxy(w, r)
		case strings.HasPrefix(p, "/__mixtape__/board-preview/"):
			s.handleBoardPreviewGranted(w, r)
		case p == "/__mixtape__/api" || strings.HasPrefix(p, "/__mixtape__/api/"):
			apiHandler.ServeHTTP(w, r)
		default:
			s.handleProxy(w, r)
		}
	})
}

// ServeWithSession binds/publishes the private 0600 overlay-session.json before serving on
// listener, shuts down gracefully when ctx is cancelled, and removes overlay-session.json
// only if still owned by this process/token.
func (s *State) ServeWithSession(ctx context.Context, listener net.Listener) error {
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return errors.New("overlay listener must be a loopback TCP listener")
	}
	if !tcpAddr.IP.IsLoopback() {
		return fmt.Errorf("refusing non-loopback overlay listener %s", tcpAddr.IP)
	}
	if tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		return fmt.Errorf("invalid overlay listener port %d", tcpAddr.Port)
	}
	actualPort := uint16(tcpAddr.Port)
	s.SetPort(actualPort)

	guard, err := PublishSession(s.Paths, actualPort, s.Identity.APIToken())
	if err != nil {
		return err
	}
	defer func() {
		guard.Cleanup()
	}()

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		serveErr := srv.Serve(listener)
		if errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- nil
			return
		}
		errCh <- serveErr
	}()

	select {
	case serveErr := <-errCh:
		s.SignalShutdown()
		return serveErr
	case <-ctx.Done():
		s.SignalShutdown()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if shutErr := srv.Shutdown(shutCtx); shutErr != nil {
			if closeErr := srv.Close(); closeErr != nil {
				_ = closeErr
			}
		}
		return <-errCh
	}
}

// IsDevProxiedPath reports whether pathname matches one of T3's backend-proxied prefixes (case-insensitive).
func IsDevProxiedPath(pathname string) bool {
	lower := strings.ToLower(pathname)
	for _, prefix := range devProxiedPathPrefixes {
		if lower == prefix || strings.HasPrefix(lower, prefix+"/") {
			return true
		}
	}
	return false
}

// ValidateProxyPath validates a raw HTTP proxy request path, rejecting traversal,
// dot-segments, backslashes, leading "//", control bytes, and encoded separators (400),
// as well as T3 backend-proxied prefixes and internal /__mixtape__ paths (404).
func ValidateProxyPath(rawPath string) int {
	if errStatus := validateBasicPathSafety(rawPath); errStatus != 0 {
		return errStatus
	}
	decoded, ok := percentDecodePath(rawPath)
	if !ok {
		return http.StatusBadRequest
	}
	if errStatus := validateBasicPathSafety(decoded); errStatus != 0 {
		return errStatus
	}

	parsed, err := url.Parse("http://127.0.0.1" + rawPath)
	if err != nil {
		return http.StatusBadRequest
	}
	norm := parsed.EscapedPath()
	normDecoded, ok := percentDecodePath(norm)
	if !ok {
		return http.StatusBadRequest
	}

	for _, cand := range []string{rawPath, decoded, norm, normDecoded} {
		lower := strings.ToLower(cand)
		if IsDevProxiedPath(lower) ||
			lower == DesktopFrontendWatchPath ||
			lower == "/__mixtape__" ||
			strings.HasPrefix(lower, "/__mixtape__/") {
			return http.StatusNotFound
		}
	}
	return 0
}

// validateWebSocketPath checks a WebSocket upgrade path for traversal/control chars (400)
// and blocks internal Mixtape / T3 handshake paths (404) while permitting live T3 WS paths.
func validateWebSocketPath(rawPath string) int {
	if errStatus := validateBasicPathSafety(rawPath); errStatus != 0 {
		return errStatus
	}
	decoded, ok := percentDecodePath(rawPath)
	if !ok {
		return http.StatusBadRequest
	}
	if errStatus := validateBasicPathSafety(decoded); errStatus != 0 {
		return errStatus
	}
	for _, cand := range []string{rawPath, decoded} {
		lower := strings.ToLower(cand)
		if lower == DesktopFrontendWatchPath ||
			lower == "/__mixtape__" ||
			strings.HasPrefix(lower, "/__mixtape__/") {
			return http.StatusNotFound
		}
	}
	return 0
}

func validateBasicPathSafety(p string) int {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsRune(p, '\\') {
		return http.StatusBadRequest
	}
	for i := range len(p) {
		if p[i] < 0x20 || p[i] == 0x7f {
			return http.StatusBadRequest
		}
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return http.StatusBadRequest
		}
	}
	return 0
}

// percentDecodePath decodes %XX escapes, rejecting malformed escapes, %00, %2f, and %5c.
func percentDecodePath(raw string) (string, bool) {
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == '%' {
			if i+2 >= len(raw) {
				return "", false
			}
			hi, ok1 := hexNibble(raw[i+1])
			lo, ok2 := hexNibble(raw[i+2])
			if !ok1 || !ok2 {
				return "", false
			}
			b := (hi << 4) | lo
			if b == 0x00 || b == '/' || b == '\\' {
				return "", false
			}
			out = append(out, b)
			i += 3
		} else {
			out = append(out, raw[i])
			i++
		}
	}
	return string(out), true
}

func hexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

func extractChallenge(h http.Header) (string, bool) {
	val := h.Get(DesktopFrontendHeader)
	if !crypto.ValidT3Challenge(val) {
		return "", false
	}
	return val, true
}

func applySecurityHeaders(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

func (s *State) handleWatch(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r, s.Port()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		writeMethodRejected(w, r)
		return
	}
	challenge, ok := extractChallenge(r.Header)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	proof, err := s.Identity.SignHandshake(challenge)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	h := w.Header()
	applySecurityHeaders(h)
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	h.Set(DesktopFrontendHeader, s.Identity.Instance())
	h.Set(DesktopFrontendKey, s.Identity.PublicKeyB64URL())
	h.Set(DesktopFrontendProof, proof)
	w.WriteHeader(http.StatusOK)

	flusher, okFlush := w.(http.Flusher)
	if !okFlush {
		flusher = nil
	}
	if _, writeErr := io.WriteString(w, fmt.Sprintf(": connected\n\nevent: ready\ndata: {\"build_id\":%q}\n\n", BuildID())); writeErr != nil {
		return
	}
	if flusher != nil {
		flusher.Flush()
	}

	hb := s.Heartbeat
	if hb <= 0 {
		hb = DesktopFrontendHeartbeat
	}
	ticker := time.NewTicker(hb)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case <-ticker.C:
			if _, writeErr := io.WriteString(w, ": ping\n\n"); writeErr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (s *State) gateOverlayAsset(w http.ResponseWriter, r *http.Request, defaultPath string) (challenge string, hasChallenge bool, pathAndQuery string, ok bool) {
	if !hostAllowed(r, s.Port()) {
		w.WriteHeader(http.StatusForbidden)
		return "", false, "", false
	}
	if r.Method != http.MethodGet {
		writeMethodRejected(w, r)
		return "", false, "", false
	}
	challenge, hasChallenge = extractChallenge(r.Header)
	if !hasChallenge && !isSameOriginFetch(r.Header) {
		applySecurityHeaders(w.Header())
		w.WriteHeader(http.StatusForbidden)
		if _, err := io.WriteString(w, "Forbidden.\n"); err != nil {
			_ = err
		}
		return "", false, "", false
	}
	pq := r.URL.RequestURI()
	if pq == "" {
		pq = defaultPath
	}
	return challenge, hasChallenge, pq, true
}

func (s *State) handleOverlayJS(w http.ResponseWriter, r *http.Request) {
	challenge, hasChallenge, pq, ok := s.gateOverlayAsset(w, r, OverlayScriptPath)
	if !ok {
		return
	}
	apiBase := fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/api", s.Port())
	script := strings.ReplaceAll(OverlayJSTemplate, "__MIXTAPE_API_BASE__", apiBase)
	script = strings.ReplaceAll(script, "__MIXTAPE_API_TOKEN__", s.Identity.APIToken().Expose())
	script = strings.ReplaceAll(script, "__MIXTAPE_BUILD_ID__", BuildID())
	s.writeSignedResponse(w, challenge, hasChallenge, pq, http.StatusOK, "application/javascript; charset=utf-8", "", []byte(script))
}

func (s *State) handleOverlayCoreJS(w http.ResponseWriter, r *http.Request) {
	challenge, hasChallenge, pq, ok := s.gateOverlayAsset(w, r, OverlayCoreScriptPath)
	if !ok {
		return
	}
	s.writeSignedResponse(w, challenge, hasChallenge, pq, http.StatusOK, "application/javascript; charset=utf-8", "", []byte(OverlayCoreJS))
}

func (s *State) handleOverlayFont(w http.ResponseWriter, r *http.Request) {
	challenge, hasChallenge, pq, ok := s.gateOverlayAsset(w, r, OverlayFontPath)
	if !ok {
		return
	}
	s.writeSignedResponse(w, challenge, hasChallenge, pq, http.StatusOK, "font/woff2", "", AlfaSlabOneWOFF2)
}

func isWebSocketUpgrade(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for tok := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

func (s *State) handleProxy(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r, s.Port()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if isWebSocketUpgrade(r) {
		s.handleWebSocketUpgrade(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeMethodRejected(w, r)
		return
	}
	rawPath := r.URL.EscapedPath()
	if rawPath == "" {
		rawPath = "/"
	}
	pq := r.URL.RequestURI()
	if pq == "" {
		pq = "/"
	}
	challenge, hasChallenge := extractChallenge(r.Header)
	rawAccept := r.Header.Get("Accept")
	accept := rawAccept
	if accept == "" {
		accept = "*/*"
	}

	if s.FrontendDir != "" {
		decoded, errStatus := validateFrontendProxyPath(rawPath)
		if errStatus != 0 {
			w.WriteHeader(errStatus)
			return
		}
		s.handleFrontendProxy(w, r, decoded, pq, challenge, hasChallenge, rawAccept, accept)
		return
	}

	if errStatus := ValidateProxyPath(rawPath); errStatus != 0 {
		w.WriteHeader(errStatus)
		return
	}
	s.proxyToUpstream(w, r, pq, challenge, hasChallenge, accept)
}

func (s *State) proxyToUpstream(
	w http.ResponseWriter,
	r *http.Request,
	pq, challenge string,
	hasChallenge bool,
	accept string,
) {
	status, contentType, upstreamCSP, body, err := s.fetchUpstream(r.Context(), pq, accept)
	if err != nil {
		s.writeSignedResponse(
			w, challenge, hasChallenge, pq,
			http.StatusBadGateway,
			"text/plain; charset=utf-8",
			"",
			[]byte(err.Error()+"\n"),
		)
		return
	}

	if status == http.StatusOK && isHTMLContentType(contentType) {
		html := string(body)
		if lastIndexASCIIFold(html, "</body>") >= 0 {
			body = []byte(InjectOverlayScript(html, upstreamCSP))
		}
	}

	s.writeSignedResponse(w, challenge, hasChallenge, pq, status, contentType, upstreamCSP, body)
}

// ValidateAndOpenFrontendDir validates that dir is an existing, non-symlink
// absolute directory (not "/") and opens it as a capability-scoped *os.Root.
func ValidateAndOpenFrontendDir(dir string) (*os.Root, error) {
	if err := validateRawFrontendDir(dir); err != nil {
		return nil, fmt.Errorf("invalid frontend directory: %w", err)
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, errors.New("frontend directory must be an absolute path")
	}
	clean := filepath.Clean(dir)
	if clean == "/" {
		return nil, errors.New("frontend directory must not be filesystem root '/'")
	}
	r, err := safefs.OpenRootNoSymlinkAncestors(clean)
	if err != nil {
		return nil, fmt.Errorf("can't open frontend directory %s: %w", clean, err)
	}
	return r.Raw(), nil
}

// ValidateFrontendDirWithIndex verifies that dir is an openable frontend
// directory containing a readable regular non-symlink index.html.
func ValidateFrontendDirWithIndex(dir string) error {
	root, err := ValidateAndOpenFrontendDir(dir)
	if err != nil {
		return err
	}
	defer closeQuietly(root)
	if _, readErr := safefs.ReadFileCapped(root, "index.html", DesktopFrontendMaxBytes); readErr != nil {
		return fmt.Errorf("frontend directory %s is missing a readable index.html: %w", dir, readErr)
	}
	return nil
}

func validateFrontendProxyPath(rawPath string) (string, int) {
	if errStatus := validateBasicPathSafety(rawPath); errStatus != 0 {
		return "", errStatus
	}
	decoded, ok := percentDecodePath(rawPath)
	if !ok {
		return "", http.StatusBadRequest
	}
	if errStatus := validateBasicPathSafety(decoded); errStatus != 0 {
		return "", errStatus
	}
	parsed, err := url.Parse("http://127.0.0.1" + rawPath)
	if err != nil {
		return "", http.StatusBadRequest
	}
	norm := parsed.EscapedPath()
	normDecoded, ok := percentDecodePath(norm)
	if !ok {
		return "", http.StatusBadRequest
	}
	for _, cand := range []string{rawPath, decoded, norm, normDecoded} {
		lower := strings.ToLower(cand)
		if lower == DesktopFrontendWatchPath ||
			lower == "/__mixtape__" ||
			strings.HasPrefix(lower, "/__mixtape__/") {
			return "", http.StatusNotFound
		}
	}
	return decoded, 0
}

func (s *State) handleFrontendProxy(
	w http.ResponseWriter,
	r *http.Request,
	decoded, pq, challenge string,
	hasChallenge bool,
	rawAccept, accept string,
) {
	root, err := ValidateAndOpenFrontendDir(s.FrontendDir)
	if err != nil {
		s.writeSignedResponse(
			w, challenge, hasChallenge, pq,
			http.StatusBadGateway,
			"text/plain; charset=utf-8",
			"",
			[]byte("Couldn't open custom frontend directory.\n"),
		)
		return
	}
	defer closeQuietly(root)

	maxBytes := int64(s.MaxBytes)
	if maxBytes <= 0 {
		maxBytes = DesktopFrontendMaxBytes
	}

	serveIndex := func() {
		raw, readErr := safefs.ReadFileCapped(root, "index.html", maxBytes)
		if readErr != nil {
			if errors.Is(readErr, safefs.ErrSymlink) || errors.Is(readErr, safefs.ErrPathEscapes) {
				s.writeSignedResponse(
					w, challenge, hasChallenge, pq,
					http.StatusForbidden,
					"text/plain; charset=utf-8",
					"",
					[]byte("Forbidden.\n"),
				)
				return
			}
			s.writeSignedResponse(
				w, challenge, hasChallenge, pq,
				http.StatusBadGateway,
				"text/plain; charset=utf-8",
				"",
				[]byte("Custom frontend index.html is missing or unreadable.\n"),
			)
			return
		}
		body := []byte(InjectOverlayScript(string(raw), ""))
		s.writeSignedResponse(w, challenge, hasChallenge, pq, http.StatusOK, "text/html; charset=utf-8", "", body)
	}

	if decoded == "/" || decoded == "/index.html" {
		serveIndex()
		return
	}

	rel := strings.TrimPrefix(decoded, "/")
	data, found, readErr := readFrontendStaticFile(root, rel, maxBytes)
	if readErr != nil {
		switch {
		case errors.Is(readErr, safefs.ErrSymlink),
			errors.Is(readErr, safefs.ErrPathEscapes),
			errors.Is(readErr, safefs.ErrChanged),
			errors.Is(readErr, safefs.ErrNotRegular):
			s.writeSignedResponse(
				w, challenge, hasChallenge, pq,
				http.StatusForbidden,
				"text/plain; charset=utf-8",
				"",
				[]byte("Forbidden.\n"),
			)
		default:
			s.writeSignedResponse(
				w, challenge, hasChallenge, pq,
				http.StatusBadGateway,
				"text/plain; charset=utf-8",
				"",
				[]byte("Couldn't read custom frontend asset.\n"),
			)
		}
		return
	}

	if found {
		ct := mimeTypeForPath(rel, data)
		if isHTMLContentType(ct) {
			html := string(data)
			if lastIndexASCIIFold(html, "</body>") >= 0 {
				data = []byte(InjectOverlayScript(html, ""))
			}
		}
		s.writeSignedResponse(w, challenge, hasChallenge, pq, http.StatusOK, ct, "", data)
		return
	}

	if isBackendOrAssetPath(decoded) || !acceptsHTML(rawAccept) {
		s.proxyToUpstream(w, r, pq, challenge, hasChallenge, accept)
		return
	}

	serveIndex()
}

func readFrontendStaticFile(root *os.Root, rel string, maxBytes int64) ([]byte, bool, error) {
	if rel == "" {
		return nil, false, nil
	}
	if strings.HasSuffix(rel, "/") {
		trimmed := strings.TrimRight(rel, "/")
		if trimmed == "" {
			return nil, false, nil
		}
		if err := checkNoSymlinkComponents(root, trimmed); err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	data, err := safefs.ReadFileCapped(root, rel, maxBytes)
	if err == nil {
		return data, true, nil
	}
	switch {
	case errors.Is(err, safefs.ErrSymlink),
		errors.Is(err, safefs.ErrPathEscapes),
		errors.Is(err, safefs.ErrChanged),
		errors.Is(err, safefs.ErrTooLarge):
		return nil, false, err
	case errors.Is(err, os.ErrNotExist),
		errors.Is(err, safefs.ErrNotDir),
		errors.Is(err, safefs.ErrInvalidPath):
		return nil, false, nil
	case errors.Is(err, safefs.ErrNotRegular):
		if info, lerr := root.Lstat(rel); lerr == nil && info.IsDir() {
			return nil, false, nil
		}
		return nil, false, err
	default:
		return nil, false, err
	}
}

func checkNoSymlinkComponents(root *os.Root, rel string) error {
	parts := strings.Split(rel, "/")
	for i := range parts {
		if parts[i] == "" || parts[i] == "." || parts[i] == ".." {
			return nil
		}
		prefix := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(prefix)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", safefs.ErrSymlink, prefix)
		}
	}
	return nil
}

func mimeTypeForPath(rel string, data []byte) string {
	ext := strings.ToLower(filepath.Ext(rel))
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	switch ext {
	case ".js", ".mjs", ".cjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json", ".map":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".ico":
		return "image/x-icon"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".wasm":
		return "application/wasm"
	case ".webmanifest":
		return "application/manifest+json"
	case ".txt":
		return "text/plain; charset=utf-8"
	}
	return http.DetectContentType(data)
}

func isBackendOrAssetPath(decoded string) bool {
	lower := strings.ToLower(decoded)
	for _, prefix := range frontendBackendPrefixes {
		if lower == prefix || strings.HasPrefix(lower, prefix+"/") {
			return true
		}
	}
	lastSlash := strings.LastIndexByte(decoded, '/')
	lastSeg := decoded
	if lastSlash >= 0 {
		lastSeg = decoded[lastSlash+1:]
	}
	dot := strings.LastIndexByte(lastSeg, '.')
	if dot > 0 && dot < len(lastSeg)-1 {
		ext := lastSeg[dot+1:]
		if len(ext) <= 16 && isASCIIAlnum(ext) {
			return true
		}
	}
	return false
}

func isASCIIAlnum(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') {
			return false
		}
	}
	return true
}

func acceptsHTML(accept string) bool {
	return strings.Contains(strings.ToLower(accept), "text/html")
}

func writeMethodRejected(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(DesktopFrontendHeader) != "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Allow", "GET")
	w.WriteHeader(http.StatusMethodNotAllowed)
	if _, err := io.WriteString(w, "Only GET requests are allowed.\n"); err != nil {
		_ = err
	}
}

type fetchError struct {
	connect bool
	msg     string
}

func (e fetchError) Error() string { return e.msg }

func (s *State) fetchUpstream(ctx context.Context, pathAndQuery, accept string) (status int, contentType, csp string, body []byte, err error) {
	deadline := time.Now().Add(s.StartupRetryBudget)
	backoff := 100 * time.Millisecond
	attempt := 0

	for {
		var origin string
		var origErr error
		if attempt == 0 {
			origin, origErr = s.Upstream.Get()
		} else {
			origin, origErr = s.Upstream.Reload()
		}
		attempt++

		var retryErr error
		if origErr != nil {
			retryErr = origErr
		} else {
			st, ct, upCSP, b, fErr := s.fetchOnce(ctx, origin, pathAndQuery, accept)
			if fErr == nil {
				return st, ct, upCSP, b, nil
			}
			var fe fetchError
			if errors.As(fErr, &fe) && !fe.connect {
				return 0, "", "", nil, fErr
			}
			// T3 Code may have restarted on a new port; immediately try a refreshed origin once.
			if attempt == 1 {
				if freshOrigin, reloadErr := s.Upstream.Reload(); reloadErr == nil && freshOrigin != origin {
					st2, ct2, upCSP2, b2, fErr2 := s.fetchOnce(ctx, freshOrigin, pathAndQuery, accept)
					if fErr2 == nil {
						return st2, ct2, upCSP2, b2, nil
					}
					var fe2 fetchError
					if errors.As(fErr2, &fe2) && !fe2.connect {
						return 0, "", "", nil, fErr2
					}
					retryErr = fErr2
				} else {
					retryErr = fErr
				}
			} else {
				retryErr = fErr
			}
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return 0, "", "", nil, retryErr
		}
		sleepFor := min(backoff, remaining)
		backoff = min(backoff+50*time.Millisecond, 250*time.Millisecond)

		timer := time.NewTimer(sleepFor)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, "", "", nil, retryErr
		case <-s.shutdownCh:
			timer.Stop()
			return 0, "", "", nil, retryErr
		case <-timer.C:
		}
	}
}

func (s *State) fetchOnce(ctx context.Context, origin, pathAndQuery, accept string) (int, string, string, []byte, error) {
	//nolint:gosec // G704: origin is strictly validated by UpstreamOrigin/ValidateOrigin (loopback or local interface only) and pathAndQuery by ValidateProxyPath.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+pathAndQuery, nil)
	if err != nil {
		return 0, "", "", nil, fetchError{connect: false, msg: "Invalid upstream target."}
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Encoding", "identity")

	//nolint:gosec // G704: validated loopback/local upstream reverse proxy with redirects disabled.
	resp, err := s.HTTPClient.Do(req)
	if err != nil {
		isConn := isConnectError(err)
		return 0, "", "", nil, fetchError{
			connect: isConn,
			msg:     fmt.Sprintf("Couldn't reach stock T3 Code UI: %s", sanitizeNetErr(err)),
		}
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	// Fail closed if upstream ignored Accept-Encoding: identity.
	for _, enc := range resp.Header.Values("Content-Encoding") {
		trimmed := strings.TrimSpace(enc)
		if trimmed != "" && !strings.EqualFold(trimmed, "identity") {
			return 0, "", "", nil, fetchError{
				connect: false,
				msg:     fmt.Sprintf("Upstream returned unsupported Content-Encoding %q.", trimmed),
			}
		}
	}

	maxBytes := s.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DesktopFrontendMaxBytes
	}
	if resp.ContentLength > int64(maxBytes) {
		return 0, "", "", nil, fetchError{
			connect: false,
			msg:     "Upstream response exceeded size limit.",
		}
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if readErr != nil {
		return 0, "", "", nil, fetchError{
			connect: false,
			msg:     fmt.Sprintf("Couldn't read stock T3 Code UI response: %s", sanitizeNetErr(readErr)),
		}
	}
	if len(body) > maxBytes {
		return 0, "", "", nil, fetchError{
			connect: false,
			msg:     "Upstream response exceeded size limit.",
		}
	}

	return resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Security-Policy"), body, nil
}

func isConnectError(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	return false
}

func sanitizeNetErr(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err.Error()
	}
	return err.Error()
}

func isHTMLContentType(ct string) bool {
	mime, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(mime), "text/html")
}

// extractScriptNonce extracts a validated CSP nonce from script-src (or default-src fallback)
// without ever weakening CSP. Returns ("", false) when absent or invalid.
func extractScriptNonce(csp string) (string, bool) {
	if strings.TrimSpace(csp) == "" {
		return "", false
	}
	findIn := func(directiveName string) (string, bool) {
		for dir := range strings.SplitSeq(csp, ";") {
			fields := strings.Fields(dir)
			if len(fields) < 2 || !strings.EqualFold(fields[0], directiveName) {
				continue
			}
			for _, tok := range fields[1:] {
				if len(tok) > 8 && strings.HasPrefix(tok, "'nonce-") && strings.HasSuffix(tok, "'") {
					nonce := tok[len("'nonce-") : len(tok)-1]
					if validCSPNonce(nonce) {
						return nonce, true
					}
				}
			}
		}
		return "", false
	}
	if n, ok := findIn("script-src"); ok {
		return n, true
	}
	return findIn("default-src")
}

func validCSPNonce(n string) bool {
	if n == "" || len(n) > 128 {
		return false
	}
	for i := range len(n) {
		b := n[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '+' || b == '/' || b == '=' || b == '-' || b == '_'
		if !ok {
			return false
		}
	}
	return true
}

// lastIndexASCIIFold finds the byte offset of the last case-insensitive ASCII
// occurrence of lowerNeedle (which must be lowercase ASCII) in s without
// allocating or performing Unicode case folding that can shift byte offsets.
func lastIndexASCIIFold(s, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return len(s)
	}
	if n > len(s) {
		return -1
	}
	for i := len(s) - n; i >= 0; i-- {
		match := true
		for j := range n {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// InjectOverlayScript injects a single <script type="module" src="/__mixtape__/overlay.js"></script>
// tag before the closing </body> tag (case-insensitive), carrying a matching nonce attribute
// if upstreamCSP specifies a valid script-src/default-src nonce. Never weakens CSP or uses innerHTML.
func InjectOverlayScript(html, upstreamCSP string) string {
	if strings.Contains(html, OverlayScriptPath) {
		return html
	}
	tag := `<script type="module" src="/__mixtape__/overlay.js"></script>`
	if nonce, ok := extractScriptNonce(upstreamCSP); ok {
		tag = fmt.Sprintf(`<script type="module" nonce="%s" src="/__mixtape__/overlay.js"></script>`, nonce)
	}
	if pos := lastIndexASCIIFold(html, "</body>"); pos >= 0 {
		var b strings.Builder
		b.Grow(len(html) + len(tag) + 1)
		b.WriteString(html[:pos])
		b.WriteString(tag)
		b.WriteByte('\n')
		b.WriteString(html[pos:])
		return b.String()
	}
	return html + "\n" + tag + "\n"
}

func (s *State) writeSignedResponse(w http.ResponseWriter, challenge string, hasChallenge bool, rawURL string, status int, contentType, upstreamCSP string, body []byte) {
	s.writeSignedResponseWithMethod(w, http.MethodGet, challenge, hasChallenge, rawURL, status, contentType, upstreamCSP, body)
}

func (s *State) writeSignedResponseWithMethod(w http.ResponseWriter, method, challenge string, hasChallenge bool, rawURL string, status int, contentType, upstreamCSP string, body []byte) {
	h := w.Header()
	applySecurityHeaders(h)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	if upstreamCSP != "" {
		h.Set("Content-Security-Policy", upstreamCSP)
	}
	if hasChallenge && status >= 0 && status <= 65535 {
		if proof, err := s.Identity.SignResponse(challenge, rawURL, uint16(status), contentType, body); err == nil {
			h.Set(DesktopFrontendHeader, s.Identity.Instance())
			h.Set(DesktopFrontendProof, proof)
		}
	}
	w.WriteHeader(status)
	if method == http.MethodHead {
		return
	}
	//nolint:gosec // G705: signed reverse proxy intentionally relays validated loopback upstream asset bytes with nosniff and same-origin CORP.
	if _, err := w.Write(body); err != nil {
		_ = err
	}
}

// handleWebSocketUpgrade performs a validated raw-TCP hijack bidirectional WebSocket proxy
// to the live loopback/local-interface upstream origin, closing both halves cleanly on EOF,
// error, or server shutdown without goroutine leaks.
func (s *State) handleWebSocketUpgrade(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) > 0 {
		if _, ok := allowedOrigin(r.Header, s.Port()); !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	rawPath := r.URL.EscapedPath()
	if rawPath == "" {
		rawPath = "/"
	}
	if errStatus := validateWebSocketPath(rawPath); errStatus != 0 {
		w.WriteHeader(errStatus)
		return
	}

	origin, err := s.Upstream.Get()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	parsedOrigin, err := url.Parse(origin)
	if err != nil || parsedOrigin.Host == "" {
		http.Error(w, "Invalid upstream origin.", http.StatusBadGateway)
		return
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	upConn, err := dialer.DialContext(r.Context(), "tcp", parsedOrigin.Host)
	if err != nil {
		// Retry once against reloaded origin if T3 restarted on a new port.
		if freshOrigin, reloadErr := s.Upstream.Reload(); reloadErr == nil && freshOrigin != origin {
			if parsedFresh, parseErr := url.Parse(freshOrigin); parseErr == nil && parsedFresh.Host != "" {
				parsedOrigin = parsedFresh
				upConn, err = dialer.DialContext(r.Context(), "tcp", parsedOrigin.Host)
			}
		}
	}
	if err != nil {
		http.Error(w, "Couldn't reach upstream WebSocket endpoint.", http.StatusBadGateway)
		return
	}

	// Bound the upgrade handshake so a stalled upstream cannot tie up handlers indefinitely.
	if dlErr := upConn.SetDeadline(time.Now().Add(10 * time.Second)); dlErr != nil {
		closeQuietly(upConn)
		http.Error(w, "Upstream connection error.", http.StatusBadGateway)
		return
	}

	reqURI := r.URL.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	if writeReqErr := writeWebSocketUpgradeRequest(upConn, r, parsedOrigin.Host, reqURI); writeReqErr != nil {
		closeQuietly(upConn)
		http.Error(w, "Failed to write upstream WebSocket handshake.", http.StatusBadGateway)
		return
	}

	upReader := bufio.NewReaderSize(upConn, 16*1024)
	upResp, err := http.ReadResponse(upReader, r)
	if err != nil {
		closeQuietly(upConn)
		http.Error(w, "Failed to read upstream WebSocket handshake.", http.StatusBadGateway)
		return
	}
	defer func() {
		if upResp.Body != nil {
			if closeErr := upResp.Body.Close(); closeErr != nil {
				_ = closeErr
			}
		}
	}()

	if upResp.StatusCode != http.StatusSwitchingProtocols {
		body, readErr := io.ReadAll(io.LimitReader(upResp.Body, 64*1024))
		if readErr != nil {
			body = nil
		}
		closeQuietly(upConn)
		applySecurityHeaders(w.Header())
		if ct := upResp.Header.Get("Content-Type"); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(upResp.StatusCode)
		if _, writeErr := w.Write(body); writeErr != nil {
			_ = writeErr
		}
		return
	}

	// Clear handshake deadline before entering full-duplex streaming.
	if dlErr := upConn.SetDeadline(time.Time{}); dlErr != nil {
		closeQuietly(upConn)
		http.Error(w, "Upstream connection error.", http.StatusBadGateway)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		closeQuietly(upConn)
		http.Error(w, "WebSocket hijacking unsupported.", http.StatusInternalServerError)
		return
	}
	clientConn, clientRW, err := hj.Hijack()
	if err != nil {
		closeQuietly(upConn)
		return
	}

	// Write the exact 101 Switching Protocols response back to the hijacked client.
	if err := writeWebSocketUpgradeResponse(clientRW, upResp); err != nil {
		closeQuietly(clientConn)
		closeQuietly(upConn)
		return
	}

	// Pump bidirectionally and ensure both halves close cleanly on EOF, error, or shutdown.
	proxyBidirectional(r.Context(), s.shutdownCh, clientConn, clientRW.Reader, upConn, upReader)
}

var wsForwardHeaders = [...]string{
	"Upgrade",
	"Connection",
	"Sec-WebSocket-Key",
	"Sec-WebSocket-Version",
	"Sec-WebSocket-Protocol",
	"Sec-WebSocket-Extensions",
	"Origin",
	"Cookie",
	"User-Agent",
}

func writeWebSocketUpgradeRequest(w io.Writer, r *http.Request, upstreamHost, reqURI string) error {
	if reqURI == "" || strings.ContainsAny(reqURI, "\r\n ") {
		return errors.New("invalid WebSocket request URI")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\nHost: %s\r\n", reqURI, upstreamHost)
	for _, name := range wsForwardHeaders {
		for _, val := range r.Header.Values(name) {
			if strings.ContainsAny(val, "\r\n") {
				continue
			}
			fmt.Fprintf(&b, "%s: %s\r\n", name, val)
		}
	}
	b.WriteString("\r\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func writeWebSocketUpgradeResponse(rw *bufio.ReadWriter, resp *http.Response) error {
	var b strings.Builder
	b.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	for k, vals := range resp.Header {
		for _, v := range vals {
			if strings.ContainsAny(k+v, "\r\n") {
				continue
			}
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	b.WriteString("\r\n")
	if _, err := rw.WriteString(b.String()); err != nil {
		return err
	}
	return rw.Flush()
}

func proxyBidirectional(
	ctx context.Context,
	shutdownCh <-chan struct{},
	clientConn net.Conn,
	clientBuffered *bufio.Reader,
	upConn net.Conn,
	upBuffered *bufio.Reader,
) {
	defer closeQuietly(clientConn)
	defer closeQuietly(upConn)

	done := make(chan struct{})
	var closeDone sync.Once
	stopDone := func() { closeDone.Do(func() { close(done) }) }

	// Unblock any stalled io.Copy immediately on request cancellation or server shutdown.
	go func() {
		select {
		case <-ctx.Done():
			closeQuietly(clientConn)
			closeQuietly(upConn)
		case <-shutdownCh:
			closeQuietly(clientConn)
			closeQuietly(upConn)
		case <-done:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)

	// Client -> Upstream
	// Note: http.Hijacker's bufio.Reader wraps net/http's internal connReader whose
	// read limit may be 0 after a bodyless GET, so only drain its buffered bytes
	// before reading the remaining stream directly from clientConn.
	go func() {
		defer wg.Done()
		var src io.Reader = clientConn
		if clientBuffered != nil && clientBuffered.Buffered() > 0 {
			src = io.MultiReader(io.LimitReader(clientBuffered, int64(clientBuffered.Buffered())), clientConn)
		}
		if _, err := io.Copy(upConn, src); err != nil {
			_ = err
		}
		closeWriteHalf(upConn)
	}()

	// Upstream -> Client
	// upBuffered wraps upConn directly (created via bufio.NewReaderSize(upConn, ...)),
	// so reading from upBuffered drains buffered bytes and continues streaming from upConn.
	go func() {
		defer wg.Done()
		var src io.Reader = upConn
		if upBuffered != nil {
			src = upBuffered
		}
		if _, err := io.Copy(clientConn, src); err != nil {
			_ = err
		}
		closeWriteHalf(clientConn)
	}()

	wg.Wait()
	stopDone()
}

func closeWriteHalf(c net.Conn) {
	type halfCloser interface {
		CloseWrite() error
	}
	if hc, ok := c.(halfCloser); ok {
		if err := hc.CloseWrite(); err != nil {
			_ = err
		}
		return
	}
	closeQuietly(c)
}

func closeQuietly(c io.Closer) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}

func (s *State) resolveBoardUserdataDir() string {
	if s.T3UserdataOverride != "" {
		return s.T3UserdataOverride
	}
	return board.DefaultT3UserdataDir(s.Paths.Home)
}
