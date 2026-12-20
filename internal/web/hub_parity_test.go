package web_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/tailscale"
	"github.com/n0mahd/mixtape/internal/web"
)

func TestHubSignedOutOutsideImportAndProposalsParity(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	paired, err := env.state.Writer.Clients.Pair("workstation", "dev", "")
	if err != nil {
		t.Fatalf("Pair workstation: %v", err)
	}
	omarchy := "omarchy"
	toolTarget := "~/.local/share/omarchy/skills/omarchy-remote"
	rep := &catalog.Report{
		Harnesses: []catalog.HarnessReport{
			{
				Kind:    kernel.HarnessClaudeCode,
				Present: true,
				HooksOutside: []catalog.OutsideHookSummary{
					{
						Key:     "hook:claude-code:~/.claude/settings.json#agent-signal-guard",
						Name:    "agent-signal-guard",
						Event:   "PreToolUse",
						Command: "~/.local/bin/agent-signal-guard",
						Config:  "~/.claude/settings.json",
					},
					{
						Key:       "hook:claude-code:~/.claude/settings.json#omarchy-hook",
						Name:      "omarchy-hook",
						Event:     "Stop",
						Command:   "~/.local/share/omarchy/bin/omarchy-hook",
						Config:    "~/.claude/settings.json",
						ToolOwner: &omarchy,
					},
				},
				SubagentsOutside: []catalog.OutsideSubagentSummary{
					{
						Key:         "subagent:claude-code:~/.claude/agents/remote-codex.md",
						Name:        "remote-codex",
						Shown:       "~/.claude/agents/remote-codex.md",
						Description: "Reviews remote changes",
					},
					{
						Key:       "subagent:claude-code:~/.claude/agents/leaky.md",
						Name:      "leaky",
						Shown:     "~/.claude/agents/leaky.md",
						HasSecret: true,
					},
				},
			},
		},
		Outside: []catalog.OutsideSkill{
			{
				Key:         "skill:~/.claude/skills/remote-clean",
				Name:        "remote-clean",
				Path:        "~/.claude/skills/remote-clean",
				Kind:        catalog.OutsideFolder,
				Description: "Clean remote skill",
				Agents:      []kernel.HarnessKind{kernel.HarnessClaudeCode},
			},
			{
				Key:         "skill:~/.claude/skills/omarchy-remote",
				Name:        "omarchy-remote",
				Path:        "~/.claude/skills/omarchy-remote",
				Kind:        catalog.OutsideLink,
				Target:      &toolTarget,
				ToolOwner:   &omarchy,
				Description: "Omarchy remote helper",
				Agents:      []kernel.HarnessKind{kernel.HarnessClaudeCode},
			},
			{
				Key:       "skill:~/.claude/skills/leaky-skill",
				Name:      "leaky-skill",
				Path:      "~/.claude/skills/leaky-skill",
				Kind:      catalog.OutsideFolder,
				Agents:    []kernel.HarnessKind{kernel.HarnessClaudeCode},
				HasSecret: true,
			},
		},
	}
	if _, recErr := env.state.Writer.Clients.Record(paired.ID, rep, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record report: %v", recErr)
	}
	var cl hubapi.Client
	for _, c := range env.state.Writer.Clients.List() {
		if c.ID == paired.ID {
			cl = c
			break
		}
	}
	if cl.ID == "" {
		t.Fatalf("paired client not found")
	}

	// Stage clean remote skill and subagent proposals.
	skillMD := "---\nname: remote-clean\ndescription: Clean remote skill\n---\n\n# Remote clean\n"
	if _, _, err := env.state.Writer.Proposals.Submit(cl, catalog.NewProposal{
		Key:   "0123456789abcdef0123456789abcdef",
		Kind:  catalog.ProposalSkill,
		Name:  "remote-clean",
		Found: "~/.claude/skills/remote-clean",
		Files: []catalog.ProposalFile{{
			Path:    "SKILL.md",
			Content: base64.StdEncoding.EncodeToString([]byte(skillMD)),
		}},
	}, 1_700_000_000); err != nil {
		t.Fatalf("Submit skill proposal: %v", err)
	}
	subMD := "---\nname: remote-codex\ndescription: Reviews remote changes\n---\n\nReview carefully.\n"
	if _, _, err := env.state.Writer.Proposals.Submit(cl, catalog.NewProposal{
		Key:   "abcdef0123456789abcdef0123456789",
		Kind:  catalog.ProposalSubagent,
		Name:  "remote-codex",
		Found: "~/.claude/agents/remote-codex.md",
		Files: []catalog.ProposalFile{{
			Path:    "remote-codex.md",
			Content: base64.StdEncoding.EncodeToString([]byte(subMD)),
		}},
	}, 1_700_000_001); err != nil {
		t.Fatalf("Submit subagent proposal: %v", err)
	}

	// Enable subagents so /subagents renders its list when signed out.
	if r, b := env.postForm("/settings/subagents", url.Values{"mode": {"on"}}); r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("enable subagents: status=%d body=%s", r.StatusCode, b)
	}

	// Serve with TailscaleAccess (signed-out Tailscale owner browsing read-only).
	const testProxyUID uint32 = 1000
	const testLogin = "owner@example"
	openSrv := web.NewServer(
		env.state,
		hubapi.TailscaleAccess([]string{testLogin}, tailscale.NewServe(testProxyUID)),
		web.WithVersion("0.1.4"),
	)
	handler := openSrv.Handler()

	getOpen := func(path string) (int, string) {
		t.Helper()
		req := httptest.NewRequestWithContext(tailscale.ContextWithPeer(t.Context(), tailscale.PeerWithUID(testProxyUID)), http.MethodGet, "http://localhost"+path, nil)
		req.Header.Set(tailscale.LoginHeader, testLogin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	// 1. /hooks signed out: agent-signal-guard, Omarchy calm pill, Sign in to import.
	status, hooksHTML := getOpen("/hooks")
	if status != http.StatusOK {
		t.Fatalf("GET /hooks signed out: status=%d", status)
	}
	for _, want := range []string{"Outside Mixtape", "agent-signal-guard", "workstation", "Added by omarchy", "Sign in to import"} {
		if !strings.Contains(hooksHTML, want) {
			t.Fatalf("GET /hooks signed out missing %q", want)
		}
	}

	// 2. /skills signed out: #skill-proposals, remote-clean Ready to import, Omarchy calm badge, leaky-skill blocked.
	status, skillsHTML := getOpen("/skills")
	if status != http.StatusOK {
		t.Fatalf("GET /skills signed out: status=%d", status)
	}
	for _, want := range []string{`id="skill-proposals"`, "remote-clean", "Ready to import", "Installed by Omarchy", `data-state="tool"`, `data-state="blocked"`, "Sign in to import"} {
		if !strings.Contains(skillsHTML, want) {
			t.Fatalf("GET /skills signed out missing %q", want)
		}
	}

	// 3. /subagents signed out: #subagent-proposals, remote-codex, Sign in to import.
	status, subHTML := getOpen("/subagents")
	if status != http.StatusOK {
		t.Fatalf("GET /subagents signed out: status=%d", status)
	}
	for _, want := range []string{`id="subagent-proposals"`, "remote-codex", `data-remote="workstation"`, "Sign in to import"} {
		if !strings.Contains(subHTML, want) {
			t.Fatalf("GET /subagents signed out missing %q", want)
		}
	}
}

func TestHubRemoteMCPStdioImportAndSettingsArtifactsOff(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	paired, err := env.state.Writer.Clients.Pair("workstation", "dev", "")
	if err != nil {
		t.Fatalf("Pair workstation: %v", err)
	}
	rep := &catalog.Report{
		Harnesses: []catalog.HarnessReport{
			{
				Kind:    kernel.HarnessClaudeCode,
				Present: true,
				MCPOutside: []catalog.OutsideMCPReport{
					{
						Key:       "mcp:claude-code:~/.claude.json#remote-local",
						Name:      "remote-local",
						Transport: catalog.TransportStdio,
						Command:   "~/bin/local-mcp",
						Args:      []string{"--stdio"},
						Config:    "~/.claude.json",
					},
				},
			},
		},
	}
	if _, recErr := env.state.Writer.Clients.Record(paired.ID, rep, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record report: %v", recErr)
	}

	// 1-click remote stdio MCP import writes command = "~/bin/local-mcp" and machines = ["workstation"].
	resp, body := env.postForm("/mcp/bring-in/remote", url.Values{
		"machine": {"workstation"},
		"agent":   {"claude-code"},
		"key":     {"mcp:claude-code:~/.claude.json#remote-local"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp/bring-in/remote: status=%d body=%s", resp.StatusCode, body)
	}
	mcpBytes, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, catalog.MCPFile)) // #nosec G304 -- test dir
	if err != nil {
		t.Fatalf("read mcp.toml: %v", err)
	}
	mcpText := string(mcpBytes)
	for _, want := range []string{`[servers.remote-local]`, `command = "~/bin/local-mcp"`, `args = ["--stdio"]`, `machines = ["workstation"]`} {
		if !strings.Contains(mcpText, want) {
			t.Fatalf("mcp.toml missing %q:\n%s", want, mcpText)
		}
	}

	// Settings with Artifacts on shows Public serving & Storage; turning Artifacts off hides both.
	resp, settingsOnHTML := env.do(http.MethodGet, "/settings", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings (artifacts on): status=%d", resp.StatusCode)
	}
	if !strings.Contains(settingsOnHTML, `action="/settings/artifacts/public"`) {
		t.Fatalf("GET /settings with Artifacts on should show Public serving form")
	}
	if r, b := env.postForm("/settings/artifacts", url.Values{"mode": {"off"}}); r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("disable artifacts: status=%d body=%s", r.StatusCode, b)
	}
	resp, settingsOffHTML := env.do(http.MethodGet, "/settings", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings (artifacts off): status=%d", resp.StatusCode)
	}
	if strings.Contains(settingsOffHTML, `action="/settings/artifacts/public"`) {
		t.Fatalf("GET /settings with Artifacts off must hide Public serving form")
	}
	if strings.Contains(settingsOffHTML, `<span class="row-name">Storage</span>`) {
		t.Fatalf("GET /settings with Artifacts off must hide Storage block")
	}
}
