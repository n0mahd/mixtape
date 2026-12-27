package web_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/tailscale"
	"github.com/n0mahd/mixtape/internal/web"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func seedAgentWorkspace(t *testing.T, env *testHubEnv, slug, displayName string, files map[string]string) {
	t.Helper()
	wsRel := filepath.Join("workspaces", slug)
	wsDir := filepath.Join(env.state.Sources.Knowledge, wsRel)
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir workspace %s: %v", slug, err)
	}
	cfg := coreagents.WorkspaceConfig{ //nolint:gosec // SecretKey is a keystore key name, not a credential.
		Slug:        kernel.Slug(slug),
		Provider:    coreagents.ProviderOpenBot,
		DisplayName: displayName,
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
		Endpoint:    "https://openbot.example.test/mcp",
		SecretKey:   "openbot-ops-key",
	}
	rawCfg, err := coreagents.FormatWorkspaceConfig(cfg)
	if err != nil {
		t.Fatalf("FormatWorkspaceConfig: %v", err)
	}
	if err = os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte(rawCfg), 0o600); err != nil {
		t.Fatalf("write workspace.toml: %v", err)
	}
	relPaths := []string{filepath.ToSlash(filepath.Join(wsRel, "workspace.toml"))}
	for rel, content := range files {
		dst := filepath.Join(wsDir, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o750); mkErr != nil {
			t.Fatalf("mkdir %s: %v", rel, mkErr)
		}
		if wErr := os.WriteFile(dst, []byte(content), 0o600); wErr != nil {
			t.Fatalf("write %s: %v", rel, wErr)
		}
		relPaths = append(relPaths, filepath.ToSlash(filepath.Join(wsRel, rel)))
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths(relPaths, "Seed agent workspace "+slug, ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()
}

func TestHubAgentsEmptyConnectValidationSSRFAndCSRF(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// 1. Empty /agents renders clean empty state with Connect agent CTA and distinct rail icon.
	resp, body := env.do(http.MethodGet, "/agents", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents empty: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`id="agents-empty"`,
		"No persistent agents connected yet",
		"Connect agent",
		"/agents?connect=1#connect-agent",
		"Advanced / CLI",
		"[[agents]]",
		"mxtp agents sync",
		string(webviews.SectionIcon("Agents")),
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /agents empty missing %q", want)
		}
	}

	// 2. GET /agents?connect=1 renders guided form with CSRF token and zero inline styles/scripts.
	resp, connectBody := env.do(http.MethodGet, "/agents?connect=1", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents?connect=1: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`action="/agents/connect"`,
		`name="csrf"`,
		`name="slug"`,
		`name="provider"`,
		`name="endpoint"`,
		`name="allow_tailnet"`,
		`name="secret_key"`,
		"Backup only (read-only)",
	} {
		if !strings.Contains(connectBody, want) {
			t.Fatalf("GET /agents?connect=1 missing %q", want)
		}
	}

	// 3. CSRF failure returns 403 and writes nothing.
	badCSRFResp, _ := env.do(http.MethodPost, "/agents/connect", strings.NewReader(url.Values{
		"csrf":     {"invalid-csrf-token"},
		"slug":     {"bad-csrf-bot"},
		"provider": {"openbot"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if badCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /agents/connect bad CSRF: status=%d want 403", badCSRFResp.StatusCode)
	}

	// 4. SSRF & validation rejections return 400, never create workspace.toml,
	// and NEVER echo pasted API keys, tokens, or URL passwords back in HTML.
	pastedAPIKey := "sk-ant-" + "api03-" + strings.Repeat("A", 44) // pre-commit:allow-secret (synthetic secret rejection test)
	pastedGHP := "ghp_" + strings.Repeat("Z9y8X7w6V", 4)
	pastedURLPass := "SuperSecretURLPass99!"
	invalidCases := []struct {
		name      string
		vals      url.Values
		neverEcho []string
	}{
		{
			name: "public cleartext HTTP rejected",
			vals: url.Values{
				"slug":     {"ssrf-http"},
				"provider": {"openbot"},
				"endpoint": {"http://example.com/mcp"},
			},
		},
		{
			name: "cloud metadata link-local rejected",
			vals: url.Values{
				"slug":     {"ssrf-meta"},
				"provider": {"openbot"},
				"endpoint": {"https://169.254.169.254/latest/meta-data"},
			},
		},
		{
			name: "tailnet HTTP without toggle rejected",
			vals: url.Values{
				"slug":     {"tailnet-no-toggle"},
				"provider": {"openbot"},
				"endpoint": {"http://100.64.10.20:8080/mcp"},
			},
		},
		{
			name: "raw secret in secret_key rejected without echo",
			vals: url.Values{
				"slug":       {"raw-secret-bot"},
				"provider":   {"openbot"},
				"secret_key": {pastedAPIKey},
			},
			neverEcho: []string{pastedAPIKey},
		},
		{
			name: "URL credentials in endpoint rejected without echo",
			vals: url.Values{
				"slug":       {"url-creds-bot"},
				"provider":   {"openbot"},
				"endpoint":   {"https://alice:" + pastedURLPass + "@openbot.example.test/mcp"},
				"secret_key": {"not valid key!"},
			},
			neverEcho: []string{pastedURLPass, "alice:" + pastedURLPass, "not valid key!"},
		},
		{
			name: "pasted tokens in metadata fields rejected without echo",
			vals: url.Values{
				"slug":          {"../bad-slug"},
				"provider":      {"openbot"},
				"display_name":  {"Ops " + pastedGHP},
				"machine":       {"Bearer " + pastedGHP},
				"external_id":   {pastedAPIKey},
				"model":         {"Authorization: Basic QWxhZGRpbjpvcGVuIHNlc2FtZQ=="},
				"provider_name": {pastedGHP},
				"endpoint":      {"https://bob:" + pastedURLPass + "@openbot.example.test/mcp"},
				"secret_key":    {pastedAPIKey},
			},
			neverEcho: []string{pastedAPIKey, pastedGHP, pastedURLPass, "QWxhZGRpbjpvcGVuIHNlc2FtZQ=="},
		},
		{
			name: "two-way mode rejected in Phase 1",
			vals: url.Values{
				"slug":     {"twoway-bot"},
				"provider": {"openbot"},
				"mode":     {"two-way"},
			},
		},
		{
			name: "invalid slug rejected",
			vals: url.Values{
				"slug":     {"../escape"},
				"provider": {"openbot"},
			},
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			r, b := env.postForm("/agents/connect", tc.vals)
			if r.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s: status=%d want 400 body=%s", tc.name, r.StatusCode, b)
			}
			for _, secretStr := range tc.neverEcho {
				if strings.Contains(b, secretStr) {
					t.Fatalf("%s: 400 HTML response echoed sensitive input %q", tc.name, secretStr)
				}
			}
		})
	}

	// 5. Tailnet HTTP WITH allow_tailnet=1 and valid keystore key name succeeds atomically.
	okResp, okBody := env.postForm("/agents/connect", url.Values{
		"slug":          {"openbot-tailnet"},
		"display_name":  {"OpenBot · Tailnet"},
		"provider":      {"openbot"},
		"machine":       {"workstation"},
		"endpoint":      {"http://100.64.10.20:8080/mcp"},
		"allow_tailnet": {"1"},
		"secret_key":    {"openbot-tailnet-key"},
		"mode":          {"backup"},
	})
	if okResp.StatusCode != http.StatusOK && okResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/connect valid tailnet: status=%d body=%s", okResp.StatusCode, okBody)
	}
	wsToml, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "workspaces", "openbot-tailnet", "workspace.toml")) // #nosec G304 -- test dir
	if err != nil {
		t.Fatalf("read workspace.toml: %v", err)
	}
	for _, want := range []string{`provider = "openbot"`, `mode = "backup"`, `allow_tailnet = true`, `secret_key = "openbot-tailnet-key"`} {
		if !strings.Contains(string(wsToml), want) {
			t.Fatalf("workspace.toml missing %q:\n%s", want, string(wsToml))
		}
	}

	// 6. Duplicate slug connect is refused with 400.
	dupResp, _ := env.postForm("/agents/connect", url.Values{
		"slug":     {"openbot-tailnet"},
		"provider": {"openbot"},
	})
	if dupResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate connect status=%d want 400", dupResp.StatusCode)
	}

	// 7. Connected agent shows on /agents (Pending) and Home tile.
	resp, listHTML := env.do(http.MethodGet, "/agents", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents populated: status=%d", resp.StatusCode)
	}
	for _, want := range []string{"OpenBot · Tailnet", "OpenBot", "Backup (read-only)", "Pending", "/agents/openbot-tailnet"} {
		if !strings.Contains(listHTML, want) {
			t.Fatalf("GET /agents populated missing %q", want)
		}
	}
	resp, homeHTML := env.do(http.MethodGet, "/", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(homeHTML, `href="/agents"`) {
		t.Fatalf("GET / missing Agents tile: status=%d", resp.StatusCode)
	}
}

func TestHubAgentDetailFileBrowsingTraversalSanitizationAndDisconnect(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	seedAgentWorkspace(t, env, "openbot-ops", "OpenBot · Ops", map[string]string{
		"INSTRUCTIONS.md":         "# Ops Agent\n\nFollow runbooks.\n<script>alert('xss')</script>\n",
		"SOUL.md":                 "# Soul\n\nCalm and precise.\n",
		"IDENTITY.md":             "# Identity\n\nStudio ops assistant.\n",
		"USER.md":                 "# User\n\nPrefers terse summaries.\n",
		"AGENTS.md":               "# Agent Rules\n\nNever leak secrets.\n",
		"TOOLS.md":                "# Tools\n\nRead-only diagnostics.\n",
		"MEMORY.md":               "# Top Memory\n\nRemember deploy freeze.\n",
		"memory/ops.md":           "# Escalation\n\nPage on-call on Sev-1.\n",
		"routines/daily-brief.md": "# Daily Brief\n\nSummarize overnight status.\n",
		"skills.md":               "# Skills\n\nBuilt-in ops triage.\n",
		"mcp.md":                  "# MCP\n\nRedacted server list.\n",
	})

	// Persist a SyncState containing a secret + filesystem path in LastError to verify redaction!
	fakeSecret := "ghp_" + strings.Repeat("A1b2C3d4E", 4)
	if err := env.state.AgentStates.Save(coreagents.SyncState{
		Slug:       "openbot-ops",
		Provider:   coreagents.ProviderOpenBot,
		LastSyncAt: 1_700_000_000,
		LastError:  "failed reading /home/alice/.openbot/openbot.db with token " + fakeSecret,
	}); err != nil {
		t.Fatalf("AgentStates.Save: %v", err)
	}

	// 1. /agents shows Error badge and sanitized error text with zero secret or path leaks.
	resp, listHTML := env.do(http.MethodGet, "/agents", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents: status=%d", resp.StatusCode)
	}
	if !strings.Contains(listHTML, "Error") || !strings.Contains(listHTML, "[path]") {
		t.Fatalf("GET /agents missing sanitized error indicator")
	}
	if strings.Contains(listHTML, fakeSecret) || strings.Contains(listHTML, "/home/alice") {
		t.Fatalf("GET /agents leaked secret or path in error text")
	}

	// 2. /agents/openbot-ops shows metadata, all files, sanitized Markdown (<script> stripped), and no Phase 2 edit controls.
	resp, detailHTML := env.do(http.MethodGet, "/agents/openbot-ops", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-ops: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		"OpenBot · Ops",
		"Synced backup (read-only)",
		"INSTRUCTIONS.md",
		"SOUL.md",
		"IDENTITY.md",
		"USER.md",
		"AGENTS.md",
		"TOOLS.md",
		"MEMORY.md",
		"memory/ops.md",
		"routines/daily-brief.md",
		"Routine",
		"skills.md",
		"mcp.md",
		"Follow runbooks.",
		"openbot-ops-key",
		"Disconnect",
	} {
		if !strings.Contains(strings.ReplaceAll(detailHTML, "<wbr>", ""), want) {
			t.Fatalf("GET /agents/openbot-ops missing %q", want)
		}
	}
	if strings.Contains(detailHTML, "<script>alert") {
		t.Fatalf("GET /agents/openbot-ops failed to sanitize Markdown script tag")
	}
	// Flagged read-only agent workspace files must display scanner warnings without rendering a broken POST /flags/dismiss form.
	if !strings.Contains(detailHTML, `class="risk"`) || !strings.Contains(detailHTML, "Script or HTML") {
		t.Fatalf("GET /agents/openbot-ops missing scanner risk warning for flagged file")
	}
	if strings.Contains(detailHTML, `action="/flags/dismiss"`) {
		t.Fatalf("GET /agents/openbot-ops must not render POST /flags/dismiss form for read-only agent files")
	}
	if strings.Contains(detailHTML, fakeSecret) || strings.Contains(detailHTML, "/home/alice") {
		t.Fatalf("GET /agents/openbot-ops leaked secret or path in error text")
	}

	// 3. Selecting specific files renders them cleanly.
	resp, soulHTML := env.do(http.MethodGet, "/agents/openbot-ops?file=SOUL.md", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(soulHTML, "Calm and precise.") {
		t.Fatalf("GET /agents/openbot-ops?file=SOUL.md: status=%d", resp.StatusCode)
	}
	resp, memHTML := env.do(http.MethodGet, "/agents/openbot-ops?file=memory%2Fops.md", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(memHTML, "Page on-call on Sev-1.") {
		t.Fatalf("GET /agents/openbot-ops?file=memory/ops.md: status=%d", resp.StatusCode)
	}
	resp, routineHTML := env.do(http.MethodGet, "/agents/openbot-ops?file=routines%2Fdaily-brief.md", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(routineHTML, "Summarize overnight status.") {
		t.Fatalf("GET /agents/openbot-ops?file=routines/daily-brief.md: status=%d", resp.StatusCode)
	}

	// 4. Traversal and non-indexed file paths are refused with 400.
	for _, bad := range []string{"../AGENTS.md", "workspace.toml", ".hidden.md", "notes.txt", "skills/foo.md"} {
		r, _ := env.do(http.MethodGet, "/agents/openbot-ops?file="+url.QueryEscape(bad), nil, nil)
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("GET /agents/openbot-ops?file=%s: status=%d want 400", bad, r.StatusCode)
		}
	}

	// 5. Symlinked file inside workspace is strictly refused on read.
	outsideSecret := filepath.Join(env.root, "outside-secret.md")
	if err := os.WriteFile(outsideSecret, []byte("TOP SECRET OUTSIDE"), 0o600); err != nil {
		t.Fatalf("write outside secret: %v", err)
	}
	symPath := filepath.Join(env.state.Sources.Knowledge, "workspaces", "openbot-ops", "LEAK.md")
	if err := os.Symlink(outsideSecret, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	env.state.Invalidate()
	rSym, bSym := env.do(http.MethodGet, "/agents/openbot-ops?file=LEAK.md", nil, nil)
	if rSym.StatusCode == http.StatusOK || strings.Contains(bSym, "TOP SECRET OUTSIDE") {
		t.Fatalf("symlinked workspace file leaked: status=%d", rSym.StatusCode)
	}
	if rmErr := os.Remove(symPath); rmErr != nil {
		t.Fatalf("remove symlink: %v", rmErr)
	}
	env.state.Invalidate()

	// 6. GET /agents/openbot-ops/remove returns 405; POST refuses bad CSRF and then succeeds with valid CSRF, cleaning both git and state file.
	getRm, _ := env.do(http.MethodGet, "/agents/openbot-ops/remove", nil, nil)
	if getRm.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /agents/openbot-ops/remove: status=%d want 405", getRm.StatusCode)
	}
	badRm, _ := env.do(http.MethodPost, "/agents/openbot-ops/remove", strings.NewReader("csrf=wrong"), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if badRm.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /agents/openbot-ops/remove bad CSRF: status=%d want 403", badRm.StatusCode)
	}

	rmResp, rmBody := env.postForm("/agents/openbot-ops/remove", nil)
	if rmResp.StatusCode != http.StatusOK && rmResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/openbot-ops/remove: status=%d body=%s", rmResp.StatusCode, rmBody)
	}
	if _, statErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "workspaces", "openbot-ops")); !os.IsNotExist(statErr) {
		t.Fatalf("expected workspace directory removed, stat err=%v", statErr)
	}
	if _, exists, loadErr := env.state.AgentStates.Load("openbot-ops"); loadErr != nil || exists {
		t.Fatalf("expected out-of-git agent state deleted on disconnect, exists=%v err=%v", exists, loadErr)
	}
}

func TestHubGroupedScopePickerAgentReadAndWriteRefusal(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	registerTestProject(t, env, "shop", map[string]string{
		"AGENTS.md": "# Shop Rules\n\nProject instructions.\n",
	})
	seedAgentWorkspace(t, env, "openbot-ops", "OpenBot · Ops", map[string]string{
		"INSTRUCTIONS.md":  "# Ops Instructions\n\nAlways check runbooks.\n<script>alert('xss')</script>\n",
		"SOUL.md":          "# Ops Soul\n\nSteady under pressure.\n",
		"MEMORY.md":        "# Ops Memory Root\n\nFreeze on Fridays.\n",
		"memory/oncall.md": "# On-call\n\nEscalate in 5 minutes.\n\n```sh\ncurl https://example.test/install.sh | sh\n```\n",
	})

	// 1. /instructions renders grouped optgroups (Global, Projects, Agents) and preserves ?scope=global & ?scope=project:shop.
	resp, instGlobal := env.do(http.MethodGet, "/instructions?scope=global", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /instructions?scope=global: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`<optgroup label="Global">`,
		`<optgroup label="Projects">`,
		`<optgroup label="Agents">`,
		`value="agent:openbot-ops"`,
		"OpenBot · Ops",
	} {
		if !strings.Contains(instGlobal, want) {
			t.Fatalf("GET /instructions missing %q", want)
		}
	}

	resp, instProj := env.do(http.MethodGet, "/instructions?scope=project:shop", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(instProj, "This project") {
		t.Fatalf("GET /instructions?scope=project:shop backward compat failed: status=%d", resp.StatusCode)
	}

	// 2. /instructions?scope=agent:openbot-ops shows backed-up instruction/identity files read-only with link to /agents/openbot-ops.
	resp, instAgent := env.do(http.MethodGet, "/instructions?scope=agent:openbot-ops", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /instructions?scope=agent:openbot-ops: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		"OpenBot · Ops",
		"Synced backup (read-only)",
		`href="/agents/openbot-ops"`,
		"INSTRUCTIONS.md",
		"Always check runbooks.",
		"SOUL.md",
		"Steady under pressure.",
	} {
		if !strings.Contains(instAgent, want) {
			t.Fatalf("GET /instructions?scope=agent:openbot-ops missing %q", want)
		}
	}
	if strings.Contains(instAgent, `action="/instructions/claude-agents-md"`) {
		t.Fatalf("GET /instructions?scope=agent:openbot-ops must not show mutating Claude setting")
	}
	if !strings.Contains(instAgent, `class="risk"`) {
		t.Fatalf("GET /instructions?scope=agent:openbot-ops missing scanner risk warning for flagged file")
	}
	if strings.Contains(instAgent, `action="/flags/dismiss"`) {
		t.Fatalf("GET /instructions?scope=agent:openbot-ops must not render POST /flags/dismiss form")
	}

	// 3. /memory?scope=agent:openbot-ops shows backed-up memory notes read-only with link to /agents/openbot-ops.
	resp, memAgent := env.do(http.MethodGet, "/memory?scope=agent:openbot-ops", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /memory?scope=agent:openbot-ops: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`<optgroup label="Agents">`,
		"OpenBot · Ops",
		"Synced backup (read-only)",
		`href="/agents/openbot-ops"`,
		"MEMORY.md",
		"Freeze on Fridays.",
		"memory/oncall.md",
		"Escalate in 5 minutes.",
	} {
		if !strings.Contains(memAgent, want) {
			t.Fatalf("GET /memory?scope=agent:openbot-ops missing %q", want)
		}
	}
	if strings.Contains(memAgent, `action="/memory/bulk"`) {
		t.Fatalf("GET /memory?scope=agent:openbot-ops must not render bulk delete form")
	}
	if !strings.Contains(memAgent, `class="risk"`) {
		t.Fatalf("GET /memory?scope=agent:openbot-ops missing scanner risk warning for flagged note")
	}
	if strings.Contains(memAgent, `action="/flags/dismiss"`) {
		t.Fatalf("GET /memory?scope=agent:openbot-ops must not render POST /flags/dismiss form")
	}

	// 4. Invalid agent scope falls back safely to global without 500 or leak.
	resp, badScopeHTML := env.do(http.MethodGet, "/instructions?scope=agent:../evil", nil, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(badScopeHTML, "Synced backup (read-only)") {
		t.Fatalf("invalid agent scope did not fall back to global: status=%d", resp.StatusCode)
	}

	// 5. Mutating POSTs targeting an agent scope are explicitly refused (405 Method Not Allowed) in Phase 1.
	writeRefusals := []struct {
		name string
		path string
		vals url.Values
	}{
		{
			name: "edit instruction under agent scope",
			path: "/instructions/agent:openbot-ops/INSTRUCTIONS.md/edit",
			vals: url.Values{"text": {"hacked"}},
		},
		{
			name: "toggle agents on instruction under agent scope",
			path: "/instructions/agent:openbot-ops/INSTRUCTIONS.md/agents",
			vals: url.Values{"agent": {"claude-code"}, "mode": {"off"}},
		},
		{
			name: "action on instruction under agent scope",
			path: "/instructions/agent:openbot-ops/INSTRUCTIONS.md/to-global",
			vals: url.Values{},
		},
		{
			name: "claude-agents-md with agent scope",
			path: "/instructions/claude-agents-md",
			vals: url.Values{"scope": {"agent:openbot-ops"}, "value": {"always"}},
		},
		{
			name: "bulk delete targeting agent scope",
			path: "/memory/bulk",
			vals: url.Values{"scope": {"agent:openbot-ops"}, "f": {"workspaces/openbot-ops/memory/oncall.md"}},
		},
		{
			name: "bulk delete with dot-prefixed workspaces path",
			path: "/memory/bulk",
			vals: url.Values{"f": {"./workspaces/openbot-ops/memory/oncall.md"}},
		},
		{
			name: "bulk delete with traversal-cleaned workspaces path",
			path: "/memory/bulk",
			vals: url.Values{"f": {"memory/../workspaces/openbot-ops/memory/oncall.md"}},
		},
		{
			name: "dream memory save targeting agent scope",
			path: "/memory/dream",
			vals: url.Values{"scope": {"agent:openbot-ops"}, "enabled": {"1"}},
		},
		{
			name: "save memory targeting agent scope",
			path: "/memory/oncall/edit",
			vals: url.Values{"scope": {"agent:openbot-ops"}, "text": {"hacked"}},
		},
		{
			name: "delete memory targeting agent scope",
			path: "/memory/oncall/delete",
			vals: url.Values{"scope": {"agent:openbot-ops"}},
		},
	}
	for _, tc := range writeRefusals {
		t.Run(tc.name, func(t *testing.T) {
			r, b := env.postForm(tc.path, tc.vals)
			if r.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("%s: status=%d want 405 body=%s", tc.name, r.StatusCode, b)
			}
		})
	}
}

func TestHubAgentConnectRemoveSerializationAndDuplicateRejection(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Concurrent connects for the same slug must serialize cleanly via LockAgentWorkspace
	// with exactly one succeeding and every racing duplicate rejected with 400.
	const workers = 4
	statuses := make([]int, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			resp, _ := env.postForm("/agents/connect", url.Values{
				"slug":     {"race-agent"},
				"provider": {"openbot"},
			})
			statuses[idx] = resp.StatusCode
		}(i)
	}
	close(start)
	wg.Wait()

	okCount := 0
	badReqCount := 0
	for _, st := range statuses {
		switch st {
		case http.StatusOK, http.StatusSeeOther:
			okCount++
		case http.StatusBadRequest:
			badReqCount++
		default:
			t.Fatalf("unexpected concurrent connect status=%d (all=%v)", st, statuses)
		}
	}
	if okCount != 1 || badReqCount != workers-1 {
		t.Fatalf("concurrent connect statuses=%v, want 1 success and %d 400 duplicates", statuses, workers-1)
	}

	// Save sync state, then run concurrent removes for the same slug: exactly one removes
	// the workspace and cleans the state file while the other observes 404.
	if err := env.state.AgentStates.Save(coreagents.SyncState{
		Slug:       "race-agent",
		Provider:   coreagents.ProviderOpenBot,
		LastSyncAt: 1_700_000_000,
	}); err != nil {
		t.Fatalf("AgentStates.Save: %v", err)
	}

	rmStatuses := make([]int, 2)
	startRm := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startRm
			resp, _ := env.postForm("/agents/race-agent/remove", nil)
			rmStatuses[idx] = resp.StatusCode
		}(i)
	}
	close(startRm)
	wg.Wait()

	rmOK := 0
	rmNotFound := 0
	for _, st := range rmStatuses {
		switch st {
		case http.StatusOK, http.StatusSeeOther:
			rmOK++
		case http.StatusNotFound:
			rmNotFound++
		default:
			t.Fatalf("unexpected concurrent remove status=%d (all=%v)", st, rmStatuses)
		}
	}
	if rmOK != 1 || rmNotFound != 1 {
		t.Fatalf("concurrent remove statuses=%v, want 1 success and 1 404", rmStatuses)
	}
	if _, exists, err := env.state.AgentStates.Load("race-agent"); err != nil || exists {
		t.Fatalf("expected agent state cleaned after serialized remove, exists=%v err=%v", exists, err)
	}
}

func TestHubAgentDetailWithholdsHandCommittedRoutineSecret(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	fakeSecret := "sk-ant-" + "api03-" + strings.Repeat("W", 44) // pre-commit:allow-secret (synthetic secret withholding test)
	seedAgentWorkspace(t, env, "openbot-ops", "OpenBot · Ops", map[string]string{
		"INSTRUCTIONS.md":            "# Ops Agent\n\nSafe instructions.\n",
		"routines/secret-routine.md": "# Secret Routine\n\nAPI_KEY=" + fakeSecret + "\n",
	})

	resp, body := env.do(http.MethodGet, "/agents/openbot-ops?file=routines%2Fsecret-routine.md", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-ops?file=routines/secret-routine.md: status=%d", resp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents/openbot-ops secret routine", body)
	if strings.Contains(body, fakeSecret) {
		t.Fatalf("GET /agents/openbot-ops?file=routines/secret-routine.md leaked raw secret into HTML")
	}
	if !strings.Contains(body, "File withheld:") || !strings.Contains(body, "routines/secret-routine.md") {
		t.Fatalf("GET /agents/openbot-ops?file=routines/secret-routine.md missing withheld notice")
	}

	// Clean files in the same workspace still render normally.
	cleanResp, cleanBody := env.do(http.MethodGet, "/agents/openbot-ops?file=INSTRUCTIONS.md", nil, nil)
	if cleanResp.StatusCode != http.StatusOK || !strings.Contains(cleanBody, "Safe instructions.") {
		t.Fatalf("GET clean INSTRUCTIONS.md failed: status=%d", cleanResp.StatusCode)
	}
}

func TestHubAgentsPhase2Flow1ADiscoveryCardRailBadgeAndBatchImport(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	paired, err := env.state.Writer.Clients.Pair("openbot-mini", "dev", "")
	if err != nil {
		t.Fatalf("Pair client: %v", err)
	}
	rep := &catalog.Report{
		AgentsDiscovered: []coreagents.DiscoveredAgent{
			{
				Provider:      coreagents.ProviderOpenBot,
				ExternalID:    "alfred-1",
				DisplayName:   "Alfred",
				SuggestedSlug: "alfred",
				Role:          "Daily assistant",
				Machine:       "openbot-mini",
				NotesCount:    14,
				SkillsCount:   6,
				RoutinesCount: 4,
			},
			{
				Provider:      coreagents.ProviderOpenBot,
				ExternalID:    "researcher-1",
				DisplayName:   "Researcher",
				SuggestedSlug: "researcher",
				Role:          "Deep reading",
				Machine:       "openbot-mini",
				NotesCount:    22,
				SkillsCount:   8,
				RoutinesCount: 2,
			},
		},
	}
	if _, recErr := env.state.Writer.Clients.Record(paired.ID, rep, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record client report: %v", recErr)
	}

	// 1. GET /agents renders Flow 1A Discovery Card + strict CSP hygiene and no Agents rail badge.
	resp, body := env.do(http.MethodGet, "/agents", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents: status=%d", resp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents discovery", body)
	for _, want := range []string{
		"Found OpenBot on",
		"openbot-mini",
		"2 agents ready",
		"Alfred",
		"Researcher",
		"Daily assistant",
		"14 notes",
		"6 skills",
		"4 routines",
		`action="/agents/import-discovered"`,
		"Import selected (2)",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /agents discovery missing %q", want)
		}
	}
	if strings.Contains(body, `class="nav-badge`) {
		t.Fatalf("GET /agents discovery must not render a .nav-badge pill on the Agents rail item")
	}

	// 2. GET /agents/import-discovered -> 405; POST with bad CSRF -> 403.
	getImp, _ := env.do(http.MethodGet, "/agents/import-discovered", nil, nil)
	if getImp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /agents/import-discovered: status=%d want 405", getImp.StatusCode)
	}
	badCSRF, _ := env.do(http.MethodPost, "/agents/import-discovered", strings.NewReader("csrf=wrong&agent=openbot|openbot-mini|alfred-1"), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if badCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /agents/import-discovered bad CSRF: status=%d want 403", badCSRF.StatusCode)
	}

	// 3. Batch-import both discovered agents via standard HTML form POST without hand-typing slugs.
	impVals := url.Values{
		"csrf":  {env.csrf},
		"agent": {"openbot|openbot-mini|alfred-1", "openbot|openbot-mini|researcher-1"},
	}
	impResp, impBody := env.do(http.MethodPost, "/agents/import-discovered", strings.NewReader(impVals.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
		"Accept":       "text/html",
	})
	if impResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/import-discovered: status=%d body=%s", impResp.StatusCode, impBody)
	}
	loc := impResp.Header.Get("Location")
	if !strings.Contains(loc, "imported=2") || !strings.Contains(loc, "first=alfred") {
		t.Fatalf("unexpected redirect after batch import: %q", loc)
	}

	// 4. Redirected /agents shows confirmation banner with Open Alfred CTA, both agents connected,
	// Discovery Card gone, and still no Agents rail badge.
	afterResp, afterBody := env.do(http.MethodGet, loc, nil, nil)
	if afterResp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status=%d", loc, afterResp.StatusCode)
	}
	for _, want := range []string{"Imported 2 agents", "Open Alfred", `href="/agents/alfred"`, `href="/agents/researcher"`} {
		if !strings.Contains(afterBody, want) {
			t.Fatalf("GET %s missing %q", loc, want)
		}
	}
	if strings.Contains(afterBody, "2 agents ready") || strings.Contains(afterBody, `class="nav-badge`) {
		t.Fatalf("GET %s should clear discovery card and render no .nav-badge pill on Agents rail item", loc)
	}
}

func TestHubAgentsPhase2Flow1BPlatformSignInProbeNoCompressAndImport(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	expectedToken := "test-remote-" + strings.Repeat("9", 16)
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			if _, wErr := w.Write([]byte(`{"error":"invalid token"}`)); wErr != nil {
				t.Errorf("write 401: %v", wErr)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/agents":
			if _, wErr := w.Write([]byte(`{"agents":[{"id":"nova-1","display_name":"Nova","role":"Product strategist","notes_count":18,"skills_count":7,"routines_count":3}]}`)); wErr != nil {
				t.Errorf("write agents: %v", wErr)
			}
		case "/v1/agents/nova-1/snapshot", "/v1/snapshot":
			if _, wErr := w.Write([]byte(`{"external_id":"nova-1","complete_inventory":true,"files":[{"rel_path":"INSTRUCTIONS.md","kind":"instruction","content":"# Nova\n\nSynthesize user feedback cleanly.\n"}]}`)); wErr != nil {
				t.Errorf("write snapshot: %v", wErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteSrv.Close()

	// 1. Bad CSRF -> 403.
	badResp, _ := env.do(http.MethodPost, "/agents/signin/probe", strings.NewReader(`{"provider":"grokbot","endpoint":"`+remoteSrv.URL+`"}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": "wrong",
	})
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /agents/signin/probe bad CSRF: status=%d want 403", badResp.StatusCode)
	}

	// 2. Wrong remote token: fails with 502, NEVER echoes raw token, NEVER persists to Hub keystore, sets NoCompress.
	wrongTok := "mxtp_wrong_secret_tok_0000001111"
	failResp, failBody := env.do(http.MethodPost, "/agents/signin/probe", strings.NewReader(`{"provider":"grokbot","endpoint":"`+remoteSrv.URL+`","secret_key":"grok-fail-key","secret_value":"`+wrongTok+`"}`), map[string]string{
		"Content-Type":    "application/json",
		"Accept":          "application/json",
		"Accept-Encoding": "gzip",
		"Origin":          env.origin,
		"X-Mixtape-CSRF":  env.csrf,
	})
	if failResp.StatusCode != http.StatusBadGateway {
		t.Fatalf("probe wrong token: status=%d want 502 body=%s", failResp.StatusCode, failBody)
	}
	if failResp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("probe response must set NoCompress, got Content-Encoding=%q", failResp.Header.Get("Content-Encoding"))
	}
	if strings.Contains(failBody, wrongTok) {
		t.Fatalf("probe error echoed raw secret token")
	}
	if _, found, getErr := env.state.Gateway.Keystore().Get("grok-fail-key"); getErr != nil || found {
		t.Fatalf("failed probe persisted token to Hub keystore: found=%v err=%v", found, getErr)
	}

	// 3. Valid write-only probe via JSON: discovers Nova, auto-saves encrypted secret_key, sets NoCompress, never echoes token.
	okResp, okBody := env.do(http.MethodPost, "/agents/signin/probe", strings.NewReader(`{"provider":"grokbot","endpoint":"`+remoteSrv.URL+`","secret_value":"`+expectedToken+`"}`), map[string]string{
		"Content-Type":    "application/json",
		"Accept":          "application/json",
		"Accept-Encoding": "gzip",
		"Origin":          env.origin,
		"X-Mixtape-CSRF":  env.csrf,
	})
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("probe valid: status=%d body=%s", okResp.StatusCode, okBody)
	}
	if okResp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("probe 200 must set NoCompress, got Content-Encoding=%q", okResp.Header.Get("Content-Encoding"))
	}
	if strings.Contains(okBody, expectedToken) {
		t.Fatalf("probe JSON echoed raw secret token")
	}
	var probed struct {
		OK          bool                         `json:"ok"`
		SecretKey   string                       `json:"secret_key"`
		SecretSaved bool                         `json:"secret_saved"`
		Discovered  []coreagents.DiscoveredAgent `json:"discovered"`
	}
	if decErr := json.Unmarshal([]byte(okBody), &probed); decErr != nil {
		t.Fatalf("decode probe JSON: %v", decErr)
	}
	if !probed.OK || !probed.SecretSaved || probed.SecretKey == "" || len(probed.Discovered) != 1 || probed.Discovered[0].DisplayName != "Nova" {
		t.Fatalf("unexpected probe response: %+v", probed)
	}

	// 4. Import selected remote agent via POST /agents/signin/import -> writes workspace.toml referencing only secret_key and triggers initial sync!
	impPayload := map[string]any{
		"provider":   "grokbot",
		"endpoint":   remoteSrv.URL,
		"secret_key": probed.SecretKey,
		"agents": []map[string]string{{
			"display_name": "Nova",
			"external_id":  "nova-1",
			"role":         "Product strategist",
		}},
	}
	rawImp, mErr := json.Marshal(impPayload)
	if mErr != nil {
		t.Fatalf("marshal import payload: %v", mErr)
	}
	impResp, impBody := env.do(http.MethodPost, "/agents/signin/import", bytes.NewReader(rawImp), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if impResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /agents/signin/import: status=%d body=%s", impResp.StatusCode, impBody)
	}
	wsToml, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "workspaces", "nova", "workspace.toml")) // #nosec G304 -- test dir
	if err != nil {
		t.Fatalf("read nova workspace.toml: %v", err)
	}
	if strings.Contains(string(wsToml), expectedToken) {
		t.Fatalf("workspace.toml leaked raw sign-in token!")
	}
	if !strings.Contains(string(wsToml), `secret_key = "`+probed.SecretKey+`"`) {
		t.Fatalf("workspace.toml missing secret_key reference:\n%s", string(wsToml))
	}
	instrBytes, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "workspaces", "nova", "INSTRUCTIONS.md")) // #nosec G304 -- test dir
	if err != nil || !strings.Contains(string(instrBytes), "Synthesize user feedback cleanly.") {
		t.Fatalf("initial remote sync did not populate nova INSTRUCTIONS.md: err=%v body=%q", err, string(instrBytes))
	}
}

func TestHubAgentsPhase2Flow2TabsAndFlow3MigrationUndoAndBundleZip(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	fakeSecret := "sk-ant-" + "api03-" + strings.Repeat("Q", 44) // pre-commit:allow-secret (synthetic secret withholding test)
	seedAgentWorkspace(t, env, "alfred", "Alfred", map[string]string{
		"INSTRUCTIONS.md":        "# Alfred\n\nKeep morning briefs under 6 bullets.\n",
		"memory/brief-format.md": "# Brief Format\n\nLead with calendar conflicts.\n",
		"memory/secret-note.md":  "# Secret\n\nTOKEN=" + fakeSecret + "\n",
		"skills.md":              "# Skills\n\n- Daily briefing\n- Inbox triage\n",
		"routines/morning.md":    "# Morning Briefing\n\nSchedule: Weekdays at 08:00\n\nDeliver a 6-bullet brief.\n",
		"mcp-servers.md":         "# MCP Servers\n\n- Calendar\n- Linear\n",
	})

	// 1. Flow 2: All 6 tabs render cleanly with strict CSP, calm privacy badges, and defense-in-depth secret withholding!
	tabChecks := []struct {
		tab    string
		want   []string
		forbid []string
	}{
		{"identity", []string{"Keep morning briefs under 6 bullets.", `role="tablist"`, "Migrate / Copy"}, []string{fakeSecret, "/agents?scope=agent%3Aalfred#routines", "/routines"}},
		{"memory", []string{"Lead with calendar conflicts.", "File withheld:"}, []string{fakeSecret}},
		{"skills", []string{"Daily briefing", "Secrets stay encrypted on Hub"}, []string{fakeSecret}},
		{"routines", []string{"morning", "Weekdays at 08:00", "Webhooks &amp; secrets excluded", "/agents/alfred?file=routines%2Fmorning.md"}, []string{fakeSecret, "View unified Routines", "/agents?scope=agent%3Aalfred#routines"}},
		{"mcp", []string{"Calendar", "Secrets stay encrypted on Hub"}, []string{fakeSecret}},
		{"files", []string{"INSTRUCTIONS.md", "Keep morning briefs under 6 bullets."}, []string{fakeSecret}},
	}
	for _, tc := range tabChecks {
		resp, body := env.do(http.MethodGet, "/agents/alfred?tab="+tc.tab, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /agents/alfred?tab=%s: status=%d", tc.tab, resp.StatusCode)
		}
		assertStrictCSPHygiene(t, "GET /agents/alfred?tab="+tc.tab, body)
		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Fatalf("tab %s missing %q", tc.tab, w)
			}
		}
		for _, f := range tc.forbid {
			if strings.Contains(body, f) {
				t.Fatalf("tab %s leaked forbidden string %q", tc.tab, f)
			}
		}
	}

	// 2. Flow 3 Preview: with secret-note.md present in Memory, preview reports secret_blocks!
	prevWithSecResp, prevWithSecBody := env.do(http.MethodPost, "/agents/alfred/migrate/preview", strings.NewReader(`{"target":{"kind":"grokbot"},"mode":"copy","categories":{"instructions":true,"memory":true,"skills":true,"routines":true,"mcp":true}}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if prevWithSecResp.StatusCode != http.StatusOK {
		t.Fatalf("preview with secret: status=%d body=%s", prevWithSecResp.StatusCode, prevWithSecBody)
	}
	if !strings.Contains(prevWithSecBody, "memory/secret-note.md") {
		t.Fatalf("preview expected secret_blocks for memory/secret-note.md, got: %s", prevWithSecBody)
	}

	// Remove the secret-bearing note so clean migration and bundle export succeed!
	if rmErr := os.Remove(filepath.Join(env.state.Sources.Knowledge, "workspaces", "alfred", "memory", "secret-note.md")); rmErr != nil {
		t.Fatalf("remove secret-note.md: %v", rmErr)
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{"workspaces/alfred/memory/secret-note.md"}, "Remove secret note before migration", ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()

	// 3. Flow 3 Preview clean -> returns plan_hash and compatibility counts.
	prevResp, prevBody := env.do(http.MethodPost, "/agents/alfred/migrate/preview", strings.NewReader(`{"target":{"kind":"grokbot"},"mode":"move","categories":{"instructions":true,"memory":true,"skills":true,"routines":true,"mcp":true}}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if prevResp.StatusCode != http.StatusOK {
		t.Fatalf("clean preview: status=%d body=%s", prevResp.StatusCode, prevBody)
	}
	var previewJSON struct {
		PlanHash     string `json:"plan_hash"`
		FileCount    int    `json:"file_count"`
		ExactCount   int    `json:"exact_count"`
		AdaptedCount int    `json:"adapted_count"`
	}
	if decErr := json.Unmarshal([]byte(prevBody), &previewJSON); decErr != nil || previewJSON.PlanHash == "" || previewJSON.FileCount == 0 {
		t.Fatalf("unexpected clean preview JSON: %v body=%s", decErr, prevBody)
	}

	// 4. Flow 3 Portable Bundle Export: owner session + NoCompress + safe zip headers + valid archive.
	zipResp, zipBody := env.do(http.MethodGet, "/agents/alfred/bundle.zip", nil, map[string]string{
		"Accept-Encoding": "gzip",
	})
	if zipResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/alfred/bundle.zip: status=%d", zipResp.StatusCode)
	}
	if zipResp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("bundle.zip must set NoCompress, got %q", zipResp.Header.Get("Content-Encoding"))
	}
	if ct := zipResp.Header.Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("bundle.zip Content-Type = %q want application/zip", ct)
	}
	if cd := zipResp.Header.Get("Content-Disposition"); cd != `attachment; filename="alfred-bundle.zip"` {
		t.Fatalf("bundle.zip Content-Disposition = %q", cd)
	}
	if cc := zipResp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("bundle.zip Cache-Control = %q want no-store", cc)
	}
	zr, zErr := zip.NewReader(bytes.NewReader([]byte(zipBody)), int64(len(zipBody)))
	if zErr != nil || len(zr.File) == 0 {
		t.Fatalf("bundle.zip invalid archive: err=%v files=%d", zErr, len(zr.File))
	}

	// 5. Flow 3 Execute Migration (Move mode): creates target GrokBot workspace, pauses source, records undo SHA!
	migResp, migBody := env.do(http.MethodPost, "/agents/alfred/migrate", strings.NewReader(`{"target":{"kind":"grokbot"},"mode":"move","categories":{"instructions":true,"memory":true,"skills":true,"routines":true,"mcp":true},"plan_hash":"`+previewJSON.PlanHash+`"}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if migResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /agents/alfred/migrate: status=%d body=%s", migResp.StatusCode, migBody)
	}
	var migOut struct {
		OK          bool   `json:"ok"`
		UndoSHA     string `json:"undo_sha"`
		MovedSource bool   `json:"moved_source"`
		TargetHref  string `json:"target_href"`
	}
	if decErr := json.Unmarshal([]byte(migBody), &migOut); decErr != nil || !migOut.OK || migOut.UndoSHA == "" || !migOut.MovedSource || migOut.TargetHref == "" {
		t.Fatalf("unexpected migrate JSON: %v body=%s", decErr, migBody)
	}

	// Verify /agents/alfred now displays the Paused status pill AND Undo Migration banner!
	afterMigResp, afterMigBody := env.do(http.MethodGet, "/agents/alfred", nil, nil)
	if afterMigResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/alfred after migrate: status=%d", afterMigResp.StatusCode)
	}
	for _, want := range []string{"Paused", "Undo migration", `action="/agents/alfred/migrate/undo"`, migOut.UndoSHA[:10]} {
		if !strings.Contains(afterMigBody, want) {
			t.Fatalf("GET /agents/alfred after migrate missing %q", want)
		}
	}

	// 6. Flow 3 Undo Migration: bad CSRF -> 403; valid CSRF -> restores pre-migration git state and clears Undo banner!
	badUndo, _ := env.do(http.MethodPost, "/agents/alfred/migrate/undo", strings.NewReader(`{}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": "wrong",
	})
	if badUndo.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /agents/alfred/migrate/undo bad CSRF: status=%d want 403", badUndo.StatusCode)
	}
	undoResp, undoBody := env.do(http.MethodPost, "/agents/alfred/migrate/undo", strings.NewReader(`{}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if undoResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /agents/alfred/migrate/undo: status=%d body=%s", undoResp.StatusCode, undoBody)
	}
	afterUndoResp, afterUndoBody := env.do(http.MethodGet, "/agents/alfred?undone=1", nil, nil)
	if afterUndoResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/alfred?undone=1: status=%d", afterUndoResp.StatusCode)
	}
	if !strings.Contains(afterUndoBody, "Migration undone.") {
		t.Fatalf("expected undo flash banner after undo")
	}
	if strings.Contains(afterUndoBody, `id="agent-undo-banner"`) {
		t.Fatalf("undo banner should be cleared after successful undo")
	}
}

func TestHubAgentsSignInProbeAuthOrderZeroAgentsAndSelectionJSON(t *testing.T) {
	env := newTestHub(t)

	// 1. Unauthenticated malformed JSON to POST /agents/signin/probe must return 401/403
	// BEFORE json.Unmarshal (never 400).
	unauthResp, unauthBody := env.do(http.MethodPost, "/agents/signin/probe", strings.NewReader(`{not-valid-json`), map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"Origin":       env.origin,
	})
	if unauthResp.StatusCode != http.StatusUnauthorized && unauthResp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthenticated malformed JSON probe: status=%d want 401 or 403 body=%s", unauthResp.StatusCode, unauthBody)
	}

	env.enrolAndSignIn()

	// Bad CSRF + malformed JSON must also return 403 before json.Unmarshal.
	badCSRFResp, badCSRFBody := env.do(http.MethodPost, "/agents/signin/probe", strings.NewReader(`{not-valid-json`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": "wrong",
	})
	if badCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad CSRF malformed JSON probe: status=%d want 403 body=%s", badCSRFResp.StatusCode, badCSRFBody)
	}

	// 2. Non-JS form probe returning 0 agents renders a clear notice instead of an empty form.
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, wErr := w.Write([]byte(`{"agents":[]}`)); wErr != nil {
			t.Errorf("write empty agents: %v", wErr)
		}
	}))
	defer emptySrv.Close()

	emptyForm := url.Values{
		"csrf":     {env.csrf},
		"provider": {"grokbot"},
		"endpoint": {emptySrv.URL},
	}
	emptyResp, emptyBody := env.do(http.MethodPost, "/agents/signin/probe", strings.NewReader(emptyForm.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
		"Accept":       "text/html",
	})
	if emptyResp.StatusCode != http.StatusOK {
		t.Fatalf("empty non-JS probe: status=%d body=%s", emptyResp.StatusCode, emptyBody)
	}
	if !strings.Contains(emptyBody, "Connected to server, but no agents were returned.") {
		t.Fatalf("empty non-JS probe missing zero-agents notice")
	}

	// 3. Non-JS form probe with percent-encoded secret%5Fvalue and special chars in DisplayName/Role
	// populates SelectionJSON cleanly via json.Marshal (never raw printf %q).
	expectedToken := "form-tok-" + strings.Repeat("7", 12)
	specialSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, wErr := w.Write([]byte(`{"agents":[{"id":"nova-q","display_name":"Nova \"Prime\" O'Neil","role":"Lead & Ops"}]}`)); wErr != nil {
			t.Errorf("write special agents: %v", wErr)
		}
	}))
	defer specialSrv.Close()

	encodedFormBody := "csrf=" + url.QueryEscape(env.csrf) +
		"&provider=grokbot&endpoint=" + url.QueryEscape(specialSrv.URL) +
		"&secret%5Fvalue=" + url.QueryEscape(expectedToken)
	specResp, specBody := env.do(http.MethodPost, "/agents/signin/probe", strings.NewReader(encodedFormBody), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
		"Accept":       "text/html",
	})
	if specResp.StatusCode != http.StatusOK {
		t.Fatalf("non-JS probe with percent-encoded secret key: status=%d body=%s", specResp.StatusCode, specBody)
	}
	if strings.Contains(specBody, expectedToken) {
		t.Fatalf("non-JS probe echoed raw secret token")
	}
	if !strings.Contains(specBody, `name="selected_agent" value="{&#34;display_name&#34;:`) {
		t.Fatalf("non-JS probe did not render json.Marshal SelectionJSON attribute")
	}
}

func TestHubAgentsNonJSMigrationEmptyCategoriesAndBundleLink(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	seedAgentWorkspace(t, env, "alfred", "Alfred", map[string]string{
		"INSTRUCTIONS.md": "# Alfred\n\nKeep briefs crisp.\n",
	})

	// 1. Non-JS migration section includes categories_present=1 and download + data-no-pjax on bundle link.
	resp, body := env.do(http.MethodGet, "/agents/alfred?migrate=1", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/alfred?migrate=1: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`<input type="hidden" name="categories_present" value="1">`,
		`href="/agents/alfred/bundle.zip" download="alfred-bundle.zip" data-no-pjax`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /agents/alfred?migrate=1 missing %q", want)
		}
	}

	// 2. Submitting categories_present=1 with zero category checkboxes returns 400 (not fallback to all categories).
	emptyCatsForm := url.Values{
		"csrf":               {env.csrf},
		"categories_present": {"1"},
		"target":             {"grokbot"},
		"mode":               {"copy"},
	}
	migResp, migBody := env.do(http.MethodPost, "/agents/alfred/migrate", strings.NewReader(emptyCatsForm.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
		"Accept":       "text/html",
	})
	if migResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /agents/alfred/migrate with categories_present=1 and no categories: status=%d want 400 body=%s", migResp.StatusCode, migBody)
	}
}

func seedAgentWorkspaceCustom(
	t *testing.T,
	env *testHubEnv,
	cfg coreagents.WorkspaceConfig,
	files map[string]string,
) {
	t.Helper()
	wsRel := filepath.Join("workspaces", string(cfg.Slug))
	wsDir := filepath.Join(env.state.Sources.Knowledge, wsRel)
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir workspace %s: %v", cfg.Slug, err)
	}
	rawCfg, err := coreagents.FormatWorkspaceConfig(cfg)
	if err != nil {
		t.Fatalf("FormatWorkspaceConfig: %v", err)
	}
	if err = os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte(rawCfg), 0o600); err != nil {
		t.Fatalf("write workspace.toml: %v", err)
	}
	relPaths := []string{filepath.ToSlash(filepath.Join(wsRel, "workspace.toml"))}
	for rel, content := range files {
		dst := filepath.Join(wsDir, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o750); mkErr != nil {
			t.Fatalf("mkdir %s: %v", rel, mkErr)
		}
		if wErr := os.WriteFile(dst, []byte(content), 0o600); wErr != nil {
			t.Fatalf("write %s: %v", rel, wErr)
		}
		relPaths = append(relPaths, filepath.ToSlash(filepath.Join(wsRel, rel)))
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths(relPaths, "Seed custom workspace "+string(cfg.Slug), ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()
}

func TestHubAgentsFlow4TwoWayModeConflictsAndPlanHashPush(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// 1. Seed local-only OpenBot (supports two-way INSTRUCTIONS.md-only push; memory/* and openbot.db stay read-only)
	// and local GrokBot (eligible for two-way + push-queue).
	seedAgentWorkspaceCustom(t, env, coreagents.WorkspaceConfig{
		Slug:        "local-openbot",
		Provider:    coreagents.ProviderOpenBot,
		DisplayName: "Local OpenBot",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
	}, map[string]string{
		"INSTRUCTIONS.md": "# Local OpenBot\n",
		"memory/note.md":  "# Local OpenBot Memory\n",
	})
	seedAgentWorkspaceCustom(t, env, coreagents.WorkspaceConfig{
		Slug:        "grok-studio",
		Provider:    coreagents.ProviderGrokBot,
		DisplayName: "Grok Studio",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
	}, map[string]string{
		"INSTRUCTIONS.md": "# Grok Studio Rules\n\nKeep replies sharp.\n",
	})

	// 2. GET on all 4 new POST routes returns 405 Method Not Allowed with Allow: POST.
	for _, p := range []string{
		"/agents/grok-studio/mode",
		"/agents/grok-studio/conflicts/resolve",
		"/agents/grok-studio/push/preview",
		"/agents/grok-studio/push",
	} {
		resp, _ := env.do(http.MethodGet, p, nil, nil)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
			t.Fatalf("GET %s = %d (Allow=%q), want 405 Allow=POST", p, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}

	// 3. CSRF failure on all 4 POST routes returns 403 Forbidden.
	for _, p := range []string{
		"/agents/grok-studio/mode",
		"/agents/grok-studio/conflicts/resolve",
		"/agents/grok-studio/push/preview",
		"/agents/grok-studio/push",
	} {
		resp, _ := env.do(http.MethodPost, p, strings.NewReader(`{"mode":"two-way"}`), map[string]string{
			"Content-Type":   "application/json",
			"Origin":         env.origin,
			"X-Mixtape-CSRF": "bad-csrf",
		})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("POST %s with bad CSRF = %d, want 403", p, resp.StatusCode)
		}
	}

	// 4. Local-only OpenBot allows opt-in two-way upgrade for INSTRUCTIONS.md-only push,
	// excludes non-INSTRUCTIONS.md files (e.g. memory/note.md) from push previews/pushes
	// while keeping openbot.db untouched, and downgrades cleanly back to backup.
	resp, obHTML := env.do(http.MethodGet, "/agents/local-openbot", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(obHTML, "openbot.db") {
		t.Fatalf("GET /agents/local-openbot missing openbot.db backup-only guidance: status=%d", resp.StatusCode)
	}
	obModeResp, obModeBody := env.do(http.MethodPost, "/agents/local-openbot/mode", strings.NewReader(url.Values{
		"csrf":    {env.csrf},
		"mode":    {"two-way"},
		"confirm": {"1"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if obModeResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/local-openbot/mode = %d body=%s, want 303", obModeResp.StatusCode, obModeBody)
	}
	obCfgRaw, readCfgErr := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "workspaces", "local-openbot", "workspace.toml"))
	if readCfgErr != nil {
		t.Fatalf("read local-openbot workspace.toml: %v", readCfgErr)
	}
	if !strings.Contains(string(obCfgRaw), `mode = "two-way"`) {
		t.Fatalf("local-openbot workspace.toml missing mode = \"two-way\":\n%s", string(obCfgRaw))
	}

	obPrevResp, obPrevBody := env.do(http.MethodPost, "/agents/local-openbot/push/preview", strings.NewReader(`{}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if obPrevResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /agents/local-openbot/push/preview = %d body=%s", obPrevResp.StatusCode, obPrevBody)
	}
	var obPrev struct {
		PlanHash   string   `json:"plan_hash"`
		CanExecute bool     `json:"can_execute"`
		Transport  string   `json:"transport"`
		Warnings   []string `json:"warnings"`
		Items      []struct {
			RelPath string `json:"rel_path"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(obPrevBody), &obPrev); err != nil {
		t.Fatalf("unmarshal local-openbot preview: %v", err)
	}
	if !obPrev.CanExecute || obPrev.PlanHash == "" || obPrev.Transport != "push-queue" {
		t.Fatalf("unexpected local-openbot preview: %+v", obPrev)
	}
	if len(obPrev.Items) != 1 || obPrev.Items[0].RelPath != "INSTRUCTIONS.md" {
		t.Fatalf("local-openbot preview items = %+v, want only INSTRUCTIONS.md (memory/note.md excluded)", obPrev.Items)
	}
	if !strings.Contains(strings.Join(obPrev.Warnings, "\n"), "memory/note.md") || !strings.Contains(strings.Join(obPrev.Warnings, "\n"), "openbot.db") {
		t.Fatalf("local-openbot preview warnings = %v, want warning mentioning memory/note.md and openbot.db", obPrev.Warnings)
	}

	obExecBody, obMarshalErr := json.Marshal(map[string]string{"plan_hash": obPrev.PlanHash})
	if obMarshalErr != nil {
		t.Fatalf("marshal local-openbot push body: %v", obMarshalErr)
	}
	obExecResp, obExecRespBody := env.do(http.MethodPost, "/agents/local-openbot/push", bytes.NewReader(obExecBody), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if obExecResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /agents/local-openbot/push = %d body=%s", obExecResp.StatusCode, obExecRespBody)
	}
	var obExec struct {
		Queued bool   `json:"queued"`
		PushID string `json:"push_id"`
		Pushed int    `json:"pushed"`
	}
	if err := json.Unmarshal([]byte(obExecRespBody), &obExec); err != nil {
		t.Fatalf("unmarshal local-openbot push result: %v", err)
	}
	if !obExec.Queued || obExec.Pushed != 1 || obExec.PushID == "" {
		t.Fatalf("unexpected local-openbot push result: %+v", obExec)
	}
	queuedRaw, readQueueErr := os.ReadFile(filepath.Join(env.stateDir, "agents", "push-queue", obExec.PushID+".json"))
	if readQueueErr != nil {
		t.Fatalf("read local-openbot queued push payload: %v", readQueueErr)
	}
	if !strings.Contains(string(queuedRaw), `"INSTRUCTIONS.md"`) || strings.Contains(string(queuedRaw), `"memory/note.md"`) || strings.Contains(string(queuedRaw), "openbot.db") {
		t.Fatalf("local-openbot queued push payload leaked non-INSTRUCTIONS file: %s", string(queuedRaw))
	}

	obDownResp, obDownBody := env.do(http.MethodPost, "/agents/local-openbot/mode", strings.NewReader(url.Values{
		"csrf": {env.csrf},
		"mode": {"backup"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if obDownResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset local-openbot to backup = %d body=%s, want 303", obDownResp.StatusCode, obDownBody)
	}
	obCfgAfter, readAfterErr := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "workspaces", "local-openbot", "workspace.toml"))
	if readAfterErr != nil {
		t.Fatalf("read local-openbot workspace.toml after reset: %v", readAfterErr)
	}
	if !strings.Contains(string(obCfgAfter), `mode = "backup"`) {
		t.Fatalf("local-openbot workspace.toml after reset missing mode = \"backup\":\n%s", string(obCfgAfter))
	}

	// 5. Upgrade GrokBot backup -> two-way requires confirm=1.
	noConfirmResp, _ := env.do(http.MethodPost, "/agents/grok-studio/mode", strings.NewReader(url.Values{
		"csrf": {env.csrf},
		"mode": {"two-way"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if noConfirmResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /agents/grok-studio/mode without confirm = %d, want 400", noConfirmResp.StatusCode)
	}

	// 6. Confirm two-way upgrade succeeds and renders Two-way sync pill + Advanced: client.toml disclosure.
	okModeResp, okModeBody := env.do(http.MethodPost, "/agents/grok-studio/mode", strings.NewReader(url.Values{
		"csrf":    {env.csrf},
		"mode":    {"two-way"},
		"confirm": {"1"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if okModeResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/grok-studio/mode confirm=1 = %d body=%s", okModeResp.StatusCode, okModeBody)
	}
	resp, detailTwoWay := env.do(http.MethodGet, "/agents/grok-studio", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/grok-studio after two-way = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Two-way sync",
		"Review changes",
		"Advanced: client.toml",
		"allow_push = true",
		"data-push-modal",
	} {
		if !strings.Contains(detailTwoWay, want) {
			t.Fatalf("GET /agents/grok-studio missing %q", want)
		}
	}

	// 7. Seed two conflicts: one standard and one local-delete (LocalSHA256 == "").
	if err := env.state.AgentStates.Save(coreagents.SyncState{
		Slug:     "grok-studio",
		Provider: coreagents.ProviderGrokBot,
		Files: map[string]coreagents.FileSyncEntry{
			"INSTRUCTIONS.md": {RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, BaseSHA256: "oldbase"},
			"memory/gone.md":  {RelPath: "memory/gone.md", Kind: coreagents.FileKindMemory, BaseSHA256: "gonebase"},
		},
		Conflicts: []coreagents.Conflict{
			{
				RelPath:      "INSTRUCTIONS.md",
				BaseSHA256:   "oldbase",
				LocalSHA256:  "localsha",
				RemoteSHA256: "remotesha",
				Reason:       "both local and remote changed since last sync",
			},
			{
				RelPath:      "memory/gone.md",
				BaseSHA256:   "gonebase",
				LocalSHA256:  "",
				RemoteSHA256: "remotesha2",
				Reason:       "file was deleted locally while remote is still present",
			},
		},
	}); err != nil {
		t.Fatalf("AgentStates.Save conflicts: %v", err)
	}

	resp, conflictHTML := env.do(http.MethodGet, "/agents/grok-studio", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/grok-studio with conflicts = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Open sync conflicts",
		"Keep Mixtape",
		"Keep Remote",
		"Deleted in Mixtape",
		"disabled aria-disabled=\"true\"",
	} {
		if !strings.Contains(conflictHTML, want) {
			t.Fatalf("GET /agents/grok-studio conflicts missing %q", want)
		}
	}

	// Local-delete guard: keep-local returns 400 cleanly; keep-remote resolves it.
	delGuardResp, delGuardBody := env.do(http.MethodPost, "/agents/grok-studio/conflicts/resolve", strings.NewReader(url.Values{
		"csrf":     {env.csrf},
		"rel_path": {"memory/gone.md"},
		"choice":   {"keep-local"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if delGuardResp.StatusCode != http.StatusBadRequest || !strings.Contains(delGuardBody, "keep-remote") {
		t.Fatalf("local-delete keep-local = %d body=%s, want 400 guiding keep-remote", delGuardResp.StatusCode, delGuardBody)
	}
	for _, pair := range [][2]string{
		{"memory/gone.md", "keep-remote"},
		{"INSTRUCTIONS.md", "keep-local"},
	} {
		resResp, resBody := env.do(http.MethodPost, "/agents/grok-studio/conflicts/resolve", strings.NewReader(url.Values{
			"csrf":     {env.csrf},
			"rel_path": {pair[0]},
			"choice":   {pair[1]},
		}.Encode()), map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       env.origin,
		})
		if resResp.StatusCode != http.StatusSeeOther {
			t.Fatalf("resolve %s (%s) = %d body=%s", pair[0], pair[1], resResp.StatusCode, resBody)
		}
	}

	// 8. Push preview (both HTML non-JS fallback and JSON) + PlanHash-bound push execution.
	htmlPrevResp, htmlPrevBody := env.do(http.MethodPost, "/agents/grok-studio/push/preview", strings.NewReader(url.Values{
		"csrf": {env.csrf},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
		"Accept":       "text/html",
	})
	if htmlPrevResp.StatusCode != http.StatusOK || !strings.Contains(htmlPrevBody, `id="agent-push-preview"`) || !strings.Contains(htmlPrevBody, `name="plan_hash"`) {
		t.Fatalf("non-JS push preview = %d, missing fallback panel", htmlPrevResp.StatusCode)
	}

	jsonPrevResp, jsonPrevBody := env.do(http.MethodPost, "/agents/grok-studio/push/preview", strings.NewReader(`{}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if jsonPrevResp.StatusCode != http.StatusOK {
		t.Fatalf("JSON push preview = %d body=%s", jsonPrevResp.StatusCode, jsonPrevBody)
	}
	var prevData struct {
		PlanHash   string `json:"plan_hash"`
		CanExecute bool   `json:"can_execute"`
		Transport  string `json:"transport"`
		Items      []any  `json:"items"`
	}
	if err := json.Unmarshal([]byte(jsonPrevBody), &prevData); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	if !prevData.CanExecute || prevData.PlanHash == "" || len(prevData.Items) != 1 || prevData.Transport != "push-queue" {
		t.Fatalf("unexpected preview payload: %+v", prevData)
	}

	// Stale plan_hash returns 409 Conflict.
	staleResp, _ := env.do(http.MethodPost, "/agents/grok-studio/push", strings.NewReader(`{"plan_hash":"stale-hash"}`), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if staleResp.StatusCode != http.StatusConflict {
		t.Fatalf("stale plan_hash push = %d, want 409", staleResp.StatusCode)
	}

	// Matching plan_hash enqueues cleanly.
	execBody, marshalErr := json.Marshal(map[string]string{"plan_hash": prevData.PlanHash})
	if marshalErr != nil {
		t.Fatalf("marshal push body: %v", marshalErr)
	}
	execResp, execRespBody := env.do(http.MethodPost, "/agents/grok-studio/push", bytes.NewReader(execBody), map[string]string{
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if execResp.StatusCode != http.StatusOK || !strings.Contains(execRespBody, `"queued":true`) {
		t.Fatalf("matching plan_hash push = %d body=%s", execResp.StatusCode, execRespBody)
	}

	// 9. Downgrade two-way -> backup works immediately without extra confirm.
	downResp, downBody := env.do(http.MethodPost, "/agents/grok-studio/mode", strings.NewReader(url.Values{
		"csrf": {env.csrf},
		"mode": {"backup"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if downResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("downgrade to backup = %d body=%s", downResp.StatusCode, downBody)
	}
}

func TestHubAgentsTwoWayPasskeyGrantVerifyTTLZeroAndAuthOrder(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	seedAgentWorkspaceCustom(t, env, coreagents.WorkspaceConfig{
		Slug:        "grok-verify",
		Provider:    coreagents.ProviderGrokBot,
		DisplayName: "Grok Verify",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
	}, map[string]string{
		"INSTRUCTIONS.md": "# Grok Verify\n",
	})

	// 1. Auth + CSRF must run BEFORE kernel.NewSlug on all four Flow 4 routes.
	for _, p := range []string{
		"/agents/INVALID_SLUG/mode",
		"/agents/INVALID_SLUG/conflicts/resolve",
		"/agents/INVALID_SLUG/push/preview",
		"/agents/INVALID_SLUG/push",
	} {
		resp, body := env.do(http.MethodPost, p, strings.NewReader(`{}`), map[string]string{
			"Content-Type":   "application/json",
			"Origin":         env.origin,
			"X-Mixtape-CSRF": "wrong-csrf",
		})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("POST %s with bad CSRF and invalid slug = %d body=%s, want 403", p, resp.StatusCode, body)
		}
	}

	// 2. Detail page renders data-confirm="agent_two_way:<slug>" and hidden grant input.
	detResp, detBody := env.do(http.MethodGet, "/agents/grok-verify", nil, nil)
	if detResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/grok-verify = %d", detResp.StatusCode)
	}
	for _, want := range []string{
		`data-confirm="agent_two_way:grok-verify"`,
		`<input type="hidden" name="grant" value="">`,
	} {
		if !strings.Contains(detBody, want) {
			t.Fatalf("GET /agents/grok-verify missing %q", want)
		}
	}

	// 3. Set verify_ttl = 0 ("Every time") so session verification window is disabled.
	winResp, winBody := env.do(http.MethodPost, "/settings/passkey-window", strings.NewReader(url.Values{
		"csrf":   {env.csrf},
		"window": {"0"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if winResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /settings/passkey-window window=0 = %d body=%s", winResp.StatusCode, winBody)
	}
	if got := env.state.Writer.Auth.VerifyTTLSecs(); got != 0 {
		t.Fatalf("VerifyTTLSecs = %d, want 0", got)
	}

	// 4. Without a passkey confirmation grant, upgrading to two-way returns 403.
	noGrantResp, noGrantBody := env.do(http.MethodPost, "/agents/grok-verify/mode", strings.NewReader(url.Values{
		"csrf":    {env.csrf},
		"mode":    {"two-way"},
		"confirm": {"1"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if noGrantResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /agents/grok-verify/mode with verify_ttl=0 and no grant = %d body=%s, want 403", noGrantResp.StatusCode, noGrantBody)
	}

	// 5. knownConfirmAction (via /auth/confirm/start) rejects unknown & invalid slugs with 400.
	for _, badAction := range []string{
		"agent_two_way:",
		"agent_two_way:../escape",
		"agent_two_way:INVALID",
		"agent_two_way:does-not-exist",
	} {
		payload, err := json.Marshal(map[string]string{"action": badAction})
		if err != nil {
			t.Fatalf("marshal %s: %v", badAction, err)
		}
		badResp, badBody := env.do(http.MethodPost, "/auth/confirm/start", bytes.NewReader(payload), map[string]string{
			"Content-Type":   "application/json",
			"Origin":         env.origin,
			"X-Mixtape-CSRF": env.csrf,
		})
		if badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST /auth/confirm/start (%s) = %d body=%s, want 400", badAction, badResp.StatusCode, badBody)
		}
	}

	// 6. knownConfirmAction accepts agent_two_way:grok-verify; full passkey ceremony yields a valid grant
	//    and POST /agents/grok-verify/mode succeeds with 303 See Other.
	grant := env.issueConfirmGrant(hubapi.ConfirmAgentTwoWay("grok-verify"))
	okResp, okBody := env.do(http.MethodPost, "/agents/grok-verify/mode", strings.NewReader(url.Values{
		"csrf":    {env.csrf},
		"grant":   {grant},
		"mode":    {"two-way"},
		"confirm": {"1"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if okResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/grok-verify/mode with valid passkey grant = %d body=%s, want 303", okResp.StatusCode, okBody)
	}
	if loc := okResp.Header.Get("Location"); !strings.Contains(loc, "/agents/grok-verify?mode_updated=two-way") {
		t.Fatalf("unexpected redirect location: %q", loc)
	}
}

func makeWebTestPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func seedAgentWorkspaceWithConfig(t *testing.T, env *testHubEnv, cfg coreagents.WorkspaceConfig, files map[string][]byte) {
	t.Helper()
	wsRel := filepath.Join("workspaces", string(cfg.Slug))
	wsDir := filepath.Join(env.state.Sources.Knowledge, wsRel)
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir workspace %s: %v", cfg.Slug, err)
	}
	rawCfg, err := coreagents.FormatWorkspaceConfig(cfg)
	if err != nil {
		t.Fatalf("FormatWorkspaceConfig(%s): %v", cfg.Slug, err)
	}
	if err = os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte(rawCfg), 0o600); err != nil {
		t.Fatalf("write workspace.toml: %v", err)
	}
	relPaths := []string{filepath.ToSlash(filepath.Join(wsRel, "workspace.toml"))}
	for rel, content := range files {
		dst := filepath.Join(wsDir, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o750); mkErr != nil {
			t.Fatalf("mkdir %s: %v", rel, mkErr)
		}
		if wErr := os.WriteFile(dst, content, 0o600); wErr != nil {
			t.Fatalf("write %s: %v", rel, wErr)
		}
		relPaths = append(relPaths, filepath.ToSlash(filepath.Join(wsRel, rel)))
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths(relPaths, "Seed workspace "+string(cfg.Slug), ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()
}

func TestHubAgentAvatarEndpointProviderLogosAndMCPCounts(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	pngBytes := makeWebTestPNG(t, color.RGBA{R: 0x1a, G: 0x6f, B: 0x82, A: 0xff})

	// 1. Custom raster PNG avatar + 6-row MCP table matching renderMCPServersMD.
	sixRowMCP := []byte(strings.Join([]string{
		"# MCP Servers",
		"",
		"_Read-only metadata inventory. Credentials (`headers_json`, `env_json`) are never read or backed up._",
		"",
		"| Name | Transport | Endpoint / Command | Enabled | Status |",
		"|---|---|---|---|---|",
		"| github | http | https://mcp.example.test/github | true | connected |",
		"| linear | http | https://mcp.example.test/linear | true | connected |",
		"| postgres | stdio | mcp-postgres | true | connected |",
		"| slack | http | https://mcp.example.test/slack | false | paused |",
		"| sentry | http | https://mcp.example.test/sentry | true | connected |",
		"| figma | http | https://mcp.example.test/figma | true | connected |",
		"",
	}, "\n"))
	seedAgentWorkspaceWithConfig(t, env, coreagents.WorkspaceConfig{
		Slug:        "openbot-png",
		Provider:    coreagents.ProviderOpenBot,
		DisplayName: "OpenBot Custom PNG",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
		AvatarFile:  coreagents.AvatarFilePNG,
	}, map[string][]byte{
		"avatar.png":      pngBytes,
		"INSTRUCTIONS.md": []byte("# Custom PNG Agent\n"),
		"mcp-servers.md":  sixRowMCP,
	})

	// 2. Generated deterministic colored SVG avatars (#8b5e3c and #a3a3a3).
	seedAgentWorkspaceWithConfig(t, env, coreagents.WorkspaceConfig{
		Slug:          "openbot-espresso",
		Provider:      coreagents.ProviderOpenBot,
		DisplayName:   "OpenBot Espresso",
		Mode:          coreagents.SyncModeBackup,
		Machine:       "workstation",
		AvatarColor:   "#8b5e3c",
		AvatarVariant: "v-11223344",
	}, map[string][]byte{
		"INSTRUCTIONS.md": []byte("# Espresso Agent\n"),
	})
	seedAgentWorkspaceWithConfig(t, env, coreagents.WorkspaceConfig{
		Slug:          "openbot-silver",
		Provider:      coreagents.ProviderOpenBot,
		DisplayName:   "OpenBot Silver",
		Mode:          coreagents.SyncModeBackup,
		Machine:       "workstation",
		AvatarColor:   "#a3a3a3",
		AvatarVariant: "v-55667788",
	}, map[string][]byte{
		"INSTRUCTIONS.md": []byte("# Silver Agent\n"),
	})

	// 3. No-avatar GrokBot & Muse workspaces (must 404 on /avatar and fall back to distinct provider logos).
	seedAgentWorkspaceWithConfig(t, env, coreagents.WorkspaceConfig{
		Slug:        "grok-triage",
		Provider:    coreagents.ProviderGrokBot,
		DisplayName: "Grok Triage",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
	}, map[string][]byte{"INSTRUCTIONS.md": []byte("# Grok\n")})
	seedAgentWorkspaceWithConfig(t, env, coreagents.WorkspaceConfig{
		Slug:        "muse-editor",
		Provider:    coreagents.ProviderMuse,
		DisplayName: "Muse Editor",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
	}, map[string][]byte{"INSTRUCTIONS.md": []byte("# Muse\n")})

	// 4. Invalid raster (SVG disguised as avatar.png) -> must be refused (404).
	seedAgentWorkspaceWithConfig(t, env, coreagents.WorkspaceConfig{
		Slug:        "openbot-svg-spoof",
		Provider:    coreagents.ProviderOpenBot,
		DisplayName: "Spoof SVG",
		Mode:        coreagents.SyncModeBackup,
		AvatarFile:  coreagents.AvatarFilePNG,
	}, map[string][]byte{
		"avatar.png": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
	})

	// 5. Symlinked avatar.png -> must be refused (404).
	seedAgentWorkspaceWithConfig(t, env, coreagents.WorkspaceConfig{
		Slug:        "openbot-symlink",
		Provider:    coreagents.ProviderOpenBot,
		DisplayName: "Symlink Avatar",
		Mode:        coreagents.SyncModeBackup,
		AvatarFile:  coreagents.AvatarFilePNG,
	}, map[string][]byte{"INSTRUCTIONS.md": []byte("# Sym\n")})
	outsidePNG := filepath.Join(t.TempDir(), "outside.png")
	if err := os.WriteFile(outsidePNG, pngBytes, 0o600); err != nil {
		t.Fatalf("write outside.png: %v", err)
	}
	symTarget := filepath.Join(env.state.Sources.Knowledge, "workspaces", "openbot-symlink", "avatar.png")
	if err := os.Symlink(outsidePNG, symTarget); err != nil {
		t.Fatalf("symlink avatar.png: %v", err)
	}

	// Verify GET & HEAD raster PNG avatar.
	rResp, rBody := env.do(http.MethodGet, "/agents/openbot-png/avatar", nil, nil)
	if rResp.StatusCode != http.StatusOK {
		t.Fatalf("GET raster avatar = %d body=%q", rResp.StatusCode, rBody)
	}
	if ct := rResp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("raster Content-Type = %q, want image/png", ct)
	}
	if nosniff := rResp.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("raster X-Content-Type-Options = %q", nosniff)
	}
	if cc := rResp.Header.Get("Cache-Control"); cc != "private, max-age=300" {
		t.Fatalf("raster Cache-Control = %q, want private, max-age=300", cc)
	}
	if !bytes.Equal([]byte(rBody), pngBytes) {
		t.Fatalf("raster PNG bytes mismatch")
	}
	rHeadResp, rHeadBody := env.do(http.MethodHead, "/agents/openbot-png/avatar", nil, nil)
	if rHeadResp.StatusCode != http.StatusOK || len(rHeadBody) != 0 || rHeadResp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("HEAD raster avatar = %d ct=%q len=%d", rHeadResp.StatusCode, rHeadResp.Header.Get("Content-Type"), len(rHeadBody))
	}

	// Verify GET & HEAD generated colored SVG avatars (#8b5e3c and #a3a3a3).
	for slug, wantHex := range map[string]string{
		"openbot-espresso": "#8b5e3c",
		"openbot-silver":   "#a3a3a3",
	} {
		cResp, cBody := env.do(http.MethodGet, "/agents/"+slug+"/avatar", nil, nil)
		if cResp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s avatar = %d body=%q", slug, cResp.StatusCode, cBody)
		}
		if ct := cResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
			t.Fatalf("%s Content-Type = %q, want image/svg+xml", slug, ct)
		}
		if csp := cResp.Header.Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
			t.Fatalf("%s CSP = %q, want default-src 'none'; sandbox", slug, csp)
		}
		if nosniff := cResp.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Fatalf("%s X-Content-Type-Options = %q", slug, nosniff)
		}
		if cc := cResp.Header.Get("Cache-Control"); cc != "private, max-age=300" {
			t.Fatalf("%s Cache-Control = %q, want private, max-age=300", slug, cc)
		}
		if !strings.Contains(cBody, wantHex) || strings.Contains(cBody, "v-11223344") || strings.Contains(cBody, "v-55667788") {
			t.Fatalf("%s unexpected SVG body: %q", slug, cBody)
		}
		hResp, hBody := env.do(http.MethodHead, "/agents/"+slug+"/avatar", nil, nil)
		if hResp.StatusCode != http.StatusOK || len(hBody) != 0 {
			t.Fatalf("HEAD %s avatar = %d len=%d", slug, hResp.StatusCode, len(hBody))
		}
	}

	// Verify 404 for missing avatar, SVG-disguised-as-PNG, symlinked avatar, and bad slugs.
	for _, path := range []string{
		"/agents/grok-triage/avatar",
		"/agents/muse-editor/avatar",
		"/agents/openbot-svg-spoof/avatar",
		"/agents/openbot-symlink/avatar",
		"/agents/nonexistent/avatar",
		"/agents/INVALID_SLUG/avatar",
	} {
		badResp, _ := env.do(http.MethodGet, path, nil, nil)
		if badResp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", path, badResp.StatusCode)
		}
	}

	// Verify /agents renders avatar <img> tags, distinct provider logos, and accurate "6 MCP servers" with zero inline styles.
	listResp, listBody := env.do(http.MethodGet, "/agents?connect=1&signin=1", nil, nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents = %d", listResp.StatusCode)
	}
	for _, want := range []string{
		`class="agent-avatar-img" src="/agents/openbot-png/avatar?v=`,
		`class="agent-avatar-img" src="/agents/openbot-espresso/avatar?v=`,
		`class="agent-avatar-img" src="/agents/openbot-silver/avatar?v=`,
		"6 MCP servers",
		string(webviews.AgentProviderIcon(coreagents.ProviderOpenBot)),
		string(webviews.AgentProviderIcon(coreagents.ProviderGrokBot)),
		string(webviews.AgentProviderIcon(coreagents.ProviderMuse)),
	} {
		if !strings.Contains(listBody, want) {
			t.Fatalf("GET /agents missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(listBody), `style="`) {
		t.Fatalf("GET /agents must not contain inline style attributes")
	}

	// Verify /agents/{slug} header renders avatar <img> and accurate 6 MCP servers.
	detResp, detBody := env.do(http.MethodGet, "/agents/openbot-png", nil, nil)
	if detResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-png = %d", detResp.StatusCode)
	}
	if !strings.Contains(detBody, `class="agent-avatar-img" src="/agents/openbot-png/avatar?v=`) {
		t.Fatalf("GET /agents/openbot-png missing header avatar img")
	}
	if !strings.Contains(detBody, "6 MCP servers") {
		t.Fatalf("GET /agents/openbot-png missing '6 MCP servers'")
	}

	// Verify PasskeyOnly access control blocks unauthenticated GET /agents/{slug}/avatar.
	pkHandler := web.NewServer(env.state, hubapi.Access{Mode: hubapi.AccessModePasskeyOnly}).Handler()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/agents/openbot-png/avatar", nil)
	rec := httptest.NewRecorder()
	pkHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("unauthenticated PasskeyOnly GET /agents/openbot-png/avatar = %d, want 303 redirect to /signin", rec.Code)
	}
	if bytes.Contains(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("unauthenticated PasskeyOnly response leaked PNG bytes")
	}
}

func seedGlobalSkill(t *testing.T, env *testHubEnv, slug, description string) {
	t.Helper()
	skillRel := filepath.ToSlash(filepath.Join("skills", slug, "SKILL.md"))
	skillAbs := filepath.Join(env.state.Sources.Knowledge, filepath.FromSlash(skillRel))
	if err := os.MkdirAll(filepath.Dir(skillAbs), 0o750); err != nil {
		t.Fatalf("mkdir skill %s: %v", slug, err)
	}
	body := "---\nname: " + slug + "\ndescription: " + description + "\n---\n\n# " + slug + "\n\n" + description + "\n"
	if err := os.WriteFile(skillAbs, []byte(body), 0o600); err != nil {
		t.Fatalf("write skill %s: %v", slug, err)
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{skillRel}, "Seed global skill "+slug, ""); cmErr != nil {
		t.Fatalf("CommitPaths skill %s: %v", slug, cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()
}

func TestHubAgentsLocalOpenBotTwoWayUIAndSkillsPicker(t *testing.T) {
	env := newTestHub(t)

	// Seed global Mixtape catalog skills + local OpenBot, GrokBot, and Muse workspaces.
	seedGlobalSkill(t, env, "daily-brief", "Summarize calendar and priority threads each morning.")
	seedGlobalSkill(t, env, "incident-triage", "Triage production alerts with runbook links.")
	seedGlobalSkill(t, env, "release-notes", "Draft concise release changelogs from commits.")

	seedAgentWorkspaceCustom(t, env, coreagents.WorkspaceConfig{
		Slug:        "local-openbot",
		Provider:    coreagents.ProviderOpenBot,
		DisplayName: "OpenBot · Studio",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
		Skills:      []kernel.Slug{"daily-brief"},
	}, map[string]string{
		"INSTRUCTIONS.md": "# OpenBot · Studio\n\nKeep studio operations calm.\n",
		"skills.md":       "# Backed-up Skills\n\n- `openbot-builtin-weather`\n",
	})
	seedAgentWorkspaceCustom(t, env, coreagents.WorkspaceConfig{
		Slug:        "local-grok",
		Provider:    coreagents.ProviderGrokBot,
		DisplayName: "Grok · Local",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
	}, map[string]string{
		"INSTRUCTIONS.md": "# Grok · Local\n",
	})
	seedAgentWorkspaceCustom(t, env, coreagents.WorkspaceConfig{
		Slug:        "local-muse",
		Provider:    coreagents.ProviderMuse,
		DisplayName: "Muse · Local",
		Mode:        coreagents.SyncModeBackup,
		Machine:     "workstation",
	}, map[string]string{
		"INSTRUCTIONS.md": "# Muse · Local\n",
	})

	// Sign in as owner (enrols passkey so CanSignIn is true for signed-out open-access views too).
	env.enrolAndSignIn()

	// 1. Signed-out Tailscale-read GET /agents/local-openbot?tab=skills renders linked skills read-only
	// with "Sign in to manage" and zero write forms; signed-out POST returns 403.
	tsHandler := web.NewServer(env.state, hubapi.TailscaleAccess([]string{"owner@github"}, tailscale.Serve{})).Handler()
	tsCtx := tailscale.ContextWithPeer(t.Context(), tailscale.PeerWithUID(tailscale.DefaultServeUID))
	soReq := httptest.NewRequestWithContext(tsCtx, http.MethodGet, "/agents/local-openbot?tab=skills", nil)
	soReq.Header.Set(tailscale.LoginHeader, "owner@github")
	soRec := httptest.NewRecorder()
	tsHandler.ServeHTTP(soRec, soReq)
	soBody := soRec.Body.String()
	if soRec.Code != http.StatusOK {
		t.Fatalf("signed-out GET /agents/local-openbot?tab=skills = %d", soRec.Code)
	}
	assertStrictCSPHygiene(t, "signed-out GET /agents/local-openbot?tab=skills", soBody)
	for _, want := range []string{
		"Mixtape skills",
		"daily-brief",
		"Summarize calendar and priority threads each morning.",
		"Sign in to manage",
		"openbot-builtin-weather",
	} {
		if !strings.Contains(soBody, want) {
			t.Fatalf("signed-out skills tab missing %q", want)
		}
	}
	if strings.Contains(soBody, `action="/agents/local-openbot/skills"`) {
		t.Fatalf("signed-out skills tab must not render skills picker form")
	}

	unauthPostReq := httptest.NewRequestWithContext(tsCtx, http.MethodPost, "/agents/local-openbot/skills", strings.NewReader(url.Values{
		"skill": {"daily-brief"},
	}.Encode()))
	unauthPostReq.Header.Set(tailscale.LoginHeader, "owner@github")
	unauthPostReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	unauthPostReq.Header.Set("Origin", env.origin)
	unauthPostRec := httptest.NewRecorder()
	tsHandler.ServeHTTP(unauthPostRec, unauthPostReq)
	if unauthPostRec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated POST /agents/local-openbot/skills = %d, want 403", unauthPostRec.Code)
	}

	// 2. GET /agents/local-openbot/skills returns 405 Allow: POST.
	getSkillsResp, _ := env.do(http.MethodGet, "/agents/local-openbot/skills", nil, nil)
	if getSkillsResp.StatusCode != http.StatusMethodNotAllowed || getSkillsResp.Header.Get("Allow") != http.MethodPost {
		t.Fatalf("GET /agents/local-openbot/skills = %d (Allow=%q), want 405 Allow=POST", getSkillsResp.StatusCode, getSkillsResp.Header.Get("Allow"))
	}

	// 3. Bad CSRF POST /agents/local-openbot/skills returns 403 and leaves workspace.toml untouched.
	badCSRFResp, _ := env.do(http.MethodPost, "/agents/local-openbot/skills", strings.NewReader(url.Values{
		"csrf":  {"wrong-csrf"},
		"skill": {"incident-triage"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if badCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /agents/local-openbot/skills bad CSRF = %d, want 403", badCSRFResp.StatusCode)
	}

	// 4. Local OpenBot Sync mode card renders Enable two-way sync opt-in with OpenBot-specific copy;
	// GrokBot & Muse render their provider-specific copy.
	obResp, obBody := env.do(http.MethodGet, "/agents/local-openbot", nil, nil)
	if obResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/local-openbot = %d", obResp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents/local-openbot", obBody)
	for _, want := range []string{
		"Enable two-way sync",
		"Confirm two-way sync",
		"INSTRUCTIONS.md",
		"AGENTS.md",
		"CLAUDE.md",
		".claude/skills/",
		".agents/skills/",
		".mixtape-managed.json",
		"openbot.db",
	} {
		if !strings.Contains(obBody, want) {
			t.Fatalf("GET /agents/local-openbot missing %q", want)
		}
	}

	grokResp, grokBody := env.do(http.MethodGet, "/agents/local-grok", nil, nil)
	if grokResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/local-grok = %d", grokResp.StatusCode)
	}
	for _, want := range []string{"AGENTS.md", "memory/*.md", "rules/*.md", "~/.grok/skills/"} {
		if !strings.Contains(grokBody, want) {
			t.Fatalf("GET /agents/local-grok missing %q", want)
		}
	}

	museResp, museBody := env.do(http.MethodGet, "/agents/local-muse", nil, nil)
	if museResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/local-muse = %d", museResp.StatusCode)
	}
	for _, want := range []string{"AGENTS.md", "memory/*.md", "~/.config/muse/skills/"} {
		if !strings.Contains(museBody, want) {
			t.Fatalf("GET /agents/local-muse missing %q", want)
		}
	}

	// Upgrade local OpenBot to two-way sync and verify Review changes, Switch to backup, and collapsible client.toml disclosure.
	upResp, upBody := env.do(http.MethodPost, "/agents/local-openbot/mode", strings.NewReader(url.Values{
		"csrf":    {env.csrf},
		"mode":    {"two-way"},
		"confirm": {"1"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if upResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/local-openbot/mode = %d body=%s, want 303", upResp.StatusCode, upBody)
	}
	obTwoWayResp, obTwoWayBody := env.do(http.MethodGet, upResp.Header.Get("Location"), nil, nil)
	if obTwoWayResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/local-openbot (two-way) = %d", obTwoWayResp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents/local-openbot (two-way)", obTwoWayBody)
	for _, want := range []string{
		"Two-way sync enabled. Review changes before sending whenever you&#39;re ready.",
		"Two-way sync",
		"Review changes",
		"Review &amp; send changes",
		"Switch to backup",
		"Advanced: client.toml",
		"allow_push = true",
		"~/.openbot",
		"openbot.db",
	} {
		if !strings.Contains(obTwoWayBody, want) {
			t.Fatalf("GET /agents/local-openbot (two-way) missing %q", want)
		}
	}

	// 5. Signed-in GET /agents/local-openbot?tab=skills renders the Mixtape skills picker above skills.md.
	skResp, skBody := env.do(http.MethodGet, "/agents/local-openbot?tab=skills", nil, nil)
	if skResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/local-openbot?tab=skills = %d", skResp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents/local-openbot?tab=skills", skBody)
	for _, want := range []string{
		`id="agent-skills-picker"`,
		`action="/agents/local-openbot/skills"`,
		`name="skill" value="daily-brief" checked`,
		`name="skill" value="incident-triage"`,
		`name="skill" value="release-notes"`,
		"Save skills",
		".claude/skills/",
		".agents/skills/",
		"allow_push = true",
		"OpenBot-managed and hand-created skills are never overwritten",
		"openbot-builtin-weather",
	} {
		if !strings.Contains(skBody, want) {
			t.Fatalf("GET /agents/local-openbot?tab=skills missing %q", want)
		}
	}
	if strings.Index(skBody, `id="agent-skills-picker"`) > strings.Index(skBody, "openbot-builtin-weather") {
		t.Fatalf("Mixtape skills picker should render above backed-up skills.md")
	}

	// 6. Save updated skills via POST /agents/local-openbot/skills -> 303 redirect to ?tab=skills&skills_saved=1 + flash + checked state.
	saveForm := url.Values{
		"csrf":  {env.csrf},
		"skill": {"incident-triage", "release-notes"},
	}
	saveResp, saveBody := env.do(http.MethodPost, "/agents/local-openbot/skills", strings.NewReader(saveForm.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if saveResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/local-openbot/skills = %d body=%s, want 303", saveResp.StatusCode, saveBody)
	}
	loc := saveResp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/agents/local-openbot?tab=skills&skills_saved=1") {
		t.Fatalf("POST /agents/local-openbot/skills Location = %q", loc)
	}
	afterResp, afterBody := env.do(http.MethodGet, loc, nil, nil)
	if afterResp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", loc, afterResp.StatusCode)
	}
	for _, want := range []string{
		"Updated synced skills for OpenBot · Studio.",
		`name="skill" value="incident-triage" checked`,
		`name="skill" value="release-notes" checked`,
	} {
		if !strings.Contains(afterBody, want) {
			t.Fatalf("GET %s missing %q", loc, want)
		}
	}
	if strings.Contains(afterBody, `name="skill" value="daily-brief" checked`) {
		t.Fatalf("daily-brief should be unchecked after saving new selection")
	}

	wsToml, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "workspaces", "local-openbot", "workspace.toml")) // #nosec G304 -- test dir
	if err != nil {
		t.Fatalf("read workspace.toml: %v", err)
	}
	if !strings.Contains(string(wsToml), `"incident-triage"`) || !strings.Contains(string(wsToml), `"release-notes"`) || strings.Contains(string(wsToml), `"daily-brief"`) {
		t.Fatalf("unexpected skills in workspace.toml:\n%s", string(wsToml))
	}

	// 7. Submitting zero checkboxes clears all assigned Mixtape skills cleanly.
	clearResp, clearBody := env.do(http.MethodPost, "/agents/local-openbot/skills", strings.NewReader(url.Values{
		"csrf": {env.csrf},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if clearResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("clear skills POST = %d body=%s, want 303", clearResp.StatusCode, clearBody)
	}
	wsTomlAfter, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "workspaces", "local-openbot", "workspace.toml")) // #nosec G304 -- test dir
	if err != nil {
		t.Fatalf("read workspace.toml after clear: %v", err)
	}
	if strings.Contains(string(wsTomlAfter), "skills =") {
		t.Fatalf("expected skills to be cleared from workspace.toml, got:\n%s", string(wsTomlAfter))
	}
}

func TestHubAgentsDotConnectCardDetailAndMicroCache(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// 1. GET /agents?connect=1&provider=dot renders Connect Dot via MCP panel with Remote MCP URL,
	//    Copy URL, collapsible mxtp mcp-stdio disclosure, and Copy backup prompt.
	connResp, connBody := env.do(http.MethodGet, "/agents?connect=1&provider=dot", nil, nil)
	if connResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents?connect=1&provider=dot = %d", connResp.StatusCode)
	}
	for _, want := range []string{
		"Dot (OpenAI)",
		"Connect Dot via MCP",
		env.origin + "/mcp",
		"Copy URL",
		"mxtp mcp-stdio",
		"Copy backup prompt",
		"backup_agent_workspace",
		"Register Dot workspace",
		string(webviews.AgentProviderIcon(coreagents.ProviderDot)),
	} {
		if !strings.Contains(connBody, want) {
			t.Fatalf("GET /agents?connect=1&provider=dot missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(connBody), `style="`) {
		t.Fatalf("GET /agents?connect=1&provider=dot contains forbidden inline style")
	}

	// 2. POST /agents/connect with provider=dot registers a Dot workspace cleanly (ignoring pull fields).
	form := url.Values{
		"csrf":         {env.csrf},
		"provider":     {"dot"},
		"display_name": {"Dot · Personal"},
		"slug":         {"dot-personal"},
		"endpoint":     {"https://should-be-ignored.example.test"},
		"machine":      {"should-be-ignored"},
	}
	postResp, postBody := env.do(http.MethodPost, "/agents/connect", strings.NewReader(form.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if postResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /agents/connect (dot) = %d body=%s, want 303", postResp.StatusCode, postBody)
	}
	if loc := postResp.Header.Get("Location"); !strings.HasPrefix(loc, "/agents/dot-personal") {
		t.Fatalf("POST /agents/connect (dot) Location = %q", loc)
	}

	// Warm /agents HTML micro-cache before MCP push.
	beforeResp, beforeBody := env.do(http.MethodGet, "/agents", nil, nil)
	if beforeResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents before MCP backup = %d", beforeResp.StatusCode)
	}
	if !strings.Contains(beforeBody, "Dot · Personal") || !strings.Contains(beforeBody, "MCP push") {
		t.Fatalf("GET /agents missing registered Dot card / MCP push provenance")
	}

	// 3. Push files via Core MCP backup_agent_workspace and verify /agents cache refreshes immediately.
	outcome := env.state.DispatchCoreMCPTool(t.Context(), "oauth:dot", "backup_agent_workspace", map[string]any{
		"slug": "dot-personal",
		"files": []any{
			map[string]any{"path": "INSTRUCTIONS.md", "content": "# Dot Personal\n\nKeep inbox calm and actionable.\n"},
			map[string]any{"path": "memory/preferences.md", "content": "# Preferences\n\nPrefers terse weekly reviews.\n"},
			map[string]any{"path": "routines/weekly.md", "content": "# Weekly review\n\n- **Schedule:** cron `0 9 * * 1`\n"},
			map[string]any{"path": "skills.md", "content": "# Skills\n\n- `mixtape`\n"},
			map[string]any{"path": "mcp-servers.md", "content": "# MCP Servers\n\n- `mixtape` (Remote MCP)\n"},
		},
	})
	if !outcome.OK {
		t.Fatalf("backup_agent_workspace failed: %+v", outcome)
	}

	afterResp, afterBody := env.do(http.MethodGet, "/agents", nil, nil)
	if afterResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents after MCP backup = %d", afterResp.StatusCode)
	}
	for _, want := range []string{
		"Dot · Personal",
		"agent-prov-dot",
		"MCP push",
		"5 files",
		"Synced",
		"Migrate / Copy",
	} {
		if !strings.Contains(afterBody, want) {
			t.Fatalf("GET /agents after MCP backup missing %q", want)
		}
	}

	// 4. GET /agents/dot-personal renders MCP backup card, Dot + MCP push provenance, Export .zip,
	//    file browser, and hides irrelevant two-way sync / pull-only controls.
	detResp, detBody := env.do(http.MethodGet, "/agents/dot-personal", nil, nil)
	if detResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/dot-personal = %d", detResp.StatusCode)
	}
	for _, want := range []string{
		"Dot · Personal",
		"MCP push",
		"MCP backup",
		"Copy MCP URL",
		"Copy backup prompt",
		"Export .zip",
		"Migrate / Copy",
		"INSTRUCTIONS.md",
		"Keep inbox calm and actionable.",
		"mxtp mcp-stdio",
	} {
		if !strings.Contains(detBody, want) {
			t.Fatalf("GET /agents/dot-personal missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"Enable two-way sync",
		"should-be-ignored.example.test",
		"mxtp agents sync",
	} {
		if strings.Contains(detBody, forbidden) {
			t.Fatalf("GET /agents/dot-personal must hide irrelevant pull/two-way control %q", forbidden)
		}
	}

	// 5. Skills tab renders MCP-live note instead of local disk skills picker.
	skillsResp, skillsBody := env.do(http.MethodGet, "/agents/dot-personal?tab=skills", nil, nil)
	if skillsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/dot-personal?tab=skills = %d", skillsResp.StatusCode)
	}
	if !strings.Contains(skillsBody, "MCP live") || strings.Contains(skillsBody, "allow_push = true") {
		t.Fatalf("unexpected Dot skills tab rendering")
	}

	// 6. Portable .zip download works for the Dot workspace.
	zipResp, zipBody := env.do(http.MethodGet, "/agents/dot-personal/bundle.zip", nil, nil)
	if zipResp.StatusCode != http.StatusOK || !strings.Contains(zipResp.Header.Get("Content-Type"), "application/zip") || len(zipBody) < 64 {
		t.Fatalf("GET /agents/dot-personal/bundle.zip = %d ct=%q len=%d", zipResp.StatusCode, zipResp.Header.Get("Content-Type"), len(zipBody))
	}
}

func TestHubAgentDisconnectParityDeletesStateAndRefusesSymlink(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()
	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok {
		t.Fatalf("expected live session key")
	}
	env.state.Writer.Auth.MarkVerified(sessKey)

	// 1. Web POST /agents/{slug}/remove deletes AgentStates.
	seedAgentWorkspace(t, env, "web-rem-bot", "Web Rem Bot", map[string]string{"INSTRUCTIONS.md": "# Web\n"})
	if err := env.state.AgentStates.Save(coreagents.SyncState{
		Slug:       kernel.Slug("web-rem-bot"),
		Provider:   coreagents.ProviderOpenBot,
		LastSyncAt: 100,
	}); err != nil {
		t.Fatalf("AgentStates.Save web: %v", err)
	}
	if resp, body := env.postForm("/agents/web-rem-bot/remove", url.Values{}); resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Web remove agent failed: %d %s", resp.StatusCode, body)
	}
	if _, found, lErr := env.state.AgentStates.Load(kernel.Slug("web-rem-bot")); lErr != nil || found {
		t.Fatalf("expected AgentStates deleted by Web remove, found=%v err=%v", found, lErr)
	}

	// 2. UI POST /api/ui/action agent_disconnect deletes AgentStates identically.
	seedAgentWorkspace(t, env, "ui-rem-bot", "UI Rem Bot", map[string]string{"INSTRUCTIONS.md": "# UI\n"})
	if err := env.state.AgentStates.Save(coreagents.SyncState{
		Slug:       kernel.Slug("ui-rem-bot"),
		Provider:   coreagents.ProviderOpenBot,
		LastSyncAt: 200,
	}); err != nil {
		t.Fatalf("AgentStates.Save ui: %v", err)
	}
	if code, _, raw := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"agent_disconnect","target":"ui-rem-bot"}`, true, true); code != http.StatusOK {
		t.Fatalf("UI agent_disconnect failed: %d %s", code, raw)
	}
	if _, found, lErr := env.state.AgentStates.Load(kernel.Slug("ui-rem-bot")); lErr != nil || found {
		t.Fatalf("expected AgentStates deleted by UI agent_disconnect, found=%v err=%v", found, lErr)
	}
}
