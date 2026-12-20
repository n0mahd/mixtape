//go:build unix

package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
)

const (
	// OAuthStateTTLSecs is the 15-minute TTL for in-flight PKCE OAuth2 state.
	OAuthStateTTLSecs uint64 = 15 * 60
	// ConnectLinkTTLSecs is the 30-minute TTL for one-time browser connection links.
	ConnectLinkTTLSecs uint64 = 30 * 60
	// maxOAuthResponseBytes bounds OAuth discovery, registration, and token HTTP responses.
	maxOAuthResponseBytes = 512 * 1024
	// maxPendingOAuth caps in-memory PKCE authorization flows so callers cannot exhaust RAM.
	maxPendingOAuth = 256
	// maxConnectLinks caps in-memory one-time browser connection links.
	maxConnectLinks = 256
)

// OAuthTokenBundle is the sealed JSON persisted in the hub's keystore under spec.TokenKey.
type OAuthTokenBundle struct {
	AccessToken  string  `json:"access_token"`
	RefreshToken *string `json:"refresh_token,omitempty"`
	ExpiresAt    *uint64 `json:"expires_at,omitempty"`
	TokenURL     string  `json:"token_url"`
	ClientID     string  `json:"client_id"`
}

// String formats OAuthTokenBundle without exposing access or refresh tokens.
func (b OAuthTokenBundle) String() string {
	return fmt.Sprintf("OAuthTokenBundle(token_url=%s, has_refresh=%t, expires_at=%v)", b.TokenURL, b.RefreshToken != nil, b.ExpiresAt)
}

// GoString formats OAuthTokenBundle safely for %#v without exposing access or refresh tokens.
func (b OAuthTokenBundle) GoString() string {
	return b.String()
}

// DiscoveredOAuth holds RFC 9728 / RFC 8414 discovered OAuth2 endpoints.
type DiscoveredOAuth struct {
	AuthorizeURL    string
	TokenURL        string
	RegistrationURL string
	Scopes          []string
}

// PendingOAuth holds in-flight PKCE authorization state in memory only.
type PendingOAuth struct {
	State           string
	Server          string
	TokenKey        string
	Verifier        *crypto.SecretBytes
	TokenURL        string
	ClientID        string
	ClientSecretKey string
	RedirectURI     string
	ExpiresAt       uint64
}

// String formats PendingOAuth without exposing the PKCE verifier.
func (p PendingOAuth) String() string {
	return fmt.Sprintf("PendingOAuth(server=%s, expires_at=%d)", p.Server, p.ExpiresAt)
}

// GoString formats PendingOAuth safely for %#v without exposing the PKCE verifier.
func (p PendingOAuth) GoString() string {
	return p.String()
}

// MarshalJSON always returns crypto.ErrSecretSerialization so in-flight PKCE
// state containing a secret verifier can never be accidentally serialized.
func (p PendingOAuth) MarshalJSON() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// MarshalText always returns crypto.ErrSecretSerialization so in-flight PKCE
// state containing a secret verifier can never be accidentally serialized.
func (p PendingOAuth) MarshalText() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// ConnectKindType distinguishes secret-entry vs OAuth browser connection links.
type ConnectKindType string

const (
	// ConnectKindSecret asks the owner to enter a keystore secret in the hub UI.
	ConnectKindSecret ConnectKindType = "secret"
	// ConnectKindOAuth asks the owner to connect OAuth2 for a server in the hub UI.
	ConnectKindOAuth ConnectKindType = "oauth"
)

// ConnectKind describes what a one-time browser connection link configures.
type ConnectKind struct {
	Kind    ConnectKindType `json:"kind"`
	KeyName string          `json:"key_name,omitempty"`
	Server  string          `json:"server,omitempty"`
}

// ConnectLink is a 30-minute one-time link for owner configuration in the hub browser.
type ConnectLink struct {
	ID          string      `json:"id"`
	Kind        ConnectKind `json:"kind"`
	RequestedBy string      `json:"requested_by"`
	Note        string      `json:"note"`
	CreatedAt   uint64      `json:"created_at"`
	ExpiresAt   uint64      `json:"expires_at"`
	Used        bool        `json:"used"`
}

// OAuthManager coordinates in-flight PKCE state, browser connect links, and
// serialized per-server OAuth2 token refreshes.
type OAuthManager struct {
	mu           sync.Mutex
	pending      map[string]PendingOAuth
	links        map[string]ConnectLink
	refreshLocks map[string]*sync.Mutex
}

// NewOAuthManager creates an empty OAuthManager.
func NewOAuthManager() *OAuthManager {
	return &OAuthManager{
		pending:      make(map[string]PendingOAuth),
		links:        make(map[string]ConnectLink),
		refreshLocks: make(map[string]*sync.Mutex),
	}
}

// PKCEPair generates a 32-byte cryptographically random PKCE verifier and its
// S256 base64url (unpadded) challenge.
func PKCEPair() (*crypto.SecretBytes, string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, "", fmt.Errorf("generate PKCE verifier: %w", err)
	}
	verifierStr := base64.RawURLEncoding.EncodeToString(raw[:])
	clear(raw[:])
	digest := sha256.Sum256([]byte(verifierStr))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	return crypto.NewSecretBytes([]byte(verifierStr)), challenge, nil
}

// NewOAuthState generates a random `oau_` state token.
func NewOAuthState() string {
	return randomCrockford("oau_", 24)
}

// SavePending records an in-flight PKCE authorization flow in memory.
func (m *OAuthManager) SavePending(flow PendingOAuth) {
	now := nowUnix()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		m.pending = make(map[string]PendingOAuth)
	}
	for k, v := range m.pending {
		if v.ExpiresAt <= now {
			if v.Verifier != nil {
				v.Verifier.Zero()
			}
			delete(m.pending, k)
		}
	}
	if existing, ok := m.pending[flow.State]; ok {
		if existing.Verifier != nil {
			existing.Verifier.Zero()
		}
		delete(m.pending, flow.State)
	}
	for len(m.pending) >= maxPendingOAuth {
		var oldestKey string
		var oldestExp uint64
		first := true
		for k, v := range m.pending {
			if first || v.ExpiresAt < oldestExp || (v.ExpiresAt == oldestExp && k < oldestKey) {
				oldestKey = k
				oldestExp = v.ExpiresAt
				first = false
			}
		}
		if first {
			break
		}
		if evicted := m.pending[oldestKey]; evicted.Verifier != nil {
			evicted.Verifier.Zero()
		}
		delete(m.pending, oldestKey)
	}
	m.pending[flow.State] = flow
}

// TakePending removes and returns an unexpired PKCE flow by state.
func (m *OAuthManager) TakePending(state string) (PendingOAuth, bool) {
	now := nowUnix()
	m.mu.Lock()
	defer m.mu.Unlock()
	var matchedKey string
	var matchedFlow PendingOAuth
	found := false
	for k, v := range m.pending {
		if v.ExpiresAt <= now {
			if v.Verifier != nil {
				v.Verifier.Zero()
			}
			delete(m.pending, k)
			continue
		}
		if constantTimeEqualStr(k, state) {
			matchedKey = k
			matchedFlow = v
			found = true
		}
	}
	if found {
		delete(m.pending, matchedKey)
	}
	return matchedFlow, found
}

// CreateConnectLink mints a 30-minute one-time browser connection link.
func (m *OAuthManager) CreateConnectLink(kind ConnectKind, requestedBy, note string) ConnectLink {
	now := nowUnix()
	link := ConnectLink{
		ID:          randomCrockford("con_", 18),
		Kind:        kind,
		RequestedBy: CleanText(requestedBy, 64),
		Note:        CleanText(note, 200),
		CreatedAt:   now,
		ExpiresAt:   now + ConnectLinkTTLSecs,
		Used:        false,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.links == nil {
		m.links = make(map[string]ConnectLink)
	}
	for k, v := range m.links {
		if v.ExpiresAt <= now || v.Used {
			delete(m.links, k)
		}
	}
	for len(m.links) >= maxConnectLinks {
		var oldestKey string
		var oldestCreated uint64
		first := true
		for k, v := range m.links {
			if first || v.CreatedAt < oldestCreated || (v.CreatedAt == oldestCreated && k < oldestKey) {
				oldestKey = k
				oldestCreated = v.CreatedAt
				first = false
			}
		}
		if first {
			break
		}
		delete(m.links, oldestKey)
	}
	m.links[link.ID] = link
	return link
}

// GetConnectLink returns an unexpired connect link by ID.
func (m *OAuthManager) GetConnectLink(id string) (ConnectLink, bool) {
	now := nowUnix()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.links {
		if v.ExpiresAt <= now {
			delete(m.links, k)
		}
	}
	link, ok := m.links[id]
	return link, ok
}

// MarkConnectLinkUsed marks an existing connect link as consumed.
func (m *OAuthManager) MarkConnectLinkUsed(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l, ok := m.links[id]; ok {
		l.Used = true
		m.links[id] = l
	}
}

func (m *OAuthManager) serverLock(tokenKey string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refreshLocks == nil {
		m.refreshLocks = make(map[string]*sync.Mutex)
	}
	lk, ok := m.refreshLocks[tokenKey]
	if !ok {
		lk = &sync.Mutex{}
		m.refreshLocks[tokenKey] = lk
	}
	return lk
}

// ResolveAccessToken reads the active OAuth2 access token from ks,
// transparently refreshing it via refresh_token when it expires within 60 seconds.
func (m *OAuthManager) ResolveAccessToken(
	ctx context.Context,
	httpClient *http.Client,
	ks *keystore.Keystore,
	spec *OAuthSpec,
) (*crypto.SecretBytes, error) {
	if spec == nil {
		return nil, errors.New("missing OAuth specification")
	}
	lk := m.serverLock(spec.TokenKey)
	lk.Lock()
	defer lk.Unlock()

	bundle, err := loadTokenBundle(ks, spec.TokenKey)
	if err != nil {
		return nil, err
	}
	now := nowUnix()
	needsRefresh := bundle.ExpiresAt != nil && *bundle.ExpiresAt <= now+60
	if !needsRefresh {
		return crypto.NewSecretBytes([]byte(bundle.AccessToken)), nil
	}
	if bundle.RefreshToken == nil || *bundle.RefreshToken == "" {
		return nil, errors.New("oauth token expired; reconnect this server on the hub's MCP page")
	}
	refreshed, err := refreshTokenBundle(ctx, httpClient, ks, spec, bundle, *bundle.RefreshToken)
	if err != nil {
		return nil, err
	}
	if saveErr := SaveTokenBundle(ks, spec.TokenKey, refreshed); saveErr != nil {
		return nil, saveErr
	}
	return crypto.NewSecretBytes([]byte(refreshed.AccessToken)), nil
}

func loadTokenBundle(ks *keystore.Keystore, keyName string) (OAuthTokenBundle, error) {
	sec, found, err := ks.Get(keyName)
	if err != nil {
		return OAuthTokenBundle{}, errors.New("could not decrypt OAuth token from keystore")
	}
	if !found || sec == nil {
		return OAuthTokenBundle{}, errors.New("not signed in with OAuth yet; click Connect OAuth on the hub's MCP page")
	}
	defer sec.Zero()
	var bundle OAuthTokenBundle
	if uErr := json.Unmarshal(sec.Bytes(), &bundle); uErr != nil {
		return OAuthTokenBundle{}, errors.New("stored OAuth token is invalid; reconnect on the hub's MCP page")
	}
	return bundle, nil
}

// SaveTokenBundle seals and stores an OAuthTokenBundle in the keystore.
func SaveTokenBundle(ks *keystore.Keystore, keyName string, bundle OAuthTokenBundle) error {
	// #nosec G117 -- OAuthTokenBundle is immediately sealed into the age-encrypted keystore.
	raw, err := json.Marshal(bundle)
	if err != nil {
		return errors.New("could not encode OAuth token")
	}
	sec := crypto.AdoptSecretBytes(raw)
	defer sec.Zero()
	if setErr := ks.Set(keyName, sec); setErr != nil {
		return errors.New("could not encrypt OAuth token into keystore")
	}
	return nil
}

func loadOptionalClientSecret(ks *keystore.Keystore, secretKey string) *crypto.SecretBytes {
	if secretKey == "" || ks == nil {
		return nil
	}
	sec, found, err := ks.Get(secretKey)
	if err != nil || !found {
		return nil
	}
	return sec
}

func refreshTokenBundle(
	ctx context.Context,
	httpClient *http.Client,
	ks *keystore.Keystore,
	spec *OAuthSpec,
	old OAuthTokenBundle,
	refreshTok string,
) (OAuthTokenBundle, error) {
	if spec != nil && spec.TokenURL != "" && old.TokenURL == spec.TokenURL {
		if _, err := CheckedURL(old.TokenURL); err != nil {
			return OAuthTokenBundle{}, fmt.Errorf("invalid OAuth token endpoint: %w", err)
		}
	} else if err := validateOAuthURL(old.TokenURL, true); err != nil {
		return OAuthTokenBundle{}, fmt.Errorf("invalid OAuth token endpoint: %w", err)
	}
	pairs := [][2]string{
		{"grant_type", "refresh_token"},
		{"refresh_token", refreshTok},
		{"client_id", old.ClientID},
	}
	if cs := loadOptionalClientSecret(ks, spec.ClientSecretKey); cs != nil {
		pairs = append(pairs, [2]string{"client_secret", string(cs.Bytes())})
		cs.Zero()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, old.TokenURL, strings.NewReader(encodeFormPairs(pairs)))
	if err != nil {
		return OAuthTokenBundle{}, errors.New("could not reach OAuth token endpoint to refresh")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return OAuthTokenBundle{}, errors.New("could not reach OAuth token endpoint to refresh")
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return OAuthTokenBundle{}, errors.New("oauth refresh was rejected; reconnect this server on the hub's MCP page")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if err != nil {
		return OAuthTokenBundle{}, errors.New("oauth token endpoint returned invalid JSON")
	}
	var parsed map[string]any
	if uErr := json.Unmarshal(body, &parsed); uErr != nil || parsed == nil {
		return OAuthTokenBundle{}, errors.New("oauth token endpoint returned invalid JSON")
	}
	return parseTokenResponse(parsed, old.TokenURL, old.ClientID, refreshTok)
}

// DiscoverOAuth discovers OAuth2 endpoints via RFC 9728 protected-resource
// metadata and RFC 8414 authorization-server metadata, honoring spec overrides.
func DiscoverOAuth(ctx context.Context, httpClient *http.Client, serverURL string, spec *OAuthSpec) (DiscoveredOAuth, error) {
	if spec != nil && spec.AuthorizeURL != "" && spec.TokenURL != "" {
		if _, err := CheckedURL(spec.AuthorizeURL); err != nil {
			return DiscoveredOAuth{}, fmt.Errorf("invalid OAuth authorize_url: %w", err)
		}
		if _, err := CheckedURL(spec.TokenURL); err != nil {
			return DiscoveredOAuth{}, fmt.Errorf("invalid OAuth token_url: %w", err)
		}
		return DiscoveredOAuth{
			AuthorizeURL: spec.AuthorizeURL,
			TokenURL:     spec.TokenURL,
			Scopes:       append([]string(nil), spec.Scopes...),
		}, nil
	}
	if _, err := CheckedURL(serverURL); err != nil {
		return DiscoveredOAuth{}, fmt.Errorf("invalid server URL: %w", err)
	}
	origin, ok := urlOrigin(serverURL)
	if !ok {
		return DiscoveredOAuth{}, errors.New("server URL has no valid origin")
	}
	allowLoopback := isLoopbackURL(serverURL)
	issuer := origin
	var scopes []string
	if spec != nil {
		scopes = append([]string(nil), spec.Scopes...)
	}

	// RFC 9728 protected resource metadata (optional).
	prmURL := origin + "/.well-known/oauth-protected-resource"
	if prmReq, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, prmURL, nil); reqErr == nil {
		if prmResp, doErr := httpClient.Do(prmReq); doErr == nil {
			var invalidAS error
			if prmResp.StatusCode >= 200 && prmResp.StatusCode < 300 {
				if prmBody, rErr := io.ReadAll(io.LimitReader(prmResp.Body, maxOAuthResponseBytes)); rErr == nil {
					var prm map[string]any
					if json.Unmarshal(prmBody, &prm) == nil && prm != nil {
						if authServers, okArr := prm["authorization_servers"].([]any); okArr && len(authServers) > 0 {
							if firstAS, okStr := authServers[0].(string); okStr && firstAS != "" {
								trimmedAS := strings.TrimRight(firstAS, "/")
								if err := validateOAuthURL(trimmedAS, allowLoopback); err != nil {
									invalidAS = fmt.Errorf("oauth discovery returned disallowed authorization_server: %w", err)
								} else {
									issuer = trimmedAS
								}
							}
						}
						if len(scopes) == 0 {
							if supported, okArr := prm["scopes_supported"].([]any); okArr {
								for _, item := range supported {
									if len(scopes) >= 8 {
										break
									}
									if s, okStr := item.(string); okStr {
										scopes = append(scopes, s)
									}
								}
							}
						}
					}
				}
			}
			ignoreErr(prmResp.Body.Close())
			if invalidAS != nil {
				return DiscoveredOAuth{}, invalidAS
			}
		}
	}

	// RFC 8414 authorization server metadata.
	metaURL := issuer + "/.well-known/oauth-authorization-server"
	if err := validateOAuthURL(metaURL, allowLoopback); err != nil {
		return DiscoveredOAuth{}, fmt.Errorf("oauth discovery metadata URL is disallowed: %w", err)
	}
	metaReq, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		return DiscoveredOAuth{}, fmt.Errorf("couldn't reach OAuth discovery (%s): %w", metaURL, err)
	}
	metaResp, err := httpClient.Do(metaReq)
	if err != nil {
		return DiscoveredOAuth{}, fmt.Errorf("couldn't reach OAuth discovery (%s): %w", metaURL, err)
	}
	defer func() { ignoreErr(metaResp.Body.Close()) }()
	if metaResp.StatusCode < 200 || metaResp.StatusCode >= 300 {
		return DiscoveredOAuth{}, fmt.Errorf("oauth discovery returned HTTP %d; set oauth_authorize_url and oauth_token_url in mcp.toml", metaResp.StatusCode)
	}
	metaBody, err := io.ReadAll(io.LimitReader(metaResp.Body, maxOAuthResponseBytes))
	if err != nil {
		return DiscoveredOAuth{}, errors.New("oauth discovery returned invalid JSON")
	}
	var meta map[string]any
	if uErr := json.Unmarshal(metaBody, &meta); uErr != nil || meta == nil {
		return DiscoveredOAuth{}, errors.New("oauth discovery returned invalid JSON")
	}

	var authorizeURL string
	if spec != nil && spec.AuthorizeURL != "" {
		if _, cErr := CheckedURL(spec.AuthorizeURL); cErr != nil {
			return DiscoveredOAuth{}, fmt.Errorf("invalid OAuth authorize_url: %w", cErr)
		}
		authorizeURL = spec.AuthorizeURL
	} else if s, okStr := meta["authorization_endpoint"].(string); okStr {
		if vErr := validateOAuthURL(s, allowLoopback); vErr != nil {
			return DiscoveredOAuth{}, fmt.Errorf("oauth discovery returned disallowed authorization_endpoint: %w", vErr)
		}
		authorizeURL = s
	}
	if authorizeURL == "" {
		return DiscoveredOAuth{}, errors.New("oauth discovery omitted authorization_endpoint")
	}

	var tokenURL string
	if spec != nil && spec.TokenURL != "" {
		if _, cErr := CheckedURL(spec.TokenURL); cErr != nil {
			return DiscoveredOAuth{}, fmt.Errorf("invalid OAuth token_url: %w", cErr)
		}
		tokenURL = spec.TokenURL
	} else if s, okStr := meta["token_endpoint"].(string); okStr {
		if vErr := validateOAuthURL(s, allowLoopback); vErr != nil {
			return DiscoveredOAuth{}, fmt.Errorf("oauth discovery returned disallowed token_endpoint: %w", vErr)
		}
		tokenURL = s
	}
	if tokenURL == "" {
		return DiscoveredOAuth{}, errors.New("oauth discovery omitted token_endpoint")
	}

	regURL, okReg := meta["registration_endpoint"].(string)
	if !okReg {
		regURL = ""
	} else if regURL != "" {
		if vErr := validateOAuthURL(regURL, allowLoopback); vErr != nil {
			return DiscoveredOAuth{}, fmt.Errorf("oauth discovery returned disallowed registration_endpoint: %w", vErr)
		}
	}
	return DiscoveredOAuth{
		AuthorizeURL:    authorizeURL,
		TokenURL:        tokenURL,
		RegistrationURL: regURL,
		Scopes:          scopes,
	}, nil
}

// RegisterDynamicClient performs RFC 7591 dynamic public PKCE client registration.
func RegisterDynamicClient(ctx context.Context, httpClient *http.Client, registrationURL, redirectURI string) (string, error) {
	if err := validateOAuthURL(registrationURL, true); err != nil {
		return "", fmt.Errorf("invalid OAuth registration endpoint: %w", err)
	}
	if _, err := CheckedURL(redirectURI); err != nil {
		return "", fmt.Errorf("invalid OAuth redirect_uri: %w", err)
	}
	payload, err := json.Marshal(map[string]any{
		"client_name":                "Mixtape Hub",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, registrationURL, bytes.NewReader(payload))
	if err != nil {
		return "", errors.New("could not reach OAuth dynamic client registration endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", errors.New("could not reach OAuth dynamic client registration endpoint")
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("oauth dynamic registration returned HTTP %d; set oauth_client_id in mcp.toml", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if err != nil {
		return "", errors.New("oauth registration returned invalid JSON")
	}
	var parsed map[string]any
	if uErr := json.Unmarshal(body, &parsed); uErr != nil || parsed == nil {
		return "", errors.New("oauth registration returned invalid JSON")
	}
	cid, ok := parsed["client_id"].(string)
	if !ok || cid == "" {
		return "", errors.New("oauth registration response omitted client_id")
	}
	return cid, nil
}

// ExchangeCode exchanges an authorization code + PKCE verifier for an OAuthTokenBundle.
func ExchangeCode(
	ctx context.Context,
	httpClient *http.Client,
	ks *keystore.Keystore,
	pending PendingOAuth,
	code string,
) (OAuthTokenBundle, error) {
	if err := validateOAuthURL(pending.TokenURL, true); err != nil {
		return OAuthTokenBundle{}, fmt.Errorf("invalid OAuth token endpoint: %w", err)
	}
	if _, err := CheckedURL(pending.RedirectURI); err != nil {
		return OAuthTokenBundle{}, fmt.Errorf("invalid OAuth redirect_uri: %w", err)
	}
	var verifier string
	if pending.Verifier != nil {
		verifier = string(pending.Verifier.Bytes())
	}
	pairs := [][2]string{
		{"grant_type", "authorization_code"},
		{"code", code},
		{"redirect_uri", pending.RedirectURI},
		{"client_id", pending.ClientID},
		{"code_verifier", verifier},
	}
	if cs := loadOptionalClientSecret(ks, pending.ClientSecretKey); cs != nil {
		pairs = append(pairs, [2]string{"client_secret", string(cs.Bytes())})
		cs.Zero()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pending.TokenURL, strings.NewReader(encodeFormPairs(pairs)))
	if err != nil {
		return OAuthTokenBundle{}, errors.New("could not reach OAuth token endpoint")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return OAuthTokenBundle{}, errors.New("could not reach OAuth token endpoint")
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return OAuthTokenBundle{}, fmt.Errorf("oauth token exchange failed with HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if err != nil {
		return OAuthTokenBundle{}, errors.New("oauth token endpoint returned invalid JSON")
	}
	var parsed map[string]any
	if uErr := json.Unmarshal(body, &parsed); uErr != nil || parsed == nil {
		return OAuthTokenBundle{}, errors.New("oauth token endpoint returned invalid JSON")
	}
	return parseTokenResponse(parsed, pending.TokenURL, pending.ClientID, "")
}

// BuildAuthorizeURL constructs the browser OAuth2 authorization URL with PKCE S256 parameters.
func BuildAuthorizeURL(authorizeURL, clientID, redirectURI, state, codeChallenge string, scopes []string) string {
	pairs := [][2]string{
		{"response_type", "code"},
		{"client_id", clientID},
		{"redirect_uri", redirectURI},
		{"state", state},
		{"code_challenge", codeChallenge},
		{"code_challenge_method", "S256"},
	}
	if len(scopes) > 0 {
		pairs = append(pairs, [2]string{"scope", strings.Join(scopes, " ")})
	}
	sep := "?"
	if strings.ContainsRune(authorizeURL, '?') {
		sep = "&"
	}
	return authorizeURL + sep + encodeFormPairs(pairs)
}

func parseTokenResponse(v map[string]any, tokenURL, clientID, fallbackRefresh string) (OAuthTokenBundle, error) {
	accessToken, okAccess := v["access_token"].(string)
	if !okAccess || accessToken == "" {
		return OAuthTokenBundle{}, errors.New("oauth response omitted access_token")
	}
	var refreshPtr *string
	if rt, ok := v["refresh_token"].(string); ok && rt != "" {
		refreshPtr = &rt
	} else if fallbackRefresh != "" {
		rt := fallbackRefresh
		refreshPtr = &rt
	}
	var expiresPtr *uint64
	if expSec, ok := jsonUint64(v["expires_in"]); ok {
		exp := nowUnix() + expSec
		expiresPtr = &exp
	}
	return OAuthTokenBundle{
		AccessToken:  accessToken,
		RefreshToken: refreshPtr,
		ExpiresAt:    expiresPtr,
		TokenURL:     tokenURL,
		ClientID:     clientID,
	}, nil
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || host == "::1"
}

func validateOAuthURL(rawURL string, allowLoopback bool) error {
	if _, err := CheckedURL(rawURL); err != nil {
		return err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("invalid OAuth URL")
	}
	host := u.Hostname()
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if IsInwardIP(ip) {
			if allowLoopback && (host == "127.0.0.1" || host == "::1") {
				return nil
			}
			return ErrInwardHost
		}
		return nil
	}
	low := strings.ToLower(host)
	if !allowLoopback && (low == "localhost" || strings.HasSuffix(low, ".localhost")) {
		return ErrInwardHost
	}
	return nil
}

func urlOrigin(rawURL string) (string, bool) {
	scheme, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return "", false
	}
	authority := rest
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
	}
	if authority == "" {
		return "", false
	}
	return scheme + "://" + authority, true
}

func encodeFormPairs(pairs [][2]string) string {
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(p[0]))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(p[1]))
	}
	return b.String()
}
