//go:build unix

package cookies

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	browserMCPProtocolVersion = "2025-03-26"
	browserMCPServerName      = "mixtape-browser-mcp"
	browserMCPServerVersion   = "1.0.0"

	maxBrowserMCPHTTPBody       int64 = 1 << 20 // 1 MiB
	maxBrowserMCPStdioLine            = 4 << 20 // 4 MiB
	maxBrowserMCPTokenFileBytes int64 = 4096
	maxBrowserMCPSnapshotBytes        = 64 * 1024
	maxBrowserMCPSnapshotNodes        = 1000
	maxBrowserMCPDOMChecks            = 32
	maxBrowserMCPScreenshotB64        = 6 << 20 // ~4.5 MiB decoded
	defaultBrowserMCPPostNav          = 150 * time.Millisecond
	browserMCPDNSLookupTimeout        = 5 * time.Second
	browserMCPMaxScrollAmount         = 4000
	browserMCPDefaultScroll           = 400
)

// allowedBrowserMCPMethods is the closed set of CDP methods the cookie-blind
// browser MCP server may ever send. Runtime.*, Network.*, Storage.*,
// Debugger.*, and Page.getResourceContent are structurally forbidden.
var allowedBrowserMCPMethods = map[string]struct{}{
	"Target.getTargets":           {},
	"Target.createTarget":         {},
	"Target.closeTarget":          {},
	"Target.attachToTarget":       {},
	"Target.detachFromTarget":     {},
	"Target.getTargetInfo":        {},
	"Page.navigate":               {},
	"Page.getFrameTree":           {},
	"Page.captureScreenshot":      {},
	"Accessibility.getFullAXTree": {},
	"DOM.scrollIntoViewIfNeeded":  {},
	"DOM.getBoxModel":             {},
	"DOM.focus":                   {},
	"DOM.describeNode":            {},
	"Input.dispatchMouseEvent":    {},
	"Input.dispatchKeyEvent":      {},
	"Input.insertText":            {},
}

var blockedIPPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),           // RFC 1122 "this network"
	netip.MustParsePrefix("10.0.0.0/8"),          // RFC 1918
	netip.MustParsePrefix("100.64.0.0/10"),       // CGNAT / Tailscale IPv4
	netip.MustParsePrefix("127.0.0.0/8"),         // loopback
	netip.MustParsePrefix("169.254.0.0/16"),      // link-local
	netip.MustParsePrefix("172.16.0.0/12"),       // RFC 1918
	netip.MustParsePrefix("192.0.0.0/24"),        // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),        // TEST-NET-1
	netip.MustParsePrefix("192.168.0.0/16"),      // RFC 1918
	netip.MustParsePrefix("198.18.0.0/15"),       // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),     // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),      // TEST-NET-3
	netip.MustParsePrefix("224.0.0.0/4"),         // multicast
	netip.MustParsePrefix("240.0.0.0/4"),         // reserved / broadcast
	netip.MustParsePrefix("::/128"),              // unspecified
	netip.MustParsePrefix("::1/128"),             // loopback
	netip.MustParsePrefix("64:ff9b::/96"),        // NAT64 well-known
	netip.MustParsePrefix("64:ff9b:1::/48"),      // NAT64 local-use
	netip.MustParsePrefix("100::/64"),            // discard-only
	netip.MustParsePrefix("2001:db8::/32"),       // documentation
	netip.MustParsePrefix("fc00::/7"),            // ULA
	netip.MustParsePrefix("fd7a:115c:a1e0::/48"), // Tailscale IPv6
	netip.MustParsePrefix("fe80::/10"),           // link-local
	netip.MustParsePrefix("ff00::/8"),            // multicast
}

type allowedKeySpec struct {
	key     string
	code    string
	keyCode int
	text    string
}

var allowedBrowserKeys = map[string]allowedKeySpec{
	"Enter":     {key: "Enter", code: "Enter", keyCode: 13, text: "\r"},
	"Tab":       {key: "Tab", code: "Tab", keyCode: 9},
	"Escape":    {key: "Escape", code: "Escape", keyCode: 27},
	"ArrowDown": {key: "ArrowDown", code: "ArrowDown", keyCode: 40},
	"ArrowUp":   {key: "ArrowUp", code: "ArrowUp", keyCode: 38},
	"PageDown":  {key: "PageDown", code: "PageDown", keyCode: 34},
	"PageUp":    {key: "PageUp", code: "PageUp", keyCode: 33},
	"Backspace": {key: "Backspace", code: "Backspace", keyCode: 8},
}

// BrowserMCPConfig configures a pure-Go cookie-blind browser MCP server.
type BrowserMCPConfig struct {
	CDPPort       uint16
	StateFile     string
	ListenAddr    string
	AuthTokenFile string
	HubHost       string
	OS            OS

	// Optional overrides for tests (nil in production).
	LookupIP    func(ctx context.Context, host string) ([]netip.Addr, error)
	ConnectCDP  func(ctx context.Context, port uint16) (*CDP, error)
	PostNavWait time.Duration
}

// BrowserMCPServer serves a minimal cookie-blind, zero-JS-execution MCP surface
// over stdio or HTTP backed by a loopback UID-checked Chromium DevTools sink.
type BrowserMCPServer struct {
	cfg                 BrowserMCPConfig
	hubHost             string
	requireAuth         bool
	enforceLoopbackHost bool
	lookupIP            func(ctx context.Context, host string) ([]netip.Addr, error)
	connectCDP          func(ctx context.Context, port uint16) (*CDP, error)
	postNavWait         time.Duration
	osKind              OS

	authMu    sync.RWMutex
	authToken *crypto.SecretBytes
	closed    bool

	allowMu        sync.Mutex
	allowStat      os.FileInfo
	allowDomains   []string
	allowHasCached bool

	cdpMu     sync.Mutex
	cdp       *CDP
	targetID  string
	sessionID string
	refs      map[string]int64
}

// NewBrowserMCPServer validates configuration fail-closed and constructs a BrowserMCPServer.
func NewBrowserMCPServer(cfg BrowserMCPConfig) (*BrowserMCPServer, error) {
	if cfg.CDPPort == 0 {
		cfg.CDPPort = DefaultCDPPort
	}
	if strings.TrimSpace(cfg.StateFile) == "" {
		return nil, errors.New("state file path (--state-file) is required")
	}

	isLoopbackListen := false
	if strings.TrimSpace(cfg.ListenAddr) != "" {
		host, _, err := net.SplitHostPort(cfg.ListenAddr)
		if err != nil {
			return nil, fmt.Errorf("invalid --listen address %q: %w", cfg.ListenAddr, err)
		}
		ip := net.ParseIP(host)
		isLoopback := ip != nil && ip.IsLoopback()
		isLoopbackListen = isLoopback || strings.EqualFold(host, "localhost")
		if !isLoopback && strings.TrimSpace(cfg.AuthTokenFile) == "" {
			return nil, errors.New("non-loopback --listen address requires --auth-token-file")
		}
	}
	var authTok *crypto.SecretBytes
	requireAuth := false
	if strings.TrimSpace(cfg.AuthTokenFile) != "" {
		tok, err := loadBrowserMCPTokenFile(cfg.AuthTokenFile)
		if err != nil {
			return nil, err
		}
		authTok = tok
		requireAuth = true
	}

	hubHost := normalizeHubHostInput(cfg.HubHost)

	lookupFn := cfg.LookupIP
	if lookupFn == nil {
		lookupFn = func(ctx context.Context, host string) ([]netip.Addr, error) {
			dCtx, cancel := context.WithTimeout(ctx, browserMCPDNSLookupTimeout)
			defer cancel()
			return net.DefaultResolver.LookupNetIP(dCtx, "ip", host)
		}
	}
	connectFn := cfg.ConnectCDP
	if connectFn == nil {
		connectFn = ConnectCDP
	}
	wait := cfg.PostNavWait
	if wait <= 0 {
		wait = defaultBrowserMCPPostNav
	}

	return &BrowserMCPServer{
		cfg:                 cfg,
		hubHost:             hubHost,
		requireAuth:         requireAuth,
		enforceLoopbackHost: !requireAuth || isLoopbackListen,
		authToken:           authTok,
		lookupIP:            lookupFn,
		connectCDP:          connectFn,
		postNavWait:         wait,
		osKind:              cfg.OS,
	}, nil
}

// Close releases any active CDP session and zeroes the in-memory auth token.
func (s *BrowserMCPServer) Close() error {
	if s == nil {
		return nil
	}
	s.authMu.Lock()
	s.closed = true
	if s.authToken != nil {
		s.authToken.Zero()
		s.authToken = nil
	}
	s.authMu.Unlock()

	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()
	return s.closeCDPLocked()
}

func (s *BrowserMCPServer) closeCDPLocked() error {
	s.refs = nil
	s.sessionID = ""
	s.targetID = ""
	if s.cdp == nil {
		return nil
	}
	c := s.cdp
	s.cdp = nil
	return c.Close()
}

func normalizeHubHostInput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		if h, ok := HubHost(trimmed); ok {
			return strings.TrimSuffix(h, ".")
		}
	}
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		trimmed = h
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(trimmed, "[]"), "."))
}

func loadBrowserMCPTokenFile(path string) (tok *crypto.SecretBytes, err error) {
	if strings.HasSuffix(path, "/") {
		return nil, fmt.Errorf("refusing --auth-token-file %s: not a regular file", path)
	}
	if err = safefs.CheckNoSymlinksAlong(path); err != nil {
		return nil, fmt.Errorf("refusing --auth-token-file %s: %w", path, err)
	}
	//nolint:gosec // G304: path is verified with CheckNoSymlinksAlong and opened once with O_NOFOLLOW|O_NONBLOCK before f.Stat checks.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("refusing --auth-token-file %s: symlink not allowed", path)
		}
		return nil, fmt.Errorf("cannot read --auth-token-file %s: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("cannot close --auth-token-file %s: %w", path, closeErr)
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("cannot stat --auth-token-file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing --auth-token-file %s: not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("refusing --auth-token-file %s: permissions %04o must not grant group or other access (use 0600)", path, info.Mode().Perm())
	}
	if info.Size() > maxBrowserMCPTokenFileBytes {
		return nil, fmt.Errorf("refusing --auth-token-file %s: exceeds maximum size of %d bytes", path, maxBrowserMCPTokenFileBytes)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxBrowserMCPTokenFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read --auth-token-file %s: %w", path, err)
	}
	defer clear(raw)
	if int64(len(raw)) > maxBrowserMCPTokenFileBytes {
		return nil, fmt.Errorf("refusing --auth-token-file %s: exceeds maximum size of %d bytes", path, maxBrowserMCPTokenFileBytes)
	}
	trimmed := bytes.TrimRight(raw, "\r\n")
	if len(bytes.TrimSpace(trimmed)) == 0 {
		return nil, fmt.Errorf("refusing --auth-token-file %s: token is empty", path)
	}
	return crypto.NewSecretBytes(trimmed), nil
}

// isBlockedIP reports whether addr is loopback, private (RFC1918 / ULA),
// link-local, Tailscale, unspecified, multicast, or otherwise non-public.
func isBlockedIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsInterfaceLocalMulticast() {
		return true
	}
	for _, pfx := range blockedIPPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// liveAllowedDomains checks cookies.json via Lstat (mtime + size + inode) on every
// call and reloads when modified so domain revocations take effect immediately.
func (s *BrowserMCPServer) liveAllowedDomains() ([]string, error) {
	s.allowMu.Lock()
	defer s.allowMu.Unlock()

	if err := safefs.CheckNoSymlinksAlong(s.cfg.StateFile); err != nil {
		s.allowHasCached = false
		s.allowStat = nil
		s.allowDomains = nil
		return nil, fmt.Errorf("cookie state file refused: %w", err)
	}
	info, err := os.Lstat(s.cfg.StateFile)
	if err != nil {
		s.allowHasCached = false
		s.allowStat = nil
		s.allowDomains = nil
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("cookie state file unreadable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		s.allowHasCached = false
		s.allowStat = nil
		s.allowDomains = nil
		return nil, errors.New("cookie state file must be a regular non-symlink file")
	}

	if s.allowHasCached && s.allowStat != nil &&
		os.SameFile(s.allowStat, info) &&
		s.allowStat.Size() == info.Size() &&
		s.allowStat.ModTime().Equal(info.ModTime()) {
		out := make([]string, len(s.allowDomains))
		copy(out, s.allowDomains)
		return out, nil
	}

	raw, readErr := safefs.ReadBoundedRegular(s.cfg.StateFile, maxSinkStateBytes)
	if readErr != nil {
		s.allowHasCached = false
		s.allowStat = nil
		s.allowDomains = nil
		return nil, fmt.Errorf("cannot read cookie state file: %w", readErr)
	}
	var st SinkState
	if jsonErr := json.Unmarshal(raw, &st); jsonErr != nil {
		s.allowHasCached = false
		s.allowStat = nil
		s.allowDomains = nil
		return nil, fmt.Errorf("invalid cookie state JSON: %w", jsonErr)
	}

	seen := make(map[string]struct{}, len(st.Injected))
	domains := make([]string, 0, len(st.Injected))
	for _, ck := range st.Injected {
		norm, normErr := NormalizeDomain(ck.Key.Domain)
		if normErr != nil {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		domains = append(domains, norm)
	}
	slices.Sort(domains)

	s.allowStat = info
	s.allowDomains = domains
	s.allowHasCached = true

	out := make([]string, len(domains))
	copy(out, domains)
	return out, nil
}

func (s *BrowserMCPServer) validateURL(ctx context.Context, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("URL is required")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.New("URL contains whitespace or control characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("URL is malformed")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("scheme %q is not allowed; only https:// URLs are permitted", u.Scheme)
	}
	if u.User != nil {
		return "", errors.New("URLs with embedded credentials (userinfo) are not allowed")
	}
	rawHost := strings.TrimSpace(u.Hostname())
	if rawHost == "" {
		return "", errors.New("URL must include a hostname")
	}
	host := strings.ToLower(strings.TrimSuffix(rawHost, "."))
	if host == "" {
		return "", errors.New("URL must include a hostname")
	}

	// Explicitly catch IP literals (including IPv6 with zone IDs) before domain checks.
	if ip, ipErr := netip.ParseAddr(host); ipErr == nil {
		if isBlockedIP(ip) {
			return "", errors.New("non-public or blocked IP address is not allowed")
		}
		return "", errors.New("IP literal URLs are not allowed; use an allowlisted domain")
	}

	// Always block the Mixtape Hub host and its subdomains.
	if s.hubHost != "" && RuleMatches(s.hubHost, host) {
		return "", errors.New("access to the Mixtape Hub host is forbidden")
	}

	normHost, normErr := NormalizeDomain(host)
	if normErr != nil {
		return "", fmt.Errorf("hostname is not allowed: %w", normErr)
	}

	// Live Mixtape allowlist from cookies.json (stat-checked on every call).
	allowed, allowErr := s.liveAllowedDomains()
	if allowErr != nil {
		return "", allowErr
	}
	matched := false
	for _, dom := range allowed {
		if RuleMatches(dom, normHost) {
			matched = true
			break
		}
	}
	if !matched {
		return "", fmt.Errorf("domain %q is not on the live Mixtape cookie allowlist", normHost)
	}

	// Resolve DNS and refuse any hostname resolving to a non-public/blocked IP.
	addrs, dnsErr := s.lookupIP(ctx, normHost)
	if dnsErr != nil || len(addrs) == 0 {
		return "", fmt.Errorf("could not verify public IP for %q", normHost)
	}
	for _, ip := range addrs {
		if isBlockedIP(ip) {
			return "", fmt.Errorf("host %q resolved to a blocked non-public IP address", normHost)
		}
	}

	return trimmed, nil
}

func sanitizeSafeURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "about:blank" {
		return trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	if u.Scheme == "" || u.Host == "" {
		return ""
	}
	clean := url.URL{
		Scheme: strings.ToLower(u.Scheme),
		Host:   strings.ToLower(u.Host),
		Path:   u.Path,
	}
	if clean.Path == "" {
		clean.Path = "/"
	}
	return clean.String()
}

func scrubBrowserText(text string) string {
	if text == "" {
		return ""
	}
	cleaned, ok := secret.RedactFailClosed(text, "[REDACTED]")
	if !ok {
		return "[REDACTED]"
	}
	lines := strings.Split(cleaned, "\n")
	for i, line := range lines {
		lines[i] = secret.MaskSecrets(line)
	}
	return strings.Join(lines, "\n")
}

func isStaleTargetOrSessionDetail(detail string) bool {
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "session with given id not found") ||
		strings.Contains(lower, "no target with given id") ||
		strings.Contains(lower, "target closed") ||
		strings.Contains(lower, "target with given id not found") ||
		strings.Contains(lower, "session closed") ||
		strings.Contains(lower, "detached from target") ||
		strings.Contains(lower, "inspected target navigated or closed") ||
		(strings.Contains(lower, "session") && strings.Contains(lower, "not found")) ||
		(strings.Contains(lower, "target") && strings.Contains(lower, "not found"))
}

// callCDP invokes one strictly allowlisted CDP method on the active connection.
func (s *BrowserMCPServer) callCDP(ctx context.Context, method string, params any, session string, dst any) error {
	if _, ok := allowedBrowserMCPMethods[method]; !ok {
		return fmt.Errorf("CDP method %q is forbidden by cookie-blind browser policy", method)
	}
	if s.cdp == nil {
		return errors.New("no active CDP connection")
	}
	err := s.cdp.call(ctx, method, params, session, dst)
	if err != nil {
		var cdpErr *CDPError
		if errors.As(err, &cdpErr) {
			if cdpErr.Kind == CDPErrUnreachable {
				if closeErr := s.closeCDPLocked(); closeErr != nil {
					_ = closeErr
				}
			} else if cdpErr.Kind == CDPErrProtocol && isStaleTargetOrSessionDetail(cdpErr.Detail) {
				s.refs = nil
				s.sessionID = ""
				s.targetID = ""
			}
		}
	}
	return err
}

func (s *BrowserMCPServer) ensurePageSessionLocked(ctx context.Context) error {
	if s.cdp != nil && s.sessionID != "" && s.targetID != "" {
		return nil
	}
	if closeErr := s.closeCDPLocked(); closeErr != nil {
		_ = closeErr
	}

	c, err := s.connectCDP(ctx, s.cfg.CDPPort)
	if err != nil {
		return err
	}
	s.cdp = c

	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	if err = s.callCDP(ctx, "Target.getTargets", struct{}{}, "", &targets); err != nil {
		if closeErr := s.closeCDPLocked(); closeErr != nil {
			_ = closeErr
		}
		return err
	}

	targetID := ""
	for _, t := range targets.TargetInfos {
		if t.Type == "page" && t.TargetID != "" {
			targetID = t.TargetID
			break
		}
	}
	if targetID == "" {
		var made struct {
			TargetID string `json:"targetId"`
		}
		if err = s.callCDP(ctx, "Target.createTarget", map[string]string{"url": "about:blank"}, "", &made); err != nil {
			if closeErr := s.closeCDPLocked(); closeErr != nil {
				_ = closeErr
			}
			return err
		}
		if made.TargetID == "" {
			if closeErr := s.closeCDPLocked(); closeErr != nil {
				_ = closeErr
			}
			return errors.New("browser did not return a page target")
		}
		targetID = made.TargetID
	}

	var attached struct {
		SessionID string `json:"sessionId"`
	}
	attachParams := struct {
		TargetID string `json:"targetId"`
		Flatten  bool   `json:"flatten"`
	}{
		TargetID: targetID,
		Flatten:  true,
	}
	if err = s.callCDP(ctx, "Target.attachToTarget", attachParams, "", &attached); err != nil || attached.SessionID == "" {
		if closeErr := s.closeCDPLocked(); closeErr != nil {
			_ = closeErr
		}
		if err != nil {
			return err
		}
		return errors.New("browser did not return a CDP page session")
	}

	s.targetID = targetID
	s.sessionID = attached.SessionID
	return nil
}

func (s *BrowserMCPServer) currentPageMetaLocked(ctx context.Context) (frameURL, targetURL, title string, err error) {
	var frameTree struct {
		FrameTree struct {
			Frame struct {
				URL string `json:"url"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if fErr := s.callCDP(ctx, "Page.getFrameTree", struct{}{}, s.sessionID, &frameTree); fErr != nil {
		return "", "", "", fErr
	}
	frameURL = strings.TrimSpace(frameTree.FrameTree.Frame.URL)

	var targetInfo struct {
		TargetInfo struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"targetInfo"`
	}
	if tErr := s.callCDP(ctx, "Target.getTargetInfo", map[string]string{"targetId": s.targetID}, "", &targetInfo); tErr == nil {
		targetURL = strings.TrimSpace(targetInfo.TargetInfo.URL)
		title = targetInfo.TargetInfo.Title
	}
	return frameURL, targetURL, title, nil
}

func (s *BrowserMCPServer) validatePageURLs(ctx context.Context, frameURL, targetURL string, allowBlank bool) (string, error) {
	hasFrame := frameURL != "" && frameURL != "about:blank"
	hasTarget := targetURL != "" && targetURL != "about:blank"
	if !hasFrame && !hasTarget {
		if allowBlank {
			if frameURL != "" {
				return frameURL, nil
			}
			return targetURL, nil
		}
		return "", errors.New("no allowlisted page is loaded; call browser_navigate first")
	}
	if hasFrame {
		if _, err := s.validateURL(ctx, frameURL); err != nil {
			return "", err
		}
	}
	if hasTarget && targetURL != frameURL {
		if _, err := s.validateURL(ctx, targetURL); err != nil {
			return "", err
		}
	}
	if hasFrame {
		return frameURL, nil
	}
	return targetURL, nil
}

func (s *BrowserMCPServer) blankTabLocked(ctx context.Context) {
	s.refs = nil
	if s.cdp == nil || s.sessionID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if navErr := s.callCDP(cleanupCtx, "Page.navigate", map[string]string{"url": "about:blank"}, s.sessionID, nil); navErr != nil {
		_ = navErr
	}
}

func (s *BrowserMCPServer) closeExtraPageTargetsLocked(ctx context.Context) error {
	if s.cdp == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()

	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			URL      string `json:"url"`
		} `json:"targetInfos"`
	}
	if err := s.callCDP(cleanupCtx, "Target.getTargets", struct{}{}, "", &targets); err != nil {
		return err
	}
	var closeErr error
	for _, t := range targets.TargetInfos {
		if t.Type != "page" || t.TargetID == "" || t.TargetID == s.targetID {
			continue
		}
		if err := s.callCDP(cleanupCtx, "Target.closeTarget", map[string]string{"targetId": t.TargetID}, "", nil); err != nil && closeErr == nil {
			closeErr = err
		}
	}
	return closeErr
}

// enforceCurrentPageAllowedLocked checks the tab's real CDP URL against the live
// allowlist before any action tool runs; if disallowed or revoked, immediately
// navigates the tab to about:blank and fails closed.
func (s *BrowserMCPServer) enforceCurrentPageAllowedLocked(ctx context.Context) (string, error) {
	if err := s.ensurePageSessionLocked(ctx); err != nil {
		return "", err
	}
	frameURL, targetURL, _, err := s.currentPageMetaLocked(ctx)
	if err != nil {
		return "", err
	}
	hasFrame := frameURL != "" && frameURL != "about:blank"
	hasTarget := targetURL != "" && targetURL != "about:blank"
	if !hasFrame && !hasTarget {
		return "", errors.New("no allowlisted page is loaded; call browser_navigate first")
	}
	curURL, vErr := s.validatePageURLs(ctx, frameURL, targetURL, false)
	if vErr != nil {
		s.blankTabLocked(ctx)
		return "", fmt.Errorf("current page is no longer allowed (%w); reset tab to about:blank", vErr)
	}
	return curURL, nil
}

func (s *BrowserMCPServer) waitPostNav(ctx context.Context) error {
	if s.postNavWait <= 0 {
		return nil
	}
	timer := time.NewTimer(s.postNavWait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *BrowserMCPServer) checkPostActionRedirectLocked(ctx context.Context, prevURL string) error {
	if err := s.waitPostNav(ctx); err != nil {
		if closeErr := s.closeExtraPageTargetsLocked(ctx); closeErr != nil {
			_ = closeErr
		}
		s.blankTabLocked(ctx)
		return err
	}
	if popupErr := s.closeExtraPageTargetsLocked(ctx); popupErr != nil {
		s.blankTabLocked(ctx)
		return fmt.Errorf("failed to close spawned popup target (%w); reset tab to about:blank", popupErr)
	}
	frameURL, targetURL, _, err := s.currentPageMetaLocked(ctx)
	if err != nil {
		s.blankTabLocked(ctx)
		return err
	}
	curURL, vErr := s.validatePageURLs(ctx, frameURL, targetURL, true)
	if vErr != nil {
		s.blankTabLocked(ctx)
		return fmt.Errorf("page redirected to disallowed URL (%w); reset tab to about:blank", vErr)
	}
	if curURL == "" || curURL == "about:blank" {
		s.refs = nil
		return nil
	}
	if curURL != prevURL {
		s.refs = nil
	}
	return nil
}

func argString(args map[string]any, key string) (string, bool) {
	v, exists := args[key]
	if !exists {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// --- Tool implementations ---

func (s *BrowserMCPServer) toolNavigate(ctx context.Context, args map[string]any) (any, error) {
	rawURL, _ := argString(args, "url")
	validURL, err := s.validateURL(ctx, rawURL)
	if err != nil {
		return nil, err
	}

	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	if err = s.ensurePageSessionLocked(ctx); err != nil {
		return nil, err
	}
	s.refs = nil

	var navRes struct {
		ErrorText string `json:"errorText"`
	}
	if err = s.callCDP(ctx, "Page.navigate", map[string]string{"url": validURL}, s.sessionID, &navRes); err != nil {
		return nil, err
	}
	if navRes.ErrorText != "" {
		if closeErr := s.closeExtraPageTargetsLocked(ctx); closeErr != nil {
			_ = closeErr
		}
		s.blankTabLocked(ctx)
		return nil, fmt.Errorf("navigation failed: %s", scrubBrowserText(navRes.ErrorText))
	}

	if err = s.waitPostNav(ctx); err != nil {
		if closeErr := s.closeExtraPageTargetsLocked(ctx); closeErr != nil {
			_ = closeErr
		}
		s.blankTabLocked(ctx)
		return nil, err
	}

	if popupErr := s.closeExtraPageTargetsLocked(ctx); popupErr != nil {
		s.blankTabLocked(ctx)
		return nil, fmt.Errorf("failed to close spawned popup target (%w); reset tab to about:blank", popupErr)
	}

	frameURL, targetURL, title, err := s.currentPageMetaLocked(ctx)
	if err != nil {
		s.blankTabLocked(ctx)
		return nil, err
	}
	landedURL, vErr := s.validatePageURLs(ctx, frameURL, targetURL, false)
	if vErr != nil {
		s.blankTabLocked(ctx)
		return nil, fmt.Errorf("navigation redirected to disallowed URL (%w); reset tab to about:blank", vErr)
	}

	return map[string]any{
		"url":   sanitizeSafeURL(landedURL),
		"title": scrubBrowserText(title),
	}, nil
}

type axValue struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}

type axProperty struct {
	Name  string  `json:"name"`
	Value axValue `json:"value"`
}

type axNode struct {
	NodeID           string       `json:"nodeId"`
	Ignored          bool         `json:"ignored"`
	Role             *axValue     `json:"role"`
	Name             *axValue     `json:"name"`
	Value            *axValue     `json:"value"`
	Description      *axValue     `json:"description"`
	Properties       []axProperty `json:"properties"`
	ChildIDs         []string     `json:"childIds"`
	BackendDOMNodeID int64        `json:"backendDOMNodeId"`
}

func axValString(v *axValue) string {
	if v == nil || v.Value == nil {
		return ""
	}
	switch x := v.Value.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return ""
	}
}

func axNodeIsPasswordByAX(n *axNode) bool {
	role := strings.ToLower(axValString(n.Role))
	if strings.Contains(role, "password") {
		return true
	}
	for _, prop := range n.Properties {
		pName := strings.ToLower(prop.Name)
		switch pName {
		case "password":
			if b, ok := prop.Value.Value.(bool); ok && b {
				return true
			}
			if strings.EqualFold(axValString(&prop.Value), "true") {
				return true
			}
		case "inputtype":
			if strings.EqualFold(axValString(&prop.Value), "password") {
				return true
			}
		case "autocomplete":
			if strings.Contains(strings.ToLower(axValString(&prop.Value)), "password") {
				return true
			}
		}
	}
	return false
}

func (s *BrowserMCPServer) domNodeIsPasswordLocked(ctx context.Context, backendNodeID int64) (bool, error) {
	var desc struct {
		Node struct {
			Attributes []string `json:"attributes"`
		} `json:"node"`
	}
	if err := s.callCDP(ctx, "DOM.describeNode", map[string]any{"backendNodeId": backendNodeID}, s.sessionID, &desc); err != nil {
		return true, err
	}
	attrs := desc.Node.Attributes
	for i := 0; i+1 < len(attrs); i += 2 {
		k := strings.ToLower(attrs[i])
		v := strings.ToLower(attrs[i+1])
		if k == "type" && v == "password" {
			return true, nil
		}
		if k == "autocomplete" && strings.Contains(v, "password") {
			return true, nil
		}
	}
	return false, nil
}

func (s *BrowserMCPServer) toolSnapshot(ctx context.Context) (string, error) {
	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	curURL, err := s.enforceCurrentPageAllowedLocked(ctx)
	if err != nil {
		return "", err
	}

	var axRes struct {
		Nodes []axNode `json:"nodes"`
	}
	if err = s.callCDP(ctx, "Accessibility.getFullAXTree", struct{}{}, s.sessionID, &axRes); err != nil {
		return "", err
	}

	nodesByID := make(map[string]*axNode, len(axRes.Nodes))
	hasParent := make(map[string]bool, len(axRes.Nodes))
	for i := range axRes.Nodes {
		n := &axRes.Nodes[i]
		nodesByID[n.NodeID] = n
		for _, cid := range n.ChildIDs {
			hasParent[cid] = true
		}
	}

	roots := make([]*axNode, 0, 1)
	for i := range axRes.Nodes {
		n := &axRes.Nodes[i]
		if !hasParent[n.NodeID] {
			roots = append(roots, n)
		}
	}
	if len(roots) == 0 && len(axRes.Nodes) > 0 {
		roots = append(roots, &axRes.Nodes[0])
	}

	refs := make(map[string]int64)
	refNum := 0
	emitted := 0
	domChecks := 0
	truncated := false
	visited := make(map[string]bool, len(axRes.Nodes))

	var b strings.Builder
	fmt.Fprintf(&b, "URL: %s\n", scrubBrowserText(sanitizeSafeURL(curURL)))

	var walk func(n *axNode, depth int, inPassword bool)
	walk = func(n *axNode, depth int, inPassword bool) {
		if n == nil || truncated || visited[n.NodeID] {
			return
		}
		visited[n.NodeID] = true

		nodeInPassword := inPassword || axNodeIsPasswordByAX(n)
		if !n.Ignored {
			role := strings.TrimSpace(axValString(n.Role))
			name := strings.TrimSpace(axValString(n.Name))
			val := axValString(n.Value)

			lowerRole := strings.ToLower(role)
			isInputRole := lowerRole == "textbox" || lowerRole == "textfield" || lowerRole == "searchbox" || lowerRole == "combobox"
			if !nodeInPassword && ((val != "" && (isInputRole || lowerRole == "")) || (isInputRole && len(n.ChildIDs) > 0)) {
				if n.BackendDOMNodeID <= 0 || domChecks >= maxBrowserMCPDOMChecks {
					nodeInPassword = true
				} else {
					domChecks++
					isPwd, domErr := s.domNodeIsPasswordLocked(ctx, n.BackendDOMNodeID)
					if domErr != nil || isPwd {
						nodeInPassword = true
					}
				}
			}

			if inPassword {
				if name != "" {
					name = "[redacted]"
				}
				if val != "" {
					val = "[redacted]"
				}
			} else if nodeInPassword && val != "" {
				val = "[redacted]"
			}

			meaningful := name != "" || val != "" || (n.BackendDOMNodeID > 0 && role != "" && lowerRole != "generic" && lowerRole != "none" && lowerRole != "inlinetextbox")
			if meaningful {
				if emitted >= maxBrowserMCPSnapshotNodes {
					truncated = true
					return
				}
				var line strings.Builder
				indent := min(depth, 12)
				for range indent {
					line.WriteString("  ")
				}
				if n.BackendDOMNodeID > 0 {
					refNum++
					ref := fmt.Sprintf("e%d", refNum)
					refs[ref] = n.BackendDOMNodeID
					fmt.Fprintf(&line, "[%s] ", ref)
				}
				if role != "" {
					line.WriteString(scrubBrowserText(role))
				} else {
					line.WriteString("node")
				}
				if name != "" {
					if inPassword {
						line.WriteString(` "[redacted]"`)
					} else {
						fmt.Fprintf(&line, " %q", scrubBrowserText(name))
					}
				}
				if val != "" {
					if nodeInPassword {
						line.WriteString(` value="[redacted]"`)
					} else {
						fmt.Fprintf(&line, " value=%q", scrubBrowserText(val))
					}
				}
				line.WriteByte('\n')
				if b.Len()+line.Len() > maxBrowserMCPSnapshotBytes {
					truncated = true
					return
				}
				b.WriteString(line.String())
				emitted++
			}
		}

		nextDepth := depth
		if !n.Ignored {
			nextDepth = depth + 1
		}
		for _, cid := range n.ChildIDs {
			if truncated {
				return
			}
			if child, ok := nodesByID[cid]; ok {
				walk(child, nextDepth, nodeInPassword)
			}
		}
	}

	for _, root := range roots {
		walk(root, 0, false)
	}
	if truncated {
		b.WriteString("...[truncated]\n")
	}

	s.refs = refs
	return b.String(), nil
}

func (s *BrowserMCPServer) resolveRefLocked(ref string) (int64, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return 0, errors.New("ref is required")
	}
	if s.refs == nil {
		return 0, errors.New("no snapshot refs available; call browser_snapshot first")
	}
	nodeID, ok := s.refs[trimmed]
	if !ok || nodeID <= 0 {
		return 0, fmt.Errorf("unknown or stale ref %q; call browser_snapshot to refresh refs", trimmed)
	}
	return nodeID, nil
}

func (s *BrowserMCPServer) toolClick(ctx context.Context, args map[string]any) (string, error) {
	ref, _ := argString(args, "ref")

	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	prevURL, err := s.enforceCurrentPageAllowedLocked(ctx)
	if err != nil {
		return "", err
	}
	nodeID, err := s.resolveRefLocked(ref)
	if err != nil {
		return "", err
	}

	if scrollErr := s.callCDP(ctx, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": nodeID}, s.sessionID, nil); scrollErr != nil {
		_ = scrollErr
	}

	var box struct {
		Model struct {
			Content []float64 `json:"content"`
			Border  []float64 `json:"border"`
		} `json:"model"`
	}
	if err = s.callCDP(ctx, "DOM.getBoxModel", map[string]any{"backendNodeId": nodeID}, s.sessionID, &box); err != nil {
		return "", err
	}
	quad := box.Model.Content
	if len(quad) < 8 {
		quad = box.Model.Border
	}
	if len(quad) < 8 {
		return "", fmt.Errorf("element %q has no clickable layout box", ref)
	}
	cx := (quad[0] + quad[2] + quad[4] + quad[6]) / 4.0
	cy := (quad[1] + quad[3] + quad[5] + quad[7]) / 4.0
	if math.IsNaN(cx) || math.IsInf(cx, 0) || math.IsNaN(cy) || math.IsInf(cy, 0) {
		return "", fmt.Errorf("element %q has invalid layout coordinates", ref)
	}

	press := map[string]any{
		"type":       "mousePressed",
		"x":          cx,
		"y":          cy,
		"button":     "left",
		"clickCount": 1,
	}
	release := map[string]any{
		"type":       "mouseReleased",
		"x":          cx,
		"y":          cy,
		"button":     "left",
		"clickCount": 1,
	}
	if err = s.callCDP(ctx, "Input.dispatchMouseEvent", press, s.sessionID, nil); err != nil {
		return "", err
	}
	if err = s.callCDP(ctx, "Input.dispatchMouseEvent", release, s.sessionID, nil); err != nil {
		return "", err
	}

	if err = s.checkPostActionRedirectLocked(ctx, prevURL); err != nil {
		return "", err
	}
	return fmt.Sprintf("clicked %s", strings.TrimSpace(ref)), nil
}

func (s *BrowserMCPServer) toolFill(ctx context.Context, args map[string]any) (string, error) {
	ref, _ := argString(args, "ref")
	text, hasText := argString(args, "text")
	if !hasText {
		return "", errors.New("text is required")
	}

	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	if _, err := s.enforceCurrentPageAllowedLocked(ctx); err != nil {
		return "", err
	}
	nodeID, err := s.resolveRefLocked(ref)
	if err != nil {
		return "", err
	}

	if scrollErr := s.callCDP(ctx, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": nodeID}, s.sessionID, nil); scrollErr != nil {
		_ = scrollErr
	}
	if err = s.callCDP(ctx, "DOM.focus", map[string]any{"backendNodeId": nodeID}, s.sessionID, nil); err != nil {
		return "", err
	}

	// Select all + Backspace to clear existing value without any JS execution.
	mod := 2 // Ctrl on Linux
	if s.osKind == OSMacOS {
		mod = 4 // Meta on macOS
	}
	selectDown := map[string]any{
		"type":                  "rawKeyDown",
		"key":                   "a",
		"code":                  "KeyA",
		"windowsVirtualKeyCode": 65,
		"modifiers":             mod,
	}
	if s.osKind == OSMacOS {
		selectDown["commands"] = []string{"selectAll"}
	}
	selectUp := map[string]any{
		"type":                  "keyUp",
		"key":                   "a",
		"code":                  "KeyA",
		"windowsVirtualKeyCode": 65,
		"modifiers":             mod,
	}
	if err = s.callCDP(ctx, "Input.dispatchKeyEvent", selectDown, s.sessionID, nil); err != nil {
		return "", err
	}
	if err = s.callCDP(ctx, "Input.dispatchKeyEvent", selectUp, s.sessionID, nil); err != nil {
		return "", err
	}
	bs := allowedBrowserKeys["Backspace"]
	if err = s.dispatchKeySpecLocked(ctx, bs); err != nil {
		return "", err
	}

	if text != "" {
		if err = s.callCDP(ctx, "Input.insertText", map[string]string{"text": text}, s.sessionID, nil); err != nil {
			return "", err
		}
	}
	// Never echo filled text back in tool output.
	return fmt.Sprintf("filled %s", strings.TrimSpace(ref)), nil
}

func (s *BrowserMCPServer) dispatchKeySpecLocked(ctx context.Context, spec allowedKeySpec) error {
	down := map[string]any{
		"type":                  "rawKeyDown",
		"key":                   spec.key,
		"code":                  spec.code,
		"windowsVirtualKeyCode": spec.keyCode,
	}
	if spec.text != "" {
		down["text"] = spec.text
		down["unmodifiedText"] = spec.text
	}
	up := map[string]any{
		"type":                  "keyUp",
		"key":                   spec.key,
		"code":                  spec.code,
		"windowsVirtualKeyCode": spec.keyCode,
	}
	if err := s.callCDP(ctx, "Input.dispatchKeyEvent", down, s.sessionID, nil); err != nil {
		return err
	}
	return s.callCDP(ctx, "Input.dispatchKeyEvent", up, s.sessionID, nil)
}

func (s *BrowserMCPServer) toolPressKey(ctx context.Context, args map[string]any) (string, error) {
	keyName, _ := argString(args, "key")
	spec, ok := allowedBrowserKeys[keyName]
	if !ok {
		return "", fmt.Errorf("key %q is not allowed; permitted keys: Enter, Tab, Escape, ArrowDown, ArrowUp, PageDown, PageUp, Backspace", keyName)
	}

	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	prevURL, err := s.enforceCurrentPageAllowedLocked(ctx)
	if err != nil {
		return "", err
	}
	if err = s.dispatchKeySpecLocked(ctx, spec); err != nil {
		return "", err
	}
	if spec.key == "Enter" {
		if err = s.checkPostActionRedirectLocked(ctx, prevURL); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("pressed %s", spec.key), nil
}

func (s *BrowserMCPServer) toolScroll(ctx context.Context, args map[string]any) (string, error) {
	dir, _ := argString(args, "direction")
	dir = strings.ToLower(strings.TrimSpace(dir))
	if dir != "up" && dir != "down" && dir != "left" && dir != "right" {
		return "", errors.New("direction must be one of: up, down, left, right")
	}

	amount := browserMCPDefaultScroll
	if rawAmt, exists := args["amount"]; exists && rawAmt != nil {
		switch v := rawAmt.(type) {
		case float64:
			amount = int(v)
		case int:
			amount = v
		default:
			return "", errors.New("amount must be an integer")
		}
	}
	if amount < 1 {
		amount = 1
	}
	if amount > browserMCPMaxScrollAmount {
		amount = browserMCPMaxScrollAmount
	}

	var deltaX, deltaY float64
	switch dir {
	case "down":
		deltaY = float64(amount)
	case "up":
		deltaY = -float64(amount)
	case "right":
		deltaX = float64(amount)
	case "left":
		deltaX = -float64(amount)
	}

	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	if _, err := s.enforceCurrentPageAllowedLocked(ctx); err != nil {
		return "", err
	}
	ev := map[string]any{
		"type":   "mouseWheel",
		"x":      100,
		"y":      100,
		"deltaX": deltaX,
		"deltaY": deltaY,
	}
	if err := s.callCDP(ctx, "Input.dispatchMouseEvent", ev, s.sessionID, nil); err != nil {
		return "", err
	}
	return fmt.Sprintf("scrolled %s %d", dir, amount), nil
}

func (s *BrowserMCPServer) toolScreenshot(ctx context.Context) (mimeType, b64Data string, err error) {
	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	if _, err = s.enforceCurrentPageAllowedLocked(ctx); err != nil {
		return "", "", err
	}

	var shot struct {
		Data string `json:"data"`
	}
	params := map[string]any{
		"format":  "jpeg",
		"quality": 70,
	}
	if err = s.callCDP(ctx, "Page.captureScreenshot", params, s.sessionID, &shot); err != nil {
		return "", "", err
	}
	if shot.Data == "" {
		return "", "", errors.New("browser returned an empty screenshot")
	}
	if len(shot.Data) > maxBrowserMCPScreenshotB64 {
		return "", "", errors.New("screenshot exceeds maximum allowed size")
	}
	decoded, decErr := base64.StdEncoding.DecodeString(shot.Data)
	if decErr != nil {
		return "", "", errors.New("browser returned invalid screenshot encoding")
	}
	mime := "image/jpeg"
	if bytes.HasPrefix(decoded, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		mime = "image/png"
	}
	return mime, shot.Data, nil
}

func (s *BrowserMCPServer) toolStatus(ctx context.Context) (map[string]any, error) {
	allowed, allowErr := s.liveAllowedDomains()
	allowedCount := len(allowed)

	s.cdpMu.Lock()
	defer s.cdpMu.Unlock()

	out := map[string]any{
		"cdp_port":        s.cfg.CDPPort,
		"cdp_reachable":   false,
		"allowed_domains": allowedCount,
		"url":             "",
		"title":           "",
	}
	if allowErr != nil {
		out["allowlist_error"] = allowErr.Error()
	}

	if err := s.ensurePageSessionLocked(ctx); err != nil {
		return out, nil
	}
	out["cdp_reachable"] = true
	if s.cdp != nil && s.cdp.Browser != "" {
		out["browser"] = s.cdp.Browser
	}

	frameURL, targetURL, title, err := s.currentPageMetaLocked(ctx)
	if err != nil {
		return out, nil
	}
	curURL, vErr := s.validatePageURLs(ctx, frameURL, targetURL, true)
	if vErr != nil {
		s.blankTabLocked(ctx)
		out["url"] = "about:blank"
		out["title"] = ""
		return out, nil
	}
	out["url"] = sanitizeSafeURL(curURL)
	out["title"] = scrubBrowserText(title)
	return out, nil
}

// --- MCP JSON-RPC 2.0 dispatch ---

type browserMCPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type browserMCPResponse struct {
	JSONRPC string              `json:"jsonrpc"`
	ID      json.RawMessage     `json:"id"`
	Result  any                 `json:"result,omitempty"`
	Error   *browserMCPRPCError `json:"error,omitempty"`
}

type browserMCPRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type browserMCPToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func browserMCPToolDefinitions() []browserMCPToolDef {
	return []browserMCPToolDef{
		{
			Name:        "browser_navigate",
			Description: "Navigate the Mixtape sink browser tab to an https:// URL on the live Mixtape cookie allowlist.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url": map[string]any{
						"type":        "string",
						"description": "Target https:// URL on an allowlisted domain.",
					},
				},
				"required": []string{"url"},
			},
		},
		{
			Name:        "browser_snapshot",
			Description: "Capture a bounded, ref-numbered accessibility tree of the current allowlisted page (passwords redacted, secrets scrubbed).",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "browser_click",
			Description: "Click an element by its snapshot ref (e.g. e1) on the current allowlisted page.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ref": map[string]any{
						"type":        "string",
						"description": "Element reference from browser_snapshot (e.g. e1).",
					},
				},
				"required": []string{"ref"},
			},
		},
		{
			Name:        "browser_fill",
			Description: "Focus an element by its snapshot ref, clear its value, and insert text without echoing the text back.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ref": map[string]any{
						"type":        "string",
						"description": "Element reference from browser_snapshot (e.g. e2).",
					},
					"text": map[string]any{
						"type":        "string",
						"description": "Text to insert into the focused field.",
					},
				},
				"required": []string{"ref", "text"},
			},
		},
		{
			Name:        "browser_press_key",
			Description: "Press one of the permitted navigation/editing keys (Enter, Tab, Escape, ArrowDown, ArrowUp, PageDown, PageUp, Backspace).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key": map[string]any{
						"type":        "string",
						"enum":        []string{"Enter", "Tab", "Escape", "ArrowDown", "ArrowUp", "PageDown", "PageUp", "Backspace"},
						"description": "Key name to press.",
					},
				},
				"required": []string{"key"},
			},
		},
		{
			Name:        "browser_scroll",
			Description: "Scroll the current allowlisted page in a direction by a bounded pixel amount.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"direction": map[string]any{
						"type":        "string",
						"enum":        []string{"up", "down", "left", "right"},
						"description": "Scroll direction.",
					},
					"amount": map[string]any{
						"type":        "integer",
						"description": "Scroll distance in pixels (1..4000, default 400).",
					},
				},
				"required": []string{"direction"},
			},
		},
		{
			Name:        "browser_screenshot",
			Description: "Capture a screenshot of the current allowlisted page as an image content block.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "browser_status",
			Description: "Return safe origin+path, scrubbed title, allowlisted domain count, and CDP reachability (never cookie names or values).",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}

func isNotificationID(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0
}

func (s *BrowserMCPServer) handleRPC(ctx context.Context, raw []byte) ([]byte, bool) {
	var req browserMCPRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return marshalRPCResp(browserMCPResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &browserMCPRPCError{Code: -32700, Message: "parse error"},
		}), true
	}
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return marshalRPCResp(browserMCPResponse{
			JSONRPC: "2.0",
			ID:      nonEmptyID(req.ID),
			Error:   &browserMCPRPCError{Code: -32600, Message: "unsupported jsonrpc version"},
		}), true
	}

	if req.Method == "notifications/initialized" || (isNotificationID(req.ID) && strings.HasPrefix(req.Method, "notifications/")) {
		return nil, false
	}

	resp := browserMCPResponse{
		JSONRPC: "2.0",
		ID:      nonEmptyID(req.ID),
	}

	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": browserMCPProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    browserMCPServerName,
				"version": browserMCPServerVersion,
			},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{
			"tools": browserMCPToolDefinitions(),
		}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			resp.Error = &browserMCPRPCError{Code: -32602, Message: "invalid tools/call parameters"}
		} else {
			if params.Arguments == nil {
				params.Arguments = map[string]any{}
			}
			result, rpcErr := s.dispatchTool(ctx, params.Name, params.Arguments)
			if rpcErr != nil {
				resp.Error = rpcErr
			} else {
				resp.Result = result
			}
		}
	default:
		if isNotificationID(req.ID) {
			return nil, false
		}
		resp.Error = &browserMCPRPCError{Code: -32601, Message: fmt.Sprintf("method %q not found", req.Method)}
	}

	return marshalRPCResp(resp), true
}

func (s *BrowserMCPServer) dispatchTool(ctx context.Context, name string, args map[string]any) (any, *browserMCPRPCError) {
	toolErrResult := func(err error) any {
		return map[string]any{
			"isError": true,
			"content": []map[string]any{
				{"type": "text", "text": scrubBrowserText(err.Error())},
			},
		}
	}
	textResult := func(text string) any {
		return map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": text},
			},
		}
	}
	jsonResult := func(v any) any {
		raw, err := json.Marshal(v)
		if err != nil {
			return toolErrResult(err)
		}
		return textResult(string(raw))
	}

	switch name {
	case "browser_navigate":
		res, err := s.toolNavigate(ctx, args)
		if err != nil {
			return toolErrResult(err), nil
		}
		return jsonResult(res), nil
	case "browser_snapshot":
		tree, err := s.toolSnapshot(ctx)
		if err != nil {
			return toolErrResult(err), nil
		}
		return textResult(tree), nil
	case "browser_click":
		msg, err := s.toolClick(ctx, args)
		if err != nil {
			return toolErrResult(err), nil
		}
		return textResult(msg), nil
	case "browser_fill":
		msg, err := s.toolFill(ctx, args)
		if err != nil {
			return toolErrResult(err), nil
		}
		return textResult(msg), nil
	case "browser_press_key":
		msg, err := s.toolPressKey(ctx, args)
		if err != nil {
			return toolErrResult(err), nil
		}
		return textResult(msg), nil
	case "browser_scroll":
		msg, err := s.toolScroll(ctx, args)
		if err != nil {
			return toolErrResult(err), nil
		}
		return textResult(msg), nil
	case "browser_screenshot":
		mime, data, err := s.toolScreenshot(ctx)
		if err != nil {
			return toolErrResult(err), nil
		}
		return map[string]any{
			"content": []map[string]any{
				{
					"type":     "image",
					"mimeType": mime,
					"data":     data,
				},
			},
		}, nil
	case "browser_status":
		st, err := s.toolStatus(ctx)
		if err != nil {
			return toolErrResult(err), nil
		}
		return jsonResult(st), nil
	default:
		return nil, &browserMCPRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool %q", name)}
	}
}

func nonEmptyID(id json.RawMessage) json.RawMessage {
	if isNotificationID(id) {
		return json.RawMessage("null")
	}
	return id
}

func marshalRPCResp(resp browserMCPResponse) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resp); err != nil {
		return []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"internal encode error"}}`)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// ServeStdio serves line-delimited JSON-RPC 2.0 MCP requests from stdin to stdout.
func (s *BrowserMCPServer) ServeStdio(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	br := bufio.NewReaderSize(stdin, 64*1024)
	for {
		if ctx.Err() != nil {
			return nil //nolint:nilerr // clean exit on context cancellation
		}
		line, tooLong, eof, err := readBrowserMCPLine(br, maxBrowserMCPStdioLine)
		if err != nil {
			return err
		}
		if eof {
			return nil
		}
		if tooLong {
			errResp := marshalRPCResp(browserMCPResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &browserMCPRPCError{Code: -32600, Message: "JSON-RPC line exceeds maximum size"},
			})
			if _, wErr := stdout.Write(append(errResp, '\n')); wErr != nil {
				return wErr
			}
			continue
		}
		if !utf8.Valid(line) {
			errResp := marshalRPCResp(browserMCPResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &browserMCPRPCError{Code: -32700, Message: "invalid UTF-8"},
			})
			if _, wErr := stdout.Write(append(errResp, '\n')); wErr != nil {
				return wErr
			}
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		respBytes, send := s.handleRPC(ctx, trimmed)
		if !send {
			continue
		}
		if _, wErr := stdout.Write(append(respBytes, '\n')); wErr != nil {
			return wErr
		}
	}
}

func readBrowserMCPLine(br *bufio.Reader, maxBytes int) (line []byte, tooLong, eof bool, err error) {
	var out []byte
	for {
		frag, rErr := br.ReadSlice('\n')
		if errors.Is(rErr, bufio.ErrBufferFull) {
			if !tooLong {
				if len(out)+len(frag) > maxBytes {
					tooLong = true
					out = nil
				} else {
					out = append(out, frag...)
				}
			}
			continue
		}
		if rErr != nil && !errors.Is(rErr, io.EOF) {
			return nil, false, false, rErr
		}
		if len(frag) == 0 && len(out) == 0 && errors.Is(rErr, io.EOF) {
			return nil, false, true, nil
		}
		if !tooLong {
			if len(out)+len(frag) > maxBytes {
				tooLong = true
				out = nil
			} else {
				out = append(out, frag...)
			}
		}
		if tooLong {
			return nil, true, false, nil
		}
		out = bytes.TrimSuffix(out, []byte("\n"))
		out = bytes.TrimSuffix(out, []byte("\r"))
		return out, false, false, nil
	}
}

func isAllowedLoopbackHostHeader(hostHeader string) bool {
	raw := strings.TrimSpace(hostHeader)
	if raw == "" {
		return false
	}
	host := raw
	if h, port, err := net.SplitHostPort(raw); err == nil {
		pNum, pErr := strconv.ParseUint(port, 10, 16)
		if pErr != nil || pNum == 0 {
			return false
		}
		host = h
	} else if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		host = raw[1 : len(raw)-1]
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return host == "127.0.0.1" || host == "::1"
}

// Handler returns the hardened HTTP JSON-RPC 2.0 MCP handler.
func (s *BrowserMCPServer) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")

		// Reject any browser cross-origin / DNS-rebinding attempt carrying an Origin header (even empty).
		if _, hasOrigin := r.Header["Origin"]; hasOrigin {
			http.Error(w, "forbidden: Origin header not allowed", http.StatusForbidden)
			return
		}

		// Validate loopback Host header to block DNS-rebinding whenever auth is not required or serving on loopback.
		if s.enforceLoopbackHost && !isAllowedLoopbackHostHeader(r.Host) {
			http.Error(w, "forbidden: Host header not allowed", http.StatusForbidden)
			return
		}

		// Guard shutdown state and constant-time Bearer auth under authMu.RLock.
		s.authMu.RLock()
		isClosed := s.closed
		authOK := false
		if !isClosed {
			if s.requireAuth {
				if s.authToken != nil {
					authHdr := r.Header.Get("Authorization")
					provided, hasBearer := strings.CutPrefix(authHdr, "Bearer ")
					want := s.authToken.Bytes()
					authOK = hasBearer && len(provided) > 0 && subtle.ConstantTimeCompare([]byte(provided), want) == 1
				}
			} else {
				authOK = true
			}
		}
		s.authMu.RUnlock()

		if isClosed {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			return
		}
		if !authOK {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxBrowserMCPHTTPBody)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}

		respBytes, send := s.handleRPC(r.Context(), bytes.TrimSpace(body))
		if !send {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, wErr := w.Write(respBytes); wErr != nil {
			_ = wErr
		}
	})
}

// ServeHTTP listens on cfg.ListenAddr and serves HTTP MCP requests until ctx is cancelled.
func (s *BrowserMCPServer) ServeHTTP(ctx context.Context) error {
	if strings.TrimSpace(s.cfg.ListenAddr) == "" {
		return errors.New("--listen address is required for HTTP mode")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", s.cfg.ListenAddr, err)
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener serves HTTP MCP requests on an existing net.Listener until ctx is cancelled.
func (s *BrowserMCPServer) ServeListener(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if shutErr := srv.Shutdown(shutCtx); shutErr != nil {
			_ = shutErr
		}
		err := <-errCh
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
