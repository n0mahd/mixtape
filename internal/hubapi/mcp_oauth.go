package hubapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// OAuthScopeRead is the read-only Remote MCP OAuth 2.1 scope.
	OAuthScopeRead = "mixtape:read"
	// OAuthScopeWrite is the write Remote MCP OAuth 2.1 scope.
	OAuthScopeWrite = "mixtape:write"

	maxOAuthClients         = 64
	maxOAuthGrants          = 128
	maxOAuthRedirectURIs    = 8
	maxOAuthClientNameChars = 128
	maxOAuthRedirectBytes   = 2048
	maxOAuthStateBytes      = 512
	maxOAuthRegisterBody    = 16 * 1024
	maxOAuthTokenBody       = 16 * 1024
	maxOAuthPendingCodes    = 64
	maxOAuthRotatedHistory  = 64

	oauthCodeTTLSecs         uint64 = 60
	oauthAccessTokenTTLSecs  uint64 = 3600
	oauthRefreshTokenTTLSecs uint64 = 30 * 24 * 3600
	oauthLastUsedEverySecs   uint64 = 60

	limitOAuthRegister = 30
	limitOAuthToken    = 120

	oauthAccessPrefix  = "mxtp_at_"
	oauthRefreshPrefix = "mxtp_rt_"
	oauthClientPrefix  = "mxtp_cli_"
)

// OAuthScope represents the granted scope for a Remote MCP OAuth 2.1 connection.
type OAuthScope string

const (
	// OAuthScopeReadOnly permits only read-only Core MCP tools.
	OAuthScopeReadOnly OAuthScope = "read_only"
	// OAuthScopeReadWrite permits both read-only and mutating Core MCP tools.
	OAuthScopeReadWrite OAuthScope = "read_write"
)

// CanWrite reports whether this scope grants write tool access.
func (sc OAuthScope) CanWrite() bool {
	return sc == OAuthScopeReadWrite
}

// OAuthString returns the wire OAuth scope string.
func (sc OAuthScope) OAuthString() string {
	if sc == OAuthScopeReadOnly {
		return OAuthScopeRead
	}
	return OAuthScopeRead + " " + OAuthScopeWrite
}

// UILabel returns a plain-English label for Settings → Connected apps.
func (sc OAuthScope) UILabel() string {
	if sc == OAuthScopeReadOnly {
		return "Read only"
	}
	return "Read & write"
}

type oauthClientRecord struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
	Created      uint64   `json:"created"`
	LastUsed     *uint64  `json:"last_used,omitempty"`
}

type oauthGrantRecord struct {
	ID                    string     `json:"id"`
	ClientID              string     `json:"client_id"`
	ClientName            string     `json:"client_name"`
	Scope                 OAuthScope `json:"scope"`
	Created               uint64     `json:"created"`
	LastUsed              *uint64    `json:"last_used,omitempty"`
	AccessTokenHash       string     `json:"access_token_hash"`
	AccessExpiresAt       uint64     `json:"access_expires_at"`
	RefreshTokenHash      string     `json:"refresh_token_hash"`
	RefreshExpiresAt      uint64     `json:"refresh_expires_at"`
	PreviousRefreshHashes []string   `json:"previous_refresh_hashes,omitempty"`
}

type oauthAuthCodeEntry struct {
	ClientID      string
	ClientName    string
	RedirectURI   string
	CodeChallenge string
	Scope         OAuthScope
	Resource      string
	ExpiresAt     uint64
}

// ConnectedAppRow holds display metadata for Settings → Connected apps.
type ConnectedAppRow struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ScopeLabel string `json:"scope_label"`
	Created    string `json:"created"`
	LastUsed   string `json:"last_used"`
}

// AuthedOAuthGrant holds the authenticated client and scope for a `/mcp` call.
type AuthedOAuthGrant struct {
	ClientName string
	Scope      OAuthScope
}

// OAuthStore persists registered public OAuth 2.1 clients and SHA-256-hashed
// access/refresh token grants under `<stateDir>/oauth-{clients,tokens}.json` (0600).
type OAuthStore struct {
	clientsFile *webauth.JSONFile
	tokensFile  *webauth.JSONFile
	mu          sync.Mutex
	clients     []oauthClientRecord
	grants      []oauthGrantRecord
	codes       map[string]oauthAuthCodeEntry
}

// OpenOAuthStore opens `<stateDir>/oauth-clients.json` and `oauth-tokens.json`.
func OpenOAuthStore(stateDir string) *OAuthStore {
	cf := webauth.NewJSONFile(filepath.Join(stateDir, "oauth-clients.json"))
	tf := webauth.NewJSONFile(filepath.Join(stateDir, "oauth-tokens.json"))
	var clients []oauthClientRecord
	var grants []oauthGrantRecord
	cf.LoadOptional(&clients)
	tf.LoadOptional(&grants)
	return &OAuthStore{
		clientsFile: cf,
		tokensFile:  tf,
		clients:     clients,
		grants:      grants,
		codes:       map[string]oauthAuthCodeEntry{},
	}
}

func (os *OAuthStore) registerClient(name string, redirectURIs []string) (oauthClientRecord, error) {
	hexPart, err := randomHex(12)
	if err != nil {
		return oauthClientRecord{}, err
	}
	now := nowUnix()
	rec := oauthClientRecord{
		ClientID:     oauthClientPrefix + hexPart,
		ClientName:   name,
		RedirectURIs: redirectURIs,
		Created:      now,
	}
	os.mu.Lock()
	defer os.mu.Unlock()
	activeClients := map[string]struct{}{}
	for _, g := range os.grants {
		if g.RefreshExpiresAt > now {
			activeClients[g.ClientID] = struct{}{}
		}
	}
	next := append([]oauthClientRecord(nil), os.clients...)
	for len(next) >= maxOAuthClients {
		evictIdx := -1
		var oldest uint64
		for i, c := range next {
			if _, active := activeClients[c.ClientID]; active {
				continue
			}
			ts := c.Created
			if c.LastUsed != nil {
				ts = *c.LastUsed
			}
			if evictIdx < 0 || ts < oldest {
				evictIdx = i
				oldest = ts
			}
		}
		if evictIdx < 0 {
			return oauthClientRecord{}, errors.New("capacity_full")
		}
		next = append(next[:evictIdx], next[evictIdx+1:]...)
	}
	next = append(next, rec)
	if err := os.clientsFile.Save(next); err != nil {
		return oauthClientRecord{}, err
	}
	os.clients = next
	return rec, nil
}

func (os *OAuthStore) findClient(clientID string) (oauthClientRecord, bool) {
	os.mu.Lock()
	defer os.mu.Unlock()
	for _, c := range os.clients {
		if c.ClientID == clientID {
			return c, true
		}
	}
	return oauthClientRecord{}, false
}

func (os *OAuthStore) mintCode(entry oauthAuthCodeEntry) (string, error) {
	code, err := randomHex(32)
	if err != nil {
		return "", err
	}
	key := sha256HexString(code)
	now := nowUnix()
	os.mu.Lock()
	defer os.mu.Unlock()
	for k, v := range os.codes {
		if v.ExpiresAt <= now {
			delete(os.codes, k)
		}
	}
	for len(os.codes) >= maxOAuthPendingCodes {
		var oldestKey string
		var oldestExp uint64
		first := true
		for k, v := range os.codes {
			if first || v.ExpiresAt < oldestExp {
				oldestKey = k
				oldestExp = v.ExpiresAt
				first = false
			}
		}
		if first {
			break
		}
		delete(os.codes, oldestKey)
	}
	os.codes[key] = entry
	return code, nil
}

// burnCode atomically removes and returns an authorization code on first lookup.
func (os *OAuthStore) burnCode(code string) (oauthAuthCodeEntry, bool) {
	if !plausibleClientToken(code) {
		return oauthAuthCodeEntry{}, false
	}
	key := sha256HexString(code)
	os.mu.Lock()
	defer os.mu.Unlock()
	entry, ok := os.codes[key]
	if ok {
		delete(os.codes, key)
	}
	return entry, ok
}

func (os *OAuthStore) issueGrant(clientID, clientName string, scope OAuthScope) (string, string, error) {
	aHex, err := randomHex(32)
	if err != nil {
		return "", "", err
	}
	rHex, err := randomHex(32)
	if err != nil {
		return "", "", err
	}
	idHex, err := randomHex(8)
	if err != nil {
		return "", "", err
	}
	now := nowUnix()
	accessRaw := oauthAccessPrefix + aHex
	refreshRaw := oauthRefreshPrefix + rHex
	rec := oauthGrantRecord{
		ID:               idHex,
		ClientID:         clientID,
		ClientName:       clientName,
		Scope:            scope,
		Created:          now,
		AccessTokenHash:  sha256HexString(accessRaw),
		AccessExpiresAt:  now + oauthAccessTokenTTLSecs,
		RefreshTokenHash: sha256HexString(refreshRaw),
		RefreshExpiresAt: now + oauthRefreshTokenTTLSecs,
	}

	os.mu.Lock()
	defer os.mu.Unlock()
	next := make([]oauthGrantRecord, 0, len(os.grants)+1)
	for _, g := range os.grants {
		if g.RefreshExpiresAt > now {
			next = append(next, g)
		}
	}
	for len(next) >= maxOAuthGrants {
		evictIdx := 0
		oldest := next[0].Created
		if next[0].LastUsed != nil {
			oldest = *next[0].LastUsed
		}
		for i := 1; i < len(next); i++ {
			ts := next[i].Created
			if next[i].LastUsed != nil {
				ts = *next[i].LastUsed
			}
			if ts < oldest {
				oldest = ts
				evictIdx = i
			}
		}
		next = append(next[:evictIdx], next[evictIdx+1:]...)
	}
	next = append(next, rec)
	if err := os.tokensFile.Save(next); err != nil {
		return "", "", err
	}
	os.grants = next
	for i := range os.clients {
		if os.clients[i].ClientID == clientID {
			t := now
			os.clients[i].LastUsed = &t
			ignoreErr(os.clientsFile.Save(os.clients))
			break
		}
	}
	return accessRaw, refreshRaw, nil
}

func isPrefixedHex64(tok, prefix string) bool {
	rest, ok := strings.CutPrefix(tok, prefix)
	return ok && plausibleClientToken(rest)
}

func (os *OAuthStore) rotateRefreshToken(refreshToken, clientID string) (string, string, OAuthScope, string) {
	if !isPrefixedHex64(refreshToken, oauthRefreshPrefix) {
		return "", "", "", "invalid_grant"
	}
	presentedHash := sha256HexString(refreshToken)
	now := nowUnix()

	os.mu.Lock()
	defer os.mu.Unlock()

	// 1. Replay detection across every grant's rotated refresh-token history.
	replayedIdx := -1
	for i, g := range os.grants {
		for _, prev := range g.PreviousRefreshHashes {
			if webauth.SameSecret(prev, presentedHash) {
				replayedIdx = i
			}
		}
	}
	if replayedIdx >= 0 {
		next := append([]oauthGrantRecord(nil), os.grants[:replayedIdx]...)
		next = append(next, os.grants[replayedIdx+1:]...)
		ignoreErr(os.tokensFile.Save(next))
		os.grants = next
		return "", "", "", "invalid_grant"
	}

	// 2. Constant-time scan for active refresh token hash.
	foundIdx := -1
	for i, g := range os.grants {
		if webauth.SameSecret(g.RefreshTokenHash, presentedHash) {
			foundIdx = i
		}
	}
	if foundIdx < 0 || os.grants[foundIdx].ClientID != clientID || now >= os.grants[foundIdx].RefreshExpiresAt {
		return "", "", "", "invalid_grant"
	}
	aHex, err := randomHex(32)
	if err != nil {
		return "", "", "", "server_error"
	}
	rHex, err := randomHex(32)
	if err != nil {
		return "", "", "", "server_error"
	}
	newAccess := oauthAccessPrefix + aHex
	newRefresh := oauthRefreshPrefix + rHex

	next := append([]oauthGrantRecord(nil), os.grants...)
	g := &next[foundIdx]
	g.PreviousRefreshHashes = append(g.PreviousRefreshHashes, g.RefreshTokenHash)
	if len(g.PreviousRefreshHashes) > maxOAuthRotatedHistory {
		g.PreviousRefreshHashes = g.PreviousRefreshHashes[len(g.PreviousRefreshHashes)-maxOAuthRotatedHistory:]
	}
	g.RefreshTokenHash = sha256HexString(newRefresh)
	g.AccessTokenHash = sha256HexString(newAccess)
	g.AccessExpiresAt = now + oauthAccessTokenTTLSecs
	g.RefreshExpiresAt = now + oauthRefreshTokenTTLSecs
	t := now
	g.LastUsed = &t
	if err := os.tokensFile.Save(next); err != nil {
		return "", "", "", "server_error"
	}
	os.grants = next
	return newAccess, newRefresh, g.Scope, ""
}

// AuthenticateAccessToken validates a Remote MCP OAuth 2.1 Bearer access token in constant time.
func (os *OAuthStore) AuthenticateAccessToken(token string) (AuthedOAuthGrant, bool) {
	if !isPrefixedHex64(token, oauthAccessPrefix) {
		return AuthedOAuthGrant{}, false
	}
	hash := sha256HexString(token)
	now := nowUnix()

	os.mu.Lock()
	defer os.mu.Unlock()
	matchedIdx := -1
	for i, g := range os.grants {
		if webauth.SameSecret(g.AccessTokenHash, hash) {
			matchedIdx = i
		}
	}
	if matchedIdx < 0 || now >= os.grants[matchedIdx].AccessExpiresAt {
		return AuthedOAuthGrant{}, false
	}
	g := &os.grants[matchedIdx]
	out := AuthedOAuthGrant{ClientName: g.ClientName, Scope: g.Scope}
	if g.LastUsed == nil || (now >= *g.LastUsed && now-*g.LastUsed >= oauthLastUsedEverySecs) {
		t := now
		g.LastUsed = &t
		ignoreErr(os.tokensFile.Save(os.grants))
	}
	return out, true
}

// RevokeGrant removes a connected app grant immediately invalidating access and refresh tokens.
func (os *OAuthStore) RevokeGrant(id string) (bool, error) {
	os.mu.Lock()
	defer os.mu.Unlock()
	next := make([]oauthGrantRecord, 0, len(os.grants))
	for _, g := range os.grants {
		if g.ID != id {
			next = append(next, g)
		}
	}
	if len(next) == len(os.grants) {
		return false, nil
	}
	if err := os.tokensFile.Save(next); err != nil {
		return false, err
	}
	os.grants = next
	return true, nil
}

// ListConnectedApps lists active connected apps newest first.
func (os *OAuthStore) ListConnectedApps() []ConnectedAppRow {
	now := nowUnix()
	os.mu.Lock()
	var active []oauthGrantRecord
	for _, g := range os.grants {
		if g.RefreshExpiresAt > now {
			active = append(active, g)
		}
	}
	os.mu.Unlock()
	sort.Slice(active, func(i, j int) bool { return active[i].Created > active[j].Created })
	rows := make([]ConnectedAppRow, 0, len(active))
	for _, g := range active {
		lu := "never"
		if g.LastUsed != nil {
			lu = formatDay(*g.LastUsed)
		}
		rows = append(rows, ConnectedAppRow{
			ID:         g.ID,
			Name:       g.ClientName,
			ScopeLabel: g.Scope.UILabel(),
			Created:    formatDay(g.Created),
			LastUsed:   lu,
		})
	}
	return rows
}

// ---------------------------------------------------------------- OAuth 2.1 Validation Helpers

// ValidateOAuthRedirectURI enforces strict OAuth 2.1 redirect URI rules:
// https:// or exact loopback http:// (localhost, 127.0.0.1, [::1]), no fragment, no userinfo.
func ValidateOAuthRedirectURI(raw string) (string, error) {
	if raw == "" || len(raw) > maxOAuthRedirectBytes {
		return "", errors.New("redirect_uri is empty or too long")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f {
			return "", errors.New("redirect_uri must not contain whitespace or control characters")
		}
	}
	if strings.ContainsRune(raw, '#') {
		return "", errors.New("redirect_uri must not contain a fragment (#)")
	}
	lower := strings.ToLower(raw)
	var afterScheme string
	switch {
	case strings.HasPrefix(lower, "https://"):
		afterScheme = raw[8:]
	case strings.HasPrefix(lower, "http://"):
		afterScheme = raw[7:]
	default:
		return "", errors.New("redirect_uri must start with https:// (or http:// for loopback only)")
	}
	authority := afterScheme
	if idx := strings.IndexAny(authority, "/?#"); idx >= 0 {
		authority = authority[:idx]
	}
	if authority == "" || strings.ContainsRune(authority, '@') || strings.ContainsRune(authority, '\\') {
		return "", errors.New("redirect_uri authority is invalid")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil {
		return "", errors.New("redirect_uri must be a valid absolute URL without fragment or userinfo")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		host := u.Hostname()
		if host == "" {
			return "", errors.New("https redirect_uri must include a host")
		}
		if net.ParseIP(host) == nil {
			for i := 0; i < len(host); i++ {
				c := host[i]
				valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-'
				if !valid {
					return "", errors.New("https redirect_uri must use an ASCII domain or IP host")
				}
			}
		}
		return raw, nil
	case "http":
		rawHost := authority
		if strings.HasPrefix(authority, "[") {
			if end := strings.IndexByte(authority, ']'); end >= 0 {
				rawHost = authority[:end+1]
			}
		} else if colon := strings.IndexByte(authority, ':'); colon >= 0 {
			rawHost = authority[:colon]
		}
		if !strings.EqualFold(rawHost, "localhost") && rawHost != "127.0.0.1" && rawHost != "[::1]" {
			return "", errors.New("plain http redirect_uri is only allowed for exact loopback (localhost, 127.0.0.1, [::1])")
		}
		return raw, nil
	default:
		return "", errors.New("redirect_uri must use https (or http for loopback only)")
	}
}

func validPKCEChallenge(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !valid {
			return false
		}
	}
	return true
}

func validPKCEVerifier(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~'
		if !valid {
			return false
		}
	}
	return true
}

// VerifyPKCES256 verifies that BASE64URL-NO-PAD(SHA-256(verifier)) equals challenge in constant time.
func VerifyPKCES256(verifier, challenge string) bool {
	if !validPKCEVerifier(verifier) || !validPKCEChallenge(challenge) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return webauth.SameSecret(computed, challenge)
}

func parseOAuthScope(raw string) (OAuthScope, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return OAuthScopeReadWrite, nil
	}
	read, write := false, false
	for _, tok := range strings.Fields(trimmed) {
		switch tok {
		case OAuthScopeRead:
			read = true
		case OAuthScopeWrite:
			write = true
		default:
			return "", errors.New("unknown OAuth scope requested")
		}
	}
	if write {
		return OAuthScopeReadWrite, nil
	}
	if read {
		return OAuthScopeReadOnly, nil
	}
	return OAuthScopeReadWrite, nil
}

func expectedMCPResource(origin string) string {
	return strings.TrimRight(origin, "/") + "/mcp"
}

func oauthResourceMatches(origin, resource string) bool {
	trimmed := strings.TrimSpace(resource)
	if trimmed == "" {
		return true
	}
	return strings.TrimRight(trimmed, "/") == expectedMCPResource(origin)
}

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSONNoCompress(w, status, map[string]any{
		"error":             code,
		"error_description": desc,
	})
}

func sanitizeOAuthClientName(raw string) string {
	clean := cleanControl(raw, maxOAuthClientNameChars)
	if clean == "" {
		return "MCP App"
	}
	return clean
}

// IsRemoteMCPRequest reports whether a request to `/mcp` targets the Remote MCP
// OAuth endpoint rather than the Hub's browser MCP Servers HTML page.
func IsRemoteMCPRequest(method string, h http.Header) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return true
	}
	if h.Get("Authorization") != "" || h.Get("Mcp-Session-Id") != "" {
		return true
	}
	accept := strings.ToLower(h.Get("Accept"))
	return !strings.Contains(accept, "text/html") &&
		(strings.Contains(accept, "text/event-stream") || strings.Contains(accept, "application/json"))
}

// IsPublicOAuthEndpoint reports whether the request targets a public OAuth 2.1
// discovery, registration, token, or self-authenticated `/mcp` endpoint.
// `/oauth/authorize` is NEVER exempt here.
func IsPublicOAuthEndpoint(method, path string, h http.Header) bool {
	if strings.Contains(path, "..") {
		return false
	}
	if method == http.MethodGet || method == http.MethodHead {
		switch path {
		case "/.well-known/oauth-protected-resource",
			"/.well-known/oauth-protected-resource/mcp",
			"/.well-known/oauth-authorization-server":
			return true
		}
	}
	if method == http.MethodPost && (path == "/oauth/register" || path == "/oauth/token") {
		return true
	}
	if path == "/mcp" && IsRemoteMCPRequest(method, h) {
		return true
	}
	return false
}

// ---------------------------------------------------------------- OAuth 2.1 HTTP Handlers

// HandleOAuthProtectedResource serves RFC 9728 `/.well-known/oauth-protected-resource`.
func (s *State) HandleOAuthProtectedResource(w http.ResponseWriter, _ *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	origin := strings.TrimRight(s.Writer.CurrentOrigin(), "/")
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"resource":                 origin + "/mcp",
		"authorization_servers":    []string{origin},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{OAuthScopeRead, OAuthScopeWrite},
	})
}

// HandleOAuthAuthServerMetadata serves RFC 8414 `/.well-known/oauth-authorization-server`.
func (s *State) HandleOAuthAuthServerMetadata(w http.ResponseWriter, _ *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	origin := strings.TrimRight(s.Writer.CurrentOrigin(), "/")
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"issuer":                                origin,
		"authorization_endpoint":                origin + "/oauth/authorize",
		"token_endpoint":                        origin + "/oauth/token",
		"registration_endpoint":                 origin + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{OAuthScopeRead, OAuthScopeWrite},
	})
}

type oauthRegisterReq struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod *string  `json:"token_endpoint_auth_method,omitempty"`
}

// HandleOAuthRegister serves RFC 7591 `POST /oauth/register`.
func (s *State) HandleOAuthRegister(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	if !s.Writer.Auth.Limits.Allow("oauth_register", limitOAuthRegister, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many registration requests. Wait a minute and try again.\n")
		return
	}
	var req oauthRegisterReq
	if err := decodeBoundedJSON(r, maxOAuthRegisterBody, &req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Request body must be valid JSON.")
		return
	}
	if req.TokenEndpointAuthMethod != nil && *req.TokenEndpointAuthMethod != "none" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", `Only public clients (token_endpoint_auth_method = "none") are supported.`)
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxOAuthRedirectURIs {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Provide between 1 and 8 valid redirect_uris.")
		return
	}
	validated := make([]string, 0, len(req.RedirectURIs))
	for _, uri := range req.RedirectURIs {
		clean, err := ValidateOAuthRedirectURI(uri)
		if err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
		validated = appendUniqueString(validated, clean)
	}
	name := sanitizeOAuthClientName(req.ClientName)
	rec, err := s.Writer.OAuth.registerClient(name, validated)
	if err != nil {
		if err.Error() == "capacity_full" {
			writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Maximum number of active connected apps reached. Revoke an unused app in Settings first.")
			return
		}
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not save client registration.")
		return
	}
	writeJSONNoCompress(w, http.StatusCreated, map[string]any{
		"client_id":                  rec.ClientID,
		"client_name":                rec.ClientName,
		"redirect_uris":              rec.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"client_id_issued_at":        rec.Created,
	})
}

func (s *State) validateAuthorizeParams(clientID, redirectURI, responseType, challenge, method, scopeStr, resource, state string) (oauthClientRecord, OAuthScope, error) {
	client, ok := s.Writer.OAuth.findClient(strings.TrimSpace(clientID))
	if !ok {
		return oauthClientRecord{}, "", errors.New("this app is not registered with your Mixtape hub")
	}
	uriMatched := false
	for _, u := range client.RedirectURIs {
		if u == redirectURI {
			uriMatched = true
			break
		}
	}
	if !uriMatched {
		return oauthClientRecord{}, "", errors.New("redirect address doesn't match the registered app")
	}
	if responseType != "code" {
		return oauthClientRecord{}, "", errors.New(`unsupported OAuth response_type (only "code" is supported)`)
	}
	if method != "S256" {
		return oauthClientRecord{}, "", errors.New("PKCE with S256 (code_challenge_method=S256) is required")
	}
	if !validPKCEChallenge(challenge) {
		return oauthClientRecord{}, "", errors.New("invalid PKCE code_challenge")
	}
	if !oauthResourceMatches(s.Writer.CurrentOrigin(), resource) {
		return oauthClientRecord{}, "", errors.New("requested resource does not match this hub's Remote MCP endpoint")
	}
	scope, err := parseOAuthScope(scopeStr)
	if err != nil {
		return oauthClientRecord{}, "", err
	}
	if len(state) > maxOAuthStateBytes {
		return oauthClientRecord{}, "", errors.New("invalid OAuth state parameter")
	}
	for i := 0; i < len(state); i++ {
		if state[i] < 0x20 || state[i] == 0x7f {
			return oauthClientRecord{}, "", errors.New("invalid OAuth state parameter")
		}
	}
	return client, scope, nil
}

// HandleOAuthAuthorizeGet serves `GET /oauth/authorize` (requires live passkey session).
func (s *State) HandleOAuthAuthorizeGet(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	sess, signedIn := s.Writer.Auth.Session(r.Header)
	if !signedIn {
		http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref returns a validated relative /signin?next= path
		return
	}
	q := r.URL.Query()
	client, scope, err := s.validateAuthorizeParams(
		q.Get("client_id"),
		q.Get("redirect_uri"),
		q.Get("response_type"),
		q.Get("code_challenge"),
		q.Get("code_challenge_method"),
		q.Get("scope"),
		q.Get("resource"),
		q.Get("state"),
	)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"client_id":             client.ClientID,
		"client_name":           client.ClientName,
		"redirect_uri":          q.Get("redirect_uri"),
		"scope":                 scope.OAuthString(),
		"code_challenge":        q.Get("code_challenge"),
		"code_challenge_method": "S256",
		"state":                 q.Get("state"),
		"csrf":                  webauth.MaskCSRF(sess.CSRF.Expose()),
	})
}

// HandleOAuthAuthorizePost serves `POST /oauth/authorize` (requires live passkey
// session + same-origin + CSRF token). Mints a 60s single-use code bound to PKCE S256.
func (s *State) HandleOAuthAuthorizePost(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	rawBody, err := readBoundedBody(r, maxOAuthTokenBody)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid request body.")
		return
	}
	vals, err := url.ParseQuery(string(rawBody))
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid form body.")
		return
	}
	csrf := vals.Get("csrf")
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}
	if !s.Writer.Authorised(r.Header, csrf) {
		writeOAuthError(w, http.StatusForbidden, "access_denied", "Your session ended. Sign in again; nothing changed.")
		return
	}
	redirectURI := vals.Get("redirect_uri")
	state := vals.Get("state")
	client, requestedScope, verr := s.validateAuthorizeParams(
		vals.Get("client_id"),
		redirectURI,
		"code",
		vals.Get("code_challenge"),
		vals.Get("code_challenge_method"),
		vals.Get("requested_scope"),
		vals.Get("resource"),
		state,
	)
	if verr != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", verr.Error())
		return
	}
	if vals.Get("decision") != "allow" {
		params := map[string]string{"error": "access_denied"}
		if state != "" {
			params["state"] = state
		}
		target, aerr := appendRedirectQuery(redirectURI, params)
		if aerr != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid redirect_uri.")
			return
		}
		webauth.MarkNoCompress(w)
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	var chosenScope OAuthScope
	switch strings.TrimSpace(vals.Get("scope")) {
	case "read", OAuthScopeRead:
		chosenScope = OAuthScopeReadOnly
	case "read_write", "":
		if requestedScope.CanWrite() {
			chosenScope = OAuthScopeReadWrite
		} else {
			chosenScope = OAuthScopeReadOnly
		}
	default:
		parsed, perr := parseOAuthScope(vals.Get("scope"))
		if perr != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid permission selection.")
			return
		}
		if parsed == OAuthScopeReadWrite && requestedScope.CanWrite() {
			chosenScope = OAuthScopeReadWrite
		} else {
			chosenScope = OAuthScopeReadOnly
		}
	}
	code, err := s.Writer.OAuth.mintCode(oauthAuthCodeEntry{
		ClientID:      client.ClientID,
		ClientName:    client.ClientName,
		RedirectURI:   redirectURI,
		CodeChallenge: vals.Get("code_challenge"),
		Scope:         chosenScope,
		Resource:      strings.TrimSpace(vals.Get("resource")),
		ExpiresAt:     nowUnix() + oauthCodeTTLSecs,
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not mint authorization code.")
		return
	}
	params := map[string]string{"code": code}
	if state != "" {
		params["state"] = state
	}
	target, err := appendRedirectQuery(redirectURI, params)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid redirect_uri.")
		return
	}
	webauth.MarkNoCompress(w)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func appendRedirectQuery(base string, params map[string]string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// HandleOAuthToken serves `POST /oauth/token` supporting `authorization_code`
// (mandatory PKCE S256) and `refresh_token` (rotation + replay revocation).
func (s *State) HandleOAuthToken(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	if !s.Writer.Auth.Limits.Allow("oauth_token", limitOAuthToken, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many token requests. Wait a minute and try again.\n")
		return
	}
	body, err := readBoundedBody(r, maxOAuthTokenBody)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Token request body is invalid or too large.")
		return
	}
	params := map[string]string{}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		if uerr := json.Unmarshal(body, &params); uerr != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Could not parse JSON token request.")
			return
		}
	} else {
		vals, perr := url.ParseQuery(string(body))
		if perr != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Could not parse form body.")
			return
		}
		for k, v := range vals {
			if len(v) > 0 {
				params[k] = v[0]
			}
		}
	}

	if !oauthResourceMatches(s.Writer.CurrentOrigin(), params["resource"]) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "Requested resource does not match this hub's Remote MCP endpoint.")
		return
	}

	grantType := params["grant_type"]
	switch grantType {
	case "authorization_code":
		code := params["code"]
		clientID := params["client_id"]
		redirectURI := params["redirect_uri"]
		codeVerifier := params["code_verifier"]

		// Burn code atomically on first lookup, even if PKCE fails.
		entry, ok := s.Writer.OAuth.burnCode(code)
		if !ok || nowUnix() >= entry.ExpiresAt {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Authorization code is invalid or expired.")
			return
		}
		if entry.ClientID != clientID || entry.RedirectURI != redirectURI {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Client or redirect_uri does not match authorization code.")
			return
		}
		if !VerifyPKCES256(codeVerifier, entry.CodeChallenge) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "PKCE code_verifier verification failed.")
			return
		}
		access, refresh, ierr := s.Writer.OAuth.issueGrant(entry.ClientID, entry.ClientName, entry.Scope)
		if ierr != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not issue OAuth tokens.")
			return
		}
		s.UIEvents.Bump()
		writeJSONNoCompress(w, http.StatusOK, map[string]any{
			"access_token":  access,
			"token_type":    "Bearer",
			"expires_in":    oauthAccessTokenTTLSecs,
			"refresh_token": refresh,
			"scope":         entry.Scope.OAuthString(),
		})

	case "refresh_token":
		refreshToken := params["refresh_token"]
		clientID := params["client_id"]
		newAccess, newRefresh, scope, errCode := s.Writer.OAuth.rotateRefreshToken(refreshToken, clientID)
		if errCode != "" {
			status := http.StatusBadRequest
			if errCode == "server_error" {
				status = http.StatusInternalServerError
			}
			writeOAuthError(w, status, errCode, "Refresh token is invalid, expired, or revoked.")
			return
		}
		writeJSONNoCompress(w, http.StatusOK, map[string]any{
			"access_token":  newAccess,
			"token_type":    "Bearer",
			"expires_in":    oauthAccessTokenTTLSecs,
			"refresh_token": newRefresh,
			"scope":         scope.OAuthString(),
		})

	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "Only authorization_code and refresh_token are supported.")
	}
}

// HandleOAuthRevokeApp serves `POST /settings/connected-apps/{id}/revoke`.
func (s *State) HandleOAuthRevokeApp(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	if !s.Writer.Authorised(r.Header, csrfHeader(r.Header)) {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	removed, err := s.Writer.OAuth.RevokeGrant(r.PathValue("id"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if removed {
		s.UIEvents.Bump()
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": removed})
}

// HandleRemoteMCP serves `/mcp` authenticated via OAuth 2.1 Bearer access tokens
// (or returns RFC 9728 `401 WWW-Authenticate` when missing/invalid).
func (s *State) HandleRemoteMCP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	webauth.MarkNoCompress(w)
	if s.Writer == nil || s.Gateway == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	origin := strings.TrimRight(s.Writer.CurrentOrigin(), "/")
	wwwAuth := fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, origin)

	tok, ok := bearerFromHeader(r.Header)
	if !ok {
		w.Header().Set("WWW-Authenticate", wwwAuth)
		writePlain(w, http.StatusUnauthorized, "Send an OAuth 2.1 Bearer access token.\n")
		return
	}
	grant, authed := s.Writer.OAuth.AuthenticateAccessToken(tok)
	if !authed {
		noteMCPAuditTimed(s.Gateway, "oauth:unknown", "", "unknown or expired oauth token", time.Since(started), http.StatusUnauthorized)
		w.Header().Set("WWW-Authenticate", wwwAuth)
		writePlain(w, http.StatusUnauthorized, "That OAuth access token is unknown, expired, or revoked.\n")
		return
	}
	body, err := readBoundedBody(r, BuiltinMCPBodyLimit)
	if err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "That request is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Could not read request body.\n")
		return
	}
	machineLabel := "oauth:" + cleanControl(grant.ClientName, 48)
	s.HandleCoreMCPAuthenticated(w, r, machineLabel, grant.Scope.CanWrite(), body)
}
