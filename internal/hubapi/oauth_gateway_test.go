package hubapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/webauth"
)

func TestOAuth21DiscoveryPKCEAndGatewayAllMount(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// 1. RFC 9728 Protected Resource Metadata + RFC 8414 Authorization Server Metadata
	//    MUST work unauthenticated without session cookies or Tailscale headers.
	prmRec := th.do(newReq(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil))
	if prmRec.Code != http.StatusOK {
		t.Fatalf("RFC 9728 metadata status=%d body=%s", prmRec.Code, prmRec.Body.String())
	}
	var prm map[string]any
	if err := json.Unmarshal(prmRec.Body.Bytes(), &prm); err != nil {
		t.Fatalf("decode RFC 9728: %v", err)
	}
	if prm["resource"] != testOrigin+"/mcp" {
		t.Fatalf("unexpected resource %v", prm["resource"])
	}

	asmRec := th.do(newReq(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	if asmRec.Code != http.StatusOK {
		t.Fatalf("RFC 8414 metadata status=%d", asmRec.Code)
	}
	var asm map[string]any
	if err := json.Unmarshal(asmRec.Body.Bytes(), &asm); err != nil {
		t.Fatalf("decode RFC 8414: %v", err)
	}
	if asm["token_endpoint"] != testOrigin+"/oauth/token" {
		t.Fatalf("unexpected token_endpoint %v", asm["token_endpoint"])
	}

	// Unauthenticated POST /mcp MUST return 401 with RFC 9728 WWW-Authenticate header.
	unauthMCP := newReq(http.MethodPost, "/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)))
	unauthMCPRec := th.do(unauthMCP)
	if unauthMCPRec.Code != http.StatusUnauthorized || !strings.Contains(unauthMCPRec.Header().Get("WWW-Authenticate"), "resource_metadata=") {
		t.Fatalf("expected 401 + WWW-Authenticate on /mcp, got %d hdr=%q", unauthMCPRec.Code, unauthMCPRec.Header().Get("WWW-Authenticate"))
	}

	// 2. RFC 7591 Dynamic Client Registration rejects non-loopback http:// and accepts loopback.
	badRegBody := mustMarshalJSON(t, map[string]any{
		"client_name":   "Evil App",
		"redirect_uris": []string{"http://evil.example/cb"},
	})
	badRegRec := th.do(newReq(http.MethodPost, "/oauth/register", bytes.NewReader(badRegBody)))
	if badRegRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-loopback http redirect_uri, got %d", badRegRec.Code)
	}

	redirectURI := "http://127.0.0.1:49152/callback"
	regBody := mustMarshalJSON(t, map[string]any{
		"client_name":                "Claude Desktop Test",
		"redirect_uris":              []string{redirectURI},
		"token_endpoint_auth_method": "none",
	})
	regRec := th.do(newReq(http.MethodPost, "/oauth/register", bytes.NewReader(regBody)))
	if regRec.Code != http.StatusCreated {
		t.Fatalf("POST /oauth/register status=%d body=%s", regRec.Code, regRec.Body.String())
	}
	var regResp map[string]any
	if err := json.Unmarshal(regRec.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("decode register resp: %v", err)
	}
	clientID := mustString(t, regResp["client_id"], "client_id")
	if clientID == "" {
		t.Fatalf("missing client_id: %+v", regResp)
	}

	// 3. PKCE S256 verifier & challenge.
	verifier := "abcdefghijklmnopqrstuvwxyz0123456789-._~ABCDEFG"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	// GET /oauth/authorize without session MUST redirect to /signin.
	authQ := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {OAuthScopeRead},
		"state":                 {"st-123"},
		"resource":              {testOrigin + "/mcp"},
	}
	unauthAuthz := th.do(newReq(http.MethodGet, "/oauth/authorize?"+authQ.Encode(), nil))
	if unauthAuthz.Code != http.StatusSeeOther || !strings.HasPrefix(unauthAuthz.Header().Get("Location"), "/signin") {
		t.Fatalf("expected redirect to /signin without passkey session, got %d loc=%q", unauthAuthz.Code, unauthAuthz.Header().Get("Location"))
	}

	// POST /oauth/authorize with passkey session + masked CSRF mints single-use code.
	authForm := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {OAuthScopeRead},
		"state":                 {"st-123"},
		"resource":              {testOrigin + "/mcp"},
		"csrf":                  {webauth.MaskCSRF(th.csrf)},
	}
	authzPost := newReq(http.MethodPost, "/oauth/authorize", bytes.NewReader([]byte(authForm.Encode())))
	authzPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authzPost.Header.Set("Cookie", th.session)
	authzPost.Header.Set("Origin", testOrigin)
	authzRec := th.do(authzPost)
	if authzRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /oauth/authorize status=%d body=%s", authzRec.Code, authzRec.Body.String())
	}
	redirParsed, err := url.Parse(authzRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	code := redirParsed.Query().Get("code")
	if code == "" || redirParsed.Query().Get("state") != "st-123" {
		t.Fatalf("missing code or state in redirect %q", authzRec.Header().Get("Location"))
	}

	// 4. Exchange authorization_code with PKCE S256 verifier at POST /oauth/token.
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	tokReq := newReq(http.MethodPost, "/oauth/token", bytes.NewReader([]byte(tokForm.Encode())))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := th.do(tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("POST /oauth/token status=%d body=%s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp map[string]any
	if uerr := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); uerr != nil {
		t.Fatalf("decode token resp: %v", uerr)
	}
	accessTok := mustString(t, tokResp["access_token"], "access_token")
	refreshTok := mustString(t, tokResp["refresh_token"], "refresh_token")
	if !strings.HasPrefix(accessTok, "mxtp_at_") || !strings.HasPrefix(refreshTok, "mxtp_rt_") {
		t.Fatalf("unexpected OAuth token prefixes: %+v", tokResp)
	}

	// Plaintext tokens MUST NEVER appear on disk in oauth-tokens.json.
	onDisk, err := os.ReadFile(filepath.Join(th.stateDir, "oauth-tokens.json"))
	if err != nil {
		t.Fatalf("read oauth-tokens.json: %v", err)
	}
	if strings.Contains(string(onDisk), accessTok) || strings.Contains(string(onDisk), refreshTok) {
		t.Fatalf("SECURITY VIOLATION: plaintext OAuth token persisted on disk")
	}

	// 5. Call /mcp with read-only OAuth access token: read tool succeeds, write tool is blocked!
	readRec, readResp := th.mcpCall("/mcp", accessTok, "tools/call", map[string]any{
		"name":      "mixtape_status",
		"arguments": map[string]any{},
	})
	if readRec.Code != http.StatusOK {
		t.Fatalf("/mcp mixtape_status status=%d", readRec.Code)
	}
	_ = extractToolJSON(t, readResp)

	writeRec, writeResp := th.mcpCall("/mcp", accessTok, "tools/call", map[string]any{
		"name": "upsert_memory",
		"arguments": map[string]any{
			"name":    "blocked",
			"content": "Should be denied under mixtape:read",
		},
	})
	if writeRec.Code != http.StatusOK {
		t.Fatalf("/mcp write check status=%d", writeRec.Code)
	}
	wRes := mustMap(t, writeResp["result"], "write result")
	if wRes["isError"] != true {
		t.Fatalf("expected isError=true for write tool under read-only OAuth scope: %+v", writeResp)
	}

	// 6. Refresh token rotation + replay attack MUST revoke entire grant family!
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {clientID},
	}
	refReq := newReq(http.MethodPost, "/oauth/token", bytes.NewReader([]byte(refForm.Encode())))
	refReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	refRec := th.do(refReq)
	if refRec.Code != http.StatusOK {
		t.Fatalf("refresh rotation status=%d body=%s", refRec.Code, refRec.Body.String())
	}
	var rotated map[string]any
	if uerr := json.Unmarshal(refRec.Body.Bytes(), &rotated); uerr != nil {
		t.Fatalf("decode rotated token resp: %v", uerr)
	}
	newAccess := mustString(t, rotated["access_token"], "rotated access_token")

	// Replaying the OLD refresh token MUST fail AND revoke the rotated newAccess token too!
	replayReq := newReq(http.MethodPost, "/oauth/token", bytes.NewReader([]byte(refForm.Encode())))
	replayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if replayRec := th.do(replayReq); replayRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid_grant on refresh token replay, got %d", replayRec.Code)
	}
	afterReplay, _ := th.mcpCall("/mcp", newAccess, "ping", map[string]any{})
	if afterReplay.Code != http.StatusUnauthorized {
		t.Fatalf("expected rotated access token to be revoked after refresh replay, got %d", afterReplay.Code)
	}

	// 7. /api/gateway/token + /gateway/all mount wired to internal/gateway.
	paired, err := th.state.Writer.Clients.Pair("devbox", "dev", "")
	if err != nil {
		t.Fatalf("pair devbox: %v", err)
	}
	gwTokReq := newReq(http.MethodPost, "/api/gateway/token", nil)
	gwTokReq.Header.Set("Authorization", "Bearer "+paired.Token)
	gwTokRec := th.do(gwTokReq)
	if gwTokRec.Code != http.StatusOK {
		t.Fatalf("POST /api/gateway/token status=%d body=%s", gwTokRec.Code, gwTokRec.Body.String())
	}
	var gwTokResp map[string]any
	if uerr := json.Unmarshal(gwTokRec.Body.Bytes(), &gwTokResp); uerr != nil {
		t.Fatalf("decode gateway token resp: %v", uerr)
	}
	gwToken := mustString(t, gwTokResp["token"], "gateway token")
	if gwToken == "" {
		t.Fatalf("missing gateway token: %+v", gwTokResp)
	}

	metaRec, metaResp := th.mcpCall("/gateway/all", gwToken, "tools/list", map[string]any{})
	if metaRec.Code != http.StatusOK {
		t.Fatalf("POST /gateway/all tools/list status=%d body=%s", metaRec.Code, metaRec.Body.String())
	}
	metaRes := mustMap(t, metaResp["result"], "meta result")
	metaTools := mustSlice(t, metaRes["tools"], "meta tools")
	if len(metaTools) < 4 {
		t.Fatalf("expected /gateway/all meta tools (search, describe, call, resume), got %+v", metaTools)
	}
}
