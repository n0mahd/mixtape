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
