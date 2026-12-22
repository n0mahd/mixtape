package hubapi

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/dream"
)

func TestCoreMCPAll42ToolsRegisteredAndScoped(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Enable Artifacts (via mixtape/artifacts.toml) and Subagents (via settings)
	// so tools/list exposes the full 42-tool surface.
	artFile := filepath.Join(th.knowledge, artifacts.ArtifactsFile)
	if err := os.MkdirAll(filepath.Dir(artFile), 0o750); err != nil {
		t.Fatalf("mkdir mixtape: %v", err)
	}
	if err := os.WriteFile(artFile, []byte("enabled = true\n"), 0o600); err != nil {
		t.Fatalf("write artifacts.toml: %v", err)
	}
	settings := th.state.Writer.Settings()
	settings.Subagents = true
	if err := th.state.Writer.SaveSettings(settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	// Verify static catalog has exactly 42 unique tools (24 read + 18 write).
	all := AllCoreMCPTools()
	if len(all) != 42 {
		t.Fatalf("expected exactly 42 Core MCP tools, got %d", len(all))
	}
	readCount, writeCount := 0, 0
	seen := map[string]struct{}{}
	for _, td := range all {
		if _, dup := seen[td.Name]; dup {
			t.Fatalf("duplicate Core MCP tool %q", td.Name)
		}
		seen[td.Name] = struct{}{}
		switch {
		case IsReadOnlyTool(td.Name):
			readCount++
		case IsWriteTool(td.Name):
			writeCount++
		default:
			t.Fatalf("tool %q is neither read-only nor write", td.Name)
		}
	}
	if readCount != 24 || writeCount != 18 {
		t.Fatalf("expected 24 read + 18 write tools, got %d read + %d write", readCount, writeCount)
	}
	for _, forbidden := range []string{"upsert_hook", "approve_proposal", "dismiss_flag"} {
		if _, exists := seen[forbidden]; exists {
			t.Fatalf("forbidden tool %q must never be exposed to agents", forbidden)
		}
	}

	// Issue a paired machine gateway token and call /gateway/mixtape tools/list.
	paired, err := th.state.Writer.Clients.Pair("workstation", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gateway token: %v", err)
	}

	rec, initResp := th.mcpCall("/gateway/mixtape", gwTok, "initialize", map[string]any{
		"protocolVersion": "2025-03-26",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize status=%d body=%s", rec.Code, rec.Body.String())
	}
	initRes := mustMap(t, initResp["result"], "init result")
	if initRes["instructions"] == "" {
		t.Fatalf("expected non-empty initialize instructions")
	}

	rec, listResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/list", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/list status=%d body=%s", rec.Code, rec.Body.String())
	}
	resMap := mustMap(t, listResp["result"], "tools/list result")
	toolsSlice := mustSlice(t, resMap["tools"], "tools")
	if len(toolsSlice) != 42 {
		t.Fatalf("expected 42 tools over /gateway/mixtape tools/list, got %d", len(toolsSlice))
	}
}

func TestCoreMCPAgentCannotSelfApproveProposalsOrHooks(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gateway token: %v", err)
	}

	// Agent calls propose_hook: must stage outside git (never commit live).
	rec, resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "propose_hook",
		"arguments": map[string]any{
			"name":        "audit-guard",
			"event":       "pre-tool-use",
			"description": "Audit shell tool invocations",
			"script":      "#!/bin/sh\nexit 0\n",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("propose_hook status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := extractToolJSON(t, resp)
	if payload["staged"] != true || payload["committed"] != false {
		t.Fatalf("propose_hook must stage without committing: %+v", payload)
	}
	propID := mustString(t, payload["id"], "proposal id")
	if propID == "" {
		t.Fatalf("expected staged proposal id, got %+v", payload)
	}
	stored, ok := th.state.Writer.Proposals.Get(propID)
	if !ok || !stored.IsAgent() {
		t.Fatalf("expected stored proposal with IsAgent()==true")
	}

	// Agent actor MUST be refused from approving or declining ANY staged proposal/hook.
	if _, _, aerr := ApproveProposal(th.state, AgentActor("laptop"), propID); aerr == nil {
		t.Fatalf("SECURITY VIOLATION: agent was allowed to self-approve staged hook proposal")
	}
	if derr := DeclineProposal(th.state, AgentActor("laptop"), propID, "nope"); derr == nil {
		t.Fatalf("SECURITY VIOLATION: agent was allowed to decline staged hook proposal")
	}

	// Hook file must still not exist in Knowledge git repo.
	if _, serr := os.Stat(filepath.Join(th.knowledge, "hooks", "audit-guard", "hook.toml")); !os.IsNotExist(serr) {
		t.Fatalf("staged hook must not exist in git before owner approval")
	}

	// Owner CLI actor CAN approve the staged hook proposal.
	cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
	if !ok {
		t.Fatalf("failed to verify CLI token")
	}
	outcome, _, err := ApproveProposal(th.state, CLIActor(cliAuth), propID)
	if err != nil || !outcome.Committed {
		t.Fatalf("owner CLI approval failed: outcome=%+v err=%v", outcome, err)
	}
	if _, err := os.Stat(filepath.Join(th.knowledge, "hooks", "audit-guard", "hook.toml")); err != nil {
		t.Fatalf("approved hook should now exist in Knowledge: %v", err)
	}
}

func TestCoreMCPProposeEditObeysThreeWayDreamingScopesAndDecision0109(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gateway token: %v", err)
	}

	writeDream := func(mem, inst, skills dream.ScopeMode) {
		t.Helper()
		cfg := dream.DefaultConfig()
		cfg.Enabled = true
		cfg.Scopes = dream.Scopes{Memory: mem, Instructions: inst, Skills: skills}
		cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
		if !ok {
			t.Fatalf("cli auth failed")
		}
		if _, serr := SaveDreamConfig(th.state, CLIActor(cliAuth), cfg, false); serr != nil {
			t.Fatalf("SaveDreamConfig: %v", serr)
		}
	}

	// 1. Memory = Off -> automated propose_edit MUST be refused (isError: true).
	writeDream(dream.ScopeOff, dream.ScopeOff, dream.ScopeOff)
	_, respOff := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "propose_edit",
		"arguments": map[string]any{
			"target":    "memory",
			"name":      "dream-off-note",
			"content":   "---\nname: dream-off-note\ndescription: test\n---\nBody\n",
			"summary":   "Dreaming off test",
			"automated": true,
		},
	})
	resOff := mustMap(t, respOff["result"], "respOff result")
	if resOff["isError"] != true {
		t.Fatalf("expected isError=true when Dreaming Memory scope is Off, got %+v", respOff)
	}
	if len(th.state.Writer.Proposals.Waiting()) != 0 {
		t.Fatalf("expected 0 proposals staged when scope is Off")
	}

	// 2. Memory = Suggest -> automated propose_edit stages a proposal (committed=false, staged=true).
	writeDream(dream.ScopeSuggest, dream.ScopeOff, dream.ScopeOff)
	_, respSuggest := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "propose_edit",
		"arguments": map[string]any{
			"target":    "memory",
			"name":      "dream-suggest-note",
			"content":   "---\nname: dream-suggest-note\ndescription: test\n---\nSuggested body\n",
			"summary":   "Dreaming suggest test",
			"automated": true,
		},
	})
	sugPayload := extractToolJSON(t, respSuggest)
	if sugPayload["staged"] != true || sugPayload["committed"] != false {
		t.Fatalf("expected staged=true committed=false for Suggest scope: %+v", sugPayload)
	}

	// 3. Memory = On -> automated propose_edit auto-applies directly (committed=true, staged=false).
	writeDream(dream.ScopeOn, dream.ScopeOff, dream.ScopeOn)
	_, respOn := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "propose_edit",
		"arguments": map[string]any{
			"target":    "memory",
			"name":      "dream-on-note",
			"content":   "---\nname: dream-on-note\ndescription: test\n---\nAuto-applied body\n",
			"summary":   "Dreaming on test",
			"automated": true,
		},
	})
	onPayload := extractToolJSON(t, respOn)
	if onPayload["committed"] != true || onPayload["staged"] != false {
		t.Fatalf("expected committed=true staged=false for Memory=On scope: %+v", onPayload)
	}
	if _, err := os.Stat(filepath.Join(th.knowledge, "memory", "dream-on-note.md")); err != nil {
		t.Fatalf("expected dream-on-note.md to be committed: %v", err)
	}

	// 4. Decision 0109 Markdown-only boundary with Skills = On:
	//    (a) Clean Markdown-only skill auto-applies directly.
	_, cleanSkillResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "propose_edit",
		"arguments": map[string]any{
			"target":    "skill",
			"name":      "clean-md-skill",
			"content":   "---\nname: clean-md-skill\ndescription: Clean markdown skill\n---\n# Clean\n",
			"summary":   "Clean markdown skill auto-apply",
			"automated": true,
		},
	})
	cleanSkillPayload := extractToolJSON(t, cleanSkillResp)
	if cleanSkillPayload["committed"] != true {
		t.Fatalf("expected clean Markdown-only skill to auto-apply under Skills=On: %+v", cleanSkillPayload)
	}

	//    (b) Skill containing a non-Markdown script falls back cleanly to staging a proposal.
	_, scriptSkillResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "propose_edit",
		"arguments": map[string]any{
			"target":  "skill",
			"name":    "scripted-skill",
			"content": "---\nname: scripted-skill\ndescription: Has helper script\n---\n# Scripted\n",
			"files": []map[string]any{{
				"path":    "scripts/helper.sh",
				"content": "#!/bin/sh\necho hi\n",
			}},
			"summary":   "Skill with helper script",
			"automated": true,
		},
	})
	scriptSkillPayload := extractToolJSON(t, scriptSkillResp)
	if scriptSkillPayload["committed"] != false || scriptSkillPayload["staged"] != true {
		t.Fatalf("Decision 0109 violated: non-Markdown skill must fall back to staged proposal: %+v", scriptSkillPayload)
	}
}

func extractToolJSON(t *testing.T, rpcResp map[string]any) map[string]any {
	t.Helper()
	res, ok := rpcResp["result"].(map[string]any)
	if !ok {
		t.Fatalf("missing result in MCP response: %+v", rpcResp)
	}
	if res["isError"] == true {
		t.Fatalf("unexpected MCP tool error: %+v", res)
	}
	content, ok := res["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("missing content array: %+v", res)
	}
	first := mustMap(t, content[0], "content[0]")
	text := mustString(t, first["text"], "content[0].text")
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal tool JSON text %q: %v", text, err)
	}
	return out
}

func TestCoreMCPAddSkillFromGitHubRejectsInjectionAndCrossHostRedirects(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gateway token: %v", err)
	}

	var evilHits atomic.Int32
	evilServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, wErr := w.Write([]byte(`{"tree":[]}`))
		ignoreErr(wErr)
	}))
	defer evilServer.Close()

	const validSHA = "0123456789abcdef0123456789abcdef01234567"
	skillBody := "---\nname: gh-clean\ndescription: Imported from mock GitHub\n---\n# Clean\n"
	var mockHits atomic.Int32
	mockGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockHits.Add(1)
		switch {
		case strings.Contains(r.URL.Path, "/repos/acme/redirect-repo/git/trees/"):
			http.Redirect(w, r, evilServer.URL+"/steal", http.StatusFound)
			return
		case strings.Contains(r.URL.Path, "/repos/acme/bad-sha-repo/git/trees/"):
			w.Header().Set("Content-Type", "application/json")
			_, wErr := w.Write([]byte(`{"tree":[{"path":"gh-bad/SKILL.md","type":"blob","mode":"100644","sha":"../../secrets"}]}`))
			ignoreErr(wErr)
			return
		case strings.HasPrefix(r.URL.Path, "/repos/acme/good-repo/git/trees/"):
			w.Header().Set("Content-Type", "application/json")
			_, wErr := w.Write([]byte(`{"tree":[{"path":"gh-clean/SKILL.md","type":"blob","mode":"100644","sha":"` + validSHA + `"}]}`))
			ignoreErr(wErr)
			return
		case r.URL.Path == "/repos/acme/good-repo/git/blobs/"+validSHA:
			w.Header().Set("Content-Type", "application/json")
			encoded := base64.StdEncoding.EncodeToString([]byte(skillBody))
			_, wErr := w.Write([]byte(`{"encoding":"base64","content":"` + encoded + `"}`))
			ignoreErr(wErr)
			return
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockGH.Close()

	th.state.WithGitHubAPIBase(mockGH.URL)

	// 1. Path/query injection in `repo` MUST fail closed before making any HTTP call.
	for _, badRepo := range []string{
		"acme/repo?foo=bar",
		"acme/..",
		"../repo",
		"acme/repo#frag",
		"acme/repo/extra",
		"acme/@evil",
		"acme/bad repo",
	} {
		_, resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
			"name": "add_skill_from_github",
			"arguments": map[string]any{
				"repo": badRepo,
			},
		})
		resMap := mustMap(t, resp["result"], "badRepo result")
		if resMap["isError"] != true {
			t.Fatalf("expected repo %q to be rejected, got %+v", badRepo, resp)
		}
	}

	// 2. Path/query injection in `git_ref` MUST fail closed before making any HTTP call.
	for _, badRef := range []string{
		"../../admin",
		"main?injected=1",
		"main#frag",
		"/leading",
		"trailing/",
		"bad ref",
	} {
		_, resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
			"name": "add_skill_from_github",
			"arguments": map[string]any{
				"repo":    "acme/good-repo",
				"git_ref": badRef,
			},
		})
		resMap := mustMap(t, resp["result"], "badRef result")
		if resMap["isError"] != true {
			t.Fatalf("expected git_ref %q to be rejected, got %+v", badRef, resp)
		}
	}
	if mockHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests for invalid repo/git_ref inputs, got %d", mockHits.Load())
	}

	// 3. Non-40-hex blobSHA returned from remote JSON MUST fail closed without requesting the blob URL.
	hitsBeforeBadSHA := mockHits.Load()
	_, badSHAResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "add_skill_from_github",
		"arguments": map[string]any{
			"repo": "acme/bad-sha-repo",
		},
	})
	badSHARes := mustMap(t, badSHAResp["result"], "badSHA result")
	if badSHARes["isError"] != true {
		t.Fatalf("expected non-hex blobSHA to be rejected, got %+v", badSHAResp)
	}
	if mockHits.Load() != hitsBeforeBadSHA+1 {
		t.Fatalf("expected only 1 tree request (0 blob requests) for bad blobSHA, got %d requests", mockHits.Load()-hitsBeforeBadSHA)
	}

	// 4. Cross-host redirect MUST be refused fail-closed without ever contacting evilServer.
	_, redirResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "add_skill_from_github",
		"arguments": map[string]any{
			"repo": "acme/redirect-repo",
		},
	})
	redirRes := mustMap(t, redirResp["result"], "redirect result")
	if redirRes["isError"] != true {
		t.Fatalf("expected cross-host redirect to be rejected, got %+v", redirResp)
	}
	if evilHits.Load() != 0 {
		t.Fatalf("SECURITY VIOLATION: cross-host redirect contacted evil server %d time(s)", evilHits.Load())
	}

	// 5. Valid owner/repo, valid multi-segment git_ref, and valid 40-hex blobSHA MUST succeed.
	_, okResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "add_skill_from_github",
		"arguments": map[string]any{
			"repo":    "acme/good-repo",
			"git_ref": "refs/heads/main",
		},
	})
	okPayload := extractToolJSON(t, okResp)
	if okPayload["committed"] != true {
		t.Fatalf("expected valid GitHub import to commit skill, got %+v", okPayload)
	}
}

func TestCoreMCPUpsertSkillAutomatedFailsClosedWhenDreamingDisabled(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gateway token: %v", err)
	}

	// Explicitly persist Dreaming config with Enabled=false even with Skills=On.
	cfg := dream.DefaultConfig()
	cfg.Enabled = false
	cfg.Scopes = dream.Scopes{
		Memory:       dream.ScopeOn,
		Instructions: dream.ScopeOn,
		Skills:       dream.ScopeOn,
	}
	cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
	if !ok {
		t.Fatalf("cli auth failed")
	}
	if _, serr := SaveDreamConfig(th.state, CLIActor(cliAuth), cfg, false); serr != nil {
		t.Fatalf("SaveDreamConfig: %v", serr)
	}

	_, resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "upsert_skill",
		"arguments": map[string]any{
			"name":      "dream-disabled-skill",
			"content":   "---\nname: dream-disabled-skill\ndescription: Should fail closed\n---\n# Blocked\n",
			"automated": true,
		},
	})
	resMap := mustMap(t, resp["result"], "upsert_skill disabled result")
	if resMap["isError"] != true {
		t.Fatalf("SECURITY VIOLATION: upsert_skill with automated=true succeeded while Dreaming is disabled: %+v", resp)
	}
	if _, serr := os.Stat(filepath.Join(th.knowledge, "skills", "dream-disabled-skill", "SKILL.md")); !os.IsNotExist(serr) {
		t.Fatalf("skill must not be committed when Dreaming is disabled")
	}
	if len(th.state.Writer.Proposals.Waiting()) != 0 {
		t.Fatalf("expected 0 proposals staged when Dreaming is disabled")
	}
}

func TestCoreMCPArtifactBaseVersionDeletePathsConfigAndReadVersions(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	if err := os.MkdirAll(filepath.Join(th.knowledge, "mixtape"), 0o750); err != nil {
		t.Fatalf("mkdir mixtape: %v", err)
	}
	if err := os.WriteFile(filepath.Join(th.knowledge, "mixtape", "artifacts.toml"), []byte("enabled = true\n"), 0o600); err != nil {
		t.Fatalf("write artifacts.toml: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "mixtape/artifacts.toml")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Enable artifacts")
	th.state.Invalidate()

	paired, err := th.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gw token: %v", err)
	}

	// 1. delete_paths without base_version MUST fail.
	_, badDelResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "publish_artifact",
		"arguments": map[string]any{
			"slug":         "demo-site",
			"delete_paths": []string{"old.html"},
			"files":        []any{},
		},
	})
	if mustMap(t, badDelResp["result"], "badDel")["isError"] != true {
		t.Fatalf("expected error for delete_paths without base_version, got %+v", badDelResp)
	}

	// 2. Publish v1 with two site files + mixtape-artifact.json config.
	_, v1Resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "publish_artifact",
		"arguments": map[string]any{
			"slug":    "demo-site",
			"title":   "Demo",
			"message": "Initial v1",
			"files": []map[string]any{
				{"path": "index.html", "content": "<h1>v1</h1>"},
				{"path": "keep.txt", "content": "stay untouched"},
				{"path": "drop.txt", "content": "to be deleted"},
				{"path": "mixtape-artifact.json", "content": `{"cleanUrls": false, "directoryListing": true}`},
			},
		},
	})
	v1Out := extractToolJSON(t, v1Resp)
	v1Pub := mustMap(t, v1Out["published"], "v1 published")
	if v1Pub["version"] != float64(1) {
		t.Fatalf("expected v1, got %+v", v1Pub)
	}

	// 3. Publish v2 with base_version=1, updating index.html and deleting drop.txt, keeping keep.txt untouched!
	_, v2Resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "publish_artifact",
		"arguments": map[string]any{
			"slug":         "demo-site",
			"base_version": 1,
			"delete_paths": []string{"drop.txt"},
			"message":      "Incremental v2",
			"files": []map[string]any{
				{"path": "index.html", "content": "<h1>v2</h1>"},
			},
		},
	})
	v2Out := extractToolJSON(t, v2Resp)
	if mustMap(t, v2Out["published"], "v2 published")["version"] != float64(2) {
		t.Fatalf("expected v2, got %+v", v2Out)
	}

	// 4. Publish v3 with base_version=2 and EMPTY files (deleting keep.txt).
	_, v3Resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "publish_artifact",
		"arguments": map[string]any{
			"slug":         "demo-site",
			"base_version": 2,
			"delete_paths": []string{"keep.txt"},
			"message":      "Delete-only v3",
			"files":        []any{},
		},
	})
	v3Out := extractToolJSON(t, v3Resp)
	if mustMap(t, v3Out["published"], "v3 published")["version"] != float64(3) {
		t.Fatalf("expected v3, got %+v", v3Out)
	}

	// 5. Verify v2 preserved keep.txt and dropped drop.txt, and never stored mixtape-artifact.json as a served file.
	_, readV2Resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "read_artifact",
		"arguments": map[string]any{
			"slug":    "demo-site",
			"version": 2,
		},
	})
	readV2 := extractToolJSON(t, readV2Resp)
	filesV2 := mustSlice(t, readV2["files"], "v2 files")
	gotPaths := map[string]bool{}
	for _, f := range filesV2 {
		gotPaths[mustString(t, mustMap(t, f, "file")["path"], "path")] = true
	}
	if !gotPaths["index.html"] || !gotPaths["keep.txt"] || gotPaths["drop.txt"] || gotPaths["mixtape-artifact.json"] {
		t.Fatalf("unexpected v2 files: %+v", gotPaths)
	}

	// 6. Verify read_artifact populates versions history array newest-first with full fields.
	versions := mustSlice(t, readV2["versions"], "versions")
	if len(versions) != 3 {
		t.Fatalf("expected 3 versions in history, got %d (%+v)", len(versions), versions)
	}
	firstVer := mustMap(t, versions[0], "newest version")
	if firstVer["version"] != float64(3) || firstVer["message"] != "Delete-only v3" || firstVer["files"] != float64(1) {
		t.Fatalf("unexpected newest version entry: %+v", firstVer)
	}
	if _, hasBy := firstVer["by"]; !hasBy {
		t.Fatalf("expected 'by' field in version history: %+v", firstVer)
	}
	if _, hasAt := firstVer["at"]; !hasAt {
		t.Fatalf("expected 'at' field in version history: %+v", firstVer)
	}
	if _, hasTB := firstVer["total_bytes"]; !hasTB {
		t.Fatalf("expected 'total_bytes' field in version history: %+v", firstVer)
	}
}

func TestCoreMCPListReviewItemsAndBringInAllTypes(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gw token: %v", err)
	}

	// 1. Create outside skill in ~/.claude/skills/ext-skill/SKILL.md.
	skillDir := filepath.Join(th.home, ".claude", "skills", "ext-skill")
	if mErr := os.MkdirAll(skillDir, 0o750); mErr != nil {
		t.Fatalf("mkdir skill: %v", mErr)
	}
	if wErr := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: ext-skill\ndescription: Outside skill\n---\n# Ext Skill\n"), 0o600); wErr != nil {
		t.Fatalf("write outside skill: %v", wErr)
	}

	// 2. Create outside instruction in ~/.claude/CLAUDE.md.
	if wErr := os.WriteFile(filepath.Join(th.home, ".claude", "CLAUDE.md"), []byte("# Claude Local Rules\nAlways write tests.\n"), 0o600); wErr != nil {
		t.Fatalf("write outside CLAUDE.md: %v", wErr)
	}

	// 3. Create outside stray memory note in ~/.claude/projects/-tmp-stray/memory/memo.md.
	strayDir := filepath.Join(th.home, ".claude", "projects", "-tmp-stray", "memory")
	if mErr := os.MkdirAll(strayDir, 0o750); mErr != nil {
		t.Fatalf("mkdir stray memory: %v", mErr)
	}
	if wErr := os.WriteFile(filepath.Join(strayDir, "memo.md"), []byte("# Stray Memo\nRemember this.\n"), 0o600); wErr != nil {
		t.Fatalf("write stray memo: %v", wErr)
	}

	// 4. Create outside subagent in ~/.claude/agents/ext-reviewer.md.
	agentDir := filepath.Join(th.home, ".claude", "agents")
	if mErr := os.MkdirAll(agentDir, 0o750); mErr != nil {
		t.Fatalf("mkdir agents: %v", mErr)
	}
	if wErr := os.WriteFile(filepath.Join(agentDir, "ext-reviewer.md"), []byte("---\nname: ext-reviewer\ndescription: Reviews code\n---\nReview carefully.\n"), 0o600); wErr != nil {
		t.Fatalf("write subagent: %v", wErr)
	}

	// 5. Create outside MCP server (without secret) in ~/.claude.json.
	claudeJSON := `{"mcpServers":{"local-notes":{"command":"npx","args":["-y","notes-mcp"]}}}`
	if wErr := os.WriteFile(filepath.Join(th.home, ".claude.json"), []byte(claudeJSON), 0o600); wErr != nil {
		t.Fatalf("write .claude.json: %v", wErr)
	}
	th.state.Invalidate()

	// list_review_items MUST report all 5 outside item types as fix: "bring_in".
	_, listResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "list_review_items",
		"arguments": map[string]any{},
	})
	listed := extractToolJSON(t, listResp)
	items := mustSlice(t, listed["items"], "items")
	idsByKind := map[string]string{}
	for _, raw := range items {
		it := mustMap(t, raw, "item")
		if it["fix"] == "bring_in" {
			if id, ok := it["id"].(string); ok && id != "" {
				idsByKind[mustString(t, it["kind"], "kind")] = id
			}
		}
	}
	for _, wantKind := range []string{"outside_skill", "outside_instruction", "outside_memory", "outside_subagent", "outside_mcp"} {
		if idsByKind[wantKind] == "" {
			t.Fatalf("expected list_review_items to include bring_in item of kind %q, got %+v", wantKind, items)
		}
	}

	// bring_in all: true MUST bring in all 5 into Knowledge!
	_, bringResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "bring_in",
		"arguments": map[string]any{"all": true},
	})
	bringOut := extractToolJSON(t, bringResp)
	if bringOut["committed"] != true {
		t.Fatalf("expected bring_in to commit non-hook items, got %+v", bringOut)
	}
	for _, rel := range []string{
		"skills/ext-skill/SKILL.md",
		"memory/memo.md",
		"agents/ext-reviewer.md",
		"mcp.toml",
	} {
		if _, statErr := os.Stat(filepath.Join(th.knowledge, filepath.FromSlash(rel))); statErr != nil {
			t.Fatalf("expected %s to exist in Knowledge after bring_in: %v", rel, statErr)
		}
	}
	agentsBytes, err := os.ReadFile(filepath.Join(th.knowledge, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agentsBytes), "Always write tests.") {
		t.Fatalf("expected outside instruction merged into AGENTS.md, got %q (err=%v)", string(agentsBytes), err)
	}
	mcpBytes, err := os.ReadFile(filepath.Join(th.knowledge, "mcp.toml"))
	if err != nil || !strings.Contains(string(mcpBytes), "local-notes") {
		t.Fatalf("expected local-notes in mcp.toml, got %q (err=%v)", string(mcpBytes), err)
	}
}

func TestCoreMCPAddSkillFromGitHubMultiSkillSupportingFilesExecRefusalAndProvenance(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	paired, err := th.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	gwTok, err := th.state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gw token: %v", err)
	}

	const (
		shaAlphaMD    = "1111111111111111111111111111111111111111"
		shaAlphaRef   = "2222222222222222222222222222222222222222"
		shaBetaMD     = "3333333333333333333333333333333333333333"
		shaTreeAlpha  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		shaTreeBeta   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		shaExecScript = "4444444444444444444444444444444444444444"
	)
	blobs := map[string]string{
		shaAlphaMD:    "---\nname: alpha\ndescription: Alpha skill\n---\n# Alpha\n",
		shaAlphaRef:   "# Alpha Reference\nDetailed guide.\n",
		shaBetaMD:     "---\nname: beta\ndescription: Beta skill\n---\n# Beta\n",
		shaExecScript: "#!/bin/sh\necho hi\n",
	}

	ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/acme/multi/git/trees/"):
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"sha": "cccccccccccccccccccccccccccccccccccccccc",
				"tree": []map[string]any{
					{"path": "skills/alpha", "type": "tree", "mode": "040000", "sha": shaTreeAlpha},
					{"path": "skills/alpha/SKILL.md", "type": "blob", "mode": "100644", "sha": shaAlphaMD},
					{"path": "skills/alpha/references/guide.md", "type": "blob", "mode": "100644", "sha": shaAlphaRef},
					{"path": "skills/beta", "type": "tree", "mode": "040000", "sha": shaTreeBeta},
					{"path": "skills/beta/SKILL.md", "type": "blob", "mode": "100644", "sha": shaBetaMD},
				},
			}); encErr != nil {
				t.Errorf("encode multi tree: %v", encErr)
			}
		case strings.HasPrefix(r.URL.Path, "/repos/acme/execrepo/git/trees/"):
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"sha": "dddddddddddddddddddddddddddddddddddddddd",
				"tree": []map[string]any{
					{"path": "skills/alpha/SKILL.md", "type": "blob", "mode": "100644", "sha": shaAlphaMD},
					{"path": "skills/alpha/scripts/run.sh", "type": "blob", "mode": "100755", "sha": shaExecScript},
				},
			}); encErr != nil {
				t.Errorf("encode exec tree: %v", encErr)
			}
		case strings.Contains(r.URL.Path, "/git/blobs/"):
			sha := filepath.Base(r.URL.Path)
			content, ok := blobs[sha]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"encoding": "base64",
				"content":  base64.StdEncoding.EncodeToString([]byte(content)),
			}); encErr != nil {
				t.Errorf("encode blob: %v", encErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghMock.Close()
	th.state.WithGitHubAPIBase(ghMock.URL)

	// 1. Executable supporting file (100755) MUST be refused for an agent.
	_, execResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "add_skill_from_github",
		"arguments": map[string]any{"repo": "acme/execrepo"},
	})
	if mustMap(t, execResp["result"], "exec result")["isError"] != true {
		t.Fatalf("expected 100755 supporting file to be refused for agent, got %+v", execResp)
	}

	// 2. Multi-skill repo MUST install ALL matching skill folders, copy supporting files, and write lock provenance!
	_, okResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "add_skill_from_github",
		"arguments": map[string]any{"repo": "acme/multi", "git_ref": "main"},
	})
	okOut := extractToolJSON(t, okResp)
	if okOut["committed"] != true {
		t.Fatalf("expected multi-skill GitHub install to commit, got %+v", okOut)
	}
	for _, rel := range []string{
		"skills/alpha/SKILL.md",
		"skills/alpha/references/guide.md",
		"skills/beta/SKILL.md",
	} {
		if _, statErr := os.Stat(filepath.Join(th.knowledge, filepath.FromSlash(rel))); statErr != nil {
			t.Fatalf("expected %s installed from GitHub: %v", rel, statErr)
		}
	}

	// Verify global lock provenance written for BOTH skills.
	lockPath := filepath.Join(th.home, ".agents", ".skill-lock.json")
	lockBytes, err := os.ReadFile(lockPath) // #nosec G304 -- temp test path
	if err != nil {
		t.Fatalf("expected global skill lock provenance at %s: %v", lockPath, err)
	}
	var lockDoc map[string]any
	if err := json.Unmarshal(lockBytes, &lockDoc); err != nil {
		t.Fatalf("unmarshal lock file: %v", err)
	}
	lockSkills := mustMap(t, lockDoc["skills"], "lock skills")
	alphaRec := mustMap(t, lockSkills["alpha"], "alpha lock record")
	betaRec := mustMap(t, lockSkills["beta"], "beta lock record")
	if alphaRec["source"] != "acme/multi" || alphaRec["skillFolderHash"] != shaTreeAlpha || alphaRec["skillPath"] != "skills/alpha/SKILL.md" {
		t.Fatalf("unexpected alpha provenance: %+v", alphaRec)
	}
	if betaRec["source"] != "acme/multi" || betaRec["skillFolderHash"] != shaTreeBeta || betaRec["skillPath"] != "skills/beta/SKILL.md" {
		t.Fatalf("unexpected beta provenance: %+v", betaRec)
	}
}
