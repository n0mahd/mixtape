package ui_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/scan"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/ui"
	"github.com/n0mahd/mixtape/internal/webauth"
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

	// 5. Empty Agents / Routines have primary empty-state Actions on their list sections.
	emptySnap := &hubapi.Snapshot{Catalog: &catalog.StoreCatalog{}}
	for _, tc := range []struct {
		route string
		secID string
	}{
		{"/agents", "agents-list"},
		{"/routines", "routines-list"},
	} {
		sc, rErr := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: emptySnap, NowUnix: 1700000000}, tc.route, "")
		if rErr != nil {
			t.Fatalf("BuildHubScreen(%s): %v", tc.route, rErr)
		}
		var foundSec *coreui.Section
		for i := range sc.Sections {
			if sc.Sections[i].ID == tc.secID {
				foundSec = &sc.Sections[i]
				break
			}
		}
		if foundSec == nil || len(foundSec.Actions) == 0 || foundSec.Actions[0].Tone != coreui.ActionTonePrimary {
			t.Fatalf("expected primary empty-state action on %s section %s, got %+v", tc.route, tc.secID, sc.Sections)
		}
	}

	// 6. Hooks: In Mixtape section with inline Toggle + Details & deduplicated count.
	hooksSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/hooks", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/hooks): %v", err)
	}
	if hooksSc.Sections[0].ID != "hooks-list" || hooksSc.Sections[0].Title != "In Mixtape" {
		t.Fatalf("expected In Mixtape hooks section, got %+v", hooksSc.Sections[0])
	}
	if hooksSc.Sections[0].Count != 0 {
		t.Fatalf("hooks single-section Count = %d, want 0 (deduplicated)", hooksSc.Sections[0].Count)
	}
	if hooksSc.Sections[0].Rows[0].Toggle == nil || !hooksSc.Sections[0].Rows[0].Toggle.Checked {
		t.Fatalf("expected checked inline Toggle on enabled hook row, got %+v", hooksSc.Sections[0].Rows[0])
	}

	// 7. Instructions: no invented New instruction header button; Scope + Machine pickers + /instructions/new form still routable.
	instSc, err := ui.BuildHubScreen(ui.HubSource{State: st, Snapshot: snap, NowUnix: 1700000000}, "/instructions", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/instructions): %v", err)
	}
	if len(instSc.HeaderActions) != 0 {
		t.Fatalf("instructions must not have invented New instruction header button, got %+v", instSc.HeaderActions)
	}
	if instSc.ScopePicker == nil || instSc.MachinePicker == nil {
		t.Fatalf("expected ScopePicker and MachinePicker on /instructions")
	}
	if instSc.Sections[0].Rows[0].Subtitle == "global" {
		t.Fatalf("instructions subtitle must not duplicate scKey badge")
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

func TestT190bRemainingScreenParity(t *testing.T) {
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

	artStore, err := store.OpenFSArtifactStore(stateDir, artifacts.DefaultQuotaBytes)
	if err != nil {
		t.Fatalf("OpenFSArtifactStore: %v", err)
	}
	st.WithArtifacts(artStore)

	cat := sampleCatalog()
	ghSrc := "owner/repo"
	cat.Skills = append(cat.Skills, catalog.Skill{
		Name:        kernel.Slug("gh-skill"),
		Home:        catalog.PrivateHome(),
		Description: "From GitHub",
		Source:      &ghSrc,
		Path:        "skills/gh-skill/SKILL.md",
		Body:        kernel.NewUntrusted(kernel.Markdown("# GH Skill\n")),
		Files:       []string{"SKILL.md"},
		Flags:       []scan.Flag{{Label: "Shell command", Reason: "runs curl"}},
	})
	bigBody := strings.Repeat("a", 33*1024)
	cat.Instructions = append(cat.Instructions, catalog.InstructionFile{
		Scope:    kernel.ProjectScope(kernel.Slug("demo-app")),
		FileName: "CLAUDE.md",
		Path:     "demo-app/CLAUDE.md",
		Body:     kernel.NewUntrusted(kernel.Markdown(bigBody)),
	})
	cat.Memory = append(cat.Memory, catalog.MemoryPage{
		Name:        "linked-note",
		Description: "Links to prefs",
		Kind:        catalog.MemoryKindProject{},
		Host:        "workstation",
		File:        "memory/linked-note.md",
		Body:        kernel.NewUntrusted(kernel.Markdown("See [[prefs]] and [[missing-note]].")),
	})
	cat.Hooks[0].ScriptPresent = true
	cat.Hooks = append(cat.Hooks, catalog.HookDef{
		Name:  kernel.Slug("custom-paused"),
		Scope: kernel.GlobalScope(),
		Manifest: catalog.HookManifest{
			Description: "Custom paused hook",
			Mode:        catalog.HookModeCustom,
			Event:       catalog.HookPreToolUse,
			Enabled:     false,
		},
		ScriptPresent: false,
	})

	snap := &hubapi.Snapshot{
		Catalog: cat,
		Projects: []catalog.ProjectView{{
			Project: kernel.Slug("demo-app"),
		}},
		Harnesses: []catalog.HarnessView{{
			Kind:    kernel.HarnessClaudeCode,
			Present: true,
			SkillDirs: []catalog.SkillDir{{
				Path:   "~/.claude/skills",
				Exists: true,
				Entries: []catalog.InstalledSkill{
					catalog.SkillBuiltIn{SkillName: "mixtape"},
				},
			}},
		}},
		Outside: store.Outside{
			Skills:       []store.OutsideSkill{{Name: "ext-skill", Path: "~/.claude/skills/ext-skill"}},
			Instructions: []store.OutsideInstruction{{Key: "inst:claude", Kind: kernel.HarnessClaudeCode, Path: "~/.claude/CLAUDE.md", Shown: "~/.claude/CLAUDE.md"}},
			StrayNotes:   []store.StrayNotes{{Key: "stray:1", Dir: "~/.claude/projects/foo/memory", Files: []string{"stray.md"}}},
			Hooks:        []store.OutsideHook{{Key: "hook:1", Kind: kernel.HarnessClaudeCode, Event: "PreToolUse", Command: "echo hi", Config: "~/.claude/settings.json"}},
		},
	}

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	hubSrc := ui.HubSource{
		State:              st,
		Snapshot:           snap,
		Auth:               &signedIn,
		NowUnix:            1700000000,
		HubVersion:         "0.9.0",
		ArtifactPublicBind: "127.0.0.1:8787",
		PairCode:           "PAIR-1234",
		PairDeepLink:       "mixtape://pair?hub=https%3A%2F%2Fhub.example.test&code=PAIR-1234",
		SkillUpdateStatuses: map[string]ui.SkillUpdateStatus{
			"private/gh-skill": {Status: "clean", Short: "Clean", Source: "owner/repo"},
		},
	}

	// 1. Skills list, detail Aside, new, updates, add-github.
	skList, err := ui.BuildHubScreen(hubSrc, "/skills", "")
	if err != nil {
		t.Fatalf("/skills: %v", err)
	}
	if skList.ScopePicker == nil || skList.MachinePicker == nil || len(skList.ToolbarActions) < 4 {
		t.Fatalf("expected ScopePicker, MachinePicker, and 4 ToolbarActions on /skills: %+v", skList.ToolbarActions)
	}
	hasGlobal, hasSource, hasOutside, hasBuiltIn := false, false, false, false
	for _, sec := range skList.Sections {
		switch {
		case sec.ID == "skills-global":
			hasGlobal = true
			if len(sec.Rows) == 0 || sec.Rows[0].Toggle == nil || sec.Rows[0].Details == nil {
				t.Fatalf("expected inline Toggle and Details on skill row: %+v", sec.Rows)
			}
		case strings.HasPrefix(sec.ID, "skills-source-"):
			hasSource = true
		case sec.ID == "skills-outside":
			hasOutside = true
		case sec.ID == "skills-built-in":
			hasBuiltIn = true
		}
	}
	if !hasGlobal || !hasSource || !hasOutside || !hasBuiltIn {
		t.Fatalf("missing skills sections: global=%v source=%v outside=%v builtin=%v", hasGlobal, hasSource, hasOutside, hasBuiltIn)
	}
	skDet, err := ui.BuildHubScreen(hubSrc, "/skills/private/gh-skill", "")
	if err != nil || len(skDet.Aside) < 4 {
		t.Fatalf("expected 2-col Aside on skill detail, err=%v aside=%d", err, len(skDet.Aside))
	}
	skNew, err := ui.BuildHubScreen(hubSrc, "/skills/new", "")
	if err != nil || skNew.Sections[0].Form == nil {
		t.Fatalf("/skills/new: %v", err)
	}
	for _, f := range skNew.Sections[0].Form.Fields {
		if f.Name == "body" && f.Required {
			t.Fatalf("/skills/new body field must not be forced required")
		}
	}
	skUpd, err := ui.BuildHubScreen(hubSrc, "/skills/updates", "")
	if err != nil || len(skUpd.Sections) < 2 {
		t.Fatalf("/skills/updates: err=%v sections=%d", err, len(skUpd.Sections))
	}
	skGH, err := ui.BuildHubScreen(hubSrc, "/skills/add-github", "")
	if err != nil || skGH.Sections[0].Form == nil || skGH.Sections[0].Form.Action.ID != "skill_add_github" {
		t.Fatalf("/skills/add-github: err=%v", err)
	}

	// 2. Instructions: Codex 32KB warn, agent:<slug> read-only scope, More settings, detail Aside.
	instList, err := ui.BuildHubScreen(hubSrc, "/instructions", "")
	if err != nil {
		t.Fatalf("/instructions: %v", err)
	}
	foundClaudeSetting, foundOutsideInst, foundCodexWarn, foundCleanInst := false, false, false, false
	for _, sec := range instList.Sections {
		if sec.ID == "claude-agents-md-section" {
			foundClaudeSetting = true
		}
		if sec.ID == "instructions-outside" {
			foundOutsideInst = true
		}
		for _, r := range sec.Rows {
			hasWarnBadge := false
			for _, b := range r.Badges {
				if strings.Contains(b.Label, "32 KB") {
					foundCodexWarn = true
					hasWarnBadge = true
				}
				if b.Tone == coreui.ToneWarn {
					hasWarnBadge = true
				}
			}
			if sec.ID == "instructions-global" || strings.HasPrefix(sec.ID, "instructions-project-") {
				if hasWarnBadge {
					if r.StatusTone != coreui.ToneWarn {
						t.Fatalf("warned instruction %q StatusTone = %q, want %q", r.Title, r.StatusTone, coreui.ToneWarn)
					}
				} else {
					foundCleanInst = true
					if r.StatusTone != "" {
						t.Fatalf("clean instruction %q must not have a status dot, got %q", r.Title, r.StatusTone)
					}
				}
			}
		}
	}
	if !foundClaudeSetting || !foundOutsideInst || !foundCodexWarn || !foundCleanInst {
		t.Fatalf("instructions parity failed: claude=%v outside=%v codex32kb=%v clean=%v", foundClaudeSetting, foundOutsideInst, foundCodexWarn, foundCleanInst)
	}
	agentInst, err := ui.BuildHubScreen(hubSrc, "/instructions", "scope=agent:galion")
	if err != nil || len(agentInst.Banners) == 0 {
		t.Fatalf("expected read-only agent instructions banner for scope=agent:galion: err=%v", err)
	}
	instDet, err := ui.BuildHubScreen(hubSrc, "/instructions/demo-app/CLAUDE.md", "")
	if err != nil || len(instDet.Aside) < 3 {
		t.Fatalf("expected 2-col Aside on instruction detail: err=%v aside=%d", err, len(instDet.Aside))
	}

	// 3. Memory: Host/Scope pickers, FilterChips, StrayNotes in Outside, detail Aside wikilinks & backlinks.
	memList, err := ui.BuildHubScreen(hubSrc, "/memory", "")
	if err != nil {
		t.Fatalf("/memory: %v", err)
	}
	if memList.ScopePicker == nil || memList.MachinePicker == nil || len(memList.FilterChips) < 5 {
		t.Fatalf("expected ScopePicker, MachinePicker, and FilterChips on /memory")
	}
	foundInMixtape, foundOutsideMem := false, false
	for _, sec := range memList.Sections {
		if sec.ID == "memory-list" && sec.Title == "In Mixtape" {
			foundInMixtape = true
		}
		if sec.ID == "memory-outside" && len(sec.Rows) > 0 {
			foundOutsideMem = true
		}
	}
	if !foundInMixtape || !foundOutsideMem {
		t.Fatalf("memory sections check failed: inMixtape=%v outside=%v", foundInMixtape, foundOutsideMem)
	}
	memDet, err := ui.BuildHubScreen(hubSrc, "/memory/prefs", "")
	if err != nil {
		t.Fatalf("/memory/prefs: %v", err)
	}
	foundBacklink := false
	for _, sec := range memDet.Aside {
		if sec.ID == "memory-linked-from" && len(sec.Rows) == 1 && sec.Rows[0].Title == "linked-note" {
			foundBacklink = true
		}
	}
	if !foundBacklink {
		t.Fatalf("expected Linked from backlink in memory Aside, got %+v", memDet.Aside)
	}
	linkedDet, err := ui.BuildHubScreen(hubSrc, "/memory/linked-note", "")
	if err != nil {
		t.Fatalf("/memory/linked-note: %v", err)
	}
	foundLinksTo := false
	for _, sec := range linkedDet.Aside {
		if sec.ID == "memory-links-to" && len(sec.Rows) == 2 {
			foundLinksTo = true
		}
	}
	if !foundLinksTo {
		t.Fatalf("expected Links to wikilinks in memory Aside, got %+v", linkedDet.Aside)
	}

	// 4. Hooks: no explainer subtitle, clean rows omit status dot, Custom/Paused/Script missing keeps ToneWarn.
	hkList, err := ui.BuildHubScreen(hubSrc, "/hooks", "")
	if err != nil {
		t.Fatalf("/hooks: %v", err)
	}
	if strings.Contains(hkList.Sections[0].Description, "Global hooks run for every project") {
		t.Fatalf("hooks In Mixtape section must omit explainer sentence, got: %q", hkList.Sections[0].Description)
	}
	foundCustomPaused, foundCleanHook := false, false
	for _, r := range hkList.Sections[0].Rows {
		if r.Title == "custom-paused" {
			hasCustom, hasPaused, hasMissing := false, false, false
			for _, b := range r.Badges {
				switch b.Label {
				case "Custom":
					hasCustom = true
				case "Paused":
					hasPaused = true
				case "Script missing":
					hasMissing = true
				}
			}
			if r.StatusTone != coreui.ToneWarn {
				t.Fatalf("script-missing hook %q StatusTone = %q, want %q", r.Title, r.StatusTone, coreui.ToneWarn)
			}
			foundCustomPaused = hasCustom && hasPaused && hasMissing && r.Toggle != nil && !r.Toggle.Checked
		} else {
			foundCleanHook = true
			if r.StatusTone != "" {
				t.Fatalf("clean hook %q must not have a status dot, got %q", r.Title, r.StatusTone)
			}
		}
	}
	if !foundCustomPaused || !foundCleanHook {
		t.Fatalf("hooks row check failed: customPaused=%v clean=%v", foundCustomPaused, foundCleanHook)
	}

	// 5. Machines: pair card + ledger grouping + Hub + unpaired Forget.
	machSc, err := ui.BuildHubScreen(hubSrc, "/machines", "")
	if err != nil {
		t.Fatalf("/machines: %v", err)
	}
	foundPairCard, foundHubLedger, foundUnpaired := false, false, false
	for _, sec := range machSc.Sections {
		if sec.ID == "pair-card" {
			foundPairCard = true
		}
		if sec.ID == "machines-hub" {
			foundHubLedger = true
		}
		if sec.ID == "machine-workstation" {
			foundUnpaired = true
		}
	}
	if !foundPairCard || !foundHubLedger || !foundUnpaired {
		t.Fatalf("machines parity failed: pair=%v hub=%v unpaired=%v", foundPairCard, foundHubLedger, foundUnpaired)
	}

	// 6. Agents & Routines: summary tiles, default Identity tab + Aside, /routines backup toggle & detail remove.
	agList, err := ui.BuildHubScreen(hubSrc, "/agents", "")
	if err != nil || len(agList.Sections) < 3 || agList.Sections[0].ID != "agents-summary" || len(agList.Sections[0].Tiles) != 3 {
		t.Fatalf("expected 3 summary tiles on /agents: err=%v sections=%+v", err, agList.Sections)
	}
	agDet, err := ui.BuildHubScreen(hubSrc, "/agents/galion", "")
	if err != nil || len(agDet.Aside) < 2 || !agDet.Tabs[0].Active || agDet.Tabs[0].ID != "identity" {
		t.Fatalf("expected default identity tab + 2-col Aside on /agents/galion: err=%v tabs=%+v aside=%d", err, agDet.Tabs, len(agDet.Aside))
	}
	rtList, err := ui.BuildHubScreen(hubSrc, "/routines", "")
	if err != nil || rtList.BackRoute != "/settings" || rtList.Sections[0].ID != "t3-backup-settings" {
		t.Fatalf("expected t3-backup-settings toggle and BackRoute=/settings on /routines: err=%v", err)
	}
	rtDet, err := ui.BuildHubScreen(hubSrc, "/routines/morning-scan", "")
	if err != nil || len(rtDet.HeaderActions) == 0 || rtDet.HeaderActions[0].ID != "routine_remove" {
		t.Fatalf("expected routine_remove header action on /routines/morning-scan: err=%v", err)
	}

	// 7. Settings: all Web Hub parity sections present with secondary Save buttons & popovers.
	setSc, err := ui.BuildHubScreen(hubSrc, "/settings", "")
	if err != nil {
		t.Fatalf("/settings: %v", err)
	}
	wantSecIDs := map[string]bool{
		"sync": false, "passkey-window": false, "updates": false, "passkeys": false,
		"cli-tokens": false, "connected-apps": false, "dreaming": false, "features": false,
		"t3-routines": false, "gateway-log": false,
	}
	for _, sec := range setSc.Sections {
		if _, ok := wantSecIDs[sec.ID]; ok {
			wantSecIDs[sec.ID] = true
		}
		if sec.Form != nil && sec.Form.Action.Tone != coreui.ActionToneDefault {
			t.Fatalf("settings form %s should use ActionToneDefault (secondary), got %q", sec.ID, sec.Form.Action.Tone)
		}
	}
	for id, seen := range wantSecIDs {
		if !seen {
			t.Fatalf("missing required Settings section %q", id)
		}
	}
}

func TestREV303HookProposalDiffPathPinning(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}

	// Seed files outside the hook directory and a legitimate live hook.
	if wErr := store.WriteFile(knowledge, "memory/sentinel.md", []byte("TOP_SECRET_SENTINEL_LINE\n")); wErr != nil {
		t.Fatalf("write sentinel.md: %v", wErr)
	}
	outsideFile := filepath.Join(root, "outside.txt")
	if wErr := os.WriteFile(outsideFile, []byte("OUTSIDE_SYMLINK_SENTINEL\n"), 0o600); wErr != nil {
		t.Fatalf("write outside.txt: %v", wErr)
	}
	outsideDir := filepath.Join(root, "outside-dir")
	if mkErr := os.MkdirAll(outsideDir, 0o750); mkErr != nil {
		t.Fatalf("mkdir outside-dir: %v", mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(outsideDir, "run.sh"), []byte("OUTSIDE_DIR_SENTINEL\n"), 0o600); wErr != nil {
		t.Fatalf("write outside-dir/run.sh: %v", wErr)
	}
	if wErr := store.WriteFile(knowledge, "hooks/real-hook/run.sh", []byte("#!/bin/sh\necho old-hook\n")); wErr != nil {
		t.Fatalf("write real-hook/run.sh: %v", wErr)
	}
	if sErr := os.Symlink(outsideFile, filepath.Join(knowledge, "hooks", "real-hook", "escape.sh")); sErr != nil {
		t.Fatalf("symlink escape.sh: %v", sErr)
	}
	if sErr := os.Symlink(outsideDir, filepath.Join(knowledge, "hooks", "sym-hook")); sErr != nil {
		t.Fatalf("symlink sym-hook: %v", sErr)
	}

	stateDir := filepath.Join(root, "state")
	if mkErr := os.MkdirAll(stateDir, 0o700); mkErr != nil {
		t.Fatalf("mkdir stateDir: %v", mkErr)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	editTarget := hubapi.KnowledgeEditTarget()
	proposals := []hubapi.StoredProposal{
		{
			ID:         "p-bad-slug",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000100,
			EditTarget: &editTarget,
			Proposal: catalog.NewProposal{
				Key:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Kind: catalog.ProposalHook,
				Name: "../memory",
				Files: []catalog.ProposalFile{
					{Path: "sentinel.md", Content: b64("replaced\n")},
				},
			},
		},
		{
			ID:         "p-dotdot",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000101,
			EditTarget: &editTarget,
			Proposal: catalog.NewProposal{
				Key:  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				Kind: catalog.ProposalHook,
				Name: "real-hook",
				Files: []catalog.ProposalFile{
					{Path: "../../memory/sentinel.md", Content: b64("replaced\n")},
				},
			},
		},
		{
			ID:         "p-sym-file",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000102,
			EditTarget: &editTarget,
			Proposal: catalog.NewProposal{
				Key:  "cccccccccccccccccccccccccccccccc",
				Kind: catalog.ProposalHook,
				Name: "real-hook",
				Files: []catalog.ProposalFile{
					{Path: "escape.sh", Content: b64("replaced\n")},
				},
			},
		},
		{
			ID:         "p-sym-dir",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000103,
			EditTarget: &editTarget,
			Proposal: catalog.NewProposal{
				Key:  "dddddddddddddddddddddddddddddddd",
				Kind: catalog.ProposalHook,
				Name: "sym-hook",
				Files: []catalog.ProposalFile{
					{Path: "run.sh", Content: b64("replaced\n")},
				},
			},
		},
		{
			ID:         "p-valid",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000104,
			EditTarget: &editTarget,
			Proposal: catalog.NewProposal{
				Key:  "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
				Kind: catalog.ProposalHook,
				Name: "real-hook",
				Files: []catalog.ProposalFile{
					{Path: "run.sh", Content: b64("#!/bin/sh\necho new-hook\n")},
				},
			},
		},
	}
	rawProps, mErr := json.Marshal(proposals)
	if mErr != nil {
		t.Fatalf("marshal proposals: %v", mErr)
	}
	if wErr := os.WriteFile(filepath.Join(stateDir, hubapi.ProposalsFile), rawProps, 0o600); wErr != nil {
		t.Fatalf("write proposals.json: %v", wErr)
	}

	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	screen, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{Catalog: sampleCatalog()},
		Auth:     &signedIn,
		NowUnix:  1700000200,
	}, "/hooks", "")
	if err != nil {
		t.Fatalf("BuildHubScreen /hooks: %v", err)
	}
	screenJSON, jErr := json.Marshal(screen)
	if jErr != nil {
		t.Fatalf("marshal screen: %v", jErr)
	}
	rendered := string(screenJSON)
	for _, secretLine := range []string{"TOP_SECRET_SENTINEL_LINE", "OUTSIDE_SYMLINK_SENTINEL", "OUTSIDE_DIR_SENTINEL"} {
		if strings.Contains(rendered, secretLine) {
			t.Fatalf("hook proposal diff leaked outside file content %q", secretLine)
		}
	}
	for _, badDiffID := range []string{"hook-prop-diff-p-bad-slug", "hook-prop-diff-p-dotdot", "hook-prop-diff-p-sym-file", "hook-prop-diff-p-sym-dir"} {
		if strings.Contains(rendered, badDiffID) {
			t.Fatalf("unexpected diff section %q rendered for rejected path/slug/symlink", badDiffID)
		}
	}
	if !strings.Contains(rendered, "hook-prop-diff-p-valid") || !strings.Contains(rendered, "echo old-hook") || !strings.Contains(rendered, "echo new-hook") {
		t.Fatalf("expected legitimate live hook diff for p-valid")
	}
}

func TestHookProposalEditDetectedFromLiveHookManifest(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}

	// Seed an existing hook with hook.toml + run.sh.
	if wErr := store.WriteFile(knowledge, "hooks/existing-hook/hook.toml", []byte("description = \"Old\"\nevent = \"PreToolUse\"\nenabled = true\n")); wErr != nil {
		t.Fatalf("write existing hook.toml: %v", wErr)
	}
	if wErr := store.WriteFile(knowledge, "hooks/existing-hook/run.sh", []byte("#!/bin/sh\necho before\n")); wErr != nil {
		t.Fatalf("write existing run.sh: %v", wErr)
	}

	// Seed a symlinked hook dir that must NOT be treated as an existing hook.
	outsideDir := filepath.Join(root, "outside-hook")
	if mkErr := os.MkdirAll(outsideDir, 0o750); mkErr != nil {
		t.Fatalf("mkdir outside-hook: %v", mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(outsideDir, "hook.toml"), []byte("description = \"Secret\"\nevent = \"PreToolUse\"\n"), 0o600); wErr != nil {
		t.Fatalf("write outside hook.toml: %v", wErr)
	}
	if sErr := os.Symlink(outsideDir, filepath.Join(knowledge, "hooks", "sym-existing")); sErr != nil {
		t.Fatalf("symlink sym-existing: %v", sErr)
	}

	stateDir := filepath.Join(root, "state")
	if mkErr := os.MkdirAll(stateDir, 0o700); mkErr != nil {
		t.Fatalf("mkdir stateDir: %v", mkErr)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	proposals := []hubapi.StoredProposal{
		{
			ID:         "p-edit-implicit",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000100,
			// EditTarget intentionally nil — must still detect Edit via hooks/existing-hook/hook.toml.
			Proposal: catalog.NewProposal{
				Key:  "11111111111111111111111111111111",
				Kind: catalog.ProposalHook,
				Name: "existing-hook",
				Files: []catalog.ProposalFile{
					{Path: "hook.toml", Content: b64("description = \"New\"\nevent = \"PreToolUse\"\nenabled = true\n")},
					{Path: "run.sh", Content: b64("#!/bin/sh\necho after\n")},
				},
			},
		},
		{
			ID:         "p-new-hook",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000101,
			Proposal: catalog.NewProposal{
				Key:  "22222222222222222222222222222222",
				Kind: catalog.ProposalHook,
				Name: "brand-new-hook",
				Files: []catalog.ProposalFile{
					{Path: "hook.toml", Content: b64("description = \"Fresh\"\nevent = \"PreToolUse\"\nenabled = true\n")},
				},
			},
		},
		{
			ID:         "p-sym-hook",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000102,
			Proposal: catalog.NewProposal{
				Key:  "33333333333333333333333333333333",
				Kind: catalog.ProposalHook,
				Name: "sym-existing",
				Files: []catalog.ProposalFile{
					{Path: "hook.toml", Content: b64("description = \"Attempt\"\nevent = \"PreToolUse\"\n")},
				},
			},
		},
	}
	rawProps, err := json.Marshal(proposals)
	if err != nil {
		t.Fatalf("marshal proposals: %v", err)
	}
	if wErr := os.WriteFile(filepath.Join(stateDir, hubapi.ProposalsFile), rawProps, 0o600); wErr != nil {
		t.Fatalf("write proposals.json: %v", wErr)
	}

	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	screen, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{Catalog: sampleCatalog()},
		Auth:     &signedIn,
		NowUnix:  1700000200,
	}, "/hooks", "")
	if err != nil {
		t.Fatalf("BuildHubScreen /hooks: %v", err)
	}

	findRow := func(id string) *coreui.ListRow {
		for _, sec := range screen.Sections {
			if sec.ID != "hook-proposals" {
				continue
			}
			for i := range sec.Rows {
				if sec.Rows[i].ID == id {
					return &sec.Rows[i]
				}
			}
		}
		return nil
	}

	editRow := findRow("hook-proposal-p-edit-implicit")
	if editRow == nil {
		t.Fatal("missing row hook-proposal-p-edit-implicit")
	}
	if len(editRow.Badges) == 0 || editRow.Badges[0].Label != "Edit" || editRow.Badges[0].Tone != coreui.ToneWarn {
		t.Fatalf("editRow first badge = %+v, want {Label:Edit Tone:warn}", editRow.Badges)
	}
	if editRow.Details == nil {
		t.Fatal("editRow missing Details")
	}
	hasEditFact := false
	for _, f := range editRow.Details.Facts {
		if f.Key == "Change" && f.Value == "Edit existing hook" {
			hasEditFact = true
		}
	}
	if !hasEditFact {
		t.Fatalf("editRow facts = %+v, want Change=Edit existing hook", editRow.Details.Facts)
	}
	hasDiff := false
	for _, ds := range editRow.Details.Sections {
		if ds.ID == "hook-prop-diff-p-edit-implicit" && len(ds.Diff) > 0 {
			hasDiff = true
		}
	}
	if !hasDiff {
		t.Fatal("editRow missing diff section against live hook")
	}

	newRow := findRow("hook-proposal-p-new-hook")
	if newRow == nil || len(newRow.Badges) == 0 || newRow.Badges[0].Label != "New" || newRow.Badges[0].Tone != coreui.ToneLive {
		t.Fatalf("newRow = %+v, want New badge with ToneLive", newRow)
	}

	symRow := findRow("hook-proposal-p-sym-hook")
	if symRow == nil || len(symRow.Badges) == 0 || symRow.Badges[0].Label != "New" {
		t.Fatalf("symlink hook dir must not be treated as Edit; got %+v", symRow)
	}
}

func TestMachinesUpToDatePillCalmWithFaults(t *testing.T) {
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
	relDir := filepath.Join(stateDir, "releases")
	if mkErr := os.MkdirAll(relDir, 0o700); mkErr != nil {
		t.Fatalf("mkdir releases: %v", mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(relDir, "5.json"), []byte(`{"manifest":"","signature":""}`), 0o600); wErr != nil {
		t.Fatalf("write release 5.json: %v", wErr)
	}

	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	paired, err := wr.Clients.Pair("workstation", "alice", "")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	relNum := uint64(5)
	if _, recErr := wr.Clients.Record(paired.ID, &catalog.Report{
		Release:      &relNum,
		ProblemItems: catalog.LenientProblems{{Kind: catalog.ProblemOther{}, Text: "disk full"}},
	}, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record: %v", recErr)
	}

	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	screen, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{Catalog: sampleCatalog()},
		Auth:     &signedIn,
		NowUnix:  time.Now().Unix(),
	}, "/machines", "")
	if err != nil {
		t.Fatalf("BuildHubScreen /machines: %v", err)
	}

	var clientRow *coreui.ListRow
	for _, sec := range screen.Sections {
		for i := range sec.Rows {
			if sec.Rows[i].ID == paired.ID {
				clientRow = &sec.Rows[i]
			}
		}
	}
	if clientRow == nil {
		t.Fatalf("missing client row for %s", paired.ID)
	}
	if clientRow.StatusTone != coreui.ToneProblem {
		t.Fatalf("clientRow.StatusTone = %q, want %q", clientRow.StatusTone, coreui.ToneProblem)
	}
	if len(clientRow.Badges) < 2 {
		t.Fatalf("clientRow.Badges = %+v, want status + faults badges", clientRow.Badges)
	}
	if !strings.Contains(clientRow.Badges[0].Label, "up to date") {
		t.Fatalf("first badge = %+v, want up to date", clientRow.Badges[0])
	}
	if clientRow.Badges[0].Tone == coreui.ToneProblem {
		t.Fatalf("up to date badge must not be ToneProblem when faults > 0; got %+v", clientRow.Badges[0])
	}
	if clientRow.Badges[1].Label != "1 fault" || clientRow.Badges[1].Tone != coreui.ToneProblem {
		t.Fatalf("second badge = %+v, want {Label:1 fault Tone:problem}", clientRow.Badges[1])
	}
}

func TestMemoryDreamingSummaryShowsLastDreamed(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}

	dreamTOML := "enabled = true\n[scopes]\nmemory = \"on\"\ninstructions = \"suggest\"\nskills = \"off\"\n"
	if wErr := store.WriteFile(knowledge, "mixtape/dream.toml", []byte(dreamTOML)); wErr != nil {
		t.Fatalf("write dream.toml: %v", wErr)
	}

	stateDir := filepath.Join(root, "state")
	if mkErr := os.MkdirAll(stateDir, 0o700); mkErr != nil {
		t.Fatalf("mkdir stateDir: %v", mkErr)
	}
	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	const runAt uint64 = 1776254400 // 2026-04-15T12:00:00Z
	if rErr := wr.DreamRuns.Record(dream.RunReport{
		At:      runAt,
		Agent:   dream.AgentClaudeCode,
		Mode:    dream.ModeDeep,
		Machine: "workstation",
		Summary: "Consolidated 2 notes",
		OK:      true,
	}); rErr != nil {
		t.Fatalf("DreamRuns.Record: %v", rErr)
	}

	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	screen, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{Catalog: sampleCatalog()},
		Auth:     &signedIn,
		NowUnix:  time.Now().Unix(),
	}, "/memory", "")
	if err != nil {
		t.Fatalf("BuildHubScreen /memory: %v", err)
	}

	var dreamSub string
	for _, sec := range screen.Sections {
		if sec.ID == "dreaming" && len(sec.Rows) > 0 {
			dreamSub = sec.Rows[0].Subtitle
		}
	}
	if !strings.Contains(dreamSub, "Last dreamed") || !strings.Contains(dreamSub, "workstation") || !strings.Contains(dreamSub, "Deep") {
		t.Fatalf("dreaming summary subtitle = %q, want Last dreamed date, mode, and machine", dreamSub)
	}
}

func TestSettingsUpdatesVersionComparisonAndSendUpdateParity(t *testing.T) {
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
	if mkErr := os.MkdirAll(stateDir, 0o700); mkErr != nil {
		t.Fatalf("mkdir stateDir: %v", mkErr)
	}
	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}

	sectionByID := func(sc coreui.Screen, id string) coreui.Section {
		for _, sec := range sc.Sections {
			if sec.ID == id {
				return sec
			}
		}
		t.Fatalf("section %q not found", id)
		return coreui.Section{}
	}
	hasAction := func(acts []coreui.Action, id string) (coreui.Action, bool) {
		for _, a := range acts {
			if a.ID == id {
				return a, true
			}
		}
		return coreui.Action{}, false
	}

	// 1. Same or older available version must NEVER render "Update to ..." button,
	//    and Sync & updates must NEVER duplicate Send update.
	for _, tc := range []struct {
		name       string
		hubVer     string
		availVer   string
		wantButton bool
		wantLabel  string
	}{
		{"equal-with-v-prefix", "v0.2.1", "0.2.1", false, ""},
		{"equal-no-prefix", "0.2.1", "v0.2.1", false, ""},
		{"equal-build-meta", "0.2.1+git1234", "0.2.1", false, ""},
		{"older-downgrade", "v0.2.1", "0.2.0", false, ""},
		{"strictly-newer", "v0.2.1", "0.2.2", true, "Update to v0.2.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
			st.HubUpdater = nil
			t.Cleanup(st.Close)

			auth := coreui.AuthState{
				SignedIn:        true,
				SyncState:       coreui.SyncSynced,
				SyncLabel:       "Synced",
				UpdateAvailable: true,
				UpdateVersion:   tc.availVer,
			}
			sc, bErr := ui.BuildHubScreen(ui.HubSource{
				State:      st,
				Snapshot:   &hubapi.Snapshot{Catalog: sampleCatalog()},
				Auth:       &auth,
				HubVersion: tc.hubVer,
				NowUnix:    1776254400,
			}, "/settings", "")
			if bErr != nil {
				t.Fatalf("BuildHubScreen(/settings): %v", bErr)
			}
			syncSec := sectionByID(sc, "sync")
			if _, dup := hasAction(syncSec.Actions, "send_update"); dup {
				t.Fatalf("Sync & updates must not duplicate send_update action: %+v", syncSec.Actions)
			}
			updSec := sectionByID(sc, "updates")
			// Delegation is not active in fresh writer, so Updates offers Send update once.
			if _, okSend := hasAction(updSec.Actions, "send_update"); !okSend {
				t.Fatalf("Updates should offer send_update when delegation is inactive: %+v", updSec.Actions)
			}
			gotAct, gotApply := hasAction(updSec.Actions, "apply_updates")
			if gotApply != tc.wantButton {
				t.Fatalf("apply_updates present = %v, want %v (actions=%+v)", gotApply, tc.wantButton, updSec.Actions)
			}
			if tc.wantButton && gotAct.Label != tc.wantLabel {
				t.Fatalf("apply_updates label = %q, want %q", gotAct.Label, tc.wantLabel)
			}
			if !tc.wantButton && sc.Shell.Auth.UpdateAvailable {
				t.Fatalf("Shell.Auth.UpdateAvailable should be false when already up to date")
			}
		})
	}

	// 2. Live HubUpdater with HubUpdateUpToDate must hide Update button even when
	//    HubUpdater.Status().LatestVersion is populated (e.g., "0.2.1" == "v0.2.1").
	t.Run("hub-updater-up-to-date-hides-button", func(t *testing.T) {
		relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/releases/latest" {
				http.Redirect(w, r, "/releases/tag/v0.2.1", http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer relSrv.Close()
		src, pErr := webauth.ParseReleaseOverride(relSrv.URL+"/releases/latest", true)
		if pErr != nil {
			t.Fatalf("ParseReleaseOverride: %v", pErr)
		}
		upd := webauth.NewHubUpdater(webauth.HubUpdaterConfig{
			CurrentVersion: "v0.2.1",
			HostTarget:     "linux-amd64",
			StateDir:       stateDir,
			Source:         src,
		})
		ust := upd.CheckLatest(context.Background(), false)
		if ust.State != webauth.HubUpdateUpToDate || ust.LatestVersion == nil || *ust.LatestVersion != "0.2.1" {
			t.Fatalf("unexpected HubUpdater status: %+v", ust)
		}

		st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
		st.HubUpdater = upd
		t.Cleanup(st.Close)

		sc, bErr := ui.BuildHubScreen(ui.HubSource{
			State:      st,
			Snapshot:   &hubapi.Snapshot{Catalog: sampleCatalog()},
			HubVersion: "v0.2.1",
			NowUnix:    1776254400,
		}, "/settings", "")
		if bErr != nil {
			t.Fatalf("BuildHubScreen(/settings): %v", bErr)
		}
		updSec := sectionByID(sc, "updates")
		if _, gotApply := hasAction(updSec.Actions, "apply_updates"); gotApply {
			t.Fatalf("apply_updates must be hidden when HubUpdater reports up_to_date: %+v", updSec.Actions)
		}
		if !strings.Contains(updSec.Description, "Up to date") {
			t.Fatalf("Updates description = %q, want Up to date", updSec.Description)
		}
	})

	// 3. Live HubUpdater with HubUpdateAvailable (v0.2.2 > v0.2.1) shows "Update to v0.2.2".
	t.Run("hub-updater-available-shows-button", func(t *testing.T) {
		relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/releases/latest" {
				http.Redirect(w, r, "/releases/tag/v0.2.2", http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer relSrv.Close()
		src, pErr := webauth.ParseReleaseOverride(relSrv.URL+"/releases/latest", true)
		if pErr != nil {
			t.Fatalf("ParseReleaseOverride: %v", pErr)
		}
		upd := webauth.NewHubUpdater(webauth.HubUpdaterConfig{
			CurrentVersion: "v0.2.1",
			HostTarget:     "linux-amd64",
			StateDir:       stateDir,
			Source:         src,
		})
		ust := upd.CheckLatest(context.Background(), false)
		if ust.State != webauth.HubUpdateAvailable || ust.LatestVersion == nil || *ust.LatestVersion != "0.2.2" {
			t.Fatalf("unexpected HubUpdater status: %+v", ust)
		}

		st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
		st.HubUpdater = upd
		t.Cleanup(st.Close)

		sc, bErr := ui.BuildHubScreen(ui.HubSource{
			State:      st,
			Snapshot:   &hubapi.Snapshot{Catalog: sampleCatalog()},
			HubVersion: "v0.2.1",
			NowUnix:    1776254400,
		}, "/settings", "")
		if bErr != nil {
			t.Fatalf("BuildHubScreen(/settings): %v", bErr)
		}
		updSec := sectionByID(sc, "updates")
		gotAct, gotApply := hasAction(updSec.Actions, "apply_updates")
		if !gotApply || gotAct.Label != "Update to v0.2.2" {
			t.Fatalf("apply_updates = (%v, %q), want (true, Update to v0.2.2)", gotApply, gotAct.Label)
		}
		if !strings.Contains(updSec.Description, "v0.2.2 available") {
			t.Fatalf("Updates description = %q, want v0.2.2 available", updSec.Description)
		}
	})

	// 4. Non-Settings screens (e.g. Home "/") must also clear stale Shell.Auth.UpdateAvailable
	//    when Hub is already on the latest version or HubUpdater reports up_to_date.
	t.Run("non-settings-clears-stale-shell-update-badge", func(t *testing.T) {
		st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
		st.HubUpdater = nil
		t.Cleanup(st.Close)

		staleAuth := coreui.AuthState{
			SignedIn:        true,
			SyncState:       coreui.SyncSynced,
			SyncLabel:       "Synced",
			UpdateAvailable: true,
			UpdateVersion:   "0.2.1",
		}
		for _, route := range []string{"/", "/skills"} {
			sc, bErr := ui.BuildHubScreen(ui.HubSource{
				State:      st,
				Snapshot:   &hubapi.Snapshot{Catalog: sampleCatalog()},
				Auth:       &staleAuth,
				HubVersion: "v0.2.1",
				NowUnix:    1776254400,
			}, route, "")
			if bErr != nil {
				t.Fatalf("BuildHubScreen(%s): %v", route, bErr)
			}
			if sc.Shell.Auth.UpdateAvailable || sc.Shell.Auth.UpdateVersion != "" {
				t.Fatalf("%s kept stale update badge: UpdateAvailable=%v UpdateVersion=%q", route, sc.Shell.Auth.UpdateAvailable, sc.Shell.Auth.UpdateVersion)
			}
		}

		// Also verify BuildAuthState + BuildHubScreen("/") with live HubUpdater in up_to_date.
		relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/releases/latest" {
				http.Redirect(w, r, "/releases/tag/v0.2.1", http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer relSrv.Close()
		src, pErr := webauth.ParseReleaseOverride(relSrv.URL+"/releases/latest", true)
		if pErr != nil {
			t.Fatalf("ParseReleaseOverride: %v", pErr)
		}
		upd := webauth.NewHubUpdater(webauth.HubUpdaterConfig{
			CurrentVersion: "v0.2.1",
			HostTarget:     "linux-amd64",
			StateDir:       stateDir,
			Source:         src,
		})
		upd.CheckLatest(context.Background(), false)
		st.HubUpdater = upd

		authState := ui.BuildAuthState(st, "", 1776254400)
		if authState.UpdateAvailable || authState.UpdateVersion != "" {
			t.Fatalf("BuildAuthState reported bogus update: %+v", authState)
		}
		home, bErr := ui.BuildHubScreen(ui.HubSource{
			State:      st,
			Snapshot:   &hubapi.Snapshot{Catalog: sampleCatalog()},
			HubVersion: "v0.2.1",
			NowUnix:    1776254400,
		}, "/", "")
		if bErr != nil {
			t.Fatalf("BuildHubScreen(/): %v", bErr)
		}
		if home.Shell.Auth.UpdateAvailable || home.Shell.Auth.UpdateVersion != "" {
			t.Fatalf("Home screen reported bogus update: %+v", home.Shell.Auth)
		}
	})
}

func TestSharedProjectionsNavAndHookProposals(t *testing.T) {
	// 1. ProjectNav canonical order, dividers, Board-only badge, and ArtifactsActive gating.
	nav := ui.ProjectNav(ui.NavProjectionInput{
		ActiveRoute:  "/hooks",
		Scope:        "my-proj",
		BoardEnabled: true,
		BoardNeeds:   3,
		CookiesOn:    true,
		ArtifactsOn:  true,
	})
	wantIDs := []string{"board", "skills", "instructions", "memory", "hooks", "mcp", "cookies", "machines", "agents", "artifacts"}
	if len(nav) != len(wantIDs) {
		t.Fatalf("ProjectNav len = %d, want %d (%+v)", len(nav), len(wantIDs), nav)
	}
	for i, id := range wantIDs {
		if nav[i].ID != id {
			t.Fatalf("nav[%d].ID = %q, want %q", i, nav[i].ID, id)
		}
		if id == "board" {
			if nav[i].Count != 3 || nav[i].BadgeTone != coreui.ToneWarn {
				t.Fatalf("board nav badge = (%d, %q), want (3, warn)", nav[i].Count, nav[i].BadgeTone)
			}
		} else if nav[i].Count != 0 {
			t.Fatalf("non-board nav %q must have 0 count, got %d", id, nav[i].Count)
		}
	}
	if !nav[1].Sep || !nav[7].Sep {
		t.Fatalf("expected Sep on skills (1) and machines (7), got %+v", nav)
	}
	if nav[1].Route != "/skills?scope=my-proj" || nav[4].Route != "/hooks" || !nav[4].Active {
		t.Fatalf("unexpected scope carry / active state: skills=%+v hooks=%+v", nav[1], nav[4])
	}

	// 2. DedupePendingProposals collapses identical retries newest-first.
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	oldP := hubapi.StoredProposal{
		ID:         "old",
		Machine:    "box",
		State:      catalog.ProposalWaiting,
		ReceivedAt: 100,
		Proposal: catalog.NewProposal{
			Kind:  catalog.ProposalHook,
			Name:  "lint",
			Files: []catalog.ProposalFile{{Path: "run.sh", Content: b64("echo hi\n")}},
		},
	}
	newP := oldP
	newP.ID = "new"
	newP.ReceivedAt = 200
	deduped := ui.DedupePendingProposals([]hubapi.StoredProposal{oldP, newP})
	if len(deduped) != 1 || deduped[0].ID != "new" {
		t.Fatalf("DedupePendingProposals = %+v, want single newest entry", deduped)
	}

	// 3. ProjectSettingsUpdates normalizes versions and blocks equal/downgrade updates.
	upd := ui.ProjectSettingsUpdates(ui.SettingsUpdatesInput{
		HubVersion:                  "v0.2.2",
		FallbackAuthUpdateAvailable: true,
		FallbackAuthUpdateVersion:   "0.2.2",
	})
	if upd.HubUpdateAvailable || upd.HubUpdateVersion != "" {
		t.Fatalf("equal version must not report HubUpdateAvailable: %+v", upd)
	}
	updNewer := ui.ProjectSettingsUpdates(ui.SettingsUpdatesInput{
		HubVersion:                  "v0.2.2",
		FallbackAuthUpdateAvailable: true,
		FallbackAuthUpdateVersion:   "0.2.3",
	})
	if !updNewer.HubUpdateAvailable || updNewer.HubUpdateVersion != "v0.2.3" || updNewer.HubUpdateActionLabel != "Update to v0.2.3" {
		t.Fatalf("newer version projection mismatch: %+v", updNewer)
	}
}

func TestProjectCookiesSharedProjection(t *testing.T) {
	idx := cookies.NewCookieIndex()
	chrom := cookies.BrowserChromium
	port := uint16(9223)
	idx.Machines["m-src"] = cookies.MachineState{
		Role:     cookies.RoleSource,
		Consent:  cookies.Consent{Source: true},
		Browser:  &chrom,
		Browsers: []cookies.Browser{cookies.BrowserChromium, cookies.BrowserFirefox},
	}
	idx.Machines["m-sink-1"] = cookies.MachineState{
		Role: cookies.RoleSink,
		Sink: &cookies.SinkStatus{Open: false, CDPPort: &port},
	}
	idx.Machines["m-sink-2"] = cookies.MachineState{
		Role: cookies.RoleSink,
		Sink: &cookies.SinkStatus{Open: false, CDPPort: &port},
	}
	idx.Policy.Rules = []cookies.Rule{
		{Pattern: "example.com", Verdict: cookies.VerdictKeep},
		{Pattern: "blocked.example", Verdict: cookies.VerdictRevoke},
	}
	idx.Domains["example.com"] = cookies.DomainEntry{
		Source:  "m-src",
		Updated: 1700000000,
		Cookies: []cookies.CookieMeta{{Name: "sid", Path: "/"}},
	}

	clients := []hubapi.Client{
		{ID: "m-src", Machine: "laptop", User: "dev"},
		{ID: "m-sink-1", Machine: "box-a", User: "dev"},
		{ID: "m-sink-2", Machine: "box-b", User: "dev"},
	}

	proj := ui.ProjectCookies(ui.CookiesProjectionInput{
		Index:   idx,
		HubHost: "localhost",
		Clients: clients,
		NowUnix: 1700000120,
	})
	if proj.KeptCount != 1 || proj.RevokedCount != 1 || proj.AllCount != 2 || proj.CookiesKept != 1 {
		t.Fatalf("unexpected counts: %+v", proj)
	}
	if proj.Totals != "1 domain · 1 cookie" {
		t.Fatalf("Totals = %q, want %q", proj.Totals, "1 domain · 1 cookie")
	}
	if proj.EffectiveShow != "kept" || len(proj.Domains) != 1 || proj.Domains[0].Domain != "example.com" {
		t.Fatalf("unexpected default show/domains: show=%q domains=%+v", proj.EffectiveShow, proj.Domains)
	}
	// Shared sink hint consolidation across box-a and box-b.
	if len(proj.SharedHints) != 1 || !strings.Contains(proj.SharedHints[0].Text, "box-a, box-b") {
		t.Fatalf("expected consolidated SharedHints for box-a, box-b; got %+v", proj.SharedHints)
	}
	if len(proj.Machines) != 3 || proj.Machines[0].SelectedBrowser != "chromium" || len(proj.Machines[0].Browsers) != 3 {
		t.Fatalf("unexpected source machine projection: %+v", proj.Machines)
	}

	// Cookie-name search matches "sid" on example.com.
	projSearch := ui.ProjectCookies(ui.CookiesProjectionInput{
		Index:   idx,
		HubHost: "localhost",
		Clients: clients,
		Query:   "sid",
		Show:    "all",
		NowUnix: 1700000120,
	})
	if len(projSearch.Domains) != 1 || projSearch.Domains[0].Domain != "example.com" {
		t.Fatalf("cookie-name search failed: %+v", projSearch.Domains)
	}
}

func TestBuildAuthStateSyncAttentionAndHomeUnsentCount(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}
	const origin = "https://hub.example.test"
	stateDir := filepath.Join(root, "state")
	wr, err := hubapi.OpenWriter(origin, stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	state := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"laptop"}, wr)
	t.Cleanup(state.Close)

	pk, err := webauth.NewTestPasskey(7, webauth.TestPasskeyES256, origin)
	if err != nil {
		t.Fatalf("NewTestPasskey: %v", err)
	}
	opts, enrolState, err := wr.Signer.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol: %v", err)
	}
	waOpts := &webauth.CreationChallengeResponse{
		PublicKey: webauth.PublicKeyCredentialCreationOptions{
			Challenge: opts.PublicKey.Challenge,
		},
	}
	regCred, err := pk.Register(waOpts)
	if err != nil {
		t.Fatalf("pk.Register: %v", err)
	}
	enrolKey, err := wr.Signer.FinishEnrol(signer.RegisterPublicKeyCredential{
		ID:    regCred.ID,
		RawID: regCred.RawID,
		Type:  regCred.Type,
		Response: signer.AuthenticatorAttestationResp{
			AttestationObject: regCred.Response.AttestationObject,
			ClientDataJSON:    regCred.Response.ClientDataJSON,
		},
	}, enrolState, "test-key", "")
	if err != nil {
		t.Fatalf("FinishEnrol: %v", err)
	}
	sessTok := wr.Auth.SignIn(enrolKey.ID, "")
	sessKey := webauth.SHA256Hex(sessTok.Expose())
	now := time.Now().Unix()

	// 1. Paused sync + UnsentCount passed via HubSource renders exact paused-sync copy on Home.
	if pErr := wr.Delegation.Pause(); pErr != nil {
		t.Fatalf("Delegation.Pause: %v", pErr)
	}
	scr, err := ui.BuildHubScreen(ui.HubSource{
		State:       state,
		SessionKey:  sessKey,
		NowUnix:     now,
		UnsentCount: 3,
	}, "/", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/): %v", err)
	}
	foundPaused := false
	for _, sec := range scr.Sections {
		if sec.ID == "to-review" {
			for _, row := range sec.Rows {
				if strings.HasPrefix(row.ID, "sync-notice-") && strings.Contains(row.Subtitle, "3 changes aren't on your machines yet.") {
					foundPaused = true
				}
			}
		}
	}
	if !foundPaused {
		t.Fatalf("expected paused-sync notice with 3 unsent changes on Home, got sections=%+v", scr.Sections)
	}

	// 2. Active delegation + AutoReleaseFailed sets SyncAttention in BuildAuthState (matching Web Hub SyncStateHeld).
	nowU64 := uint64(max(now, 1)) // #nosec G115 -- non-negative unix timestamp
	cid, chal, _, err := wr.Delegation.StartCeremony(wr.Origin, sessKey, nowU64, nil)
	if err != nil {
		t.Fatalf("StartCeremony: %v", err)
	}
	assertCred, err := pk.AssertChallenge(chal[:])
	if err != nil {
		t.Fatalf("AssertChallenge: %v", err)
	}
	res, err := wr.Delegation.FinishCeremony(cid, sessKey, mcrypto.Assertion{
		CredentialID:      assertCred.ID,
		AuthenticatorData: assertCred.Response.AuthenticatorData,
		ClientDataJSON:    assertCred.Response.ClientDataJSON,
		Signature:         assertCred.Response.Signature,
	}, wr.Origin, wr.Signer, nowU64, true)
	if err != nil || !res.Activated {
		t.Fatalf("FinishCeremony: activated=%v err=%v", res.Activated, err)
	}

	// Commit a synthetic secret into mcp.toml so TryAutoRelease records AutoReleaseFailed.
	fakeKey := "sk-ant-" + "api03-" + strings.Repeat("A", 64) // pre-commit:allow-secret (synthetic test key)
	badMCP := "[servers.bad]\nkind = \"remote\"\nurl = \"https://mcp.example.test\"\n[servers.bad.env]\nAPI_KEY = \"" + fakeKey + "\"\n"
	if wErr := os.WriteFile(filepath.Join(state.Sources.Knowledge, "mcp.toml"), []byte(badMCP), 0o600); wErr != nil {
		t.Fatalf("write bad mcp.toml: %v", wErr)
	}
	kRepo, rErr := git.Open(state.Sources.Knowledge)
	if rErr != nil {
		t.Fatalf("git.Open: %v", rErr)
	}
	if _, cErr := kRepo.CommitPaths([]string{"mcp.toml"}, "Seed blocked mcp.toml", ""); cErr != nil {
		t.Fatalf("CommitPaths: %v", cErr)
	}
	if cErr := kRepo.Close(); cErr != nil {
		t.Fatalf("repo.Close: %v", cErr)
	}
	out := hubapi.TryAutoRelease(context.Background(), state)
	if out.Status != hubapi.AutoReleaseFailed {
		t.Fatalf("expected AutoReleaseFailed, got %+v", out)
	}

	auth := ui.BuildAuthState(state, sessKey, now)
	if auth.SyncState != coreui.SyncAttention {
		t.Fatalf("BuildAuthState with active delegation + AutoReleaseFailed = %q, want %q", auth.SyncState, coreui.SyncAttention)
	}
}

func TestDedupePendingProposalsSupersedesInterimDrafts(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	kn := hubapi.KnowledgeEditTarget()
	pub := hubapi.PublicSkillsEditTarget()

	// 1. Legacy stacked hook drafts v1 -> v2 -> v3 from machine-a collapse to newest v3;
	//    machine-b's draft for the same hook stays separate.
	mkHook := func(id, machine string, at uint64, body string) hubapi.StoredProposal {
		return hubapi.StoredProposal{
			ID:            id,
			ClientID:      hubapi.AgentClientPrefix + machine,
			Machine:       machine,
			ReceivedAt:    at,
			State:         catalog.ProposalWaiting,
			AgentProposed: true,
			Proposal: catalog.NewProposal{
				Key:  "k-" + id,
				Kind: catalog.ProposalHook,
				Name: "coord-guard",
				Files: []catalog.ProposalFile{
					{Path: "hook.toml", Content: b64("description = \"guard\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n")},
					{Path: "run.sh", Content: b64(body), Executable: true},
				},
			},
		}
	}
	v1 := mkHook("p-v1", "machine-a", 100, "echo v1\n")
	v2 := mkHook("p-v2", "machine-a", 200, "echo v2\n")
	v3 := mkHook("p-v3", "machine-a", 300, "echo v3\n")
	otherMachine := mkHook("p-b1", "machine-b", 250, "echo b1\n")

	deduped := ui.DedupePendingProposals([]hubapi.StoredProposal{v1, otherMachine, v3, v2})
	if len(deduped) != 2 {
		t.Fatalf("DedupePendingProposals hooks = %d, want 2 (v3 + otherMachine): %+v", len(deduped), deduped)
	}
	if deduped[0].ID != "p-v3" || deduped[1].ID != "p-b1" {
		t.Fatalf("unexpected dedupe order/ids: %q, %q", deduped[0].ID, deduped[1].ID)
	}

	// Deterministic tiebreak by ID descending when ReceivedAt is identical.
	tieA := mkHook("p-tie-a", "machine-a", 500, "echo a\n")
	tieB := mkHook("p-tie-z", "machine-a", 500, "echo z\n")
	tied := ui.DedupePendingProposals([]hubapi.StoredProposal{tieA, tieB})
	if len(tied) != 1 || tied[0].ID != "p-tie-z" {
		t.Fatalf("tiebreak = %+v, want single p-tie-z", tied)
	}

	// Home notice reports strictly 1 hook proposal for stacked machine-a drafts.
	notices := ui.ProjectProposalHomeNotices([]hubapi.StoredProposal{v1, v2, v3})
	if len(notices) != 1 || !strings.Contains(notices[0].Text, "Hook proposal coord-guard from machine-a waits for approval") {
		t.Fatalf("ProjectProposalHomeNotices = %+v, want single hook proposal notice", notices)
	}

	// 2. Non-hook edit proposals: same machine + same target path collapses to newest;
	//    different EditTarget or different file stays separate.
	mkEdit := func(id, machine string, at uint64, target *hubapi.EditTargetRepo, filePath, content string) hubapi.StoredProposal {
		return hubapi.StoredProposal{
			ID:            id,
			ClientID:      hubapi.AgentClientPrefix + machine,
			Machine:       machine,
			ReceivedAt:    at,
			State:         catalog.ProposalWaiting,
			AgentProposed: true,
			EditTarget:    target,
			Proposal: catalog.NewProposal{
				Key:   "k-" + id,
				Kind:  catalog.ProposalEdit,
				Name:  "Edit " + id,
				Files: []catalog.ProposalFile{{Path: filePath, Content: b64(content)}},
			},
		}
	}
	e1 := mkEdit("e1", "machine-a", 100, &kn, "memory/prefs.md", "# v1\n")
	e2 := mkEdit("e2", "machine-a", 200, nil, "memory/prefs.md", "# v2\n")
	eOtherFile := mkEdit("e3", "machine-a", 150, &kn, "memory/other.md", "# other\n")
	eSkillKn := mkEdit("e4", "machine-a", 160, &kn, "skills/deploy/SKILL.md", "# kn\n")
	eSkillPub := mkEdit("e5", "machine-a", 170, &pub, "skills/deploy/SKILL.md", "# pub\n")

	dedupedEdits := ui.DedupePendingProposals([]hubapi.StoredProposal{e1, e2, eOtherFile, eSkillKn, eSkillPub})
	if len(dedupedEdits) != 4 {
		t.Fatalf("DedupePendingProposals edits = %d, want 4 (e2, eOtherFile, eSkillKn, eSkillPub)", len(dedupedEdits))
	}
	if dedupedEdits[0].ID != "e2" {
		t.Fatalf("expected newest memory/prefs.md edit e2 first, got %q", dedupedEdits[0].ID)
	}
}

func TestSettingsDreamingControlsFirstAndCollapsiblePastDreams(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}
	dreamTOML := "enabled = true\n[scopes]\nmemory = \"on\"\ninstructions = \"on\"\nskills = \"suggest\"\n"
	if wErr := store.WriteFile(knowledge, "mixtape/dream.toml", []byte(dreamTOML)); wErr != nil {
		t.Fatalf("write dream.toml: %v", wErr)
	}
	stateDir := filepath.Join(root, "state")
	if mkErr := os.MkdirAll(stateDir, 0o700); mkErr != nil {
		t.Fatalf("mkdir stateDir: %v", mkErr)
	}
	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if rErr := wr.DreamRuns.Record(dream.RunReport{
		At:      1776254400,
		Agent:   dream.AgentClaudeCode,
		Mode:    dream.ModeLight,
		Machine: "workstation",
		Summary: "- **Mode & scopes:** Light · Memory=On, __Instructions=On__ (machine `workstation`, UTC `2026-12-20`)",
		OK:      true,
	}); rErr != nil {
		t.Fatalf("DreamRuns.Record: %v", rErr)
	}

	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	screen, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{Catalog: sampleCatalog()},
		Auth:     &signedIn,
		NowUnix:  time.Now().Unix(),
	}, "/settings", "")
	if err != nil {
		t.Fatalf("BuildHubScreen /settings: %v", err)
	}

	var dreamSec *coreui.Section
	for i := range screen.Sections {
		if screen.Sections[i].ID == "dreaming" {
			dreamSec = &screen.Sections[i]
			break
		}
	}
	if dreamSec == nil {
		t.Fatalf("dreaming section not found in /settings")
	}
	if !dreamSec.FormFirst {
		t.Fatalf("dreaming section must set FormFirst=true so controls render before Past Dreams")
	}
	if dreamSec.RowsCollapsibleTitle != "Past Dreams" {
		t.Fatalf("dreaming section RowsCollapsibleTitle = %q, want %q", dreamSec.RowsCollapsibleTitle, "Past Dreams")
	}
	if !dreamSec.RowsDefaultCollapsed {
		t.Fatalf("dreaming section RowsDefaultCollapsed = false, want true")
	}
	if len(dreamSec.Rows) != 1 {
		t.Fatalf("dreaming section rows = %d, want 1", len(dreamSec.Rows))
	}
	gotSub := dreamSec.Rows[0].Subtitle
	wantSub := "Mode & scopes: Light · Memory=On, Instructions=On (machine workstation, UTC 2026-12-20)"
	if gotSub != wantSub {
		t.Fatalf("dreaming run subtitle = %q, want %q", gotSub, wantSub)
	}
	if strings.Contains(gotSub, "**") || strings.Contains(gotSub, "__") || strings.Contains(gotSub, "`") || strings.HasPrefix(gotSub, "- ") {
		t.Fatalf("dreaming run subtitle still contains raw markdown: %q", gotSub)
	}
}

type uiTestTunnelManager struct {
	st hubapi.TunnelStatus
}

func (m *uiTestTunnelManager) Status() hubapi.TunnelStatus { return m.st }
func (m *uiTestTunnelManager) Apply(_ context.Context, _ hubapi.TunnelApplyRequest, tokenBytes []byte) (hubapi.TunnelApplyResult, error) {
	clear(tokenBytes)
	return hubapi.TunnelApplyResult{Status: m.st}, nil
}
func (m *uiTestTunnelManager) Disconnect(_ context.Context) error { return nil }

func TestBuildSettingsRemoteAccessAndRecovery(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(knowledge, 0o700); err != nil {
		t.Fatalf("mkdir knowledge: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	st.PasskeyOnly = true
	st.WithTunnelManager(&uiTestTunnelManager{
		st: hubapi.TunnelStatus{
			Enabled:          true,
			Provider:         "relay",
			State:            "reconnecting",
			PublicURL:        "https://hub.example.test",
			RelayURL:         "https://relay.example.test",
			Subdomain:        "alice",
			HasToken:         true,
			CloudflaredFound: true,
		},
	})
	codes, err := signer.GenerateRecoveryCodes(stateDir)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	defer signer.WipeRecoveryCodes(codes)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	scr, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{Catalog: sampleCatalog()},
		Auth:     &signedIn,
		NowUnix:  time.Now().Unix(),
	}, "/settings", "")
	if err != nil {
		t.Fatalf("BuildHubScreen /settings: %v", err)
	}

	var tunnelSec, recSec *coreui.Section
	for i := range scr.Sections {
		switch scr.Sections[i].ID {
		case "tunnel":
			tunnelSec = &scr.Sections[i]
		case "recovery-codes":
			recSec = &scr.Sections[i]
		}
	}
	if tunnelSec == nil || tunnelSec.Form == nil {
		t.Fatalf("missing tunnel section/form: %+v", tunnelSec)
	}
	if tunnelSec.Description != "Reconnecting" {
		t.Fatalf("tunnel Description = %q, want Reconnecting", tunnelSec.Description)
	}
	if tunnelSec.Form.Action.ID != "tunnel_apply" {
		t.Fatalf("tunnel form action = %q, want tunnel_apply", tunnelSec.Form.Action.ID)
	}
	var foundPairUnlock bool
	for _, a := range tunnelSec.Actions {
		if a.ID == "pair_code_create" && a.RequiresEditUnlock {
			foundPairUnlock = true
		}
	}
	if !foundPairUnlock {
		t.Fatalf("tunnel actions missing pair_code_create with RequiresEditUnlock=true: %+v", tunnelSec.Actions)
	}
	if recSec == nil || recSec.Description != "6 of 6 codes remaining" {
		t.Fatalf("recovery-codes section = %+v, want 6 of 6 codes remaining", recSec)
	}
	if len(recSec.Actions) != 2 || recSec.Actions[0].Kind != coreui.ActionOpenExternal || recSec.Actions[0].Target != "https://hub.example.test/settings#recovery-codes" || recSec.Actions[1].ID != "recovery_revoke" {
		t.Fatalf("recovery-codes actions = %+v, want ActionOpenExternal + in-app recovery_revoke", recSec.Actions)
	}

	// Localhost Hub must hand off tunnel migration to browser so one-time setup_link is never dropped.
	wrLocal, err := hubapi.OpenWriter("http://localhost:8787", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter localhost: %v", err)
	}
	stLocal := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wrLocal)
	t.Cleanup(stLocal.Close)
	stLocal.PasskeyOnly = true
	stLocal.WithTunnelManager(&uiTestTunnelManager{
		st: hubapi.TunnelStatus{State: "stopped", CloudflaredFound: true},
	})
	scrLocal, err := ui.BuildHubScreen(ui.HubSource{
		State:    stLocal,
		Snapshot: &hubapi.Snapshot{Catalog: sampleCatalog()},
		Auth:     &signedIn,
		NowUnix:  time.Now().Unix(),
	}, "/settings", "")
	if err != nil {
		t.Fatalf("BuildHubScreen localhost /settings: %v", err)
	}
	var localTun *coreui.Section
	for i := range scrLocal.Sections {
		if scrLocal.Sections[i].ID == "tunnel" {
			localTun = &scrLocal.Sections[i]
			break
		}
	}
	if localTun == nil || localTun.Form != nil {
		t.Fatalf("localhost tunnel section must have nil Form, got %+v", localTun)
	}
	if len(localTun.Actions) == 0 || localTun.Actions[0].Kind != coreui.ActionOpenExternal || localTun.Actions[0].Target != "http://localhost:8787/settings#remote-access" {
		t.Fatalf("localhost tunnel actions = %+v, want ActionOpenExternal -> http://localhost:8787/settings#remote-access", localTun.Actions)
	}
}

func TestMemoryGlobalScopeFilteringCountLabelAndPickerSiblingPreservation(t *testing.T) {
	projSlug := kernel.Slug("sample-proj")
	cat := &catalog.StoreCatalog{
		Memory: []catalog.MemoryPage{
			{
				Name:        "global-shared",
				File:        "memory/global-shared.md",
				Description: "Global shared note",
				Scope:       kernel.GlobalScope(),
				Kind:        catalog.MemoryKindUser{},
			},
			{
				Name:        "global-host",
				File:        "memory/global-host.md",
				Description: "Host-specific global note",
				Scope:       kernel.GlobalScope(),
				Host:        "node1",
				Kind:        catalog.MemoryKindFeedback{},
			},
			{
				Name:        "proj-only",
				File:        "memory/projects/sample-proj/proj-only.md",
				Description: "Project-scoped note",
				Scope:       kernel.ProjectScope(projSlug),
				Kind:        catalog.MemoryKindProject{},
			},
		},
		Workspaces: []coreagents.WorkspaceView{
			{
				Config: coreagents.WorkspaceConfig{
					Slug:        kernel.Slug("helper"),
					DisplayName: "Helper",
				},
				Memory: []coreagents.WorkspaceFile{
					{Name: "notes.md", RelPath: "memory/notes.md", Body: kernel.NewUntrusted(kernel.Markdown("# Helper Note"))},
				},
			},
		},
	}
	src := ui.LocalSource{
		Catalog:     cat,
		MachineName: "node1",
		Projects:    []catalog.ProjectView{{Project: projSlug}},
		NowUnix:     1700000000,
	}

	// 1. Global scope excludes project-scoped notes and CountLabel reflects only global notes (2, not 3).
	globalScr, err := ui.BuildLocalScreen(src, "/memory", "")
	if err != nil {
		t.Fatalf("BuildLocalScreen(/memory): %v", err)
	}
	if globalScr.CountLabel != "2 notes" {
		t.Fatalf("global /memory CountLabel = %q, want %q", globalScr.CountLabel, "2 notes")
	}
	var memSec *coreui.Section
	for i := range globalScr.Sections {
		if globalScr.Sections[i].ID == "memory-list" {
			memSec = &globalScr.Sections[i]
			break
		}
	}
	if memSec == nil || len(memSec.Rows) != 2 {
		t.Fatalf("global /memory rows = %+v, want 2 global notes only", memSec)
	}
	for _, r := range memSec.Rows {
		if r.Title == "proj-only" {
			t.Fatalf("project-scoped note leaked into global /memory")
		}
	}

	// 2. Project scope shows only project notes, hides Host picker, and updates CountLabel.
	projScr, err := ui.BuildLocalScreen(src, "/memory?scope=sample-proj&kind=project&q=proj", "")
	if err != nil {
		t.Fatalf("BuildLocalScreen(/memory?scope=sample-proj): %v", err)
	}
	if projScr.CountLabel != "1 note" {
		t.Fatalf("project /memory CountLabel = %q, want %q", projScr.CountLabel, "1 note")
	}
	if projScr.ScopePicker == nil || projScr.ScopePicker.Selected != "sample-proj" {
		t.Fatalf("project ScopePicker = %+v, want Selected=sample-proj", projScr.ScopePicker)
	}
	if projScr.MachinePicker != nil {
		t.Fatalf("project /memory must omit Host picker, got %+v", projScr.MachinePicker)
	}
	if projScr.ScopePicker.Route != "/memory?kind=project&q=proj" {
		t.Fatalf("project ScopePicker.Route = %q, want /memory?kind=project&q=proj", projScr.ScopePicker.Route)
	}

	// 3. Global Memory pickers preserve kind/q on Host picker while ScopePicker omits host.
	hostScr, err := ui.BuildLocalScreen(src, "/memory?host=shared&kind=user&q=global", "")
	if err != nil {
		t.Fatalf("BuildLocalScreen(/memory?host=shared&kind=user&q=global): %v", err)
	}
	if hostScr.ScopePicker == nil || hostScr.ScopePicker.Route != "/memory?kind=user&q=global" {
		t.Fatalf("memory ScopePicker.Route = %+v, want /memory?kind=user&q=global (host omitted)", hostScr.ScopePicker)
	}
	if hostScr.MachinePicker == nil || hostScr.MachinePicker.Route != "/memory?kind=user&q=global" {
		t.Fatalf("memory Host picker Route = %+v, want /memory?kind=user&q=global", hostScr.MachinePicker)
	}

	// 4. Agent scope updates CountLabel to workspace memory count (1 note).
	agentScr, err := ui.BuildLocalScreen(src, "/memory?scope=agent%3Ahelper", "")
	if err != nil {
		t.Fatalf("BuildLocalScreen(/memory?scope=agent:helper): %v", err)
	}
	if agentScr.CountLabel != "1 note" {
		t.Fatalf("agent /memory CountLabel = %q, want %q", agentScr.CountLabel, "1 note")
	}

	// 5. Skills & Instructions pickers preserve sibling query params (machine <-> scope, q, attention).
	skScr, err := ui.BuildLocalScreen(src, "/skills?scope=sample-proj&machine=node1&q=foo&attention=1", "")
	if err != nil {
		t.Fatalf("BuildLocalScreen(/skills): %v", err)
	}
	if skScr.ScopePicker == nil || skScr.ScopePicker.Route != "/skills?attention=1&machine=node1&q=foo" {
		t.Fatalf("skills ScopePicker.Route = %+v, want /skills?attention=1&machine=node1&q=foo", skScr.ScopePicker)
	}
	if skScr.MachinePicker == nil || skScr.MachinePicker.Route != "/skills?attention=1&q=foo&scope=sample-proj" {
		t.Fatalf("skills MachinePicker.Route = %+v, want /skills?attention=1&q=foo&scope=sample-proj", skScr.MachinePicker)
	}

	instScr, err := ui.BuildLocalScreen(src, "/instructions?scope=sample-proj&machine=node1&q=bar", "")
	if err != nil {
		t.Fatalf("BuildLocalScreen(/instructions): %v", err)
	}
	if instScr.ScopePicker == nil || instScr.ScopePicker.Route != "/instructions?machine=node1&q=bar" {
		t.Fatalf("instructions ScopePicker.Route = %+v, want /instructions?machine=node1&q=bar", instScr.ScopePicker)
	}
	if instScr.MachinePicker == nil || instScr.MachinePicker.Route != "/instructions?q=bar&scope=sample-proj" {
		t.Fatalf("instructions MachinePicker.Route = %+v, want /instructions?q=bar&scope=sample-proj", instScr.MachinePicker)
	}
}
