//go:build unix

package agents

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/gateway"
)

const (
	// MaxRemoteResponseBytes caps every remote agent HTTP response body at 4 MiB.
	MaxRemoteResponseBytes int64 = 4 << 20
	// remoteConnectTimeout bounds TCP dial and TLS handshake to remote agent endpoints.
	remoteConnectTimeout = 10 * time.Second
	// remoteTotalTimeout bounds total end-to-end HTTP request time to remote agent endpoints.
	remoteTotalTimeout = 20 * time.Second
	// remoteMCPProtocolVersion is sent in MCP Streamable HTTP fallback requests.
	remoteMCPProtocolVersion = "2025-03-26"
)

var (
	// ErrRemoteBlockedIP indicates an endpoint host or resolved IP was refused by SSRF guards.
	ErrRemoteBlockedIP = errors.New("remote agent endpoint targets a blocked IP address")
	// ErrRemoteRedirectRefused indicates the remote agent endpoint attempted an HTTP redirect.
	ErrRemoteRedirectRefused = errors.New("remote agent endpoint attempted an HTTP redirect (refused)")
	// ErrRemoteResponseTooLarge indicates the remote agent response exceeded MaxRemoteResponseBytes.
	ErrRemoteResponseTooLarge = errors.New("remote agent response exceeds 4 MiB limit")
	// ErrPushUnsupported indicates the remote agent endpoint does not support push (HTTP 404/405).
	ErrPushUnsupported = errors.New("remote agent endpoint does not support push")
	// ErrPushConflict indicates optimistic revision check failed on remote push (HTTP 409/412).
	ErrPushConflict = errors.New("remote agent files changed concurrently (revision mismatch)")
)

var (
	_ coreagents.Provider   = (*RemoteProvider)(nil)
	_ coreagents.Discoverer = (*RemoteProvider)(nil)
)

type ipLookup interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// NewAgentHTTPClient constructs an SSRF/Tailnet-hardened *http.Client for remote
// external agent endpoints.
//
// Invariants enforced:
//   - Validates every outgoing request URL with coreagents.ValidateEndpointWithOptions
//     and refuses non-literal HTTP loopback hosts (blocking DNS rebinding to loopback).
//   - Enforces IP guards again at TCP dial time after DNS resolution (reusing
//     gateway.IsInwardIP rules) and dials the validated IP directly (no TOCTOU).
//   - Unconditionally refuses link-local/cloud metadata (169.254.0.0/16, fe80::/10),
//     unspecified (0.0.0.0/8, ::), multicast/broadcast, RFC1918 LAN, non-Tailscale ULA,
//     and IPv4-mapped/compatible IPv6 equivalents — even when allowTailnet is true.
//   - Permits http:// strictly to explicit loopback IP literals (127.0.0.0/8, ::1) or
//     explicit Tailscale IP literals (100.64.0.0/10, fd7a:115c:a1e0::/48) when allowTailnet
//     is true, and https:// to public IPs or (when allowTailnet is true) Tailscale IPs.
//   - Always disables HTTP redirects (CheckRedirect returns http.ErrUseLastResponse)
//     so Authorization: Bearer headers never leak across redirects.
//   - Enforces 10s connect/TLS timeout and 20s total request timeout.
func NewAgentHTTPClient(allowTailnet bool) *http.Client {
	return newAgentHTTPClientWithResolver(allowTailnet, net.DefaultResolver)
}

func newAgentHTTPClientWithResolver(allowTailnet bool, resolver ipLookup) *http.Client {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	baseTransport := &http.Transport{
		DialContext:           newAgentDialContext(allowTailnet, resolver),
		TLSHandshakeTimeout:   remoteConnectTimeout,
		ResponseHeaderTimeout: remoteTotalTimeout,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConns:          16,
		ForceAttemptHTTP2:     true,
		Proxy:                 nil, // Never route SSRF-guarded agent traffic through ambient proxies.
	}
	return &http.Client{
		Transport: &agentRoundTripper{
			allowTailnet: allowTailnet,
			base:         baseTransport,
		},
		Timeout: remoteTotalTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type agentRoundTripper struct {
	allowTailnet bool
	base         http.RoundTripper
}

func (t *agentRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("remote agent request URL is missing")
	}
	if err := validateRemoteRequestURL(req.URL, t.allowTailnet); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(req)
}

func validateRemoteRequestURL(u *url.URL, allowTailnet bool) error {
	if u == nil {
		return errors.New("remote agent URL is missing")
	}
	if u.User != nil {
		return errors.New("remote agent URL cannot contain userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("remote agent URL cannot contain query strings or fragments")
	}
	if err := coreagents.ValidateEndpointWithOptions(u.String(), allowTailnet); err != nil {
		return err
	}
	scheme := strings.ToLower(u.Scheme)
	host := u.Hostname()
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if err := checkAgentDialIP(ip, allowTailnet, true); err != nil {
			return err
		}
		if scheme == "http" && !ip.Unmap().IsLoopback() && (!allowTailnet || !isTailscaleIP(ip.Unmap())) {
			return ErrRemoteBlockedIP
		}
		return nil
	}
	// Host is a DNS hostname: cleartext HTTP is never allowed for DNS names
	// (including localhost, to eliminate loopback DNS rebinding).
	if scheme != "https" {
		return errors.New("http endpoints are only allowed for explicit loopback or (with allow_tailnet) Tailscale IP literals; use https")
	}
	return nil
}

func newAgentDialContext(allowTailnet bool, resolver ipLookup) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   remoteConnectTimeout,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if checkErr := checkAgentDialIP(ip, allowTailnet, true); checkErr != nil {
				return nil, checkErr
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
		ips, err := resolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, ErrRemoteBlockedIP
		}
		for _, ip := range ips {
			if checkErr := checkAgentDialIP(ip, allowTailnet, false); checkErr != nil {
				return nil, checkErr
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, ErrRemoteBlockedIP
	}
}

func checkAgentDialIP(rawIP netip.Addr, allowTailnet, isLiteral bool) error {
	if !rawIP.IsValid() {
		return ErrRemoteBlockedIP
	}
	ip := normalizeAgentIP(rawIP)
	if isUnconditionallyForbiddenIP(ip) {
		return ErrRemoteBlockedIP
	}
	if !gateway.IsInwardIP(ip) {
		return nil
	}
	if isLiteral && ip.IsLoopback() {
		return nil
	}
	if allowTailnet && isTailscaleIP(ip) {
		return nil
	}
	return ErrRemoteBlockedIP
}

func normalizeAgentIP(ip netip.Addr) netip.Addr {
	if ip.Is4In6() {
		return ip.Unmap()
	}
	if ip.Is6() {
		b := ip.As16()
		allZeroPrefix := true
		for i := range 12 {
			if b[i] != 0 {
				allZeroPrefix = false
				break
			}
		}
		// Unwrap deprecated IPv4-compatible IPv6 (::a.b.c.d) except :: and ::1.
		if allZeroPrefix && (b[12] != 0 || b[13] != 0 || b[14] != 0 || (b[15] != 0 && b[15] != 1)) {
			return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		}
	}
	return ip
}

func isUnconditionallyForbiddenIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	if ip.Is4() {
		b := ip.As4()
		if b[0] == 0 {
			return true // 0.0.0.0/8 unspecified
		}
		if b[0] == 169 && b[1] == 254 {
			return true // 169.254.0.0/16 link-local / cloud metadata
		}
		if b[0] >= 224 {
			return true // 224.0.0.0/4 multicast + 240.0.0.0/4 reserved/broadcast (255.255.255.255)
		}
		return false
	}
	b := ip.As16()
	first := uint16(b[0])<<8 | uint16(b[1])
	return ip.IsUnspecified() ||
		ip.IsMulticast() ||
		(first&0xffc0) == 0xfe80 // fe80::/10 link-local
}

func isTailscaleIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	if ip.Is4() {
		b := ip.As4()
		return b[0] == 100 && (b[1]&0xc0) == 64 // 100.64.0.0/10
	}
	b := ip.As16()
	// Tailscale ULA fd7a:115c:a1e0::/48.
	return b[0] == 0xfd && b[1] == 0x7a && b[2] == 0x11 && b[3] == 0x5c && b[4] == 0xa1 && b[5] == 0xe0
}

// RemoteProvider implements coreagents.Provider and coreagents.Discoverer over
// HTTP/HTTPS (and Streamable HTTP MCP fallback) with SSRF/Tailnet guards,
// redirect refusal, 4 MiB response caps, wiped Bearer credentials, and
// fail-closed secret redaction.
type RemoteProvider struct {
	ProviderKind coreagents.ProviderKind
	HTTPClient   *http.Client

	mu            sync.Mutex
	strictClient  *http.Client
	tailnetClient *http.Client
}

// NewRemoteProvider constructs a RemoteProvider for kind using the default
// SSRF/Tailnet-hardened HTTP client per request config.
func NewRemoteProvider(kind coreagents.ProviderKind) *RemoteProvider {
	if !kind.Valid() {
		kind = coreagents.ProviderOpenBot
	}
	return &RemoteProvider{ProviderKind: kind}
}

// Kind implements coreagents.Provider.
func (p *RemoteProvider) Kind() coreagents.ProviderKind {
	if p != nil && p.ProviderKind.Valid() {
		return p.ProviderKind
	}
	return coreagents.ProviderOpenBot
}

// Capabilities implements coreagents.Provider.
func (p *RemoteProvider) Capabilities() coreagents.ProviderCapabilities {
	if p != nil && p.ProviderKind == coreagents.ProviderDot {
		return coreagents.ProviderCapabilities{CanPull: false, CanPush: false}
	}
	return coreagents.ProviderCapabilities{CanPull: true, CanPush: true}
}

func (p *RemoteProvider) httpClientFor(allowTailnet bool) *http.Client {
	if p == nil {
		return NewAgentHTTPClient(allowTailnet)
	}
	if p.HTTPClient != nil {
		return p.HTTPClient
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if allowTailnet {
		if p.tailnetClient == nil {
			p.tailnetClient = NewAgentHTTPClient(true)
		}
		return p.tailnetClient
	}
	if p.strictClient == nil {
		p.strictClient = NewAgentHTTPClient(false)
	}
	return p.strictClient
}

func (p *RemoteProvider) effectiveProvider(cfg coreagents.WorkspaceConfig) coreagents.ProviderKind {
	if cfg.Provider.Valid() {
		return cfg.Provider
	}
	return p.Kind()
}

func normalizeRemoteBase(cfg coreagents.WorkspaceConfig) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if base == "" {
		return "", errors.New("remote agent endpoint is required")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", errors.New("remote agent endpoint is not a valid URL")
	}
	if err := validateRemoteRequestURL(u, cfg.AllowTailnet); err != nil {
		return "", err
	}
	return base, nil
}

func validateRemoteExternalID(cfg coreagents.WorkspaceConfig) (string, error) {
	id := strings.TrimSpace(cfg.ExternalID)
	if id == "" {
		id = strings.TrimSpace(string(cfg.Slug))
	}
	if id == "" {
		id = "default"
	}
	if len(id) > coreagents.MaxExternalIDLen || strings.Contains(id, "..") {
		return "", errors.New("invalid remote external_id")
	}
	for i := range len(id) {
		c := id[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '\\' {
			return "", errors.New("invalid remote external_id")
		}
	}
	return id, nil
}

func applyBearerAuth(req *http.Request, auth *kernel.SecretString) {
	if req == nil || auth == nil || auth.Len() == 0 {
		return
	}
	raw := []byte(auth.Expose())
	defer clear(raw)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}
	hdr := make([]byte, 0, len("Bearer ")+len(trimmed))
	hdr = append(hdr, "Bearer "...)
	hdr = append(hdr, trimmed...)
	defer clear(hdr)
	req.Header.Set("Authorization", string(hdr))
}

func readBoundedRemoteBody(resp *http.Response) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			_ = err
		}
	}()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxRemoteResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxRemoteResponseBytes {
		return nil, ErrRemoteResponseTooLarge
	}
	return data, nil
}

func (p *RemoteProvider) doRequest(
	ctx context.Context,
	cfg coreagents.WorkspaceConfig,
	method string,
	targetURL string,
	contentType string,
	accept string,
	body []byte,
	ifMatch string,
	auth *kernel.SecretString,
) (int, http.Header, []byte, error) {
	u, err := url.Parse(targetURL)
	if err != nil {
		return 0, nil, nil, errors.New("invalid remote request URL")
	}
	if valErr := validateRemoteRequestURL(u, cfg.AllowTailnet); valErr != nil {
		return 0, nil, nil, valErr
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return 0, nil, nil, errors.New("failed to construct remote request")
	}
	req.Header.Set("User-Agent", "mixtape-hub")
	if accept != "" {
		req.Header.Set("Accept", accept)
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	applyBearerAuth(req, auth)

	client := p.httpClientFor(cfg.AllowTailnet)
	// #nosec G704 -- NewAgentHTTPClient enforces URL + dial-time SSRF/Tailnet checks and refuses redirects.
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrRemoteBlockedIP) || errors.Is(err, ErrRemoteRedirectRefused) {
			return 0, nil, nil, err
		}
		return 0, nil, nil, fmt.Errorf("remote agent request failed: %w", err)
	}
	defer func() {
		if cErr := resp.Body.Close(); cErr != nil {
			_ = cErr
		}
	}()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, nil, nil, ErrRemoteRedirectRefused
	}
	data, readErr := readBoundedRemoteBody(resp)
	if readErr != nil {
		return resp.StatusCode, resp.Header, nil, readErr
	}
	return resp.StatusCode, resp.Header, data, nil
}

// Discover implements coreagents.Discoverer against a remote agent endpoint.
// It queries GET /v1/agents, falls back to GET /v1/bots (OpenBot style) on
// 404/405, and finally falls back to Streamable HTTP MCP resources/list on 404/405.
func (p *RemoteProvider) Discover(
	ctx context.Context,
	cfg coreagents.WorkspaceConfig,
	auth *kernel.SecretString,
) ([]coreagents.DiscoveredAgent, error) {
	if p.effectiveProvider(cfg) == coreagents.ProviderDot {
		return nil, ErrPullUnsupported
	}
	base, err := normalizeRemoteBase(cfg)
	if err != nil {
		return nil, err
	}
	prov := p.effectiveProvider(cfg)

	for _, suffix := range []string{"/v1/agents", "/v1/bots"} {
		status, _, body, reqErr := p.doRequest(ctx, cfg, http.MethodGet, base+suffix, "", "application/json", nil, "", auth)
		if reqErr != nil {
			return nil, reqErr
		}
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			continue
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return nil, fmt.Errorf("remote agent endpoint rejected authentication (HTTP %d)", status)
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("remote agent discovery returned HTTP %d", status)
		}
		items, parseErr := parseDiscoveredAgentsJSON(body, prov, base, cfg.Machine)
		if parseErr != nil {
			return nil, parseErr
		}
		return coreagents.SanitizeDiscoveredAgents(items), nil
	}

	// Streamable HTTP MCP resources/list fallback.
	resources, mcpErr := p.mcpListResources(ctx, cfg, base, auth)
	if mcpErr != nil {
		return nil, mcpErr
	}
	item := synthesizeDiscoveredFromMCPResources(resources, cfg, prov, base)
	return coreagents.SanitizeDiscoveredAgents([]coreagents.DiscoveredAgent{item}), nil
}

type wireDiscoveredAgent struct {
	Provider      string `json:"provider"`
	ID            string `json:"id"`
	ExternalID    string `json:"external_id"`
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	Slug          string `json:"slug"`
	SuggestedSlug string `json:"suggested_slug"`
	Role          string `json:"role"`
	Description   string `json:"description"`
	Machine       string `json:"machine"`
	NotesCount    int    `json:"notes_count"`
	MemoryCount   int    `json:"memory_count"`
	SkillsCount   int    `json:"skills_count"`
	RoutinesCount int    `json:"routines_count"`
	MCPCount      int    `json:"mcp_count"`
	CanPush       bool   `json:"can_push"`
	DetectedAt    int64  `json:"detected_at"`
}

func parseDiscoveredAgentsJSON(body []byte, defaultProvider coreagents.ProviderKind, endpoint, machine string) ([]coreagents.DiscoveredAgent, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var rawList []wireDiscoveredAgent
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rawList); err != nil {
			return nil, errors.New("invalid JSON list from remote agent discovery")
		}
	} else {
		var env struct {
			Agents []wireDiscoveredAgent `json:"agents"`
			Bots   []wireDiscoveredAgent `json:"bots"`
			Items  []wireDiscoveredAgent `json:"items"`
		}
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, errors.New("invalid JSON object from remote agent discovery")
		}
		switch {
		case len(env.Agents) > 0:
			rawList = env.Agents
		case len(env.Bots) > 0:
			rawList = env.Bots
		default:
			rawList = env.Items
		}
	}

	now := time.Now().Unix()
	out := make([]coreagents.DiscoveredAgent, 0, min(len(rawList), coreagents.MaxDiscoveredAgentsPerMachine))
	for _, w := range rawList {
		prov := defaultProvider
		if strings.TrimSpace(w.Provider) != "" {
			if parsed, err := coreagents.ParseProviderKind(w.Provider); err == nil {
				prov = parsed
			}
		}
		extID := strings.TrimSpace(w.ExternalID)
		if extID == "" {
			extID = strings.TrimSpace(w.ID)
		}
		displayName := strings.TrimSpace(w.DisplayName)
		if displayName == "" {
			displayName = strings.TrimSpace(w.Name)
		}
		role := strings.TrimSpace(w.Role)
		if role == "" {
			role = strings.TrimSpace(w.Description)
		}
		sug := strings.TrimSpace(w.SuggestedSlug)
		if sug == "" {
			sug = strings.TrimSpace(w.Slug)
		}
		notes := w.NotesCount
		if notes == 0 && w.MemoryCount > 0 {
			notes = w.MemoryCount
		}
		m := strings.TrimSpace(w.Machine)
		if m == "" {
			m = machine
		}
		det := w.DetectedAt
		if det <= 0 {
			det = now
		}
		out = append(out, coreagents.DiscoveredAgent{
			Provider:      prov,
			ExternalID:    extID,
			DisplayName:   displayName,
			SuggestedSlug: kernel.Slug(sug),
			Role:          role,
			Machine:       m,
			Endpoint:      endpoint,
			NotesCount:    notes,
			SkillsCount:   w.SkillsCount,
			RoutinesCount: w.RoutinesCount,
			MCPCount:      w.MCPCount,
			CanPush:       w.CanPush,
			DetectedAt:    det,
		})
	}
	return out, nil
}

// Fetch implements coreagents.Provider against a remote agent endpoint.
// It fetches GET /v1/agents/{id}/snapshot, falls back to Streamable HTTP MCP
// resources/list + resources/read on 404/405, and applies secret.RedactFailClosed
// on every Markdown body (failing closed by omitting any ambiguous file and
// marking CompleteInventory = false).
func (p *RemoteProvider) Fetch(
	ctx context.Context,
	cfg coreagents.WorkspaceConfig,
	auth *kernel.SecretString,
) (coreagents.RemoteSnapshot, error) {
	if p.effectiveProvider(cfg) == coreagents.ProviderDot {
		return coreagents.RemoteSnapshot{}, ErrPullUnsupported
	}
	base, err := normalizeRemoteBase(cfg)
	if err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	extID, err := validateRemoteExternalID(cfg)
	if err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	prov := p.effectiveProvider(cfg)

	snapURL := base + "/v1/agents/" + url.PathEscape(extID) + "/snapshot"
	status, _, body, reqErr := p.doRequest(ctx, cfg, http.MethodGet, snapURL, "", "application/json", nil, "", auth)
	if reqErr != nil {
		return coreagents.RemoteSnapshot{}, reqErr
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return p.fetchViaMCP(ctx, cfg, base, extID, prov, auth)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("remote agent endpoint rejected authentication (HTTP %d)", status)
	}
	if status < 200 || status >= 300 {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("remote agent snapshot returned HTTP %d", status)
	}
	return parseAndRedactRemoteSnapshot(body, prov, extID)
}

type wireSnapshotFile struct {
	RelPath    string `json:"rel_path"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Content    string `json:"content"`
	RemoteRev  string `json:"remote_rev"`
	Rev        string `json:"rev"`
	ETag       string `json:"etag"`
	ModifiedAt int64  `json:"modified_at"`
}

type wireSnapshot struct {
	Provider          string             `json:"provider"`
	ExternalID        string             `json:"external_id"`
	DisplayName       string             `json:"display_name"`
	Name              string             `json:"name"`
	FetchedAt         int64              `json:"fetched_at"`
	CompleteInventory *bool              `json:"complete_inventory"`
	Files             []wireSnapshotFile `json:"files"`
}

func parseAndRedactRemoteSnapshot(body []byte, defaultProv coreagents.ProviderKind, defaultExtID string) (coreagents.RemoteSnapshot, error) {
	var raw wireSnapshot
	if err := json.Unmarshal(body, &raw); err != nil {
		return coreagents.RemoteSnapshot{}, errors.New("invalid JSON snapshot from remote agent")
	}
	prov := defaultProv
	if strings.TrimSpace(raw.Provider) != "" {
		if parsed, err := coreagents.ParseProviderKind(raw.Provider); err == nil {
			prov = parsed
		}
	}
	extID := strings.TrimSpace(raw.ExternalID)
	if extID == "" {
		extID = defaultExtID
	}
	fetchedAt := raw.FetchedAt
	if fetchedAt <= 0 {
		fetchedAt = time.Now().Unix()
	}
	complete := true
	if raw.CompleteInventory != nil {
		complete = *raw.CompleteInventory
	}
	if len(raw.Files) > coreagents.MaxFilesPerWorkspace {
		complete = false
	}

	limit := min(len(raw.Files), coreagents.MaxFilesPerWorkspace)
	files := make([]coreagents.RemoteFile, 0, limit)
	seen := make(map[string]struct{}, limit)
	for _, wf := range raw.Files[:limit] {
		relPath := strings.TrimSpace(wf.RelPath)
		if relPath == "" {
			relPath = strings.TrimSpace(wf.Path)
		}
		if err := coreagents.ValidateIndexedMarkdownPath(relPath); err != nil {
			complete = false
			continue
		}
		if len(wf.Content) > coreagents.MaxFileBytes || !utf8.ValidString(wf.Content) || strings.ContainsRune(wf.Content, 0) {
			complete = false
			continue
		}
		lower := strings.ToLower(relPath)
		if _, dup := seen[lower]; dup {
			complete = false
			continue
		}
		cleaned, ok := secret.RedactFailClosed(wf.Content, "")
		if !ok {
			// Fail closed: omit ambiguous file and mark inventory incomplete.
			complete = false
			continue
		}
		seen[lower] = struct{}{}
		kind, kErr := coreagents.ClassifyWorkspacePath(relPath)
		if kErr != nil || !kind.Valid() {
			kind = coreagents.FileKindMeta
		}
		rev := strings.TrimSpace(wf.RemoteRev)
		if rev == "" {
			rev = strings.TrimSpace(wf.Rev)
		}
		if rev == "" {
			rev = strings.TrimSpace(wf.ETag)
		}
		files = append(files, coreagents.RemoteFile{
			RelPath:    relPath,
			Kind:       kind,
			Content:    cleaned,
			SHA256:     coreagents.ContentSHA256(cleaned),
			RemoteRev:  rev,
			ModifiedAt: wf.ModifiedAt,
		})
	}
	slices.SortFunc(files, func(a, b coreagents.RemoteFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})

	snap := coreagents.RemoteSnapshot{
		Provider:          prov,
		ExternalID:        extID,
		DisplayName:       sanitizeSnapshotDisplayName(firstNonEmpty(raw.DisplayName, raw.Name)),
		FetchedAt:         fetchedAt,
		CompleteInventory: complete,
		Files:             files,
	}
	if err := snap.Validate(); err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	return snap, nil
}

// Push implements coreagents.Provider against PUT /v1/agents/{id}/files with
// If-Match optimistic revision checks and independent secret.FirstLine refusal
// before transmitting. Returns ErrPushUnsupported on HTTP 404/405.
func (p *RemoteProvider) Push(
	ctx context.Context,
	cfg coreagents.WorkspaceConfig,
	auth *kernel.SecretString,
	files []coreagents.RemoteFile,
) error {
	if p.effectiveProvider(cfg) == coreagents.ProviderDot {
		return ErrPushUnsupported
	}
	base, err := normalizeRemoteBase(cfg)
	if err != nil {
		return err
	}
	extID, err := validateRemoteExternalID(cfg)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	if len(files) > coreagents.MaxFilesPerWorkspace {
		return fmt.Errorf("refusing push of %d files (limit %d)", len(files), coreagents.MaxFilesPerWorkspace)
	}

	type wirePushFile struct {
		RelPath   string `json:"rel_path"`
		Content   string `json:"content"`
		SHA256    string `json:"sha256"`
		RemoteRev string `json:"remote_rev,omitempty"`
	}
	outFiles := make([]wirePushFile, 0, len(files))
	var revs []string
	for _, f := range files {
		if pathErr := coreagents.ValidateIndexedMarkdownPath(f.RelPath); pathErr != nil {
			return fmt.Errorf("refused push path %q: %w", f.RelPath, pathErr)
		}
		if len(f.Content) > coreagents.MaxFileBytes || !utf8.ValidString(f.Content) || strings.ContainsRune(f.Content, 0) {
			return fmt.Errorf("refused push file %q: oversized, non-UTF-8, or contains NUL", f.RelPath)
		}
		// Independent secret refusal before transmitting a single byte.
		if line, hasSecret := secret.FirstLine(f.Content); hasSecret {
			return fmt.Errorf("refused push file %q: line %d looks like a secret", f.RelPath, line)
		}
		sha := coreagents.ContentSHA256(f.Content)
		rev := strings.TrimSpace(f.RemoteRev)
		if rev != "" {
			revs = append(revs, rev)
		}
		outFiles = append(outFiles, wirePushFile{
			RelPath:   f.RelPath,
			Content:   f.Content,
			SHA256:    sha,
			RemoteRev: rev,
		})
	}
	slices.SortFunc(outFiles, func(a, b wirePushFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})

	ifMatch := buildIfMatchHeader(revs)
	payload, err := json.Marshal(struct {
		ExternalID string         `json:"external_id"`
		Files      []wirePushFile `json:"files"`
	}{
		ExternalID: extID,
		Files:      outFiles,
	})
	if err != nil {
		return fmt.Errorf("encode remote push payload: %w", err)
	}

	pushURL := base + "/v1/agents/" + url.PathEscape(extID) + "/files"
	status, _, _, reqErr := p.doRequest(ctx, cfg, http.MethodPut, pushURL, "application/json", "application/json", payload, ifMatch, auth)
	if reqErr != nil {
		return reqErr
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return fmt.Errorf("%w (HTTP %d)", ErrPushUnsupported, status)
	case status == http.StatusPreconditionFailed || status == http.StatusConflict:
		return fmt.Errorf("%w (HTTP %d)", ErrPushConflict, status)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("remote agent endpoint rejected authentication (HTTP %d)", status)
	case status < 200 || status >= 300:
		return fmt.Errorf("remote agent push returned HTTP %d", status)
	default:
		return nil
	}
}

func buildIfMatchHeader(revs []string) string {
	if len(revs) == 0 {
		return ""
	}
	cleaned := make([]string, 0, len(revs))
	for _, r := range revs {
		r = strings.TrimSpace(r)
		if r == "" || strings.ContainsAny(r, "\r\n") {
			continue
		}
		cleaned = append(cleaned, r)
	}
	if len(cleaned) == 0 {
		return ""
	}
	slices.Sort(cleaned)
	cleaned = slices.Compact(cleaned)
	if len(cleaned) == 1 {
		return cleaned[0]
	}
	return strings.Join(cleaned, ", ")
}

// ---------------------------------------------------------------- Streamable HTTP MCP Fallback

type mcpResourceItem struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
}

func (p *RemoteProvider) mcpRPC(
	ctx context.Context,
	cfg coreagents.WorkspaceConfig,
	base string,
	method string,
	params map[string]any,
	auth *kernel.SecretString,
) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	status, hdr, body, reqErr := p.doRequest(
		ctx,
		cfg,
		http.MethodPost,
		base,
		"application/json",
		"application/json, text/event-stream",
		reqBytes,
		"",
		auth,
	)
	if reqErr != nil {
		return nil, reqErr
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, fmt.Errorf("remote MCP endpoint rejected authentication (HTTP %d)", status)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("remote MCP %s returned HTTP %d", method, status)
	}

	jsonBody := extractMCPJSONPayload(hdr.Get("Content-Type"), body)
	var rpcResp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(jsonBody, &rpcResp); err != nil {
		return nil, fmt.Errorf("invalid JSON-RPC response for %s", method)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("remote MCP %s failed (code %d)", method, rpcResp.Error.Code)
	}
	return rpcResp.Result, nil
}

func extractMCPJSONPayload(contentType string, body []byte) []byte {
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return bytes.TrimSpace(body)
	}
	var lastData []byte
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimRight(line, "\r")
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			trimmed := strings.TrimSpace(rest)
			if trimmed != "" {
				lastData = []byte(trimmed)
			}
		}
	}
	if len(lastData) > 0 {
		return lastData
	}
	return bytes.TrimSpace(body)
}

func (p *RemoteProvider) mcpListResources(
	ctx context.Context,
	cfg coreagents.WorkspaceConfig,
	base string,
	auth *kernel.SecretString,
) ([]mcpResourceItem, error) {
	raw, err := p.mcpRPC(ctx, cfg, base, "resources/list", map[string]any{
		"protocolVersion": remoteMCPProtocolVersion,
	}, auth)
	if err != nil {
		return nil, err
	}
	var res struct {
		Resources []mcpResourceItem `json:"resources"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, errors.New("invalid MCP resources/list result")
	}
	return res.Resources, nil
}

func mcpResourceToRelPath(res mcpResourceItem) (string, bool) {
	candidates := []string{strings.TrimSpace(res.Name), strings.TrimSpace(res.URI)}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if _, after, hasScheme := strings.Cut(c, "://"); hasScheme {
			if _, pathPart, hasSlash := strings.Cut(after, "/"); hasSlash {
				c = pathPart
			} else {
				c = after
			}
		}
		c = strings.TrimPrefix(c, "/")
		if coreagents.ValidateIndexedMarkdownPath(c) == nil {
			return c, true
		}
	}
	return "", false
}

func synthesizeDiscoveredFromMCPResources(
	resources []mcpResourceItem,
	cfg coreagents.WorkspaceConfig,
	prov coreagents.ProviderKind,
	base string,
) coreagents.DiscoveredAgent {
	var notes, skills, routines, mcpCount int
	for _, res := range resources {
		rel, ok := mcpResourceToRelPath(res)
		if !ok {
			continue
		}
		kind, kErr := coreagents.ClassifyWorkspacePath(rel)
		if kErr != nil {
			continue
		}
		switch kind {
		case coreagents.FileKindMemory, coreagents.FileKindChannel:
			notes++
		case coreagents.FileKindSkills:
			skills++
		case coreagents.FileKindRoutine:
			routines++
		case coreagents.FileKindMCP:
			mcpCount++
		case coreagents.FileKindInstruction, coreagents.FileKindMeta:
			// Counted under total workspace files rather than specialized buckets.
		}
	}
	displayName := strings.TrimSpace(cfg.DisplayName)
	if displayName == "" {
		if u, err := url.Parse(base); err == nil && u.Hostname() != "" {
			displayName = prov.DisplayName() + " (" + u.Hostname() + ")"
		} else {
			displayName = prov.DisplayName()
		}
	}
	extID := strings.TrimSpace(cfg.ExternalID)
	if extID == "" {
		extID = "default"
	}
	return coreagents.DiscoveredAgent{
		Provider:      prov,
		ExternalID:    extID,
		DisplayName:   displayName,
		SuggestedSlug: cfg.Slug,
		Machine:       cfg.Machine,
		Endpoint:      base,
		NotesCount:    notes,
		SkillsCount:   skills,
		RoutinesCount: routines,
		MCPCount:      mcpCount,
		CanPush:       false,
		DetectedAt:    time.Now().Unix(),
	}
}

func (p *RemoteProvider) fetchViaMCP(
	ctx context.Context,
	cfg coreagents.WorkspaceConfig,
	base string,
	extID string,
	prov coreagents.ProviderKind,
	auth *kernel.SecretString,
) (coreagents.RemoteSnapshot, error) {
	resources, err := p.mcpListResources(ctx, cfg, base, auth)
	if err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	complete := len(resources) <= coreagents.MaxFilesPerWorkspace

	files := make([]coreagents.RemoteFile, 0, min(len(resources), coreagents.MaxFilesPerWorkspace))
	seen := make(map[string]struct{})
	for _, res := range resources {
		if len(files) >= coreagents.MaxFilesPerWorkspace {
			complete = false
			break
		}
		relPath, ok := mcpResourceToRelPath(res)
		if !ok {
			continue
		}
		lower := strings.ToLower(relPath)
		if _, dup := seen[lower]; dup {
			complete = false
			continue
		}
		raw, readErr := p.mcpRPC(ctx, cfg, base, "resources/read", map[string]any{"uri": res.URI}, auth)
		if readErr != nil {
			complete = false
			continue
		}
		var readRes struct {
			Contents []struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"contents"`
		}
		if uErr := json.Unmarshal(raw, &readRes); uErr != nil || len(readRes.Contents) == 0 {
			complete = false
			continue
		}
		text := readRes.Contents[0].Text
		if len(text) > coreagents.MaxFileBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			complete = false
			continue
		}
		cleaned, okRedact := secret.RedactFailClosed(text, "")
		if !okRedact {
			complete = false
			continue
		}
		seen[lower] = struct{}{}
		kind, kErr := coreagents.ClassifyWorkspacePath(relPath)
		if kErr != nil || !kind.Valid() {
			kind = coreagents.FileKindMeta
		}
		files = append(files, coreagents.RemoteFile{
			RelPath: relPath,
			Kind:    kind,
			Content: cleaned,
			SHA256:  coreagents.ContentSHA256(cleaned),
		})
	}
	slices.SortFunc(files, func(a, b coreagents.RemoteFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	snap := coreagents.RemoteSnapshot{
		Provider:          prov,
		ExternalID:        extID,
		FetchedAt:         time.Now().Unix(),
		CompleteInventory: complete,
		Files:             files,
	}
	if err := snap.Validate(); err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	return snap, nil
}
