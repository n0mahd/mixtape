package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/board"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func (e *testHubEnv) doUIRequest(method, path, body string, withCookie, withCSRF bool) (int, http.Header, []byte) {
	e.t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, e.ts.URL+path, r)
	if err != nil {
		e.t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if withCookie && e.cookie != "" {
		req.Header.Set("Cookie", e.cookie)
	}
	if withCSRF && e.csrf != "" {
		req.Header.Set("X-Mixtape-CSRF", e.csrf)
		req.Header.Set("Origin", e.origin)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("Do %s %s: %v", method, path, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		e.t.Fatalf("read body %s %s: %v", method, path, readErr)
	}
	if closeErr != nil {
		e.t.Fatalf("close body %s %s: %v", method, path, closeErr)
	}
	return resp.StatusCode, resp.Header, raw
}

func TestUIAPICSRFScreenAndAuthGates(t *testing.T) {
	env := newTestHub(t)

	// 1. Unauthenticated /api/ui/csrf -> 401 sign_in_required, no-store, no compression.
	code, hdr, _ := env.doUIRequest(http.MethodGet, "/api/ui/csrf", "", false, false)
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth /api/ui/csrf, got %d", code)
	}
	if ce := hdr.Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected no compression (BREACH guard), got %q", ce)
	}
	if cc := hdr.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected Cache-Control: no-store, got %q", cc)
	}

	// 2. Unauthenticated /api/ui/screen -> 401.
	code2, _, _ := env.doUIRequest(http.MethodGet, "/api/ui/screen?path=/", "", false, false)
	if code2 != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth /api/ui/screen, got %d", code2)
	}

	// Sign in via passkey.
	env.enrolAndSignIn()

	// 3. Authenticated /api/ui/csrf -> 200 with masked CSRF & AuthState, no-store, no-compress.
	code3, hdr3, raw3 := env.doUIRequest(http.MethodGet, "/api/ui/csrf", "", true, false)
	if code3 != http.StatusOK {
		t.Fatalf("expected 200 /api/ui/csrf, got %d: %s", code3, raw3)
	}
	if ce := hdr3.Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected no compression on /api/ui/csrf, got %q", ce)
	}
	if cc := hdr3.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected Cache-Control: no-store on /api/ui/csrf, got %q", cc)
	}
	var csrfResp struct {
		CSRF string           `json:"csrf"`
		Auth coreui.AuthState `json:"auth"`
	}
	if err := json.Unmarshal(raw3, &csrfResp); err != nil {
		t.Fatalf("unmarshal csrf resp: %v", err)
	}
	if csrfResp.CSRF == "" || !csrfResp.Auth.SignedIn {
		t.Fatalf("unexpected csrf response: %+v", csrfResp)
	}
	env.csrf = csrfResp.CSRF

	// 4. Bad routes rejected with 400.
	for _, bad := range []string{"//evil.com/x", "/skills/../../etc/passwd", "javascript:alert(1)"} {
		badCode, _, _ := env.doUIRequest(http.MethodGet, "/api/ui/screen?path="+bad, "", true, false)
		if badCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad path %q, got %d", bad, badCode)
		}
	}

	// 5. Valid /api/ui/screen returns Screen JSON + X-Mixtape-CSRF header + no-compress.
	scrCode, scrHdr, rawScr := env.doUIRequest(http.MethodGet, "/api/ui/screen?path=/skills", "", true, false)
	if scrCode != http.StatusOK {
		t.Fatalf("expected 200 /api/ui/screen?path=/skills, got %d: %s", scrCode, rawScr)
	}
	if scrHdr.Get("X-Mixtape-CSRF") == "" {
		t.Fatalf("expected X-Mixtape-CSRF header on /api/ui/screen")
	}
	if ce := scrHdr.Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected no compression on /api/ui/screen, got %q", ce)
	}
	var screen coreui.Screen
	if err := json.Unmarshal(rawScr, &screen); err != nil {
		t.Fatalf("unmarshal screen: %v", err)
	}
	if screen.Title != "Skills" {
		t.Fatalf("expected Skills screen, got %q", screen.Title)
	}

	// 6. DescribeAction("unlock_edit") returns plain-English summary.
	desc := webauth.DescribeAction(webauth.ConfirmUnlockEdit, nil)
	if !strings.Contains(desc, "Unlock editing") {
		t.Fatalf("unexpected unlock_edit description: %q", desc)
	}
}

func TestUIActionCSRFEditUnlockMutationsAndSecrets(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Fetch fresh CSRF.
	_, _, rawCSRF := env.doUIRequest(http.MethodGet, "/api/ui/csrf", "", true, false)
	var cResp struct {
		CSRF string `json:"csrf"`
	}
	if err := json.Unmarshal(rawCSRF, &cResp); err != nil {
		t.Fatalf("unmarshal csrf: %v", err)
	}
	env.csrf = cResp.CSRF

	// 1. Missing CSRF -> 403.
	noCSRFCode, _, _ := env.doUIRequest(http.MethodPost, "/api/ui/action", `{"action":"lock_edit"}`, true, false)
	if noCSRFCode != http.StatusForbidden {
		t.Fatalf("expected 403 on missing CSRF, got %d", noCSRFCode)
	}

	// 2. lock_edit immediately locks verification.
	lockCode, _, rawLock := env.doUIRequest(http.MethodPost, "/api/ui/action", `{"action":"lock_edit"}`, true, true)
	if lockCode != http.StatusOK {
		t.Fatalf("expected 200 on lock_edit, got %d: %s", lockCode, rawLock)
	}
	var lockRes struct {
		OK   bool             `json:"ok"`
		Auth coreui.AuthState `json:"auth"`
	}
	if err := json.Unmarshal(rawLock, &lockRes); err != nil {
		t.Fatalf("unmarshal lockRes: %v", err)
	}
	if !lockRes.OK || lockRes.Auth.EditUnlocked {
		t.Fatalf("expected locked auth state after lock_edit, got %+v", lockRes)
	}

	// 3. While edit-locked, mutating create_skill returns 403 passkey_required.
	blockedCode, _, rawBlocked := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"create_skill","payload":{"name":"demo","home":"private","body":"---\nname: demo\n---\nHello\n"}}`,
		true, true)
	if blockedCode != http.StatusForbidden {
		t.Fatalf("expected 403 passkey_required when edit-locked, got %d: %s", blockedCode, rawBlocked)
	}
	var errRes map[string]any
	if err := json.Unmarshal(rawBlocked, &errRes); err != nil {
		t.Fatalf("unmarshal errRes: %v", err)
	}
	if errRes["error"] != "passkey_required" || errRes["action"] != webauth.ConfirmUnlockEdit {
		t.Fatalf("expected passkey_required/unlock_edit, got %+v", errRes)
	}

	// 4. board_reply works with signed-in session even while edit-locked.
	if _, err := env.state.Board.UpsertReport(board.MachineReport{
		SchemaVersion: board.SchemaVersion,
		MachineID:     "mach-1",
		MachineName:   "laptop",
		CollectedAt:   1700000000,
	}); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}
	boardCode, _, rawBoard := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"board_reply","target":"thread-1","payload":{"machine_id":"mach-1","thread_id":"thread-1","message":"Looks good!"}}`,
		true, true)
	if boardCode != http.StatusOK {
		t.Fatalf("expected 200 on board_reply while signed in, got %d: %s", boardCode, rawBoard)
	}

	// 5. Unlock editing (simulating completed passkey verification) and verify mutations.
	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok {
		t.Fatalf("expected live session key")
	}
	env.state.Writer.Auth.MarkVerified(sessKey)

	// 5a. Secret rejection on git write (create_skill with secret token).
	secRejCode, _, _ := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"create_skill","payload":{"name":"leaky","home":"private","body":"token: ghp_1234567890abcdef1234567890abcdef1234\n"}}`,
		true, true)
	if secRejCode != http.StatusConflict {
		t.Fatalf("expected 409 secret refusal on create_skill, got %d", secRejCode)
	}

	// 5b. create_skill -> save_skill -> delete_skill.
	createCode, _, rawCreate := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"create_skill","payload":{"name":"demo","home":"private","body":"---\nname: demo\ndescription: Demo\n---\nHello\n"}}`,
		true, true)
	if createCode != http.StatusOK {
		t.Fatalf("expected 200 on create_skill, got %d: %s", createCode, rawCreate)
	}

	saveCode, _, rawSave := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"save_skill","target":"private/demo","payload":{"body":"---\nname: demo\ndescription: Updated\n---\nUpdated\n"}}`,
		true, true)
	if saveCode != http.StatusOK {
		t.Fatalf("expected 200 on save_skill, got %d: %s", saveCode, rawSave)
	}

	delCode, _, rawDel := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"delete_skill","target":"private/demo"}`,
		true, true)
	if delCode != http.StatusOK {
		t.Fatalf("expected 200 on delete_skill, got %d: %s", delCode, rawDel)
	}

	// 5c. set_mcp_secret stores secret without echoing value; drop_mcp_secret removes it.
	const secretVal = "my-top-secret-api-key-987654"
	setSecCode, _, rawSetSec := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"set_mcp_secret","payload":{"name":"demo_key","value":"`+secretVal+`"}}`,
		true, true)
	if setSecCode != http.StatusOK {
		t.Fatalf("expected 200 on set_mcp_secret, got %d: %s", setSecCode, rawSetSec)
	}
	if bytes.Contains(rawSetSec, []byte(secretVal)) {
		t.Fatalf("set_mcp_secret response leaked secret value!")
	}
	if !env.state.Gateway.Keystore().Exists("demo_key") {
		t.Fatalf("expected demo_key to exist in keystore")
	}

	// Verify /api/ui/screen?path=/mcp lists demo_key name without value.
	mcpCode, _, rawMCP := env.doUIRequest(http.MethodGet, "/api/ui/screen?path=/mcp", "", true, false)
	if mcpCode != http.StatusOK {
		t.Fatalf("expected 200 /api/ui/screen?path=/mcp, got %d", mcpCode)
	}
	if !bytes.Contains(rawMCP, []byte("demo_key")) {
		t.Fatalf("expected demo_key in /mcp screen")
	}
	if bytes.Contains(rawMCP, []byte(secretVal)) {
		t.Fatalf("/mcp screen leaked secret value!")
	}

	dropSecCode, _, _ := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"drop_mcp_secret","target":"demo_key"}`,
		true, true)
	if dropSecCode != http.StatusOK {
		t.Fatalf("expected 200 on drop_mcp_secret, got %d", dropSecCode)
	}
	if env.state.Gateway.Keystore().Exists("demo_key") {
		t.Fatalf("expected demo_key removed from keystore")
	}

	// 5d. save_hook + toggle_hook.
	hookCode, _, rawHook := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"save_hook","payload":{"name":"check-fmt","description":"Check formatting","event":"pre-tool-use","script":"#!/bin/sh\necho hi\n","enabled":"true"}}`,
		true, true)
	if hookCode != http.StatusOK {
		t.Fatalf("expected 200 on save_hook, got %d: %s", hookCode, rawHook)
	}
	toggleCode, _, rawToggle := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"toggle_hook","target":"global/check-fmt","payload":{"enabled":"false"}}`,
		true, true)
	if toggleCode != http.StatusOK {
		t.Fatalf("expected 200 on toggle_hook, got %d: %s", toggleCode, rawToggle)
	}
}
