package web_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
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

	// 4. SSRF & validation rejections return 400 and never create workspace.toml.
	invalidCases := []struct {
		name string
		vals url.Values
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
			name: "raw secret in secret_key rejected",
			vals: url.Values{
				"slug":       {"raw-secret-bot"},
				"provider":   {"openbot"},
				"secret_key": {"sk-ant-" + "api03-" + strings.Repeat("A", 44)}, // pre-commit:allow-secret (synthetic secret rejection test)
			},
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
		"INSTRUCTIONS.md": "# Ops Agent\n\nFollow runbooks.\n<script>alert('xss')</script>\n",
		"SOUL.md":         "# Soul\n\nCalm and precise.\n",
		"IDENTITY.md":     "# Identity\n\nStudio ops assistant.\n",
		"USER.md":         "# User\n\nPrefers terse summaries.\n",
		"AGENTS.md":       "# Agent Rules\n\nNever leak secrets.\n",
		"TOOLS.md":        "# Tools\n\nRead-only diagnostics.\n",
		"MEMORY.md":       "# Top Memory\n\nRemember deploy freeze.\n",
		"memory/ops.md":   "# Escalation\n\nPage on-call on Sev-1.\n",
		"skills.md":       "# Skills\n\nBuilt-in ops triage.\n",
		"mcp.md":          "# MCP\n\nRedacted server list.\n",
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

	// 6. Disconnect refuses bad CSRF and then succeeds with valid CSRF, cleaning both git and state file.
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
		"INSTRUCTIONS.md":  "# Ops Instructions\n\nAlways check runbooks.\n",
		"SOUL.md":          "# Ops Soul\n\nSteady under pressure.\n",
		"MEMORY.md":        "# Ops Memory Root\n\nFreeze on Fridays.\n",
		"memory/oncall.md": "# On-call\n\nEscalate in 5 minutes.\n",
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
