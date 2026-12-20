package hubapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/tailscale"
)

func TestAdminAPIAuthAndWriteOnlySecrets(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// 1. Unauthenticated request MUST fail with 401.
	unauthRec := th.do(newReq(http.MethodGet, "/api/admin/skills", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without CLI token, got %d", unauthRec.Code)
	}

	// 2. Wrong token MUST fail with 401.
	badReq := newReq(http.MethodGet, "/api/admin/skills", nil)
	badReq.Header.Set("Authorization", "Bearer not-a-real-token")
	if rec := th.do(badReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bogus token, got %d", rec.Code)
	}

	// 3. Valid CLI token succeeds for read + write + write-only MCP secret.
	putSkillBody := mustMarshalJSON(t, map[string]any{
		"content": "---\nname: demo-skill\ndescription: Demo skill via CLI\n---\n# Demo\n",
	})
	putReq := newReq(http.MethodPut, "/api/admin/skills/private/demo-skill", bytes.NewReader(putSkillBody))
	putReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	putRec := th.do(putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/admin/skills/private/demo-skill status=%d body=%s", putRec.Code, putRec.Body.String())
	}

	// Set an MCP keystore secret: write-only (never echoed back on PUT or GET list).
	secretCanary := "super-secret-mcp-value-never-echo-42"
	secBody := mustMarshalJSON(t, map[string]any{"value": secretCanary})
	secPutReq := newReq(http.MethodPut, "/api/admin/mcp/secrets/demo_key", bytes.NewReader(secBody))
	secPutReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	secPutRec := th.do(secPutReq)
	if secPutRec.Code != http.StatusOK || strings.Contains(secPutRec.Body.String(), secretCanary) {
		t.Fatalf("PUT /api/admin/mcp/secrets/demo_key failed or leaked secret: status=%d", secPutRec.Code)
	}

	secListReq := newReq(http.MethodGet, "/api/admin/mcp/secrets", nil)
	secListReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	secListRec := th.do(secListReq)
	if secListRec.Code != http.StatusOK || !strings.Contains(secListRec.Body.String(), "demo_key") || strings.Contains(secListRec.Body.String(), secretCanary) {
		t.Fatalf("GET /api/admin/mcp/secrets failed or leaked secret: status=%d body=%s", secListRec.Code, secListRec.Body.String())
	}

	// 4. Revoking the CLI token MUST immediately reject further requests with 401.
	removed, err := th.state.Writer.Tokens.Remove(th.cliID)
	if err != nil || !removed {
		t.Fatalf("revoke CLI token failed: removed=%v err=%v", removed, err)
	}
	revokedReq := newReq(http.MethodGet, "/api/admin/skills", nil)
	revokedReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(revokedReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revoking CLI token, got %d", rec.Code)
	}

	// 5. Read-only hub (Writer == nil) MUST refuse /api/admin/* with 403.
	roState := NewState(store.Sources{Home: th.home, Knowledge: th.knowledge}, "ro-hub", nil, nil)
	roHandler := NewRouter(roState, PasskeyOnlyAccess())
	roRec := httptest.NewRecorder()
	roReq := newReq(http.MethodGet, "/api/admin/skills", nil)
	roReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	roHandler.ServeHTTP(roRec, roReq)
	if roRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on read-only hub, got %d", roRec.Code)
	}
}

func TestTailscaleAccessPeerCredGate(t *testing.T) {
	access := TailscaleAccess([]string{testLogin}, tailscale.NewServe(testProxyUID))
	th := newTestHub(t, access)

	// Spoofed Tailscale-User-Login without tailscaled peer UID MUST be refused with 403.
	spoofReq := newReq(http.MethodGet, "/api/admin/skills", nil)
	spoofReq.Header.Set(tailscale.LoginHeader, testLogin)
	spoofReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(spoofReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed Tailscale login without peer UID, got %d", rec.Code)
	}

	// Request with matching tailscaled peer UID + allowed login succeeds.
	okReq := newReq(http.MethodGet, "/api/admin/skills", nil)
	okReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.doTailscale(okReq); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid tailscaled peer UID, got %d body=%s", rec.Code, rec.Body.String())
	}
}
