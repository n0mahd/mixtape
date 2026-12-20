//go:build unix

package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
)

func TestPKCEChallengeIsSHA256URLSafeBase64(t *testing.T) {
	verifier, challenge, err := PKCEPair()
	if err != nil {
		t.Fatalf("PKCEPair: %v", err)
	}
	defer verifier.Zero()

	if verifier.Len() < 43 {
		t.Fatalf("expected verifier >= 43 bytes, got %d", verifier.Len())
	}
	sum := sha256.Sum256(verifier.Bytes())
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	if challenge != want {
		t.Fatalf("challenge mismatch: got %q, want %q", challenge, want)
	}
}

func TestConnectLinkIsSingleUse(t *testing.T) {
	mgr := NewOAuthManager()
	link := mgr.CreateConnectLink(
		ConnectKind{Kind: ConnectKindSecret, KeyName: "linear"},
		"laptop",
		"API key for Linear",
	)
	if !strings.HasPrefix(link.ID, "con_") {
		t.Fatalf("unexpected connect link id: %q", link.ID)
	}
	got, ok := mgr.GetConnectLink(link.ID)
	if !ok || got.Used {
		t.Fatalf("expected unused connect link, got ok=%v used=%v", ok, got.Used)
	}
	mgr.MarkConnectLinkUsed(link.ID)
	got, ok = mgr.GetConnectLink(link.ID)
	if !ok || !got.Used {
		t.Fatalf("expected used connect link, got ok=%v used=%v", ok, got.Used)
	}
}

func TestFormURLEncodedAndAuthorizeURL(t *testing.T) {
	encoded := encodeFormPairs([][2]string{
		{"grant_type", "authorization_code"},
		{"redirect_uri", "https://hub.example/cb?x=1&y=2"},
		{"scope", "read write"},
	})
	want := "grant_type=authorization_code&redirect_uri=https%3A%2F%2Fhub.example%2Fcb%3Fx%3D1%26y%3D2&scope=read+write"
	if encoded != want {
		t.Fatalf("encodeFormPairs mismatch:\ngot:  %s\nwant: %s", encoded, want)
	}

	authURL := BuildAuthorizeURL(
		"https://auth.example/authorize?prompt=consent",
		"cid",
		"https://hub.example/cb",
		"st_1",
		"chal",
		[]string{"read", "write"},
	)
	if !strings.HasPrefix(authURL, "https://auth.example/authorize?prompt=consent&response_type=code&") {
		t.Fatalf("unexpected authorize URL prefix: %s", authURL)
	}
	if !strings.Contains(authURL, "redirect_uri=https%3A%2F%2Fhub.example%2Fcb") {
		t.Fatalf("missing encoded redirect_uri: %s", authURL)
	}
	if !strings.Contains(authURL, "&scope=read+write") {
		t.Fatalf("missing encoded scope: %s", authURL)
	}
}

func TestOAuthDiscoveryRegistrationExchangeAndRefreshEndToEnd(t *testing.T) {
	var refreshCount atomic.Int32
	var srvURL string

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ignoreErr(json.NewEncoder(w).Encode(map[string]any{
			"authorization_servers": []string{srvURL},
			"scopes_supported":      []string{"read", "write"},
		}))
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ignoreErr(json.NewEncoder(w).Encode(map[string]any{
			"authorization_endpoint": srvURL + "/authorize",
			"token_endpoint":         srvURL + "/token",
			"registration_endpoint":  srvURL + "/register",
		}))
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		ignoreErr(json.NewEncoder(w).Encode(map[string]any{"client_id": "dyn-client-123"}))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "code-abc" || r.Form.Get("code_verifier") == "" || r.Form.Get("client_id") != "dyn-client-123" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			ignoreErr(json.NewEncoder(w).Encode(map[string]any{ // #nosec G101 -- synthetic mock OAuth response
				"access_token":  "oauth_access_initial_token_1111",
				"refresh_token": "oauth_refresh_token_1111",
				"expires_in":    10, // <= 60s triggers refresh on resolve
			}))
		case "refresh_token":
			if r.Form.Get("refresh_token") != "oauth_refresh_token_1111" || r.Form.Get("client_secret") != "client_secret_9999" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			refreshCount.Add(1)
			ignoreErr(json.NewEncoder(w).Encode(map[string]any{ // #nosec G101 -- synthetic mock OAuth response
				"access_token": "oauth_access_refreshed_2222",
				"expires_in":   3600,
			}))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()
	srvURL = ts.URL

	// Ensure srvURL uses 127.0.0.1 so OutwardHTTPClient permits literal IP.
	parsed, err := url.Parse(srvURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if !strings.HasPrefix(parsed.Host, "127.0.0.1:") {
		t.Fatalf("expected 127.0.0.1 test server, got %s", srvURL)
	}

	tmp := t.TempDir()
	ks, err := keystore.OpenOrInit(tmp)
	if err != nil {
		t.Fatalf("keystore.OpenOrInit: %v", err)
	}
	cs := crypto.NewSecretBytes([]byte("client_secret_9999"))
	if setErr := ks.Set("oauth.client_secret", cs); setErr != nil {
		t.Fatalf("ks.Set client_secret: %v", setErr)
	}
	cs.Zero()

	httpClient := NewOutwardHTTPClient()
	defer httpClient.CloseIdleConnections()

	ctx := context.Background()
	spec := &OAuthSpec{ // #nosec G101 -- keystore key names, not literal credentials
		TokenKey:        "oauth.demo",
		ClientSecretKey: "oauth.client_secret",
	}

	// 1. Discover RFC 9728 + RFC 8414.
	disc, err := DiscoverOAuth(ctx, httpClient, srvURL+"/mcp", spec)
	if err != nil {
		t.Fatalf("DiscoverOAuth: %v", err)
	}
	if disc.AuthorizeURL != srvURL+"/authorize" || disc.TokenURL != srvURL+"/token" || disc.RegistrationURL != srvURL+"/register" {
		t.Fatalf("unexpected discovery result: %+v", disc)
	}
	if len(disc.Scopes) != 2 || disc.Scopes[0] != "read" || disc.Scopes[1] != "write" {
		t.Fatalf("unexpected scopes: %v", disc.Scopes)
	}

	// 2. Dynamic client registration (RFC 7591).
	clientID, err := RegisterDynamicClient(ctx, httpClient, disc.RegistrationURL, "https://hub.example/cb")
	if err != nil {
		t.Fatalf("RegisterDynamicClient: %v", err)
	}
	if clientID != "dyn-client-123" {
		t.Fatalf("unexpected client_id: %q", clientID)
	}

	// 3. Save & take pending PKCE state, exchange code, persist encrypted bundle.
	verifier, _, err := PKCEPair()
	if err != nil {
		t.Fatalf("PKCEPair: %v", err)
	}
	state := NewOAuthState()
	mgr := NewOAuthManager()
	mgr.SavePending(PendingOAuth{
		State:           state,
		Server:          "demo",
		TokenKey:        spec.TokenKey,
		Verifier:        verifier,
		TokenURL:        disc.TokenURL,
		ClientID:        clientID,
		ClientSecretKey: spec.ClientSecretKey,
		RedirectURI:     "https://hub.example/cb",
		ExpiresAt:       nowUnix() + OAuthStateTTLSecs,
	})
	taken, ok := mgr.TakePending(state)
	if !ok {
		t.Fatalf("expected pending OAuth state")
	}
	defer taken.Verifier.Zero()

	bundle, err := ExchangeCode(ctx, httpClient, ks, taken, "code-abc")
	if err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	if bundle.AccessToken != "oauth_access_initial_token_1111" {
		t.Fatalf("unexpected initial access token: %q", bundle.AccessToken)
	}
	if saveErr := SaveTokenBundle(ks, spec.TokenKey, bundle); saveErr != nil {
		t.Fatalf("SaveTokenBundle: %v", saveErr)
	}

	// 4. First ResolveAccessToken sees expires_in=10 (<= 60s) -> transparently refreshes & persists.
	tok1, err := mgr.ResolveAccessToken(ctx, httpClient, ks, spec)
	if err != nil {
		t.Fatalf("ResolveAccessToken #1: %v", err)
	}
	defer tok1.Zero()
	if got := string(tok1.Bytes()); got != "oauth_access_refreshed_2222" {
		t.Fatalf("expected refreshed token, got %q", got)
	}
	if refreshCount.Load() != 1 {
		t.Fatalf("expected 1 refresh call, got %d", refreshCount.Load())
	}

	// 5. Second ResolveAccessToken uses persisted refreshed token (expires_in=3600) without re-refreshing.
	tok2, err := mgr.ResolveAccessToken(ctx, httpClient, ks, spec)
	if err != nil {
		t.Fatalf("ResolveAccessToken #2: %v", err)
	}
	defer tok2.Zero()
	if got := string(tok2.Bytes()); got != "oauth_access_refreshed_2222" {
		t.Fatalf("expected cached refreshed token, got %q", got)
	}
	if refreshCount.Load() != 1 {
		t.Fatalf("expected still 1 refresh call, got %d", refreshCount.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResponse(status int, v any) *http.Response {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func TestDiscoverOAuthRejectsMaliciousURLs(t *testing.T) {
	ctx := context.Background()
	serverURL := "https://mcp.example.com/mcp"

	t.Run("disallowed authorization_servers rejected before dial", func(t *testing.T) {
		badASList := []string{
			"http://169.254.169.254",
			"https://169.254.169.254",
			"http://127.0.0.1:8080",
			"https://127.0.0.1:8080",
			"http://10.0.0.1",
			"https://10.0.0.1",
			"https://100.64.0.1",
			"http://auth.example.com",
			"javascript:alert(1)",
		}
		for _, badAS := range badASList {
			var dialed []string
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					dialed = append(dialed, r.URL.String())
					if r.URL.String() == "https://mcp.example.com/.well-known/oauth-protected-resource" {
						return jsonResponse(http.StatusOK, map[string]any{
							"authorization_servers": []string{badAS},
						}), nil
					}
					return nil, fmt.Errorf("unexpected outbound dial to %s", r.URL.String())
				}),
			}
			_, err := DiscoverOAuth(ctx, client, serverURL, nil)
			if err == nil {
				t.Fatalf("expected error for authorization_servers=%q, got nil", badAS)
			}
			if len(dialed) != 1 {
				t.Fatalf("authorization_servers=%q triggered unexpected extra dials: %v", badAS, dialed)
			}
		}
	})

	t.Run("disallowed discovered endpoints rejected", func(t *testing.T) {
		cases := []struct {
			name string
			meta map[string]any
		}{
			{
				name: "javascript authorization_endpoint",
				meta: map[string]any{ // #nosec G101 -- synthetic OAuth discovery metadata URLs
					"authorization_endpoint": "javascript:alert(1)",
					"token_endpoint":         "https://auth.example.com/token",
				},
			},
			{
				name: "cleartext http token_endpoint",
				meta: map[string]any{ // #nosec G101 -- synthetic OAuth discovery metadata URLs
					"authorization_endpoint": "https://auth.example.com/authorize",
					"token_endpoint":         "http://auth.example.com/token",
				},
			},
			{
				name: "metadata IP token_endpoint",
				meta: map[string]any{ // #nosec G101 -- synthetic OAuth discovery metadata URLs
					"authorization_endpoint": "https://auth.example.com/authorize",
					"token_endpoint":         "http://169.254.169.254/latest/meta-data/",
				},
			},
			{
				name: "https metadata IP token_endpoint",
				meta: map[string]any{ // #nosec G101 -- synthetic OAuth discovery metadata URLs
					"authorization_endpoint": "https://auth.example.com/authorize",
					"token_endpoint":         "https://169.254.169.254/latest/meta-data/",
				},
			},
			{
				name: "loopback token_endpoint from non-loopback server",
				meta: map[string]any{ // #nosec G101 -- synthetic OAuth discovery metadata URLs
					"authorization_endpoint": "https://auth.example.com/authorize",
					"token_endpoint":         "http://127.0.0.1:9999/token",
				},
			},
			{
				name: "rfc1918 registration_endpoint",
				meta: map[string]any{ // #nosec G101 -- synthetic OAuth discovery metadata URLs
					"authorization_endpoint": "https://auth.example.com/authorize",
					"token_endpoint":         "https://auth.example.com/token",
					"registration_endpoint":  "http://10.0.0.1/register",
				},
			},
			{
				name: "https rfc1918 registration_endpoint",
				meta: map[string]any{ // #nosec G101 -- synthetic OAuth discovery metadata URLs
					"authorization_endpoint": "https://auth.example.com/authorize",
					"token_endpoint":         "https://auth.example.com/token",
					"registration_endpoint":  "https://10.0.0.1/register",
				},
			},
		}
		for _, tc := range cases {
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/.well-known/oauth-protected-resource":
						return jsonResponse(http.StatusNotFound, map[string]any{}), nil
					case "/.well-known/oauth-authorization-server":
						return jsonResponse(http.StatusOK, tc.meta), nil
					default:
						return nil, fmt.Errorf("unexpected dial: %s", r.URL.String())
					}
				}),
			}
			if _, err := DiscoverOAuth(ctx, client, serverURL, nil); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		}
	})

	t.Run("RegisterDynamicClient and ExchangeCode reject bad URLs before dial", func(t *testing.T) {
		var dialCount atomic.Int32
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				dialCount.Add(1)
				return nil, fmt.Errorf("should not dial %s", r.URL.String())
			}),
		}
		for _, badURL := range []string{
			"http://169.254.169.254/register",
			"https://169.254.169.254/register",
			"http://10.0.0.1/register",
			"https://10.0.0.1/register",
			"http://auth.example.com/register",
			"javascript:alert(1)",
		} {
			if _, err := RegisterDynamicClient(ctx, client, badURL, "https://hub.example/cb"); err == nil {
				t.Fatalf("RegisterDynamicClient(%q): expected error", badURL)
			}
			if _, err := ExchangeCode(ctx, client, nil, PendingOAuth{
				TokenURL:    badURL,
				RedirectURI: "https://hub.example/cb",
				ClientID:    "cid",
			}, "code"); err == nil {
				t.Fatalf("ExchangeCode(TokenURL=%q): expected error", badURL)
			}
		}
		if _, err := ExchangeCode(ctx, client, nil, PendingOAuth{ // #nosec G101 -- synthetic test URL
			TokenURL:    "https://auth.example.com/token",
			RedirectURI: "javascript:alert(1)",
			ClientID:    "cid",
		}, "code"); err == nil {
			t.Fatalf("ExchangeCode(bad RedirectURI): expected error")
		}
		if dialCount.Load() != 0 {
			t.Fatalf("expected 0 outbound dials for rejected URLs, got %d", dialCount.Load())
		}
	})
}

func TestOAuthSecretsFormattingAndMarshaling(t *testing.T) {
	refresh := "rt_super_secret_refresh_999"
	bundle := OAuthTokenBundle{ // #nosec G101 -- synthetic test tokens
		AccessToken:  "at_super_secret_access_111",
		RefreshToken: &refresh,
		TokenURL:     "https://auth.example.com/token",
		ClientID:     "cid",
	}
	for _, s := range []string{
		fmt.Sprintf("%v", bundle),
		fmt.Sprintf("%#v", bundle),
		fmt.Sprintf("%v", &bundle),
		fmt.Sprintf("%#v", &bundle),
	} {
		if strings.Contains(s, bundle.AccessToken) || strings.Contains(s, refresh) {
			t.Fatalf("OAuthTokenBundle formatting leaked token: %s", s)
		}
	}

	// Verify OAuthTokenBundle JSON persistence into keystore still works.
	ks, err := keystore.OpenOrInit(t.TempDir())
	if err != nil {
		t.Fatalf("keystore.OpenOrInit: %v", err)
	}
	if saveErr := SaveTokenBundle(ks, "oauth.fmt", bundle); saveErr != nil {
		t.Fatalf("SaveTokenBundle: %v", saveErr)
	}
	loaded, err := loadTokenBundle(ks, "oauth.fmt")
	if err != nil || loaded.AccessToken != bundle.AccessToken {
		t.Fatalf("loadTokenBundle round-trip failed: err=%v loaded=%v", err, loaded)
	}

	verifier := crypto.NewSecretBytes([]byte("pkce_super_secret_verifier_value_1234567890"))
	defer verifier.Zero()
	pending := PendingOAuth{ // #nosec G101 -- synthetic test PKCE state
		State:       "oau_state_secret",
		Server:      "demo",
		TokenKey:    "oauth.demo",
		Verifier:    verifier,
		TokenURL:    "https://auth.example.com/token",
		ClientID:    "cid",
		RedirectURI: "https://hub.example/cb",
		ExpiresAt:   nowUnix() + 60,
	}
	for _, s := range []string{
		fmt.Sprintf("%v", pending),
		fmt.Sprintf("%#v", pending),
		fmt.Sprintf("%v", &pending),
		fmt.Sprintf("%#v", &pending),
	} {
		if strings.Contains(s, "pkce_super_secret_verifier") || strings.Contains(s, "oau_state_secret") {
			t.Fatalf("PendingOAuth formatting leaked secret/state: %s", s)
		}
	}
	if _, err := json.Marshal(pending); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("json.Marshal(PendingOAuth) err = %v, want ErrSecretSerialization", err)
	}
	if _, err := pending.MarshalText(); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("PendingOAuth.MarshalText() err = %v, want ErrSecretSerialization", err)
	}
}

func TestOAuthManagerCapsPendingAndLinks(t *testing.T) {
	mgr := NewOAuthManager()
	now := nowUnix()

	firstVerifier := crypto.NewSecretBytes([]byte("first_verifier_secret_value_123456789012345"))
	mgr.SavePending(PendingOAuth{
		State:     "oau_oldest",
		Server:    "demo",
		Verifier:  firstVerifier,
		ExpiresAt: now + 10,
	})
	for i := range maxPendingOAuth {
		v := crypto.NewSecretBytes([]byte(fmt.Sprintf("verifier_%03d_secret_value_123456789012345", i)))
		mgr.SavePending(PendingOAuth{
			State:     fmt.Sprintf("oau_%03d", i),
			Server:    "demo",
			Verifier:  v,
			ExpiresAt: now + 100 + uint64(i), // #nosec G115 -- loop index is non-negative and bounded by 256
		})
	}
	if len(mgr.pending) != maxPendingOAuth {
		t.Fatalf("expected pending capped at %d, got %d", maxPendingOAuth, len(mgr.pending))
	}
	if _, ok := mgr.TakePending("oau_oldest"); ok {
		t.Fatalf("expected oldest pending entry to be evicted")
	}
	if firstVerifier.Len() != 0 {
		t.Fatalf("expected evicted verifier to be zeroed")
	}

	for range maxConnectLinks + 10 {
		mgr.CreateConnectLink(ConnectKind{Kind: ConnectKindSecret, KeyName: "k"}, "laptop", "note")
	}
	if len(mgr.links) != maxConnectLinks {
		t.Fatalf("expected links capped at %d, got %d", maxConnectLinks, len(mgr.links))
	}
}
