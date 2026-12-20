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
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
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

func TestHubMachinesFaultDetailsRendering(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	su, err := env.state.Writer.Clients.Pair("selfupdate", "dev", "")
	if err != nil {
		t.Fatalf("Pair selfupdate: %v", err)
	}
	if _, recErr := env.state.Writer.Clients.Record(su.ID, &catalog.Report{
		ProblemItems: []catalog.ReportedProblem{
			{
				Kind: catalog.ProblemBuildRolledBack{},
				Text: "the mxtp build 12345678 your passkey signed didn't work here; went back to build abcdef01",
			},
			{
				Kind: catalog.ProblemHookSkipped{Name: "legacy"},
				Text: "hook legacy skipped here: ~/.claude/hooks/legacy.sh is not on this machine",
			},
		},
	}, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record selfupdate report: %v", recErr)
	}

	pruned, err := env.state.Writer.Clients.Pair("pruned", "dev", "")
	if err != nil {
		t.Fatalf("Pair pruned: %v", err)
	}
	if _, recErr := env.state.Writer.Clients.Record(pruned.ID, &catalog.Report{
		Problems: []string{
			"refused update 2: couldn't fetch the knowledge repo from the hub (http 502) or from its remote",
		},
	}, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record pruned report: %v", recErr)
	}

	resp, html := env.do(http.MethodGet, "/machines", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /machines: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`<details class="fault"`,
		"New mxtp build failed here",
		"The mxtp build 12345678 your passkey signed didn&#39;t work here; went back to build abcdef01.",
		"Refused update 2",
		"Refused update 2: couldn&#39;t fetch the knowledge repo from the hub (http 502) or from its remote.",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("GET /machines missing %q", want)
		}
	}
	if strings.Contains(html, "hook legacy skipped here") {
		t.Fatalf("GET /machines must not render non-fault ProblemHookSkipped as a machine fault")
	}
}

func TestHubCookiesSigninHintGatedOnSinkOpen(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	st := env.state.Writer.Settings()
	st.Cookies = true
	if err := env.state.Writer.SaveSettings(st); err != nil {
		t.Fatalf("SaveSettings cookies=true: %v", err)
	}
	if err := env.state.Cookies.On(); err != nil {
		t.Fatalf("Cookies.On: %v", err)
	}

	src, err := env.state.Writer.Clients.Pair("cookie-source", "dev", "")
	if err != nil {
		t.Fatalf("Pair cookie-source: %v", err)
	}
	snk, err := env.state.Writer.Clients.Pair("cookie-sink", "dev", "")
	if err != nil {
		t.Fatalf("Pair cookie-sink: %v", err)
	}
	if err := env.state.Cookies.SetRole(src.ID, cookies.RoleSource, nil); err != nil {
		t.Fatalf("SetRole source: %v", err)
	}
	if err := env.state.Cookies.SetRole(snk.ID, cookies.RoleSink, nil); err != nil {
		t.Fatalf("SetRole sink: %v", err)
	}

	// Before source consent and before sink browser opens: both rows show .signin-hint.
	resp, beforeHTML := env.do(http.MethodGet, "/cookies", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /cookies (before): status=%d", resp.StatusCode)
	}
	for _, want := range []string{`class="signin-hint"`, "mxtp cookies enable --source", "mxtp cookies launch"} {
		if !strings.Contains(beforeHTML, want) {
			t.Fatalf("GET /cookies (before) missing %q", want)
		}
	}

	// Source agrees locally and sink reports its browser is open (Sink.Open = true).
	if _, sErr := env.state.Cookies.Sync(src.ID, true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
	}); sErr != nil {
		t.Fatalf("Sync source: %v", sErr)
	}
	if _, sErr := env.state.Cookies.Sync(snk.ID, true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Sink:     &cookies.SinkStatus{Browser: cookies.BrowserChromium, Open: true},
	}); sErr != nil {
		t.Fatalf("Sync sink: %v", sErr)
	}

	// After source consent and Sink.Open == true: zero .signin-hint blocks rendered.
	resp, afterHTML := env.do(http.MethodGet, "/cookies", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /cookies (after): status=%d", resp.StatusCode)
	}
	if strings.Contains(afterHTML, `class="signin-hint"`) {
		t.Fatalf("GET /cookies (after) must not render .signin-hint when source consented and Sink.Open is true")
	}
	for _, want := range []string{"Shares sign-ins ✓", "Receiving sign-ins"} {
		if !strings.Contains(afterHTML, want) {
			t.Fatalf("GET /cookies (after) missing %q", want)
		}
	}
}

func TestHubHomeHookScriptRepairRowAndApply(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Seed ~/.claude/hooks/legacy.sh on the hub machine.
	hookScriptPath := filepath.Join(env.root, ".claude", "hooks", "legacy.sh")
	if err := os.MkdirAll(filepath.Dir(hookScriptPath), 0o750); err != nil {
		t.Fatalf("mkdir legacy hook dir: %v", err)
	}
	if err := os.WriteFile(hookScriptPath, []byte("#!/bin/sh\necho \"legacy ran\"\n"), 0o755); err != nil { // #nosec G306 -- executable hook script fixture
		t.Fatalf("write legacy.sh: %v", err)
	}

	// Commit legacy wrapper hook in Knowledge repo.
	legacyDir := filepath.Join(env.state.Sources.Knowledge, "hooks", "legacy")
	if err := os.MkdirAll(legacyDir, 0o750); err != nil {
		t.Fatalf("mkdir hooks/legacy: %v", err)
	}
	legacyToml := "description = \"Brought in from Claude Code's ~/.claude/settings.json\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 10\nharnesses = [\"claude-code\"]\nreplaces = \"bash ~/.claude/hooks/legacy.sh\"\n"
	legacyRun := "#!/bin/sh\n# Brought into Mixtape from ~/.claude/settings.json (PreToolUse).\nbash ~/.claude/hooks/legacy.sh\n"
	if err := os.WriteFile(filepath.Join(legacyDir, "hook.toml"), []byte(legacyToml), 0o600); err != nil {
		t.Fatalf("write hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "run.sh"), []byte(legacyRun), 0o755); err != nil { // #nosec G306 -- executable hook wrapper
		t.Fatalf("write run.sh: %v", err)
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{"hooks/legacy/hook.toml", "hooks/legacy/run.sh"}, "Old wrapper", ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()

	// Home / renders data-repair="legacy" row with Import action.
	resp, homeHTML := env.do(http.MethodGet, "/", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /: status=%d", resp.StatusCode)
	}
	if !strings.Contains(strings.ReplaceAll(homeHTML, "<wbr>", ""), "~/.claude/hooks/legacy.sh") {
		t.Fatalf("GET / missing ~/.claude/hooks/legacy.sh")
	}
	for _, want := range []string{
		`data-repair="legacy"`,
		`action="/hooks/global/legacy/script"`,
		"legacy calls a script outside Mixtape",
		`aria-label="Import the script legacy calls"`,
	} {
		if !strings.Contains(homeHTML, want) {
			t.Fatalf("GET / missing %q", want)
		}
	}

	// POST /hooks/global/legacy/script copies legacy.sh (0755) and rewrites run.sh.
	resp, body := env.postForm("/hooks/global/legacy/script", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /hooks/global/legacy/script: status=%d body=%s", resp.StatusCode, body)
	}
	copiedPath := filepath.Join(legacyDir, "legacy.sh")
	st, err := os.Stat(copiedPath)
	if err != nil {
		t.Fatalf("stat hooks/legacy/legacy.sh: %v", err)
	}
	if st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected hooks/legacy/legacy.sh to be executable, got %o", st.Mode().Perm())
	}
	rewrittenRun, err := os.ReadFile(filepath.Join(legacyDir, "run.sh")) // #nosec G304 -- test dir
	if err != nil {
		t.Fatalf("read rewritten run.sh: %v", err)
	}
	if !strings.Contains(string(rewrittenRun), `bash "$(dirname "$0")/legacy.sh"`) {
		t.Fatalf("unexpected rewritten run.sh:\n%s", string(rewrittenRun))
	}

	// Home /?done=script shows confirmation flash and no remaining data-repair rows.
	resp, afterHTML := env.do(http.MethodGet, "/?done=script", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /?done=script: status=%d", resp.StatusCode)
	}
	if !strings.Contains(afterHTML, "Its script is in Mixtape now") {
		t.Fatalf("GET /?done=script missing repair flash message")
	}
	if strings.Contains(afterHTML, `data-repair="legacy"`) {
		t.Fatalf("GET /?done=script still rendered data-repair=\"legacy\" after repair")
	}
}

func TestHubInstructionsRemoteOutsideRowsAndNoSecretLeak(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	paired, err := env.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("Pair laptop: %v", err)
	}
	var cl hubapi.Client
	for _, c := range env.state.Writer.Clients.List() {
		if c.ID == paired.ID {
			cl = c
			break
		}
	}
	fakeSecret := "ghp_" + strings.Repeat("Z9y8X7w6V", 4)
	if _, recErr := env.state.Writer.Clients.Record(paired.ID, &catalog.Report{
		Harnesses: []catalog.HarnessReport{
			{
				Kind:         kernel.HarnessCodex,
				Present:      true,
				Instructions: "separate",
				InstructionsOutside: []catalog.OutsideInstructionSummary{{
					Key:   "instruction:~/.codex/AGENTS.md",
					Shown: "~/.codex/AGENTS.md",
					Lines: 2,
					Bytes: 54,
				}},
			},
			{
				Kind:         kernel.HarnessCopilot,
				Present:      true,
				Instructions: "separate",
				InstructionsOutside: []catalog.OutsideInstructionSummary{{
					Key:       "instruction:~/.copilot/copilot-instructions.md",
					Shown:     "~/.copilot/copilot-instructions.md",
					Lines:     2,
					Bytes:     48,
					HasSecret: true,
				}},
			},
		},
	}, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record laptop report: %v", recErr)
	}
	if _, _, sErr := env.state.Writer.Proposals.Submit(cl, catalog.NewProposal{
		Key:   "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		Kind:  catalog.ProposalInstruction,
		Name:  "codex",
		Found: "~/.codex/AGENTS.md",
		Files: []catalog.ProposalFile{{
			Path:    "AGENTS.md",
			Content: base64.StdEncoding.EncodeToString([]byte("# Laptop Codex\nRun tests before push.\n")),
		}},
	}, 1_700_000_200); sErr != nil {
		t.Fatalf("Submit instruction proposal: %v", sErr)
	}

	// Signed-out view via Tailscale read-only session.
	const testProxyUID uint32 = 1000
	const testLogin = "owner@example"
	openSrv := web.NewServer(
		env.state,
		hubapi.TailscaleAccess([]string{testLogin}, tailscale.NewServe(testProxyUID)),
		web.WithVersion("0.1.4"),
	)
	req := httptest.NewRequestWithContext(tailscale.ContextWithPeer(t.Context(), tailscale.PeerWithUID(testProxyUID)), http.MethodGet, "http://localhost/instructions", nil)
	req.Header.Set(tailscale.LoginHeader, testLogin)
	rec := httptest.NewRecorder()
	openSrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /instructions signed out: status=%d", rec.Code)
	}
	signedOutHTML := rec.Body.String()
	for _, want := range []string{
		`id="instruction-proposals"`,
		"Agents' own files",
		`<details class="row" data-state="new" data-remote="laptop">`,
		`<details class="row" data-state="blocked" data-remote="laptop">`,
		"Codex",
		"~/.codex/AGENTS.md",
		"Sign in to import",
	} {
		if !strings.Contains(signedOutHTML, want) {
			t.Fatalf("GET /instructions signed out missing %q", want)
		}
	}
	if strings.Contains(signedOutHTML, fakeSecret) {
		t.Fatalf("GET /instructions leaked secret value")
	}

	// Signed-in view shows Merge into Global and Leave it outside actions.
	resp, signedInHTML := env.do(http.MethodGet, "/instructions", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /instructions signed in: status=%d", resp.StatusCode)
	}
	for _, want := range []string{"Merge into Global", "Leave it outside"} {
		if !strings.Contains(signedInHTML, want) {
			t.Fatalf("GET /instructions signed in missing %q", want)
		}
	}
}
