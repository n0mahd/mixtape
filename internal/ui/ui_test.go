package ui_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/ui"
)

func sampleCatalog() *catalog.StoreCatalog {
	desc := "A helpful skill"
	mcpDesc := "Local FS server"
	scriptPreview := "#!/bin/sh\necho ok\n"
	return &catalog.StoreCatalog{
		Skills: []catalog.Skill{{
			Name:        kernel.Slug("code-review"),
			Home:        catalog.PrivateHome(),
			Description: desc,
			Body:        kernel.NewUntrusted(kernel.Markdown("# Code Review\n\nCheck everything.")),
			Files:       []string{"SKILL.md"},
		}},
		Instructions: []catalog.InstructionFile{{
			Scope:    kernel.GlobalScope(),
			FileName: "AGENTS.md",
			Path:     "AGENTS.md",
			Body:     kernel.NewUntrusted(kernel.Markdown("# Global Rules\n\nBe concise.")),
		}},
		Memory: []catalog.MemoryPage{{
			Name:        "prefs",
			Description: "User preferences",
			Kind:        catalog.MemoryKindUser{},
			Host:        "all",
			File:        "memory/prefs.md",
			Body:        kernel.NewUntrusted(kernel.Markdown("# Prefs\n\nPrefer Go.")),
		}},
		Hooks: []catalog.HookDef{{
			Name:  kernel.Slug("lint-check"),
			Scope: kernel.GlobalScope(),
			Manifest: catalog.HookManifest{
				Description: "Run lint",
				Event:       catalog.HookPreToolUse,
				Enabled:     true,
			},
			ScriptPreview: &scriptPreview,
		}},
		MCPServers: []catalog.LocalServer{{
			Name:        kernel.Slug("fs"),
			Command:     "npx",
			Args:        []string{"-y", "server-fs"},
			Description: &mcpDesc,
		}},
		Workspaces: []coreagents.WorkspaceView{{
			Config: coreagents.WorkspaceConfig{
				Slug:        kernel.Slug("galion"),
				Provider:    coreagents.ProviderOpenBot,
				DisplayName: "Galion",
				Mode:        coreagents.SyncModeBackup,
				AvatarColor: "#2563EB",
			},
			Instructions: &coreagents.WorkspaceFile{
				RelPath: "INSTRUCTIONS.md",
				Name:    "INSTRUCTIONS.md",
				Body:    kernel.NewUntrusted(kernel.Markdown("Be helpful.")),
			},
		}},
		Routines: []coreroutines.RoutineView{{
			Config: coreroutines.RoutineConfig{
				Slug:    kernel.Slug("morning-scan"),
				Source:  coreroutines.SourceT3,
				Title:   "Morning Scan",
				Enabled: true,
				Project: "mixtape",
			},
			Prompt: &coreroutines.RoutineFile{
				RelPath: "PROMPT.md",
				Body:    kernel.NewUntrusted("Run morning checks."),
			},
		}},
	}
}

func assertNoViewLiveOnHub(t *testing.T, s coreui.Screen) {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal screen %s: %v", s.Route, err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "view live on hub") {
		t.Fatalf("screen %s must never contain 'View live on Hub' copy", s.Route)
	}
}

func TestBuildLocalScreenAllSurfaces(t *testing.T) {
	src := ui.LocalSource{
		Catalog:     sampleCatalog(),
		HubURL:      "https://hub.example.test",
		MachineName: "laptop",
		ArtifactsOn: true,
		CookiesOn:   true,
		Artifacts: []artifacts.Artifact{{
			Slug:        artifacts.SiteSlug("demo-report"),
			Title:       "Demo Report",
			Description: "Quarterly report",
			Visibility:  artifacts.VisibilityPrivate,
			Latest:      1,
		}},
		NowUnix: 1700000000,
	}

	routes := []string{
		"/",
		"/skills",
		"/skills/private/code-review",
		"/instructions",
		"/instructions/global/AGENTS.md",
		"/memory",
		"/memory/prefs",
		"/hooks",
		"/hooks/global/lint-check",
		"/mcp",
		"/mcp/global/fs",
		"/agents",
		"/agents/galion",
		"/routines",
		"/routines/morning-scan",
		"/artifacts",
		"/artifacts/demo-report",
		"/settings",
	}

	for _, r := range routes {
		sc, err := ui.BuildLocalScreen(src, r, "")
		if err != nil {
			t.Fatalf("BuildLocalScreen(%q): %v", r, err)
		}
		if sc.Title == "" {
			t.Fatalf("BuildLocalScreen(%q) returned empty title", r)
		}
		assertNoViewLiveOnHub(t, sc)
	}

	// Verify Artifact detail exposes OpenExternal action.
	artScreen, err := ui.BuildLocalScreen(src, "/artifacts/demo-report", "")
	if err != nil {
		t.Fatalf("BuildLocalScreen artifact detail: %v", err)
	}
	if len(artScreen.HeaderActions) == 0 || artScreen.HeaderActions[0].Kind != coreui.ActionOpenExternal {
		t.Fatalf("expected ActionOpenExternal on artifact detail, got %+v", artScreen.HeaderActions)
	}

	// Invalid & missing routes.
	if _, err := ui.BuildLocalScreen(src, "//evil.example/foo", ""); !errors.Is(err, ui.ErrInvalidRoute) {
		t.Fatalf("expected ErrInvalidRoute, got %v", err)
	}
	if _, err := ui.BuildLocalScreen(src, "/skills/private/does-not-exist", ""); !errors.Is(err, ui.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestBuildHubScreenAll13SurfacesAndSecretsRedaction(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}

	stateDir := filepath.Join(root, "state")
	wr, err := hubapi.OpenWriter("http://localhost:19999", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"laptop"}, wr)
	t.Cleanup(st.Close)

	artStore, err := store.OpenFSArtifactStore(stateDir, artifacts.DefaultQuotaBytes)
	if err != nil {
		t.Fatalf("OpenFSArtifactStore: %v", err)
	}
	st.WithArtifacts(artStore)

	// Store a real secret in the keystore and verify it NEVER appears in any screen output.
	const secretLiteral = "super-secret-value-never-leak-999"
	secBytes := mcrypto.NewSecretBytes([]byte(secretLiteral))
	defer secBytes.Zero()
	if setErr := st.Gateway.Keystore().Set("github_token", secBytes); setErr != nil {
		t.Fatalf("keystore.Set: %v", setErr)
	}

	// Populate a Board report with a thread needing user input + preview.
	if _, upErr := st.Board.UpsertReport(board.MachineReport{
		SchemaVersion: board.SchemaVersion,
		MachineID:     "mach-1",
		MachineName:   "workstation",
		CollectedAt:   1700000000,
		Projects: []board.Project{{
			ProjectID: "proj-1",
			Title:     "Mixtape",
			RepoName:  "mixtape",
		}},
		WaitingOnYou: []board.NeedItem{{
			ID:             "need-1",
			MachineID:      "mach-1",
			MachineName:    "workstation",
			ProjectTitle:   "Mixtape",
			ThreadID:       "thread-1",
			Headline:       "Approve release?",
			ContextSnippet: "Ready to tag **v0.2.0**.",
			Kind:           board.BlockerUserInputRequest,
			Choices:        []string{"Yes, ship it", "Hold"},
			Previews: []board.PreviewRef{{
				AttachmentID: "preview1",
				Kind:         board.PreviewHTMLRender,
				Title:        "Preview",
			}},
			UpdatedAt: "2026-12-26T01:00:00Z",
		}},
	}); err != nil {
		t.Fatalf("UpsertReport: %v", upErr)
	}

	snap := &hubapi.Snapshot{
		Catalog: sampleCatalog(),
	}

	routes := []string{
		"/",
		"/board",
		"/skills",
		"/skills/new",
		"/skills/private/code-review",
		"/skills/private/code-review/edit",
		"/instructions",
		"/instructions/global/AGENTS.md",
		"/instructions/global/AGENTS.md/edit",
		"/memory",
		"/memory/proposals",
		"/memory/prefs",
		"/memory/prefs/edit",
		"/hooks",
		"/hooks/new",
		"/hooks/global/lint-check",
		"/hooks/global/lint-check/edit",
		"/mcp",
		"/mcp/new",
		"/mcp/activity",
		"/mcp/global/fs",
		"/mcp/global/fs/edit",
		"/cookies",
		"/machines",
		"/agents",
		"/agents/galion",
		"/routines",
		"/routines/morning-scan",
		"/artifacts",
		"/settings",
	}

	for _, r := range routes {
		sc, buildErr := ui.BuildHubScreen(ui.HubSource{
			State:    st,
			Snapshot: snap,
			NowUnix:  1700000000,
		}, r, "")
		if buildErr != nil {
			t.Fatalf("BuildHubScreen(%q): %v", r, buildErr)
		}
		assertNoViewLiveOnHub(t, sc)
		raw, mErr := json.Marshal(sc)
		if mErr != nil {
			t.Fatalf("marshal %s: %v", r, mErr)
		}
		if strings.Contains(string(raw), secretLiteral) {
			t.Fatalf("screen %s leaked keystore secret value!", r)
		}
	}

	// Verify Board reader & Markdown & HTMLPreviewURL.
	boardSc, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: snap,
		Tab:      "needs",
		NowUnix:  1700000000,
	}, "/board", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/board): %v", err)
	}
	if boardSc.Board == nil || boardSc.Board.Reader == nil {
		t.Fatalf("expected BoardScreen with Reader")
	}
	if len(boardSc.Board.Reader.Messages) == 0 || len(boardSc.Board.Reader.Messages[0].Markdown) == 0 {
		t.Fatalf("expected parsed Markdown blocks in Board reader")
	}
	if !strings.Contains(boardSc.Board.Reader.Messages[0].HTMLPreviewURL, "/board/preview/mach-1/preview1.html") {
		t.Fatalf("unexpected HTMLPreviewURL: %q", boardSc.Board.Reader.Messages[0].HTMLPreviewURL)
	}

	// Verify agent_mode header action includes confirm=true for non-Dot workspaces
	// and is omitted for ProviderDot workspaces.
	snap.Catalog.Workspaces = append(snap.Catalog.Workspaces, coreagents.WorkspaceView{
		Config: coreagents.WorkspaceConfig{
			Slug:        kernel.Slug("dot-only"),
			Provider:    coreagents.ProviderDot,
			DisplayName: "Dot Only",
			Mode:        coreagents.SyncModeBackup,
		},
	})
	openBotSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/agents/galion", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/agents/galion): %v", err)
	}
	foundAgentMode := false
	for _, act := range openBotSc.HeaderActions {
		if act.ID == "agent_mode" {
			foundAgentMode = true
			if act.Payload["confirm"] != "true" {
				t.Fatalf("expected confirm=true on two-way agent_mode action, got %+v", act.Payload)
			}
		}
	}
	if !foundAgentMode {
		t.Fatalf("expected agent_mode header action on OpenBot workspace")
	}

	dotSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/agents/dot-only", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/agents/dot-only): %v", err)
	}
	for _, act := range dotSc.HeaderActions {
		if act.ID == "agent_mode" {
			t.Fatalf("ProviderDot workspace must not expose agent_mode two-way action: %+v", act)
		}
	}
}

func TestT187aAuditFixes(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}
	stateDir := filepath.Join(root, "state")
	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"laptop"}, wr)
	t.Cleanup(st.Close)

	// 1. Canonical terse SyncLabel values.
	offlineAuth := ui.BuildAuthState(nil, "", 1700000000)
	if offlineAuth.SyncLabel != "Offline" {
		t.Fatalf("offline SyncLabel = %q, want Offline", offlineAuth.SyncLabel)
	}
	if wr.Delegation != nil {
		attAuth := ui.BuildAuthState(st, "", 1700000000)
		if attAuth.SyncLabel != "Attention" {
			t.Fatalf("inactive delegation SyncLabel = %q, want Attention", attAuth.SyncLabel)
		}
		if pErr := wr.Delegation.Pause(); pErr != nil {
			t.Fatalf("Pause: %v", pErr)
		}
		pausedAuth := ui.BuildAuthState(st, "", 1700000000)
		if pausedAuth.SyncLabel != "Paused" {
			t.Fatalf("paused SyncLabel = %q, want Paused", pausedAuth.SyncLabel)
		}
	}

	snap := &hubapi.Snapshot{Catalog: sampleCatalog()}

	// 2. Board has no duplicate cyan stripe in nav or masthead.
	boardSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/board", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/board): %v", err)
	}
	if boardSc.Stripe != "" {
		t.Fatalf("board screen Stripe = %q, want empty", boardSc.Stripe)
	}
	for _, n := range boardSc.Shell.Nav {
		if n.ID == "board" {
			if n.Stripe != "" || n.Icon != "board" {
				t.Fatalf("board nav item = %+v, want empty Stripe and Icon=board", n)
			}
		}
	}

	// 3. Disabled opt-in routes (/cookies, /artifacts): rail stays consistent and screen shows Banner with 1-click CTA.
	cookiesSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/cookies", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/cookies): %v", err)
	}
	for _, n := range cookiesSc.Shell.Nav {
		if n.ID == "cookies" {
			t.Fatalf("disabled cookies route must not be injected into Shell.Nav")
		}
	}
	if cookiesSc.CountLabel != "0 sites" {
		t.Fatalf("cookies CountLabel = %q, want 0 sites", cookiesSc.CountLabel)
	}
	if len(cookiesSc.Banners) == 0 || len(cookiesSc.Banners[0].Actions) == 0 ||
		cookiesSc.Banners[0].Actions[0].ID != "cookies_toggle" || cookiesSc.Banners[0].Actions[0].Label != "Turn on" {
		t.Fatalf("expected disabled-feature banner with Turn on cookies_toggle CTA, got %+v", cookiesSc.Banners)
	}
	for _, act := range cookiesSc.HeaderActions {
		if act.ID == "cookies_toggle" {
			t.Fatalf("Turn on must not be duplicated in HeaderActions when cookies is off: %+v", cookiesSc.HeaderActions)
		}
		if act.ID == "cookies_revoke_all" {
			t.Fatalf("Revoke all must be omitted when cookies is off and 0 sites exist")
		}
	}
	origSettings := wr.Settings()
	enabledSettings := origSettings
	enabledSettings.Cookies = true
	if saveErr := wr.SaveSettings(enabledSettings); saveErr != nil {
		t.Fatalf("SaveSettings(Cookies=true): %v", saveErr)
	}
	cookiesOnSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/cookies", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/cookies, enabled): %v", err)
	}
	if restoreErr := wr.SaveSettings(origSettings); restoreErr != nil {
		t.Fatalf("restore SaveSettings: %v", restoreErr)
	}
	if len(cookiesOnSc.Banners) != 0 {
		t.Fatalf("expected no disabled banner when cookies is on, got %+v", cookiesOnSc.Banners)
	}
	var gotTurnOff bool
	for _, act := range cookiesOnSc.HeaderActions {
		if act.ID == "cookies_toggle" && act.Label == "Turn off" && act.Payload["enabled"] == "false" {
			gotTurnOff = true
		}
	}
	if !gotTurnOff {
		t.Fatalf("expected Turn off in HeaderActions when cookies is on, got %+v", cookiesOnSc.HeaderActions)
	}
	for _, sec := range cookiesSc.Sections {
		if sec.ID == "cookies-mode" && sec.Form != nil {
			for _, f := range sec.Form.Fields {
				if f.Name == "enabled" {
					t.Fatalf("duplicate enabled toggle must be removed from cookies-mode-form")
				}
			}
		}
	}

	artSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/artifacts", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/artifacts): %v", err)
	}
	for _, n := range artSc.Shell.Nav {
		if n.ID == "artifacts" {
			t.Fatalf("disabled artifacts route must not be injected into Shell.Nav")
		}
	}
	if len(artSc.Banners) == 0 || len(artSc.Banners[0].Actions) == 0 || artSc.Banners[0].Actions[0].ID != "settings_save" {
		t.Fatalf("expected disabled-feature banner with settings_save CTA on /artifacts, got %+v", artSc.Banners)
	}

	// 4. Settings: InfoPopovers on Dreaming & Features, Add passkey in Passkeys, ActionToneDefault on all 3 forms.
	setSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/settings", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/settings): %v", err)
	}
	var gotDreamPop, gotFeatPop, gotAddPasskey bool
	for _, sec := range setSc.Sections {
		switch sec.ID {
		case "dreaming":
			gotDreamPop = sec.InfoPopover != ""
			if sec.Form == nil || sec.Form.Action.Tone != coreui.ActionToneDefault {
				t.Fatalf("dreaming form Action.Tone = %q, want default", sec.Form.Action.Tone)
			}
		case "features":
			gotFeatPop = sec.InfoPopover != ""
			if sec.Form == nil || sec.Form.Action.Tone != coreui.ActionToneDefault {
				t.Fatalf("features form Action.Tone = %q, want default", sec.Form.Action.Tone)
			}
		case "passkey-window":
			if sec.Form == nil || sec.Form.Action.Tone != coreui.ActionToneDefault {
				t.Fatalf("passkey-window form Action.Tone = %q, want default", sec.Form.Action.Tone)
			}
		case "passkeys":
			for _, a := range sec.Actions {
				if a.ID == "add-passkey" && a.Kind == coreui.ActionOpenExternal && strings.HasSuffix(a.Target, "/settings#passkeys") {
					gotAddPasskey = true
				}
			}
		}
	}
	if !gotDreamPop || !gotFeatPop || !gotAddPasskey {
		t.Fatalf("settings checks failed: dreamPop=%v featPop=%v addPasskey=%v", gotDreamPop, gotFeatPop, gotAddPasskey)
	}

	// 5. Empty Agents / Routines have primary empty-state Actions.
	emptySnap := &hubapi.Snapshot{Catalog: &catalog.StoreCatalog{}}
	for _, route := range []string{"/agents", "/routines"} {
		sc, rErr := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: emptySnap, NowUnix: 1700000000}, route, "")
		if rErr != nil {
			t.Fatalf("BuildHubScreen(%s): %v", route, rErr)
		}
		if len(sc.Sections) == 0 || len(sc.Sections[0].Actions) == 0 || sc.Sections[0].Actions[0].Tone != coreui.ActionTonePrimary {
			t.Fatalf("expected primary empty-state action on %s, got %+v", route, sc.Sections)
		}
	}

	// 6. Hooks "On" badge is ToneNeutral & count deduplicated on single-section lists.
	hooksSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/hooks", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/hooks): %v", err)
	}
	if hooksSc.Sections[0].Count != 0 {
		t.Fatalf("hooks single-section Count = %d, want 0 (deduplicated)", hooksSc.Sections[0].Count)
	}
	if hooksSc.Sections[0].Rows[0].Badges[0].Tone != coreui.ToneNeutral {
		t.Fatalf("hooks On badge tone = %q, want neutral", hooksSc.Sections[0].Rows[0].Badges[0].Tone)
	}

	// 7. Instructions: no duplicate scKey subtitle + primary New instruction action + /instructions/new form.
	instSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/instructions", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/instructions): %v", err)
	}
	if instSc.Sections[0].Count != 0 {
		t.Fatalf("instructions single-section Count = %d, want 0", instSc.Sections[0].Count)
	}
	if instSc.Sections[0].Rows[0].Subtitle == "global" {
		t.Fatalf("instructions subtitle must not duplicate scKey badge")
	}
	if len(instSc.HeaderActions) == 0 || instSc.HeaderActions[0].Route != "/instructions/new" {
		t.Fatalf("expected New instruction header action, got %+v", instSc.HeaderActions)
	}
	instNewSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/instructions/new", "")
	if err != nil || instNewSc.Sections[0].Form == nil || instNewSc.Sections[0].Form.Action.ID != "create_instruction" {
		t.Fatalf("expected create_instruction form on /instructions/new, got err=%v", err)
	}

	// 8. Memory: deduplicated counts + primary New note action + /memory/new form.
	memSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/memory", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/memory): %v", err)
	}
	if memSc.Tabs[0].Count != 0 || memSc.Sections[0].Count != 0 {
		t.Fatalf("memory counts not deduplicated: tab=%d section=%d", memSc.Tabs[0].Count, memSc.Sections[0].Count)
	}
	if len(memSc.HeaderActions) == 0 || memSc.HeaderActions[0].Route != "/memory/new" {
		t.Fatalf("expected New note header action, got %+v", memSc.HeaderActions)
	}
	memNewSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/memory/new", "")
	if err != nil || memNewSc.Sections[0].Form == nil || memNewSc.Sections[0].Form.Action.ID != "create_memory" {
		t.Fatalf("expected create_memory form on /memory/new, got err=%v", err)
	}
}
