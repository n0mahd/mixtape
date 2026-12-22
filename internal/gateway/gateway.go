//go:build unix

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
)

const (
	// MaxListBytes is the largest tools/list response buffered for allowlist filtering (8 MiB).
	MaxListBytes = 8 * 1024 * 1024
	// MaxRequestBodyBytes caps incoming JSON-RPC request bodies posted to the gateway (16 MiB).
	MaxRequestBodyBytes = 16 * 1024 * 1024
	// ReadTimeout is the maximum duration an upstream HTTP server may go quiet.
	ReadTimeout = 5 * time.Minute
	// ConnectTimeout bounds TCP connection establishment to upstream HTTP servers.
	ConnectTimeout = 10 * time.Second
)

var forwardUpAllowed = map[string]struct{}{
	"content-type":         {},
	"accept":               {},
	"mcp-session-id":       {},
	"mcp-protocol-version": {},
	"last-event-id":        {},
}

var forwardDownHeaders = []string{
	"Content-Type",
	"Mcp-Session-Id",
	"Mcp-Protocol-Version",
}

// IsInwardIP reports whether ip points to loopback, private, link-local (cloud
// metadata), CGNAT/Tailscale (100.64.0.0/10), multicast, broadcast, unspecified,
// or unique-local ranges (including IPv4-mapped and IPv4-compatible IPv6).
func IsInwardIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	if ip.Is6() {
		if ip.Is4In6() {
			return isInwardV4(ip.Unmap())
		}
		// Also check deprecated IPv4-compatible IPv6 (::a.b.c.d) except :: and ::1.
		b := ip.As16()
		allZeroPrefix := true
		for i := range 12 {
			if b[i] != 0 {
				allZeroPrefix = false
				break
			}
		}
		if allZeroPrefix && (b[12] != 0 || b[13] != 0 || b[14] != 0 || (b[15] != 0 && b[15] != 1)) {
			v4 := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			return isInwardV4(v4)
		}
		first := uint16(b[0])<<8 | uint16(b[1])
		return ip.IsLoopback() ||
			ip.IsUnspecified() ||
			ip.IsMulticast() ||
			(first&0xfe00) == 0xfc00 || // ULA fc00::/7
			(first&0xffc0) == 0xfe80 // link-local fe80::/10
	}
	return isInwardV4(ip)
}

func isInwardV4(ip netip.Addr) bool {
	b := ip.As4()
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		(b[0] == 255 && b[1] == 255 && b[2] == 255 && b[3] == 255) ||
		b[0] == 0 ||
		(b[0] == 100 && (b[1]&0xc0) == 64)
}

// ErrInwardHost is returned when a DNS name resolves to an inward address.
var ErrInwardHost = errors.New("the host resolves to an address the gateway won't reach")

// OutwardDialContext dials addr while blocking DNS names that resolve to any
// inward IP address (preventing SSRF and DNS rebinding). Explicit IP literals
// configured in mcp.toml (e.g. 127.0.0.1) connect directly without DNS lookup.
func OutwardDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   ConnectTimeout,
		KeepAlive: 30 * time.Second,
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if _, parseErr := netip.ParseAddr(host); parseErr == nil {
		return dialer.DialContext(ctx, network, addr)
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, ErrInwardHost
	}
	for _, ip := range ips {
		if IsInwardIP(ip) {
			return nil, ErrInwardHost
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
	return nil, ErrInwardHost
}

// NewOutwardHTTPClient builds an SSRF-safe HTTP client that refuses redirects
// and rejects DNS names resolving to inward addresses.
func NewOutwardHTTPClient() *http.Client {
	tr := &http.Transport{
		DialContext:           OutwardDialContext,
		TLSHandshakeTimeout:   ConnectTimeout,
		ResponseHeaderTimeout: ReadTimeout,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Gateway is Mixtape's MCP gateway coordinating authentication, tool allowlists,
// approvals, secret injection, response masking, OAuth2, activity logging,
// bubblewrap-sandboxed hub-run servers, and /gateway/all.
type Gateway struct {
	serversMu   sync.RWMutex
	servers     map[string]*Server
	hubOriginMu sync.RWMutex
	hubOrigin   string

	keystore   *keystore.Keystore
	Tokens     *Tokens
	Log        *UseLog
	Catalog    *CatalogCache
	Approvals  *ApprovalStore
	OAuth      *OAuthManager
	httpClient *http.Client
	supervisor *Supervisor

	reloadMu   sync.Mutex
	lastUpdate *uint64
}

// Open initializes a Gateway backed by stateDir (keystore, tokens, activity log,
// per-server sandbox state) with hub-run servers walled off from home.
func Open(stateDir, home string) (*Gateway, error) {
	ks, err := keystore.Open(stateDir)
	if err != nil {
		return nil, err
	}
	return &Gateway{
		servers:    make(map[string]*Server),
		keystore:   ks,
		Tokens:     OpenTokens(stateDir),
		Log:        OpenUseLog(stateDir),
		Catalog:    NewCatalogCache(),
		Approvals:  NewApprovalStore(),
		OAuth:      NewOAuthManager(),
		httpClient: NewOutwardHTTPClient(),
		supervisor: NewSupervisor(ks, home, stateDir),
	}, nil
}

// Close shuts down supervised hub-run servers, flushes tokens and activity logs,
// and closes idle upstream HTTP connections.
func (g *Gateway) Close() error {
	g.supervisor.Close()
	g.Log.Close()
	tokErr := g.Tokens.Close()
	g.httpClient.CloseIdleConnections()
	return tokErr
}

// SetHubOrigin configures the hub's public origin (`https://...`) used in
// approval and browser connection URLs.
func (g *Gateway) SetHubOrigin(origin string) {
	g.hubOriginMu.Lock()
	g.hubOrigin = strings.TrimRight(origin, "/")
	g.hubOriginMu.Unlock()
}

// HubOrigin returns the configured hub public origin.
func (g *Gateway) HubOrigin() string {
	g.hubOriginMu.RLock()
	defer g.hubOriginMu.RUnlock()
	return g.hubOrigin
}

// HTTPClient returns the gateway's SSRF-safe, non-redirecting HTTP client.
func (g *Gateway) HTTPClient() *http.Client {
	return g.httpClient
}

// Keystore returns the gateway's age-encrypted keystore.
func (g *Gateway) Keystore() *keystore.Keystore {
	return g.keystore
}

// SetGuard configures the pre-start validation hook for hub-run commands.
func (g *Gateway) SetGuard(guard Guard) {
	g.supervisor.SetGuard(guard)
}

// SetWalls sets the bubblewrap isolation and hidden paths for hub-run servers.
func (g *Gateway) SetWalls(walls Walls) {
	g.supervisor.SetWalls(walls)
}

// Isolation returns the configured sandbox isolation status.
func (g *Gateway) Isolation() Isolation {
	return g.supervisor.Isolation()
}

// KeyChanged restarts hub-run servers referencing keystore secret name.
func (g *Gateway) KeyChanged(name string) {
	g.supervisor.RestartUsing(name)
}

// SetServers updates the active server map, reconciles supervised hub-run
// children, and prunes stale catalog entries.
func (g *Gateway) SetServers(servers []*Server) {
	next := make(map[string]*Server, len(servers))
	hubWanted := make(map[string]HubCommand)
	active := make(map[string]struct{}, len(servers))

	for _, s := range servers {
		if s == nil {
			continue
		}
		next[s.Name] = s
		active[s.Name] = struct{}{}
		if s.Kind == ServerKindHub && s.Hub != nil {
			hubWanted[s.Name] = HubCommand{
				Command: s.Hub.Command,
				Args:    s.Hub.Args,
				Env:     s.Hub.Env,
				Network: s.Hub.Network,
			}
		}
	}

	g.supervisor.Sync(hubWanted)
	g.Catalog.Prune(active)

	g.serversMu.Lock()
	g.servers = next
	g.serversMu.Unlock()
}

// ReloadWith serializes reloads and applies the loaded server list only if its
// signed update number is not older than the currently served update.
func (g *Gateway) ReloadWith(ctx context.Context, load func(context.Context) (uint64, []*Server, bool)) {
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()
	num, servers, ok := load(ctx)
	if !ok {
		return
	}
	if g.lastUpdate != nil && num < *g.lastUpdate {
		return
	}
	v := num
	g.lastUpdate = &v
	g.SetServers(servers)
}

// Servers returns a shallow snapshot map of currently served servers.
func (g *Gateway) Servers() map[string]*Server {
	g.serversMu.RLock()
	defer g.serversMu.RUnlock()
	out := make(map[string]*Server, len(g.servers))
	maps.Copy(out, g.servers)
	return out
}

// Handler returns an http.Handler serving `/gateway/all` and `/gateway/{server}`.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/gateway/all", g.HandleMeta)
	mux.HandleFunc("/gateway/{server}", func(w http.ResponseWriter, r *http.Request) {
		g.HandleServer(w, r, r.PathValue("server"))
	})
	return mux
}

// BearerToken extracts the Bearer token from an Authorization header.
func BearerToken(headers http.Header) (string, bool) {
	auth := headers.Get("Authorization")
	if auth == "" {
		return "", false
	}
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(tok), true
}

func closeIgnoreErr(c interface{ Close() error }) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}

func ignoreErr(err error) {
	if err != nil {
		_ = err
	}
}

func writePlain(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, err := io.WriteString(w, text)
	ignoreErr(err)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Failed to encode JSON response.\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, wErr := w.Write(b)
	ignoreErr(wErr)
}

func (g *Gateway) noteFull(
	callRef, machine, server, tool string,
	verdict Verdict,
	reason string,
	durationMs *uint64,
	httpStatus *uint16,
) {
	v := verdict
	g.Log.Record(LogEntry{
		At:         nowUnix(),
		Machine:    CleanText(machine, 64),
		Server:     CleanText(server, 64),
		Tool:       CleanText(tool, 128),
		Allowed:    verdict == VerdictAllowed || verdict == VerdictApproved,
		Reason:     reason,
		Times:      1,
		CallRef:    callRef,
		Verdict:    &v,
		DurationMs: durationMs,
		HTTPStatus: httpStatus,
	})
}

func uint16Ptr(code int) *uint16 {
	if code < 0 || code > 65535 {
		return nil
	}
	// Bounds checked against [0, 65535] above.
	v := uint16(code)
	return &v
}

func durationMsPtr(d time.Duration) *uint64 {
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	// Bounds checked non-negative above.
	v := uint64(ms)
	return &v
}

func readRequestBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	limited := io.LimitReader(r.Body, MaxRequestBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if len(body) > MaxRequestBodyBytes {
		return nil, errors.New("request body is too large")
	}
	return body, nil
}

// HandleServer handles one Streamable HTTP request to `/gateway/{server}`.
func (g *Gateway) HandleServer(w http.ResponseWriter, r *http.Request, serverName string) {
	callRef := NewCallRef()
	started := time.Now()

	token, ok := BearerToken(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Send this machine's Mixtape gateway token as a Bearer token.\n")
		return
	}
	who, authed := g.Tokens.Authenticate(token)
	if !authed {
		g.noteFull(callRef, "unknown", serverName, "", VerdictDenied, "unknown or revoked token", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusUnauthorized))
		writePlain(w, http.StatusUnauthorized, "That gateway token is unknown or was revoked.\n")
		return
	}

	servers := g.Servers()
	s, exists := servers[serverName]
	if !exists || s == nil {
		g.noteFull(callRef, who.Machine, serverName, "", VerdictDenied, "no such server", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusNotFound))
		writePlain(w, http.StatusNotFound, "No server by that name in the latest signed update.\n")
		return
	}
	if !s.AllowsMachine(who.Machine) {
		g.noteFull(callRef, who.Machine, serverName, "", VerdictDenied, "machine not allowed", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusForbidden))
		writePlain(w, http.StatusForbidden, "This machine may not use that server.\n")
		return
	}

	body, err := readRequestBody(r)
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}

	canonicalMethod := r.Method == http.MethodPost ||
		((r.Method == http.MethodGet || r.Method == http.MethodDelete) && len(body) == 0)
	if !canonicalMethod {
		g.noteFull(callRef, who.Machine, serverName, "", VerdictDenied, "method not allowed", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusMethodNotAllowed))
		writePlain(w, http.StatusMethodNotAllowed, "The gateway takes POST, and GET or DELETE without a body.\n")
		return
	}

	filter := false
	var msg *RPCMessage
	if r.Method == http.MethodPost {
		var rpcErr error
		msg, rpcErr = ReadRPC(body)
		if rpcErr != nil {
			writePlain(w, http.StatusBadRequest, rpcErr.Error())
			return
		}
		body = msg.Canonical
		if !HeadersAgree(r.Header, msg) {
			g.noteFull(callRef, who.Machine, serverName, msg.Tool, VerdictDenied, "headers disagree with the body", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusBadRequest))
			writePlain(w, http.StatusBadRequest, "Mcp-Method or Mcp-Name doesn't match the message.\n")
			return
		}
		if s.Tools != nil && !ScopedMethodAllowed(msg.Method, msg.HasMethod) {
			g.noteFull(callRef, who.Machine, serverName, msg.Method, VerdictDenied, "method not allowed", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusOK))
			writeJSON(w, http.StatusOK, RPCError(msg.ID, ErrCodeMethodNotFound, "The Mixtape gateway offers only this server's allowed tools."))
			return
		}
		if msg.HasTool {
			if !s.AllowsTool(msg.Tool) {
				g.noteFull(callRef, who.Machine, serverName, msg.Tool, VerdictDenied, "tool not allowed", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusOK))
				writeJSON(w, http.StatusOK, RPCError(
					msg.ID,
					ErrCodeInvalidParams,
					fmt.Sprintf("The Mixtape gateway doesn't allow the tool %q on %s (ref: %s).", CleanText(msg.Tool, 128), serverName, callRef),
				))
				return
			}
			isDestructive := g.Catalog.ToolEffect(serverName, msg.Tool).IsDestructive()
			if s.RequiresApproval(msg.Tool, isDestructive) {
				var args any = map[string]any{}
				if params, okP := msg.Parsed["params"].(map[string]any); okP {
					if a, existsA := params["arguments"]; existsA && a != nil {
						args = a
					}
				}
				req := g.Approvals.Create(callRef, who.Machine, serverName, msg.Tool, args)
				g.noteFull(callRef, who.Machine, serverName, msg.Tool, VerdictApprovalPending, "waiting for owner approval", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusOK))
				origin := g.HubOrigin()
				approvalURL := fmt.Sprintf("%s/mcp/approve/%s", origin, req.ID)
				payload := map[string]any{
					"status":       "approval_required",
					"request_id":   req.ID,
					"call_ref":     callRef,
					"server":       serverName,
					"tool":         msg.Tool,
					"approval_url": approvalURL,
					"expires_at":   req.ExpiresAt,
					"instructions": "Ask the hub owner to open approval_url and approve or decline, then call `resume` on /gateway/all with request_id.",
				}
				pretty, mErr := json.MarshalIndent(payload, "", "  ")
				if mErr != nil {
					pretty = []byte("{}")
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result": map[string]any{
						"content":           []any{map[string]any{"type": "text", "text": string(pretty)}},
						"structuredContent": payload,
						"isError":           true,
					},
				})
				return
			}
		}
		filter = msg.HasMethod && msg.Method == "tools/list"
	}

	var statusCode int
	switch s.Kind {
	case ServerKindRemote:
		var posted *RPCMessage
		if r.Method == http.MethodPost {
			posted = msg
		}
		upHeaders := upstreamHeaders(r.Header, posted)
		statusCode = g.forwardToWriter(r.Context(), w, s, r.Method, upHeaders, body, filter)
	case ServerKindHub:
		statusCode = g.bridgeToWriter(r.Context(), w, s, r.Method, msg, filter)
	}

	if msg != nil && msg.HasTool {
		ms := durationMsPtr(time.Since(started))
		verdict := VerdictAllowed
		reason := ""
		if statusCode < 200 || statusCode >= 300 {
			verdict = VerdictError
			reason = fmt.Sprintf("HTTP %d", statusCode)
		}
		g.noteFull(callRef, who.Machine, serverName, msg.Tool, verdict, reason, ms, uint16Ptr(statusCode))
	}
}

func upstreamHeaders(headers http.Header, posted *RPCMessage) http.Header {
	up := make(http.Header)
	for k, vals := range headers {
		low := strings.ToLower(k)
		goes := false
		switch {
		case low == "mcp-method":
			goes = posted != nil
		case low == "mcp-name":
			goes = posted != nil && posted.HasTool
		case strings.HasPrefix(low, "mcp-param-"):
			goes = posted != nil
		default:
			_, goes = forwardUpAllowed[low]
		}
		if goes {
			for _, v := range vals {
				up.Add(k, v)
			}
		}
	}
	return up
}

func keyHeaderPair(form KeyHeader, key *crypto.SecretBytes) (string, string, bool) {
	if key == nil {
		return "", "", false
	}
	val := string(key.Bytes())
	if strings.ContainsAny(val, "\r\n") {
		return "", "", false
	}
	switch form.Kind {
	case KeyHeaderBearer:
		return "Authorization", "Bearer " + val, true
	case KeyHeaderNamed:
		if form.Name == "" || strings.ContainsAny(form.Name, "\r\n:") {
			return "", "", false
		}
		return form.Name, val, true
	}
	return "", "", false
}

func (g *Gateway) resolveRemoteSecret(ctx context.Context, s *Server) (headerName, headerVal string, sec *crypto.SecretBytes, errStatus int, errBody string) {
	if s.Remote == nil {
		return "", "", nil, http.StatusInternalServerError, "Missing remote server configuration.\n"
	}
	if s.Remote.OAuth != nil {
		tok, err := g.OAuth.ResolveAccessToken(ctx, g.httpClient, g.keystore, s.Remote.OAuth)
		if err != nil {
			g.Catalog.RecordHealth(s.Name, HealthOAuthNeeded, err.Error())
			return "", "", nil, http.StatusServiceUnavailable, err.Error() + "\n"
		}
		hn, hv, ok := keyHeaderPair(BearerHeader(), tok)
		if !ok {
			tok.Zero()
			return "", "", nil, http.StatusInternalServerError, "The stored OAuth token can't be sent as a header.\n"
		}
		return hn, hv, tok, 0, ""
	}
	if s.Remote.Key == "" {
		return "", "", nil, 0, ""
	}
	key, found, err := g.keystore.Get(s.Remote.Key)
	if err != nil {
		return "", "", nil, http.StatusInternalServerError, "The hub's key couldn't be read.\n"
	}
	if !found || key == nil {
		g.Catalog.RecordHealth(s.Name, HealthMissingKey, fmt.Sprintf("Secret `%s` isn't set yet.", s.Remote.Key))
		return "", "", nil, http.StatusServiceUnavailable, "The hub has no key for this server yet. Set it on the hub.\n"
	}
	hn, hv, ok := keyHeaderPair(s.Remote.Header, key)
	if !ok {
		key.Zero()
		return "", "", nil, http.StatusInternalServerError, "The stored key can't be sent as a header.\n"
	}
	return hn, hv, key, 0, ""
}

func (g *Gateway) loadHubSecretsMask(s *Server) *MaskSet {
	if s.Kind != ServerKindHub || s.Hub == nil {
		return NewMaskSet(nil)
	}
	var secrets []*crypto.SecretBytes
	for _, v := range s.Hub.Env {
		if v.Kind != EnvSecret || v.Value == "" {
			continue
		}
		if sec, found, err := g.keystore.Get(v.Value); err == nil && found && sec != nil {
			secrets = append(secrets, sec)
		}
	}
	mask := NewMaskSet(secrets)
	for _, sec := range secrets {
		sec.Zero()
	}
	return mask
}

type forwardResult struct {
	status  int
	headers http.Header
	body    []byte
	stream  io.ReadCloser
}

func (g *Gateway) forwardUpstream(
	ctx context.Context,
	s *Server,
	method string,
	upHeaders http.Header,
	body []byte,
	filter bool,
	bufferAll bool,
) forwardResult {
	if s.Remote == nil {
		return forwardResult{status: http.StatusInternalServerError, body: []byte("Missing remote server configuration.\n")}
	}
	hn, hv, sec, errStatus, errBody := g.resolveRemoteSecret(ctx, s)
	if errStatus != 0 {
		return forwardResult{status: errStatus, body: []byte(errBody)}
	}
	var secrets []*crypto.SecretBytes
	if sec != nil {
		upHeaders.Set(hn, hv)
		secrets = append(secrets, sec)
	}
	mask := NewMaskSet(secrets)
	defer func() {
		mask.Zero()
		for _, sc := range secrets {
			sc.Zero()
		}
	}()

	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.Remote.URL, bodyReader)
	if err != nil {
		g.Catalog.RecordHealth(s.Name, HealthUnreachable, "Could not reach server from the hub.")
		return forwardResult{status: http.StatusBadGateway, body: []byte("The server couldn't be reached from the hub.\n")}
	}
	req.Header = upHeaders

	// #nosec G704 -- g.httpClient uses OutwardDialContext (SSRF guard) and refuses all redirects.
	resp, err := g.httpClient.Do(req)
	if err != nil {
		g.Catalog.RecordHealth(s.Name, HealthUnreachable, "Could not reach server from the hub.")
		return forwardResult{status: http.StatusBadGateway, body: []byte("The server couldn't be reached from the hub.\n")}
	}
	handedOff := false
	defer func() {
		if !handedOff {
			ignoreErr(resp.Body.Close())
		}
	}()

	status := resp.StatusCode
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		g.Catalog.RecordHealth(s.Name, HealthAuthFailed, fmt.Sprintf("Server rejected credentials (HTTP %d).", status))
		return forwardResult{status: http.StatusBadGateway, body: []byte("The server refused the hub's key for it.\n")}
	}
	if status >= 300 && status < 400 {
		return forwardResult{status: http.StatusBadGateway, body: []byte("The server answered with a redirect, which the gateway doesn't follow.\n")}
	}
	if status < 200 || status >= 300 {
		return forwardResult{status: status, body: []byte("The server refused the request.\n")}
	}

	down := make(http.Header)
	for _, name := range forwardDownHeaders {
		if val := resp.Header.Get(name); val != "" {
			down.Set(name, val)
		}
	}
	mask.ScrubHeaders(down)
	sse := strings.HasPrefix(strings.ToLower(down.Get("Content-Type")), "text/event-stream")

	if filter {
		buf, rErr := readBoundedBody(resp.Body, MaxListBytes)
		if rErr != nil {
			return forwardResult{status: http.StatusBadGateway, body: []byte(rErr.Error())}
		}
		filtered := FilterBody(buf, sse, s.AllowsTool)
		scrubbed := mask.ScrubBytes(filtered)
		g.Catalog.RecordFromBody(s.Name, scrubbed, sse, s.AllowsTool)
		return forwardResult{status: status, headers: down, body: scrubbed}
	}

	if bufferAll {
		buf, rErr := readBoundedBody(resp.Body, MaxListBytes)
		if rErr != nil {
			return forwardResult{status: http.StatusBadGateway, body: []byte(rErr.Error())}
		}
		return forwardResult{status: status, headers: down, body: mask.ScrubBytes(buf)}
	}

	if !mask.IsEmpty() && !sse && (resp.ContentLength < 0 || resp.ContentLength <= MaxMaskBytes) {
		buf, rErr := readBoundedBody(resp.Body, MaxMaskBytes)
		if rErr != nil {
			return forwardResult{status: http.StatusBadGateway, body: []byte(rErr.Error())}
		}
		return forwardResult{status: status, headers: down, body: mask.ScrubBytes(buf)}
	}

	handedOff = true
	return forwardResult{status: status, headers: down, stream: resp.Body}
}

func (g *Gateway) forwardToWriter(
	ctx context.Context,
	w http.ResponseWriter,
	s *Server,
	method string,
	upHeaders http.Header,
	body []byte,
	filter bool,
) int {
	res := g.forwardUpstream(ctx, s, method, upHeaders, body, filter, false)
	if res.headers != nil {
		for k, vals := range res.headers {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	w.WriteHeader(res.status)
	if res.stream != nil {
		defer closeIgnoreErr(res.stream)
		_, cErr := io.Copy(w, res.stream)
		ignoreErr(cErr)
	} else {
		_, wErr := w.Write(res.body)
		ignoreErr(wErr)
	}
	return res.status
}

func readBoundedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	buf, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, errors.New("the server's answer broke off")
	}
	if int64(len(buf)) > maxBytes {
		return nil, errors.New("the server's response is too large")
	}
	return buf, nil
}

func (g *Gateway) bridgeRPC(
	ctx context.Context,
	s *Server,
	method string,
	msg *RPCMessage,
	filter bool,
) (status int, payload any, plainErr string) {
	if method != http.MethodPost {
		return http.StatusMethodNotAllowed, nil, "This server only takes POST requests.\n"
	}
	if msg == nil || !msg.IsRequest() {
		return http.StatusAccepted, nil, ""
	}
	if why, refused := g.supervisor.Isolation().Refusal(); refused {
		return http.StatusOK, RPCError(msg.ID, ErrCodeInternal, why), ""
	}
	handle, ok := g.supervisor.Handle(s.Name)
	if !ok {
		return http.StatusServiceUnavailable, nil, "That server isn't running on the hub.\n"
	}
	mask := g.loadHubSecretsMask(s)
	defer mask.Zero()

	var answer map[string]any
	switch msg.Method {
	case "initialize":
		if initRes, ready := handle.Init(ctx, 10*time.Second); ready {
			answer = map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": initRes}
		} else {
			answer = RPCError(msg.ID, ErrCodeInternal, "The server isn't running on the hub right now; try again shortly.")
		}
	case "server/discover":
		answer = RPCError(msg.ID, ErrCodeMethodNotFound, "Use initialize.")
	case "ping":
		answer = map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}}
	default:
		ans, got := handle.Request(ctx, msg.Parsed)
		if !got {
			answer = RPCError(msg.ID, ErrCodeInternal, "The server didn't answer in time.")
		} else {
			answer = ans
		}
		if filter {
			FilterTools(answer, s.AllowsTool)
			g.Catalog.RecordFromValue(s.Name, answer, s.AllowsTool)
		}
	}
	scrubbed := mask.ScrubJSON(answer)
	return http.StatusOK, scrubbed, ""
}

func (g *Gateway) bridgeToWriter(
	ctx context.Context,
	w http.ResponseWriter,
	s *Server,
	method string,
	msg *RPCMessage,
	filter bool,
) int {
	status, payload, plainErr := g.bridgeRPC(ctx, s, method, msg, filter)
	if plainErr != "" {
		writePlain(w, status, plainErr)
		return status
	}
	if status == http.StatusAccepted {
		w.WriteHeader(http.StatusAccepted)
		return status
	}
	writeJSON(w, status, payload)
	return status
}

// ProbeServer actively probes one signed server (`initialize` + `tools/list`,
// never invoking any tool), refreshes its cached tools + effect badges, and
// returns its updated ServerHealth.
func (g *Gateway) ProbeServer(ctx context.Context, serverName string) ServerHealth {
	servers := g.Servers()
	s, exists := servers[serverName]
	if !exists || s == nil {
		return ServerHealth{
			Status:    HealthUnreachable,
			CheckedAt: nowUnix(),
			Error:     "Not in the latest signed update.",
		}
	}

	switch s.Kind {
	case ServerKindHub:
		if why, refused := g.supervisor.Isolation().Refusal(); refused {
			g.Catalog.RecordHealth(serverName, HealthUnreachable, why)
		} else if handle, ok := g.supervisor.Handle(serverName); ok {
			if _, ready := handle.Init(ctx, 10*time.Second); !ready {
				g.Catalog.RecordHealth(serverName, HealthUnreachable, "Hub server didn't answer initialize.")
			} else {
				req := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}}
				if ans, got := handle.Request(ctx, req); got {
					mask := g.loadHubSecretsMask(s)
					if scrubbed, okMap := mask.ScrubJSON(ans).(map[string]any); okMap {
						ans = scrubbed
					}
					mask.Zero()
					if _, hasErr := ans["error"]; hasErr {
						g.Catalog.RecordHealth(serverName, HealthUnreachable, "tools/list returned an error.")
					} else {
						FilterTools(ans, s.AllowsTool)
						g.Catalog.RecordFromValue(serverName, ans, s.AllowsTool)
					}
				} else {
					g.Catalog.RecordHealth(serverName, HealthUnreachable, "tools/list timed out.")
				}
			}
		} else {
			g.Catalog.RecordHealth(serverName, HealthUnreachable, "Server isn't running on the hub.")
		}
	case ServerKindRemote:
		baseHeaders := make(http.Header)
		baseHeaders.Set("Content-Type", "application/json")
		baseHeaders.Set("Accept", "application/json, text/event-stream")
		initBody, mErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params": map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{},
				"clientInfo": map[string]any{
					"name":    "mixtape-hub",
					"version": GatewayVersion,
				},
			},
		})
		if mErr != nil {
			break
		}
		initRes := g.forwardUpstream(ctx, s, http.MethodPost, baseHeaders.Clone(), initBody, false, false)
		closeIgnoreErr(initRes.stream)
		if initRes.status < 200 || initRes.status >= 300 {
			snap, _ := g.Catalog.Snapshot(serverName)
			return snap.Health
		}
		listHeaders := baseHeaders.Clone()
		if sid := initRes.headers.Get("Mcp-Session-Id"); sid != "" {
			listHeaders.Set("Mcp-Session-Id", sid)
		}
		listBody, mErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/list",
			"params":  map[string]any{},
		})
		if mErr != nil {
			break
		}
		listRes := g.forwardUpstream(ctx, s, http.MethodPost, listHeaders, listBody, true, false)
		closeIgnoreErr(listRes.stream)
		if listRes.status >= 200 && listRes.status < 300 {
			snap, ok := g.Catalog.Snapshot(serverName)
			if !ok || snap.Health.Status != HealthHealthy {
				g.Catalog.RecordHealth(serverName, HealthHealthy, "")
			}
		}
	}

	snap, _ := g.Catalog.Snapshot(serverName)
	return snap.Health
}

// InvokeToolForMachine executes one tool on server for machine, enforcing
// machine scope, tool allowlists, approvals (unless bypassApproval is true),
// secret injection, response masking, and activity logging.
func (g *Gateway) InvokeToolForMachine(
	ctx context.Context,
	machine, serverName, tool string,
	arguments any,
	hubOrigin string,
	bypassApproval bool,
) (any, error) {
	return g.invokeTool(ctx, machine, serverName, tool, arguments, hubOrigin, bypassApproval, false)
}

// InvokeToolAsOwner executes one tool on server on behalf of the authenticated
// hub owner, bypassing per-machine allowlists and approval prompts while still
// enforcing tool allowlists, secret injection, response masking, and logging
// VerdictAllowed.
func (g *Gateway) InvokeToolAsOwner(
	ctx context.Context,
	serverName, toolName string,
	arguments any,
	hubOrigin string,
) (any, error) {
	return g.invokeTool(ctx, "hub-owner", serverName, toolName, arguments, hubOrigin, true, true)
}

func (g *Gateway) invokeTool(
	ctx context.Context,
	machine, serverName, tool string,
	arguments any,
	hubOrigin string,
	bypassApproval bool,
	isOwner bool,
) (any, error) {
	callRef := NewCallRef()
	started := time.Now()
	servers := g.Servers()
	s, exists := servers[serverName]
	if !exists || s == nil {
		g.noteFull(callRef, machine, serverName, tool, VerdictDenied, "no such server", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusNotFound))
		return nil, fmt.Errorf("no server named %q in the latest signed update (ref: %s)", serverName, callRef)
	}
	if !isOwner && !s.AllowsMachine(machine) {
		g.noteFull(callRef, machine, serverName, tool, VerdictDenied, "machine not allowed", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusForbidden))
		return nil, fmt.Errorf("this machine may not use %s (ref: %s)", serverName, callRef)
	}
	if !s.AllowsTool(tool) {
		g.noteFull(callRef, machine, serverName, tool, VerdictDenied, "tool not allowed", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusOK))
		return nil, fmt.Errorf("tool %q isn't allowed on %s (ref: %s)", tool, serverName, callRef)
	}
	isDestructive := g.Catalog.ToolEffect(serverName, tool).IsDestructive()
	if !bypassApproval && s.RequiresApproval(tool, isDestructive) {
		req := g.Approvals.Create(callRef, machine, serverName, tool, arguments)
		g.noteFull(callRef, machine, serverName, tool, VerdictApprovalPending, "waiting for owner approval", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusOK))
		origin := strings.TrimRight(hubOrigin, "/")
		if origin == "" {
			origin = g.HubOrigin()
		}
		return map[string]any{
			"status":       "approval_required",
			"request_id":   req.ID,
			"call_ref":     callRef,
			"server":       serverName,
			"tool":         tool,
			"approval_url": fmt.Sprintf("%s/mcp/approve/%s", origin, req.ID),
			"expires_at":   req.ExpiresAt,
			"instructions": "Ask the hub owner to open approval_url and approve or decline, then call `resume` with request_id.",
		}, nil
	}

	if arguments == nil {
		arguments = map[string]any{}
	}
	rpcReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": arguments},
	}
	rpcBytes, err := json.Marshal(rpcReq)
	if err != nil {
		return nil, fmt.Errorf("failed to encode tool call (ref: %s)", callRef)
	}

	var status int
	var respBytes []byte
	var sse bool

	switch s.Kind {
	case ServerKindHub:
		msg, rpcErr := ReadRPC(rpcBytes)
		if rpcErr != nil {
			return nil, rpcErr
		}
		bStatus, payload, plainErr := g.bridgeRPC(ctx, s, http.MethodPost, msg, false)
		status = bStatus
		if plainErr != "" {
			respBytes = []byte(plainErr)
		} else {
			encoded, mErr := json.Marshal(payload)
			if mErr != nil {
				return nil, fmt.Errorf("failed to encode hub response (ref: %s)", callRef)
			}
			respBytes = encoded
		}
	case ServerKindRemote:
		h := make(http.Header)
		h.Set("Content-Type", "application/json")
		h.Set("Accept", "application/json, text/event-stream")
		initBody, mErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      0,
			"method":  "initialize",
			"params": map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{},
				"clientInfo": map[string]any{
					"name":    "mixtape-gateway",
					"version": GatewayVersion,
				},
			},
		})
		if mErr != nil {
			return nil, fmt.Errorf("failed to encode initialize request (ref: %s)", callRef)
		}
		initRes := g.forwardUpstream(ctx, s, http.MethodPost, h.Clone(), initBody, false, false)
		closeIgnoreErr(initRes.stream)
		if initRes.headers != nil {
			if sid := initRes.headers.Get("Mcp-Session-Id"); sid != "" {
				h.Set("Mcp-Session-Id", sid)
			}
		}
		callRes := g.forwardUpstream(ctx, s, http.MethodPost, h, rpcBytes, false, true)
		status = callRes.status
		if callRes.headers != nil {
			sse = strings.HasPrefix(strings.ToLower(callRes.headers.Get("Content-Type")), "text/event-stream")
		}
		if callRes.stream != nil {
			closeIgnoreErr(callRes.stream)
		}
		respBytes = callRes.body
	}

	ms := durationMsPtr(time.Since(started))
	if status < 200 || status >= 300 {
		reason := strings.TrimSpace(string(respBytes))
		g.noteFull(callRef, machine, serverName, tool, VerdictError, fmt.Sprintf("HTTP %d", status), ms, uint16Ptr(status))
		if reason == "" {
			return nil, fmt.Errorf("server returned HTTP %d (ref: %s)", status, callRef)
		}
		return nil, fmt.Errorf("%s (ref: %s)", reason, callRef)
	}
	parsed, ok := ExtractJSONFromBody(respBytes, sse)
	if !ok {
		g.noteFull(callRef, machine, serverName, tool, VerdictError, "invalid JSON", ms, uint16Ptr(status))
		return nil, fmt.Errorf("server didn't return JSON (ref: %s)", callRef)
	}
	if rpcErrObj, hasErr := parsed["error"].(map[string]any); hasErr {
		errMsg, okMsg := rpcErrObj["message"].(string)
		if !okMsg || errMsg == "" {
			errMsg = "tool error"
		}
		g.noteFull(callRef, machine, serverName, tool, VerdictError, "rpc error", ms, uint16Ptr(status))
		return nil, fmt.Errorf("%s (ref: %s)", errMsg, callRef)
	}
	verdict := VerdictAllowed
	if bypassApproval && !isOwner {
		verdict = VerdictApproved
	}
	g.noteFull(callRef, machine, serverName, tool, verdict, "", ms, uint16Ptr(status))
	if resVal, hasRes := parsed["result"]; hasRes {
		return resVal, nil
	}
	return parsed, nil
}

// ResumeApproval executes a previously owner-approved `apr_...` tool call once
// for its originating machine.
func (g *Gateway) ResumeApproval(ctx context.Context, machine, requestID, hubOrigin string) (any, error) {
	req, err := g.Approvals.ConsumeForMachine(requestID, machine)
	if err != nil {
		return nil, err
	}
	return g.InvokeToolForMachine(ctx, machine, req.Server, req.Tool, req.Arguments, hubOrigin, true)
}
