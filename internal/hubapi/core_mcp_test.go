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

func TestCoreMCPAll35ToolsRegisteredAndScoped(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Enable Artifacts (via mixtape/artifacts.toml) and Subagents (via settings)
	// so tools/list exposes the full 37-tool surface.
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

	// Verify static catalog has exactly 37 unique tools (21 read + 16 write).
	all := AllCoreMCPTools()
	if len(all) != 37 {
		t.Fatalf("expected exactly 37 Core MCP tools, got %d", len(all))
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
	if readCount != 21 || writeCount != 16 {
		t.Fatalf("expected 21 read + 16 write tools, got %d read + %d write", readCount, writeCount)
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
	if len(toolsSlice) != 37 {
		t.Fatalf("expected 37 tools over /gateway/mixtape tools/list, got %d", len(toolsSlice))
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
