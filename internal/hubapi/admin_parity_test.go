package hubapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/store"
)

func doCLIJSON(t *testing.T, th *testHub, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rBody *bytes.Reader
	if body != nil {
		rBody = bytes.NewReader(mustMarshalJSON(t, body))
	}
	var req *http.Request
	if rBody != nil {
		req = newReq(method, path, rBody)
	} else {
		req = newReq(method, path, nil)
	}
	req.Header.Set("Authorization", "Bearer "+th.cliToken)
	return th.do(req)
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode JSON (status %d): %v\nbody=%s", rec.Code, err, rec.Body.String())
	}
	return m
}

func TestAdminAPIWireParityClaudeSettingsDreamActivitySync(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// 1. POST /api/admin/instructions/claude-mode: accepts `value`, fallback `mode`, lists valid choices on error.
	rec := doCLIJSON(t, th, http.MethodPost, "/api/admin/instructions/claude-mode", map[string]any{"value": "alongside"})
	if rec.Code != http.StatusOK {
		t.Fatalf("claude-mode value=alongside status=%d body=%s", rec.Code, rec.Body.String())
	}
	pl, _, err := store.ReadPlacements(th.knowledge)
	if err != nil || pl.Instructions.ClaudeReadsAgentsMd == nil || *pl.Instructions.ClaudeReadsAgentsMd != catalog.ClaudeAgentsMdAlongside {
		t.Fatalf("expected ClaudeReadsAgentsMd=alongside, got %+v err=%v", pl.Instructions.ClaudeReadsAgentsMd, err)
	}

	rec = doCLIJSON(t, th, http.MethodPost, "/api/admin/instructions/claude-mode", map[string]any{"mode": "never"})
	if rec.Code != http.StatusOK {
		t.Fatalf("claude-mode mode=never status=%d body=%s", rec.Code, rec.Body.String())
	}

	badRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/instructions/claude-mode", map[string]any{"value": "bogus"})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid claude-mode, got %d", badRec.Code)
	}
	for _, want := range []string{"alongside", "when-no-claude-md", "never"} {
		if !strings.Contains(badRec.Body.String(), want) {
			t.Fatalf("claude-mode error %q missing %q", badRec.Body.String(), want)
		}
	}

	// 2. GET/PATCH /api/admin/settings: auto_update_all round-trip via placements.toml.
	getSet := doCLIJSON(t, th, http.MethodGet, "/api/admin/settings", nil)
	if getSet.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/settings status=%d body=%s", getSet.Code, getSet.Body.String())
	}
	setMap := decodeMap(t, getSet)
	if _, hasKey := setMap["auto_update_all"]; !hasKey {
		t.Fatalf("GET /api/admin/settings missing auto_update_all: %v", setMap)
	}

	patchSet := doCLIJSON(t, th, http.MethodPatch, "/api/admin/settings", map[string]any{
		"push_after_save": true,
		"auto_update_all": true,
		"send_on_save":    true, // legacy field accepted & ignored
	})
	if patchSet.Code != http.StatusOK {
		t.Fatalf("PATCH /api/admin/settings status=%d body=%s", patchSet.Code, patchSet.Body.String())
	}
	patchedMap := decodeMap(t, patchSet)
	if patchedMap["auto_update_all"] != true || patchedMap["push_after_save"] != true {
		t.Fatalf("expected auto_update_all=true and push_after_save=true, got %v", patchedMap)
	}
	pl2, _, err := store.ReadPlacements(th.knowledge)
	if err != nil || !pl2.Updates.AutoUpdateAll {
		t.Fatalf("placements.updates.auto_update_all not persisted: err=%v pl=%+v", err, pl2.Updates)
	}

	// 3. GET/PATCH /api/admin/dream: flattened top-level config + recent_runs + PATCH returns "dream".
	dreamGet := doCLIJSON(t, th, http.MethodGet, "/api/admin/dream", nil)
	if dreamGet.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/dream status=%d body=%s", dreamGet.Code, dreamGet.Body.String())
	}
	dMap := decodeMap(t, dreamGet)
	for _, k := range []string{"enabled", "cadence", "session_threshold", "deep_interval_days", "scopes", "recent_runs", "agent_workspaces"} {
		if _, ok := dMap[k]; !ok {
			t.Fatalf("GET /api/admin/dream missing top-level field %q: %v", k, dMap)
		}
	}
	dreamPatch := doCLIJSON(t, th, http.MethodPatch, "/api/admin/dream", map[string]any{
		"enabled":           true,
		"session_threshold": 15,
	})
	if dreamPatch.Code != http.StatusOK {
		t.Fatalf("PATCH /api/admin/dream status=%d body=%s", dreamPatch.Code, dreamPatch.Body.String())
	}
	dpMap := decodeMap(t, dreamPatch)
	dreamObj, okDream := dpMap["dream"].(map[string]any)
	if !okDream || dreamObj["enabled"] != true || dreamObj["session_threshold"] != float64(15) {
		t.Fatalf("PATCH /api/admin/dream missing or wrong dream object: %v", dpMap)
	}

	// 4. GET /api/admin/mcp/activity: filters q, server, machine, verdict via Gateway.Log.Query.
	vAllowed := gateway.VerdictAllowed
	vDenied := gateway.VerdictDenied
	th.state.Gateway.Log.Record(gateway.LogEntry{
		At: 100, Machine: "workstation", Server: "github", Tool: "list_issues",
		Allowed: true, CallRef: "call_11111111111111", Verdict: &vAllowed,
	})
	th.state.Gateway.Log.Record(gateway.LogEntry{
		At: 101, Machine: "laptop", Server: "linear", Tool: "delete_issue",
		Allowed: false, Reason: "blocked", CallRef: "call_22222222222222", Verdict: &vDenied,
	})
	actRec := doCLIJSON(t, th, http.MethodGet, "/api/admin/mcp/activity?server=linear&machine=laptop&verdict=denied&q=delete", nil)
	if actRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/mcp/activity status=%d body=%s", actRec.Code, actRec.Body.String())
	}
	actMap := decodeMap(t, actRec)
	entries, okE := actMap["entries"].([]any)
	if !okE || len(entries) != 1 {
		t.Fatalf("expected 1 filtered activity entry, got %v", actMap)
	}
	firstE, okFirst := entries[0].(map[string]any)
	if !okFirst || firstE["server"] != "linear" || firstE["verdict"] != "denied" {
		t.Fatalf("unexpected filtered entry: %v", entries[0])
	}

	// 5. GET /api/admin/sync: emits live, state, latest_update, waiting, unlock alongside active/latest_release.
	syncRec := doCLIJSON(t, th, http.MethodGet, "/api/admin/sync", nil)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/sync status=%d body=%s", syncRec.Code, syncRec.Body.String())
	}
	sMap := decodeMap(t, syncRec)
	for _, k := range []string{"live", "active", "paused", "state", "latest_update", "latest_release", "waiting", "unlock", "hub_url"} {
		if _, ok := sMap[k]; !ok {
			t.Fatalf("GET /api/admin/sync missing field %q: %v", k, sMap)
		}
	}
	if unlock, okU := sMap["unlock"].(string); !okU || !strings.Contains(unlock, "/settings#sync") {
		t.Fatalf("unexpected unlock hint: %q", unlock)
	}
}

func TestAdminAPIImportInstructionAgentsReviewAndProjects(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Seed an outside skill, outside instruction, outside stray memory note, outside hook, outside MCP server, outside subagent.
	skillDir := filepath.Join(th.home, ".claude", "skills", "ext-skill")
	if err := os.MkdirAll(skillDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: ext-skill\ndescription: External skill\n---\n# Ext\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Secret-bearing skill must be refused.
	badSkillDir := filepath.Join(th.home, ".claude", "skills", "leaky-skill")
	if err := os.MkdirAll(badSkillDir, 0o750); err != nil {
		t.Fatal(err)
	}
	secretToken := "ghp_1234567890abcdefghijklmnopqrstuvwxyz"
	if err := os.WriteFile(filepath.Join(badSkillDir, "SKILL.md"), []byte("---\nname: leaky-skill\ndescription: Leaky\n---\nTOKEN="+secretToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Outside Codex instruction file.
	codexDir := filepath.Join(th.home, ".codex")
	if err := os.MkdirAll(codexDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "AGENTS.md"), []byte("# Codex local note\nPrefer small diffs.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Outside stray Claude memory note.
	strayDir := filepath.Join(th.home, ".claude", "projects", "-tmp-demo", "memory")
	if err := os.MkdirAll(strayDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(strayDir, "retro.md"), []byte("# Retro\nKeep tests fast.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Outside user hook in ~/.claude/settings.json.
	claudeSettings := filepath.Join(th.home, ".claude", "settings.json")
	if err := os.WriteFile(claudeSettings, []byte(`{"hooks":{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"echo ok"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Outside MCP servers in ~/.claude.json: one clean, one holding a secret.
	mcpSecret := "sk-ant-" + "api03-secret123456789012345678901234567890"
	claudeJSON := filepath.Join(th.home, ".claude.json")
	if err := os.WriteFile(claudeJSON, []byte(fmt.Sprintf(`{
		"mcpServers": {
			"local-docs": {"command": "npx", "args": ["-y", "docs-mcp"]},
			"secret-srv": {"command": "npx", "args": ["-y", "sec-mcp"], "env": {"API_KEY": %q}}
		}
	}`, mcpSecret)), 0o600); err != nil {
		t.Fatal(err)
	}

	// Outside subagent in ~/.claude/agents/reviewer.md.
	subDir := filepath.Join(th.home, ".claude", "agents")
	if err := os.MkdirAll(subDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "reviewer.md"), []byte("---\nname: reviewer\ndescription: Reviews code\n---\nBe thorough.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	th.state.Invalidate()

	// Auth gate: unauthenticated POST to all new endpoints MUST fail with 401.
	for _, route := range [][2]string{
		{http.MethodPost, "/api/admin/skills/import"},
		{http.MethodGet, "/api/admin/skills/updates"},
		{http.MethodPost, "/api/admin/skills/updates/check"},
		{http.MethodPost, "/api/admin/skills/updates/apply"},
		{http.MethodPost, "/api/admin/instructions/import"},
		{http.MethodPost, "/api/admin/instructions/global/AGENTS.md/agents"},
		{http.MethodPost, "/api/admin/memory/import"},
		{http.MethodPost, "/api/admin/hooks/import"},
		{http.MethodPost, "/api/admin/mcp/import"},
		{http.MethodPost, "/api/admin/subagents/import"},
		{http.MethodGet, "/api/admin/review"},
		{http.MethodPost, "/api/admin/review/bring-in"},
		{http.MethodGet, "/api/admin/projects"},
	} {
		rec := th.do(newReq(route[0], route[1], nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without token: got %d, want 401", route[0], route[1], rec.Code)
		}
	}

	// GET /api/admin/review & GET /api/admin/projects.
	revRec := doCLIJSON(t, th, http.MethodGet, "/api/admin/review", nil)
	if revRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/review status=%d body=%s", revRec.Code, revRec.Body.String())
	}
	revMap := decodeMap(t, revRec)
	if cnt, okC := revMap["count"].(float64); !okC || cnt == 0 {
		t.Fatalf("expected non-empty review items, got %v", revMap)
	}

	projRec := doCLIJSON(t, th, http.MethodGet, "/api/admin/projects", nil)
	if projRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/projects status=%d body=%s", projRec.Code, projRec.Body.String())
	}
	projMap := decodeMap(t, projRec)
	if _, hasP := projMap["projects"]; !hasP {
		t.Fatalf("GET /api/admin/projects missing projects: %v", projMap)
	}

	// POST /api/admin/skills/import: dry-run, secret refusal, and real import.
	skDry := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/import", map[string]any{"dry_run": true})
	if skDry.Code != http.StatusOK {
		t.Fatalf("skills import dry-run status=%d body=%s", skDry.Code, skDry.Body.String())
	}
	if strings.Contains(skDry.Body.String(), secretToken) {
		t.Fatalf("skills import dry-run leaked secret token!")
	}
	skSecret := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/import", map[string]any{"name": "leaky-skill"})
	if skSecret.Code != http.StatusConflict {
		t.Fatalf("expected 409 for secret skill import, got %d body=%s", skSecret.Code, skSecret.Body.String())
	}
	skImp := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/import", map[string]any{"name": "ext-skill"})
	if skImp.Code != http.StatusOK {
		t.Fatalf("skills import ext-skill status=%d body=%s", skImp.Code, skImp.Body.String())
	}
	if _, err := os.Stat(filepath.Join(th.knowledge, "skills", "ext-skill", "SKILL.md")); err != nil {
		t.Fatalf("imported skill missing in knowledge repo: %v", err)
	}

	// POST /api/admin/instructions/import.
	instImp := doCLIJSON(t, th, http.MethodPost, "/api/admin/instructions/import", map[string]any{"name": "codex"})
	if instImp.Code != http.StatusOK {
		t.Fatalf("instructions import status=%d body=%s", instImp.Code, instImp.Body.String())
	}
	agentsMD, err := os.ReadFile(filepath.Join(th.knowledge, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agentsMD), "Prefer small diffs.") {
		t.Fatalf("merged AGENTS.md missing codex text: err=%v body=%q", err, string(agentsMD))
	}

	// POST /api/admin/instructions/{scope}/{file}/agents.
	agRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/instructions/global/AGENTS.md/agents", map[string]any{
		"off": []string{"codex"},
	})
	if agRec.Code != http.StatusOK {
		t.Fatalf("instructions agents off status=%d body=%s", agRec.Code, agRec.Body.String())
	}
	pl, _, err := store.ReadPlacements(th.knowledge)
	if err != nil || !pl.Instructions.InstructionGlobalOff(kernel.HarnessCodex) {
		t.Fatalf("expected codex global instructions off, got err=%v", err)
	}
	agClear := doCLIJSON(t, th, http.MethodPost, "/api/admin/instructions/global/AGENTS.md/agents", map[string]any{
		"clear": []string{"codex"},
	})
	if agClear.Code != http.StatusOK {
		t.Fatalf("instructions agents clear status=%d body=%s", agClear.Code, agClear.Body.String())
	}
	if badAg := doCLIJSON(t, th, http.MethodPost, "/api/admin/instructions/global/AGENTS.md/agents", map[string]any{"off": []string{"not-an-agent"}}); badAg.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown agent, got %d", badAg.Code)
	}

	// POST /api/admin/memory/import.
	memImp := doCLIJSON(t, th, http.MethodPost, "/api/admin/memory/import", map[string]any{"name": "retro.md"})
	if memImp.Code != http.StatusOK {
		t.Fatalf("memory import status=%d body=%s", memImp.Code, memImp.Body.String())
	}
	if _, err := os.Stat(filepath.Join(th.knowledge, "memory", "retro.md")); err != nil {
		t.Fatalf("imported memory note missing: %v", err)
	}

	// POST /api/admin/hooks/import.
	hkImp := doCLIJSON(t, th, http.MethodPost, "/api/admin/hooks/import", map[string]any{"all": true})
	if hkImp.Code != http.StatusOK {
		t.Fatalf("hooks import status=%d body=%s", hkImp.Code, hkImp.Body.String())
	}
	hooksEntries, rdErr := os.ReadDir(filepath.Join(th.knowledge, "hooks"))
	if rdErr != nil || len(hooksEntries) == 0 {
		t.Fatalf("expected imported hook under knowledge/hooks/, err=%v", rdErr)
	}

	// POST /api/admin/mcp/import: refuses secret server without without_secrets, imports cleanly with without_secrets and never leaks secret!
	mcpSec := doCLIJSON(t, th, http.MethodPost, "/api/admin/mcp/import", map[string]any{"name": "secret-srv"})
	if mcpSec.Code != http.StatusConflict || strings.Contains(mcpSec.Body.String(), mcpSecret) {
		t.Fatalf("expected 409 without secret leak, got %d body=%s", mcpSec.Code, mcpSec.Body.String())
	}
	mcpClean := doCLIJSON(t, th, http.MethodPost, "/api/admin/mcp/import", map[string]any{"name": "local-docs"})
	if mcpClean.Code != http.StatusOK {
		t.Fatalf("mcp import local-docs status=%d body=%s", mcpClean.Code, mcpClean.Body.String())
	}
	mcpNoSec := doCLIJSON(t, th, http.MethodPost, "/api/admin/mcp/import", map[string]any{"name": "secret-srv", "without_secrets": true})
	if mcpNoSec.Code != http.StatusOK || strings.Contains(mcpNoSec.Body.String(), mcpSecret) {
		t.Fatalf("mcp import without_secrets status=%d body=%s", mcpNoSec.Code, mcpNoSec.Body.String())
	}
	mcpTOML, mErr := os.ReadFile(filepath.Join(th.knowledge, "mcp.toml"))
	if mErr != nil {
		t.Fatalf("read mcp.toml: %v", mErr)
	}
	if strings.Contains(string(mcpTOML), mcpSecret) {
		t.Fatalf("mcp.toml leaked secret value!")
	}

	// POST /api/admin/subagents/import.
	subImp := doCLIJSON(t, th, http.MethodPost, "/api/admin/subagents/import", map[string]any{"name": "reviewer"})
	if subImp.Code != http.StatusOK {
		t.Fatalf("subagents import status=%d body=%s", subImp.Code, subImp.Body.String())
	}
	if _, err := os.Stat(filepath.Join(th.knowledge, "agents", "reviewer.md")); err != nil {
		t.Fatalf("imported subagent missing: %v", err)
	}

	// POST /api/admin/review/bring-in with a new outside subagent.
	if err := os.WriteFile(filepath.Join(subDir, "helper.md"), []byte("---\nname: helper\ndescription: Helper agent\n---\nHelp out.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	th.state.Invalidate()
	bringRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/review/bring-in", map[string]any{"id": "subagent:helper"})
	if bringRec.Code != http.StatusOK {
		t.Fatalf("review bring-in status=%d body=%s", bringRec.Code, bringRec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(th.knowledge, "agents", "helper.md")); err != nil {
		t.Fatalf("review bring-in subagent missing: %v", err)
	}
}

func TestAdminAPISkillsUpdatesCheckAndApply(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Seed a tracked skill in knowledge via API (so git is clean) + global lockfile.
	v1Content := "---\nname: tracked-skill\ndescription: Version 1\n---\n# V1\n"
	if rec := doCLIJSON(t, th, http.MethodPut, "/api/admin/skills/private/tracked-skill", map[string]any{"content": v1Content}); rec.Code != http.StatusOK {
		t.Fatalf("seed tracked-skill: %d %s", rec.Code, rec.Body.String())
	}
	skillDir := filepath.Join(th.knowledge, "skills", "tracked-skill")
	fh, okH := store.HashSkillFolder(skillDir)
	if !okH {
		t.Fatal("HashSkillFolder failed")
	}
	lockDir := filepath.Join(th.home, ".agents")
	if err := os.MkdirAll(lockDir, 0o750); err != nil {
		t.Fatal(err)
	}
	lockJSON := fmt.Sprintf(`{"version":3,"skills":{"tracked-skill":{"source":"acme/skills","sourceType":"github","skillPath":"skills/tracked-skill/SKILL.md","skillFolderHash":%q}}}`, fh.TreeSHA)
	if err := os.WriteFile(filepath.Join(lockDir, ".skill-lock.json"), []byte(lockJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	th.state.Invalidate()

	v2Content := "---\nname: tracked-skill\ndescription: Version 2\n---\n# V2\n"
	v2SHA := store.GitBlobSHA([]byte(v2Content))
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/skills/git/trees/HEAD":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"tree": []map[string]any{
					{"path": "skills/tracked-skill/SKILL.md", "mode": "100644", "type": "blob", "sha": v2SHA, "size": len(v2Content)},
				},
			}); err != nil {
				t.Errorf("encode tree: %v", err)
			}
		case "/repos/acme/skills/git/blobs/" + v2SHA:
			if err := json.NewEncoder(w).Encode(map[string]any{
				"sha":      v2SHA,
				"size":     len(v2Content),
				"encoding": "base64",
				"content":  base64.StdEncoding.EncodeToString([]byte(v2Content)),
			}); err != nil {
				t.Errorf("encode blob: %v", err)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghSrv.Close()
	th.state.WithGitHubAPIBase(ghSrv.URL)

	// Before check: GET returns checked=false, POST apply returns 409.
	getBefore := doCLIJSON(t, th, http.MethodGet, "/api/admin/skills/updates", nil)
	if getBefore.Code != http.StatusOK || decodeMap(t, getBefore)["checked"] != false {
		t.Fatalf("expected checked=false before check, got %d %s", getBefore.Code, getBefore.Body.String())
	}
	applyBefore := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"tracked-skill"}})
	if applyBefore.Code != http.StatusConflict {
		t.Fatalf("expected 409 apply before check, got %d", applyBefore.Code)
	}

	// POST /api/admin/skills/updates/check finds clean update.
	chkRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
	if chkRec.Code != http.StatusOK {
		t.Fatalf("updates/check status=%d body=%s", chkRec.Code, chkRec.Body.String())
	}
	chkMap := decodeMap(t, chkRec)
	if chkMap["checked"] != true || chkMap["applicable"] != float64(1) {
		t.Fatalf("expected 1 applicable update, got %v", chkMap)
	}

	// POST /api/admin/skills/updates/apply commits V2.
	appRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"tracked-skill"}})
	if appRec.Code != http.StatusOK {
		t.Fatalf("updates/apply status=%d body=%s", appRec.Code, appRec.Body.String())
	}
	gotMD, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")) // #nosec G304 -- test temp path
	if err != nil || string(gotMD) != v2Content {
		t.Fatalf("expected updated SKILL.md V2, got %q err=%v", string(gotMD), err)
	}
}

func seedTrackedSkill(t *testing.T, th *testHub, name, content, source, gitRef string) (string, string) {
	t.Helper()
	if rec := doCLIJSON(t, th, http.MethodPut, "/api/admin/skills/private/"+name, map[string]any{"content": content}); rec.Code != http.StatusOK {
		t.Fatalf("seed %s: %d %s", name, rec.Code, rec.Body.String())
	}
	skillDir := filepath.Join(th.knowledge, "skills", name)
	fh, okH := store.HashSkillFolder(skillDir)
	if !okH {
		t.Fatalf("HashSkillFolder failed for %s", name)
	}
	lockDir := filepath.Join(th.home, ".agents")
	if err := os.MkdirAll(lockDir, 0o750); err != nil {
		t.Fatal(err)
	}
	recObj := map[string]any{
		"source":          source,
		"sourceType":      "github",
		"skillPath":       "skills/" + name + "/SKILL.md",
		"skillFolderHash": fh.TreeSHA,
	}
	if gitRef != "" {
		recObj["ref"] = gitRef
	}
	lockBytes := mustMarshalJSON(t, map[string]any{
		"version": 3,
		"skills": map[string]any{
			name: recObj,
		},
	})
	if err := os.WriteFile(filepath.Join(lockDir, ".skill-lock.json"), lockBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	th.state.Invalidate()
	return skillDir, fh.TreeSHA
}

func writeTestJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode test JSON: %v", err)
	}
}

func TestAdminSkillsUpdatesTruncatedTreeFailsClosed(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	v1 := "---\nname: trunc-skill\ndescription: V1\n---\n# V1\n"
	skillDir, _ := seedTrackedSkill(t, th, "trunc-skill", v1, "acme/skills", "")

	v2 := "---\nname: trunc-skill\ndescription: V2\n---\n# V2\n"
	v2SHA := store.GitBlobSHA([]byte(v2))
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/acme/skills/git/trees/HEAD" {
			writeTestJSON(t, w, map[string]any{
				"sha":       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"truncated": true,
				"tree": []map[string]any{
					{"path": "skills/trunc-skill/SKILL.md", "mode": "100644", "type": "blob", "sha": v2SHA, "size": len(v2)},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghSrv.Close()
	th.state.WithGitHubAPIBase(ghSrv.URL)

	chkRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
	if chkRec.Code != http.StatusOK {
		t.Fatalf("updates/check status=%d body=%s", chkRec.Code, chkRec.Body.String())
	}
	chkMap := decodeMap(t, chkRec)
	if chkMap["applicable"] != float64(0) {
		t.Fatalf("truncated tree must yield applicable=0, got %v", chkMap)
	}
	if !strings.Contains(strings.ToLower(chkRec.Body.String()), "truncated") {
		t.Fatalf("expected truncated error detail, got %s", chkRec.Body.String())
	}
	appRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"trunc-skill"}})
	if appRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 applying truncated skill, got %d body=%s", appRec.Code, appRec.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")) // #nosec G304 -- test temp path
	if err != nil || string(got) != v1 {
		t.Fatalf("v1 SKILL.md should be untouched, got %q err=%v", string(got), err)
	}
}

func TestAdminSkillsUpdatesRejectsNonRegularEntries(t *testing.T) {
	v1 := "---\nname: mode-skill\ndescription: V1\n---\n# V1\n"
	v2 := "---\nname: mode-skill\ndescription: V2\n---\n# V2\n"
	v2SHA := store.GitBlobSHA([]byte(v2))
	extraSHA := store.GitBlobSHA([]byte("target"))

	cases := []struct {
		name     string
		badEntry adminGHTreeEntry
		wantSub  string
	}{
		{
			name:     "symlink-120000",
			badEntry: adminGHTreeEntry{Path: "skills/mode-skill/link.md", Mode: "120000", Type: "blob", SHA: extraSHA},
			wantSub:  "symlink",
		},
		{
			name:     "submodule-160000",
			badEntry: adminGHTreeEntry{Path: "skills/mode-skill/sub", Mode: "160000", Type: "commit", SHA: extraSHA},
			wantSub:  "submodule",
		},
		{
			name:     "unsupported-mode-100664",
			badEntry: adminGHTreeEntry{Path: "skills/mode-skill/odd.md", Mode: "100664", Type: "blob", SHA: extraSHA},
			wantSub:  "unsupported",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			th := newTestHub(t, PasskeyOnlyAccess())
			skillDir, localSHA := seedTrackedSkill(t, th, "mode-skill", v1, "acme/skills", "")
			ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/acme/skills/git/trees/HEAD":
					writeTestJSON(t, w, map[string]any{
						"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
						"tree": []adminGHTreeEntry{
							{Path: "skills/mode-skill/SKILL.md", Mode: "100644", Type: "blob", SHA: v2SHA, Size: int64(len(v2))},
							tc.badEntry,
						},
					})
				case "/repos/acme/skills/git/blobs/" + v2SHA:
					writeTestJSON(t, w, map[string]any{
						"sha":      v2SHA,
						"encoding": "base64",
						"content":  base64.StdEncoding.EncodeToString([]byte(v2)),
					})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer ghSrv.Close()
			th.state.WithGitHubAPIBase(ghSrv.URL)

			chkRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
			if chkRec.Code != http.StatusOK {
				t.Fatalf("updates/check status=%d body=%s", chkRec.Code, chkRec.Body.String())
			}
			chkMap := decodeMap(t, chkRec)
			if chkMap["applicable"] != float64(0) {
				t.Fatalf("expected applicable=0 for %s, got %v", tc.name, chkMap)
			}
			if !strings.Contains(strings.ToLower(chkRec.Body.String()), tc.wantSub) {
				t.Fatalf("expected %q in check output, got %s", tc.wantSub, chkRec.Body.String())
			}

			// Defense-in-depth: even if cache were seeded directly with a clean entry holding the bad mode, apply MUST refuse before RemoveTree.
			cache := th.state.getSkillUpdatesCache()
			cache.mu.Lock()
			cache.checked = true
			cache.items = []adminSkillUpdateItem{{
				Home:        catalog.SkillHome{Kind: catalog.SkillHomePrivate},
				HomeKey:     "private",
				Name:        kernel.Slug("mode-skill"),
				Source:      "acme/skills",
				Folder:      "skills/mode-skill",
				Status:      "clean",
				LocalPin:    localSHA,
				UpstreamPin: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				Blobs: []adminGHTreeEntry{
					{Path: "skills/mode-skill/SKILL.md", Mode: "100644", Type: "blob", SHA: v2SHA},
					tc.badEntry,
				},
			}}
			cache.mu.Unlock()

			appRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"mode-skill"}})
			if appRec.Code != http.StatusConflict {
				t.Fatalf("expected 409 apply refusal for %s, got %d body=%s", tc.name, appRec.Code, appRec.Body.String())
			}
			got, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")) // #nosec G304 -- test temp path
			if err != nil || string(got) != v1 {
				t.Fatalf("v1 SKILL.md should be untouched after apply refusal, got %q err=%v", string(got), err)
			}
		})
	}
}

func TestAdminSkillsUpdatesBlobIntegrityEncodingCapsAndPreRemoveValidation(t *testing.T) {
	v1 := "---\nname: guarded-skill\ndescription: V1\n---\n# V1\n"
	v2 := "---\nname: guarded-skill\ndescription: V2\n---\n# V2\n"
	v2SHA := store.GitBlobSHA([]byte(v2))

	t.Run("blob-sha-mismatch-rejected-before-remove", func(t *testing.T) {
		th := newTestHub(t, PasskeyOnlyAccess())
		skillDir, localSHA := seedTrackedSkill(t, th, "guarded-skill", v1, "acme/skills", "")
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/acme/skills/git/trees/HEAD":
				writeTestJSON(t, w, map[string]any{
					"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					"tree": []map[string]any{
						{"path": "skills/guarded-skill/SKILL.md", "mode": "100644", "type": "blob", "sha": v2SHA},
					},
				})
			case "/repos/acme/skills/git/blobs/" + v2SHA:
				// Return tampered bytes whose SHA does not match v2SHA.
				writeTestJSON(t, w, map[string]any{
					"sha":      v2SHA,
					"encoding": "base64",
					"content":  base64.StdEncoding.EncodeToString([]byte("TAMPERED PAYLOAD")),
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer ghSrv.Close()
		th.state.WithGitHubAPIBase(ghSrv.URL)

		chkRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
		if chkRec.Code != http.StatusOK || decodeMap(t, chkRec)["applicable"] != float64(0) {
			t.Fatalf("expected applicable=0 on SHA mismatch, got %d %s", chkRec.Code, chkRec.Body.String())
		}
		if !strings.Contains(strings.ToLower(chkRec.Body.String()), "sha mismatch") {
			t.Fatalf("expected sha mismatch detail, got %s", chkRec.Body.String())
		}

		// Also verify apply refuses tampered blob before calling RemoveTree.
		cache := th.state.getSkillUpdatesCache()
		cache.mu.Lock()
		cache.checked = true
		cache.items = []adminSkillUpdateItem{{
			Home: catalog.SkillHome{Kind: catalog.SkillHomePrivate}, HomeKey: "private",
			Name: kernel.Slug("guarded-skill"), Source: "acme/skills", Folder: "skills/guarded-skill",
			Status: "clean", LocalPin: localSHA, UpstreamPin: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Blobs: []adminGHTreeEntry{{Path: "skills/guarded-skill/SKILL.md", Mode: "100644", Type: "blob", SHA: v2SHA}},
		}}
		cache.mu.Unlock()
		appRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"guarded-skill"}})
		if appRec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 on tampered blob during apply, got %d %s", appRec.Code, appRec.Body.String())
		}
		got, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")) // #nosec G304 -- test temp path
		if err != nil || string(got) != v1 {
			t.Fatalf("v1 SKILL.md destroyed on tampered blob! got %q err=%v", string(got), err)
		}
	})

	t.Run("unsupported-blob-encoding-rejected", func(t *testing.T) {
		th := newTestHub(t, PasskeyOnlyAccess())
		seedTrackedSkill(t, th, "guarded-skill", v1, "acme/skills", "")
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/acme/skills/git/trees/HEAD":
				writeTestJSON(t, w, map[string]any{
					"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					"tree": []map[string]any{
						{"path": "skills/guarded-skill/SKILL.md", "mode": "100644", "type": "blob", "sha": v2SHA},
					},
				})
			case "/repos/acme/skills/git/blobs/" + v2SHA:
				writeTestJSON(t, w, map[string]any{
					"sha":      v2SHA,
					"encoding": "gzip",
					"content":  v2,
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer ghSrv.Close()
		th.state.WithGitHubAPIBase(ghSrv.URL)

		chkRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
		if chkRec.Code != http.StatusOK || decodeMap(t, chkRec)["applicable"] != float64(0) {
			t.Fatalf("expected applicable=0 on unsupported encoding, got %d %s", chkRec.Code, chkRec.Body.String())
		}
		if !strings.Contains(strings.ToLower(chkRec.Body.String()), "encoding") {
			t.Fatalf("expected encoding error detail, got %s", chkRec.Body.String())
		}
	})

	t.Run("per-skill-max-tree-bytes-enforced-before-remove", func(t *testing.T) {
		th := newTestHub(t, PasskeyOnlyAccess())
		skillDir, localSHA := seedTrackedSkill(t, th, "guarded-skill", v1, "acme/skills", "")
		// 21 * 1 MiB > store.MaxTreeBytes (20 MiB), reusing one 1 MiB blob payload.
		chunk := bytes.Repeat([]byte("a"), 1<<20)
		chunkSHA := store.GitBlobSHA(chunk)
		chunkB64 := base64.StdEncoding.EncodeToString(chunk)
		treeEntries := []map[string]any{
			{"path": "skills/guarded-skill/SKILL.md", "mode": "100644", "type": "blob", "sha": v2SHA},
		}
		blobs := []adminGHTreeEntry{
			{Path: "skills/guarded-skill/SKILL.md", Mode: "100644", Type: "blob", SHA: v2SHA},
		}
		for i := range 21 {
			p := fmt.Sprintf("skills/guarded-skill/part-%02d.txt", i)
			treeEntries = append(treeEntries, map[string]any{"path": p, "mode": "100644", "type": "blob", "sha": chunkSHA})
			blobs = append(blobs, adminGHTreeEntry{Path: p, Mode: "100644", Type: "blob", SHA: chunkSHA})
		}
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/acme/skills/git/trees/HEAD":
				writeTestJSON(t, w, map[string]any{"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "tree": treeEntries})
			case "/repos/acme/skills/git/blobs/" + v2SHA:
				writeTestJSON(t, w, map[string]any{"sha": v2SHA, "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(v2))})
			case "/repos/acme/skills/git/blobs/" + chunkSHA:
				writeTestJSON(t, w, map[string]any{"sha": chunkSHA, "encoding": "base64", "content": chunkB64})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer ghSrv.Close()
		th.state.WithGitHubAPIBase(ghSrv.URL)

		chkRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
		if chkRec.Code != http.StatusOK || decodeMap(t, chkRec)["applicable"] != float64(0) {
			t.Fatalf("expected applicable=0 when skill exceeds MaxTreeBytes, got %d %s", chkRec.Code, chkRec.Body.String())
		}

		// Apply path must also refuse before RemoveTree.
		cache := th.state.getSkillUpdatesCache()
		cache.mu.Lock()
		cache.checked = true
		cache.items = []adminSkillUpdateItem{{
			Home: catalog.SkillHome{Kind: catalog.SkillHomePrivate}, HomeKey: "private",
			Name: kernel.Slug("guarded-skill"), Source: "acme/skills", Folder: "skills/guarded-skill",
			Status: "clean", LocalPin: localSHA, UpstreamPin: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Blobs: blobs,
		}}
		cache.mu.Unlock()
		appRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"guarded-skill"}})
		if appRec.Code != http.StatusConflict {
			t.Fatalf("expected 409 when apply exceeds MaxTreeBytes, got %d %s", appRec.Code, appRec.Body.String())
		}
		got, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")) // #nosec G304 -- test temp path
		if err != nil || string(got) != v1 {
			t.Fatalf("v1 SKILL.md destroyed on oversize apply! got %q err=%v", string(got), err)
		}
	})

	t.Run("missing-or-invalid-skill-md-refused-before-remove", func(t *testing.T) {
		th := newTestHub(t, PasskeyOnlyAccess())
		skillDir, localSHA := seedTrackedSkill(t, th, "guarded-skill", v1, "acme/skills", "")
		noteBytes := []byte("just a note\n")
		noteSHA := store.GitBlobSHA(noteBytes)
		nulSkill := []byte("---\nname: guarded-skill\n---\nhello\x00world\n")
		nulSHA := store.GitBlobSHA(nulSkill)
		secretSkill := []byte("---\nname: guarded-skill\n---\ntoken=ghp_1234567890abcdefghijklmnopqrstuvwxyz\n")
		secretSHA := store.GitBlobSHA(secretSkill)

		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/acme/skills/git/blobs/" + noteSHA:
				writeTestJSON(t, w, map[string]any{"sha": noteSHA, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(noteBytes)})
			case "/repos/acme/skills/git/blobs/" + nulSHA:
				writeTestJSON(t, w, map[string]any{"sha": nulSHA, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(nulSkill)})
			case "/repos/acme/skills/git/blobs/" + secretSHA:
				writeTestJSON(t, w, map[string]any{"sha": secretSHA, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(secretSkill)})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer ghSrv.Close()
		th.state.WithGitHubAPIBase(ghSrv.URL)

		badCases := []struct {
			label string
			blobs []adminGHTreeEntry
		}{
			{"missing-skill-md", []adminGHTreeEntry{{Path: "skills/guarded-skill/notes.md", Mode: "100644", Type: "blob", SHA: noteSHA}}},
			{"hidden-path", []adminGHTreeEntry{{Path: "skills/guarded-skill/.hidden", Mode: "100644", Type: "blob", SHA: noteSHA}}},
			{"nul-in-skill-md", []adminGHTreeEntry{{Path: "skills/guarded-skill/SKILL.md", Mode: "100644", Type: "blob", SHA: nulSHA}}},
			{"secret-in-skill-md", []adminGHTreeEntry{{Path: "skills/guarded-skill/SKILL.md", Mode: "100644", Type: "blob", SHA: secretSHA}}},
		}
		for _, bc := range badCases {
			cache := th.state.getSkillUpdatesCache()
			cache.mu.Lock()
			cache.checked = true
			cache.items = []adminSkillUpdateItem{{
				Home: catalog.SkillHome{Kind: catalog.SkillHomePrivate}, HomeKey: "private",
				Name: kernel.Slug("guarded-skill"), Source: "acme/skills", Folder: "skills/guarded-skill",
				Status: "clean", LocalPin: localSHA, UpstreamPin: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				Blobs: bc.blobs,
			}}
			cache.mu.Unlock()
			appRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"guarded-skill"}})
			if appRec.Code != http.StatusConflict {
				t.Fatalf("%s: expected 409, got %d %s", bc.label, appRec.Code, appRec.Body.String())
			}
			got, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")) // #nosec G304 -- test temp path
			if err != nil || string(got) != v1 {
				t.Fatalf("%s: v1 SKILL.md was removed/modified! got %q err=%v", bc.label, string(got), err)
			}
		}
	})
}

func TestAdminSkillsUpdatesConcurrentRaceFree(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	v1 := "---\nname: race-skill\ndescription: V1\n---\n# V1\n"
	seedTrackedSkill(t, th, "race-skill", v1, "acme/skills", "release/v1")
	v2 := "---\nname: race-skill\ndescription: V2\n---\n# V2\n"
	v2SHA := store.GitBlobSHA([]byte(v2))
	var sawSlashRef bool
	var mu sync.Mutex
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/skills/git/trees/release/v1":
			mu.Lock()
			sawSlashRef = true
			mu.Unlock()
			writeTestJSON(t, w, map[string]any{
				"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"tree": []map[string]any{
					{"path": "skills/race-skill/SKILL.md", "mode": "100644", "type": "blob", "sha": v2SHA},
				},
			})
		case "/repos/acme/skills/git/blobs/" + v2SHA:
			writeTestJSON(t, w, map[string]any{
				"sha":      v2SHA,
				"encoding": "base64",
				"content":  base64.StdEncoding.EncodeToString([]byte(v2)),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghSrv.Close()
	th.state.WithGitHubAPIBase(ghSrv.URL)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			<-start
			switch n % 3 {
			case 0:
				_ = doCLIJSON(t, th, http.MethodGet, "/api/admin/skills/updates", nil)
			case 1:
				_ = doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
			case 2:
				_ = doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"nonexistent"}})
			}
		}(i)
	}
	close(start)
	wg.Wait()

	mu.Lock()
	gotSlashRef := sawSlashRef
	mu.Unlock()
	if !gotSlashRef {
		t.Fatal("expected slash-preserving git ref /repos/acme/skills/git/trees/release/v1 to be requested")
	}
}

func TestAdminSkillsUpdatesGitRefValidationAndHomeScopedCacheUpdate(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	v1 := "---\nname: ref-skill\ndescription: V1\n---\n# V1\n"
	seedTrackedSkill(t, th, "ref-skill", v1, "acme/skills", "main/../../evil")

	hitGitHub := false
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitGitHub = true
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghSrv.Close()
	th.state.WithGitHubAPIBase(ghSrv.URL)

	chkRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/check", nil)
	if chkRec.Code != http.StatusOK || decodeMap(t, chkRec)["applicable"] != float64(0) {
		t.Fatalf("expected invalid git_ref to fail cleanly, got %d %s", chkRec.Code, chkRec.Body.String())
	}
	if hitGitHub {
		t.Fatal("invalid git_ref must be rejected before calling GitHub")
	}

	// Verify selectedKeys tracks (HomeKey, Name) so applying private/ref-skill doesn't clobber project:demo/ref-skill in cache.
	v2 := "---\nname: ref-skill\ndescription: V2\n---\n# V2\n"
	v2SHA := store.GitBlobSHA([]byte(v2))
	ghSrv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/acme/skills/git/blobs/"+v2SHA {
			writeTestJSON(t, w, map[string]any{
				"sha":      v2SHA,
				"encoding": "base64",
				"content":  base64.StdEncoding.EncodeToString([]byte(v2)),
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghSrv2.Close()
	th.state.WithGitHubAPIBase(ghSrv2.URL)

	fh, _ := store.HashSkillFolder(filepath.Join(th.knowledge, "skills", "ref-skill"))
	cache := th.state.getSkillUpdatesCache()
	cache.mu.Lock()
	cache.checked = true
	cache.items = []adminSkillUpdateItem{
		{
			Home: catalog.SkillHome{Kind: catalog.SkillHomePrivate}, HomeKey: "private",
			Name: kernel.Slug("ref-skill"), Source: "acme/skills", Folder: "skills/ref-skill",
			Status: "clean", LocalPin: fh.TreeSHA, UpstreamPin: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Blobs: []adminGHTreeEntry{{Path: "skills/ref-skill/SKILL.md", Mode: "100644", Type: "blob", SHA: v2SHA}},
		},
		{
			Home: catalog.SkillHome{Kind: catalog.SkillHomeProject, Project: kernel.Slug("demo")}, HomeKey: "project:demo",
			Name: kernel.Slug("ref-skill"), Source: "acme/skills", Folder: "skills/ref-skill",
			Status: "conflict", StateLabel: "Conflict", ClassShort: "conflict",
			LocalPin: "cccccccccccccccccccccccccccccccccccccccc", UpstreamPin: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		},
	}
	cache.mu.Unlock()

	appRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/skills/updates/apply", map[string]any{"names": []string{"ref-skill"}})
	if appRec.Code != http.StatusOK {
		t.Fatalf("apply private/ref-skill status=%d body=%s", appRec.Code, appRec.Body.String())
	}
	cache.mu.Lock()
	privStatus := cache.items[0].Status
	projStatus := cache.items[1].Status
	cache.mu.Unlock()
	if privStatus != "up_to_date" || projStatus != "conflict" {
		t.Fatalf("expected private=up_to_date and project:demo=conflict, got private=%q project=%q", privStatus, projStatus)
	}
}
