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
	"strconv"
	"strings"
	"sync"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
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
