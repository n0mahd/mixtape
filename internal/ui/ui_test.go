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
	"github.com/n0mahd/mixtape/internal/core/scan"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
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

	// 2. Board has cyan stripe and amber badge (when >0), and non-Board nav items have zero count pills.
	boardSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/board", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/board): %v", err)
	}
	if boardSc.Stripe != "board" {
		t.Fatalf("board screen Stripe = %q, want board", boardSc.Stripe)
	}
	for _, n := range boardSc.Shell.Nav {
		if n.ID == "routines" {
			t.Fatalf("routines must not appear in Shell.Nav")
		}
		if n.ID == "board" {
			if n.Stripe != "board" || n.Icon != "board" {
				t.Fatalf("board nav item = %+v, want Stripe=board and Icon=board", n)
			}
		} else if n.Count != 0 {
			t.Fatalf("non-board nav item %q must have zero count pill, got %d", n.ID, n.Count)
		}
		if n.ID == "skills" && !n.Sep {
			t.Fatalf("skills nav item must have Sep=true after board")
		}
		if n.ID == "machines" && !n.Sep {
			t.Fatalf("machines nav item must have Sep=true before secondary group")
		}
	}

	// 3. Disabled opt-in routes (/cookies, /artifacts): rail stays consistent; /cookies renders Web off-state parity.
	signedInAuth := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	cookiesSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedInAuth, NowUnix: 1700000000}, "/cookies", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/cookies): %v", err)
	}
	for _, n := range cookiesSc.Shell.Nav {
		if n.ID == "cookies" {
			t.Fatalf("disabled cookies route must not be injected into Shell.Nav")
		}
	}
	if len(cookiesSc.Sections) != 1 || cookiesSc.Sections[0].ID != "cookies-off" || cookiesSc.Sections[0].Title != "Cookies are off" {
		t.Fatalf("expected single cookies-off section when off, got %+v", cookiesSc.Sections)
	}
	if cookiesSc.Sections[0].InfoPopover == "" {
		t.Fatalf("expected InfoPopover on cookies-off section")
	}
	if len(cookiesSc.Sections[0].Rows) != 1 || len(cookiesSc.Sections[0].Rows[0].Actions) != 1 ||
		cookiesSc.Sections[0].Rows[0].Actions[0].ID != "cookies_toggle" || cookiesSc.Sections[0].Rows[0].Actions[0].Label != "Turn on…" {
		t.Fatalf("expected Turn on… cookies_toggle action in cookies-off section, got %+v", cookiesSc.Sections[0].Rows)
	}
	if len(cookiesSc.HeaderActions) != 0 {
		t.Fatalf("HeaderActions must be empty on /cookies off-state, got %+v", cookiesSc.HeaderActions)
	}
	origSettings := wr.Settings()
	enabledSettings := origSettings
	enabledSettings.Cookies = true
	if saveErr := wr.SaveSettings(enabledSettings); saveErr != nil {
		t.Fatalf("SaveSettings(Cookies=true): %v", saveErr)
	}
	cookiesOnSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedInAuth, NowUnix: 1700000000}, "/cookies", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/cookies, enabled): %v", err)
	}
	if restoreErr := wr.SaveSettings(origSettings); restoreErr != nil {
		t.Fatalf("restore SaveSettings: %v", restoreErr)
	}
	if len(cookiesOnSc.Banners) != 0 {
		t.Fatalf("expected no disabled banner when cookies is on, got %+v", cookiesOnSc.Banners)
	}
	if len(cookiesOnSc.HeaderActions) != 0 {
		t.Fatalf("expected no HeaderActions (no Turn off) on /cookies on-state, got %+v", cookiesOnSc.HeaderActions)
	}
	if len(cookiesOnSc.Sections) < 3 || cookiesOnSc.Sections[0].ID != "cookies-machines" || cookiesOnSc.Sections[1].ID != "cookies-policy" || cookiesOnSc.Sections[2].ID != "cookies-domains" {
		t.Fatalf("expected Machines -> Policy -> Domains section order on /cookies, got %+v", cookiesOnSc.Sections)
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

	// 8. Memory: Dreaming bar + deduplicated counts + PageLimit=15 + primary New note action + /memory/new form.
	memSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/memory", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/memory): %v", err)
	}
	if len(memSc.Sections) < 2 || memSc.Sections[0].ID != "dreaming" || memSc.Sections[1].ID != "memory-list" {
		t.Fatalf("expected dreaming then memory-list sections, got %+v", memSc.Sections)
	}
	if memSc.Tabs[0].Count != 0 || memSc.Sections[1].Count != 0 || memSc.Sections[1].PageLimit != 15 {
		t.Fatalf("memory counts/pageLimit mismatch: tab=%d section=%d pageLimit=%d", memSc.Tabs[0].Count, memSc.Sections[1].Count, memSc.Sections[1].PageLimit)
	}
	if len(memSc.HeaderActions) == 0 || memSc.HeaderActions[0].Route != "/memory/new" {
		t.Fatalf("expected New note header action, got %+v", memSc.HeaderActions)
	}
	memNewSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/memory/new", "")
	if err != nil || memNewSc.Sections[0].Form == nil || memNewSc.Sections[0].Form.Action.ID != "create_memory" {
		t.Fatalf("expected create_memory form on /memory/new, got err=%v", err)
	}
}

func TestT190aWebHubParity(t *testing.T) {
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
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	// Enable cookies and seed vault + seen + rules so CountSyncedDomains != len(Rules).
	ch, err := hubapi.OpenCookieHub(stateDir, "https://hub.example.test", st.UIEvents)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	st.Cookies = ch
	if onErr := ch.On(); onErr != nil {
		t.Fatalf("ch.On: %v", onErr)
	}
	if keepErr := ch.Keep("github.com", nil); keepErr != nil {
		t.Fatalf("ch.Keep: %v", keepErr)
	}
	if keepErr2 := ch.Keep("linear.app", nil); keepErr2 != nil {
		t.Fatalf("ch.Keep linear.app: %v", keepErr2)
	}
	if revErr := ch.Revoke("bank.example.com", nil); revErr != nil {
		t.Fatalf("ch.Revoke: %v", revErr)
	}
	settings := wr.Settings()
	settings.Cookies = true
	if saveErr := wr.SaveSettings(settings); saveErr != nil {
		t.Fatalf("SaveSettings: %v", saveErr)
	}

	// Board report with 0 quick choices + workflow wait + running workstream + done item.
	wfRun := "run-42"
	wfWait := "deploy-approval"
	branch := "feat/parity"
	prURL := "https://github.com/n0mahd/mixtape/pull/300"
	if _, upErr := st.Board.UpsertReport(board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "mach-1",
		MachineName:          "workstation",
		CollectedAt:          1700000000,
		RemoteActionsEnabled: true,
		Projects:             []board.Project{{ProjectID: "p1", Title: "Mixtape"}},
		Threads: []board.Thread{{
			ThreadID:     "thr-1",
			ProjectID:    "p1",
			Title:        "Build **parity**",
			Status:       board.ThreadActive,
			Branch:       &branch,
			PullRequests: []board.PR{{Number: 300, URL: prURL}},
		}},
		WaitingOnYou: []board.NeedItem{{
			ID:               "need-wf",
			MachineID:        "mach-1",
			MachineName:      "workstation",
			ProjectTitle:     "Mixtape",
			ThreadID:         "thr-1",
			Headline:         "Approve **deploy** now",
			ContextSnippet:   "Waiting for approval",
			Kind:             board.BlockerWorkflowWait,
			WorkflowRunID:    &wfRun,
			WorkflowWaitName: &wfWait,
			UpdatedAt:        "2026-12-26T01:00:00Z",
		}},
	}); upErr != nil {
		t.Fatalf("UpsertReport: %v", upErr)
	}

	// Build catalog with flagged skill (1 dismissed, 1 active), nested memory note, remote MCP with unset secret.
	cat := sampleCatalog()
	cat.Skills = append(cat.Skills,
		catalog.Skill{
			Name:  kernel.Slug("flagged-active"),
			Home:  catalog.PrivateHome(),
			Flags: []scan.Flag{{Label: "Shell command", Reason: "runs curl"}},
		},
		catalog.Skill{
			Name:  kernel.Slug("flagged-dismissed"),
			Home:  catalog.PrivateHome(),
			Flags: []scan.Flag{{Label: "Shell command", Reason: "acknowledged"}},
		},
	)
	cat.Memory = append(cat.Memory, catalog.MemoryPage{
		Name: "devbox",
		File: "memory/hosts/devbox.md",
		Host: "devbox",
		Body: kernel.NewUntrusted(kernel.Markdown("# Devbox\n")),
	})
	unsetKey := "missing_api_key"
	cat.MCPGateway = append(cat.MCPGateway, catalog.GatewayServer{
		Name: kernel.Slug("search"),
		Kind: catalog.GatewayRemote{
			URL: "https://mcp.example.test/mcp",
			Key: &unsetKey,
		},
	})
	dismissedKey := (hubapi.AckTarget{
		Kind:      hubapi.AckKindSkill,
		SkillHome: catalog.PrivateHome(),
		Name:      kernel.Slug("flagged-dismissed"),
	}).Key()
	snap := &hubapi.Snapshot{
		Catalog: cat,
		Outside: store.Outside{
			Skills: []store.OutsideSkill{{Name: "local-sk", Path: "/tmp/local-sk"}},
		},
		DismissedFlags: map[string]struct{}{dismissedKey: {}},
	}

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}

	// 1. Home screen parity.
	homeSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/): %v", err)
	}
	if !homeSc.HideMasthead {
		t.Fatalf("Home must set HideMasthead=true")
	}
	if len(homeSc.Banners) == 0 || homeSc.Banners[0].Tone != coreui.ToneWarn || homeSc.Banners[0].Title != "1 item needs you" {
		t.Fatalf("expected top amber Work Board banner, got %+v", homeSc.Banners)
	}
	if strings.Contains(homeSc.Banners[0].Body, "**") || !strings.Contains(homeSc.Banners[0].Body, "Approve deploy now · Mixtape · workstation") {
		t.Fatalf("expected stripped headline + context in banner body, got %q", homeSc.Banners[0].Body)
	}
	if homeSc.AgentTip == nil || homeSc.AgentTip.DismissKey != "mixtape.homeAgentTipDismissed" {
		t.Fatalf("expected AgentTip on Home when signed in with To review items, got %+v", homeSc.AgentTip)
	}
	// Verify tile order & subtitles (no Routines tile, no Attention).
	var libSec *coreui.Section
	var revSec *coreui.Section
	for i := range homeSc.Sections {
		if homeSc.Sections[i].ID == "library" {
			libSec = &homeSc.Sections[i]
		}
		if homeSc.Sections[i].ID == "to-review" {
			revSec = &homeSc.Sections[i]
		}
	}
	if libSec == nil {
		t.Fatalf("missing library section on Home")
	}
	wantTitles := []string{"Skills", "Instructions", "Memory", "Hooks", "MCP", "Agents", "Cookies"}
	if len(libSec.Tiles) != len(wantTitles) {
		t.Fatalf("Home tiles len = %d, want %d (%+v)", len(libSec.Tiles), len(wantTitles), libSec.Tiles)
	}
	for i, wt := range wantTitles {
		if libSec.Tiles[i].Title != wt {
			t.Fatalf("tile[%d] = %q, want %q", i, libSec.Tiles[i].Title, wt)
		}
		if libSec.Tiles[i].Attention != 0 {
			t.Fatalf("tile %q must not set Attention (got %d)", wt, libSec.Tiles[i].Attention)
		}
	}
	if libSec.Tiles[0].Subtitle != "Reusable agent playbooks" {
		t.Fatalf("Skills subtitle = %q", libSec.Tiles[0].Subtitle)
	}
	if libSec.Tiles[6].Count != 2 {
		t.Fatalf("Cookies tile count = %d, want 2 (github.com + linear.app kept; revoked bank.example.com excluded)", libSec.Tiles[6].Count)
	}
	// Verify To review includes active flag & outside summary, excludes dismissed flag.
	if revSec == nil || revSec.Count != 2 {
		t.Fatalf("expected 2 To review rows (1 active flag + 1 outside skills summary), got %+v", revSec)
	}

	// 2. Board screen parity (0 quick choices still has MachineID + workflow fields + options).
	boardSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/board", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/board): %v", err)
	}
	if boardSc.Board == nil || boardSc.Board.Reader == nil {
		t.Fatalf("expected BoardReader")
	}
	r := boardSc.Board.Reader
	if r.MachineID != "mach-1" || r.Branch != branch || r.PRURL != prURL || r.WorkflowRunID != wfRun || r.WaitName != wfWait || !r.RemoteActionsEnabled {
		t.Fatalf("BoardReader parity fields mismatch: %+v", r)
	}
	if len(boardSc.Board.ProjectOptions) < 2 || len(boardSc.Board.MachineOptions) < 2 || len(boardSc.Board.Machines) != 1 {
		t.Fatalf("expected ProjectOptions, MachineOptions, Machines on BoardScreen: %+v", boardSc.Board)
	}

	// 3. Nested memory route resolution.
	nestedMem, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/memory/hosts/devbox", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/memory/hosts/devbox): %v", err)
	}
	if nestedMem.Title != "devbox" {
		t.Fatalf("nested memory title = %q, want devbox", nestedMem.Title)
	}

	// 4. Routines directly routable with BackRoute=/settings.
	routSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/routines", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/routines): %v", err)
	}
	if routSc.BackRoute != "/settings" {
		t.Fatalf("/routines BackRoute = %q, want /settings", routSc.BackRoute)
	}

	// 5. MCP section ordering (Secrets FIRST with unset key warning -> In Mixtape SECOND) + activity filter.
	mcpSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/mcp", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/mcp): %v", err)
	}
	if len(mcpSc.Sections) < 2 || mcpSc.Sections[0].ID != "mcp-secrets" || mcpSc.Sections[1].ID != "mcp-servers" {
		t.Fatalf("expected Secrets first then In Mixtape on /mcp, got %+v", mcpSc.Sections)
	}
	foundUnset := false
	for _, row := range mcpSc.Sections[0].Rows {
		if row.Title == unsetKey && row.StatusTone == coreui.ToneWarn && strings.Contains(row.Subtitle, "Used by search") {
			foundUnset = true
		}
	}
	if !foundUnset {
		t.Fatalf("expected referenced-but-unset secret warning row for %s, got %+v", unsetKey, mcpSc.Sections[0].Rows)
	}
	dur := uint64(42)
	vAllowed := gateway.VerdictAllowed
	st.Gateway.Log.Record(gateway.LogEntry{
		At:         1700000000,
		Server:     "search",
		Tool:       "query",
		Machine:    "workstation",
		Allowed:    true,
		Verdict:    &vAllowed,
		DurationMs: &dur,
		CallRef:    "call_1234567890abcd",
	})
	actSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/mcp/activity", "verdict=allowed&q=search")
	if err != nil {
		t.Fatalf("BuildHubScreen(/mcp/activity): %v", err)
	}
	if len(actSc.FilterChips) < 5 || len(actSc.Sections[0].Rows) != 1 || !strings.Contains(actSc.Sections[0].Rows[0].Meta, "42 ms") {
		t.Fatalf("unexpected /mcp/activity screen: %+v", actSc)
	}

	// 6. Nit #3: buildMemoryDetail / buildMemoryEdit preserve ?scope= on routes and mutation payloads.
	cat.Memory = append(cat.Memory, catalog.MemoryPage{
		Name:        "arch-notes",
		Scope:       kernel.ProjectScope(kernel.Slug("demo-app")),
		Description: "Project architecture",
		File:        "memory/arch-notes.md",
		Body:        kernel.NewUntrusted(kernel.Markdown("# Arch\n")),
	})
	memDet, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/memory/arch-notes", "scope=demo-app")
	if err != nil {
		t.Fatalf("BuildHubScreen(/memory/arch-notes?scope=demo-app): %v", err)
	}
	if memDet.BackRoute != "/memory?scope=demo-app" {
		t.Fatalf("memory detail BackRoute = %q, want /memory?scope=demo-app", memDet.BackRoute)
	}
	if len(memDet.HeaderActions) < 3 {
		t.Fatalf("expected 3 header actions on project memory detail, got %+v", memDet.HeaderActions)
	}
	if memDet.HeaderActions[0].Route != "/memory/arch-notes/edit?scope=demo-app" {
		t.Fatalf("edit route = %q, want /memory/arch-notes/edit?scope=demo-app", memDet.HeaderActions[0].Route)
	}
	if memDet.HeaderActions[1].Payload["scope"] != "demo-app" || memDet.HeaderActions[2].Payload["scope"] != "demo-app" {
		t.Fatalf("expected scope=demo-app in duplicate/delete payloads, got dup=%+v del=%+v", memDet.HeaderActions[1].Payload, memDet.HeaderActions[2].Payload)
	}

	memEdit, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, Auth: &signedIn, NowUnix: 1700000000}, "/memory/arch-notes/edit", "scope=demo-app")
	if err != nil {
		t.Fatalf("BuildHubScreen(/memory/arch-notes/edit?scope=demo-app): %v", err)
	}
	if memEdit.BackRoute != "/memory/arch-notes?scope=demo-app" {
		t.Fatalf("memory edit BackRoute = %q, want /memory/arch-notes?scope=demo-app", memEdit.BackRoute)
	}
	if len(memEdit.Sections) == 0 || memEdit.Sections[0].Form == nil {
		t.Fatalf("expected memory edit form")
	}
	form := memEdit.Sections[0].Form
	if form.Action.Payload["scope"] != "demo-app" {
		t.Fatalf("expected scope=demo-app in save_memory Action.Payload, got %+v", form.Action.Payload)
	}
	if len(form.SecondaryActions) == 0 || form.SecondaryActions[0].Payload["scope"] != "demo-app" {
		t.Fatalf("expected scope=demo-app in edit delete_memory payload, got %+v", form.SecondaryActions)
	}
}
