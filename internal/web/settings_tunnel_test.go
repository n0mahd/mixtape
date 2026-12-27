package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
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
