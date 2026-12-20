//go:build unix

package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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
