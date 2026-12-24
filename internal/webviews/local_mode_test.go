//go:build unix

package webviews

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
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

	t.Run("protocol-relative, control-char, backslash, and non-http scheme paths are always refused", func(t *testing.T) {
		badPaths := []string{
			"//evil.example",
			"//evil.example/skills",
			"  //evil.example",
			`/\evil.example`,
			`\x01//evil.example`,
			"\x01//evil.example",
			`\\evil.example`,
			`\/evil.example`,
			"/\t/evil.example",
			"/\n/evil.example",
			"/\r/evil.example",
			"/skills\x7f",
			"javascript:alert(1)",
			"data:text/html,x",
			"vbscript:x",
			"https://:8080",
			"relative/path",
		}
		localPage := Page{Base: testHexBase, LocalMode: true, HubOrigin: testHubOrigin}
		hubPage := Page{Base: "", LocalMode: false}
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
			if got := localPage.NavHref(p); got != "" {
				t.Errorf("localPage.NavHref(%q) = %q, want empty", p, got)
			}
			if got := hubPage.NavHref(p); got != "" {
				t.Errorf("hubPage.NavHref(%q) = %q, want empty", p, got)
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
		badOrigins := []string{
			"",
			"javascript:alert(1)",
			"data:text/html,x",
			"vbscript:x",
			"https://:8080",
			"https://hub.example?",
			"https://hub.example#",
			"https://hub.example\n",
			"https://hub.example\r",
			"\x01https://hub.example",
			"https://hub.example/path",
			"https://user:pass@hub.example",
		}
		for _, orig := range badOrigins {
			if got := NormalizeHubOrigin(orig); got != "" {
				t.Errorf("NormalizeHubOrigin(%q) = %q, want empty", orig, got)
			}
			if got := HubURL(orig, "/board"); got != "" {
				t.Errorf("HubURL(%q, \"/board\") = %q, want empty", orig, got)
			}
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
				{Key: "om-1", Kind: kernel.HarnessClaudeCode, Name: "custom-mcp", File: ".claude.json", Shown: "node server.js", Command: "node", Args: []string{"server.js"}},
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

func TestLocalModeArtifactFailClosedAndPathEscaping(t *testing.T) {
	tmp := t.TempDir()
	mirror, err := store.OpenArtifactMirror(filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("open artifact mirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(mirror.Root()); rmErr != nil {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})

	slug, err := artifacts.NewSiteSlug("escape-demo")
	if err != nil {
		t.Fatalf("new site slug: %v", err)
	}
	content := []byte("<h1>Hi</h1>")
	blobID := artifacts.BlobID(sha256.Sum256(content))
	if err = mirror.PutBlob(blobID, content); err != nil {
		t.Fatalf("put blob: %v", err)
	}
	specialPath, err := artifacts.NewFilePath("dir/a#b?c%20.html")
	if err != nil {
		t.Fatalf("file path: %v", err)
	}
	ver1, ok := artifacts.NewVersionNo(1)
	if !ok {
		t.Fatal("NewVersionNo(1) failed")
	}
	manifest := &artifacts.VersionManifest{
		Site:    slug,
		Version: ver1,
		By:      artifacts.OwnerPublisher(),
		At:      1760000000,
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			specialPath: {Path: specialPath, Blob: blobID, Size: uint64(len(content)), MIME: "text/html"},
		},
	}
	if _, err = mirror.Apply([]store.MirrorWant{{Slug: slug, Live: manifest}}); err != nil {
		t.Fatalf("mirror apply: %v", err)
	}

	eng := DefaultEngine()

	// Empty or invalid ArtifactOrigin must fail closed for FrameSrc: zero <iframe src="">,
	// zero Page.Base on /a/..., and calm fallback message. When HubOrigin is set, OpenHref
	// and file links point to HubOrigin (/a/...) so clicking them opens in the browser instead
	// of being dead ArtifactOrigin links; when HubOrigin is empty (unpaired), they stay empty.
	for _, badOrigin := range []string{"", "javascript:alert(1)", "https://:8080", "https://art.example?"} {
		in := LocalInput{
			Base:           testHexBase,
			HubOrigin:      testHubOrigin,
			ArtifactMirror: mirror,
			ArtifactOrigin: badOrigin,
		}
		detail, found := BuildArtifactDetailView(in, slug, "preview", 0)
		if !found {
			t.Fatalf("BuildArtifactDetailView(%q) returned !found", badOrigin)
		}
		if detail.FrameSrc != "" {
			t.Errorf("ArtifactOrigin=%q: FrameSrc=%q, want empty", badOrigin, detail.FrameSrc)
		}
		if wantOpen := testHubOrigin + "/a/escape-demo/"; detail.OpenHref != wantOpen {
			t.Errorf("ArtifactOrigin=%q: OpenHref=%q, want %q", badOrigin, detail.OpenHref, wantOpen)
		}
		html, rErr := eng.RenderString("artifact.html", detail)
		if rErr != nil {
			t.Fatalf("render preview: %v", rErr)
		}
		if strings.Contains(html, "<iframe") || strings.Contains(html, `src=""`) {
			t.Errorf("ArtifactOrigin=%q must render zero <iframe> tags", badOrigin)
		}
		if strings.Contains(html, testHexBase+"/a/") {
			t.Errorf("ArtifactOrigin=%q must never prefix Page.Base onto /a/ URLs", badOrigin)
		}
		if !strings.Contains(html, "Preview unavailable locally.") {
			t.Errorf("ArtifactOrigin=%q missing fallback notice", badOrigin)
		}

		// Without HubOrigin (unpaired/offline), OpenHref and file links must stay empty (no dead target=_blank links).
		unpaired := LocalInput{
			Base:           testHexBase,
			HubOrigin:      "",
			ArtifactMirror: mirror,
			ArtifactOrigin: testArtifactOrig,
		}
		unpairedDetail, found := BuildArtifactDetailView(unpaired, slug, "preview", 0)
		if !found {
			t.Fatal("BuildArtifactDetailView(unpaired) returned !found")
		}
		if unpairedDetail.OpenHref != "" {
			t.Errorf("unpaired OpenHref = %q, want empty", unpairedDetail.OpenHref)
		}
		if unpairedDetail.FrameSrc == "" {
			t.Error("unpaired FrameSrc should still render from valid ArtifactOrigin")
		}
		unpairedFiles, found := BuildArtifactDetailView(unpaired, slug, "files", 0)
		if !found {
			t.Fatal("BuildArtifactDetailView(unpaired files) returned !found")
		}
		if len(unpairedFiles.Files) != 1 || unpairedFiles.Files[0].Href != "" {
			t.Errorf("unpaired file Href = %+v, want empty", unpairedFiles.Files)
		}
		filesHTML, rErr := eng.RenderString("artifact.html", unpairedFiles)
		if rErr != nil {
			t.Fatalf("render unpaired files: %v", rErr)
		}
		if strings.Contains(filesHTML, `href=""`) || strings.Contains(filesHTML, testHexBase+"/a/") || strings.Contains(filesHTML, testArtifactOrig) {
			t.Errorf("unpaired files tab must not emit empty, Base-prefixed, or ArtifactOrigin hrefs")
		}
		if !strings.Contains(filesHTML, "dir/a#b?c%20.html") {
			t.Errorf("unpaired files tab must render plain path text")
		}
	}

	// Even if a caller directly injects untrusted /a/... or javascript: URLs into ArtifactPage in LocalMode,
	// artifact.html must refuse them and never prefix Page.Base.
	injected := ArtifactPage{
		Page:     Page{Title: "inject", Section: "/artifacts", Base: testHexBase, LocalMode: true, HubOrigin: testHubOrigin},
		Title:    "inject",
		Slug:     "inject",
		OpenHref: "/a/inject/v/1/",
		FrameSrc: "/a/inject/v/1/",
		Tab:      "preview",
		Shown:    1,
		Files:    []ArtifactFileRow{{Href: "/a/inject/v/1/index.html", Path: "index.html"}},
	}
	injHTML, err := eng.RenderString("artifact.html", injected)
	if err != nil {
		t.Fatalf("render injected preview: %v", err)
	}
	if strings.Contains(injHTML, "<iframe") || strings.Contains(injHTML, testHexBase+"/a/") || strings.Contains(injHTML, `href="/a/`) {
		t.Errorf("LocalMode artifact.html must reject same-origin /a/ URLs and never prefix Page.Base")
	}
	injected.Tab = "files"
	injFilesHTML, err := eng.RenderString("artifact.html", injected)
	if err != nil {
		t.Fatalf("render injected files: %v", err)
	}
	if strings.Contains(injFilesHTML, testHexBase+"/a/") || strings.Contains(injFilesHTML, `href="/a/`) {
		t.Errorf("LocalMode artifact.html files tab must reject same-origin /a/ URLs")
	}

	// Valid HubOrigin must point OpenHref and file links to Hub /a/... with percent-escaped #, ?, and %,
	// while FrameSrc stays on ArtifactOrigin.
	validView, found := BuildArtifactDetailView(LocalInput{
		Base:           testHexBase,
		HubOrigin:      testHubOrigin,
		ArtifactMirror: mirror,
		ArtifactOrigin: testArtifactOrig,
	}, slug, "files", 0)
	if !found {
		t.Fatal("BuildArtifactDetailView(valid) returned !found")
	}
	wantEscaped := testHubOrigin + "/a/escape-demo/dir/a%23b%3Fc%2520.html"
	if len(validView.Files) != 1 || validView.Files[0].Href != wantEscaped {
		t.Fatalf("escaped file href = %+v, want %q", validView.Files, wantEscaped)
	}
	if wantFrame := testArtifactOrig + "/a/escape-demo/v/1/"; validView.FrameSrc != wantFrame {
		t.Fatalf("FrameSrc = %q, want %q", validView.FrameSrc, wantFrame)
	}
	validHTML, err := eng.RenderString("artifact.html", validView)
	if err != nil {
		t.Fatalf("render valid files: %v", err)
	}
	if !strings.Contains(validHTML, `href="`+wantEscaped+`"`) {
		t.Errorf("valid files HTML missing escaped href %q", wantEscaped)
	}

	// Non-live preview version uses --vN suffix on Hub /a/... URLs.
	ver2, ok := artifacts.NewVersionNo(2)
	if !ok {
		t.Fatal("NewVersionNo(2) failed")
	}
	manifestV2 := &artifacts.VersionManifest{
		Site:    slug,
		Version: ver2,
		By:      artifacts.OwnerPublisher(),
		At:      1760000100,
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			specialPath: {Path: specialPath, Blob: blobID, Size: uint64(len(content)), MIME: "text/html"},
		},
	}
	if _, err = mirror.Apply([]store.MirrorWant{{Slug: slug, Live: manifest, Preview: manifestV2}}); err != nil {
		t.Fatalf("mirror apply v2 preview: %v", err)
	}
	v2View, found := BuildArtifactDetailView(LocalInput{
		Base:           testHexBase,
		HubOrigin:      testHubOrigin,
		ArtifactMirror: mirror,
		ArtifactOrigin: testArtifactOrig,
	}, slug, "files", 2)
	if !found {
		t.Fatal("BuildArtifactDetailView(v2) returned !found")
	}
	if wantOpenV2 := testHubOrigin + "/a/escape-demo--v2/"; v2View.OpenHref != wantOpenV2 {
		t.Fatalf("non-live OpenHref = %q, want %q", v2View.OpenHref, wantOpenV2)
	}
	if wantFileV2 := testHubOrigin + "/a/escape-demo--v2/dir/a%23b%3Fc%2520.html"; len(v2View.Files) != 1 || v2View.Files[0].Href != wantFileV2 {
		t.Fatalf("non-live file href = %+v, want %q", v2View.Files, wantFileV2)
	}

	// Hub mode remains unchanged: /a/... FrameSrc, OpenHref, and file links continue to render.
	hubView := ArtifactPage{
		Page:     Page{Title: "hub-art", Section: "/artifacts", LocalMode: false},
		Title:    "hub-art",
		Slug:     "hub-art",
		OpenHref: "/a/hub-art/",
		FrameSrc: "/a/hub-art/v/1/",
		Tab:      "preview",
		Shown:    1,
	}
	hubHTML, err := eng.RenderString("artifact.html", hubView)
	if err != nil {
		t.Fatalf("render hub artifact: %v", err)
	}
	if !strings.Contains(hubHTML, `<iframe src="/a/hub-art/v/1/"`) || !strings.Contains(hubHTML, `href="/a/hub-art/"`) {
		t.Errorf("Hub mode artifact.html must preserve /a/ OpenHref and FrameSrc")
	}
}

func TestBuildMCPViewOutsideRedactionAndSecretDedup(t *testing.T) {
	keyA := "alpha_key"
	keyB := "beta_key"
	gwSlug, err := kernel.NewSlug("search")
	if err != nil {
		t.Fatalf("NewSlug(search): %v", err)
	}
	hubSlug, err := kernel.NewSlug("hub-srv")
	if err != nil {
		t.Fatalf("NewSlug(hub-srv): %v", err)
	}

	// GatewayServerSecretNames must sort and deduplicate.
	dupRemote := catalog.GatewayServer{
		Name: gwSlug,
		Kind: catalog.GatewayRemote{
			URL: "https://mcp.example/mcp",
			Key: &keyB,
			OAuth: &catalog.OAuthSpec{
				TokenKey:        keyA,
				ClientSecretKey: &keyB,
			},
		},
	}
	gotNames := GatewayServerSecretNames(dupRemote)
	if len(gotNames) != 2 || gotNames[0] != keyA || gotNames[1] != keyB {
		t.Fatalf("GatewayServerSecretNames(dupRemote) = %v, want [%s %s]", gotNames, keyA, keyB)
	}

	dupHub := catalog.GatewayServer{
		Name: hubSlug,
		Kind: catalog.GatewayHub{
			Command: "node",
			Env: map[string]catalog.EnvValue{
				"TOKEN_1": catalog.EnvSecret{KeyName: keyA},
				"TOKEN_2": catalog.EnvSecret{KeyName: keyA},
			},
		},
	}
	gotHubNames := GatewayServerSecretNames(dupHub)
	if len(gotHubNames) != 1 || gotHubNames[0] != keyA {
		t.Fatalf("GatewayServerSecretNames(dupHub) = %v, want [%s]", gotHubNames, keyA)
	}

	// BuildMCPView must redact KeyHeld outside MCP servers using om.Shown (never raw Command/Args/URL)
	// and format om.File with ShortenHome + ~/ prefix for relative paths.
	rawArgVal := "opaque-fixture-arg-value-99999"
	in := LocalInput{
		Base:      testHexBase,
		HubOrigin: testHubOrigin,
		HomeDir:   "/home/tester",
		Catalog: &catalog.StoreCatalog{
			MCPGateway: []catalog.GatewayServer{dupRemote, dupHub},
		},
		Outside: &store.Outside{
			MCP: []store.OutsideServer{
				{
					Key:        "om-secret",
					Kind:       kernel.HarnessClaudeCode,
					Name:       "secret-mcp",
					File:       ".claude.json",
					Shown:      "npx mcp-server --token [redacted]",
					Command:    "npx",
					Args:       []string{"mcp-server", "--token", rawArgVal},
					KeyHeld:    true,
					SecretKeys: []string{"API_KEY", "API_KEY"},
				},
				{
					Key:     "om-abs",
					Kind:    kernel.HarnessCodex,
					Name:    "abs-mcp",
					File:    "/home/tester/.codex/config.toml",
					Shown:   "https://mcp.example/mcp (header redacted)",
					Remote:  true,
					URL:     "https://mcp.example/mcp?api_key=" + rawArgVal,
					KeyHeld: true,
				},
			},
		},
	}

	view := BuildMCPView(in)
	if len(view.V.Keys) != 2 {
		t.Fatalf("expected 2 unique keys, got %+v", view.V.Keys)
	}
	// alpha_key used by hub-srv and search (each once, sorted).
	if len(view.V.Keys[0].UsedBy) != 2 || view.V.Keys[0].UsedBy[0] != "hub-srv" || view.V.Keys[0].UsedBy[1] != "search" {
		t.Errorf("alpha_key UsedBy = %v, want [hub-srv search]", view.V.Keys[0].UsedBy)
	}

	if len(view.V.Outside) != 2 {
		t.Fatalf("expected 2 outside MCP rows, got %d", len(view.V.Outside))
	}
	row0 := view.V.Outside[0]
	if row0.File != "~/.claude.json" {
		t.Errorf("row0.File = %q, want ~/.claude.json", row0.File)
	}
	if row0.Shown != "npx mcp-server --token [redacted]" {
		t.Errorf("row0.Shown = %q, want redacted om.Shown", row0.Shown)
	}
	if !row0.Keyed {
		t.Errorf("row0.Keyed = false, want true")
	}
	if len(row0.EnvNames) != 1 || row0.EnvNames[0] != "API_KEY" {
		t.Errorf("row0.EnvNames = %v, want [API_KEY]", row0.EnvNames)
	}

	row1 := view.V.Outside[1]
	if row1.File != "~/.codex/config.toml" {
		t.Errorf("row1.File = %q, want ~/.codex/config.toml", row1.File)
	}
	if row1.Shown != "https://mcp.example/mcp (header redacted)" {
		t.Errorf("row1.Shown = %q, want redacted om.Shown", row1.Shown)
	}

	html, err := DefaultEngine().RenderString("mcp.html", view)
	if err != nil {
		t.Fatalf("render mcp.html: %v", err)
	}
	if strings.Contains(html, rawArgVal) {
		t.Errorf("rendered mcp.html leaked raw arg value %q", rawArgVal)
	}
}

func TestLocalModeEmptyHubOriginZeroEmptyHrefs(t *testing.T) {
	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, "skills", "demo")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "run.sh"), []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatalf("write run.sh: %v", err)
	}

	mirror, err := store.OpenArtifactMirror(filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("open mirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(mirror.Root()); rmErr != nil {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})

	slug, err := artifacts.NewSiteSlug("no-hub-art")
	if err != nil {
		t.Fatalf("NewSiteSlug: %v", err)
	}
	blob := []byte("<p>hi</p>")
	bid := artifacts.BlobID(sha256.Sum256(blob))
	if err = mirror.PutBlob(bid, blob); err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	fp, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatalf("NewFilePath: %v", err)
	}
	v1, ok := artifacts.NewVersionNo(1)
	if !ok {
		t.Fatal("NewVersionNo(1) failed")
	}
	if _, err = mirror.Apply([]store.MirrorWant{{
		Slug: slug,
		Live: &artifacts.VersionManifest{
			Site:    slug,
			Version: v1,
			By:      artifacts.OwnerPublisher(),
			At:      1760000000,
			Files:   map[artifacts.FilePath]artifacts.FileEntry{fp: {Path: fp, Blob: bid, Size: uint64(len(blob)), MIME: "text/html"}},
		},
	}}); err != nil {
		t.Fatalf("mirror.Apply: %v", err)
	}

	mustSlug := func(s string) kernel.Slug {
		t.Helper()
		sl, slErr := kernel.NewSlug(s)
		if slErr != nil {
			t.Fatalf("NewSlug(%q): %v", s, slErr)
		}
		return sl
	}
	skillSlug := mustSlug("demo")
	projSlug := mustSlug("proj-a")
	hookSlug := mustSlug("guard")
	mcpSlug := mustSlug("browser")
	subSlug := mustSlug("helper")

	in := LocalInput{
		Base:           testHexBase,
		HubOrigin:      "", // explicitly empty
		HubName:        "local-only",
		HomeDir:        tmp,
		LocalOnline:    false,
		BoardOn:        true,
		CookiesOn:      true,
		SubagentsOn:    true,
		ArtifactsOn:    true,
		ArtifactMirror: mirror,
		ArtifactOrigin: "",
		Projects:       []catalog.ProjectView{{Project: projSlug}},
		Catalog: &catalog.StoreCatalog{
			Skills: []catalog.Skill{{
				Name:  skillSlug,
				Home:  catalog.PrivateHome(),
				Path:  filepath.Join(skillDir, "SKILL.md"),
				Files: []string{"run.sh"},
				Body:  kernel.NewUntrusted(kernel.Markdown("# Demo")),
			}},
			Instructions: []catalog.InstructionFile{
				{Scope: kernel.GlobalScope(), FileName: "AGENTS.md", Body: kernel.NewUntrusted(kernel.Markdown("Global"))},
				{Scope: kernel.ProjectScope(projSlug), FileName: "AGENTS.md", Body: kernel.NewUntrusted(kernel.Markdown("Project"))},
			},
			Memory: []catalog.MemoryPage{{
				Name: "note-a",
				File: "note-a.md",
				Kind: catalog.MemoryKindReference{},
				Body: kernel.NewUntrusted(kernel.Markdown("Hello")),
			}},
			Hooks: []catalog.HookDef{{
				Name:  hookSlug,
				Scope: kernel.GlobalScope(),
				Manifest: catalog.HookManifest{
					Event:   catalog.HookPreToolUse,
					Run:     "check.sh",
					Enabled: true,
				},
			}},
			MCPServers: []catalog.LocalServer{{Name: mcpSlug, Command: "npx"}},
		},
		Outside: &store.Outside{
			Instructions: []store.OutsideInstruction{{Kind: kernel.HarnessClaudeCode, Shown: "~/.claude/CLAUDE.md"}},
		},
		Subagents: []store.StoredSubagent{{Name: "helper", Body: "Help"}},
	}

	// BuildLocalNav must omit Hub-only rail entries when HubOrigin == "".
	nav := BuildLocalNav(in, "/", "global")
	for _, item := range nav {
		if IsHubOnlyRoute(item.Href) {
			t.Errorf("BuildLocalNav with empty HubOrigin must omit Hub-only route %q", item.Href)
		}
	}

	// BuildInstructionsView page.Totals must reflect active filtered scope count (Nit 3).
	insGlobal := BuildInstructionsView(in, "global")
	if insGlobal.Page.Totals != "1 file" {
		t.Errorf("BuildInstructionsView(global) Totals = %q, want \"1 file\"", insGlobal.Page.Totals)
	}
	insAll := BuildInstructionsView(in, "all")
	if insAll.Page.Totals != "2 files" {
		t.Errorf("BuildInstructionsView(all) Totals = %q, want \"2 files\"", insAll.Page.Totals)
	}

	eng := DefaultEngine()
	assertNoEmptyHref := func(label, tmpl string, data any) string {
		t.Helper()
		html, rErr := eng.RenderString(tmpl, data)
		if rErr != nil {
			t.Fatalf("render %s (%s): %v", label, tmpl, rErr)
		}
		if strings.Contains(html, `href=""`) {
			t.Errorf("%s (%s) rendered an empty href=\"\" attribute", label, tmpl)
		}
		return html
	}

	// Overview (also with BoardNeeds populated to exercise guard).
	ov := BuildOverviewView(in)
	ov.BoardNeeds = &BoardOverviewBanner{Count: 1}
	assertNoEmptyHref("overview", "overview.html", ov)

	// Skills (also with Tidy and DrawerMachines populated).
	skList := BuildSkillsView(in, SkillsQuery{Scope: "global"})
	skList.Outside.Tidy = "2 duplicates"
	if len(skList.V.Sections) > 0 && len(skList.V.Sections[0].Rows) > 0 {
		skList.V.Sections[0].Rows[0].DrawerMachines = &SkillDrawerMachines{Headline: "1 machine", ManageHref: "/machines"}
	}
	assertNoEmptyHref("skills", "skills.html", skList)

	skDetail, _ := BuildSkillDetailView(in, catalog.PrivateHome(), skillSlug, "global")
	assertNoEmptyHref("skill", "skill.html", skDetail)

	skFile, _ := BuildSkillFileView(in, catalog.PrivateHome(), skillSlug, "run.sh")
	assertNoEmptyHref("skill_file", "skill_file.html", skFile)

	// Instructions (with section Actions + Own populated) and Instruction detail (with Actions).
	if len(insGlobal.V.Sections) > 0 {
		insGlobal.V.Sections[0].Actions = []ActionLink{{Label: "Add", Href: "/instructions/new"}}
	}
	assertNoEmptyHref("instructions", "instructions.html", insGlobal)

	insDetail, _ := BuildInstructionDetailView(in, "global", "AGENTS.md")
	insDetail.V.Actions = []ActionLink{{Label: "Edit", Href: "/instructions/global/AGENTS.md/edit"}}
	assertNoEmptyHref("instruction", "instruction.html", insDetail)

	// Memory + Memory detail.
	assertNoEmptyHref("memory", "memory.html", BuildMemoryView(in, MemoryQuery{Scope: "global"}))
	memDetail, _ := BuildMemoryPageView(in, "note-a")
	assertNoEmptyHref("memory_page", "memory_page.html", memDetail)

	// Hooks (with RemoteOutsideHooks ShortenedOrRedacted to cover outside_hooks.html:112).
	hooksView := BuildHooksView(in, "global", "")
	hooksView.Page.RemoteOutsideHooks = []RemoteOutsideHookRow{{
		Name:                "ext-hook",
		Command:             "echo [redacted]",
		Machine:             "laptop",
		Harness:             "Claude Code",
		Event:               "PreToolUse",
		ShortenedOrRedacted: true,
	}}
	assertNoEmptyHref("hooks", "hooks.html", hooksView)

	// MCP (with SuggestMachineScope populated): must not emit /mcp/activity or /signin.
	mcpView := BuildMCPView(in)
	if len(mcpView.V.Servers) > 0 {
		mcpView.V.Servers[0].SuggestMachineScope = true
	}
	mcpHTML := assertNoEmptyHref("mcp", "mcp.html", mcpView)
	if strings.Contains(mcpHTML, "/mcp/activity") {
		t.Errorf("LocalMode mcp.html with empty HubOrigin must not emit /mcp/activity")
	}
	if strings.Contains(mcpHTML, "/signin") {
		t.Errorf("LocalMode mcp.html with empty HubOrigin must not emit /signin")
	}

	// Artifacts list: must not emit /artifacts/domains.
	artListHTML := assertNoEmptyHref("artifacts", "artifacts.html", BuildArtifactsView(in))
	if strings.Contains(artListHTML, "/artifacts/domains") {
		t.Errorf("LocalMode artifacts.html with empty HubOrigin must not emit /artifacts/domains")
	}

	// Artifact detail across preview, versions, files, and sharing tabs.
	for _, tab := range []string{"preview", "versions", "files"} {
		artDetail, _ := BuildArtifactDetailView(in, slug, tab, 0)
		artHTML := assertNoEmptyHref("artifact-"+tab, "artifact.html", artDetail)
		if strings.Contains(artHTML, "Export .zip") {
			t.Errorf("LocalMode artifact.html (%s) with empty HubOrigin must omit Export .zip", tab)
		}
	}
	sharingArt, _ := BuildArtifactDetailView(in, slug, "preview", 0)
	sharingArt.Tab = "sharing"
	sharingArt.Public = true
	assertNoEmptyHref("artifact-sharing", "artifact.html", sharingArt)

	// Subagents + Subagent detail.
	assertNoEmptyHref("subagents", "subagents.html", BuildSubagentsView(in))
	subDetail, _ := BuildSubagentDetailView(in, subSlug)
	assertNoEmptyHref("subagent", "subagent.html", subDetail)

	// Desktop This machine (both InDesktopApp true and false).
	tmPage := BuildLocalPage(in, "/_desktop/this-machine", "This machine", "global", false)
	assertNoEmptyHref("desktop-this-machine-true", "desktop_this_machine.html", DesktopThisMachinePage{Page: tmPage, InDesktopApp: true})
	assertNoEmptyHref("desktop-this-machine-false", "desktop_this_machine.html", DesktopThisMachinePage{Page: tmPage, InDesktopApp: false})

	// Not found page must prefix Back to Home with Base.
	nfPage := BuildLocalPage(in, "/missing", "Not found", "global", false)
	nfHTML := assertNoEmptyHref("not_found", "not_found.html", NotFoundPage{Page: nfPage})
	if !strings.Contains(nfHTML, `href="`+testHexBase+`/"`) {
		t.Errorf("LocalMode not_found.html must prefix Back to Home link with Base")
	}
}

func TestBuildSkillFileViewGuardsEmptyPathAndSymlinks(t *testing.T) {
	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, "skills", "safe-skill")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outsideFile := filepath.Join(tmp, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(skillDir, "escape.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	slug, err := kernel.NewSlug("safe-skill")
	if err != nil {
		t.Fatalf("NewSlug(safe-skill): %v", err)
	}

	// Empty Path must return a calm notice without trying to read cwd.
	emptyIn := LocalInput{
		Base: testHexBase,
		Catalog: &catalog.StoreCatalog{
			Skills: []catalog.Skill{{
				Name:  slug,
				Home:  catalog.PrivateHome(),
				Path:  "",
				Files: []string{"escape.txt"},
			}},
		},
	}
	vEmpty, ok := BuildSkillFileView(emptyIn, catalog.PrivateHome(), slug, "escape.txt")
	if !ok {
		t.Fatal("BuildSkillFileView(empty path) returned !ok")
	}
	if vEmpty.Notice == "" || vEmpty.Text != "" {
		t.Errorf("empty Path should show notice and empty text, got notice=%q text=%q", vEmpty.Notice, vEmpty.Text)
	}

	// Symlink inside skill folder must be refused by safefs.OpenRoot + ReadFileCapped.
	symIn := LocalInput{
		Base: testHexBase,
		Catalog: &catalog.StoreCatalog{
			Skills: []catalog.Skill{{
				Name:  slug,
				Home:  catalog.PrivateHome(),
				Path:  filepath.Join(skillDir, "SKILL.md"),
				Files: []string{"escape.txt"},
			}},
		},
	}
	vSym, ok := BuildSkillFileView(symIn, catalog.PrivateHome(), slug, "escape.txt")
	if !ok {
		t.Fatal("BuildSkillFileView(symlink) returned !ok")
	}
	if strings.Contains(vSym.Text, "top-secret") || vSym.Notice == "" {
		t.Errorf("symlink file must be refused, got notice=%q text=%q", vSym.Notice, vSym.Text)
	}
}

func TestAgentHelpersSanitizeAndGroupedScopes(t *testing.T) {
	fakeTok := "ghp_" + strings.Repeat("Q1w2E3r4T", 4)
	gotErr := SanitizeAgentError("sync failed on /home/alice/.openbot/openbot.db\nwith bearer " + fakeTok)
	if strings.Contains(gotErr, fakeTok) || strings.Contains(gotErr, "/home/alice") || strings.ContainsRune(gotErr, '\n') {
		t.Fatalf("SanitizeAgentError leaked sensitive data: %q", gotErr)
	}
	if !strings.Contains(gotErr, "[path]") {
		t.Fatalf("SanitizeAgentError expected [path] placeholder, got %q", gotErr)
	}

	slashTok := "/K7MDENGbPxRfiCYEXAMPLEKEYwJalrXUtnFEMIab"
	b64Short := "dXNlcjpwYXNz"
	b64Long := "QWxhZGRpbjpvcGVuIHNlc2FtZQ=="
	jwtTok := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJlMDA"
	pemSample := "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEAabc\n-----END RSA " + "PRIVATE KEY-----"
	cases := []struct {
		name      string
		in        string
		wantSub   []string
		forbidSub []string
	}{
		{
			name:      "Bearer with tab and short token",
			in:        "auth failed: Bearer\tmyShortTok123",
			wantSub:   []string{"Bearer ••••"},
			forbidSub: []string{"myShortTok123", "\t"},
		},
		{
			name:      "URL userinfo stripped",
			in:        "dial failed for https://alice:hunter2pass@openbot.example.test/mcp",
			wantSub:   []string{"https://••••@openbot.example.test/mcp"},
			forbidSub: []string{"alice", "hunter2pass"},
		},
		{
			name:      "Authorization Basic long and short base64",
			in:        "rejected Authorization: Basic " + b64Long + " and Basic " + b64Short,
			wantSub:   []string{"Basic ••••"},
			forbidSub: []string{b64Long, b64Short},
		},
		{
			name:      "tokens containing slash, JWT, and PEM",
			in:        "bad creds " + slashTok + " " + jwtTok + " " + pemSample,
			wantSub:   []string{"••••"},
			forbidSub: []string{slashTok, jwtTok, "MIIEowIBAAKCAQEAabc", "PRIVATE KEY"},
		},
		{
			name:      "embedded prefixed filesystem paths",
			in:        "err open(/home/alice/.openbot/openbot.db) sqlite3:/Users/alice/.openbot/db file:///home/alice/.openbot db=/home/alice/.openbot/state.db",
			wantSub:   []string{"open([path])", "sqlite3:[path]", "file://[path]", "db=[path]"},
			forbidSub: []string{"/home/alice", "/Users/alice", "openbot.db"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeAgentError(tc.in)
			for _, w := range tc.wantSub {
				if !strings.Contains(got, w) {
					t.Errorf("SanitizeAgentError(%q) = %q, want substring %q", tc.in, got, w)
				}
			}
			for _, bad := range tc.forbidSub {
				if strings.Contains(got, bad) {
					t.Errorf("SanitizeAgentError(%q) = %q, must not contain %q", tc.in, got, bad)
				}
			}
		})
	}

	projects := []catalog.ProjectView{{Project: kernel.Slug("shop")}}
	workspaces := []coreagents.WorkspaceView{{
		Config: coreagents.WorkspaceConfig{
			Slug:        kernel.Slug("openbot-ops"),
			Provider:    coreagents.ProviderOpenBot,
			DisplayName: "OpenBot · Ops",
			Mode:        coreagents.SyncModeBackup,
		},
	}}

	if sc := NormalizeScopeParam("/instructions", projects, workspaces, "project:shop"); sc != "shop" {
		t.Fatalf("NormalizeScopeParam(project:shop) = %q, want shop", sc)
	}
	if sc := NormalizeScopeParam("/instructions", projects, workspaces, "agent:openbot-ops"); sc != "agent:openbot-ops" {
		t.Fatalf("NormalizeScopeParam(agent:openbot-ops) = %q", sc)
	}
	if sc := NormalizeScopeParam("/instructions", projects, workspaces, "agent:../bad"); sc != "global" {
		t.Fatalf("NormalizeScopeParam(agent:../bad) = %q, want global", sc)
	}
	if sc := NormalizeScopeParam("/skills", projects, workspaces, "agent:openbot-ops"); sc != "global" {
		t.Fatalf("NormalizeScopeParam(/skills, agent:...) = %q, want global", sc)
	}

	_, groups := BuildScopeChoicesAndGroups("/memory", projects, workspaces, "agent:openbot-ops")
	if len(groups) != 3 || groups[0].Label != "Global" || groups[1].Label != "Projects" || groups[2].Label != "Agents" {
		t.Fatalf("unexpected scope groups: %#v", groups)
	}
	if !groups[2].Choices[0].Checked || groups[2].Choices[0].Value != "agent:openbot-ops" {
		t.Fatalf("expected agent option checked, got %#v", groups[2].Choices[0])
	}

	// Routine files are included in WorkspaceAllFiles in deterministic order,
	// labeled "Routine", excluded from Instructions/Memory agent views, and counted on view structs.
	wsWithRoutines := coreagents.WorkspaceView{
		Config: coreagents.WorkspaceConfig{
			Slug:        kernel.Slug("openbot-ops"),
			Provider:    coreagents.ProviderOpenBot,
			DisplayName: "OpenBot · Ops",
			Mode:        coreagents.SyncModeBackup,
		},
		Instructions: &coreagents.WorkspaceFile{
			RelPath: coreagents.InstructionsFile,
			Name:    "INSTRUCTIONS",
			Kind:    coreagents.FileKindInstruction,
			Body:    kernel.NewUntrusted(kernel.Markdown("# Instructions\n")),
		},
		Channels: []coreagents.WorkspaceFile{{
			RelPath: "channels/ops.md",
			Name:    "ops",
			Kind:    coreagents.FileKindChannel,
			Body:    kernel.NewUntrusted(kernel.Markdown("# Ops\n")),
		}},
		Routines: []coreagents.WorkspaceFile{{
			RelPath: "routines/daily-brief.md",
			Name:    "daily-brief",
			Kind:    coreagents.FileKindRoutine,
			Body:    kernel.NewUntrusted(kernel.Markdown("# Daily Brief\n\nCheck overnight alerts.\n")),
		}},
		SkillsDoc: &coreagents.WorkspaceFile{
			RelPath: coreagents.SkillsDocFile,
			Name:    "skills",
			Kind:    coreagents.FileKindSkills,
			Body:    kernel.NewUntrusted(kernel.Markdown("# Skills\n")),
		},
	}

	all := WorkspaceAllFiles(&wsWithRoutines)
	if len(all) != 4 {
		t.Fatalf("WorkspaceAllFiles len = %d, want 4", len(all))
	}
	wantOrder := []string{"INSTRUCTIONS.md", "channels/ops.md", "routines/daily-brief.md", "skills.md"}
	for i, want := range wantOrder {
		if all[i].RelPath != want {
			t.Fatalf("WorkspaceAllFiles[%d] = %q, want %q", i, all[i].RelPath, want)
		}
	}
	routineFile := wsWithRoutines.Routines[0]
	if got := AgentFileKindLabel(routineFile); got != "Routine" {
		t.Fatalf("AgentFileKindLabel(routine) = %q, want Routine", got)
	}
	if IsAgentInstructionFile(routineFile) {
		t.Fatal("IsAgentInstructionFile must exclude FileKindRoutine")
	}
	if IsAgentMemoryFile(routineFile) {
		t.Fatal("IsAgentMemoryFile must exclude FileKindRoutine")
	}

	in := LocalInput{
		Catalog: &catalog.StoreCatalog{
			Workspaces: []coreagents.WorkspaceView{wsWithRoutines},
		},
	}
	listPage := BuildAgentsView(in)
	if len(listPage.V.Rows) != 1 || listPage.V.Rows[0].RoutineCount != 1 || listPage.V.Rows[0].FileCount != 4 {
		t.Fatalf("BuildAgentsView row counts = %+v, want RoutineCount=1 FileCount=4", listPage.V.Rows)
	}
	detailPage, found := BuildAgentDetailView(in, kernel.Slug("openbot-ops"), "routines/daily-brief.md")
	if !found || detailPage.V.RoutineCount != 1 || detailPage.V.Selected == nil || detailPage.V.Selected.KindLabel != "Routine" {
		t.Fatalf("BuildAgentDetailView routine = (found=%v, count=%d, selected=%+v)", found, detailPage.V.RoutineCount, detailPage.V.Selected)
	}
}

func TestRoutineConfigSecretWithholdingListAndDetail(t *testing.T) {
	eng := DefaultEngine()
	fakeSecret := "sk-ant-" + "api03-" + strings.Repeat("K", 44) // pre-commit:allow-secret (synthetic secret withholding test)

	baseCfg := func() coreroutines.RoutineConfig {
		return coreroutines.RoutineConfig{
			Schema:  coreroutines.SchemaVersion,
			Slug:    kernel.Slug("devbox-secret-check-123456"),
			Source:  coreroutines.SourceT3,
			Machine: "devbox",
			Title:   "Clean Title",
			Project: "mixtape",
			Enabled: true,
			Schedule: coreroutines.ScheduleSpec{
				Type:    coreroutines.ScheduleInterval,
				EveryMS: 60000,
			},
		}
	}

	cases := []struct {
		name   string
		mutate func(*coreroutines.RoutineConfig)
	}{
		{
			name: "secret in Schedule.Cron",
			mutate: func(c *coreroutines.RoutineConfig) {
				c.Schedule = coreroutines.ScheduleSpec{Type: coreroutines.ScheduleCron, Cron: "0 9 * * * " + fakeSecret}
			},
		},
		{
			name: "secret in Schedule.Event",
			mutate: func(c *coreroutines.RoutineConfig) {
				c.Schedule = coreroutines.ScheduleSpec{Type: coreroutines.ScheduleEvent, Event: "deploy:" + fakeSecret}
			},
		},
		{
			name: "secret in Schedule.RunAt",
			mutate: func(c *coreroutines.RoutineConfig) {
				c.Schedule = coreroutines.ScheduleSpec{Type: coreroutines.ScheduleOnce, RunAt: "2026-12-25T09:00:00Z " + fakeSecret}
			},
		},
		{
			name: "secret in Schedule.TimeOfDay",
			mutate: func(c *coreroutines.RoutineConfig) {
				c.Schedule = coreroutines.ScheduleSpec{Type: coreroutines.ScheduleFixedTime, TimeOfDay: fakeSecret}
			},
		},
		{
			name: "secret in Title",
			mutate: func(c *coreroutines.RoutineConfig) {
				c.Title = "Leak " + fakeSecret
			},
		},
		{
			name: "secret in Machine",
			mutate: func(c *coreroutines.RoutineConfig) {
				c.Machine = fakeSecret
			},
		},
		{
			name: "secret in Project",
			mutate: func(c *coreroutines.RoutineConfig) {
				c.Project = fakeSecret
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseCfg()
			tc.mutate(&cfg)
			rv := coreroutines.RoutineView{
				Config: cfg,
				Prompt: &coreroutines.RoutineFile{
					RelPath: coreroutines.PromptFile,
					Body:    kernel.NewUntrusted("Safe prompt text."),
				},
			}

			// 1. List view (shared by Hub and offline Desktop).
			listView := BuildRoutinesListView([]coreroutines.RoutineView{rv}, nil, false, "", nil)
			if len(listView.GlobalRows) != 1 {
				t.Fatalf("expected 1 GlobalRow, got %d", len(listView.GlobalRows))
			}
			row := listView.GlobalRows[0]
			if row.Title != string(cfg.Slug) || row.Machine != "" || row.Project != "" || row.ScheduleText != "Withheld" {
				t.Fatalf("list row did not withhold config fields: %+v", row)
			}
			listHTML, err := eng.RenderString("routines.html", RoutinesPage{
				Page: samplePage("/routines", "Routines"),
				V:    listView,
			})
			if err != nil {
				t.Fatalf("render routines.html: %v", err)
			}
			if strings.Contains(listHTML, fakeSecret) {
				t.Fatalf("routines.html leaked raw secret from %s", tc.name)
			}

			// 2. Detail view model (Hub).
			det := BuildRoutineDetailViewModel(&rv, "Safe prompt text.", "", false, nil, "", "", nil)
			if !det.ConfigWithheld || det.ScheduleText != "" || det.ScheduleType != "Withheld" || det.Title != string(cfg.Slug) {
				t.Fatalf("detail view model did not withhold config: ConfigWithheld=%v ScheduleText=%q ScheduleType=%q Title=%q", det.ConfigWithheld, det.ScheduleText, det.ScheduleType, det.Title)
			}
			hubDetPage := samplePage("/routines", det.Title)
			hubDetPage.Totals = det.ScheduleText
			hubDetHTML, err := eng.RenderString("routine_detail.html", RoutineDetailPage{
				Page: hubDetPage,
				V:    det,
			})
			if err != nil {
				t.Fatalf("render hub routine_detail.html: %v", err)
			}
			if strings.Contains(hubDetHTML, fakeSecret) {
				t.Fatalf("hub routine_detail.html leaked raw secret from %s", tc.name)
			}

			// 3. Offline Desktop localui builder (BuildLocalRoutinesList + BuildLocalRoutineDetail).
			localIn := LocalInput{
				Base:      testHexBase,
				HubOrigin: testHubOrigin,
				Catalog:   &catalog.StoreCatalog{Routines: []coreroutines.RoutineView{rv}},
			}
			localList := BuildLocalRoutinesList(localIn, "")
			localListHTML, err := eng.RenderString("routines.html", localList)
			if err != nil {
				t.Fatalf("render local routines.html: %v", err)
			}
			if strings.Contains(localListHTML, fakeSecret) {
				t.Fatalf("local routines.html leaked raw secret from %s", tc.name)
			}

			localDet, ok := BuildLocalRoutineDetail(localIn, cfg.Slug)
			if !ok {
				t.Fatalf("BuildLocalRoutineDetail returned !ok")
			}
			if localDet.Page.Totals != "" || localDet.Page.Title != string(cfg.Slug) || !localDet.V.ConfigWithheld {
				t.Fatalf("BuildLocalRoutineDetail leaked metadata: Totals=%q Title=%q Withheld=%v", localDet.Page.Totals, localDet.Page.Title, localDet.V.ConfigWithheld)
			}
			localDetHTML, err := eng.RenderString("routine_detail.html", localDet)
			if err != nil {
				t.Fatalf("render local routine_detail.html: %v", err)
			}
			if strings.Contains(localDetHTML, fakeSecret) {
				t.Fatalf("local routine_detail.html leaked raw secret from %s", tc.name)
			}
		})
	}
}

func TestAgentDetailViewWithholdsHandCommittedRoutineSecret(t *testing.T) {
	tmp := t.TempDir()
	fakeSecret := "ghp_" + strings.Repeat("R7t8Y9u0I", 4) // pre-commit:allow-secret (synthetic secret withholding test)
	rtRel := "routines/secret-routine.md"
	wsDir := filepath.Join(tmp, "workspaces", "openbot-ops")
	if err := os.MkdirAll(filepath.Join(wsDir, "routines"), 0o750); err != nil {
		t.Fatal(err)
	}
	diskContent := "# Secret Routine\n\ntoken=" + fakeSecret + "\n"
	if err := os.WriteFile(filepath.Join(wsDir, "routines", "secret-routine.md"), []byte(diskContent), 0o600); err != nil {
		t.Fatal(err)
	}

	ws := coreagents.WorkspaceView{
		Config: coreagents.WorkspaceConfig{
			Slug:        kernel.Slug("openbot-ops"),
			Provider:    coreagents.ProviderOpenBot,
			DisplayName: "OpenBot · Ops",
			Mode:        coreagents.SyncModeBackup,
		},
		Routines: []coreagents.WorkspaceFile{{
			RelPath: rtRel,
			Name:    "secret-routine",
			Kind:    coreagents.FileKindRoutine,
			Path:    filepath.Join(wsDir, "routines", "secret-routine.md"),
			Body:    kernel.NewUntrusted(kernel.Markdown(diskContent)),
		}},
	}

	in := LocalInput{
		Base:         testHexBase,
		HubOrigin:    testHubOrigin,
		KnowledgeDir: tmp,
		Catalog:      &catalog.StoreCatalog{Workspaces: []coreagents.WorkspaceView{ws}},
	}
	detailPage, found := BuildAgentDetailView(in, kernel.Slug("openbot-ops"), rtRel)
	if !found || detailPage.V.Selected == nil {
		t.Fatalf("BuildAgentDetailView returned found=%v selected=%v", found, detailPage.V.Selected)
	}
	if !detailPage.V.Selected.BodyWithheld || detailPage.V.Selected.BodyHTML != "" {
		t.Fatalf("expected BodyWithheld=true and empty BodyHTML, got withheld=%v html=%q", detailPage.V.Selected.BodyWithheld, detailPage.V.Selected.BodyHTML)
	}

	eng := DefaultEngine()
	html, err := eng.RenderString("agent_detail.html", detailPage)
	if err != nil {
		t.Fatalf("render agent_detail.html: %v", err)
	}
	if strings.Contains(html, fakeSecret) {
		t.Fatalf("agent_detail.html leaked raw secret from routines/secret-routine.md")
	}
	if !strings.Contains(html, "File withheld:") || !strings.Contains(html, "routines/secret-routine.md") {
		t.Fatalf("agent_detail.html missing withheld alert for routines/secret-routine.md")
	}
}

func TestReadRoutineFilesSafeChecksOpenedGateFD(t *testing.T) {
	tmp := t.TempDir()
	slug := kernel.Slug("gate-check-routine")
	rtDir := filepath.Join(tmp, coreroutines.RoutinesDir, string(slug))
	if err := os.MkdirAll(rtDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, coreroutines.PromptFile), []byte("Safe prompt.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gatePath := filepath.Join(rtDir, coreroutines.GateScriptFile)
	if err := os.WriteFile(gatePath, []byte("#!/bin/sh\necho ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prompt, gate, hasGate, err := ReadRoutineFilesSafe(tmp, slug)
	if err != nil || !hasGate || prompt != "Safe prompt.\n" || !strings.Contains(gate, "echo ok") {
		t.Fatalf("ReadRoutineFilesSafe(0600) = (%q, %q, %v, %v)", prompt, gate, hasGate, err)
	}

	// Executable gate.sh (0755) must be refused.
	if chErr := os.Chmod(gatePath, 0o755); chErr != nil { // #nosec G302 -- intentional executable bit test
		t.Fatal(chErr)
	}
	if _, _, _, execErr := ReadRoutineFilesSafe(tmp, slug); execErr == nil {
		t.Fatalf("ReadRoutineFilesSafe accepted executable gate.sh (0755)")
	}

	// Symlinked gate.sh must be refused.
	outside := filepath.Join(t.TempDir(), "outside.sh")
	if wErr := os.WriteFile(outside, []byte("OUTSIDE"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if rmErr := os.Remove(gatePath); rmErr != nil {
		t.Fatal(rmErr)
	}
	if symErr := os.Symlink(outside, gatePath); symErr != nil {
		t.Fatal(symErr)
	}
	if _, _, _, symReadErr := ReadRoutineFilesSafe(tmp, slug); symReadErr == nil {
		t.Fatalf("ReadRoutineFilesSafe followed symlinked gate.sh")
	}
}

func TestBuildAgentLocalUIReadOnlyTwoWayPillAndConflicts(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, coreagents.WorkspacesDir, "grok-local")
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	instrBody := "# Grok Local\n\nConcise answers.\n"
	if err := os.WriteFile(filepath.Join(wsDir, "INSTRUCTIONS.md"), []byte(instrBody), 0o600); err != nil {
		t.Fatal(err)
	}

	ws := coreagents.WorkspaceView{
		Config: coreagents.WorkspaceConfig{
			Slug:        kernel.Slug("grok-local"),
			Provider:    coreagents.ProviderGrokBot,
			DisplayName: "Grok Local",
			Mode:        coreagents.SyncModeTwoWay,
			Machine:     "workstation",
		},
		Instructions: &coreagents.WorkspaceFile{
			RelPath: "INSTRUCTIONS.md",
			Name:    "INSTRUCTIONS.md",
			Kind:    coreagents.FileKindInstruction,
			Path:    filepath.Join(wsDir, "INSTRUCTIONS.md"),
			Body:    kernel.NewUntrusted(kernel.Markdown(instrBody)),
		},
	}

	in := LocalInput{
		Base:         testHexBase,
		HubOrigin:    testHubOrigin,
		KnowledgeDir: tmp,
		Catalog:      &catalog.StoreCatalog{Workspaces: []coreagents.WorkspaceView{ws}},
		AgentConflictCounts: map[kernel.Slug]int{
			kernel.Slug("grok-local"): 2,
		},
	}

	listPage := BuildAgentsView(in)
	if len(listPage.V.Rows) != 1 || listPage.V.Rows[0].ModeLabel != "Two-way sync" || listPage.V.Rows[0].ConflictCount != 2 {
		t.Fatalf("unexpected local list row: %+v", listPage.V.Rows)
	}

	detailPage, found := BuildAgentDetailView(in, kernel.Slug("grok-local"), "")
	if !found {
		t.Fatal("BuildAgentDetailView not found")
	}
	if detailPage.V.ModeLabel != "Two-way sync" || detailPage.V.ConflictCount != 2 {
		t.Fatalf("unexpected local detail mode/conflicts: mode=%q conflicts=%d", detailPage.V.ModeLabel, detailPage.V.ConflictCount)
	}

	eng := DefaultEngine()
	html, err := eng.RenderString("agent_detail.html", detailPage)
	if err != nil {
		t.Fatalf("render agent_detail.html: %v", err)
	}
	for _, want := range []string{
		"Two-way sync",
		"2 conflicts",
		"2 open sync conflicts waiting on Hub.",
		"Manage on Hub",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("localui agent_detail.html missing %q", want)
		}
	}
	for _, forbidden := range []string{
		`action="/agents/grok-local/mode"`,
		`action="/agents/grok-local/push"`,
		`action="/agents/grok-local/conflicts/resolve"`,
		`data-push-modal`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("localui agent_detail.html must remain read-only, found %q", forbidden)
		}
	}
}

func TestLocalNavNoStandaloneRoutines(t *testing.T) {
	in := LocalInput{
		Base:      testHexBase,
		HubOrigin: testHubOrigin,
		Catalog: &catalog.StoreCatalog{
			Workspaces: []coreagents.WorkspaceView{
				{
					Config: coreagents.WorkspaceConfig{
						Slug:        kernel.Slug("openbot-ops"),
						DisplayName: "OpenBot · Ops",
					},
				},
			},
		},
	}

	for _, sec := range []string{"/agents", "/settings", "/routines"} {
		nav := BuildLocalNav(in, sec, "global")
		foundAgents := false
		for _, item := range nav {
			if item.Label == "Routines" || item.Href == "/routines" {
				t.Fatalf("BuildLocalNav(%q) must not contain standalone Routines nav item", sec)
			}
			if item.Label == "Agents" {
				foundAgents = true
				wantActive := sec == "/agents"
				if item.Active != wantActive {
					t.Fatalf("BuildLocalNav(%q) Agents active=%v, want %v", sec, item.Active, wantActive)
				}
				if item.Badge != 0 {
					t.Fatalf("BuildLocalNav(%q) Agents badge=%d, want 0", sec, item.Badge)
				}
			}
		}
		if !foundAgents {
			t.Fatalf("BuildLocalNav(%q) missing Agents nav item", sec)
		}
	}
}
