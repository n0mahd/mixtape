//go:build unix

package webviews

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	testHexBase       = "/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testHubOrigin     = "https://hub.example.test"
	testArtifactOrig  = "http://127.0.0.1:45678"
	testStatusOnline  = "Synced 2m ago · Hub reachable"
	testStatusOffline = "Offline · showing last synced snapshot"
)

func TestRouteAndHubURLValidation(t *testing.T) {
	t.Run("base empty preserves Hub paths verbatim", func(t *testing.T) {
		cases := []string{"/", "/skills", "/skills?scope=global&q=test", "/memory/note#sec", "#outside", "https://github.com/example/repo"}
		for _, p := range cases {
			if got := Route("", p); got != p {
				t.Errorf("Route(\"\", %q) = %q, want %q", p, got, p)
			}
		}
	})

	t.Run("valid 64-hex base prefixes root-relative paths cleanly", func(t *testing.T) {
		if !IsValidBase(testHexBase) {
			t.Fatalf("IsValidBase(%q) = false, want true", testHexBase)
		}
		cases := map[string]string{
			"/":                           testHexBase + "/",
			"/skills":                     testHexBase + "/skills",
			"/skills?scope=global&q=foo":  testHexBase + "/skills?scope=global&q=foo",
			"/memory/note#links":          testHexBase + "/memory/note#links",
			"/_desktop/this-machine":      testHexBase + "/_desktop/this-machine",
			"#local-anchor":               "#local-anchor",
			"https://github.com/n0mahd/x": "https://github.com/n0mahd/x",
			testHexBase + "/skills":       testHexBase + "/skills",
		}
		for in, want := range cases {
			if got := Route(testHexBase, in); got != want {
				t.Errorf("Route(base, %q) = %q, want %q", in, got, want)
			}
		}
	})

	t.Run("invalid base values are ignored", func(t *testing.T) {
		invalidBases := []string{
			"/short",
			"/" + strings.Repeat("A", 64), // uppercase hex rejected
			"/" + strings.Repeat("g", 64), // non-hex rejected
			"//" + strings.Repeat("a", 64),
			strings.Repeat("a", 64), // missing leading slash
			testHexBase + "/extra",
			"//evil.example",
		}
		for _, bad := range invalidBases {
			if IsValidBase(bad) {
				t.Errorf("IsValidBase(%q) = true, want false", bad)
			}
			if got := NormalizeBase(bad); got != "" {
				t.Errorf("NormalizeBase(%q) = %q, want empty", bad, got)
			}
			if got := Route(bad, "/skills"); got != "/skills" {
				t.Errorf("Route(%q, \"/skills\") = %q, want \"/skills\"", bad, got)
			}
		}
	})

	t.Run("protocol-relative paths are always refused", func(t *testing.T) {
		badPaths := []string{
			"//evil.example",
			"//evil.example/skills",
			"  //evil.example",
			`/\evil.example`,
		}
		for _, p := range badPaths {
			if got := Route("", p); got != "" {
				t.Errorf("Route(\"\", %q) = %q, want empty", p, got)
			}
			if got := Route(testHexBase, p); got != "" {
				t.Errorf("Route(base, %q) = %q, want empty", p, got)
			}
			if got := HubURL(testHubOrigin, p); got != "" {
				t.Errorf("HubURL(hub, %q) = %q, want empty", p, got)
			}
		}
	})

	t.Run("hubURL resolves valid paths and rejects bad origins", func(t *testing.T) {
		if got := HubURL(testHubOrigin+"/", "/board"); got != testHubOrigin+"/board" {
			t.Errorf("HubURL trailing slash = %q, want %q", got, testHubOrigin+"/board")
		}
		if got := HubURL(testHubOrigin, "/skills?live=1#outside"); got != testHubOrigin+"/skills?live=1#outside" {
			t.Errorf("HubURL query/hash = %q", got)
		}
		if got := HubURL("", "/board"); got != "" {
			t.Errorf("HubURL empty origin = %q, want empty", got)
		}
		if got := HubURL("javascript:alert(1)", "/board"); got != "" {
			t.Errorf("HubURL javascript scheme = %q, want empty", got)
		}
		if got := HubURL(testHubOrigin, "relative/path"); got != "" {
			t.Errorf("HubURL non-rooted path = %q, want empty", got)
		}
	})
}

func TestHubBaseEmptyLinksUnchanged(t *testing.T) {
	eng := DefaultEngine()
	page := samplePage("/skills", "Skills")
	page.Base = ""
	page.LocalMode = false
	page.HubOrigin = ""
	page.EditHref = "/skills/private/demo/edit"

	html, err := eng.RenderString("skills.html", SkillsPage{
		Page: page,
		V: SkillsList{
			AttentionHref: "/skills?attention=1",
			SelectHref:    "/skills?select=1",
			NewHref:       "/skills/new",
			Back:          "/skills",
			BackEnc:       "%2Fskills",
			DrawerQuery:   "scope=global",
		},
		AddGitHubHref: "/skills/add-github",
	})
	if err != nil {
		t.Fatalf("render hub skills.html: %v", err)
	}
	if strings.Contains(html, "data-base=") {
		t.Errorf("Hub page with Base==\"\" must not emit data-base attribute")
	}
	for _, want := range []string{
		`href="` + AssetURL("mixtape.css") + `"`,
		`src="` + AssetURL("mixtape.js") + `"`,
		`<link rel="manifest" href="/static/manifest.webmanifest">`,
		`href="/skills"`,
		`href="/board"`,
		`href="/machines"`,
		`href="/settings"`,
		`action="/skills"`,
		`href="/skills/private/demo/edit"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Hub page missing expected fragment %q", want)
		}
	}
}

func TestLocalModeBasePrefixAndChrome(t *testing.T) {
	eng := DefaultEngine()
	gen := uint64(77)

	baseNav := []NavItem{
		{Stripe: "board", Icon: SectionIcon("Board"), Label: "Board", Href: "/board"},
		{Stripe: "skills", Icon: SectionIcon("Skills"), Label: "Skills", Href: "/skills", Active: true},
		{Stripe: "instructions", Icon: SectionIcon("Instructions"), Label: "Instructions", Href: "/instructions"},
		{Stripe: "memory", Icon: SectionIcon("Memory"), Label: "Memory", Href: "/memory"},
		{Stripe: "hooks", Icon: SectionIcon("Hooks"), Label: "Hooks", Href: "/hooks"},
		{Stripe: "mcp", Icon: SectionIcon("MCP"), Label: "MCP", Href: "/mcp"},
		{Stripe: "subagents", Icon: SectionIcon("Subagents"), Label: "Subagents", Href: "/subagents"},
		{Stripe: "cookies", Icon: SectionIcon("Cookies"), Label: "Cookies", Href: "/cookies"},
		{Stripe: "", Icon: SectionIcon("Machines"), Label: "Machines", Href: "/machines", Sep: true},
		{Stripe: "", Icon: SectionIcon("Artifacts"), Label: "Artifacts", Href: "/artifacts"},
	}

	page := Page{
		Title:            "demo",
		Section:          "/skills",
		Hub:              "my-hub",
		Nav:              baseNav,
		Scope:            "global",
		ShowScope:        true,
		Scopes:           []Choice{{Value: "global", Label: "Global", Checked: true}},
		BackHref:         "/skills",
		EditHref:         "/skills/private/demo/edit",
		IsDetail:         true,
		UIGen:            &gen,
		Base:             testHexBase,
		LocalMode:        true,
		LocalOnline:      true,
		LocalStatusTitle: testStatusOnline,
		HubOrigin:        testHubOrigin,
		LiveHref:         testHubOrigin + "/skills/private/demo",
	}

	html, err := eng.RenderString("skill.html", SkillPage{
		Page: page,
		V: SkillDetail{
			Name:     "demo",
			Home:     "private",
			LivesIn:  "Global, private",
			Path:     "~/Knowledge/skills/demo/SKILL.md",
			BodyHTML: RenderMarkdownWithBase("See [[guide]].", map[string]struct{}{"guide": {}}, testHexBase),
		},
		P: SkillPlace{
			DOM:    "private-demo",
			Name:   "demo",
			Action: "/skills/private/demo",
		},
		Files: SkillFilesView{
			Entries: []SkillFileEntry{
				{Href: "/skills/private/demo/files/run.sh", Rel: "run.sh", Leaf: "run.sh", Script: true},
			},
		},
	})
	if err != nil {
		t.Fatalf("render local skill.html: %v", err)
	}

	wantSubstrings := []string{
		`data-base="` + testHexBase + `"`,
		`data-ui-gen="77"`,
		`href="` + testHexBase + AssetURL("mixtape.css") + `"`,
		`src="` + testHexBase + AssetURL("mixtape.js") + `"`,
		`src="` + testHexBase + AssetURL("mark.svg") + `"`,
		`href="` + testHexBase + `/"`,
		`href="` + testHexBase + `/skills"`,
		`href="` + testHexBase + `/instructions"`,
		`href="` + testHexBase + `/memory"`,
		`href="` + testHexBase + `/hooks"`,
		`href="` + testHexBase + `/mcp"`,
		`href="` + testHexBase + `/subagents"`,
		`href="` + testHexBase + `/artifacts"`,
		`href="` + testHexBase + `/_desktop/this-machine"`,
		`href="` + testHubOrigin + `/board"`,
		`href="` + testHubOrigin + `/machines"`,
		`href="` + testHubOrigin + `/cookies"`,
		`href="` + testHubOrigin + `/settings"`,
		`href="` + testHubOrigin + `/skills/private/demo/edit"`,
		`href="` + testHubOrigin + `/skills/private/demo"`,
		`View live on Hub`,
		`Local · Online`,
		testStatusOnline,
		`href="` + testHexBase + `/skills/private/demo/files/run.sh"`,
		`href="` + testHexBase + `/memory/guide"`,
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(html, want) {
			t.Errorf("local skill.html missing expected substring %q", want)
		}
	}

	forbidden := []string{
		`href="/signin"`,
		`Sign in`,
		`rel="manifest"`,
	}
	for _, bad := range forbidden {
		if strings.Contains(html, bad) {
			t.Errorf("local skill.html must not contain %q", bad)
		}
	}

	// Verify Offline status pill renders locked LED + Local · Offline.
	page.LocalOnline = false
	page.LocalStatusTitle = testStatusOffline
	offlineHTML, err := eng.RenderString("not_found.html", NotFoundPage{Page: page})
	if err != nil {
		t.Fatalf("render offline page: %v", err)
	}
	if !strings.Contains(offlineHTML, "Local · Offline") || !strings.Contains(offlineHTML, `class="led locked"`) {
		t.Errorf("offline local page missing Local · Offline or locked LED")
	}
}

func TestLocalModeMCPSecretGuardAndOutsideRelaxation(t *testing.T) {
	eng := DefaultEngine()
	page := Page{
		Title:       "MCP",
		Section:     "/mcp",
		Hub:         "laptop",
		Base:        testHexBase,
		LocalMode:   true,
		LocalOnline: true,
		HubOrigin:   testHubOrigin,
		LiveHref:    testHubOrigin + "/mcp?live=1",
	}

	// Deliberately pass Set: false on both Keys and Gateway.Keys to prove template
	// NEVER shows red "Not set" in LocalMode even if a caller leaves Set=false.
	html, err := eng.RenderString("mcp.html", MCPPage{
		Page: page,
		V: MCPView{
			Keys: []MCPKeyRow{
				{Name: "search_api_key", Set: false, UsedBy: []string{"search"}},
			},
			Gateway: []MCPGatewayServerRow{
				{
					Name:        "search",
					Kind:        "Remote",
					KindIcon:    IconKindRemote,
					Mode:        "all",
					Runs:        "https://mcp.example/mcp",
					Keys:        []MCPKeyRef{{Name: "search_api_key", Set: false}},
					Tools:       "All tools",
					HealthClass: "muted",
					HealthLabel: "Checked on Hub",
					Machines:    "All machines",
				},
			},
			Outside: []MCPOutsideRow{
				{
					Name:      "local-browser",
					Agent:     FormAgentInfo{ID: "claude-code", Name: "Claude Code", Icon: Icon(kernel.HarnessClaudeCode)},
					Machine:   "laptop",
					File:      "~/.claude.json",
					Transport: "stdio",
					Shown:     "npx @playwright/mcp",
					Keyed:     true,
					EnvNames:  []string{"API_TOKEN"},
					Key:       "outside-mcp-1",
				},
			},
			StOK:      IconStOK,
			StSkipped: IconStSkipped,
			StWarn:    IconStWarn,
			StWait:    IconStWait,
			StOff:     IconStOff,
			KLocal:    IconKindLocal,
			Key:       IconKey,
			AllAgents: AllAgentsMarkSVGWithBase(testHexBase),
		},
	})
	if err != nil {
		t.Fatalf("render local mcp.html: %v", err)
	}

	for _, want := range []string{
		"search_api_key",
		"Encrypted on Hub",
		`href="` + testHubOrigin + `/mcp#keys"`,
		"Manage secrets on Hub",
		`href="` + testHubOrigin + `/mcp/activity"`,
		"local-browser",
		`href="` + testHubOrigin + `/mcp?live=1#outside-mixtape"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("local mcp.html missing expected %q", want)
		}
	}

	for _, bad := range []string{
		`aria-label="Not set"`,
		`title="Not set"`,
		`(not set)`,
		`Sign in to see the servers`,
		`action="/import/keep"`,
	} {
		if strings.Contains(html, bad) {
			t.Errorf("local mcp.html must not contain %q", bad)
		}
	}
}

func TestLocalModeArtifactsAndDesktopThisMachine(t *testing.T) {
	eng := DefaultEngine()
	page := Page{
		Title:       "Artifacts",
		Section:     "/artifacts",
		Hub:         "laptop",
		Base:        testHexBase,
		LocalMode:   true,
		LocalOnline: true,
		HubOrigin:   testHubOrigin,
		LiveHref:    testHubOrigin + "/artifacts?live=1",
	}

	listHTML, err := eng.RenderString("artifacts.html", ArtifactsPage{
		Page: page,
		Filters: []ArtifactFilterLink{
			{Href: "/artifacts", Label: "All", Active: true},
		},
		Rows: []ArtifactListRow{
			{Href: "/artifacts/demo-report", Title: "Demo Report", Slug: "demo-report", Live: "v1", Updated: "2026-01-01", Vis: "mirrored"},
		},
	})
	if err != nil {
		t.Fatalf("render local artifacts.html: %v", err)
	}
	if strings.Contains(listHTML, "artifacts.js") {
		t.Errorf("local artifacts.html must skip artifacts.js")
	}
	if !strings.Contains(listHTML, `href="`+testHexBase+`/artifacts/demo-report"`) {
		t.Errorf("local artifacts.html must prefix row href with Base")
	}
	if !strings.Contains(listHTML, `href="`+testHubOrigin+`/artifacts?live=1"`) {
		t.Errorf("local artifacts.html must include Manage on Hub link")
	}

	frameURL := testArtifactOrig + "/a/demo-report/v/1/"
	detailHTML, err := eng.RenderString("artifact.html", ArtifactPage{
		Page:       page,
		Title:      "Demo Report",
		Slug:       "demo-report",
		Vis:        "mirrored",
		OpenHref:   frameURL,
		ExportHref: "/artifacts/demo-report/export.zip",
		Tab:        "preview",
		Tabs: []ArtifactFilterLink{
			{Href: "/artifacts/demo-report?tab=preview&v=1", Label: "Preview", Active: true},
			{Href: "/artifacts/demo-report?tab=files&v=1", Label: "Files"},
		},
		Shown:    1,
		FrameSrc: frameURL,
		Versions: []ArtifactVersionRow{{N: 1, Selected: true, Live: true, Href: "/artifacts/demo-report?v=1"}},
	})
	if err != nil {
		t.Fatalf("render local artifact.html: %v", err)
	}
	if strings.Contains(detailHTML, "artifacts.js") {
		t.Errorf("local artifact.html must skip artifacts.js")
	}
	for _, want := range []string{
		`<iframe src="` + frameURL + `"`,
		`referrerpolicy="no-referrer"`,
		`action="` + testHexBase + `/artifacts/demo-report"`,
		`href="` + testHubOrigin + `/artifacts/demo-report"`,
		`Manage / Share / Comments on Hub`,
		`href="` + testHubOrigin + `/artifacts/demo-report/export.zip"`,
	} {
		if !strings.Contains(detailHTML, want) {
			t.Errorf("local artifact.html missing %q", want)
		}
	}

	// desktop_this_machine.html must resolve /cookies and /board to HubOrigin in LocalMode.
	tmPage := page
	tmPage.Title = "This machine"
	tmPage.Section = "/_desktop/this-machine"
	tmHTML, err := eng.RenderString("desktop_this_machine.html", DesktopThisMachinePage{
		Page:         tmPage,
		InDesktopApp: true,
	})
	if err != nil {
		t.Fatalf("render local desktop_this_machine.html: %v", err)
	}
	for _, want := range []string{
		`src="` + testHexBase + AssetURL("this-machine.js") + `"`,
		`href="` + testHubOrigin + `/cookies"`,
		`href="` + testHubOrigin + `/board"`,
	} {
		if !strings.Contains(tmHTML, want) {
			t.Errorf("local desktop_this_machine.html missing %q", want)
		}
	}
	if strings.Contains(tmHTML, `href="/cookies"`) || strings.Contains(tmHTML, `href="/board"`) {
		t.Errorf("local desktop_this_machine.html must not contain unprefixed /cookies or /board links")
	}
}

func TestLocalReadOnlyBuildersRenderAllViews(t *testing.T) {
	tmp := t.TempDir()

	// Create a real skill file on disk so BuildSkillFileView can read it.
	skillDir := filepath.Join(tmp, "knowledge", "skills", "deploy-app")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "check.sh"), []byte("#!/bin/sh\necho ok\n"), 0o600); err != nil {
		t.Fatalf("write check.sh: %v", err)
	}

	// Populate a real ArtifactMirror with one mirrored artifact.
	mirror, err := store.OpenArtifactMirror(filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("open artifact mirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(mirror.Root()); rmErr != nil {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})
	siteSlug, err := artifacts.NewSiteSlug("status-report")
	if err != nil {
		t.Fatalf("new site slug: %v", err)
	}
	htmlBytes := []byte("<!doctype html><html><body><h1>OK</h1></body></html>")
	blobID := artifacts.BlobID(sha256.Sum256(htmlBytes))
	if err = mirror.PutBlob(blobID, htmlBytes); err != nil {
		t.Fatalf("put blob: %v", err)
	}
	fp, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatalf("file path: %v", err)
	}
	ver1, ok := artifacts.NewVersionNo(1)
	if !ok {
		t.Fatal("NewVersionNo(1) failed")
	}
	manifest := &artifacts.VersionManifest{
		Site:    siteSlug,
		Version: ver1,
		Message: "Initial report",
		By:      artifacts.OwnerPublisher(),
		At:      1760000000,
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			fp: {Path: fp, Blob: blobID, Size: uint64(len(htmlBytes)), MIME: "text/html"},
		},
	}
	if _, err = mirror.Apply([]store.MirrorWant{{Slug: siteSlug, Live: manifest}}); err != nil {
		t.Fatalf("mirror apply: %v", err)
	}

	mustSlug := func(s string) kernel.Slug {
		t.Helper()
		sl, slErr := kernel.NewSlug(s)
		if slErr != nil {
			t.Fatalf("NewSlug(%q): %v", s, slErr)
		}
		return sl
	}
	skillSlug := mustSlug("deploy-app")
	hookSlug := mustSlug("guard-rm")
	localMCPSlug := mustSlug("browser")
	gwMCPSlug := mustSlug("search")
	subagentSlug := mustSlug("reviewer")
	projSlug := mustSlug("shop")
	keyName := "search_key"
	timeout := uint32(10)
	matcher := "Bash"
	uiGen := uint64(12)

	cat := &catalog.StoreCatalog{
		Skills: []catalog.Skill{
			{
				Name:        skillSlug,
				Home:        catalog.PrivateHome(),
				Description: "Deploy application safely",
				Path:        filepath.Join(skillDir, "SKILL.md"),
				Files:       []string{"check.sh"},
				Executables: []string{"check.sh"},
				Body:        kernel.NewUntrusted(kernel.Markdown("# Deploy\n\nSee [[notes-guide]].")),
				Flags:       []scan.Flag{{Line: 2, Label: "Script", Reason: "Contains shell helper"}},
			},
		},
		Instructions: []catalog.InstructionFile{
			{
				Scope:    kernel.GlobalScope(),
				FileName: "AGENTS.md",
				Path:     filepath.Join(tmp, "knowledge", "AGENTS.md"),
				Body:     kernel.NewUntrusted(kernel.Markdown("# Global Rules\n\nBe concise.")),
			},
		},
		Memory: []catalog.MemoryPage{
			{
				Name:        "notes-guide",
				Description: "How notes link together",
				Kind:        catalog.MemoryKindReference{},
				Host:        "all",
				Path:        filepath.Join(tmp, "knowledge", "memory", "notes-guide.md"),
				File:        "notes-guide.md",
				Scope:       kernel.GlobalScope(),
				Links:       []string{"other-note"},
				Body:        kernel.NewUntrusted(kernel.Markdown("Link to [[other-note]].")),
			},
			{
				Name:        "other-note",
				Description: "Linked target",
				Kind:        catalog.MemoryKindUser{},
				Host:        "laptop",
				Path:        filepath.Join(tmp, "knowledge", "memory", "other-note.md"),
				File:        "other-note.md",
				Scope:       kernel.GlobalScope(),
				Links:       []string{"notes-guide"},
				Body:        kernel.NewUntrusted(kernel.Markdown("Back to [[notes-guide]].")),
			},
		},
		Hooks: []catalog.HookDef{
			{
				Name:  hookSlug,
				Scope: kernel.GlobalScope(),
				Manifest: catalog.HookManifest{
					Description: "Prevent accidental rm -rf",
					Event:       catalog.HookPreToolUse,
					Matcher:     &matcher,
					Run:         "check.sh",
					Timeout:     &timeout,
					Enabled:     true,
				},
				Path:          filepath.Join(tmp, "knowledge", "hooks", "guard-rm", "hook.toml"),
				ScriptPresent: true,
			},
		},
		MCPServers: []catalog.LocalServer{
			{
				Name:    localMCPSlug,
				Command: "npx",
				Args:    []string{"@playwright/mcp"},
				Env:     map[string]string{"PROFILE": "work"},
			},
		},
		MCPGateway: []catalog.GatewayServer{
			{
				Name: gwMCPSlug,
				Kind: catalog.GatewayRemote{
					URL: "https://mcp.example.test/mcp",
					Key: &keyName,
				},
			},
		},
	}

	in := LocalInput{
		Base:           testHexBase,
		HubOrigin:      testHubOrigin,
		HubName:        "hub-box",
		MachineName:    "laptop",
		HomeDir:        tmp,
		LocalOnline:    true,
		UIGen:          &uiGen,
		Catalog:        cat,
		Harnesses:      []catalog.HarnessView{{Kind: kernel.HarnessClaudeCode, Present: true}},
		Overrides:      &catalog.Overrides{HooksOff: []string{"guard-rm"}},
		ArtifactMirror: mirror,
		ArtifactOrigin: testArtifactOrig,
		SubagentsOn:    true,
		ArtifactsOn:    true,
		CookiesOn:      true,
		BoardOn:        true,
		Projects:       []catalog.ProjectView{{Project: projSlug}},
		Outside: &store.Outside{
			Skills: []store.OutsideSkill{
				{Key: "os-1", Name: "local-helper", Shown: "~/.claude/skills/local-helper", Harnesses: []kernel.HarnessKind{kernel.HarnessClaudeCode}},
			},
			MCP: []store.OutsideServer{
				{Key: "om-1", Kind: kernel.HarnessClaudeCode, Name: "custom-mcp", Shown: "~/.claude.json", Command: "node", Args: []string{"server.js"}},
			},
		},
		Subagents: []store.StoredSubagent{
			{
				Name:   "reviewer",
				File:   "agents/reviewer.md",
				Header: &store.SubagentHeader{Description: "Reviews PR diffs"},
				Body:   "Review changes carefully.",
			},
		},
	}

	eng := DefaultEngine()

	checkRender := func(tmpl string, data any, mustContain ...string) {
		t.Helper()
		html, rErr := eng.RenderString(tmpl, data)
		if rErr != nil {
			t.Fatalf("render %s failed: %v", tmpl, rErr)
		}
		for _, want := range mustContain {
			if !strings.Contains(html, want) {
				t.Errorf("%s output missing %q", tmpl, want)
			}
		}
	}

	checkRender("overview.html", BuildOverviewView(in),
		`href="`+testHexBase+`/skills"`,
		`href="`+testHexBase+`/artifacts"`,
		`href="`+testHubOrigin+`/board"`,
		`Local · Online`,
	)

	checkRender("skills.html", BuildSkillsView(in, SkillsQuery{Scope: "global"}),
		`action="`+testHexBase+`/skills"`,
		`href="`+testHexBase+`/skills/private/deploy-app"`,
		`href="`+testHubOrigin+`/skills/new"`,
		`href="`+testHubOrigin+`/skills?live=1"`,
		"local-helper",
	)

	skDetail, ok := BuildSkillDetailView(in, catalog.PrivateHome(), skillSlug, "global")
	if !ok {
		t.Fatal("BuildSkillDetailView returned !ok")
	}
	checkRender("skill.html", skDetail,
		`href="`+testHubOrigin+`/skills/private/deploy-app/edit"`,
		`href="`+testHexBase+`/skills/private/deploy-app/files/check.sh"`,
		`href="`+testHexBase+`/memory/notes-guide"`,
	)

	skFile, ok := BuildSkillFileView(in, catalog.PrivateHome(), skillSlug, "check.sh")
	if !ok {
		t.Fatal("BuildSkillFileView returned !ok")
	}
	checkRender("skill_file.html", skFile,
		`echo ok`,
		`href="`+testHexBase+`/skills/private/deploy-app"`,
	)

	checkRender("instructions.html", BuildInstructionsView(in, "global"),
		`href="`+testHexBase+`/instructions/global/AGENTS.md"`,
		`href="`+testHubOrigin+`/instructions/global/AGENTS.md/edit"`,
	)

	insDetail, ok := BuildInstructionDetailView(in, "global", "AGENTS.md")
	if !ok {
		t.Fatal("BuildInstructionDetailView returned !ok")
	}
	checkRender("instruction.html", insDetail,
		`Be concise.`,
		`href="`+testHubOrigin+`/instructions/global/AGENTS.md/edit"`,
		`href="`+testHexBase+`/instructions"`,
	)

	checkRender("memory.html", BuildMemoryView(in, MemoryQuery{Scope: "global"}),
		`action="`+testHexBase+`/memory"`,
		`href="`+testHexBase+`/memory/notes-guide"`,
		`href="`+testHubOrigin+`/settings#dreaming"`,
	)

	memDetail, ok := BuildMemoryPageView(in, "notes-guide")
	if !ok {
		t.Fatal("BuildMemoryPageView returned !ok")
	}
	checkRender("memory_page.html", memDetail,
		`href="`+testHexBase+`/memory/other-note"`,
		`href="`+testHubOrigin+`/memory/notes-guide/edit"`,
		`href="`+testHexBase+`/memory"`,
	)

	hooksView := BuildHooksView(in, "global", "")
	if len(hooksView.V.Mixtape) != 1 || hooksView.V.Mixtape[0].Enabled {
		t.Errorf("expected guard-rm hook disabled by local override, got %+v", hooksView.V.Mixtape)
	}
	checkRender("hooks.html", hooksView,
		"guard-rm",
		`href="`+testHubOrigin+`/hooks/new"`,
		`href="`+testHubOrigin+`/hooks/global/guard-rm/edit"`,
	)

	mcpView := BuildMCPView(in)
	mcpHTML, err := eng.RenderString("mcp.html", mcpView)
	if err != nil {
		t.Fatalf("render built mcp.html: %v", err)
	}
	for _, want := range []string{
		"search_key",
		"Encrypted on Hub",
		`href="` + testHubOrigin + `/mcp#keys"`,
		"custom-mcp",
	} {
		if !strings.Contains(mcpHTML, want) {
			t.Errorf("built mcp.html missing %q", want)
		}
	}
	if strings.Contains(mcpHTML, `title="Not set"`) || strings.Contains(mcpHTML, `aria-label="Not set"`) {
		t.Errorf("built local mcp.html must never show Not set")
	}

	checkRender("artifacts.html", BuildArtifactsView(in),
		`href="`+testHexBase+`/artifacts/status-report"`,
		`href="`+testHubOrigin+`/artifacts?live=1"`,
	)

	artDetail, ok := BuildArtifactDetailView(in, siteSlug, "preview", 0)
	if !ok {
		t.Fatal("BuildArtifactDetailView returned !ok")
	}
	checkRender("artifact.html", artDetail,
		`<iframe src="`+testArtifactOrig+`/a/status-report/v/1/"`,
		`Manage / Share / Comments on Hub`,
	)

	checkRender("subagents.html", BuildSubagentsView(in),
		`href="`+testHexBase+`/subagents/reviewer"`,
		`href="`+testHubOrigin+`/subagents/new"`,
	)

	subDetail, ok := BuildSubagentDetailView(in, subagentSlug)
	if !ok {
		t.Fatal("BuildSubagentDetailView returned !ok")
	}
	checkRender("subagent.html", subDetail,
		`Review changes carefully.`,
		`href="`+testHubOrigin+`/subagents/reviewer/edit"`,
		`href="`+testHexBase+`/subagents"`,
	)
}
