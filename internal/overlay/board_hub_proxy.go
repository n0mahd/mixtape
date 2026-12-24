//go:build unix

package overlay

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/board"
	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	// OverlayHubBoardPrefix is the strict same-origin loopback prefix under which
	// the T3 Code overlay proxies live Mixtape Hub Work Board sub-resources.
	OverlayHubBoardPrefix = webviews.OverlayHubBoardBase

	// OverlayBoardSourceHeader reports whether Work Board HTML came from the live
	// Mixtape Hub ("hub") or automatic local offline fallback ("local").
	OverlayBoardSourceHeader = "X-Mixtape-Board-Source"

	hubBoardEmbedBaseHeader      = "X-Mixtape-Embed-Base"
	hubBoardOverlayMachineHeader = "X-Mixtape-Overlay-Machine"
	hubBoardOverlayClientHeader  = "X-Mixtape-Overlay-Client"

	defaultHubBoardProbeTimeout = 2500 * time.Millisecond
	hubBoardAssetFetchTimeout   = 15 * time.Second
)

var allowedBoardQueryKeys = [...]string{
	"tab",
	"project",
	"machine",
	"feature",
	"need",
	"reader",
	"theme",
}

func (s *State) hubBoardProbeTimeout() time.Duration {
	if s.HubBoardProbeTimeout > 0 {
		return s.HubBoardProbeTimeout
	}
	return defaultHubBoardProbeTimeout
}

func (s *State) hubBoardMaxBytes() int {
	if s.MaxBytes > 0 {
		return s.MaxBytes
	}
	return DesktopFrontendMaxBytes
}

func (s *State) hubBoardClient(forStream bool) *http.Client {
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if s.HubBoardHTTPClient != nil {
		cloned := *s.HubBoardHTTPClient
		cloned.Jar = nil
		cloned.CheckRedirect = noRedirect
		if forStream {
			cloned.Timeout = 0
		}
		return &cloned
	}
	timeout := s.hubBoardProbeTimeout()
	s.hubBoardClientOnce.Do(func() {
		s.hubBoardTransport = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   timeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
			DisableCompression:    true,
			MaxIdleConns:          8,
			IdleConnTimeout:       60 * time.Second,
		}
	})
	return &http.Client{
		Transport:     s.hubBoardTransport,
		Jar:           nil,
		CheckRedirect: noRedirect,
	}
}

func isLoopbackHostname(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func hasControlOrWhitespace(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c <= 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

func hasControlBytes(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

// validateHubBoardBaseURL validates a Mixtape Hub base URL for the cookie-less
// board proxy: HTTPS is required except for loopback (127.0.0.1/localhost/::1),
// and userinfo, query strings, fragments, non-root paths, and control bytes are rejected.
func validateHubBoardBaseURL(raw string) (string, bool) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" || hasControlOrWhitespace(trimmed) || strings.ContainsAny(trimmed, "?#") {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	if u.User != nil || u.Host == "" || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "https://" + u.Host, true
	case "http":
		if !isLoopbackHostname(u.Hostname()) {
			return "", false
		}
		return "http://" + u.Host, true
	default:
		return "", false
	}
}

func (s *State) resolveHubBoardTarget() (baseURL, clientID, machineSlug string, ok bool) {
	cfg, hasHubCfg := loadClientConfigBasic(s.Paths.Config)
	if cid := strings.TrimSpace(cfg.clientID); cid != "" && !hasControlOrWhitespace(cid) && len(cid) <= 128 {
		clientID = cid
	}
	if m := strings.TrimSpace(cfg.machine); m != "" {
		machineSlug = coreboard.SanitizeMachineSlug(m)
	}

	rawBase := strings.TrimSpace(s.HubBoardBaseURLOverride)
	if rawBase == "" {
		if !hasHubCfg {
			return "", "", "", false
		}
		rawBase = cfg.hub
	}
	validated, valid := validateHubBoardBaseURL(rawBase)
	if !valid {
		return "", "", "", false
	}
	return validated, clientID, machineSlug, true
}

func buildForwardedBoardQuery(in url.Values) string {
	out := url.Values{}
	out.Set("embed", "1")
	for _, k := range allowedBoardQueryKeys {
		if v := strings.TrimSpace(in.Get(k)); v != "" {
			out.Set(k, v)
		}
	}
	return out.Encode()
}

func newHubBoardRequest(ctx context.Context, method, targetURL, accept string, sendEmbedHeaders bool, clientID, machineSlug string) (*http.Request, error) {
	if method != http.MethodGet && method != http.MethodHead {
		method = http.MethodGet
	}
	//nolint:gosec // G704: targetURL is strictly validated by validateHubBoardBaseURL (HTTPS or loopback override) and strict path allowlist.
	req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if sendEmbedHeaders {
		req.Header.Set(hubBoardEmbedBaseHeader, OverlayHubBoardPrefix)
		if clientID != "" {
			req.Header.Set(hubBoardOverlayClientHeader, clientID)
		}
		if machineSlug != "" && coreboard.IsValidMachineID(machineSlug) {
			req.Header.Set(hubBoardOverlayMachineHeader, machineSlug)
		}
	}
	return req, nil
}

func readBoundedResponseBody(body io.Reader, maxBytes int) ([]byte, bool) {
	if maxBytes <= 0 {
		maxBytes = DesktopFrontendMaxBytes
	}
	data, err := io.ReadAll(io.LimitReader(body, int64(maxBytes)+1))
	if err != nil || len(data) > maxBytes {
		return nil, false
	}
	return data, true
}

func isEventStreamContentType(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(mt), "text/event-stream")
}

func (s *State) tryProxyHubBoardPage(w http.ResponseWriter, r *http.Request, challenge string, hasChallenge bool, pq string) bool {
	baseURL, clientID, machineSlug, ok := s.resolveHubBoardTarget()
	if !ok {
		return false
	}

	targetURL := baseURL + "/board?" + buildForwardedBoardQuery(r.URL.Query())
	ctx, cancel := context.WithTimeout(r.Context(), s.hubBoardProbeTimeout())
	defer cancel()

	req, err := newHubBoardRequest(ctx, http.MethodGet, targetURL, "text/html,application/xhtml+xml", true, clientID, machineSlug)
	if err != nil {
		return false
	}
	resp, err := s.hubBoardClient(false).Do(req) //nolint:gosec // G704: targetURL is strictly validated against paired Hub URL (HTTPS or loopback override, no redirects, cookie-less).
	if err != nil {
		return false
	}
	defer closeQuietly(resp.Body)

	if resp.StatusCode != http.StatusOK || !isHTMLContentType(resp.Header.Get("Content-Type")) {
		return false
	}
	body, okRead := readBoundedResponseBody(resp.Body, s.hubBoardMaxBytes())
	if !okRead || !bytes.Contains(body, []byte(`id="board-root"`)) {
		return false
	}

	h := w.Header()
	h.Set("Referrer-Policy", "no-referrer")
	h.Set(OverlayBoardSourceHeader, "hub")
	s.writeSignedResponseWithMethod(w, r.Method, challenge, hasChallenge, pq, http.StatusOK, "text/html; charset=utf-8", OverlayBoardCSP, body)
	return true
}

func validateHubBoardProxyPath(rawPath string) (string, int) {
	if errStatus := validateBasicPathSafety(rawPath); errStatus != 0 {
		return "", errStatus
	}
	if strings.Contains(rawPath, "//") {
		return "", http.StatusBadRequest
	}
	decoded, ok := percentDecodePath(rawPath)
	if !ok {
		return "", http.StatusBadRequest
	}
	if errStatus := validateBasicPathSafety(decoded); errStatus != 0 {
		return "", errStatus
	}
	if strings.Contains(decoded, "//") {
		return "", http.StatusBadRequest
	}
	return decoded, 0
}

func (s *State) handleHubBoardProxy(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r, s.Port()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	rawPath := r.URL.EscapedPath()
	if rawPath == "" {
		rawPath = r.URL.Path
	}
	decoded, errStatus := validateHubBoardProxyPath(rawPath)
	if errStatus != 0 {
		applySecurityHeaders(w.Header())
		w.WriteHeader(errStatus)
		return
	}

	subPath, okPrefix := strings.CutPrefix(decoded, OverlayHubBoardPrefix)
	if !okPrefix || !strings.HasPrefix(subPath, "/") {
		writeHubBoardNotFound(w, r.Method)
		return
	}

	switch {
	case subPath == "/board":
		s.serveBoardPage(w, r)
	case strings.HasPrefix(subPath, "/static/"):
		s.proxyHubBoardStatic(w, r, subPath)
	case strings.HasPrefix(subPath, "/board/preview/"):
		s.proxyHubBoardPreview(w, r, subPath)
	case subPath == "/ui/events":
		s.proxyHubBoardEvents(w, r)
	default:
		writeHubBoardNotFound(w, r.Method)
	}
}

func writeHubBoardNotFound(w http.ResponseWriter, method string) {
	h := w.Header()
	applySecurityHeaders(h)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	if method != http.MethodHead {
		if _, err := io.WriteString(w, "Not in the mixtape.\n"); err != nil {
			_ = err
		}
	}
}

func writeHubBoardGatewayError(w http.ResponseWriter, method string, status int, msg string) {
	h := w.Header()
	applySecurityHeaders(h)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	if method != http.MethodHead {
		if _, err := io.WriteString(w, msg); err != nil {
			_ = err
		}
	}
}

func escapePathSegments(rel string) (string, bool) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return "", false
	}
	parts := strings.Split(rel, "/")
	escaped := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || hasControlBytes(seg) || strings.ContainsRune(seg, '\\') {
			return "", false
		}
		escaped = append(escaped, url.PathEscape(seg))
	}
	return strings.Join(escaped, "/"), true
}

func (s *State) proxyHubBoardStatic(w http.ResponseWriter, r *http.Request, subPath string) {
	rest := strings.TrimPrefix(subPath, "/static/")
	escapedRest, ok := escapePathSegments(rest)
	if !ok {
		applySecurityHeaders(w.Header())
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	baseURL, _, _, hasTarget := s.resolveHubBoardTarget()
	if !hasTarget {
		writeHubBoardGatewayError(w, r.Method, http.StatusServiceUnavailable, "Hub is not configured.\n")
		return
	}

	targetURL := baseURL + "/static/" + escapedRest
	ctx, cancel := context.WithTimeout(r.Context(), hubBoardAssetFetchTimeout)
	defer cancel()

	req, err := newHubBoardRequest(ctx, r.Method, targetURL, "", false, "", "")
	if err != nil {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't reach Mixtape Hub.\n")
		return
	}
	resp, err := s.hubBoardClient(false).Do(req) //nolint:gosec // G704: targetURL is strictly validated against paired Hub URL and allowlisted /static/ path.
	if err != nil {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't reach Mixtape Hub.\n")
		return
	}
	defer closeQuietly(resp.Body)

	if resp.StatusCode == http.StatusNotFound {
		writeHubBoardNotFound(w, r.Method)
		return
	}
	if resp.StatusCode != http.StatusOK {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't load Hub static asset.\n")
		return
	}

	var body []byte
	if r.Method != http.MethodHead {
		var okRead bool
		body, okRead = readBoundedResponseBody(resp.Body, s.hubBoardMaxBytes())
		if !okRead {
			writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Hub static asset response was invalid.\n")
			return
		}
	}

	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct == "" || hasControlBytes(ct) {
		ct = "application/octet-stream"
	}
	cc := strings.TrimSpace(resp.Header.Get("Cache-Control"))
	if cc == "" || hasControlBytes(cc) {
		cc = "no-store"
	}
	etag := strings.TrimSpace(resp.Header.Get("ETag"))

	h := w.Header()
	applySecurityHeaders(h)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", cc)
	if etag != "" && !hasControlBytes(etag) {
		h.Set("ETag", etag)
	}

	if challenge, hasChallenge := extractChallenge(r.Header); hasChallenge {
		if proof, signErr := s.Identity.SignResponse(challenge, r.URL.RequestURI(), http.StatusOK, ct, body); signErr == nil {
			h.Set(DesktopFrontendHeader, s.Identity.Instance())
			h.Set(DesktopFrontendProof, proof)
		}
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		//nolint:gosec // G705: static asset relayed from validated paired Hub /static/ with nosniff and same-origin CORP.
		if _, err := w.Write(body); err != nil {
			_ = err
		}
	}
}

func (s *State) proxyHubBoardPreview(w http.ResponseWriter, r *http.Request, subPath string) {
	rest := strings.TrimPrefix(subPath, "/board/preview/")
	machineID, file, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || strings.ContainsRune(file, '/') || !coreboard.IsValidMachineID(machineID) {
		applySecurityHeaders(w.Header())
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	_, _, expectedMIME, okFile := board.ParsePreviewFilename(file)
	if !okFile {
		applySecurityHeaders(w.Header())
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	baseURL, _, _, hasTarget := s.resolveHubBoardTarget()
	if !hasTarget {
		writeHubBoardGatewayError(w, r.Method, http.StatusServiceUnavailable, "Hub is not configured.\n")
		return
	}

	targetURL := baseURL + "/board/preview/" + url.PathEscape(machineID) + "/" + url.PathEscape(file)
	ctx, cancel := context.WithTimeout(r.Context(), hubBoardAssetFetchTimeout)
	defer cancel()

	req, err := newHubBoardRequest(ctx, r.Method, targetURL, "", false, "", "")
	if err != nil {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't reach Mixtape Hub.\n")
		return
	}
	resp, err := s.hubBoardClient(false).Do(req) //nolint:gosec // G704: targetURL is strictly validated against paired Hub URL and allowlisted /board/preview/{machine_id}/{file}.
	if err != nil {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't reach Mixtape Hub.\n")
		return
	}
	defer closeQuietly(resp.Body)

	if resp.StatusCode == http.StatusNotFound {
		writeHubBoardNotFound(w, r.Method)
		return
	}
	if resp.StatusCode != http.StatusOK {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't load Hub board preview.\n")
		return
	}

	var body []byte
	if r.Method != http.MethodHead {
		var okRead bool
		body, okRead = readBoundedResponseBody(resp.Body, s.hubBoardMaxBytes())
		if !okRead {
			writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Hub board preview response was invalid.\n")
			return
		}
	}

	h := w.Header()
	applySecurityHeaders(h)
	h.Set("Content-Type", expectedMIME)
	h.Set("Content-Security-Policy", BoardPreviewCSP)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-store")

	if challenge, hasChallenge := extractChallenge(r.Header); hasChallenge {
		if proof, signErr := s.Identity.SignResponse(challenge, r.URL.RequestURI(), http.StatusOK, expectedMIME, body); signErr == nil {
			h.Set(DesktopFrontendHeader, s.Identity.Instance())
			h.Set(DesktopFrontendProof, proof)
		}
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		//nolint:gosec // G705: preview attachment relayed from validated Hub /board/preview/ with strict sandbox CSP (no allow-same-origin) and nosniff.
		if _, err := w.Write(body); err != nil {
			_ = err
		}
	}
}

func (s *State) proxyHubBoardEvents(w http.ResponseWriter, r *http.Request) {
	baseURL, _, _, hasTarget := s.resolveHubBoardTarget()
	if !hasTarget {
		writeHubBoardGatewayError(w, r.Method, http.StatusServiceUnavailable, "Hub is not configured.\n")
		return
	}

	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	done := make(chan struct{})
	defer close(done)
	if s.shutdownCh != nil {
		go func() {
			select {
			case <-s.shutdownCh:
				cancel()
			case <-done:
			}
		}()
	}

	targetURL := baseURL + "/ui/events"
	req, err := newHubBoardRequest(streamCtx, r.Method, targetURL, "text/event-stream", false, "", "")
	if err != nil {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't reach Mixtape Hub.\n")
		return
	}
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := s.hubBoardClient(true).Do(req) //nolint:gosec // G704: targetURL is strictly validated against paired Hub URL and exact /ui/events path.
	if err != nil {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Couldn't connect to Mixtape Hub events.\n")
		return
	}
	defer closeQuietly(resp.Body)

	if resp.StatusCode != http.StatusOK {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Mixtape Hub events unavailable.\n")
		return
	}

	if r.Method == http.MethodHead {
		h := w.Header()
		applySecurityHeaders(h)
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-store, no-transform")
		h.Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(http.StatusOK)
		return
	}

	if !isEventStreamContentType(resp.Header.Get("Content-Type")) {
		writeHubBoardGatewayError(w, r.Method, http.StatusBadGateway, "Mixtape Hub events response was not SSE.\n")
		return
	}

	h := w.Header()
	applySecurityHeaders(h)
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, okFlush := w.(http.Flusher)
	if okFlush {
		flusher.Flush()
	}

	buf := make([]byte, 4096)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return
			}
			if okFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			return
		}
	}
}
