package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/n0mahd/mixtape/internal/hub"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/webauth"
)

type stubTunnelManager struct {
	status           hubapi.TunnelStatus
	applyCalls       int
	disconnectCalls  int
	lastReq          hubapi.TunnelApplyRequest
	lastTokenLen     int
	applyResult      hubapi.TunnelApplyResult
	applyErr         error
	disconnectErr    error
	verifyTokenWiped bool
}

func (m *stubTunnelManager) Status() hubapi.TunnelStatus {
	return m.status
}

func (m *stubTunnelManager) Apply(_ context.Context, req hubapi.TunnelApplyRequest, tokenBytes []byte) (hubapi.TunnelApplyResult, error) {
	m.applyCalls++
	m.lastReq = req
	m.lastTokenLen = len(tokenBytes)
	defer clear(tokenBytes)
	if m.applyErr != nil {
		return hubapi.TunnelApplyResult{}, m.applyErr
	}
	m.status = hubapi.TunnelStatus{
		Enabled:   true,
		Provider:  req.Provider,
		State:     string(relay.TunnelStateConnected),
		PublicURL: req.PublicURL,
		RelayURL:  req.RelayURL,
		Subdomain: req.Subdomain,
		HasToken:  len(tokenBytes) > 0,
	}
	res := m.applyResult
	res.Status = m.status
	return res, nil
}

func (m *stubTunnelManager) Disconnect(_ context.Context) error {
	m.disconnectCalls++
	if m.disconnectErr != nil {
		return m.disconnectErr
	}
	m.status = hubapi.TunnelStatus{
		Enabled:  false,
		Provider: "",
		State:    string(relay.TunnelStateStopped),
		HasToken: false,
	}
	return nil
}

func TestSettingsTunnelFreshTapGateDisconnectNoPasskeyAndZeroTokenEcho(t *testing.T) {
	env := newTestHub(t)
	stub := &stubTunnelManager{
		status: hubapi.TunnelStatus{
			State: string(relay.TunnelStateStopped),
		},
	}
	env.state.WithTunnelManager(stub)

	const secretTok = "settings-tunnel-secret-token-xyz987654321"

	// 1. Unauthenticated requests rejected (PasskeyOnly redirects GET to /signin and rejects POST with 401/403).
	resp, body := env.do(http.MethodGet, "/settings/tunnel/status", nil, map[string]string{"Accept": "application/json"})
	if resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /settings/tunnel/status = %d body=%s, want 303 or 401", resp.StatusCode, body)
	}
	if resp.StatusCode == http.StatusSeeOther && !strings.HasPrefix(resp.Header.Get("Location"), "/signin") {
		t.Fatalf("unauthenticated GET /settings/tunnel/status redirect = %q, want /signin...", resp.Header.Get("Location"))
	}
	resp, _ = env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(`{}`), map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthenticated POST /settings/tunnel = %d, want 401/403", resp.StatusCode)
	}

	// Sign in with a real enrolled passkey (which also unlocks IsVerified!).
	env.enrolAndSignIn()
	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok {
		t.Fatal("expected live session key after enrolAndSignIn")
	}
	if !env.state.Writer.Auth.IsVerified(sessKey) {
		t.Fatal("expected passkey verification window to be active right after sign-in")
	}

	// 2. Missing CSRF rejected on both POST /settings/tunnel and POST /settings/tunnel/disconnect.
	resp, _ = env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(`{"provider":"cloudflared"}`), map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /settings/tunnel without CSRF = %d, want 403", resp.StatusCode)
	}
	resp, _ = env.do(http.MethodPost, "/settings/tunnel/disconnect", nil, map[string]string{
		"Accept": "application/json",
		"Origin": env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /settings/tunnel/disconnect without CSRF = %d, want 403", resp.StatusCode)
	}

	// 3. POST /settings/tunnel MUST require a fresh-tap ConfirmTunnelConfig grant even while IsVerified is true!
	applyPayload := `{"provider":"cloudflared","public_url":"https://hub.example.test","token":"` + secretTok + `"}`
	resp, body = env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(applyPayload), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /settings/tunnel without fresh-tap grant = %d body=%s, want 403", resp.StatusCode, body)
	}
	var pkErr struct {
		Error    string `json:"error"`
		Action   string `json:"action"`
		FreshTap bool   `json:"fresh_tap"`
	}
	if uErr := json.Unmarshal([]byte(body), &pkErr); uErr != nil {
		t.Fatalf("decode passkey_required error: %v (body=%s)", uErr, body)
	}
	if pkErr.Error != "passkey_required" || pkErr.Action != webauth.ConfirmTunnelConfig || !pkErr.FreshTap {
		t.Fatalf("unexpected passkey_required payload: %+v", pkErr)
	}
	if strings.Contains(body, secretTok) {
		t.Fatalf("403 response echoed raw tunnel token: %s", body)
	}
	if stub.applyCalls != 0 {
		t.Fatalf("Apply should not be called without fresh-tap grant (calls=%d)", stub.applyCalls)
	}

	// Wrong-action grant MUST also be refused.
	wrongGrant := env.state.Writer.Auth.Grant(sessKey, webauth.ConfirmCreateToken).Expose()
	wrongPayload := `{"provider":"cloudflared","public_url":"https://hub.example.test","token":"` + secretTok + `","grant":"` + wrongGrant + `"}`
	resp, body = env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(wrongPayload), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /settings/tunnel with wrong-action grant = %d body=%s, want 403", resp.StatusCode, body)
	}

	// 4. Valid fresh-tap ConfirmTunnelConfig grant succeeds (JSON) and NEVER echoes token.
	goodGrant := env.state.Writer.Auth.Grant(sessKey, webauth.ConfirmTunnelConfig).Expose()
	okPayload := `{"provider":"cloudflared","public_url":"https://hub.example.test","token":"` + secretTok + `","grant":"` + goodGrant + `"}`
	resp, body = env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(okPayload), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /settings/tunnel with fresh-tap grant = %d body=%s, want 200", resp.StatusCode, body)
	}
	if strings.Contains(body, secretTok) {
		t.Fatalf("POST /settings/tunnel response echoed raw token: %s", body)
	}
	if stub.applyCalls != 1 || stub.lastTokenLen != len(secretTok) {
		t.Fatalf("expected 1 Apply call with len=%d, got calls=%d len=%d", len(secretTok), stub.applyCalls, stub.lastTokenLen)
	}

	// Reusing the same grant MUST fail (single-use).
	resp, _ = env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(okPayload), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("replayed ConfirmTunnelConfig grant = %d, want 403", resp.StatusCode)
	}

	// Form-urlencoded submission with fresh-tap grant also parses token in []byte without string leak.
	formGrant := env.state.Writer.Auth.Grant(sessKey, webauth.ConfirmTunnelConfig).Expose()
	formBody := url.Values{
		"provider":   {"relay"},
		"public_url": {"https://alice.relay.example.test"},
		"relay_url":  {"https://relay.example.test"},
		"subdomain":  {"alice"},
		"token":      {secretTok},
		"csrf":       {env.csrf},
		"grant":      {formGrant},
	}.Encode()
	resp, body = env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(formBody), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Accept":       "application/json",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("form POST /settings/tunnel = %d body=%s, want 200", resp.StatusCode, body)
	}
	if strings.Contains(body, secretTok) {
		t.Fatalf("form POST /settings/tunnel echoed raw token: %s", body)
	}
	if stub.lastReq.Provider != "relay" || stub.lastReq.Subdomain != "alice" || stub.lastTokenLen != len(secretTok) {
		t.Fatalf("unexpected parsed form req: %+v tokenLen=%d", stub.lastReq, stub.lastTokenLen)
	}

	// 5. GET /settings/tunnel/status returns HasToken: true and zero secret values.
	resp, body = env.do(http.MethodGet, "/settings/tunnel/status", nil, map[string]string{
		"Accept": "application/json",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings/tunnel/status = %d body=%s, want 200", resp.StatusCode, body)
	}
	if strings.Contains(body, secretTok) {
		t.Fatalf("GET /settings/tunnel/status echoed raw token: %s", body)
	}
	var st hubapi.TunnelStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Enabled || !st.HasToken || st.State != string(relay.TunnelStateConnected) {
		t.Fatalf("unexpected tunnel status: %+v", st)
	}

	// 6. Lock passkey verification completely, then verify POST /settings/tunnel/disconnect
	// succeeds IMMEDIATELY with session + CSRF and NO passkey grant!
	env.state.Writer.Auth.LockVerification()
	if env.state.Writer.Auth.IsVerified(sessKey) {
		t.Fatal("expected verification window to be locked")
	}
	resp, body = env.do(http.MethodPost, "/settings/tunnel/disconnect", nil, map[string]string{
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /settings/tunnel/disconnect with locked passkey = %d body=%s, want 200", resp.StatusCode, body)
	}
	if stub.disconnectCalls != 1 {
		t.Fatalf("Disconnect calls = %d, want 1", stub.disconnectCalls)
	}
	if strings.Contains(body, secretTok) {
		t.Fatalf("Disconnect response leaked token: %s", body)
	}
}

func TestSettingsTunnelEndToEndOriginMigrationOverHTTP(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	const relayTok = "web-e2e-relay-token-00112233445566778899"
	tokens, err := relay.NewTokenStore(map[string]string{
		"alice": relay.HashTokenHex(relayTok),
	})
	if err != nil {
		t.Fatalf("NewTokenStore: %v", err)
	}
	relayCfg, err := relay.NewConfig("relay.example.test", tokens)
	if err != nil {
		t.Fatalf("relay.NewConfig: %v", err)
	}
	var lc net.ListenConfig
	relayLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen relay: %v", err)
	}
	relayCtx, relayCancel := context.WithCancel(context.Background())
	relaySrv := relay.NewServer(relayCfg)
	relayDone := make(chan error, 1)
	go func() {
		relayDone <- relaySrv.Serve(relayCtx, relayLn)
	}()
	t.Cleanup(func() {
		relayCancel()
		if sErr := <-relayDone; sErr != nil {
			t.Errorf("relay Serve: %v", sErr)
		}
	})

	u, err := url.Parse(env.ts.URL)
	if err != nil {
		t.Fatalf("parse ts URL: %v", err)
	}
	bindAddr := netip.MustParseAddrPort(u.Host)
	cfgPath := filepath.Join(env.root, "hub.toml")
	initCfg := hub.Config{
		Auth:      hub.AuthModePasskey,
		Bind:      bindAddr.String(),
		Knowledge: env.state.Sources.Knowledge,
		PublicURL: env.origin,
		StateDir:  env.stateDir,
	}
	if wErr := safefs.WriteAtomicPath(cfgPath, []byte(hub.FormatConfigTOML(initCfg)), 0o600); wErr != nil {
		t.Fatalf("write hub.toml: %v", wErr)
	}

	mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       env.root,
		ConfigPath: cfgPath,
		StateDir:   env.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   bindAddr,
		State:      env.state,
	})
	t.Cleanup(mgr.Stop)
	env.state.WithTunnelManager(mgr)

	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok {
		t.Fatal("missing session key")
	}
	grant := env.state.Writer.Auth.Grant(sessKey, webauth.ConfirmTunnelConfig).Expose()
	reqJSON, err := json.Marshal(map[string]string{
		"provider":   "relay",
		"public_url": "https://alice.relay.example.test",
		"relay_url":  "http://" + relayLn.Addr().String(),
		"subdomain":  "alice",
		"token":      relayTok,
		"grant":      grant,
	})
	if err != nil {
		t.Fatalf("marshal req: %v", err)
	}

	resp, body := env.do(http.MethodPost, "/settings/tunnel", bytes.NewReader(reqJSON), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /settings/tunnel (migration) = %d body=%s, want 200", resp.StatusCode, body)
	}
	if strings.Contains(body, relayTok) {
		t.Fatalf("migration response leaked raw tunnel token: %s", body)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected Cache-Control: no-store on migration response, got %q", cc)
	}
	if sc := resp.Header.Get("Set-Cookie"); !strings.Contains(sc, "Max-Age=0") {
		t.Fatalf("expected Set-Cookie clearing old loopback cookie, got %q", sc)
	}

	var result hubapi.TunnelApplyResult
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatalf("decode apply result: %v", err)
	}
	if !result.Migrated || !strings.HasPrefix(result.SetupLink, "https://alice.relay.example.test/setup/") {
		t.Fatalf("unexpected migration result: %+v", result)
	}

	// Old loopback session cookie is now rejected!
	respAfter, _ := env.do(http.MethodGet, "/settings/tunnel/status", nil, map[string]string{
		"Accept": "application/json",
	})
	if respAfter.StatusCode != http.StatusSeeOther && respAfter.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected old loopback cookie to be invalidated (303 /signin or 401), got %d", respAfter.StatusCode)
	}
	if respAfter.StatusCode == http.StatusSeeOther && !strings.HasPrefix(respAfter.Header.Get("Location"), "/signin") {
		t.Fatalf("expected redirect to /signin after session invalidation, got %q", respAfter.Header.Get("Location"))
	}
}

func TestSettingsTunnelConfirmStartFinishEndToEnd(t *testing.T) {
	env := newTestHub(t)
	stub := &stubTunnelManager{
		status: hubapi.TunnelStatus{State: string(relay.TunnelStateStopped)},
	}
	env.state.WithTunnelManager(stub)
	env.enrolAndSignIn()

	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok || !env.state.Writer.Auth.IsVerified(sessKey) {
		t.Fatal("expected signed-in session with active verification window")
	}

	// 1. Browser /auth/confirm/start for tunnel_config MUST accept the action (200)
	// and require a fresh passkey challenge (flow+options, NOT an immediate grant).
	startBody := `{"action":"` + webauth.ConfirmTunnelConfig + `"}`
	resp, body := env.do(http.MethodPost, "/auth/confirm/start", strings.NewReader(startBody), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/confirm/start (tunnel_config) = %d body=%s, want 200", resp.StatusCode, body)
	}
	var confirmStart struct {
		Grant   string                           `json:"grant"`
		Flow    string                           `json:"flow"`
		Options webauth.RequestChallengeResponse `json:"options"`
	}
	if err := json.Unmarshal([]byte(body), &confirmStart); err != nil {
		t.Fatalf("decode confirm start: %v (body=%s)", err, body)
	}
	if confirmStart.Grant != "" {
		t.Fatalf("expected fresh-tap challenge for ConfirmTunnelConfig, got immediate grant %q", confirmStart.Grant)
	}
	if confirmStart.Flow == "" || confirmStart.Options.PublicKey.Challenge == "" {
		t.Fatalf("expected flow and challenge options, got %+v", confirmStart)
	}

	// 2. Complete the WebAuthn assertion via /auth/confirm/finish.
	assertion, err := env.passkey.Assert(&confirmStart.Options)
	if err != nil {
		t.Fatalf("passkey.Assert: %v", err)
	}
	finishPayload, err := json.Marshal(map[string]any{
		"flow":       confirmStart.Flow,
		"credential": assertion,
	})
	if err != nil {
		t.Fatalf("marshal confirm finish: %v", err)
	}
	resp, body = env.do(http.MethodPost, "/auth/confirm/finish", bytes.NewReader(finishPayload), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/confirm/finish (tunnel_config) = %d body=%s, want 200", resp.StatusCode, body)
	}
	var confirmFinish struct {
		Grant string `json:"grant"`
	}
	if uErr := json.Unmarshal([]byte(body), &confirmFinish); uErr != nil || confirmFinish.Grant == "" {
		t.Fatalf("decode confirm finish grant: err=%v body=%s", uErr, body)
	}

	// 3. Apply tunnel config using the real /auth/confirm/finish grant.
	const confirmTok = "confirm-e2e-tunnel-secret-token-12345" // #nosec G101 -- synthetic test token
	applyBody, err := json.Marshal(map[string]string{
		"provider":   "cloudflared",
		"public_url": "https://hub.example.test",
		"token":      confirmTok,
		"grant":      confirmFinish.Grant,
	})
	if err != nil {
		t.Fatalf("marshal apply: %v", err)
	}
	resp, body = env.do(http.MethodPost, "/settings/tunnel", bytes.NewReader(applyBody), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /settings/tunnel with E2E confirm grant = %d body=%s, want 200", resp.StatusCode, body)
	}
	if stub.applyCalls != 1 {
		t.Fatalf("stub.applyCalls = %d, want 1", stub.applyCalls)
	}

	// 4. Desktop /auth/app/confirm/start also accepts ConfirmTunnelConfig and forces browser handoff.
	resp, body = env.do(http.MethodPost, "/auth/app/confirm/start", strings.NewReader(startBody), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/app/confirm/start (tunnel_config) = %d body=%s, want 200", resp.StatusCode, body)
	}
	var appStart struct {
		Grant   string `json:"grant"`
		Poll    string `json:"poll"`
		Approve string `json:"approve"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &appStart); err != nil {
		t.Fatalf("decode app confirm start: %v", err)
	}
	if appStart.Grant != "" || appStart.Poll == "" || appStart.Approve == "" || appStart.Code == "" {
		t.Fatalf("expected fresh-tap handoff for /auth/app/confirm/start(tunnel_config), got %+v", appStart)
	}
}

func TestSettingsTunnelFormPostOriginMigrationDisplaysSetupLink(t *testing.T) {
	if !webauth.NeverCompressPath("/settings/tunnel") {
		t.Fatal("expected /settings/tunnel in webauth.NeverCompressPath")
	}

	env := newTestHub(t)
	env.enrolAndSignIn()

	const setupURL = "https://alice.relay.example.test/setup/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const secretTok = "form-post-migration-secret-token-abcdef" // #nosec G101 -- synthetic test token
	stub := &stubTunnelManager{
		applyResult: hubapi.TunnelApplyResult{
			Migrated:       true,
			SetupLink:      setupURL,
			PreviousOrigin: env.origin,
			NewOrigin:      "https://alice.relay.example.test",
		},
	}
	env.state.WithTunnelManager(stub)

	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok {
		t.Fatal("missing session key")
	}
	grant := env.state.Writer.Auth.Grant(sessKey, webauth.ConfirmTunnelConfig).Expose()
	formBody := url.Values{
		"provider":   {"relay"},
		"public_url": {"https://alice.relay.example.test"},
		"relay_url":  {"https://relay.example.test"},
		"subdomain":  {"alice"},
		"token":      {secretTok},
		"csrf":       {env.csrf},
		"grant":      {grant},
	}.Encode()

	resp, body := env.do(http.MethodPost, "/settings/tunnel", strings.NewReader(formBody), map[string]string{
		"Content-Type":    "application/x-www-form-urlencoded",
		"Accept":          "text/html",
		"Accept-Encoding": "gzip",
		"Sec-Fetch-Site":  "same-origin",
		"Origin":          env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("form POST /settings/tunnel migration = %d body=%s, want 200 HTML page preserving setup link", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected uncompressed response on /settings/tunnel migration, got Content-Encoding=%q", ce)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected Cache-Control: no-store, got %q", cc)
	}
	if sc := resp.Header.Get("Set-Cookie"); !strings.Contains(sc, "Max-Age=0") {
		t.Fatalf("expected Set-Cookie clearing old session cookie, got %q", sc)
	}
	if !strings.Contains(body, setupURL) {
		t.Fatalf("migration HTML response did not display one-time SetupLink %q: %s", setupURL, body)
	}
	if strings.Contains(body, secretTok) {
		t.Fatalf("migration HTML response leaked raw tunnel token: %s", body)
	}
}

func TestSettingsTunnelConcurrentMigrateOriginRaceAndDynamicHSTS(t *testing.T) {
	env := newTestHub(t)
	stub := &stubTunnelManager{
		status: hubapi.TunnelStatus{State: string(relay.TunnelStateStopped)},
	}
	env.state.WithTunnelManager(stub)
	env.enrolAndSignIn()

	// Standalone hubapi router sharing the same State must also evaluate HSTS dynamically.
	apiRouter := hubapi.NewRouter(env.state, hubapi.PasskeyOnlyAccess())

	// Before migration (http://localhost:<port>), HSTS MUST be absent on both web and hubapi routers.
	preWeb, _ := env.do(http.MethodGet, "/signin", nil, nil)
	if hsts := preWeb.Header.Get("Strict-Transport-Security"); hsts != "" {
		t.Fatalf("expected no HSTS on localhost web.Server before migration, got %q", hsts)
	}
	preAPIRec := httptest.NewRecorder()
	apiRouter.ServeHTTP(preAPIRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", http.NoBody))
	if hsts := preAPIRec.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Fatalf("expected no HSTS on localhost hubapi.NewRouter before migration, got %q", hsts)
	}

	// Fire concurrent HTTP requests across auth, read, UI API, OAuth discovery, and write endpoints
	// while MigrateOrigin runs concurrently. Run under -race to prove zero data races.
	const workers = 6
	const iters = 15
	startCh := make(chan struct{})
	var wg sync.WaitGroup

	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			<-startCh
			for i := range iters {
				switch (workerID + i) % 6 {
				case 0:
					_, _ = env.do(http.MethodGet, "/signin", nil, nil)
				case 1:
					_, _ = env.do(http.MethodGet, "/settings", nil, map[string]string{"Accept": "text/html"})
				case 2:
					_, _ = env.do(http.MethodGet, "/api/ui/csrf", nil, map[string]string{"Accept": "application/json"})
				case 3:
					_, _ = env.do(http.MethodGet, "/api/ui/screen?route=/settings", nil, map[string]string{"Accept": "application/json"})
				case 4:
					_, _ = env.do(http.MethodPost, "/auth/confirm/start", strings.NewReader(`{"action":"tunnel_config"}`), map[string]string{
						"Content-Type":   "application/json",
						"Accept":         "application/json",
						"Origin":         env.origin,
						"X-Mixtape-CSRF": env.csrf,
					})
				case 5:
					rec := httptest.NewRecorder()
					apiRouter.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", http.NoBody))
				}
			}
		}(w)
	}

	migrateErrCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-startCh
		_, err := env.state.MigrateOrigin("https://migrated.example.test")
		migrateErrCh <- err
	}()

	close(startCh)
	wg.Wait()

	if err := <-migrateErrCh; err != nil {
		t.Fatalf("MigrateOrigin: %v", err)
	}

	// Immediately after MigrateOrigin, BOTH web.Server and hubapi.NewRouter MUST emit HSTS!
	postWeb, _ := env.do(http.MethodGet, "/signin", nil, nil)
	if hsts := postWeb.Header.Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=31536000") {
		t.Fatalf("expected HSTS on web.Server immediately after HTTPS migration, got %q", hsts)
	}
	postAPIRec := httptest.NewRecorder()
	apiRouter.ServeHTTP(postAPIRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", http.NoBody))
	if hsts := postAPIRec.Header().Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=31536000") {
		t.Fatalf("expected HSTS on hubapi.NewRouter immediately after HTTPS migration, got %q", hsts)
	}
}
