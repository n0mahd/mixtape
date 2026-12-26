package hubapi

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func TestAdminAgentsCRUDAndSecretRefusal(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Store a real secret in the keystore matching our workspace secret_key name
	// so we can prove no API or MCP tool ever reads or echoes its value.
	//nolint:gosec // G101: synthetic test-only secret value for zero-leak verification.
	realSecretVal := "sk-live-" + "SUPERSECRETKEY9999999999999999"
	if err := th.state.Gateway.Keystore().Set("openbot-api-key", mcrypto.NewSecretBytes([]byte(realSecretVal))); err != nil {
		t.Fatalf("keystore.Set: %v", err)
	}

	// 1. Refuse raw secret inside secret_key or non-backup mode.
	badSecretReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":       "openbot-1",
		"provider":   "openbot",
		"secret_key": "sk-live-" + "rawsecret1234567890abcdef",
	})))
	badSecretReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(badSecretReq); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for secret-shaped secret_key, got %d body=%s", rec.Code, rec.Body.String())
	}

	badModeReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":     "openbot-1",
		"provider": "openbot",
		"mode":     "two-way",
	})))
	badModeReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(badModeReq); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for two-way mode in Phase 1, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Connect valid workspace via POST /api/admin/agents.
	keyName := "openbot-api-key"
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":         "openbot-1",
		"provider":     "openbot",
		"display_name": "Ops OpenBot",
		"machine":      "runner-1",
		"endpoint":     "http://127.0.0.1:4123",
		"secret_key":   keyName,
		"external_id":  "ob-agent-1",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	createRec := th.do(createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/agents status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), realSecretVal) {
		t.Fatalf("response leaked keystore secret value")
	}

	wsTomlPath := filepath.Join(th.knowledge, "workspaces", "openbot-1", "workspace.toml")
	rawToml, err := os.ReadFile(wsTomlPath) //nolint:gosec // test reads temp workspace file
	if err != nil {
		t.Fatalf("read workspace.toml: %v", err)
	}
	if !strings.Contains(string(rawToml), `provider = "openbot"`) || !strings.Contains(string(rawToml), `secret_key = "openbot-api-key"`) {
		t.Fatalf("unexpected workspace.toml:\n%s", string(rawToml))
	}

	// 3. GET /api/admin/agents lists the connected workspace without secret values.
	listReq := newReq(http.MethodGet, "/api/admin/agents", nil)
	listReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	listRec := th.do(listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/agents status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), realSecretVal) {
		t.Fatalf("list leaked keystore secret value")
	}
	var listResp map[string]any
	if uErr := json.Unmarshal(listRec.Body.Bytes(), &listResp); uErr != nil {
		t.Fatalf("unmarshal list: %v", uErr)
	}
	if listResp["count"] != float64(1) {
		t.Fatalf("expected count=1, got %v", listResp["count"])
	}

	// 4. GET /api/admin/agents/openbot-1 reads config & workspace.toml.
	showReq := newReq(http.MethodGet, "/api/admin/agents/openbot-1?file=workspace.toml", nil)
	showReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	showRec := th.do(showReq)
	if showRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/agents/openbot-1 status=%d body=%s", showRec.Code, showRec.Body.String())
	}
	if strings.Contains(showRec.Body.String(), realSecretVal) {
		t.Fatalf("show leaked keystore secret value")
	}

	// 5. Dreaming admin read path observes agent_workspaces read-only.
	dreamReq := newReq(http.MethodGet, "/api/admin/dream", nil)
	dreamReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	dreamRec := th.do(dreamReq)
	if dreamRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/dream status=%d body=%s", dreamRec.Code, dreamRec.Body.String())
	}
	var dreamResp map[string]any
	if uErr := json.Unmarshal(dreamRec.Body.Bytes(), &dreamResp); uErr != nil {
		t.Fatalf("unmarshal dream: %v", uErr)
	}
	dreamWS := mustSlice(t, dreamResp["agent_workspaces"], "agent_workspaces")
	if len(dreamWS) != 1 {
		t.Fatalf("expected 1 workspace visible to Dreaming, got %d", len(dreamWS))
	}

	// 6. DELETE /api/admin/agents/openbot-1 removes folder in git + state.
	delReq := newReq(http.MethodDelete, "/api/admin/agents/openbot-1", nil)
	delReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	delRec := th.do(delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/admin/agents/openbot-1 status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "openbot-1")); !os.IsNotExist(statErr) {
		t.Fatalf("expected workspace directory removed, statErr=%v", statErr)
	}
}

func TestAPIAgentsSyncBackupReconcileTrailersConflictsAndSecrets(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Pair a machine for /api/agents/sync bearer auth.
	paired, err := th.state.Writer.Clients.Pair("openbot-host", "ops", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	machineTok := paired.Token

	// Create workspace via Admin API.
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":     "openbot-prod",
		"provider": "openbot",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create workspace: %d %s", rec.Code, rec.Body.String())
	}

	// Unauthenticated POST /api/agents/sync must fail with 401.
	unauthReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader([]byte(`{}`)))
	if rec := th.do(unauthReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without paired bearer token, got %d", rec.Code)
	}

	// 1. Initial sync with clean files + 1 secret-bearing file.
	syncPayload := AgentSyncRequest{
		Slug: "openbot-prod",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			ExternalID:        "ob-1",
			FetchedAt:         1700000100,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{
					RelPath: coreagents.InstructionsFile,
					Kind:    coreagents.FileKindInstruction,
					Content: "# OpenBot\n\nFollow runbooks.\n",
				},
				{
					RelPath: "memory/ops.md",
					Kind:    coreagents.FileKindMemory,
					Content: "# Ops\n\nCheck disk usage.\n",
				},
				{
					RelPath: "memory/secret-leak.md",
					Kind:    coreagents.FileKindMemory,
					Content: "OPENAI_API_KEY=" + "sk-proj-" + "1234567890abcdefghijklmnop\n",
				},
			},
		},
	}
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, syncPayload)))
	syncReq.Header.Set("Authorization", "Bearer "+machineTok)
	syncRec := th.do(syncReq)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("POST /api/agents/sync status=%d body=%s", syncRec.Code, syncRec.Body.String())
	}
	var res1 AgentSyncResponse
	if uErr := json.Unmarshal(syncRec.Body.Bytes(), &res1); uErr != nil {
		t.Fatalf("unmarshal sync resp: %v", uErr)
	}
	if !res1.OK || !res1.Committed || res1.Written != 2 || res1.SecretBlocked != 1 || res1.Conflicted != 0 {
		t.Fatalf("unexpected sync response: %+v", res1)
	}

	// Verify git commit carries Mixtape-Change: agent-sync and Mixtape-Agent: openbot-prod.
	commitMsg := runGitTest(t, th.knowledge, "log", "-1", "--pretty=%B")
	if !strings.Contains(commitMsg, "Mixtape-Change: agent-sync") || !strings.Contains(commitMsg, "Mixtape-Agent: openbot-prod") {
		t.Fatalf("missing expected agent sync trailers in commit:\n%s", commitMsg)
	}
	// Secret file must never be written to git.
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "openbot-prod", "memory", "secret-leak.md")); !os.IsNotExist(statErr) {
		t.Fatalf("secret-bearing file must not exist on disk")
	}

	// 2. Concurrent local + remote edit => recorded as conflict without silent overwrite.
	instrPath := filepath.Join(th.knowledge, "workspaces", "openbot-prod", coreagents.InstructionsFile)
	localHandEdit := "# OpenBot\n\nLocal hand edit that must never be overwritten.\n"
	if wErr := os.WriteFile(instrPath, []byte(localHandEdit), 0o600); wErr != nil {
		t.Fatalf("write local hand edit: %v", wErr)
	}
	runGitTest(t, th.knowledge, "add", "workspaces/openbot-prod/INSTRUCTIONS.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Owner hand-edit")

	syncPayload2 := AgentSyncRequest{
		Slug: "openbot-prod",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			ExternalID:        "ob-1",
			FetchedAt:         1700000200,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{
					RelPath: coreagents.InstructionsFile,
					Kind:    coreagents.FileKindInstruction,
					Content: "# OpenBot\n\nRemote conflicting edit.\n",
				},
				// memory/ops.md omitted in complete inventory => marked RemoteRemoved while preserving git backup.
			},
		},
	}
	syncReq2 := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, syncPayload2)))
	syncReq2.Header.Set("Authorization", "Bearer "+machineTok)
	syncRec2 := th.do(syncReq2)
	if syncRec2.Code != http.StatusOK {
		t.Fatalf("second sync status=%d body=%s", syncRec2.Code, syncRec2.Body.String())
	}
	var res2 AgentSyncResponse
	if uErr := json.Unmarshal(syncRec2.Body.Bytes(), &res2); uErr != nil {
		t.Fatalf("unmarshal sync resp 2: %v", uErr)
	}
	if res2.Conflicted != 1 || res2.Removed != 1 || res2.Written != 0 {
		t.Fatalf("expected conflicted=1 removed=1 written=0, got %+v", res2)
	}

	// Local file MUST still have owner's hand-edit intact.
	afterInstr, err := os.ReadFile(instrPath) //nolint:gosec // test reads temp workspace file
	if err != nil {
		t.Fatalf("read INSTRUCTIONS.md: %v", err)
	}
	if string(afterInstr) != localHandEdit {
		t.Fatalf("local hand-edit was silently overwritten:\n%s", string(afterInstr))
	}
	// Remote-removed file backup MUST stay intact on disk.
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "openbot-prod", "memory", "ops.md")); statErr != nil {
		t.Fatalf("local backup of remote-removed file must remain intact: %v", statErr)
	}

	// Persisted FileStateStore records conflict and RemoteRemoved.
	savedState, ok, lErr := th.state.AgentStates.Load(kernel.Slug("openbot-prod"))
	if lErr != nil || !ok {
		t.Fatalf("AgentStates.Load: ok=%v err=%v", ok, lErr)
	}
	if len(savedState.Conflicts) != 1 || savedState.Conflicts[0].RelPath != coreagents.InstructionsFile {
		t.Fatalf("expected conflict recorded in SyncState, got %+v", savedState.Conflicts)
	}
	if !savedState.Files["memory/ops.md"].RemoteRemoved {
		t.Fatalf("expected memory/ops.md marked RemoteRemoved in SyncState: %+v", savedState.Files)
	}
}

func TestCoreMCPAgentWorkspaceToolsWithOAuthReadOnlyToken(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Create workspace + sync one file.
	roKeyName := "openbot-ro-key"
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":       "openbot-ro",
		"provider":   "openbot",
		"secret_key": roKeyName,
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create workspace: %d %s", rec.Code, rec.Body.String())
	}
	keystoreVal := "sk-live-" + "NEVEREXPOSETHISSECRET1234567"
	if err := th.state.Gateway.Keystore().Set("openbot-ro-key", mcrypto.NewSecretBytes([]byte(keystoreVal))); err != nil {
		t.Fatalf("keystore.Set: %v", err)
	}

	paired, err := th.state.Writer.Clients.Pair("sync-node", "ops", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
		Slug: "openbot-ro",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{{
				RelPath: coreagents.InstructionsFile,
				Kind:    coreagents.FileKindInstruction,
				Content: "# Read Only Test\n\nAll good.\n",
			}},
		},
	})))
	syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(syncReq); rec.Code != http.StatusOK {
		t.Fatalf("sync: %d %s", rec.Code, rec.Body.String())
	}

	// Mint a real OAuth 2.1 mixtape:read token via PKCE S256 flow.
	redirectURI := "http://127.0.0.1:49155/cb"
	regRec := th.do(newReq(http.MethodPost, "/oauth/register", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"client_name":                "ReadOnly Client",
		"redirect_uris":              []string{redirectURI},
		"token_endpoint_auth_method": "none",
	}))))
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", regRec.Code, regRec.Body.String())
	}
	var regResp map[string]any
	if uErr := json.Unmarshal(regRec.Body.Bytes(), &regResp); uErr != nil {
		t.Fatalf("decode reg: %v", uErr)
	}
	clientID := mustString(t, regResp["client_id"], "client_id")

	verifier := "abcdefghijklmnopqrstuvwxyz0123456789-._~VERIFY1"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authForm := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"requested_scope":       {OAuthScopeRead},
		"scope":                 {"read"},
		"decision":              {"allow"},
		"state":                 {"st-ro"},
		"resource":              {testOrigin + "/mcp"},
		"csrf":                  {webauth.MaskCSRF(th.csrf)},
	}
	authzReq := newReq(http.MethodPost, "/oauth/authorize", bytes.NewReader([]byte(authForm.Encode())))
	authzReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authzReq.Header.Set("Cookie", th.session)
	authzReq.Header.Set("Origin", testOrigin)
	authzRec := th.do(authzReq)
	if authzRec.Code != http.StatusSeeOther {
		t.Fatalf("authorize: %d %s", authzRec.Code, authzRec.Body.String())
	}
	locURL, pErr := url.Parse(authzRec.Header().Get("Location"))
	if pErr != nil {
		t.Fatalf("parse redirect: %v", pErr)
	}
	code := locURL.Query().Get("code")
	if code == "" {
		t.Fatalf("missing auth code in redirect: %s", locURL.String())
	}

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
		"resource":      {testOrigin + "/mcp"},
	}
	tokReq := newReq(http.MethodPost, "/oauth/token", bytes.NewReader([]byte(tokForm.Encode())))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := th.do(tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp map[string]any
	if uErr := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); uErr != nil {
		t.Fatalf("decode token: %v", uErr)
	}
	roToken := mustString(t, tokResp["access_token"], "access_token")

	// 1. tools/list under mixtape:read MUST include list_agent_workspaces and read_agent_workspace.
	rec, listResp := th.mcpCall("/mcp", roToken, "tools/list", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/list: %d %s", rec.Code, rec.Body.String())
	}
	tools := mustSlice(t, mustMap(t, listResp["result"], "result")["tools"], "tools")
	foundList, foundRead := false, false
	for _, item := range tools {
		name := mustString(t, mustMap(t, item, "tool")["name"], "name")
		if name == "list_agent_workspaces" {
			foundList = true
		}
		if name == "read_agent_workspace" {
			foundRead = true
		}
	}
	if !foundList || !foundRead {
		t.Fatalf("expected agent workspace read tools under mixtape:read, got list=%v read=%v", foundList, foundRead)
	}

	// 2. Call list_agent_workspaces under mixtape:read.
	rec, callList := th.mcpCall("/mcp", roToken, "tools/call", map[string]any{
		"name":      "list_agent_workspaces",
		"arguments": map[string]any{},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("list_agent_workspaces: %d %s", rec.Code, rec.Body.String())
	}
	listText := mustString(t, mustMap(t, mustSlice(t, mustMap(t, callList["result"], "result")["content"], "content")[0], "c0")["text"], "text")
	if !strings.Contains(listText, "openbot-ro") || strings.Contains(listText, keystoreVal) {
		t.Fatalf("unexpected list_agent_workspaces output:\n%s", listText)
	}

	// 3. Call read_agent_workspace for INSTRUCTIONS.md under mixtape:read.
	rec, callRead := th.mcpCall("/mcp", roToken, "tools/call", map[string]any{
		"name": "read_agent_workspace",
		"arguments": map[string]any{
			"slug": "openbot-ro",
			"file": "INSTRUCTIONS.md",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("read_agent_workspace: %d %s", rec.Code, rec.Body.String())
	}
	readText := mustString(t, mustMap(t, mustSlice(t, mustMap(t, callRead["result"], "result")["content"], "content")[0], "c0")["text"], "text")
	if !strings.Contains(readText, "# Read Only Test") || strings.Contains(readText, keystoreVal) {
		t.Fatalf("unexpected read_agent_workspace output:\n%s", readText)
	}
}

func TestAPIAgentsSyncRejectsDisallowedLayoutPaths(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("layout-host", "ops", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":     "layout-bot",
		"provider": "openbot",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create workspace: %d %s", rec.Code, rec.Body.String())
	}

	disallowed := []string{
		"run.sh",
		"data.json",
		"other/foo.md",
		"Memory/foo.md",
		"Channels/foo.md",
		"Routines/foo.md",
		".hidden.md",
		"memory/.hidden.md",
		"memory/.dir/note.md",
		"memory/.md",
		"memory/notes.txt",
		"routines/.hidden.md",
		"routines/.md",
		"memory/d1/d2/d3/d4/d5/too-deep.md",
		"channels/d1/d2/d3/d4/d5/too-deep.md",
		"routines/d1/d2/d3/d4/d5/too-deep.md",
		"workspace.toml",
	}
	wsTomlPath := filepath.Join(th.knowledge, "workspaces", "layout-bot", coreagents.WorkspaceConfigFile)
	origToml, err := os.ReadFile(wsTomlPath) //nolint:gosec // test reads temp workspace config
	if err != nil {
		t.Fatalf("read original workspace.toml: %v", err)
	}

	for _, relPath := range disallowed {
		payload := AgentSyncRequest{
			Slug: "layout-bot",
			Snapshot: coreagents.RemoteSnapshot{
				Provider:          coreagents.ProviderOpenBot,
				CompleteInventory: true,
				Files: []coreagents.RemoteFile{{
					RelPath: relPath,
					Kind:    coreagents.FileKindMeta,
					Content: "# bad\n",
				}},
			},
		}
		req := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, payload)))
		req.Header.Set("Authorization", "Bearer "+paired.Token)
		rec := th.do(req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("disallowed path %q expected 400 Bad Request, got %d body=%s", relPath, rec.Code, rec.Body.String())
		}
		// Ensure disallowed file was never created or overwritten on disk.
		diskPath := filepath.Join(th.knowledge, "workspaces", "layout-bot", filepath.FromSlash(relPath))
		if relPath == coreagents.WorkspaceConfigFile {
			afterToml, rErr := os.ReadFile(diskPath) //nolint:gosec // test reads temp workspace config
			if rErr != nil || string(afterToml) != string(origToml) {
				t.Fatalf("workspace.toml was modified by rejected sync: err=%v", rErr)
			}
		} else if _, statErr := os.Stat(diskPath); statErr == nil {
			t.Fatalf("disallowed path %q was written to disk", relPath)
		}
	}

	// Valid Markdown layout (top-level *.md, case-insensitive .MD, and memory/channels up to depth 4) succeeds.
	allowedPayload := AgentSyncRequest{
		Slug: "layout-bot",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# ok\n"},
				{RelPath: "NOTES.MD", Kind: coreagents.FileKindMeta, Content: "# extra\n"},
				{RelPath: "memory/d1/d2/d3/d4/ok.MD", Kind: coreagents.FileKindMemory, Content: "# mem\n"},
				{RelPath: "channels/d1/d2/d3/d4/ok.md", Kind: coreagents.FileKindChannel, Content: "# chan\n"},
				{RelPath: "routines/d1/d2/d3/d4/ok.md", Kind: coreagents.FileKindRoutine, Content: "# routine\n"},
			},
		},
	}
	okReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, allowedPayload)))
	okReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(okReq); rec.Code != http.StatusOK {
		t.Fatalf("allowed Markdown layout expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAPIAgentsSyncAndDeleteConcurrentRace(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("race-host", "ops", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	for iter := range 6 {
		slug := "race-bot-" + strconv.Itoa(iter)
		createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"slug":     slug,
			"provider": "openbot",
		})))
		createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
		if rec := th.do(createReq); rec.Code != http.StatusOK {
			t.Fatalf("create %s: %d %s", slug, rec.Code, rec.Body.String())
		}

		start := make(chan struct{})
		var wg sync.WaitGroup

		for worker := range 3 {
			wg.Add(1)
			go func(wIdx int) {
				defer wg.Done()
				<-start
				payload := AgentSyncRequest{
					Slug: slug,
					Snapshot: coreagents.RemoteSnapshot{
						Provider:          coreagents.ProviderOpenBot,
						CompleteInventory: true,
						Files: []coreagents.RemoteFile{{
							RelPath: "memory/note-" + strconv.Itoa(wIdx) + ".md",
							Kind:    coreagents.FileKindMemory,
							Content: "# Note\n\nConcurrent sync payload.\n",
						}},
					},
				}
				req := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, payload)))
				req.Header.Set("Authorization", "Bearer "+paired.Token)
				rec := th.do(req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
					t.Errorf("iter %d worker %d: unexpected sync status %d body=%s", iter, wIdx, rec.Code, rec.Body.String())
				}
			}(worker)
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			delReq := newReq(http.MethodDelete, "/api/admin/agents/"+slug, nil)
			delReq.Header.Set("Authorization", "Bearer "+th.cliToken)
			rec := th.do(delReq)
			if rec.Code != http.StatusOK {
				t.Errorf("iter %d delete: expected 200, got %d body=%s", iter, rec.Code, rec.Body.String())
			}
		}()

		close(start)
		wg.Wait()

		// Workspace directory and out-of-git <slug>.json must BOTH be absent (never resurrected).
		if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", slug)); !os.IsNotExist(statErr) {
			t.Fatalf("iter %d: workspace dir still exists after concurrent sync+delete: %v", iter, statErr)
		}
		if _, exists, lErr := th.state.AgentStates.Load(kernel.Slug(slug)); lErr != nil || exists {
			t.Fatalf("iter %d: state file resurrected after delete: exists=%v err=%v", iter, exists, lErr)
		}
		stateFile := filepath.Join(th.state.AgentStates.Dir(), slug+".json")
		if _, statErr := os.Stat(stateFile); !os.IsNotExist(statErr) {
			t.Fatalf("iter %d: state file %s still on disk: %v", iter, stateFile, statErr)
		}
	}
}

func TestAPIAgentsSyncGenericStateErrors(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("err-host", "ops", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":     "err-bot",
		"provider": "openbot",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}

	// Corrupt state file so AgentStates.Load fails; response must be generic without leaking OS paths.
	statePath := filepath.Join(th.state.AgentStates.Dir(), "err-bot.json")
	if wErr := os.WriteFile(statePath, []byte("{not-json"), 0o600); wErr != nil {
		t.Fatalf("write corrupt state: %v", wErr)
	}
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
		Slug: "err-bot",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			CompleteInventory: true,
		},
	})))
	syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	rec := th.do(syncReq)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on corrupt state, got %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, th.state.AgentStates.Dir()) || strings.Contains(body, "err-bot.json") {
		t.Fatalf("error response leaked internal path/filename: %s", body)
	}
}

func TestAPIAgentsRoutinesSyncMCPReadAndSecretRefusal(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("routine-host", "ops", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":     "openbot-routines",
		"provider": "openbot",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create workspace: %d %s", rec.Code, rec.Body.String())
	}

	// Sync one clean routine + one secret-bearing routine: Hub refuses the secret routine before committing.
	syncPayload := AgentSyncRequest{
		Slug: "openbot-routines",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			ExternalID:        "ob-rt-1",
			FetchedAt:         1700000500,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{
					RelPath: "routines/daily-brief.md",
					Kind:    coreagents.FileKindRoutine,
					Content: "# Daily Brief\n\n- **Scope:** Agent\n\nSummarize overnight status.\n",
				},
				{
					RelPath: "routines/secret-routine.md",
					Kind:    coreagents.FileKindRoutine,
					Content: "# Secret Routine\n\nOPENAI_API_KEY=" + "sk-proj-" + "hubrefuse1234567890abcdef\n",
				},
			},
		},
	}
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, syncPayload)))
	syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	syncRec := th.do(syncReq)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("POST /api/agents/sync routines: %d %s", syncRec.Code, syncRec.Body.String())
	}
	var syncResp AgentSyncResponse
	if uErr := json.Unmarshal(syncRec.Body.Bytes(), &syncResp); uErr != nil {
		t.Fatalf("unmarshal sync resp: %v", uErr)
	}
	if !syncResp.OK || !syncResp.Committed || syncResp.Written != 1 || syncResp.SecretBlocked != 1 {
		t.Fatalf("unexpected routine sync response: %+v", syncResp)
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "openbot-routines", "routines", "secret-routine.md")); !os.IsNotExist(statErr) {
		t.Fatalf("secret-bearing routine file must never be written to git")
	}

	// Re-sync identical routine: workspaceViewToLocalMap must include v.Routines so it reconciles as unchanged noop.
	resyncPayload := AgentSyncRequest{
		Slug: "openbot-routines",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			ExternalID:        "ob-rt-1",
			FetchedAt:         1700000600,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{
					RelPath: "routines/daily-brief.md",
					Kind:    coreagents.FileKindRoutine,
					Content: "# Daily Brief\n\n- **Scope:** Agent\n\nSummarize overnight status.\n",
				},
			},
		},
	}
	resyncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, resyncPayload)))
	resyncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	resyncRec := th.do(resyncReq)
	if resyncRec.Code != http.StatusOK {
		t.Fatalf("second routine sync: %d %s", resyncRec.Code, resyncRec.Body.String())
	}
	var resyncResp AgentSyncResponse
	if uErr := json.Unmarshal(resyncRec.Body.Bytes(), &resyncResp); uErr != nil {
		t.Fatalf("unmarshal resync resp: %v", uErr)
	}
	if resyncResp.Committed || resyncResp.Written != 0 || resyncResp.Skipped != 1 {
		t.Fatalf("expected noop on identical routine re-sync, got %+v", resyncResp)
	}

	// list_agent_workspaces counts routines/daily-brief.md in file_count.
	listOut := th.state.toolListAgentWorkspaces(map[string]any{})
	if !listOut.OK {
		t.Fatalf("toolListAgentWorkspaces error: %+v", listOut)
	}
	listData := mustMap(t, listOut.Value, "listData")
	workspaces, okWS := listData["workspaces"].([]map[string]any)
	if !okWS || len(workspaces) != 1 {
		t.Fatalf("expected 1 workspace, got %#v", listData["workspaces"])
	}
	if workspaces[0]["file_count"] != 1 {
		t.Fatalf("expected file_count=1 including routine file, got %v", workspaces[0]["file_count"])
	}

	// read_agent_workspace lists and returns routines/daily-brief.md with kind="routine".
	readOut := th.state.toolReadAgentWorkspace(map[string]any{
		"slug": "openbot-routines",
		"file": "routines/daily-brief.md",
	})
	if !readOut.OK {
		t.Fatalf("toolReadAgentWorkspace error: %+v", readOut)
	}
	readData := mustMap(t, readOut.Value, "readData")
	if readData["file"] != "routines/daily-brief.md" || readData["kind"] != string(coreagents.FileKindRoutine) {
		t.Fatalf("unexpected read_agent_workspace file/kind: %+v", readData)
	}
	if content := mustString(t, readData["content"], "content"); !strings.Contains(content, "Summarize overnight status.") {
		t.Fatalf("unexpected routine content: %q", content)
	}
}

func TestPhase2DiscoveryProbeBatchConnectAndRemoteSync(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// 1. Report discovered agents from a paired machine (including a secret-shaped display_name to verify sanitization).
	paired, err := th.state.Writer.Clients.Pair("box-a", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	rep := catalog.Report{
		AgentsDiscovered: []coreagents.DiscoveredAgent{
			{
				Provider:      coreagents.ProviderGrokBot,
				ExternalID:    "default",
				DisplayName:   "Grok Local",
				SuggestedSlug: "grok-local",
				Machine:       "box-a",
				NotesCount:    3,
			},
			{
				Provider:      coreagents.ProviderMuse,
				ExternalID:    "muse-1",
				DisplayName:   "sk-live-" + "RAWSECRETVALUE1234567890ABCD",
				SuggestedSlug: "muse-local",
				Machine:       "box-a",
				SkillsCount:   2,
			},
		},
	}
	if _, recErr := th.state.Writer.Clients.Record(paired.ID, &rep, ClientBuild{}); recErr != nil {
		t.Fatalf("Record report: %v", recErr)
	}

	discReq := newReq(http.MethodGet, "/api/admin/agents/discovered", nil)
	discReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	discRec := th.do(discReq)
	if discRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/agents/discovered status=%d body=%s", discRec.Code, discRec.Body.String())
	}
	if strings.Contains(discRec.Body.String(), "RAWSECRETVALUE") {
		t.Fatalf("discovered agents leaked secret-shaped string: %s", discRec.Body.String())
	}
	var discResp map[string]any
	if uErr := json.Unmarshal(discRec.Body.Bytes(), &discResp); uErr != nil {
		t.Fatalf("unmarshal discovered: %v", uErr)
	}
	if discResp["count"] != float64(2) {
		t.Fatalf("expected 2 discovered agents, got %v", discResp["count"])
	}

	// Core MCP list_discovered_agents (read-only) returns the same unimported list.
	mcpDisc := th.state.toolListDiscoveredAgents(map[string]any{"provider": "grokbot"})
	if !mcpDisc.OK {
		t.Fatalf("toolListDiscoveredAgents failed: %+v", mcpDisc)
	}
	if m := mustMap(t, mcpDisc.Value, "mcpDisc"); m["count"] != 1 {
		t.Fatalf("expected 1 grokbot discovered via MCP, got %+v", m)
	}

	// 2. Remote probe with write-only secret_value stored into keystore (never echoed) + remote sync.
	//nolint:gosec // G101: synthetic test token for probe/sync zero-leak verification.
	probeToken := "remote-probe-" + "SUPERSECRETTOKEN987654321"
	var sawProbeAuth, sawSnapAuth string
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/agents":
			sawProbeAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			if _, wErr := w.Write([]byte(`{"agents":[{"id":"rem-1","name":"Remote Ops","notes_count":2,"can_push":true}]}`)); wErr != nil {
				t.Errorf("write agents: %v", wErr)
			}
		case "/v1/agents/rem-1/snapshot":
			sawSnapAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			if _, wErr := w.Write([]byte(`{"provider":"openbot","external_id":"rem-1","complete_inventory":true,"files":[{"rel_path":"INSTRUCTIONS.md","content":"# Remote Ops\n\nRun checks.\n","remote_rev":"rev-1"}]}`)); wErr != nil {
				t.Errorf("write snapshot: %v", wErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteSrv.Close()

	// Refuse metadata SSRF on probe.
	ssrfReq := newReq(http.MethodPost, "/api/admin/agents/probe", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"endpoint": "http://169.254.169.254",
	})))
	ssrfReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(ssrfReq); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on metadata probe, got %d body=%s", rec.Code, rec.Body.String())
	}

	probeKeyName := "remote-ops-key"
	probeReq := newReq(http.MethodPost, "/api/admin/agents/probe", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"provider":     "openbot",
		"endpoint":     remoteSrv.URL,
		"secret_key":   probeKeyName,
		"secret_value": probeToken,
	})))
	probeReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	probeRec := th.do(probeReq)
	if probeRec.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/agents/probe status=%d body=%s", probeRec.Code, probeRec.Body.String())
	}
	if strings.Contains(probeRec.Body.String(), probeToken) {
		t.Fatalf("probe response leaked write-only secret_value")
	}
	if sawProbeAuth != "Bearer "+probeToken {
		t.Fatalf("remote server did not receive Bearer token, got %q", sawProbeAuth)
	}

	// 3. Batch-connect 2 agents in ONE git commit (1 local discovered + 1 remote with sync_now).
	commitsBefore := runGitTest(t, th.knowledge, "rev-list", "--count", "HEAD")
	batchReq := newReq(http.MethodPost, "/api/admin/agents/batch-connect", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"sync_now": true,
		"agents": []map[string]any{
			{
				"provider":     "grokbot",
				"display_name": "Grok Local",
				"machine":      "box-a",
				"external_id":  "default",
			},
			{
				"provider":     "openbot",
				"display_name": "Remote Ops",
				"endpoint":     remoteSrv.URL,
				"secret_key":   probeKeyName,
				"external_id":  "rem-1",
			},
		},
	})))
	batchReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	batchRec := th.do(batchReq)
	if batchRec.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/agents/batch-connect status=%d body=%s", batchRec.Code, batchRec.Body.String())
	}
	if sawSnapAuth != "Bearer "+probeToken {
		t.Fatalf("sync_now remote fetch did not send keystore Bearer token, got %q", sawSnapAuth)
	}
	// Verify batch-connect itself created 1 connect commit (+ 1 agent-sync commit from sync_now = +2 total).
	beforeN, err := strconv.Atoi(commitsBefore)
	if err != nil {
		t.Fatalf("parse commitsBefore: %v", err)
	}
	afterN, err := strconv.Atoi(runGitTest(t, th.knowledge, "rev-list", "--count", "HEAD"))
	if err != nil {
		t.Fatalf("parse commitsAfter: %v", err)
	}
	if afterN != beforeN+2 {
		t.Fatalf("expected 1 batch-connect commit + 1 remote-sync commit (delta=2), got before=%d after=%d", beforeN, afterN)
	}

	// Connected grok-local is now subtracted from GET /api/admin/agents/discovered (leaving only muse-local).
	discRec2 := th.do(discReq)
	var discResp2 map[string]any
	if uErr := json.Unmarshal(discRec2.Body.Bytes(), &discResp2); uErr != nil {
		t.Fatalf("unmarshal discovered2: %v", uErr)
	}
	if discResp2["count"] != float64(1) {
		t.Fatalf("expected 1 remaining unimported discovered agent, got %v body=%s", discResp2["count"], discRec2.Body.String())
	}

	// Direct POST /api/admin/agents/remote-ops/sync-remote succeeds as a clean noop.
	syncRemReq := newReq(http.MethodPost, "/api/admin/agents/remote-ops/sync-remote", nil)
	syncRemReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	syncRemRec := th.do(syncRemReq)
	if syncRemRec.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/agents/remote-ops/sync-remote status=%d body=%s", syncRemRec.Code, syncRemRec.Body.String())
	}
}

func TestPhase2MigrationBundleZipAndCompensatingUndo(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Create and populate source workspace via Admin + Sync APIs.
	paired, err := th.state.Writer.Clients.Pair("mig-host", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":         "src-bot",
		"provider":     "openbot",
		"display_name": "Source Bot",
		"machine":      "mig-host",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create src-bot: %d %s", rec.Code, rec.Body.String())
	}
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
		Slug: "src-bot",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			ExternalID:        "src-1",
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Source Instructions\n\nBe thorough.\n"},
				{RelPath: "memory/notes.md", Kind: coreagents.FileKindMemory, Content: "# Notes\n\nRemember staging.\n"},
				{RelPath: "routines/check.md", Kind: coreagents.FileKindRoutine, Content: "# Nightly Check\n\nRun checks nightly.\n"},
			},
		},
	})))
	syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(syncReq); rec.Code != http.StatusOK {
		t.Fatalf("sync src-bot: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Portable bundle zip download + strict headers + determinism.
	zipReq1 := newReq(http.MethodGet, "/api/admin/agents/src-bot/bundle.zip", nil)
	zipReq1.Header.Set("Authorization", "Bearer "+th.cliToken)
	zipRec1 := th.do(zipReq1)
	if zipRec1.Code != http.StatusOK {
		t.Fatalf("bundle.zip status=%d body=%s", zipRec1.Code, zipRec1.Body.String())
	}
	if ct := zipRec1.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected Content-Type application/zip, got %q", ct)
	}
	if cd := zipRec1.Header().Get("Content-Disposition"); cd != `attachment; filename="src-bot-bundle.zip"` {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	if xcto := zipRec1.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("expected nosniff header, got %q", xcto)
	}
	if cc := zipRec1.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control no-store, got %q", cc)
	}
	zr, zErr := zip.NewReader(bytes.NewReader(zipRec1.Body.Bytes()), int64(zipRec1.Body.Len()))
	if zErr != nil {
		t.Fatalf("open bundle zip: %v", zErr)
	}
	if len(zr.File) < 4 {
		t.Fatalf("expected manifest.json + 3 workspace files in bundle, got %d", len(zr.File))
	}
	zipRec2 := th.do(zipReq1)
	if !bytes.Equal(zipRec1.Body.Bytes(), zipRec2.Body.Bytes()) {
		t.Fatalf("bundle.zip is not byte-for-byte deterministic")
	}

	// 2. Preview migration via Admin API and Core MCP preview_agent_migration.
	prevBody := map[string]any{
		"target": map[string]any{"kind": "muse", "slug": "dst-muse"},
		"mode":   "move",
	}
	prevReq := newReq(http.MethodPost, "/api/admin/agents/src-bot/migrate/preview", bytes.NewReader(mustMarshalJSON(t, prevBody)))
	prevReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	prevRec := th.do(prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("migrate/preview status=%d body=%s", prevRec.Code, prevRec.Body.String())
	}
	var prevResp map[string]any
	if uErr := json.Unmarshal(prevRec.Body.Bytes(), &prevResp); uErr != nil {
		t.Fatalf("unmarshal preview: %v", uErr)
	}
	planHash := mustString(t, prevResp["plan_hash"], "plan_hash")

	mcpPrev := th.state.toolPreviewAgentMigration(map[string]any{
		"slug":        "src-bot",
		"target":      "muse",
		"target_slug": "dst-muse",
		"mode":        "move",
	})
	if !mcpPrev.OK {
		t.Fatalf("toolPreviewAgentMigration failed: %+v", mcpPrev)
	}
	if mustString(t, mustMap(t, mcpPrev.Value, "mcpPrev")["plan_hash"], "mcp plan_hash") != planHash {
		t.Fatalf("Core MCP preview_agent_migration plan_hash diverged from HTTP preview")
	}

	// 3. Execute MigrationMove -> commits dst-muse (0644), pauses src-bot without deleting backup files, records LastMigrationUndoSHA.
	headBeforeMig := runGitTest(t, th.knowledge, "rev-parse", "HEAD")
	execReq := newReq(http.MethodPost, "/api/admin/agents/src-bot/migrate", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target":    map[string]any{"kind": "muse", "slug": "dst-muse"},
		"mode":      "move",
		"plan_hash": planHash,
	})))
	execReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	execRec := th.do(execReq)
	if execRec.Code != http.StatusOK {
		t.Fatalf("migrate execute status=%d body=%s", execRec.Code, execRec.Body.String())
	}
	dstInstrPath := filepath.Join(th.knowledge, "workspaces", "dst-muse", "INSTRUCTIONS.md")
	dstInfo, statErr := os.Stat(dstInstrPath)
	if statErr != nil {
		t.Fatalf("expected migrated dst-muse/INSTRUCTIONS.md: %v", statErr)
	}
	if dstInfo.Mode().Perm()&0o111 != 0 {
		t.Fatalf("migrated file must be non-executable 0644, got mode %o", dstInfo.Mode().Perm())
	}
	// Source backup files MUST remain intact, with workspace.toml marked paused = true.
	if _, srcStatErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "src-bot", "INSTRUCTIONS.md")); srcStatErr != nil {
		t.Fatalf("MigrationMove must NOT delete source backup files: %v", srcStatErr)
	}
	srcTomlBytes, readSrcErr := os.ReadFile(filepath.Join(th.knowledge, "workspaces", "src-bot", "workspace.toml")) //nolint:gosec // test reads temp workspace
	if readSrcErr != nil {
		t.Fatalf("read source workspace.toml: %v", readSrcErr)
	}
	if !strings.Contains(string(srcTomlBytes), "paused = true") || !strings.Contains(string(srcTomlBytes), `migrated_to = "muse:dst-muse"`) {
		t.Fatalf("expected paused=true and migrated_to in source workspace.toml, got:\n%s", string(srcTomlBytes))
	}
	stAfterMig, hasSt, loadStErr := th.state.AgentStates.Load("src-bot")
	if loadStErr != nil || !hasSt || stAfterMig.LastMigrationUndoSHA != headBeforeMig {
		t.Fatalf("expected LastMigrationUndoSHA=%s in state, got %+v (err=%v)", headBeforeMig, stAfterMig, loadStErr)
	}

	// 4. Undo migration -> compensating git commit (history advances, never git reset --hard!), restores src-bot & removes dst-muse.
	commitsAfterMig, err := strconv.Atoi(runGitTest(t, th.knowledge, "rev-list", "--count", "HEAD"))
	if err != nil {
		t.Fatalf("parse commitsAfterMig: %v", err)
	}
	undoReq := newReq(http.MethodPost, "/api/admin/agents/src-bot/migrate/undo", nil)
	undoReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	undoRec := th.do(undoReq)
	if undoRec.Code != http.StatusOK {
		t.Fatalf("migrate/undo status=%d body=%s", undoRec.Code, undoRec.Body.String())
	}
	commitsAfterUndo, err := strconv.Atoi(runGitTest(t, th.knowledge, "rev-list", "--count", "HEAD"))
	if err != nil {
		t.Fatalf("parse commitsAfterUndo: %v", err)
	}
	if commitsAfterUndo != commitsAfterMig+1 {
		t.Fatalf("undo must create a compensating commit (expected %d commits, got %d)", commitsAfterMig+1, commitsAfterUndo)
	}
	if _, err := os.Stat(dstInstrPath); !os.IsNotExist(err) {
		t.Fatalf("expected dst-muse/INSTRUCTIONS.md removed by compensating undo, err=%v", err)
	}
	srcTomlAfterUndo, readUndoErr := os.ReadFile(filepath.Join(th.knowledge, "workspaces", "src-bot", "workspace.toml")) //nolint:gosec // test reads temp workspace
	if readUndoErr != nil {
		t.Fatalf("read restored workspace.toml: %v", readUndoErr)
	}
	if strings.Contains(string(srcTomlAfterUndo), "paused = true") {
		t.Fatalf("expected source workspace.toml restored to non-paused state, got:\n%s", string(srcTomlAfterUndo))
	}
}

func TestPhase2TwoWayModeTrustAsymmetryConflictsPushAndMachineQueueIsolation(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Pair two distinct machines to prove strict machine isolation on push queue.
	pairedA, err := th.state.Writer.Clients.Pair("machine-a", "dev", "")
	if err != nil {
		t.Fatalf("pair A: %v", err)
	}
	pairedB, err := th.state.Writer.Clients.Pair("machine-b", "dev", "")
	if err != nil {
		t.Fatalf("pair B: %v", err)
	}

	// Create local-collector GrokBot workspace on machine-a.
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":     "grok-a",
		"provider": "grokbot",
		"machine":  "machine-a",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create grok-a: %d %s", rec.Code, rec.Body.String())
	}

	// Sync initial file from machine-a, then hand-edit locally so a push item is produced.
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
		Slug: "grok-a",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderGrokBot,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Initial\n"},
			},
		},
	})))
	syncReq.Header.Set("Authorization", "Bearer "+pairedA.Token)
	if rec := th.do(syncReq); rec.Code != http.StatusOK {
		t.Fatalf("initial sync: %d %s", rec.Code, rec.Body.String())
	}

	// Seed a conflict so we test conflict resolution before pushing.
	st, _, loadErr := th.state.AgentStates.Load("grok-a")
	if loadErr != nil {
		t.Fatalf("load grok-a state: %v", loadErr)
	}
	st.Conflicts = []coreagents.Conflict{{
		RelPath:      "INSTRUCTIONS.md",
		BaseSHA256:   coreagents.ContentSHA256("# Initial\n"),
		LocalSHA256:  coreagents.ContentSHA256("# Updated locally\n"),
		RemoteSHA256: coreagents.ContentSHA256("# Initial\n"),
		DetectedAt:   1700000900,
		Reason:       "both changed",
	}}
	if err := th.state.AgentStates.Save(st); err != nil {
		t.Fatalf("save conflict state: %v", err)
	}

	// Update local file on disk.
	instrPath := filepath.Join(th.knowledge, "workspaces", "grok-a", "INSTRUCTIONS.md")
	if err := os.WriteFile(instrPath, []byte("# Updated locally\n"), 0o600); err != nil {
		t.Fatalf("write local update: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "workspaces/grok-a/INSTRUCTIONS.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Edit grok-a instructions")

	// 1. Trust asymmetry on /mode: CLI token CANNOT upgrade backup -> two-way (403 needs_passkey).
	cliUpgrade := newReq(http.MethodPost, "/api/admin/agents/grok-a/mode", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"mode":    "two-way",
		"confirm": true,
	})))
	cliUpgrade.Header.Set("Authorization", "Bearer "+th.cliToken)
	cliUpgradeRec := th.do(cliUpgrade)
	if cliUpgradeRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for CLI upgrade to two-way, got %d body=%s", cliUpgradeRec.Code, cliUpgradeRec.Body.String())
	}

	// Owner passkey session + CSRF without confirm=true -> 400.
	maskedCSRF := webauth.MaskCSRF(th.csrf)
	noConfirm := newReq(http.MethodPost, "/api/admin/agents/grok-a/mode", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"mode": "two-way",
	})))
	noConfirm.Header.Set("Cookie", th.session)
	noConfirm.Header.Set("Origin", testOrigin)
	noConfirm.Header.Set("X-Mixtape-CSRF", maskedCSRF)
	if rec := th.do(noConfirm); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without confirm=true, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Owner passkey session + CSRF + confirm=true (verified passkey session) -> 200!
	ownerUpgrade := newReq(http.MethodPost, "/api/admin/agents/grok-a/mode", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"mode":    "two-way",
		"confirm": true,
	})))
	ownerUpgrade.Header.Set("Cookie", th.session)
	ownerUpgrade.Header.Set("Origin", testOrigin)
	ownerUpgrade.Header.Set("X-Mixtape-CSRF", maskedCSRF)
	if rec := th.do(ownerUpgrade); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for passkey owner upgrade, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Push preview shows conflict blocking execution; resolve conflict via /conflicts/resolve.
	prevReq := newReq(http.MethodPost, "/api/admin/agents/grok-a/push/preview", nil)
	prevReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	prevRec := th.do(prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("push/preview status=%d body=%s", prevRec.Code, prevRec.Body.String())
	}
	var prev1 map[string]any
	if uErr := json.Unmarshal(prevRec.Body.Bytes(), &prev1); uErr != nil {
		t.Fatalf("unmarshal prev1: %v", uErr)
	}
	if prev1["can_execute"] != false || prev1["has_conflicts"] != true {
		t.Fatalf("expected conflict to block push preview: %+v", prev1)
	}

	resReq := newReq(http.MethodPost, "/api/admin/agents/grok-a/conflicts/resolve", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"rel_path": "INSTRUCTIONS.md",
		"choice":   "keep-local",
	})))
	resReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(resReq); rec.Code != http.StatusOK {
		t.Fatalf("conflicts/resolve status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Re-preview after resolving conflict -> can_execute=true + PlanHash.
	prevRec2 := th.do(prevReq)
	var prev2 map[string]any
	if uErr := json.Unmarshal(prevRec2.Body.Bytes(), &prev2); uErr != nil {
		t.Fatalf("unmarshal prev2: %v", uErr)
	}
	if prev2["can_execute"] != true {
		t.Fatalf("expected can_execute=true after conflict resolved, got %+v", prev2)
	}
	planHash := mustString(t, prev2["plan_hash"], "plan_hash")

	// Wrong plan_hash refused with 409 (TOCTOU guard).
	badPushReq := newReq(http.MethodPost, "/api/admin/agents/grok-a/push", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"plan_hash": "0000000000000000000000000000000000000000000000000000000000000000",
	})))
	badPushReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(badPushReq); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale plan_hash, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Matching plan_hash queues push payload (0600, TTL 15 min) for machine-a.
	pushReq := newReq(http.MethodPost, "/api/admin/agents/grok-a/push", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"plan_hash": planHash,
	})))
	pushReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	pushRec := th.do(pushReq)
	if pushRec.Code != http.StatusOK {
		t.Fatalf("push execute status=%d body=%s", pushRec.Code, pushRec.Body.String())
	}
	var pushResp map[string]any
	if uErr := json.Unmarshal(pushRec.Body.Bytes(), &pushResp); uErr != nil {
		t.Fatalf("unmarshal pushResp: %v", uErr)
	}
	pushID := mustString(t, pushResp["push_id"], "push_id")

	// Verify queued file permissions are 0600.
	qPath := filepath.Join(th.stateDir, "agents", "push-queue", pushID+".json")
	qInfo, qStatErr := os.Stat(qPath)
	if qStatErr != nil {
		t.Fatalf("stat queued push file: %v", qStatErr)
	}
	if qInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 push queue file, got %o", qInfo.Mode().Perm())
	}

	// 3. Machine B MUST NOT see or ACK Machine A's pending push!
	pollB := newReq(http.MethodGet, "/api/agents/pending-pushes", nil)
	pollB.Header.Set("Authorization", "Bearer "+pairedB.Token)
	pollBRec := th.do(pollB)
	if pollBRec.Code != http.StatusOK {
		t.Fatalf("poll B status=%d body=%s", pollBRec.Code, pollBRec.Body.String())
	}
	var pollBResp map[string]any
	if uErr := json.Unmarshal(pollBRec.Body.Bytes(), &pollBResp); uErr != nil {
		t.Fatalf("unmarshal pollB: %v", uErr)
	}
	if len(mustSlice(t, pollBResp["pushes"], "B pushes")) != 0 {
		t.Fatalf("machine-b must see 0 pushes for machine-a, got %+v", pollBResp)
	}

	ackB := newReq(http.MethodPost, "/api/agents/push-ack", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"push_id": pushID,
		"ok":      true,
	})))
	ackB.Header.Set("Authorization", "Bearer "+pairedB.Token)
	if rec := th.do(ackB); rec.Code != http.StatusNotFound {
		t.Fatalf("machine-b must get 404 when attempting to ACK machine-a push, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Machine A sees and ACKs its push cleanly.
	pollA := newReq(http.MethodGet, "/api/agents/pending-pushes", nil)
	pollA.Header.Set("Authorization", "Bearer "+pairedA.Token)
	pollARec := th.do(pollA)
	var pollAResp map[string]any
	if uErr := json.Unmarshal(pollARec.Body.Bytes(), &pollAResp); uErr != nil {
		t.Fatalf("unmarshal pollA: %v", uErr)
	}
	if len(mustSlice(t, pollAResp["pushes"], "A pushes")) != 1 {
		t.Fatalf("machine-a expected 1 pending push, got %+v", pollAResp)
	}

	ackA := newReq(http.MethodPost, "/api/agents/push-ack", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"push_id": pushID,
		"ok":      true,
	})))
	ackA.Header.Set("Authorization", "Bearer "+pairedA.Token)
	if rec := th.do(ackA); rec.Code != http.StatusOK {
		t.Fatalf("machine-a push-ack status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(qPath); !os.IsNotExist(err) {
		t.Fatalf("expected queued push file deleted after ACK, err=%v", err)
	}

	// 4. Trust asymmetry downgrade: CLI token CAN downgrade two-way -> backup immediately!
	cliDowngrade := newReq(http.MethodPost, "/api/admin/agents/grok-a/mode", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"mode": "backup",
	})))
	cliDowngrade.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(cliDowngrade); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for CLI downgrade to backup, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Unauthenticated malformed request to /mode must return 401 (auth checked BEFORE body decode).
	unauthBadMode := newReq(http.MethodPost, "/api/admin/agents/grok-a/mode", bytes.NewReader([]byte(`{not-valid-json`)))
	if rec := th.do(unauthBadMode); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated malformed /mode request, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Strict once-only concurrent ACK handling on /api/agents/push-ack: one 200 and one 404.
	ackNow := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	if err := th.state.saveQueuedAgentPush(QueuedAgentPush{
		ID:        "0123456789abcdef0123456789abcdef",
		Slug:      "grok-a",
		Provider:  coreagents.ProviderGrokBot,
		Machine:   "machine-a",
		CreatedAt: ackNow,
		ExpiresAt: ackNow + agentPushQueueTTLSecs,
		Files:     []coreagents.RemoteFile{{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Race ACK\n"}},
	}, ackNow); err != nil {
		t.Fatalf("saveQueuedAgentPush: %v", err)
	}
	ackStart := make(chan struct{})
	var ackWG sync.WaitGroup
	codes := make([]int, 2)
	for i := range 2 {
		ackWG.Add(1)
		go func(idx int) {
			defer ackWG.Done()
			<-ackStart
			req := newReq(http.MethodPost, "/api/agents/push-ack", bytes.NewReader(mustMarshalJSON(t, map[string]any{
				"push_id": "0123456789abcdef0123456789abcdef",
				"ok":      true,
			})))
			req.Header.Set("Authorization", "Bearer "+pairedA.Token)
			codes[idx] = th.do(req).Code
		}(i)
	}
	close(ackStart)
	ackWG.Wait()
	okCount, notFoundCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			okCount++
		case http.StatusNotFound:
			notFoundCount++
		}
	}
	if okCount != 1 || notFoundCount != 1 {
		t.Fatalf("expected strictly one 200 and one 404 on concurrent push-ack, got %v", codes)
	}
}

func TestProbeDoesNotMutateKeystoreOnFailure(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Seed an existing keystore entry to verify failed probes NEVER overwrite it.
	//nolint:gosec // G101: synthetic test-only credential for keystore isolation test.
	existingVal := "existing-good-" + "SECRETVALUE123456789"
	const existingKey = "existing-probe-key"
	if err := th.state.Gateway.Keystore().Set(existingKey, mcrypto.NewSecretBytes([]byte(existingVal))); err != nil {
		t.Fatalf("seed keystore: %v", err)
	}

	assertKeyValue := func(key, want string) {
		t.Helper()
		sb, found, err := th.state.Gateway.Keystore().Get(key)
		if err != nil {
			t.Fatalf("keystore.Get(%q): %v", key, err)
		}
		if !found || sb == nil {
			t.Fatalf("expected keystore key %q to exist", key)
		}
		defer sb.Zero()
		if string(sb.Bytes()) != want {
			t.Fatalf("keystore key %q mutated: got %q, want %q", key, string(sb.Bytes()), want)
		}
	}
	assertKeyAbsent := func(key string) {
		t.Helper()
		sb, found, err := th.state.Gateway.Keystore().Get(key)
		if err != nil {
			t.Fatalf("keystore.Get(%q): %v", key, err)
		}
		if found {
			if sb != nil {
				sb.Zero()
			}
			t.Fatalf("keystore key %q must NOT exist after failed probe", key)
		}
	}

	// 1. Whitespace-only secret_value -> 400 and keystore untouched.
	wsReq := newReq(http.MethodPost, "/api/admin/agents/probe", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"endpoint":     "http://127.0.0.1:9999",
		"secret_key":   existingKey,
		"secret_value": "   \t\n  ",
	})))
	wsReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(wsReq); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for whitespace-only secret_value, got %d body=%s", rec.Code, rec.Body.String())
	}
	assertKeyValue(existingKey, existingVal)

	// 2. SSRF blocked IP -> 400, never creates new key or overwrites existing key.
	for _, keyName := range []string{"ssrf-new-key", existingKey} {
		req := newReq(http.MethodPost, "/api/admin/agents/probe", bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"endpoint":     "http://169.254.169.254",
			"secret_key":   keyName,
			"secret_value": "attacker-token-value",
		})))
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		if rec := th.do(req); rec.Code != http.StatusBadRequest {
			t.Fatalf("SSRF probe (%s): expected 400, got %d body=%s", keyName, rec.Code, rec.Body.String())
		}
	}
	assertKeyAbsent("ssrf-new-key")
	assertKeyValue(existingKey, existingVal)

	// 3. Redirect refusal -> 400, keystore untouched.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/steal", http.StatusFound)
	}))
	defer redirSrv.Close()
	for _, keyName := range []string{"redir-new-key", existingKey} {
		req := newReq(http.MethodPost, "/api/admin/agents/probe", bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"endpoint":     redirSrv.URL,
			"secret_key":   keyName,
			"secret_value": "redirect-token-value",
		})))
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		if rec := th.do(req); rec.Code != http.StatusBadRequest {
			t.Fatalf("redirect probe (%s): expected 400, got %d body=%s", keyName, rec.Code, rec.Body.String())
		}
	}
	assertKeyAbsent("redir-new-key")
	assertKeyValue(existingKey, existingVal)

	// 4. Remote 401 and 502 -> 502, keystore untouched.
	for _, code := range []int{http.StatusUnauthorized, http.StatusBadGateway} {
		errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		}))
		newKey := "fail-" + strconv.Itoa(code) + "-key"
		for _, keyName := range []string{newKey, existingKey} {
			req := newReq(http.MethodPost, "/api/admin/agents/probe", bytes.NewReader(mustMarshalJSON(t, map[string]any{
				"endpoint":     errSrv.URL,
				"secret_key":   keyName,
				"secret_value": "bad-remote-token",
			})))
			req.Header.Set("Authorization", "Bearer "+th.cliToken)
			if rec := th.do(req); rec.Code != http.StatusBadGateway {
				errSrv.Close()
				t.Fatalf("HTTP %d probe (%s): expected 502, got %d body=%s", code, keyName, rec.Code, rec.Body.String())
			}
		}
		errSrv.Close()
		assertKeyAbsent(newKey)
		assertKeyValue(existingKey, existingVal)
	}

	// 5. Successful probe persists secret ONLY after Discover succeeds.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/agents" && r.Header.Get("Authorization") == "Bearer fresh-valid-token" {
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"agents":[{"id":"ok-1","name":"OK Agent"}]}`)); err != nil {
				t.Errorf("write ok agents: %v", err)
			}
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer okSrv.Close()

	okReq := newReq(http.MethodPost, "/api/admin/agents/probe", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"endpoint":     okSrv.URL,
		"secret_key":   "saved-after-ok-key",
		"secret_value": "  fresh-valid-token  ",
	})))
	okReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	okRec := th.do(okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("successful probe expected 200, got %d body=%s", okRec.Code, okRec.Body.String())
	}
	assertKeyValue("saved-after-ok-key", "fresh-valid-token")
}

func TestWipeableJSONSecretUnmarshalAndClear(t *testing.T) {
	// Standard JSON escapes, BMP unicode, and UTF-16 surrogate pair (rocket U+1F680).
	var s wipeableJSONSecret
	input := []byte(`"a\"b\\c\/d\be\ff\ng\rh\ti\u0041\u00e9\uD83D\uDE80"`)
	if err := s.UnmarshalJSON(input); err != nil {
		t.Fatalf("UnmarshalJSON valid escapes: %v", err)
	}
	want := "a\"b\\c/d\be\ff\ng\rh\tiAé🚀"
	if string(s.Bytes()) != want {
		t.Fatalf("decoded bytes = %q, want %q", string(s.Bytes()), want)
	}
	if s.String() != "[REDACTED]" || s.GoString() != "wipeableJSONSecret([REDACTED])" {
		t.Fatalf("unexpected redaction strings: %q / %q", s.String(), s.GoString())
	}

	// Verify Clear zeroes the underlying byte slice.
	backing := s.Bytes()
	s.Clear()
	if s.Len() != 0 || s.Bytes() != nil {
		t.Fatalf("expected cleared secret")
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("backing byte %d not zeroed after Clear(): %d", i, b)
		}
	}

	// Lone high surrogate decodes as U+FFFD without panic or string conversion.
	if err := s.UnmarshalJSON([]byte(`"\uD800x"`)); err != nil {
		t.Fatalf("lone high surrogate: %v", err)
	}
	if string(s.Bytes()) != "\uFFFDx" {
		t.Fatalf("lone high surrogate decoded as %q, want %q", string(s.Bytes()), "\uFFFDx")
	}

	// JSON null clears previous secret.
	if err := s.UnmarshalJSON([]byte(`null`)); err != nil {
		t.Fatalf("UnmarshalJSON null: %v", err)
	}
	if s.Len() != 0 {
		t.Fatalf("expected empty secret after null, got len=%d", s.Len())
	}

	// Invalid tokens, raw control bytes, bad escapes, and unescaped quotes must fail.
	badInputs := [][]byte{
		[]byte(`123`),
		[]byte(`true`),
		[]byte(`{}`),
		[]byte(`[]`),
		[]byte(`"unclosed`),
		[]byte(`"a" "b"`),
		[]byte("\"raw\nnewline\""),
		[]byte("\"raw\x00nul\""),
		[]byte("\"raw\x1fctrl\""),
		[]byte(`"\q"`),
		[]byte(`"\u12"`),
		[]byte(`"\u123Z"`),
		[]byte(`"trailing\`),
		[]byte("\"\xff\xfe\""),
	}
	for _, bad := range badInputs {
		var target wipeableJSONSecret
		if err := target.UnmarshalJSON(bad); err == nil {
			t.Errorf("UnmarshalJSON(%q) expected error, got nil (buf=%q)", string(bad), string(target.Bytes()))
		}
	}
}

func TestMigrateMixtapeGlobalPreservesAgentsMDAndRejectsCollisions(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Seed pre-existing global AGENTS.md in Knowledge git.
	origGlobalAgents := "# Global Mixtape Instructions\n\nExisting global rules must never be clobbered.\n"
	globalAgentsPath := filepath.Join(th.knowledge, "AGENTS.md")
	if err := os.WriteFile(globalAgentsPath, []byte(origGlobalAgents), 0o600); err != nil {
		t.Fatalf("write global AGENTS.md: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "AGENTS.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Seed global AGENTS.md")

	// Create and populate source workspace.
	paired, err := th.state.Writer.Clients.Pair("global-mig-host", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":         "global-src",
		"provider":     "openbot",
		"display_name": "Global Source",
		"machine":      "global-mig-host",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create global-src: %d %s", rec.Code, rec.Body.String())
	}
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
		Slug: "global-src",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			ExternalID:        "g-1",
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Agent Specific\n\nKeep logs tidy.\n"},
				{RelPath: "memory/notes.md", Kind: coreagents.FileKindMemory, Content: "# Agent Notes\n\nCheck metrics.\n"},
				{RelPath: "routines/nightly.md", Kind: coreagents.FileKindRoutine, Content: "# Nightly Audit\n\nAudit backups.\n"},
			},
		},
	})))
	syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(syncReq); rec.Code != http.StatusOK {
		t.Fatalf("sync global-src: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Migrate to mixtape-global -> preserves existing AGENTS.md + appends delimited section.
	migReq := newReq(http.MethodPost, "/api/admin/agents/global-src/migrate", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target": map[string]any{"kind": "mixtape-global"},
		"mode":   "copy",
	})))
	migReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	migRec := th.do(migReq)
	if migRec.Code != http.StatusOK {
		t.Fatalf("migrate to mixtape-global: %d %s", migRec.Code, migRec.Body.String())
	}

	afterAgentsBytes, err := os.ReadFile(globalAgentsPath) //nolint:gosec // test reads temp knowledge repo
	if err != nil {
		t.Fatalf("read global AGENTS.md: %v", err)
	}
	afterAgents := string(afterAgentsBytes)
	if !strings.Contains(afterAgents, "Existing global rules must never be clobbered.") {
		t.Fatalf("existing global AGENTS.md content was clobbered:\n%s", afterAgents)
	}
	if !strings.Contains(afterAgents, "<!-- mixtape:migrated-from:global-src -->") || !strings.Contains(afterAgents, "Keep logs tidy.") {
		t.Fatalf("missing delimited migrated section in AGENTS.md:\n%s", afterAgents)
	}

	// 2. Re-migrating the same slug (instructions-only) MUST return 409 Conflict!
	reMigReq := newReq(http.MethodPost, "/api/admin/agents/global-src/migrate", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target":     map[string]any{"kind": "mixtape-global"},
		"mode":       "copy",
		"categories": map[string]bool{"instructions": true},
	})))
	reMigReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(reMigReq); rec.Code != http.StatusConflict {
		t.Fatalf("re-migrating same slug expected 409 Conflict, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Undo cleanly restores original global AGENTS.md and removes migrated memory/routines.
	undoReq := newReq(http.MethodPost, "/api/admin/agents/global-src/migrate/undo", nil)
	undoReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(undoReq); rec.Code != http.StatusOK {
		t.Fatalf("undo global migration: %d %s", rec.Code, rec.Body.String())
	}
	restoredAgents, err := os.ReadFile(globalAgentsPath) //nolint:gosec // test reads temp knowledge repo
	if err != nil {
		t.Fatalf("read restored AGENTS.md: %v", err)
	}
	if string(restoredAgents) != origGlobalAgents {
		t.Fatalf("undo did not restore original AGENTS.md:\ngot:  %q\nwant: %q", string(restoredAgents), origGlobalAgents)
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "memory", "global-src", "notes.md")); !os.IsNotExist(statErr) {
		t.Fatalf("expected migrated global memory note removed on undo, statErr=%v", statErr)
	}

	// 4. Colliding global memory/ file returns 409 Conflict without modifying AGENTS.md or the colliding file.
	collideMemPath := filepath.Join(th.knowledge, "memory", "global-src", "notes.md")
	if mkErr := os.MkdirAll(filepath.Dir(collideMemPath), 0o750); mkErr != nil {
		t.Fatalf("mkdir collide mem: %v", mkErr)
	}
	const existingMem = "# Existing Global Note\n\nDo not overwrite me.\n"
	if wErr := os.WriteFile(collideMemPath, []byte(existingMem), 0o600); wErr != nil {
		t.Fatalf("write colliding memory note: %v", wErr)
	}
	runGitTest(t, th.knowledge, "add", "memory/global-src/notes.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Seed colliding global memory note")

	collideReq := newReq(http.MethodPost, "/api/admin/agents/global-src/migrate", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target": map[string]any{"kind": "mixtape-global"},
		"mode":   "copy",
	})))
	collideReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	collideRec := th.do(collideReq)
	if collideRec.Code != http.StatusConflict {
		t.Fatalf("colliding global memory expected 409 Conflict, got %d body=%s", collideRec.Code, collideRec.Body.String())
	}
	if !strings.Contains(collideRec.Body.String(), "memory/global-src/notes.md") {
		t.Fatalf("409 response should name colliding path, got: %s", collideRec.Body.String())
	}
	// Neither AGENTS.md nor the colliding memory note may have been modified.
	agentsStillOrig, err := os.ReadFile(globalAgentsPath) //nolint:gosec // test reads temp knowledge repo
	if err != nil || string(agentsStillOrig) != origGlobalAgents {
		t.Fatalf("AGENTS.md was modified despite collision: err=%v body=%q", err, string(agentsStillOrig))
	}
	memStillOrig, err := os.ReadFile(collideMemPath) //nolint:gosec // test reads temp knowledge repo
	if err != nil || string(memStillOrig) != existingMem {
		t.Fatalf("colliding memory file was modified: err=%v body=%q", err, string(memStillOrig))
	}

	// 5. Colliding global routines/ file also returns 409 Conflict without modifying any file.
	prevRoutineReq := newReq(http.MethodPost, "/api/admin/agents/global-src/migrate/preview", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target":     map[string]any{"kind": "mixtape-global"},
		"mode":       "copy",
		"categories": map[string]bool{"instructions": true, "routines": true},
	})))
	prevRoutineReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	prevRoutineRec := th.do(prevRoutineReq)
	if prevRoutineRec.Code != http.StatusOK {
		t.Fatalf("preview routine migration: %d %s", prevRoutineRec.Code, prevRoutineRec.Body.String())
	}
	var prevRoutineResp map[string]any
	if uErr := json.Unmarshal(prevRoutineRec.Body.Bytes(), &prevRoutineResp); uErr != nil {
		t.Fatalf("unmarshal routine preview: %v", uErr)
	}
	var plannedRoutineRel string
	for _, rawFile := range mustSlice(t, prevRoutineResp["files"], "preview files") {
		fm := mustMap(t, rawFile, "preview file")
		rp := mustString(t, fm["rel_path"], "rel_path")
		if strings.HasPrefix(rp, "routines/") && strings.HasSuffix(rp, "/routine.toml") {
			plannedRoutineRel = rp
			break
		}
	}
	if plannedRoutineRel == "" {
		t.Fatalf("expected planned routines/*/routine.toml in preview, got %+v", prevRoutineResp["files"])
	}

	collideRoutinePath := filepath.Join(th.knowledge, filepath.FromSlash(plannedRoutineRel))
	if mkErr := os.MkdirAll(filepath.Dir(collideRoutinePath), 0o750); mkErr != nil {
		t.Fatalf("mkdir collide routine: %v", mkErr)
	}
	const existingRoutine = "title = \"Existing Global Routine\"\n"
	if wErr := os.WriteFile(collideRoutinePath, []byte(existingRoutine), 0o600); wErr != nil {
		t.Fatalf("write colliding routine.toml: %v", wErr)
	}
	runGitTest(t, th.knowledge, "add", plannedRoutineRel)
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Seed colliding global routine")

	collideRoutineReq := newReq(http.MethodPost, "/api/admin/agents/global-src/migrate", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target":     map[string]any{"kind": "mixtape-global"},
		"mode":       "copy",
		"categories": map[string]bool{"instructions": true, "routines": true},
	})))
	collideRoutineReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	collideRoutineRec := th.do(collideRoutineReq)
	if collideRoutineRec.Code != http.StatusConflict {
		t.Fatalf("colliding global routine expected 409 Conflict, got %d body=%s", collideRoutineRec.Code, collideRoutineRec.Body.String())
	}
	if !strings.Contains(collideRoutineRec.Body.String(), plannedRoutineRel) {
		t.Fatalf("409 response should name colliding routine path %q, got: %s", plannedRoutineRel, collideRoutineRec.Body.String())
	}
	agentsStillOrig2, err := os.ReadFile(globalAgentsPath) //nolint:gosec // test reads temp knowledge repo
	if err != nil || string(agentsStillOrig2) != origGlobalAgents {
		t.Fatalf("AGENTS.md was modified despite routine collision: err=%v body=%q", err, string(agentsStillOrig2))
	}
	routineStillOrig, err := os.ReadFile(collideRoutinePath) //nolint:gosec // test reads temp knowledge repo
	if err != nil || string(routineStillOrig) != existingRoutine {
		t.Fatalf("colliding routine.toml was modified: err=%v body=%q", err, string(routineStillOrig))
	}
}

func TestMigrateUndoRefusesPostMigrationEdits(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("undo-guard-host", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	setupSource := func(slug string) {
		t.Helper()
		createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"slug":     slug,
			"provider": "openbot",
			"machine":  "undo-guard-host",
		})))
		createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
		if rec := th.do(createReq); rec.Code != http.StatusOK {
			t.Fatalf("create %s: %d %s", slug, rec.Code, rec.Body.String())
		}
		syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
			Slug: slug,
			Snapshot: coreagents.RemoteSnapshot{
				Provider:          coreagents.ProviderOpenBot,
				ExternalID:        slug + "-1",
				CompleteInventory: true,
				Files: []coreagents.RemoteFile{
					{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Instructions for " + slug + "\n"},
				},
			},
		})))
		syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
		if rec := th.do(syncReq); rec.Code != http.StatusOK {
			t.Fatalf("sync %s: %d %s", slug, rec.Code, rec.Body.String())
		}
	}

	// Case A: Post-migration edit to migrated agent workspace file blocks undo with 409.
	setupSource("undo-src-ws")
	migWSReq := newReq(http.MethodPost, "/api/admin/agents/undo-src-ws/migrate", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target": map[string]any{"kind": "muse", "slug": "undo-dst-muse"},
		"mode":   "copy",
	})))
	migWSReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(migWSReq); rec.Code != http.StatusOK {
		t.Fatalf("migrate to undo-dst-muse: %d %s", rec.Code, rec.Body.String())
	}

	dstInstrPath := filepath.Join(th.knowledge, "workspaces", "undo-dst-muse", "INSTRUCTIONS.md")
	const laterWSEdit = "# Post-Migration Hand Edit\n\nMust survive undo refusal.\n"
	if wErr := os.WriteFile(dstInstrPath, []byte(laterWSEdit), 0o600); wErr != nil {
		t.Fatalf("write post-migration workspace edit: %v", wErr)
	}
	runGitTest(t, th.knowledge, "add", "workspaces/undo-dst-muse/INSTRUCTIONS.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Post-migration edit to dst-muse")

	undoWSReq := newReq(http.MethodPost, "/api/admin/agents/undo-src-ws/migrate/undo", nil)
	undoWSReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	undoWSRec := th.do(undoWSReq)
	if undoWSRec.Code != http.StatusConflict {
		t.Fatalf("undo after workspace edit expected 409 Conflict, got %d body=%s", undoWSRec.Code, undoWSRec.Body.String())
	}
	if !strings.Contains(undoWSRec.Body.String(), "workspaces/undo-dst-muse/INSTRUCTIONS.md") {
		t.Fatalf("409 response should name edited path, got: %s", undoWSRec.Body.String())
	}
	keptWS, err := os.ReadFile(dstInstrPath) //nolint:gosec // test reads temp workspace
	if err != nil || string(keptWS) != laterWSEdit {
		t.Fatalf("post-migration workspace edit was lost: err=%v body=%q", err, string(keptWS))
	}

	// Case B: Post-migration edit to global AGENTS.md blocks undo with 409 and preserves edit.
	setupSource("undo-src-global")
	migGlobReq := newReq(http.MethodPost, "/api/admin/agents/undo-src-global/migrate", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"target":     map[string]any{"kind": "mixtape-global"},
		"mode":       "copy",
		"categories": map[string]bool{"instructions": true},
	})))
	migGlobReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(migGlobReq); rec.Code != http.StatusOK {
		t.Fatalf("migrate to mixtape-global: %d %s", rec.Code, rec.Body.String())
	}

	globalAgentsPath := filepath.Join(th.knowledge, "AGENTS.md")
	const laterGlobalEdit = "# Edited Global AGENTS.md\n\nOwner edited after migration.\n"
	if wErr := os.WriteFile(globalAgentsPath, []byte(laterGlobalEdit), 0o600); wErr != nil {
		t.Fatalf("write post-migration AGENTS.md edit: %v", wErr)
	}
	runGitTest(t, th.knowledge, "add", "AGENTS.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Post-migration edit to global AGENTS.md")

	undoGlobReq := newReq(http.MethodPost, "/api/admin/agents/undo-src-global/migrate/undo", nil)
	undoGlobReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	undoGlobRec := th.do(undoGlobReq)
	if undoGlobRec.Code != http.StatusConflict {
		t.Fatalf("undo after AGENTS.md edit expected 409 Conflict, got %d body=%s", undoGlobRec.Code, undoGlobRec.Body.String())
	}
	if !strings.Contains(undoGlobRec.Body.String(), "AGENTS.md") {
		t.Fatalf("409 response should name AGENTS.md, got: %s", undoGlobRec.Body.String())
	}
	keptGlob, err := os.ReadFile(globalAgentsPath) //nolint:gosec // test reads temp knowledge repo
	if err != nil || string(keptGlob) != laterGlobalEdit {
		t.Fatalf("post-migration AGENTS.md edit was lost: err=%v body=%q", err, string(keptGlob))
	}
}

func TestBatchConnectConflictRejectedUnderLock(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Hold the per-slug lock for "race-slug" while invoking batch-connect so the
	// handler passes its pre-lock check, blocks on lockAgentWorkspaces, and then
	// must reject with 409 once we create "race-slug" and release the lock.
	unlock := th.state.LockAgentWorkspace(kernel.Slug("race-slug"))

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := newReq(http.MethodPost, "/api/admin/agents/batch-connect", bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"agents": []map[string]any{{
				"slug":         "race-slug",
				"provider":     "openbot",
				"display_name": "Raced Bot",
			}},
		})))
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		done <- th.do(req)
	}()

	// Wait until the handler has entered lockAgentWorkspace (refs > 1).
	for {
		th.state.agentLocksMu.Lock()
		entry := th.state.agentLocks[kernel.Slug("race-slug")]
		waiting := entry != nil && entry.refs >= 2
		th.state.agentLocksMu.Unlock()
		if waiting {
			break
		}
	}

	// Create race-slug workspace on disk while holding the lock.
	existingDir := filepath.Join(th.knowledge, "workspaces", "race-slug")
	if err := os.MkdirAll(existingDir, 0o750); err != nil {
		unlock()
		t.Fatalf("mkdir existingDir: %v", err)
	}
	const origToml = "provider = \"openbot\"\nmode = \"backup\"\ndisplay_name = \"Original Owner\"\n"
	if err := os.WriteFile(filepath.Join(existingDir, "workspace.toml"), []byte(origToml), 0o600); err != nil {
		unlock()
		t.Fatalf("write existing workspace.toml: %v", err)
	}
	unlock()

	rec := <-done
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on TOCTOU slug race under lock, got %d body=%s", rec.Code, rec.Body.String())
	}
	afterToml, err := os.ReadFile(filepath.Join(existingDir, "workspace.toml")) //nolint:gosec // test reads temp workspace
	if err != nil || string(afterToml) != origToml {
		t.Fatalf("existing workspace.toml was overwritten: err=%v body=%q", err, string(afterToml))
	}
}

func TestAPIAgentsSyncAutoHealAndAvatars(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("openbot-box", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	// 1. Connect an OpenBot workspace WITHOUT external_id (simulating an older imported workspace).
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":         "alpha-ops",
		"provider":     "openbot",
		"display_name": "Alpha Ops",
		"machine":      "openbot-box",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create alpha-ops: %d %s", rec.Code, rec.Body.String())
	}

	const agentUUID = "agent-22ad25e0-6b93-4f29-a833-b9f0dcfcb936"
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.SetRGBA(0, 0, color.RGBA{R: 0x3b, G: 0x82, B: 0xf6, A: 0xff})
	if encErr := png.Encode(&pngBuf, img); encErr != nil {
		t.Fatalf("png.Encode: %v", encErr)
	}
	pngBytes := pngBuf.Bytes()
	webpBytes := []byte{
		'R', 'I', 'F', 'F', 0x1a, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P',
		'V', 'P', '8', 'L', 0x0e, 0x00, 0x00, 0x00,
		0x2f, 0x00, 0x00, 0x00, 0x10, 0x07, 0x10, 0x11, 0x11, 0x88, 0x88, 0xfe, 0x07, 0x00,
	}

	postSync := func(snap coreagents.RemoteSnapshot) (int, AgentSyncResponse, string) {
		t.Helper()
		req := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
			Slug:     "alpha-ops",
			Snapshot: snap,
		})))
		req.Header.Set("Authorization", "Bearer "+paired.Token)
		rec := th.do(req)
		var resp AgentSyncResponse
		if rec.Code == http.StatusOK {
			if decErr := json.Unmarshal(rec.Body.Bytes(), &resp); decErr != nil {
				t.Fatalf("decode sync response: %v", decErr)
			}
		}
		return rec.Code, resp, rec.Body.String()
	}

	// 2. First sync auto-heals empty external_id + writes avatar metadata & avatar.png in the same commit.
	firstSnap := coreagents.RemoteSnapshot{
		Provider:           coreagents.ProviderOpenBot,
		ExternalID:         agentUUID,
		ResolvedExternalID: agentUUID,
		AvatarColor:        "#3B82F6",
		AvatarVariant:      "v-a1b2c3d4",
		Avatar: &coreagents.AgentAvatarPayload{
			MIME: coreagents.AvatarMIMEPNG,
			Data: base64.StdEncoding.EncodeToString(pngBytes),
		},
		AvatarSynced:      true,
		CompleteInventory: true,
		Files: []coreagents.RemoteFile{
			{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Alpha Ops\n"},
		},
	}
	code, resp, body := postSync(firstSnap)
	if code != http.StatusOK || !resp.Committed || resp.Written != 1 {
		t.Fatalf("first sync = (%d, %+v, %s), want 200 committed written=1", code, resp, body)
	}

	wsDir := filepath.Join(th.knowledge, "workspaces", "alpha-ops")
	rawCfg, err := os.ReadFile(filepath.Join(wsDir, "workspace.toml")) //nolint:gosec // test reads temp workspace
	if err != nil {
		t.Fatalf("read healed workspace.toml: %v", err)
	}
	healedCfg, err := coreagents.ParseWorkspaceConfig(kernel.Slug("alpha-ops"), string(rawCfg))
	if err != nil {
		t.Fatalf("ParseWorkspaceConfig(healed): %v\n%s", err, string(rawCfg))
	}
	if healedCfg.ExternalID != agentUUID || healedCfg.AvatarColor != "#3b82f6" || healedCfg.AvatarVariant != "v-a1b2c3d4" || healedCfg.AvatarFile != "avatar.png" {
		t.Fatalf("healed config mismatch: %+v", healedCfg)
	}
	gotPNG, err := os.ReadFile(filepath.Join(wsDir, "avatar.png")) //nolint:gosec // test reads temp workspace
	if err != nil || !bytes.Equal(gotPNG, pngBytes) {
		t.Fatalf("avatar.png mismatch: err=%v bytes=%x", err, gotPNG)
	}

	// 3. Identical re-sync must be a clean no-op (Committed == false).
	code, resp, body = postSync(firstSnap)
	if code != http.StatusOK || resp.Committed {
		t.Fatalf("identical re-sync = (%d, %+v, %s), want 200 committed=false", code, resp, body)
	}

	// 4. Switching avatar format from PNG to WebP writes avatar.webp and removes stale avatar.png.
	webpSnap := firstSnap
	webpSnap.Avatar = &coreagents.AgentAvatarPayload{
		MIME: coreagents.AvatarMIMEWebP,
		Data: base64.StdEncoding.EncodeToString(webpBytes),
	}
	code, resp, body = postSync(webpSnap)
	if code != http.StatusOK || !resp.Committed {
		t.Fatalf("webp switch sync = (%d, %+v, %s), want 200 committed=true", code, resp, body)
	}
	if _, statErr := os.Lstat(filepath.Join(wsDir, "avatar.png")); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale avatar.png removed, statErr=%v", statErr)
	}
	gotWebP, err := os.ReadFile(filepath.Join(wsDir, "avatar.webp")) //nolint:gosec // test reads temp workspace
	if err != nil || !bytes.Equal(gotWebP, webpBytes) {
		t.Fatalf("avatar.webp mismatch: err=%v", err)
	}

	// 5a. Sync without AvatarSynced (e.g., ambiguous OpenBot or GrokBot/Muse) MUST NOT wipe existing avatar.
	unsyncedAvatarSnap := firstSnap
	unsyncedAvatarSnap.Avatar = nil
	unsyncedAvatarSnap.AvatarSynced = false
	code, resp, body = postSync(unsyncedAvatarSnap)
	if code != http.StatusOK || resp.Committed {
		t.Fatalf("unsynced avatar sync = (%d, %+v, %s), want 200 committed=false", code, resp, body)
	}
	if _, statErr := os.Lstat(filepath.Join(wsDir, "avatar.webp")); statErr != nil {
		t.Fatalf("expected avatar.webp preserved when AvatarSynced=false, statErr=%v", statErr)
	}

	// 5b. Removing custom avatar when AvatarSynced=true deletes avatar.webp and clears avatar_file in workspace.toml.
	noAvatarSnap := firstSnap
	noAvatarSnap.Avatar = nil
	noAvatarSnap.AvatarSynced = true
	code, resp, body = postSync(noAvatarSnap)
	if code != http.StatusOK || !resp.Committed {
		t.Fatalf("avatar removal sync = (%d, %+v, %s), want 200 committed=true", code, resp, body)
	}
	if _, statErr := os.Lstat(filepath.Join(wsDir, "avatar.webp")); !os.IsNotExist(statErr) {
		t.Fatalf("expected avatar.webp removed, statErr=%v", statErr)
	}
	rawCfgAfter, err := os.ReadFile(filepath.Join(wsDir, "workspace.toml")) //nolint:gosec // test reads temp workspace
	if err != nil {
		t.Fatalf("read workspace.toml after avatar removal: %v", err)
	}
	clearedCfg, err := coreagents.ParseWorkspaceConfig(kernel.Slug("alpha-ops"), string(rawCfgAfter))
	if err != nil || clearedCfg.AvatarFile != "" || clearedCfg.ExternalID != agentUUID {
		t.Fatalf("expected avatar_file cleared and external_id preserved: err=%v cfg=%+v", err, clearedCfg)
	}

	// 6. Adversarial payloads are rejected with 400 Bad Request.
	for _, tc := range []struct {
		name   string
		avatar *coreagents.AgentAvatarPayload
	}{
		{"svg_as_png", &coreagents.AgentAvatarPayload{MIME: coreagents.AvatarMIMEPNG, Data: base64.StdEncoding.EncodeToString([]byte(`<svg></svg>`))}},
		{"jpeg_magic_script", &coreagents.AgentAvatarPayload{MIME: coreagents.AvatarMIMEJPEG, Data: base64.StdEncoding.EncodeToString([]byte("\xff\xd8\xff<script>alert(1)</script>"))}},
		{"png_magic_svg", &coreagents.AgentAvatarPayload{MIME: coreagents.AvatarMIMEPNG, Data: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n<svg onload=alert(1)>"))}},
		{"webp_zero_riff_html", &coreagents.AgentAvatarPayload{MIME: coreagents.AvatarMIMEWebP, Data: base64.StdEncoding.EncodeToString([]byte("RIFF\x00\x00\x00\x00WEBP<html><script>alert(1)</script></html>"))}},
		{"truncated_png", &coreagents.AgentAvatarPayload{MIME: coreagents.AvatarMIMEPNG, Data: base64.StdEncoding.EncodeToString(pngBytes[:len(pngBytes)/2])}},
		{"mime_mismatch", &coreagents.AgentAvatarPayload{MIME: coreagents.AvatarMIMEPNG, Data: base64.StdEncoding.EncodeToString(webpBytes)}},
		{"oversized", &coreagents.AgentAvatarPayload{MIME: coreagents.AvatarMIMEPNG, Data: base64.StdEncoding.EncodeToString(append(append([]byte(nil), pngBytes...), make([]byte, coreagents.MaxAvatarBytes)...))}},
	} {
		badSnap := firstSnap
		badSnap.Avatar = tc.avatar
		badCode, _, badBody := postSync(badSnap)
		if badCode != http.StatusBadRequest {
			t.Errorf("adversarial %s: expected 400, got %d body=%s", tc.name, badCode, badBody)
		}
	}

	// 7. Symlinked avatar.png inside workspace directory is refused with 409 Conflict.
	outsideTarget := filepath.Join(t.TempDir(), "outside.png")
	if wErr := os.WriteFile(outsideTarget, pngBytes, 0o600); wErr != nil {
		t.Fatalf("write outsideTarget: %v", wErr)
	}
	symPath := filepath.Join(wsDir, "avatar.png")
	if symErr := os.Symlink(outsideTarget, symPath); symErr != nil {
		t.Fatalf("symlink avatar.png: %v", symErr)
	}
	symCode, _, symBody := postSync(firstSnap)
	if symCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for symlinked avatar.png, got %d body=%s", symCode, symBody)
	}
}

func TestAPIAgentsSyncAutoHealPrunesCrossAgentFiles(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("openbot-box", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	// 1. Connect an OpenBot workspace WITHOUT external_id (legacy unscoped import).
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":         "alpha-ops",
		"provider":     "openbot",
		"display_name": "Alpha Ops",
		"machine":      "openbot-box",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("create alpha-ops: %d %s", rec.Code, rec.Body.String())
	}

	postSync := func(snap coreagents.RemoteSnapshot) (int, AgentSyncResponse, string) {
		t.Helper()
		req := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
			Slug:     "alpha-ops",
			Snapshot: snap,
		})))
		req.Header.Set("Authorization", "Bearer "+paired.Token)
		rec := th.do(req)
		var resp AgentSyncResponse
		if rec.Code == http.StatusOK {
			if decErr := json.Unmarshal(rec.Body.Bytes(), &resp); decErr != nil {
				t.Fatalf("decode sync response: %v", decErr)
			}
		}
		return rec.Code, resp, rec.Body.String()
	}

	// 2. Initial unscoped sync writes combined files from 2 agents (Alpha + Beta).
	combinedSnap := coreagents.RemoteSnapshot{
		Provider:          coreagents.ProviderOpenBot,
		CompleteInventory: true,
		Files: []coreagents.RemoteFile{
			{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Combined Agents\n\nAlpha and Beta.\n"},
			{RelPath: "memory/alpha.md", Kind: coreagents.FileKindMemory, Content: "# Alpha Note\n\nBelongs to Alpha.\n"},
			{RelPath: "routines/alpha-check.md", Kind: coreagents.FileKindRoutine, Content: "# Alpha Routine\n\nCheck Alpha.\n"},
			{RelPath: "memory/beta.md", Kind: coreagents.FileKindMemory, Content: "# Beta Note\n\nBelongs to Beta.\n"},
			{RelPath: "routines/beta-check.md", Kind: coreagents.FileKindRoutine, Content: "# Beta Routine\n\nCheck Beta.\n"},
			{RelPath: "memory/beta-edited.md", Kind: coreagents.FileKindMemory, Content: "# Beta Shared Note\n\nOriginal Beta text.\n"},
		},
	}
	code, resp, body := postSync(combinedSnap)
	if code != http.StatusOK || !resp.Committed || resp.Written != 6 {
		t.Fatalf("combined sync = (%d, %+v, %s), want 200 committed written=6", code, resp, body)
	}

	wsDir := filepath.Join(th.knowledge, "workspaces", "alpha-ops")

	// 3. Owner locally hand-edits one file from the other agent (memory/beta-edited.md).
	editedPath := filepath.Join(wsDir, "memory", "beta-edited.md")
	editedContent := "# Beta Shared Note\n\nOwner hand-edited notes that MUST never be deleted.\n"
	if wErr := os.WriteFile(editedPath, []byte(editedContent), 0o600); wErr != nil {
		t.Fatalf("write local hand-edit: %v", wErr)
	}
	runGitTest(t, th.knowledge, "add", "workspaces/alpha-ops/memory/beta-edited.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Owner hand-edit on beta-edited.md")

	// 4. Re-sync with isolated Agent Alpha subset + resolved agent-<uuid> (auto-heal transition "" -> agent-<uuid>).
	const alphaUUID = "agent-22ad25e0-6b93-4f29-a833-b9f0dcfcb936"
	isolatedSnap := coreagents.RemoteSnapshot{
		Provider:           coreagents.ProviderOpenBot,
		ExternalID:         alphaUUID,
		ResolvedExternalID: alphaUUID,
		AvatarSynced:       true,
		CompleteInventory:  true,
		Files: []coreagents.RemoteFile{
			{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Alpha Ops\n\nIsolated Alpha instructions.\n"},
			{RelPath: "memory/alpha.md", Kind: coreagents.FileKindMemory, Content: "# Alpha Note\n\nBelongs to Alpha.\n"},
			{RelPath: "routines/alpha-check.md", Kind: coreagents.FileKindRoutine, Content: "# Alpha Routine\n\nCheck Alpha.\n"},
		},
	}
	code, resp, body = postSync(isolatedSnap)
	if code != http.StatusOK || !resp.Committed || resp.Written != 1 || resp.Removed != 2 || resp.Conflicted != 1 {
		t.Fatalf("isolated auto-heal sync = (%d, %+v, %s), want 200 committed written=1 removed=2 conflicted=1", code, resp, body)
	}

	// Verify workspace.toml healed external_id.
	rawCfg, err := os.ReadFile(filepath.Join(wsDir, "workspace.toml")) //nolint:gosec // test reads temp workspace
	if err != nil {
		t.Fatalf("read workspace.toml: %v", err)
	}
	healedCfg, err := coreagents.ParseWorkspaceConfig(kernel.Slug("alpha-ops"), string(rawCfg))
	if err != nil || healedCfg.ExternalID != alphaUUID {
		t.Fatalf("expected healed external_id=%q, err=%v cfg=%+v", alphaUUID, err, healedCfg)
	}

	// Verify unedited cross-agent files were pruned from disk.
	for _, prunedRel := range []string{"memory/beta.md", "routines/beta-check.md"} {
		if _, statErr := os.Lstat(filepath.Join(wsDir, filepath.FromSlash(prunedRel))); !os.IsNotExist(statErr) {
			t.Fatalf("expected unedited cross-agent file %s pruned from disk, statErr=%v", prunedRel, statErr)
		}
		// Verify git history preserves recovery in HEAD~1.
		prevBody := runGitTest(t, th.knowledge, "show", "HEAD~1:workspaces/alpha-ops/"+prunedRel)
		if !strings.Contains(prevBody, "Beta") {
			t.Fatalf("expected %s preserved in git history HEAD~1, got %q", prunedRel, prevBody)
		}
	}

	// Verify git working tree is clean (pruned removals were committed in the atomic commit).
	if statusOut := strings.TrimSpace(runGitTest(t, th.knowledge, "status", "--porcelain")); statusOut != "" {
		t.Fatalf("expected clean git working tree after auto-heal prune, got:\n%s", statusOut)
	}

	// Verify locally hand-edited file is STILL on disk untouched and recorded as a conflict.
	gotEdited, err := os.ReadFile(editedPath) //nolint:gosec // test reads temp workspace
	if err != nil || string(gotEdited) != editedContent {
		t.Fatalf("locally hand-edited file was lost or altered: err=%v body=%q", err, string(gotEdited))
	}
	if len(resp.Conflicts) != 1 || resp.Conflicts[0].RelPath != "memory/beta-edited.md" {
		t.Fatalf("expected conflict on memory/beta-edited.md, got %+v", resp.Conflicts)
	}

	// Verify pruned keys are deleted from persisted SyncState.Files while Alpha files remain.
	st, ok, err := th.state.AgentStates.Load(kernel.Slug("alpha-ops"))
	if err != nil || !ok {
		t.Fatalf("AgentStates.Load: ok=%v err=%v", ok, err)
	}
	for _, prunedRel := range []string{"memory/beta.md", "routines/beta-check.md"} {
		if _, exists := st.Files[prunedRel]; exists {
			t.Fatalf("expected pruned key %s deleted from SyncState.Files, got %+v", prunedRel, st.Files[prunedRel])
		}
	}
	for _, keptRel := range []string{"INSTRUCTIONS.md", "memory/alpha.md", "routines/alpha-check.md"} {
		if _, exists := st.Files[keptRel]; !exists {
			t.Fatalf("expected Alpha file %s retained in SyncState.Files", keptRel)
		}
	}
	if len(st.Conflicts) != 1 || st.Conflicts[0].RelPath != "memory/beta-edited.md" {
		t.Fatalf("expected persisted conflict on memory/beta-edited.md, got %+v", st.Conflicts)
	}

	// 5. Once already scoped (external_id != ""), a subsequent remote removal MUST keep the local backup on disk.
	laterSnap := isolatedSnap
	laterSnap.Files = []coreagents.RemoteFile{
		{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Alpha Ops\n\nIsolated Alpha instructions.\n"},
		{RelPath: "memory/alpha.md", Kind: coreagents.FileKindMemory, Content: "# Alpha Note\n\nBelongs to Alpha.\n"},
		// routines/alpha-check.md omitted on already-scoped workspace => must NOT be pruned.
	}
	code, resp, body = postSync(laterSnap)
	if code != http.StatusOK || resp.Committed || resp.Removed != 1 {
		t.Fatalf("already-scoped removal sync = (%d, %+v, %s), want 200 committed=false removed=1", code, resp, body)
	}
	if _, statErr := os.Lstat(filepath.Join(wsDir, "routines", "alpha-check.md")); statErr != nil {
		t.Fatalf("expected routines/alpha-check.md preserved on already-scoped workspace, statErr=%v", statErr)
	}
}

func TestAdminAgentSkillsPutAuthValidationAndCommit(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Connect a workspace first.
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":     "skill-agent",
		"provider": "openbot",
		"machine":  "workstation",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("connect skill-agent status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 1. Unauthenticated malformed JSON -> 401 (auth checked BEFORE decoding body).
	unauthReq := newReq(http.MethodPut, "/api/admin/agents/skill-agent/skills", bytes.NewReader([]byte(`{not-json`)))
	if rec := th.do(unauthReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated malformed request, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Owner session without CSRF -> 403.
	noCSRF := newReq(http.MethodPut, "/api/admin/agents/skill-agent/skills", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"skills": []string{"alpha"},
	})))
	noCSRF.Header.Set("Cookie", th.session)
	noCSRF.Header.Set("Origin", testOrigin)
	if rec := th.do(noCSRF); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for owner session without CSRF, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Validation checks via CLI admin token: missing skills key, bad slug, >MaxSkills, unknown workspace.
	missingField := newReq(http.MethodPut, "/api/admin/agents/skill-agent/skills", bytes.NewReader([]byte(`{}`)))
	missingField.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(missingField); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing skills field, got %d body=%s", rec.Code, rec.Body.String())
	}

	badSlug := newReq(http.MethodPut, "/api/admin/agents/skill-agent/skills", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"skills": []string{"Bad_Slug"},
	})))
	badSlug.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(badSlug); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid skill slug, got %d body=%s", rec.Code, rec.Body.String())
	}

	tooMany := make([]string, coreagents.MaxSkills+1)
	for i := range tooMany {
		tooMany[i] = "skill-" + strconv.Itoa(i)
	}
	overCap := newReq(http.MethodPut, "/api/admin/agents/skill-agent/skills", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"skills": tooMany,
	})))
	overCap.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(overCap); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >MaxSkills, got %d body=%s", rec.Code, rec.Body.String())
	}

	missingWS := newReq(http.MethodPut, "/api/admin/agents/does-not-exist/skills", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"skills": []string{"alpha"},
	})))
	missingWS.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(missingWS); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown workspace, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Valid CLI PUT deduplicates, sorts, writes workspace.toml, and commits with Mixtape-Change: agent-skills.
	putCLI := newReq(http.MethodPut, "/api/admin/agents/skill-agent/skills", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"skills": []string{"zeta-skill", "alpha-skill", "zeta-skill"},
	})))
	putCLI.Header.Set("Authorization", "Bearer "+th.cliToken)
	recCLI := th.do(putCLI)
	if recCLI.Code != http.StatusOK {
		t.Fatalf("PUT skills (CLI) status=%d body=%s", recCLI.Code, recCLI.Body.String())
	}
	var respCLI map[string]any
	if err := json.Unmarshal(recCLI.Body.Bytes(), &respCLI); err != nil {
		t.Fatalf("unmarshal CLI skills resp: %v", err)
	}
	gotSkills := mustSlice(t, respCLI["skills"], "skills")
	if len(gotSkills) != 2 || gotSkills[0] != "alpha-skill" || gotSkills[1] != "zeta-skill" {
		t.Fatalf("expected deduplicated sorted skills [alpha-skill zeta-skill], got %+v", gotSkills)
	}
	rawCfg, err := os.ReadFile(filepath.Join(th.knowledge, "workspaces", "skill-agent", "workspace.toml")) //nolint:gosec // test file
	if err != nil {
		t.Fatalf("read workspace.toml: %v", err)
	}
	if !strings.Contains(string(rawCfg), `skills = ["alpha-skill", "zeta-skill"]`) {
		t.Fatalf("workspace.toml missing canonical skills array:\n%s", string(rawCfg))
	}
	commitMsg := runGitTest(t, th.knowledge, "log", "-1", "--format=%B")
	if !strings.Contains(commitMsg, "Mixtape-Change: agent-skills") {
		t.Fatalf("expected Mixtape-Change: agent-skills trailer in commit message:\n%s", commitMsg)
	}
	if !strings.Contains(commitMsg, "Mixtape-Agent: skill-agent") {
		t.Fatalf("expected Mixtape-Agent: skill-agent trailer in commit message:\n%s", commitMsg)
	}
	if !strings.Contains(commitMsg, "Mixtape-Cli-Token: ") {
		t.Fatalf("expected Mixtape-Cli-Token: audit trailer in CLI commit message:\n%s", commitMsg)
	}

	// 5. Owner browser session (+ CSRF + same-origin) updates skills cleanly (and clearing with [] works).
	maskedCSRF := webauth.MaskCSRF(th.csrf)
	putOwner := newReq(http.MethodPut, "/api/admin/agents/skill-agent/skills", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"skills": []string{},
	})))
	putOwner.Header.Set("Cookie", th.session)
	putOwner.Header.Set("Origin", testOrigin)
	putOwner.Header.Set("X-Mixtape-CSRF", maskedCSRF)
	recOwner := th.do(putOwner)
	if recOwner.Code != http.StatusOK {
		t.Fatalf("PUT skills (owner clear) status=%d body=%s", recOwner.Code, recOwner.Body.String())
	}
	ownerCommitMsg := runGitTest(t, th.knowledge, "log", "-1", "--format=%B")
	if !strings.Contains(ownerCommitMsg, "Mixtape-Change: agent-skills") || strings.Contains(ownerCommitMsg, "Mixtape-Cli-Token:") {
		t.Fatalf("unexpected owner commit trailers:\n%s", ownerCommitMsg)
	}
	var respOwner map[string]any
	if uErr := json.Unmarshal(recOwner.Body.Bytes(), &respOwner); uErr != nil {
		t.Fatalf("unmarshal owner skills resp: %v", uErr)
	}
	if len(mustSlice(t, respOwner["skills"], "skills")) != 0 {
		t.Fatalf("expected empty skills after clear, got %+v", respOwner["skills"])
	}
	rawCfgCleared, err := os.ReadFile(filepath.Join(th.knowledge, "workspaces", "skill-agent", "workspace.toml")) //nolint:gosec // test file
	if err != nil {
		t.Fatalf("read cleared workspace.toml: %v", err)
	}
	if strings.Contains(string(rawCfgCleared), "skills =") {
		t.Fatalf("expected skills key omitted when cleared:\n%s", string(rawCfgCleared))
	}
}

func TestLocalOpenBotTwoWayInstructionsAllowlist(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("machine-ob", "dev", "")
	if err != nil {
		t.Fatalf("pair machine-ob: %v", err)
	}

	// Connect a local OpenBot workspace (no Endpoint).
	createReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"slug":        "ob-local",
		"provider":    "openbot",
		"machine":     "machine-ob",
		"external_id": "ag-local-1",
	})))
	createReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(createReq); rec.Code != http.StatusOK {
		t.Fatalf("connect ob-local status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Seed baseline via POST /api/agents/sync.
	syncReq := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
		Slug: "ob-local",
		Snapshot: coreagents.RemoteSnapshot{
			Provider:          coreagents.ProviderOpenBot,
			ExternalID:        "ag-local-1",
			FetchedAt:         1700000100,
			CompleteInventory: true,
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Base Instructions\n"},
				{RelPath: "memory/ops.md", Kind: coreagents.FileKindMemory, Content: "# Base Memory\n"},
				{RelPath: "routines/daily.md", Kind: coreagents.FileKindRoutine, Content: "# Base Routine\n"},
			},
		},
	})))
	syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(syncReq); rec.Code != http.StatusOK {
		t.Fatalf("seed sync status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 1. Trust asymmetry still holds: CLI token cannot upgrade local OpenBot to two-way.
	cliUp := newReq(http.MethodPost, "/api/admin/agents/ob-local/mode", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"mode":    "two-way",
		"confirm": true,
	})))
	cliUp.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(cliUp); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for CLI upgrade on local OpenBot, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Owner passkey session + CSRF + confirm=true CAN upgrade local OpenBot to two-way!
	maskedCSRF := webauth.MaskCSRF(th.csrf)
	ownerUp := newReq(http.MethodPost, "/api/admin/agents/ob-local/mode", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"mode":    "two-way",
		"confirm": true,
	})))
	ownerUp.Header.Set("Cookie", th.session)
	ownerUp.Header.Set("Origin", testOrigin)
	ownerUp.Header.Set("X-Mixtape-CSRF", maskedCSRF)
	if rec := th.do(ownerUp); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for owner passkey upgrade on local OpenBot, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Edit INSTRUCTIONS.md, memory/ops.md, and routines/daily.md locally in Knowledge.
	wsDir := filepath.Join(th.knowledge, "workspaces", "ob-local")
	if err := os.WriteFile(filepath.Join(wsDir, "INSTRUCTIONS.md"), []byte("# Updated Instructions\n"), 0o600); err != nil {
		t.Fatalf("edit INSTRUCTIONS.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "memory", "ops.md"), []byte("# Local Memory Drift\n"), 0o600); err != nil {
		t.Fatalf("edit memory/ops.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "routines", "daily.md"), []byte("# Local Routine Drift\n"), 0o600); err != nil {
		t.Fatalf("edit routines/daily.md: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "workspaces/ob-local")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Edit local OpenBot files")

	// 4. Push preview includes ONLY INSTRUCTIONS.md (refusing memory/ops.md and routines/daily.md as read-only backup).
	prevReq := newReq(http.MethodPost, "/api/admin/agents/ob-local/push/preview", nil)
	prevReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	prevRec := th.do(prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("push/preview status=%d body=%s", prevRec.Code, prevRec.Body.String())
	}
	var prev map[string]any
	if err := json.Unmarshal(prevRec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	if prev["can_execute"] != true {
		t.Fatalf("expected can_execute=true for local OpenBot INSTRUCTIONS.md push, got %+v", prev)
	}
	items := mustSlice(t, prev["items"], "items")
	if len(items) != 1 {
		t.Fatalf("expected exactly 1 pushable item (INSTRUCTIONS.md), got %+v", items)
	}
	item0, ok0 := items[0].(map[string]any)
	if !ok0 || item0["rel_path"] != "INSTRUCTIONS.md" {
		t.Fatalf("expected INSTRUCTIONS.md only, got %+v", items[0])
	}
	planHash := mustString(t, prev["plan_hash"], "plan_hash")

	// 5. Push execute queues ONLY INSTRUCTIONS.md for machine-ob.
	execReq := newReq(http.MethodPost, "/api/admin/agents/ob-local/push", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"plan_hash": planHash,
	})))
	execReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	execRec := th.do(execReq)
	if execRec.Code != http.StatusOK {
		t.Fatalf("push execute status=%d body=%s", execRec.Code, execRec.Body.String())
	}

	pollReq := newReq(http.MethodGet, "/api/agents/pending-pushes", nil)
	pollReq.Header.Set("Authorization", "Bearer "+paired.Token)
	pollRec := th.do(pollReq)
	if pollRec.Code != http.StatusOK {
		t.Fatalf("pending-pushes status=%d body=%s", pollRec.Code, pollRec.Body.String())
	}
	var pollResp struct {
		Pushes []QueuedAgentPush `json:"pushes"`
	}
	if err := json.Unmarshal(pollRec.Body.Bytes(), &pollResp); err != nil {
		t.Fatalf("unmarshal pending-pushes: %v", err)
	}
	if len(pollResp.Pushes) != 1 || len(pollResp.Pushes[0].Files) != 1 || pollResp.Pushes[0].Files[0].RelPath != "INSTRUCTIONS.md" {
		t.Fatalf("expected 1 queued push with ONLY INSTRUCTIONS.md, got %+v", pollResp.Pushes)
	}

	// 6. Direct saveQueuedAgentPush defense-in-depth MUST refuse non-INSTRUCTIONS.md files for local OpenBot.
	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	if err := th.state.saveQueuedAgentPush(QueuedAgentPush{
		ID:        "abcdefabcdefabcdefabcdefabcdef01",
		Slug:      "ob-local",
		Provider:  coreagents.ProviderOpenBot,
		Machine:   "machine-ob",
		CreatedAt: now,
		ExpiresAt: now + agentPushQueueTTLSecs,
		Files:     []coreagents.RemoteFile{{RelPath: "memory/ops.md", Kind: coreagents.FileKindMemory, Content: "# Denied\n"}},
	}, now); err == nil {
		t.Fatalf("expected saveQueuedAgentPush to refuse memory/ops.md on local OpenBot")
	}
}

func TestCoreMCPBackupAgentWorkspaceDotLifecycleAndSecurity(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Seed existing OpenBot, GrokBot, and Muse workspaces to test strict provider isolation.
	for _, seed := range []struct {
		slug     string
		provider string
	}{
		{"ob-iso", "openbot"},
		{"gb-iso", "grokbot"},
		{"ms-iso", "muse"},
	} {
		req := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"slug":         seed.slug,
			"provider":     seed.provider,
			"display_name": "Protected " + seed.provider,
		})))
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		rec := th.do(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("seed %s: %d %s", seed.slug, rec.Code, rec.Body.String())
		}
	}

	// Mint a real OAuth 2.1 mixtape:read token via PKCE S256 flow to verify
	// backup_agent_workspace is hidden from tools/list and refused on tools/call.
	redirectURI := "http://127.0.0.1:49156/cb"
	regRec := th.do(newReq(http.MethodPost, "/oauth/register", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"client_name":                "DotRO",
		"redirect_uris":              []string{redirectURI},
		"token_endpoint_auth_method": "none",
	}))))
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register oauth client: %d %s", regRec.Code, regRec.Body.String())
	}
	var regResp map[string]any
	if err := json.Unmarshal(regRec.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("decode regResp: %v", err)
	}
	clientID := mustString(t, regResp["client_id"], "client_id")
	verifier := "dot-ro-verifier-123456789012345678901234567890123456"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	form := url.Values{
		"csrf":                  {webauth.MaskCSRF(th.csrf)},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"state":                 {"st-dot-ro"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"requested_scope":       {OAuthScopeRead},
		"scope":                 {"read"},
		"decision":              {"allow"},
		"resource":              {testOrigin + "/mcp"},
	}
	authReq := newReq(http.MethodPost, "/oauth/authorize", bytes.NewReader([]byte(form.Encode())))
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authReq.Header.Set("Cookie", th.session)
	authReq.Header.Set("Origin", testOrigin)
	authRec := th.do(authReq)
	if authRec.Code != http.StatusSeeOther {
		t.Fatalf("oauth authorize: %d %s", authRec.Code, authRec.Body.String())
	}
	locURL, err := url.Parse(authRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {locURL.Query().Get("code")},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
		"resource":      {testOrigin + "/mcp"},
	}
	tokReq := newReq(http.MethodPost, "/oauth/token", bytes.NewReader([]byte(tokForm.Encode())))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := th.do(tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("oauth token: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp map[string]any
	if uErr := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); uErr != nil {
		t.Fatalf("decode token: %v", uErr)
	}
	roToken := mustString(t, tokResp["access_token"], "access_token")

	// 1. Under mixtape:read, backup_agent_workspace MUST be hidden from tools/list AND refused on tools/call.
	rec, roList := th.mcpCall("/mcp", roToken, "tools/list", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("ro tools/list: %d", rec.Code)
	}
	for _, item := range mustSlice(t, mustMap(t, roList["result"], "result")["tools"], "tools") {
		if mustString(t, mustMap(t, item, "tool")["name"], "name") == "backup_agent_workspace" {
			t.Fatal("backup_agent_workspace must be hidden under mixtape:read scope")
		}
	}
	rec, roCall := th.mcpCall("/mcp", roToken, "tools/call", map[string]any{
		"name": "backup_agent_workspace",
		"arguments": map[string]any{
			"slug": "dot-ro-denied",
			"files": []map[string]any{
				{"path": "INSTRUCTIONS.md", "content": "# Should not write\n"},
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("ro tools/call: %d", rec.Code)
	}
	if mustMap(t, roCall["result"], "result")["isError"] != true {
		t.Fatalf("expected isError=true calling backup_agent_workspace under mixtape:read, got %+v", roCall)
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "dot-ro-denied")); !os.IsNotExist(statErr) {
		t.Fatalf("read-only call must not create workspace directory")
	}

	// Issue a write-capable gateway token for full lifecycle tests.
	paired, err := th.state.Writer.Clients.Pair("dot-host", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gateway token: %v", err)
	}

	callBackup := func(args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		rec, resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
			"name":      "backup_agent_workspace",
			"arguments": args,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("backup_agent_workspace HTTP %d: %s", rec.Code, rec.Body.String())
		}
		res := mustMap(t, resp["result"], "result")
		isErrVal, okBool := res["isError"].(bool)
		isErr := okBool && isErrVal
		txt := mustString(t, mustMap(t, mustSlice(t, res["content"], "content")[0], "c0")["text"], "text")
		if isErr {
			return nil, true, txt
		}
		var parsed map[string]any
		if uErr := json.Unmarshal([]byte(txt), &parsed); uErr != nil {
			t.Fatalf("decode backup response JSON: %v\n%s", uErr, txt)
		}
		return parsed, false, txt
	}

	// 2. Provider isolation: MUST refuse overwriting existing openbot, grokbot, and muse workspaces.
	for _, existingSlug := range []string{"ob-iso", "gb-iso", "ms-iso"} {
		_, isErr, errTxt := callBackup(map[string]any{
			"slug": existingSlug,
			"files": []map[string]any{
				{"path": "INSTRUCTIONS.md", "content": "# Hijack\n"},
			},
		})
		if !isErr || !strings.Contains(errTxt, "backup_agent_workspace only writes Dot workspaces") {
			t.Fatalf("expected provider mismatch refusal for %s, got isErr=%v txt=%q", existingSlug, isErr, errTxt)
		}
		if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", existingSlug, "INSTRUCTIONS.md")); !os.IsNotExist(statErr) {
			t.Fatalf("refused backup wrote file into non-dot workspace %s", existingSlug)
		}
	}

	// 3. Secret detection: MUST reject entire call naming offending path with ZERO secret leakage and ZERO disk writes.
	syntheticSecret := "sk-" + "proj-" + strings.Repeat("A9b2C3d4", 6)
	_, isErr, secTxt := callBackup(map[string]any{
		"slug":         "dot-secret-test",
		"display_name": "Dot Secret Test",
		"files": []map[string]any{
			{"path": "INSTRUCTIONS.md", "content": "# Safe instructions\n"},
			{"path": "memory/leaked.md", "content": "API_KEY=" + syntheticSecret + "\n"},
		},
	})
	if !isErr {
		t.Fatal("expected secret-bearing backup to be refused")
	}
	if !strings.Contains(secTxt, "memory/leaked.md") {
		t.Fatalf("expected offending path memory/leaked.md in refusal message, got %q", secTxt)
	}
	if strings.Contains(secTxt, syntheticSecret) {
		t.Fatalf("refusal message MUST NEVER echo secret value: %q", secTxt)
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "dot-secret-test")); !os.IsNotExist(statErr) {
		t.Fatal("secret-refused backup must not create workspace or write safe sibling files")
	}

	// 4. Path traversal, workspace.toml, dotfiles, and non-allowlisted paths MUST all be rejected.
	for _, badPath := range []string{
		"../outside.md",
		"workspace.toml",
		".hidden.md",
		"memory/.secret.md",
		"README.md",
		"channels/general.md",
		"routines/run.sh",
	} {
		_, badIsErr, badTxt := callBackup(map[string]any{
			"slug": "dot-bad-path",
			"files": []map[string]any{
				{"path": badPath, "content": "# Bad\n"},
			},
		})
		if !badIsErr {
			t.Fatalf("expected bad path %q to be refused, got ok (%s)", badPath, badTxt)
		}
	}

	mustNum := func(m map[string]any, key string) int {
		t.Helper()
		f, okNum := m[key].(float64)
		if !okNum {
			t.Fatalf("expected numeric %q in %+v", key, m)
		}
		return int(f)
	}

	// 5. Create new Dot workspace on first call + commit with Mixtape-Change: mcp + update AgentStates.
	out1, isErr, txt1 := callBackup(map[string]any{
		"slug":         "dot-main",
		"display_name": "Dot · Personal",
		"files": []map[string]any{
			{"path": "INSTRUCTIONS.md", "content": "# Dot Personal\n\nKeep daily triage calm.\n"},
			{"path": "memory/prefs.md", "content": "# Preferences\n\nPrefers concise bullet summaries.\n"},
			{"path": "routines/morning.md", "content": "# Morning brief\n\n- **Schedule:** cron `0 8 * * *`\n"},
			{"path": "skills.md", "content": "# Skills\n\n- `mixtape`\n"},
			{"path": "mcp-servers.md", "content": "# MCP Servers\n\n- `mixtape` (Remote MCP OAuth)\n"},
		},
	})
	if isErr {
		t.Fatalf("first Dot backup failed: %s", txt1)
	}
	if out1["created"] != true || out1["committed"] != true || out1["provider"] != "dot" {
		t.Fatalf("unexpected first backup output: %+v", out1)
	}
	if mustNum(out1, "written") != 5 {
		t.Fatalf("expected written=5, got %+v", out1)
	}

	// Verify git commit carries Mixtape-Change: mcp trailer.
	logCmd := exec.CommandContext(t.Context(), "git", "-C", th.knowledge, "log", "-1", "--format=%B") // #nosec G204 -- test dir
	logOut, err := logCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v\n%s", err, string(logOut))
	}
	if !strings.Contains(string(logOut), "Mixtape-Change: mcp") {
		t.Fatalf("expected Mixtape-Change: mcp trailer in commit:\n%s", string(logOut))
	}

	// Verify AgentStates recorded LastSyncAt and 5 files.
	st, ok, stErr := th.state.AgentStates.Load("dot-main")
	if stErr != nil || !ok || st.Provider != coreagents.ProviderDot || st.LastSyncAt <= 0 || len(st.Files) != 5 {
		t.Fatalf("unexpected AgentState after first Dot backup: ok=%v err=%v st=%+v", ok, stErr, st)
	}

	// 6. Incremental update (replace_missing omitted/false) preserves untouched memory/prefs.md and routines/morning.md.
	out2, isErr, txt2 := callBackup(map[string]any{
		"slug": "dot-main",
		"files": []map[string]any{
			{"path": "INSTRUCTIONS.md", "content": "# Dot Personal v2\n\nUpdated instructions.\n"},
			{"path": "memory/new-note.md", "content": "# New Note\n\nAdded incrementally.\n"},
		},
	})
	if isErr {
		t.Fatalf("incremental Dot backup failed: %s", txt2)
	}
	if out2["created"] != false || mustNum(out2, "written") != 2 || mustNum(out2, "removed") != 0 || mustNum(out2, "file_count") != 6 {
		t.Fatalf("unexpected incremental backup output: %+v", out2)
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "dot-main", "memory", "prefs.md")); statErr != nil {
		t.Fatalf("incremental backup must preserve untouched memory/prefs.md: %v", statErr)
	}

	// 7. Full mirror update (replace_missing: true) removes omitted files while preserving workspace.toml.
	out3, isErr, txt3 := callBackup(map[string]any{
		"slug":            "dot-main",
		"replace_missing": true,
		"files": []map[string]any{
			{"path": "INSTRUCTIONS.md", "content": "# Dot Personal v3\n\nMirrored snapshot.\n"},
			{"path": "memory/only-note.md", "content": "# Only Note\n\nFull mirror.\n"},
		},
	})
	if isErr {
		t.Fatalf("replace_missing Dot backup failed: %s", txt3)
	}
	if mustNum(out3, "written") != 2 || mustNum(out3, "removed") != 5 || mustNum(out3, "file_count") != 2 {
		t.Fatalf("unexpected replace_missing backup output: %+v", out3)
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "dot-main", "memory", "prefs.md")); !os.IsNotExist(statErr) {
		t.Fatalf("replace_missing=true should remove omitted memory/prefs.md")
	}
	if _, statErr := os.Stat(filepath.Join(th.knowledge, "workspaces", "dot-main", "workspace.toml")); statErr != nil {
		t.Fatalf("replace_missing=true must preserve workspace.toml: %v", statErr)
	}

	// 8. Portable .zip export succeeds on the backed-up Dot workspace.
	zipReq := newReq(http.MethodGet, "/api/admin/agents/dot-main/bundle.zip", nil)
	zipReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	zipRec := th.do(zipReq)
	if zipRec.Code != http.StatusOK {
		t.Fatalf("GET bundle.zip for dot-main = %d: %s", zipRec.Code, zipRec.Body.String())
	}
	zr, zErr := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if zErr != nil {
		t.Fatalf("zip.NewReader: %v", zErr)
	}
	zipNames := map[string]bool{}
	for _, zf := range zr.File {
		zipNames[zf.Name] = true
	}
	for _, want := range []string{"manifest.json", "INSTRUCTIONS.md", "memory/only-note.md"} {
		if !zipNames[want] {
			t.Fatalf("Dot bundle.zip missing %q (got %+v)", want, zipNames)
		}
	}

	// 9. list_agent_workspaces(provider="dot"), read_agent_workspace, and preview_agent_migration work cleanly.
	_, listDotResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "list_agent_workspaces",
		"arguments": map[string]any{"provider": "dot"},
	})
	listDotTxt := mustString(t, mustMap(t, mustSlice(t, mustMap(t, listDotResp["result"], "result")["content"], "content")[0], "c0")["text"], "text")
	if !strings.Contains(listDotTxt, `"dot-main"`) || strings.Contains(listDotTxt, `"ob-iso"`) {
		t.Fatalf("unexpected list_agent_workspaces(provider=dot): %s", listDotTxt)
	}

	_, migResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "preview_agent_migration",
		"arguments": map[string]any{
			"slug":   "dot-main",
			"target": "openbot",
		},
	})
	migTxt := mustString(t, mustMap(t, mustSlice(t, mustMap(t, migResp["result"], "result")["content"], "content")[0], "c0")["text"], "text")
	if !strings.Contains(migTxt, `"plan_hash"`) {
		t.Fatalf("unexpected preview_agent_migration(dot -> openbot): %s", migTxt)
	}

	// 10. Two-way mode upgrade, remote pull, and remote probe MUST refuse Dot cleanly.
	if _, _, status, mErr := th.state.SetAgentSyncMode(t.Context(), OwnerActor(http.Header{"Cookie": {th.session}, "Origin": {testOrigin}}, webauth.MaskCSRF(th.csrf)), "dot-main", coreagents.SyncModeTwoWay, AgentModeUpdateOptions{
		Confirm:         true,
		PasskeyVerified: true,
	}); mErr == nil || status != http.StatusBadRequest {
		t.Fatalf("SetAgentSyncMode(dot, two-way) = (%d, %v), want 400 error", status, mErr)
	}
	if _, status, errMsg := th.state.SyncRemoteAgentWorkspace(t.Context(), "dot-main"); errMsg == "" || status != http.StatusBadRequest {
		t.Fatalf("SyncRemoteAgentWorkspace(dot) = (%d, %q), want 400 error", status, errMsg)
	}
	if _, status, errMsg := th.state.ProbeRemoteAgents(t.Context(), "dot", "https://dot.example.test", false, "", nil, "", ""); errMsg == "" || status != http.StatusBadRequest {
		t.Fatalf("ProbeRemoteAgents(dot) = (%d, %q), want 400 error", status, errMsg)
	}
}

func TestAgentSyncUpdatesDisplayNameOnRename(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("sync-host", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	const agentUUID = "agent-22ad25e0-6b93-4f29-a833-b9f0dcfcb936"

	// 1. Connect an OpenBot workspace named "Atlas" with slug "atlas".
	connectReq := newReq(http.MethodPost, "/api/admin/agents", bytes.NewReader(mustMarshalJSON(t, AgentConnectRequest{
		Slug:        "atlas",
		Provider:    "openbot",
		DisplayName: "Atlas",
		Mode:        "backup",
		Machine:     "sync-host",
		ExternalID:  agentUUID,
	})))
	connectReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(connectReq); rec.Code != http.StatusOK {
		t.Fatalf("connect atlas = %d: %s", rec.Code, rec.Body.String())
	}

	postSync := func(snap coreagents.RemoteSnapshot) (int, AgentSyncResponse, string) {
		t.Helper()
		req := newReq(http.MethodPost, "/api/agents/sync", bytes.NewReader(mustMarshalJSON(t, AgentSyncRequest{
			Slug:     "atlas",
			Snapshot: snap,
		})))
		req.Header.Set("Authorization", "Bearer "+paired.Token)
		rec := th.do(req)
		var resp AgentSyncResponse
		if rec.Code == http.StatusOK {
			if decErr := json.Unmarshal(rec.Body.Bytes(), &resp); decErr != nil {
				t.Fatalf("decode sync response: %v", decErr)
			}
		}
		return rec.Code, resp, rec.Body.String()
	}

	gitCommitCount := func() int {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", "-C", th.knowledge, "rev-list", "--count", "HEAD") // #nosec G204 -- test dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git rev-list --count HEAD: %v\n%s", err, string(out))
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatalf("parse commit count %q: %v", string(out), err)
		}
		return n
	}

	readCfg := func() coreagents.WorkspaceConfig {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(th.knowledge, "workspaces", "atlas", "workspace.toml")) //nolint:gosec // test reads temp workspace
		if err != nil {
			t.Fatalf("read workspace.toml: %v", err)
		}
		cfg, err := coreagents.ParseWorkspaceConfig(kernel.Slug("atlas"), string(raw))
		if err != nil {
			t.Fatalf("ParseWorkspaceConfig: %v\n%s", err, string(raw))
		}
		return cfg
	}

	// 2. First sync with "Atlas" commits INSTRUCTIONS.md.
	firstSnap := coreagents.RemoteSnapshot{
		Provider:          coreagents.ProviderOpenBot,
		ExternalID:        agentUUID,
		DisplayName:       "Atlas",
		CompleteInventory: true,
		Files: []coreagents.RemoteFile{
			{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Atlas\n"},
		},
	}
	code, resp, body := postSync(firstSnap)
	if code != http.StatusOK || !resp.Committed || resp.Written != 1 {
		t.Fatalf("first sync = (%d, %+v, %s), want 200 committed written=1", code, resp, body)
	}
	commitsBeforeRename := gitCommitCount()

	// 3. Rename sync ("Atlas" -> "Beacon") with same agent_id and unchanged files updates workspace.toml,
	// commits to git preserving slug and history, and invalidates Hub state immediately.
	renameSnap := firstSnap
	renameSnap.DisplayName = "Beacon"
	code, resp, body = postSync(renameSnap)
	if code != http.StatusOK || !resp.Committed {
		t.Fatalf("rename sync = (%d, %+v, %s), want 200 committed=true", code, resp, body)
	}
	if cfg := readCfg(); cfg.DisplayName != "Beacon" || cfg.Slug != "atlas" || cfg.ExternalID != agentUUID {
		t.Fatalf("post-rename workspace.toml mismatch: %+v", cfg)
	}
	if gotCommits := gitCommitCount(); gotCommits != commitsBeforeRename+1 {
		t.Fatalf("git commit count = %d, want %d (history preserved)", gotCommits, commitsBeforeRename+1)
	}
	view, ok := loadWorkspaceViewBySlug(th.knowledge, kernel.Slug("atlas"))
	if !ok || view.Config.DisplayName != "Beacon" {
		t.Fatalf("loadWorkspaceViewBySlug after rename = (%v, %+v), want DisplayName=Beacon", ok, view.Config)
	}

	// 4. Re-syncing identical "Beacon" is a clean no-op.
	code, resp, body = postSync(renameSnap)
	if code != http.StatusOK || resp.Committed {
		t.Fatalf("identical re-sync = (%d, %+v, %s), want 200 committed=false", code, resp, body)
	}

	// 5. Missing provider display_name ("") MUST NOT blank out existing DisplayName or overwrite with UUID.
	emptyNameSnap := renameSnap
	emptyNameSnap.DisplayName = ""
	code, resp, body = postSync(emptyNameSnap)
	if code != http.StatusOK || resp.Committed {
		t.Fatalf("empty display_name sync = (%d, %+v, %s), want 200 committed=false", code, resp, body)
	}
	if cfg := readCfg(); cfg.DisplayName != "Beacon" {
		t.Fatalf("empty display_name blanked out workspace.toml DisplayName: %+v", cfg)
	}

	// 6. Invalid (control chars, over-length, whitespace-only) and secret-like display_name values are rejected.
	syntheticSecret := "ghp_" + strings.Repeat("A1b2C3d4E", 4)
	for _, badName := range []string{
		"Beacon\nEvil",
		"Beacon\x00Evil",
		"   ",
		strings.Repeat("x", coreagents.MaxDisplayNameLen+1),
		syntheticSecret,
	} {
		badSnap := renameSnap
		badSnap.DisplayName = badName
		badCode, _, badBody := postSync(badSnap)
		if badCode != http.StatusBadRequest {
			t.Errorf("bad display_name %q: got HTTP %d body=%s, want 400", badName, badCode, badBody)
		}
	}
	if cfg := readCfg(); cfg.DisplayName != "Beacon" {
		t.Fatalf("rejected display_name mutated workspace.toml: %+v", cfg)
	}
}
