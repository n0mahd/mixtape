package web_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// TestWebDesktopParityContract verifies 1:1 structural and semantic parity
// between rendered Web Hub HTML and GET /api/ui/screen JSON across all 12
// canonical routes using a single populated Hub fixture (zero Playwright, <2s).
func TestWebDesktopParityContract(t *testing.T) {
	env := newPopulatedParityHub(t)

	routes := []string{
		"/",
		"/cookies",
		"/skills",
		"/hooks",
		"/mcp",
		"/settings",
		"/machines",
		"/memory",
		"/instructions",
		"/board",
		"/agents",
		"/artifacts",
	}

	docs := make(map[string]*html.Node, len(routes))
	scrs := make(map[string]coreui.Screen, len(routes))

	for _, route := range routes {
		t.Run(route, func(t *testing.T) {
			htmlResp, htmlBody := env.do(http.MethodGet, route, nil, map[string]string{"Accept": "text/html"})
			if htmlResp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s HTML status = %d, want 200 (body=%s)", route, htmlResp.StatusCode, htmlBody)
			}
			if strings.TrimSpace(htmlBody) == "" {
				t.Fatalf("GET %s HTML returned empty body", route)
			}
			doc, err := html.Parse(strings.NewReader(htmlBody))
			if err != nil {
				t.Fatalf("parse HTML for %s: %v", route, err)
			}
			if strings.TrimSpace(htmlTitle(doc)) == "" {
				t.Fatalf("GET %s HTML has empty <title>", route)
			}

			apiPath := "/api/ui/screen?path=" + url.QueryEscape(route)
			apiResp, apiBody := env.do(http.MethodGet, apiPath, nil, map[string]string{"Accept": "application/json"})
			if apiResp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200 (body=%s)", apiPath, apiResp.StatusCode, apiBody)
			}
			var scr coreui.Screen
			if err := json.Unmarshal([]byte(apiBody), &scr); err != nil {
				t.Fatalf("unmarshal %s: %v", apiPath, err)
			}
			if strings.TrimSpace(scr.Title) == "" {
				t.Fatalf("GET %s JSON has empty Screen.Title", apiPath)
			}
			if len(scr.Sections) == 0 && scr.Board == nil {
				t.Fatalf("GET %s JSON has empty Screen content (no sections or board)", apiPath)
			}

			assertNavParity(t, route, doc, scr)

			docs[route] = doc
			scrs[route] = scr
		})
	}

	t.Run("home-parity", func(t *testing.T) {
		assertHomeParity(t, docs["/"], scrs["/"])
	})

	t.Run("cookies-on-parity", func(t *testing.T) {
		assertCookiesOnParity(t, docs["/cookies"], scrs["/cookies"])
	})

	t.Run("hooks-edit-proposal-parity", func(t *testing.T) {
		assertHooksEditProposalParity(t, docs["/hooks"], scrs["/hooks"])
	})

	t.Run("catalog-clean-rows-no-neutral-dots-parity", func(t *testing.T) {
		assertCatalogCleanRowsParity(t, docs, scrs)
	})

	t.Run("settings-updates-parity", func(t *testing.T) {
		assertSettingsUpdatesParity(t, docs["/settings"], scrs["/settings"])
	})

	t.Run("all-12-routes-rows-and-labels-parity", func(t *testing.T) {
		assertRemainingRoutesParity(t, docs, scrs)
	})

	t.Run("paused-sync-and-attention-parity", func(t *testing.T) {
		assertPausedSyncAndAttentionParity(t, env)
	})
}

func newPopulatedParityHub(t *testing.T) *testHubEnv {
	t.Helper()
	env := newTestHub(t)
	env.enrolAndSignIn()

	knowledge := env.state.Sources.Knowledge
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(knowledge, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	// 1 skill, 1 instruction, 1 memory note, 1 live hook, 1 MCP server, 1 agent workspace.
	writeFile("skills/code-review/SKILL.md", "---\nname: code-review\ndescription: Review code cleanly\n---\n\n# Code Review\n\nCheck diffs carefully.\n")
	writeFile("AGENTS.md", "# Global Rules\n\nKeep changes minimal and tested.\n")
	writeFile("memory/prefs.md", "---\ndescription: User preferences\n---\n\nPrefer Go standard library.\n")
	writeFile("hooks/lint-check/hook.toml", "description = \"Run lint checks\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\nenabled = true\n")
	writeFile("hooks/lint-check/run.sh", "#!/bin/sh\necho old-lint\n")
	writeFile("mcp.toml", "[servers.fs]\ncommand = \"npx\"\nargs = [\"-y\", \"server-fs\"]\ndescription = \"Local FS server\"\n")

	repo, err := git.Open(knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{
		"skills/code-review/SKILL.md",
		"AGENTS.md",
		"memory/prefs.md",
		"hooks/lint-check/hook.toml",
		"hooks/lint-check/run.sh",
		"mcp.toml",
	}, "Seed parity fixture", ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("repo.Close: %v", cErr)
	}
	seedAgentWorkspace(t, env, "helper-bot", "Helper Bot", map[string]string{
		"INSTRUCTIONS.md": "# Helper Bot\n\nAssist with triage.\n",
	})

	// 1 pending hook EDIT proposal targeting live hooks/lint-check (no EditTarget/HookBase
	// so live hooks/<slug>/hook.toml detection is exercised end-to-end).
	propFiles := []catalog.ProposalFile{
		{
			Path:    "hook.toml",
			Content: base64.StdEncoding.EncodeToString([]byte("description = \"Run lint checks\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\nenabled = true\n")),
		},
		{
			Path:       "run.sh",
			Content:    base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\necho new-lint\n")),
			Executable: true,
		},
	}
	nowU64 := uint64(max(time.Now().Unix(), 1)) // #nosec G115 -- non-negative unix timestamp
	if _, _, subErr := env.state.Writer.Proposals.SubmitAgent("laptop", catalog.NewProposal{
		Key:   "11111111111111111111111111111111",
		Kind:  catalog.ProposalHook,
		Name:  "lint-check",
		Found: "hooks/lint-check",
		Files: propFiles,
	}, hubapi.AgentStageMeta{}, nowU64); subErr != nil {
		t.Fatalf("Proposals.SubmitAgent: %v", subErr)
	}

	// Cookies ON: source with consent + 2 browsers, sink with open browser, 1 synced + 1 blocked domain.
	st := env.state.Writer.Settings()
	st.Cookies = true
	if err = env.state.Writer.SaveSettings(st); err != nil {
		t.Fatalf("SaveSettings(Cookies=true): %v", err)
	}
	if err = env.state.Cookies.On(); err != nil {
		t.Fatalf("Cookies.On: %v", err)
	}
	srcCl, err := env.state.Writer.Clients.Pair("cookie-source", "dev", "")
	if err != nil {
		t.Fatalf("Pair cookie-source: %v", err)
	}
	snkCl, err := env.state.Writer.Clients.Pair("cookie-sink", "dev", "")
	if err != nil {
		t.Fatalf("Pair cookie-sink: %v", err)
	}
	if err = env.state.Cookies.SetRole(srcCl.ID, cookies.RoleSource, nil); err != nil {
		t.Fatalf("SetRole source: %v", err)
	}
	if err = env.state.Cookies.SetRole(snkCl.ID, cookies.RoleSink, nil); err != nil {
		t.Fatalf("SetRole sink: %v", err)
	}
	if _, err = env.state.Cookies.Sync(srcCl.ID, true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
		Browsers: []string{cookies.BrowserChromium.Slug(), cookies.BrowserFirefox.Slug()},
	}); err != nil {
		t.Fatalf("Cookies.Sync source: %v", err)
	}
	if _, err = env.state.Cookies.Sync(snkCl.ID, true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Sink:     &cookies.SinkStatus{Browser: cookies.BrowserChromium, Open: true},
	}); err != nil {
		t.Fatalf("Cookies.Sync sink: %v", err)
	}
	if err = env.state.Cookies.Keep("example.com", nil); err != nil {
		t.Fatalf("Cookies.Keep: %v", err)
	}
	if err = env.state.Cookies.Revoke("blocked.example", nil); err != nil {
		t.Fatalf("Cookies.Revoke: %v", err)
	}

	// 1 faulted machine.
	faultCl, err := env.state.Writer.Clients.Pair("faulty-box", "dev", "")
	if err != nil {
		t.Fatalf("Pair faulty-box: %v", err)
	}
	if _, err = env.state.Writer.Clients.Record(faultCl.ID, &catalog.Report{
		ProblemItems: []catalog.ReportedProblem{{
			Kind: catalog.ProblemBuildRolledBack{},
			Text: "the mxtp build rolled back on faulty-box",
		}},
	}, hubapi.ClientBuild{}); err != nil {
		t.Fatalf("Clients.Record faulty-box: %v", err)
	}

	// 1 live artifact.
	artSlug, err := artifacts.NewSiteSlug("demo-site")
	if err != nil {
		t.Fatalf("NewSiteSlug: %v", err)
	}
	artBody := []byte("<!doctype html><html><body><h1>Demo</h1></body></html>")
	blobID, err := env.state.Artifacts.PutBlob(artifacts.OwnerPublisher(), nil, uint64(len(artBody)), bytes.NewReader(artBody))
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	artTitle := "Demo Site"
	artMsg := "initial"
	started, err := env.state.Artifacts.Start(artifacts.OwnerPublisher(), artifacts.PublishStart{
		Slug:    artSlug.String(),
		Title:   &artTitle,
		Files:   []artifacts.WireFile{{Path: "index.html", SHA256: blobID, Size: uint64(len(artBody))}},
		Message: &artMsg,
		Target:  artifacts.TargetLive,
	})
	if err != nil {
		t.Fatalf("Artifacts.Start: %v", err)
	}
	if _, err = env.state.Artifacts.Finish(artifacts.OwnerPublisher(), artifacts.PublishFinish{Draft: started.Draft}); err != nil {
		t.Fatalf("Artifacts.Finish: %v", err)
	}

	// 1 Board WaitingOnYou item.
	if _, err = env.state.Board.UpsertReport(board.MachineReport{
		SchemaVersion: board.SchemaVersion,
		MachineID:     "laptop",
		MachineName:   "laptop",
		CollectedAt:   uint64(max(time.Now().Unix(), 1)), // #nosec G115 -- non-negative unix timestamp
		Projects:      []board.Project{{ProjectID: "proj-1", Title: "DemoProj", RepoName: "demo"}},
		WaitingOnYou: []board.NeedItem{{
			ID:           "need-1",
			MachineID:    "laptop",
			MachineName:  "laptop",
			ThreadID:     "thr-1",
			ProjectTitle: "DemoProj",
			Kind:         board.BlockerApprovalRequest,
			Headline:     "Approve deploy plan",
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		}},
	}); err != nil {
		t.Fatalf("Board.UpsertReport: %v", err)
	}

	// HubUpdater reporting LatestVersion == CurrentVersion ("0.1.4" == "v0.1.4").
	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/v0.1.4", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(relSrv.Close)
	relSrc, err := webauth.ParseReleaseOverride(relSrv.URL+"/releases/latest", true)
	if err != nil {
		t.Fatalf("ParseReleaseOverride: %v", err)
	}
	upd := webauth.NewHubUpdater(webauth.HubUpdaterConfig{
		CurrentVersion: "0.1.4",
		HostTarget:     "linux-amd64",
		StateDir:       env.stateDir,
		Source:         relSrc,
	})
	upd.CheckLatest(context.Background(), false)
	env.state.HubUpdater = upd

	env.state.Invalidate()
	return env
}

// ---------------------------------------------------------------- Parity Assertions

type parsedNavItem struct {
	Label string
	Route string
	Sep   bool
	Badge int
}

func assertNavParity(t *testing.T, route string, doc *html.Node, scr coreui.Screen) {
	t.Helper()
	htmlNav := parseHTMLRailNav(doc)
	var jsonNav []parsedNavItem
	for _, n := range scr.Shell.Nav {
		if n.ID == "home" || n.ID == "settings" || n.ID == "this-machine" {
			continue
		}
		jsonNav = append(jsonNav, parsedNavItem{
			Label: n.Label,
			Route: stripQuery(n.Route),
			Sep:   n.Sep,
			Badge: n.Count,
		})
	}
	if len(htmlNav) == 0 {
		t.Fatalf("%s: parsed zero HTML rail nav items", route)
	}
	if len(htmlNav) != len(jsonNav) {
		t.Fatalf("%s: rail nav length mismatch: HTML=%+v JSON=%+v", route, htmlNav, jsonNav)
	}
	for i := range htmlNav {
		h, j := htmlNav[i], jsonNav[i]
		if h != j {
			t.Fatalf("%s: rail nav[%d] mismatch: HTML=%+v JSON=%+v", route, i, h, j)
		}
		if h.Label == "Board" {
			if h.Badge != 1 {
				t.Fatalf("%s: Board badge = %d, want 1", route, h.Badge)
			}
		} else if h.Badge != 0 {
			t.Fatalf("%s: non-Board nav item %q has unexpected badge %d", route, h.Label, h.Badge)
		}
	}
	// Verify canonical order explicitly.
	wantLabels := []string{"Board", "Skills", "Instructions", "Memory", "Hooks", "MCP", "Cookies", "Machines", "Agents", "Artifacts"}
	if len(htmlNav) != len(wantLabels) {
		t.Fatalf("%s: nav labels count = %d, want %d (%v)", route, len(htmlNav), len(wantLabels), htmlNav)
	}
	for i, wl := range wantLabels {
		if htmlNav[i].Label != wl {
			t.Fatalf("%s: nav[%d].Label = %q, want %q", route, i, htmlNav[i].Label, wl)
		}
	}
	if !htmlNav[1].Sep || !htmlNav[7].Sep {
		t.Fatalf("%s: expected separators on Skills (idx 1) and Machines (idx 7), got %+v", route, htmlNav)
	}
}

type parsedTile struct {
	Label string
	Count int
	Route string
}

func assertHomeParity(t *testing.T, doc *html.Node, scr coreui.Screen) {
	t.Helper()

	// 1. Tiles order, labels, counts, routes.
	htmlTiles := parseHTMLHomeTiles(doc)
	var jsonTiles []parsedTile
	for _, sec := range scr.Sections {
		if sec.ID == "library" {
			for _, tl := range sec.Tiles {
				jsonTiles = append(jsonTiles, parsedTile{
					Label: tl.Title,
					Count: tl.Count,
					Route: tl.Route,
				})
			}
		}
	}
	if len(htmlTiles) != 8 {
		t.Fatalf("HTML Home tiles count = %d, want 8 (%+v)", len(htmlTiles), htmlTiles)
	}
	if len(htmlTiles) != len(jsonTiles) {
		t.Fatalf("Home tiles length mismatch: HTML=%+v JSON=%+v", htmlTiles, jsonTiles)
	}
	for i := range htmlTiles {
		if htmlTiles[i] != jsonTiles[i] {
			t.Fatalf("Home tile[%d] mismatch: HTML=%+v JSON=%+v", i, htmlTiles[i], jsonTiles[i])
		}
	}

	// 2. BoardNeeds banner present in both HTML and JSON.
	bannerNode := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasAttr(n, "data-board-overview-banner")
	})
	if bannerNode == nil {
		t.Fatalf("HTML Home missing [data-board-overview-banner]")
	}
	bannerText := collapseText(bannerNode)
	if !strings.Contains(bannerText, "1 item needs you") || !strings.Contains(bannerText, "Approve deploy plan") {
		t.Fatalf("HTML Home BoardNeeds banner text = %q", bannerText)
	}
	if len(scr.Banners) == 0 || scr.Banners[0].Title != "1 item needs you" || !strings.Contains(scr.Banners[0].Body, "Approve deploy plan") {
		t.Fatalf("JSON Home BoardNeeds banner mismatch: %+v", scr.Banners)
	}

	// 3. To review count parity.
	htmlReviewCount, hasHTMLReview := parseHTMLToReviewCount(doc)
	var jsonReviewCount int
	var hasJSONReview bool
	for _, sec := range scr.Sections {
		if sec.ID == "to-review" {
			hasJSONReview = true
			jsonReviewCount = sec.Count
		}
	}
	if !hasHTMLReview || !hasJSONReview {
		t.Fatalf("To review missing: HTML=%v JSON=%v", hasHTMLReview, hasJSONReview)
	}
	if htmlReviewCount != jsonReviewCount || htmlReviewCount == 0 {
		t.Fatalf("To review count mismatch: HTML=%d JSON=%d", htmlReviewCount, jsonReviewCount)
	}

	// 4. AgentTip presence parity.
	htmlTip := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "agent-tip")
	})
	if htmlTip == nil || scr.AgentTip == nil {
		t.Fatalf("AgentTip presence mismatch: HTML=%v JSON=%v", htmlTip != nil, scr.AgentTip != nil)
	}
}

func assertHooksEditProposalParity(t *testing.T, doc *html.Node, scr coreui.Screen) {
	t.Helper()

	// HTML: .hook-proposal has .proposal-scope == "Edit" and non-empty .proposal-diff-group pre.diff.
	propNode := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "hook-proposal")
	})
	if propNode == nil {
		t.Fatalf("HTML /hooks missing .hook-proposal element")
	}
	scopeNode := findFirst(propNode, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "proposal-scope")
	})
	if scopeNode == nil || strings.TrimSpace(collapseText(scopeNode)) != "Edit" {
		t.Fatalf("HTML /hooks proposal scope badge = %q, want Edit", collapseText(scopeNode))
	}
	diffNode := findFirst(propNode, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "pre" && hasClass(n, "diff")
	})
	if diffNode == nil || strings.TrimSpace(collapseText(diffNode)) == "" {
		t.Fatalf("HTML /hooks Edit proposal missing non-empty pre.diff hunk")
	}

	// JSON: hook-proposals section row has Edit badge (not New) and non-empty Diff hunk.
	var propSec *coreui.Section
	for i := range scr.Sections {
		if scr.Sections[i].ID == "hook-proposals" {
			propSec = &scr.Sections[i]
			break
		}
	}
	if propSec == nil || len(propSec.Rows) == 0 {
		t.Fatalf("JSON /hooks missing hook-proposals section/rows: %+v", scr.Sections)
	}
	row := propSec.Rows[0]
	hasEdit, hasNew := false, false
	for _, b := range row.Badges {
		if b.Label == "Edit" {
			hasEdit = true
		}
		if b.Label == "New" {
			hasNew = true
		}
	}
	if !hasEdit || hasNew {
		t.Fatalf("JSON /hooks proposal badges = %+v, want Edit (not New)", row.Badges)
	}
	hasDiff := false
	if row.Details != nil {
		for _, ds := range row.Details.Sections {
			for _, h := range ds.Diff {
				if len(h.Lines) > 0 {
					hasDiff = true
				}
			}
		}
	}
	if !hasDiff {
		t.Fatalf("JSON /hooks Edit proposal missing non-empty diff hunk in Details.Sections: %+v", row.Details)
	}
	if row.StatusTone != coreui.ToneWarn {
		t.Fatalf("JSON /hooks pending proposal StatusTone = %q, want %q", row.StatusTone, coreui.ToneWarn)
	}
}

func assertCatalogCleanRowsParity(t *testing.T, docs map[string]*html.Node, scrs map[string]coreui.Screen) {
	t.Helper()

	// 1. Hooks: omit explainer sentence on BOTH Web Hub HTML and Desktop JSON,
	// and clean hook rows emit StatusTone == "".
	if strings.Contains(collapseText(docs["/hooks"]), "Global hooks run for every project") {
		t.Fatalf("HTML /hooks must omit explainer sentence 'Global hooks run for every project'")
	}
	foundCleanHook := false
	for _, sec := range scrs["/hooks"].Sections {
		if strings.Contains(sec.Description, "Global hooks run for every project") {
			t.Fatalf("JSON /hooks section %q must omit explainer sentence, got %q", sec.ID, sec.Description)
		}
		if sec.ID == "hooks-list" {
			for _, r := range sec.Rows {
				if r.Title == "lint-check" {
					foundCleanHook = true
					if r.StatusTone != "" {
						t.Fatalf("JSON /hooks clean row %q must not have leading status dot, got %q", r.Title, r.StatusTone)
					}
				}
			}
		}
	}
	if !foundCleanHook {
		t.Fatalf("JSON /hooks missing clean lint-check row in hooks-list")
	}

	// 2. Sibling catalog screens: clean Instructions, Memory, and Local MCP rows emit StatusTone == "".
	foundCleanInst := false
	for _, sec := range scrs["/instructions"].Sections {
		for _, r := range sec.Rows {
			if r.Title == "AGENTS.md" {
				foundCleanInst = true
				if r.StatusTone != "" {
					t.Fatalf("JSON /instructions clean row %q must not have leading status dot, got %q", r.Title, r.StatusTone)
				}
			}
		}
	}
	if !foundCleanInst {
		t.Fatalf("JSON /instructions missing clean AGENTS.md row")
	}

	foundCleanMem := false
	for _, sec := range scrs["/memory"].Sections {
		if sec.ID == "memory-list" {
			for _, r := range sec.Rows {
				if r.Title == "prefs" {
					foundCleanMem = true
					if r.StatusTone != "" {
						t.Fatalf("JSON /memory clean row %q must not have leading status dot, got %q", r.Title, r.StatusTone)
					}
				}
			}
		}
	}
	if !foundCleanMem {
		t.Fatalf("JSON /memory missing clean prefs row")
	}

	foundCleanMCP := false
	for _, sec := range scrs["/mcp"].Sections {
		if sec.ID == "mcp-servers" {
			for _, r := range sec.Rows {
				if r.Title == "fs" {
					foundCleanMCP = true
					if r.StatusTone != "" {
						t.Fatalf("JSON /mcp clean local server %q must not have leading status dot, got %q", r.Title, r.StatusTone)
					}
				}
			}
		}
	}
	if !foundCleanMCP {
		t.Fatalf("JSON /mcp missing clean local fs row")
	}
}

func assertSettingsUpdatesParity(t *testing.T, doc *html.Node, scr coreui.Screen) {
	t.Helper()

	// 1. Neither HTML nor JSON shows "Update to ..." when LatestVersion == CurrentVersion.
	applyBtn := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasAttr(n, "data-hub-update-apply")
	})
	if applyBtn == nil {
		t.Fatalf("HTML /settings missing [data-hub-update-apply] button")
	}
	if !hasAttr(applyBtn, "hidden") {
		t.Fatalf("HTML /settings [data-hub-update-apply] must be hidden when latest == current")
	}
	if strings.Contains(collapseText(applyBtn), "Update to ") {
		t.Fatalf("HTML /settings apply button must not say 'Update to ...' when latest == current: %q", collapseText(applyBtn))
	}
	if scr.Shell.Auth.UpdateAvailable {
		t.Fatalf("JSON /settings Shell.Auth.UpdateAvailable must be false when latest == current")
	}

	var updSec *coreui.Section
	for i := range scr.Sections {
		if scr.Sections[i].ID == "updates" {
			updSec = &scr.Sections[i]
			break
		}
	}
	if updSec == nil {
		t.Fatalf("JSON /settings missing updates section")
	}
	jsonHasSend := false
	for _, act := range updSec.Actions {
		if act.ID == "apply_updates" || strings.Contains(act.Label, "Update to ") {
			t.Fatalf("JSON /settings updates must not include apply_updates when latest == current: %+v", updSec.Actions)
		}
		if act.ID == "send_update" {
			jsonHasSend = true
		}
	}

	// 2. Send update gating matches 1:1 across HTML and JSON.
	htmlHasSend := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "form" && hasAttr(n, "data-send-update")
	}) != nil
	if htmlHasSend != jsonHasSend {
		t.Fatalf("Settings Send update gating mismatch: HTML=%v JSON=%v", htmlHasSend, jsonHasSend)
	}

	// 3. Features / Push project repos (i) popover plain-English copy stays in lockstep.
	htmlPushPop := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && attrVal(n, "id") == "info-push"
	})
	if htmlPushPop == nil {
		t.Fatalf("HTML /settings missing #info-push popover")
	}
	htmlPushText := collapseText(htmlPushPop)
	if htmlPushText == "" {
		t.Fatalf("HTML /settings #info-push popover is empty")
	}
	var featSec *coreui.Section
	for i := range scr.Sections {
		if scr.Sections[i].ID == "features" {
			featSec = &scr.Sections[i]
			break
		}
	}
	if featSec == nil {
		t.Fatalf("JSON /settings missing features section")
	}
	if !strings.HasPrefix(featSec.InfoPopover, htmlPushText) {
		t.Fatalf("Settings Features popover drift:\nHTML #info-push: %q\nJSON features:   %q", htmlPushText, featSec.InfoPopover)
	}
	for _, jargon := range []string{"configured remote", "to its remote"} {
		if strings.Contains(strings.ToLower(featSec.InfoPopover), jargon) {
			t.Fatalf("JSON /settings features InfoPopover contains git jargon %q: %q", jargon, featSec.InfoPopover)
		}
	}
}

func TestParitySettingsDreamingPastDreams(t *testing.T) {
	env := newPopulatedParityHub(t)

	dreamTOML := "enabled = true\n[scopes]\nmemory = \"on\"\ninstructions = \"on\"\nskills = \"on\"\n"
	if err := os.MkdirAll(filepath.Join(env.state.Sources.Knowledge, "mixtape"), 0o700); err != nil {
		t.Fatalf("mkdir mixtape dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(env.state.Sources.Knowledge, "mixtape", "dream.toml"), []byte(dreamTOML), 0o600); err != nil {
		t.Fatalf("write dream.toml: %v", err)
	}
	if err := env.state.Writer.DreamRuns.Record(dream.RunReport{
		At:      1776254400,
		Agent:   dream.AgentClaudeCode,
		Mode:    dream.ModeLight,
		Machine: "laptop-a",
		Summary: "- **Mode & scopes:** Light · Memory=On, __Skills=On__ (machine `laptop-a`, UTC `2026-12-20`)",
		OK:      true,
	}); err != nil {
		t.Fatalf("DreamRuns.Record 1: %v", err)
	}
	if err := env.state.Writer.DreamRuns.Record(dream.RunReport{
		At:      1776168000,
		Agent:   dream.AgentClaudeCode,
		Mode:    dream.ModeDeep,
		Machine: "laptop-a",
		Summary: "- **Deep pass:** Pruned 1 stale note",
		OK:      true,
	}); err != nil {
		t.Fatalf("DreamRuns.Record 2: %v", err)
	}
	env.state.Invalidate()

	htmlResp, htmlBody := env.do(http.MethodGet, "/settings", nil, map[string]string{"Accept": "text/html"})
	if htmlResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings HTML status = %d", htmlResp.StatusCode)
	}
	doc, err := html.Parse(strings.NewReader(htmlBody))
	if err != nil {
		t.Fatalf("parse /settings HTML: %v", err)
	}

	apiResp, apiBody := env.do(http.MethodGet, "/api/ui/screen?path=%2Fsettings", nil, map[string]string{"Accept": "application/json"})
	if apiResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ui/screen?path=/settings status = %d", apiResp.StatusCode)
	}
	var scr coreui.Screen
	if err := json.Unmarshal([]byte(apiBody), &scr); err != nil {
		t.Fatalf("unmarshal /settings screen: %v", err)
	}

	// 1. HTML: #dreaming renders controls form BEFORE collapsed <details class="panel-toggle"> Past Dreams.
	dreamHTML := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "section" && attrVal(n, "id") == "dreaming"
	})
	if dreamHTML == nil {
		t.Fatalf("HTML /settings missing #dreaming section")
	}
	dreamFormIdx := strings.Index(htmlBody, `class="dream-form"`)
	pastDreamsIdx := strings.Index(htmlBody, "Past Dreams")
	if dreamFormIdx < 0 || pastDreamsIdx < 0 || dreamFormIdx >= pastDreamsIdx {
		t.Fatalf("HTML /settings must render .dream-form before Past Dreams (formIdx=%d, pastIdx=%d)", dreamFormIdx, pastDreamsIdx)
	}
	pastDetails := findFirst(dreamHTML, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "details" && hasClass(n, "panel-toggle")
	})
	if pastDetails == nil {
		t.Fatalf("HTML #dreaming missing <details class=\"panel-toggle\"> for Past Dreams")
	}
	if hasAttr(pastDetails, "open") {
		t.Fatalf("HTML #dreaming Past Dreams <details> must be collapsed by default")
	}
	summaryNode := findFirst(pastDetails, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "summary"
	})
	if summaryNode == nil || !strings.Contains(collapseText(summaryNode), "Past Dreams") {
		t.Fatalf("HTML #dreaming Past Dreams summary = %q, want Past Dreams", collapseText(summaryNode))
	}
	detailsText := collapseText(pastDetails)
	if !strings.Contains(detailsText, "Mode & scopes: Light · Memory=On, Skills=On (machine laptop-a, UTC 2026-12-20)") {
		t.Fatalf("HTML Past Dreams missing cleaned run summary: %q", detailsText)
	}
	if strings.Contains(detailsText, "**") || strings.Contains(detailsText, "__") || strings.Contains(detailsText, "`") {
		t.Fatalf("HTML Past Dreams still contains raw markdown syntax: %q", detailsText)
	}

	// 2. JSON: dreaming section sets FormFirst=true, RowsCollapsibleTitle="Past Dreams", RowsDefaultCollapsed=true, cleaned summaries.
	var dreamSec *coreui.Section
	for i := range scr.Sections {
		if scr.Sections[i].ID == "dreaming" {
			dreamSec = &scr.Sections[i]
			break
		}
	}
	if dreamSec == nil {
		t.Fatalf("JSON /settings missing dreaming section")
	}
	if !dreamSec.FormFirst || dreamSec.Form == nil {
		t.Fatalf("JSON dreaming section must set FormFirst=true with Form")
	}
	if dreamSec.RowsCollapsibleTitle != "Past Dreams" || !dreamSec.RowsDefaultCollapsed {
		t.Fatalf("JSON dreaming collapsible rows = (%q, defaultCollapsed=%v), want (\"Past Dreams\", true)",
			dreamSec.RowsCollapsibleTitle, dreamSec.RowsDefaultCollapsed)
	}
	if len(dreamSec.Rows) != 2 {
		t.Fatalf("JSON dreaming rows = %d, want 2", len(dreamSec.Rows))
	}
	for i, r := range dreamSec.Rows {
		if strings.Contains(r.Subtitle, "**") || strings.Contains(r.Subtitle, "__") || strings.Contains(r.Subtitle, "`") || strings.HasPrefix(r.Subtitle, "- ") {
			t.Fatalf("JSON dreaming row[%d] subtitle still has raw markdown: %q", i, r.Subtitle)
		}
	}
}

func assertCookiesOnParity(t *testing.T, doc *html.Node, scr coreui.Screen) {
	t.Helper()

	// 1. Filter tabs must live on the Domains section (NOT screen-level Screen.Tabs above Machines).
	if len(scr.Tabs) != 0 {
		t.Fatalf("JSON /cookies must not set top-level Screen.Tabs above Machines, got %+v", scr.Tabs)
	}

	// 2. Exact section order: Machines -> Policy -> Domains.
	if len(scr.Sections) < 3 {
		t.Fatalf("JSON /cookies expected >= 3 sections, got %d", len(scr.Sections))
	}
	if scr.Sections[0].ID != "cookies-machines" || scr.Sections[1].ID != "cookies-policy" || scr.Sections[2].ID != "cookies-domains" {
		t.Fatalf("JSON /cookies section order = [%s, %s, %s], want [cookies-machines, cookies-policy, cookies-domains]",
			scr.Sections[0].ID, scr.Sections[1].ID, scr.Sections[2].ID)
	}
	machSec := scr.Sections[0]
	polSec := scr.Sections[1]
	domSec := scr.Sections[2]

	// 3. Policy card row order: Sites that sync -> Never synced -> Revoke all (matching Web HTML #policy).
	policyNode := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "section" && attrVal(n, "id") == "policy"
	})
	if policyNode == nil {
		t.Fatalf("HTML /cookies missing section#policy")
	}
	var htmlPolicyRows []string
	walkHTML(policyNode, func(n *html.Node) {
		if n.Type == html.ElementNode && hasClass(n, "setting-row") {
			rn := findFirst(n, func(c *html.Node) bool {
				return c.Type == html.ElementNode && hasClass(c, "row-name")
			})
			if rn != nil {
				// Strip trailing "(i)" info button/popover text by taking first text node.
				for tc := rn.FirstChild; tc != nil; tc = tc.NextSibling {
					if tc.Type == html.TextNode && strings.TrimSpace(tc.Data) != "" {
						htmlPolicyRows = append(htmlPolicyRows, strings.TrimSpace(tc.Data))
						break
					}
				}
			}
		}
	})
	jsonPolicyRows := make([]string, 0, len(polSec.Rows))
	for _, r := range polSec.Rows {
		jsonPolicyRows = append(jsonPolicyRows, r.Title)
	}
	if len(htmlPolicyRows) < 2 || len(htmlPolicyRows) != len(jsonPolicyRows) {
		t.Fatalf("Policy row count mismatch: HTML=%v JSON=%v", htmlPolicyRows, jsonPolicyRows)
	}
	for i := range htmlPolicyRows {
		if htmlPolicyRows[i] != jsonPolicyRows[i] {
			t.Fatalf("Policy row[%d] mismatch: HTML=%q JSON=%q (HTML=%v JSON=%v)", i, htmlPolicyRows[i], jsonPolicyRows[i], htmlPolicyRows, jsonPolicyRows)
		}
	}
	if jsonPolicyRows[0] != "Sites that sync" || jsonPolicyRows[len(jsonPolicyRows)-1] != "Revoke all" {
		t.Fatalf("Policy row order = %v, want Sites that sync first and Revoke all last", jsonPolicyRows)
	}
	if len(polSec.Rows[0].Segmented) != 2 {
		t.Fatalf("Policy 'Sites that sync' row must have 2-way Segmented control, got %+v", polSec.Rows[0].Segmented)
	}
	if polSec.Form != nil {
		t.Fatalf("Policy section must not render a bottom Form below Revoke all")
	}

	// 4. Domains section has inline SearchPlaceholder, Tabs matching HTML #signin-tabs 1:1, and FormFirst.
	if domSec.SearchPlaceholder == "" {
		t.Fatalf("JSON /cookies Domains section missing SearchPlaceholder")
	}
	if !domSec.FormFirst {
		t.Fatalf("JSON /cookies Domains section must set FormFirst=true")
	}
	tabsNode := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && attrVal(n, "id") == "signin-tabs"
	})
	if tabsNode == nil {
		t.Fatalf("HTML /cookies missing #signin-tabs")
	}
	type tabCheck struct {
		val    string
		label  string
		active bool
	}
	var htmlTabs []tabCheck
	walkHTML(tabsNode, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "label" && hasClass(n, "tab") {
			inp := findFirst(n, func(c *html.Node) bool {
				return c.Type == html.ElementNode && c.Data == "input"
			})
			sp := findFirst(n, func(c *html.Node) bool {
				return c.Type == html.ElementNode && c.Data == "span"
			})
			if inp != nil && sp != nil {
				htmlTabs = append(htmlTabs, tabCheck{
					val:    attrVal(inp, "value"),
					label:  strings.TrimSpace(collapseText(sp)),
					active: hasAttr(inp, "checked"),
				})
			}
		}
	})
	if len(htmlTabs) == 0 || len(htmlTabs) != len(domSec.Tabs) {
		t.Fatalf("Cookies domain tabs count mismatch: HTML=%+v JSON=%+v", htmlTabs, domSec.Tabs)
	}
	for i, ht := range htmlTabs {
		jt := domSec.Tabs[i]
		wantLabel := jt.Label + " (" + strconv.Itoa(jt.Count) + ")"
		if ht.val != jt.ID || ht.active != jt.Active || ht.label != wantLabel {
			t.Fatalf("Cookies tab[%d] mismatch: HTML=%+v JSON={ID:%s Label:%q Count:%d Active:%v}",
				i, ht, jt.ID, jt.Label, jt.Count, jt.Active)
		}
	}

	// 5. Machines parity: exact count, active roles, no redundant status badges, inline browser select on sending machine.
	machinesNode := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "section" && attrVal(n, "id") == "machines"
	})
	if machinesNode == nil {
		t.Fatalf("HTML /cookies missing section#machines")
	}
	type machCheck struct {
		name      string
		role      string
		hasSelect bool
	}
	var htmlMachines []machCheck
	walkHTML(machinesNode, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "li" && strings.HasPrefix(attrVal(n, "id"), "signin-machine-") {
			nameNode := findFirst(n, func(c *html.Node) bool {
				return c.Type == html.ElementNode && hasClass(c, "row-name")
			})
			curInput := findFirst(n, func(c *html.Node) bool {
				return c.Type == html.ElementNode && c.Data == "input" && attrVal(c, "name") == "current"
			})
			selNode := findFirst(n, func(c *html.Node) bool {
				return c.Type == html.ElementNode && c.Data == "select" && attrVal(c, "name") == "browser"
			})
			htmlMachines = append(htmlMachines, machCheck{
				name:      strings.TrimSpace(collapseText(nameNode)),
				role:      attrVal(curInput, "value"),
				hasSelect: selNode != nil,
			})
		}
	})
	if len(htmlMachines) == 0 || len(htmlMachines) != len(machSec.Rows) {
		t.Fatalf("Cookies machines count mismatch: HTML=%+v JSON=%d", htmlMachines, len(machSec.Rows))
	}
	for i, hm := range htmlMachines {
		jr := machSec.Rows[i]
		if jr.Title != hm.name {
			t.Fatalf("Machine[%d] title mismatch: HTML=%q JSON=%q", i, hm.name, jr.Title)
		}
		if len(jr.Badges) != 0 {
			t.Fatalf("Machine[%d] (%s) must not carry redundant role Badges when signed in: %+v", i, jr.Title, jr.Badges)
		}
		if len(jr.Segmented) != 4 {
			t.Fatalf("Machine[%d] (%s) expected 4-way Segmented role control, got %d", i, jr.Title, len(jr.Segmented))
		}
		activeRole := ""
		for _, seg := range jr.Segmented {
			if seg.Active {
				activeRole = seg.Value
			}
		}
		if activeRole != hm.role {
			t.Fatalf("Machine[%d] (%s) active role mismatch: HTML=%q JSON=%q", i, jr.Title, hm.role, activeRole)
		}
		jsonHasSelect := jr.Select != nil && len(jr.Select.Options) > 1
		if jsonHasSelect != hm.hasSelect {
			t.Fatalf("Machine[%d] (%s) inline browser select presence mismatch: HTML=%v JSON=%v", i, jr.Title, hm.hasSelect, jsonHasSelect)
		}
	}
}

// ---------------------------------------------------------------- HTML DOM Helpers

func htmlTitle(doc *html.Node) string {
	n := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "title"
	})
	return collapseText(n)
}

func parseHTMLRailNav(doc *html.Node) []parsedNavItem {
	ul := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "ul" && hasClass(n, "nav")
	})
	if ul == nil {
		return nil
	}
	var out []parsedNavItem
	for li := ul.FirstChild; li != nil; li = li.NextSibling {
		if li.Type != html.ElementNode || li.Data != "li" {
			continue
		}
		a := findFirst(li, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "a"
		})
		if a == nil {
			continue
		}
		lblNode := findFirst(a, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "label")
		})
		badgeNode := findFirst(a, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "nav-badge")
		})
		badge := 0
		if badgeNode != nil {
			if v, err := strconv.Atoi(strings.TrimSpace(collapseText(badgeNode))); err == nil {
				badge = v
			}
		}
		out = append(out, parsedNavItem{
			Label: strings.TrimSpace(collapseText(lblNode)),
			Route: stripQuery(attrVal(a, "href")),
			Sep:   hasClass(li, "nav-sep"),
			Badge: badge,
		})
	}
	return out
}

func parseHTMLHomeTiles(doc *html.Node) []parsedTile {
	sec := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "section" && hasClass(n, "tiles")
	})
	if sec == nil {
		return nil
	}
	var out []parsedTile
	for a := sec.FirstChild; a != nil; a = a.NextSibling {
		if a.Type != html.ElementNode || a.Data != "a" || !hasClass(a, "tile") {
			continue
		}
		cntNode := findFirst(a, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "count")
		})
		lblNode := findFirst(a, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "label")
		})
		cnt, convErr := strconv.Atoi(strings.TrimSpace(collapseText(cntNode)))
		if convErr != nil {
			cnt = -1
		}
		out = append(out, parsedTile{
			Label: strings.TrimSpace(collapseText(lblNode)),
			Count: cnt,
			Route: stripQuery(attrVal(a, "href")),
		})
	}
	return out
}

func parseHTMLToReviewCount(doc *html.Node) (int, bool) {
	var found int
	var ok bool
	walkHTML(doc, func(n *html.Node) {
		if ok || n.Type != html.ElementNode || !hasClass(n, "section-head") {
			return
		}
		h2 := findFirst(n, func(c *html.Node) bool {
			return c.Type == html.ElementNode && c.Data == "h2"
		})
		if h2 == nil || strings.TrimSpace(collapseText(h2)) != "To review" {
			return
		}
		cnt := findFirst(n, func(c *html.Node) bool {
			return c.Type == html.ElementNode && hasClass(c, "count")
		})
		if cnt == nil {
			return
		}
		if v, err := strconv.Atoi(strings.TrimSpace(collapseText(cnt))); err == nil {
			found = v
			ok = true
		}
	})
	return found, ok
}

func stripQuery(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		return raw[:i]
	}
	return raw
}

func walkHTML(n *html.Node, fn func(*html.Node)) {
	if n == nil {
		return
	}
	fn(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkHTML(c, fn)
	}
}

func findFirst(root *html.Node, pred func(*html.Node) bool) *html.Node {
	if root == nil {
		return nil
	}
	if pred(root) {
		return root
	}
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if got := findFirst(c, pred); got != nil {
			return got
		}
	}
	return nil
}

func hasAttr(n *html.Node, key string) bool {
	if n == nil {
		return false
	}
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func attrVal(n *html.Node, key string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, cls string) bool {
	for _, c := range strings.Fields(attrVal(n, "class")) {
		if c == cls {
			return true
		}
	}
	return false
}

func collapseText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	walkHTML(n, func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

func assertRemainingRoutesParity(t *testing.T, docs map[string]*html.Node, scrs map[string]coreui.Screen) {
	t.Helper()

	type routeExpectation struct {
		route      string
		wantTitle  string
		wantLabels []string
		minRows    int
	}
	checks := []routeExpectation{
		{route: "/skills", wantTitle: "Skills", wantLabels: []string{"code-review"}, minRows: 1},
		{route: "/hooks", wantTitle: "Hooks", wantLabels: []string{"lint-check"}, minRows: 2}, // 1 live hook + 1 pending edit proposal
		{route: "/mcp", wantTitle: "MCP", wantLabels: []string{"fs"}, minRows: 1},
		{route: "/machines", wantTitle: "Machines", wantLabels: []string{"cookie-source", "cookie-sink", "faulty-box"}, minRows: 3},
		{route: "/memory", wantTitle: "Memory", wantLabels: []string{"prefs"}, minRows: 1},
		{route: "/instructions", wantTitle: "Instructions", wantLabels: []string{"AGENTS.md"}, minRows: 1},
		{route: "/agents", wantTitle: "Agents", wantLabels: []string{"Helper Bot"}, minRows: 1},
		{route: "/artifacts", wantTitle: "Artifacts", wantLabels: []string{"Demo Site"}, minRows: 1},
	}

	for _, tc := range checks {
		doc := docs[tc.route]
		scr := scrs[tc.route]
		if doc == nil {
			t.Fatalf("%s: missing parsed HTML doc", tc.route)
		}
		if !strings.EqualFold(strings.TrimSpace(scr.Title), tc.wantTitle) {
			t.Fatalf("%s: JSON Screen.Title = %q, want %q", tc.route, scr.Title, tc.wantTitle)
		}
		htmlBodyText := collapseText(doc)
		var jsonAllText strings.Builder
		totalJSONRows := 0
		for _, sec := range scr.Sections {
			jsonAllText.WriteString(" " + sec.Title + " " + sec.Description)
			totalJSONRows += len(sec.Rows)
			for _, r := range sec.Rows {
				jsonAllText.WriteString(" " + r.Title + " " + r.Subtitle + " " + r.Meta)
			}
		}
		if totalJSONRows < tc.minRows {
			t.Fatalf("%s: JSON total rows = %d, want >= %d", tc.route, totalJSONRows, tc.minRows)
		}
		jsonJoined := jsonAllText.String()
		for _, lbl := range tc.wantLabels {
			if !strings.Contains(htmlBodyText, lbl) {
				t.Fatalf("%s: HTML missing expected label %q", tc.route, lbl)
			}
			if !strings.Contains(jsonJoined, lbl) {
				t.Fatalf("%s: JSON Screen missing expected label %q", tc.route, lbl)
			}
		}
	}

	// /board uses scr.Board instead of scr.Sections rows.
	boardDoc := docs["/board"]
	boardScr := scrs["/board"]
	if boardScr.Board == nil || len(boardScr.Board.Threads) != 1 || boardScr.Board.Threads[0].Title != "Approve deploy plan" {
		t.Fatalf("/board JSON Board.Threads mismatch: %+v", boardScr.Board)
	}
	if !strings.Contains(collapseText(boardDoc), "Approve deploy plan") {
		t.Fatalf("/board HTML missing 'Approve deploy plan'")
	}
}

func assertPausedSyncAndAttentionParity(t *testing.T, env *testHubEnv) {
	t.Helper()

	// 1. Paused sync with unsent changes: HTML / and JSON /api/ui/screen?path=/ must show identical paused copy.
	if err := env.state.Writer.Delegation.Pause(); err != nil {
		t.Fatalf("Delegation.Pause: %v", err)
	}
	env.state.Invalidate()

	htmlResp, htmlBody := env.do(http.MethodGet, "/", nil, map[string]string{"Accept": "text/html"})
	if htmlResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / paused HTML status=%d", htmlResp.StatusCode)
	}
	apiResp, apiBody := env.do(http.MethodGet, "/api/ui/screen?path="+url.QueryEscape("/"), nil, map[string]string{"Accept": "application/json"})
	if apiResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / paused JSON status=%d", apiResp.StatusCode)
	}
	var pausedScr coreui.Screen
	if err := json.Unmarshal([]byte(apiBody), &pausedScr); err != nil {
		t.Fatalf("unmarshal paused Home: %v", err)
	}
	if pausedScr.Shell.Auth.SyncState != coreui.SyncPaused {
		t.Fatalf("paused JSON SyncState = %q, want %q", pausedScr.Shell.Auth.SyncState, coreui.SyncPaused)
	}
	pausedDoc, pErr := html.Parse(strings.NewReader(htmlBody))
	if pErr != nil {
		t.Fatalf("parse paused HTML: %v", pErr)
	}
	htmlSyncNotice := findFirst(pausedDoc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && attrVal(n, "data-sync-notice") == "paused"
	})
	if htmlSyncNotice == nil {
		t.Fatalf("paused HTML / missing [data-sync-notice=paused]")
	}
	htmlSyncDescNode := findFirst(htmlSyncNotice, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "row-desc")
	})
	htmlPausedDesc := strings.TrimSpace(collapseText(htmlSyncDescNode))
	if !strings.Contains(htmlPausedDesc, "on your machines yet.") {
		t.Fatalf("paused HTML / expected unsent-changes copy, got %q", htmlPausedDesc)
	}
	jsonPausedDesc := ""
	for _, sec := range pausedScr.Sections {
		if sec.ID == "to-review" {
			for _, r := range sec.Rows {
				if r.ID == "sync-notice-paused" {
					jsonPausedDesc = strings.TrimSpace(r.Subtitle)
				}
			}
		}
	}
	if jsonPausedDesc == "" || jsonPausedDesc != htmlPausedDesc {
		t.Fatalf("paused-sync copy mismatch: HTML=%q JSON=%q", htmlPausedDesc, jsonPausedDesc)
	}

	// 2. Active delegation + AutoReleaseFailed -> SyncAttention parity between HTML / and JSON /.
	sessKey, okS := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !okS {
		t.Fatalf("SessionKey missing")
	}
	nowU64 := uint64(max(time.Now().Unix(), 1)) // #nosec G115 -- non-negative unix timestamp
	cid, chal, _, err := env.state.Writer.Delegation.StartCeremony(env.origin, sessKey, nowU64, nil)
	if err != nil {
		t.Fatalf("StartCeremony: %v", err)
	}
	assertCred, err := env.passkey.AssertChallenge(chal[:])
	if err != nil {
		t.Fatalf("AssertChallenge: %v", err)
	}
	res, err := env.state.Writer.Delegation.FinishCeremony(cid, sessKey, mcrypto.Assertion{
		CredentialID:      assertCred.ID,
		AuthenticatorData: assertCred.Response.AuthenticatorData,
		ClientDataJSON:    assertCred.Response.ClientDataJSON,
		Signature:         assertCred.Response.Signature,
	}, env.origin, env.state.Writer.Signer, nowU64, true)
	if err != nil || !res.Activated {
		t.Fatalf("FinishCeremony: activated=%v err=%v", res.Activated, err)
	}

	// Commit a secret-shaped mcp.toml so TryAutoRelease records AutoReleaseFailed.
	fakeKey := "sk-ant-" + "api03-" + strings.Repeat("A", 64) // pre-commit:allow-secret (synthetic test key)
	badMCP := "[servers.bad]\nkind = \"remote\"\nurl = \"https://mcp.example.test\"\n[servers.bad.env]\nAPI_KEY = \"" + fakeKey + "\"\n"
	if wErr := os.WriteFile(filepath.Join(env.state.Sources.Knowledge, "mcp.toml"), []byte(badMCP), 0o600); wErr != nil {
		t.Fatalf("write bad mcp.toml: %v", wErr)
	}
	repo, rErr := git.Open(env.state.Sources.Knowledge)
	if rErr != nil {
		t.Fatalf("git.Open: %v", rErr)
	}
	if _, cErr := repo.CommitPaths([]string{"mcp.toml"}, "Seed blocked mcp.toml", ""); cErr != nil {
		t.Fatalf("CommitPaths: %v", cErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("repo.Close: %v", cErr)
	}
	out := hubapi.TryAutoRelease(context.Background(), env.state)
	if out.Status != hubapi.AutoReleaseFailed {
		t.Fatalf("expected AutoReleaseFailed, got %+v", out)
	}
	env.state.Invalidate()

	attHTMLResp, attHTMLBody := env.do(http.MethodGet, "/", nil, map[string]string{"Accept": "text/html"})
	if attHTMLResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / held HTML status=%d", attHTMLResp.StatusCode)
	}
	attAPIResp, attAPIBody := env.do(http.MethodGet, "/api/ui/screen?path="+url.QueryEscape("/"), nil, map[string]string{"Accept": "application/json"})
	if attAPIResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / held JSON status=%d", attAPIResp.StatusCode)
	}
	var attScr coreui.Screen
	if err := json.Unmarshal([]byte(attAPIBody), &attScr); err != nil {
		t.Fatalf("unmarshal attention Home: %v", err)
	}
	if attScr.Shell.Auth.SyncState != coreui.SyncAttention {
		t.Fatalf("held JSON SyncState = %q, want %q", attScr.Shell.Auth.SyncState, coreui.SyncAttention)
	}
	wantHeld := "Some changes need your passkey before they reach your machines."
	if !strings.Contains(attHTMLBody, wantHeld) {
		t.Fatalf("held HTML / missing %q", wantHeld)
	}
	foundJSONHeld := false
	for _, sec := range attScr.Sections {
		if sec.ID == "to-review" {
			for _, r := range sec.Rows {
				if r.ID == "sync-notice-needs-tap" && strings.Contains(r.Title, wantHeld) {
					foundJSONHeld = true
				}
			}
		}
	}
	if !foundJSONHeld {
		t.Fatalf("held JSON / missing sync-notice-needs-tap with %q, got %+v", wantHeld, attScr.Sections)
	}
}

func TestParitySettingsRemoteAccessAndRecovery(t *testing.T) {
	t.Run("tailscale-mode", func(t *testing.T) {
		env := newPopulatedParityHub(t)
		env.state.PasskeyOnly = false

		htmlResp, htmlBody := env.do(http.MethodGet, "/settings", nil, map[string]string{"Accept": "text/html"})
		if htmlResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /settings HTML = %d", htmlResp.StatusCode)
		}
		apiResp, apiBody := env.do(http.MethodGet, "/api/ui/screen?path="+url.QueryEscape("/settings"), nil, map[string]string{"Accept": "application/json"})
		if apiResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/ui/screen?path=/settings = %d", apiResp.StatusCode)
		}
		var scr coreui.Screen
		if err := json.Unmarshal([]byte(apiBody), &scr); err != nil {
			t.Fatalf("unmarshal settings screen: %v", err)
		}

		// Remote access: calm Tailscale status note on both HTML and JSON, zero tunnel form.
		if !strings.Contains(htmlBody, "Connected via Tailscale") {
			t.Fatalf("Tailscale HTML /settings missing 'Connected via Tailscale'")
		}
		if strings.Contains(htmlBody, `action="/settings/tunnel"`) {
			t.Fatalf("Tailscale HTML /settings must not render tunnel config form")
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
		if tunnelSec == nil {
			t.Fatalf("Tailscale JSON /settings missing tunnel section")
		}
		if tunnelSec.Form != nil {
			t.Fatalf("Tailscale JSON /settings tunnel section must not include a form")
		}
		if len(tunnelSec.Rows) == 0 || tunnelSec.Rows[0].Title != "Connected via Tailscale" {
			t.Fatalf("Tailscale JSON /settings tunnel rows = %+v, want 'Connected via Tailscale'", tunnelSec.Rows)
		}

		// Recovery codes: Not set up yet on both HTML and JSON.
		if !strings.Contains(htmlBody, "Not set up yet") || !strings.Contains(htmlBody, "Generate recovery codes") {
			t.Fatalf("Tailscale HTML /settings missing unconfigured recovery codes UI")
		}
		if recSec == nil || recSec.Description != "Not set up yet" {
			t.Fatalf("Tailscale JSON /settings recovery-codes = %+v, want 'Not set up yet'", recSec)
		}
		if len(recSec.Actions) != 1 || recSec.Actions[0].Kind != coreui.ActionOpenExternal || recSec.Actions[0].Label != "Generate recovery codes" || recSec.Actions[0].Target != env.origin+"/settings#recovery-codes" {
			t.Fatalf("Tailscale JSON /settings recovery actions = %+v, want ActionOpenExternal to %s/settings#recovery-codes", recSec.Actions, env.origin)
		}

		// Generate recovery codes and verify 6 of 6 remaining matches 1:1 on HTML and JSON.
		codes, err := signer.GenerateRecoveryCodes(env.stateDir)
		if err != nil {
			t.Fatalf("GenerateRecoveryCodes: %v", err)
		}
		defer signer.WipeRecoveryCodes(codes)
		env.state.Invalidate()

		htmlResp2, htmlBody2 := env.do(http.MethodGet, "/settings", nil, map[string]string{"Accept": "text/html"})
		if htmlResp2.StatusCode != http.StatusOK {
			t.Fatalf("GET /settings HTML after recovery gen = %d", htmlResp2.StatusCode)
		}
		apiResp2, apiBody2 := env.do(http.MethodGet, "/api/ui/screen?path="+url.QueryEscape("/settings"), nil, map[string]string{"Accept": "application/json"})
		if apiResp2.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/ui/screen after recovery gen = %d", apiResp2.StatusCode)
		}
		var scr2 coreui.Screen
		if err := json.Unmarshal([]byte(apiBody2), &scr2); err != nil {
			t.Fatalf("unmarshal settings screen 2: %v", err)
		}
		if !strings.Contains(htmlBody2, "6 of 6 codes remaining") || !strings.Contains(htmlBody2, "Rotate recovery codes") || !strings.Contains(htmlBody2, "Revoke codes") {
			t.Fatalf("HTML /settings missing configured recovery codes UI")
		}
		for _, c := range codes {
			if strings.Contains(htmlBody2, string(c)) || strings.Contains(apiBody2, string(c)) {
				t.Fatalf("Settings must never echo recovery code plaintext")
			}
		}
		var recSec2 *coreui.Section
		for i := range scr2.Sections {
			if scr2.Sections[i].ID == "recovery-codes" {
				recSec2 = &scr2.Sections[i]
				break
			}
		}
		if recSec2 == nil || recSec2.Description != "6 of 6 codes remaining" || len(recSec2.Actions) != 2 {
			t.Fatalf("JSON /settings configured recovery-codes = %+v", recSec2)
		}
		if recSec2.Actions[0].Kind != coreui.ActionOpenExternal || recSec2.Actions[0].Label != "Rotate recovery codes" || recSec2.Actions[0].Target != env.origin+"/settings#recovery-codes" {
			t.Fatalf("JSON /settings configured recovery-codes[0] = %+v, want ActionOpenExternal rotate", recSec2.Actions[0])
		}
		if recSec2.Actions[1].ID != "recovery_revoke" || recSec2.Actions[1].Kind != coreui.ActionMutate || !recSec2.Actions[1].RequiresEditUnlock {
			t.Fatalf("JSON /settings configured recovery-codes[1] = %+v, want in-app recovery_revoke", recSec2.Actions[1])
		}
	})

	t.Run("passkey-mode", func(t *testing.T) {
		env := newPopulatedParityHub(t)
		env.state.PasskeyOnly = true
		env.state.Writer.Origin = "https://hub.example.test"
		env.origin = "https://hub.example.test"
		stub := &stubTunnelManager{
			status: hubapi.TunnelStatus{
				Enabled:          true,
				Provider:         "cloudflared",
				State:            string(relay.TunnelStateConnected),
				PublicURL:        "https://hub.example.test",
				HasToken:         true,
				CloudflaredFound: false,
				LastError:        "previous reconnect recovered",
			},
		}
		env.state.WithTunnelManager(stub)
		env.state.Invalidate()

		htmlResp, htmlBody := env.do(http.MethodGet, "/settings", nil, map[string]string{"Accept": "text/html"})
		if htmlResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /settings passkey HTML = %d", htmlResp.StatusCode)
		}
		apiResp, apiBody := env.do(http.MethodGet, "/api/ui/screen?path="+url.QueryEscape("/settings"), nil, map[string]string{"Accept": "application/json"})
		if apiResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/ui/screen passkey = %d", apiResp.StatusCode)
		}
		var scr coreui.Screen
		if err := json.Unmarshal([]byte(apiBody), &scr); err != nil {
			t.Fatalf("unmarshal passkey settings screen: %v", err)
		}

		for _, want := range []string{
			"Remote access",
			"Connected",
			"https://hub.example.test",
			`action="/machines/pair"`,
			"Pair iOS / Desktop",
			"Disconnect",
			"Cloudflare Named Tunnel",
			"Self-hosted Mixtape Relay",
			"cloudflared not found",
			"previous reconnect recovered",
			`data-confirm="tunnel_config"`,
			`data-confirm="recovery_generate"`,
		} {
			if !strings.Contains(htmlBody, want) {
				t.Fatalf("Passkey HTML /settings missing %q", want)
			}
		}
		if strings.Contains(htmlBody, `action="/machines/pair-code"`) {
			t.Fatalf("Passkey HTML /settings must not reference 404 route /machines/pair-code")
		}
		// Assert the Settings Pair button form target (/machines/pair) returns 200 OK (non-404).
		pairForm := url.Values{"csrf": {env.csrf}}.Encode()
		pairResp, pairBody := env.do(http.MethodPost, "/machines/pair", strings.NewReader(pairForm), map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       env.origin,
		})
		if pairResp.StatusCode != http.StatusOK || !strings.Contains(pairBody, "mixtape://pair") {
			t.Fatalf("POST /machines/pair from Settings = (%d), want 200 with mixtape://pair", pairResp.StatusCode)
		}
		if strings.Contains(htmlBody, "hub.mxtp.dev") || strings.Contains(apiBody, "hub.mxtp.dev") {
			t.Fatalf("Settings must never advertise any Mixtape-hosted relay domain")
		}

		var tunnelSec *coreui.Section
		for i := range scr.Sections {
			if scr.Sections[i].ID == "tunnel" {
				tunnelSec = &scr.Sections[i]
				break
			}
		}
		if tunnelSec == nil || tunnelSec.Form == nil {
			t.Fatalf("Passkey JSON /settings missing tunnel section or form: %+v", tunnelSec)
		}
		if tunnelSec.Description != "Connected" {
			t.Fatalf("Passkey JSON tunnel Description = %q, want Connected", tunnelSec.Description)
		}
		if tunnelSec.Form.Action.ID != "tunnel_apply" {
			t.Fatalf("Passkey JSON tunnel form action = %q, want tunnel_apply", tunnelSec.Form.Action.ID)
		}
		var hasPair, hasDisconnect bool
		for _, a := range tunnelSec.Actions {
			if a.ID == "pair_code_create" {
				if !a.RequiresEditUnlock {
					t.Fatalf("Passkey JSON pair_code_create must set RequiresEditUnlock=true: %+v", a)
				}
				hasPair = true
			}
			if a.ID == "tunnel_disconnect" {
				hasDisconnect = true
			}
		}
		if !hasPair || !hasDisconnect {
			t.Fatalf("Passkey JSON tunnel actions = %+v, want pair_code_create and tunnel_disconnect", tunnelSec.Actions)
		}
		for _, f := range tunnelSec.Form.Fields {
			if f.Name == "token" && (f.Kind != coreui.FieldSecret || f.Value != "") {
				t.Fatalf("Passkey JSON tunnel token field = %+v, want FieldSecret with empty Value", f)
			}
		}
	})

	t.Run("passkey-mode-localhost-browser-handoff", func(t *testing.T) {
		env := newPopulatedParityHub(t)
		env.state.PasskeyOnly = true
		// newPopulatedParityHub starts on http://localhost:<port>; verify Desktop
		// hands off tunnel migration to the browser instead of dropping setup_link.
		env.state.WithTunnelManager(&stubTunnelManager{
			status: hubapi.TunnelStatus{
				Enabled:          false,
				State:            string(relay.TunnelStateStopped),
				CloudflaredFound: true,
			},
		})
		env.state.Invalidate()

		apiResp, apiBody := env.do(http.MethodGet, "/api/ui/screen?path="+url.QueryEscape("/settings"), nil, map[string]string{"Accept": "application/json"})
		if apiResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/ui/screen localhost passkey = %d", apiResp.StatusCode)
		}
		var scr coreui.Screen
		if err := json.Unmarshal([]byte(apiBody), &scr); err != nil {
			t.Fatalf("unmarshal localhost passkey settings screen: %v", err)
		}
		var tunnelSec *coreui.Section
		for i := range scr.Sections {
			if scr.Sections[i].ID == "tunnel" {
				tunnelSec = &scr.Sections[i]
				break
			}
		}
		if tunnelSec == nil {
			t.Fatalf("localhost passkey JSON /settings missing tunnel section")
		}
		if tunnelSec.Form != nil {
			t.Fatalf("localhost passkey Desktop /settings must NOT expose in-app tunnel_apply form (would drop one-time setup_link): %+v", tunnelSec.Form)
		}
		wantTarget := env.origin + "/settings#remote-access"
		var hasMigrateExternal bool
		for _, a := range tunnelSec.Actions {
			if a.Kind == coreui.ActionOpenExternal && a.Label == "Configure & migrate in browser" && a.Target == wantTarget {
				hasMigrateExternal = true
			}
		}
		if !hasMigrateExternal {
			t.Fatalf("localhost passkey Desktop tunnel actions = %+v, want ActionOpenExternal 'Configure & migrate in browser' -> %s", tunnelSec.Actions, wantTarget)
		}
		if !strings.Contains(apiBody, "Migrating from localhost to HTTPS requires enrolling a passkey on your new domain in your browser") {
			t.Fatalf("localhost passkey Desktop tunnel missing plain-English migration note")
		}
	})
}

func TestSkillsGitHubParityAndRemoveGroup(t *testing.T) {
	env := newPopulatedParityHub(t)
	knowledge := env.state.Sources.Knowledge

	writeSkill := func(name, desc string) {
		t.Helper()
		dir := filepath.Join(knowledge, "skills", name)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		md := "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n# " + name + "\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeSkill("solo-gh-skill", "One skill from GitHub lockfile")
	writeSkill("pack-one", "First skill in GitHub pack")
	writeSkill("pack-two", "Second skill in GitHub pack")
	var bigPaths []string
	for i := 1; i <= 6; i++ {
		name := "big-pack-" + strconv.Itoa(i)
		writeSkill(name, "Large pack skill")
		bigPaths = append(bigPaths, "skills/"+name+"/SKILL.md")
	}

	repo, err := git.Open(knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	seedPaths := append([]string{
		"skills/solo-gh-skill/SKILL.md",
		"skills/pack-one/SKILL.md",
		"skills/pack-two/SKILL.md",
	}, bigPaths...)
	if _, cmErr := repo.CommitPaths(seedPaths, "Seed GitHub-tracked skills", ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("repo.Close: %v", cErr)
	}

	t.Setenv("XDG_STATE_HOME", "")
	agentsLock := filepath.Join(env.state.Sources.Home, ".agents", ".skill-lock.json")
	if err := os.MkdirAll(filepath.Dir(agentsLock), 0o700); err != nil {
		t.Fatalf("mkdir agents lock dir: %v", err)
	}
	lockText := `{
  "version": 3,
  "skills": {
    "solo-gh-skill": {"source": "solo/one-pack", "sourceType": "github"},
    "pack-one": {"source": "acme/multi-pack", "sourceType": "github"},
    "pack-two": {"source": "acme/multi-pack", "sourceType": "github"},
    "big-pack-1": {"source": "acme/big-pack", "sourceType": "github"},
    "big-pack-2": {"source": "acme/big-pack", "sourceType": "github"},
    "big-pack-3": {"source": "acme/big-pack", "sourceType": "github"},
    "big-pack-4": {"source": "acme/big-pack", "sourceType": "github"},
    "big-pack-5": {"source": "acme/big-pack", "sourceType": "github"},
    "big-pack-6": {"source": "acme/big-pack", "sourceType": "github"}
  }
}`
	if err := os.WriteFile(agentsLock, []byte(lockText), 0o600); err != nil {
		t.Fatalf("write agentsLock: %v", err)
	}
	env.state.Invalidate()

	htmlResp, htmlBody := env.do(http.MethodGet, "/skills", nil, map[string]string{"Accept": "text/html"})
	if htmlResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /skills HTML = %d", htmlResp.StatusCode)
	}
	apiResp, apiBody := env.do(http.MethodGet, "/api/ui/screen?path=%2Fskills", nil, map[string]string{"Accept": "application/json"})
	if apiResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ui/screen?path=/skills = %d", apiResp.StatusCode)
	}
	var scr coreui.Screen
	if err := json.Unmarshal([]byte(apiBody), &scr); err != nil {
		t.Fatalf("unmarshal /skills screen: %v", err)
	}

	// Web Hub assertions: calm GitHub headers (no green Auto-updates pill), X / Y on counter,
	// auto-collapsed 6-skill pack, Disable all (N) inside More menu, zero exposed All on/All off on groups.
	for _, want := range []string{
		"Your skills",
		"Imported from GitHub",
		"From solo/one-pack",
		"From acme/multi-pack",
		"From acme/big-pack",
		"2 / 2 on",
		"6 / 6 on",
		`data-default-folded="true" data-folded="true"`,
		"data-more-menu",
		"Disable all (2)",
		"Disable all (6)",
		"Check for updates",
		"Remove group…",
		"group-gh-icon",
	} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("Web Hub /skills missing %q", want)
		}
	}
	if strings.Contains(htmlBody, `class="mini danger"`) {
		t.Fatalf("Web Hub /skills must not expose red Remove group button outside More menu")
	}
	if strings.Contains(htmlBody, ">Auto-updates<") {
		t.Fatalf("Web Hub /skills must omit green Auto-updates pill on healthy packs")
	}

	// Desktop JSON assertions: exact 1:1 parity on Proposals 1A, 2, 3, 4A.
	var foundYour, foundSolo, foundMulti, foundBig bool
	for _, sec := range scr.Sections {
		switch sec.Title {
		case "Your skills":
			foundYour = true
			for _, r := range sec.Rows {
				if r.Title == "solo-gh-skill" || r.Title == "pack-one" || r.Title == "pack-two" {
					t.Fatalf("GitHub skill %q leaked into Your skills", r.Title)
				}
				if r.StatusTone != "" {
					t.Fatalf("clean skill %q must not have leading status dot, got %q", r.Title, r.StatusTone)
				}
				if r.Meta != "" {
					t.Fatalf("default machine placement row %q must have empty Meta, got %q", r.Title, r.Meta)
				}
				if r.Details != nil && r.Details.Summary != "" {
					t.Fatalf("row %q duplicated description in Details.Summary: %q", r.Title, r.Details.Summary)
				}
			}
		case "From solo/one-pack":
			foundSolo = true
			if sec.Icon != "github" || sec.Count != 0 || len(sec.Rows) != 1 || sec.Collapsed || len(sec.Actions) != 0 || len(sec.OverflowActions) < 3 {
				t.Fatalf("unexpected solo GitHub section: %+v", sec)
			}
		case "From acme/multi-pack":
			foundMulti = true
			if sec.Icon != "github" || sec.Count != 0 || len(sec.Rows) != 2 || sec.Collapsed || len(sec.Actions) != 0 || len(sec.OverflowActions) < 3 {
				t.Fatalf("unexpected multi GitHub section: %+v", sec)
			}
			if len(sec.Badges) == 0 || sec.Badges[0].Label != "2 / 2 on" {
				t.Fatalf("expected '2 / 2 on' counter badge on multi-pack, got %+v", sec.Badges)
			}
			for _, b := range sec.Badges {
				if b.Label == "Auto-updates" {
					t.Fatalf("healthy pack must omit 'Auto-updates' pill, got %+v", sec.Badges)
				}
			}
			for _, r := range sec.Rows {
				if r.StatusTone != "" {
					t.Fatalf("clean pack skill %q must not have leading status dot, got %q", r.Title, r.StatusTone)
				}
				if r.Meta != "" {
					t.Fatalf("default machine placement row %q must have empty Meta, got %q", r.Title, r.Meta)
				}
				for _, b := range r.Badges {
					if b.Label == "Auto" || b.Label == "GitHub" {
						t.Fatalf("clean pack skill %q must not repeat %q badge", r.Title, b.Label)
					}
				}
			}
		case "From acme/big-pack":
			foundBig = true
			if sec.Icon != "github" || sec.Count != 0 || !sec.Collapsible || !sec.Collapsed || len(sec.Rows) != 6 {
				t.Fatalf("expected 6-skill big-pack to auto-collapse with Count=0, got %+v", sec)
			}
			if len(sec.Badges) == 0 || sec.Badges[0].Label != "6 / 6 on" {
				t.Fatalf("expected '6 / 6 on' counter badge on big-pack, got %+v", sec.Badges)
			}
		}
	}
	if !foundYour || !foundSolo || !foundMulti || !foundBig {
		t.Fatalf("missing expected Desktop sections: your=%v solo=%v multi=%v big=%v", foundYour, foundSolo, foundMulti, foundBig)
	}
}

func TestWebDesktopMemoryScopeAndHostParity(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()
	projRoot := t.TempDir()
	env.state.Sources.Projects = append(env.state.Sources.Projects, store.Project{
		Name: kernel.Slug("demo-proj"),
		Root: projRoot,
	})

	knowledge := env.state.Sources.Knowledge
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(knowledge, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	writeFile("memory/global-shared.md", "---\ndescription: Global shared note\nmetadata:\n  type: user\n---\n\nShared body.\n")
	writeFile("memory/host-note.md", "---\ndescription: Host note\nmetadata:\n  type: feedback\n  host: node1\n---\n\nHost body.\n")
	writeFile("memory/projects/demo-proj/proj-note.md", "---\ndescription: Project note\nmetadata:\n  type: project\n---\n\nProject body.\n")

	repo, err := git.Open(knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{
		"memory/global-shared.md",
		"memory/host-note.md",
		"memory/projects/demo-proj/proj-note.md",
	}, "Seed memory scope parity fixture", ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("repo.Close: %v", cErr)
	}
	env.state.Invalidate()

	cases := []struct {
		name        string
		webPath     string
		apiPath     string
		wantCount   string
		wantPresent []string
		wantAbsent  []string
	}{
		{
			name:        "global memory excludes project notes",
			webPath:     "/memory",
			apiPath:     "/api/ui/screen?path=/memory",
			wantCount:   "2 notes",
			wantPresent: []string{"global-shared", "host-note"},
			wantAbsent:  []string{"proj-note"},
		},
		{
			name:        "project scope shows only project note",
			webPath:     "/memory?scope=demo-proj",
			apiPath:     "/api/ui/screen?path=/memory&scope=demo-proj",
			wantCount:   "1 note",
			wantPresent: []string{"proj-note"},
			wantAbsent:  []string{"global-shared", "host-note"},
		},
		{
			name:        "host shared filters to shared global note",
			webPath:     "/memory?host=shared",
			apiPath:     "/api/ui/screen?path=/memory&host=shared",
			wantCount:   "2 notes",
			wantPresent: []string{"global-shared"},
			wantAbsent:  []string{"host-note", "proj-note"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			htmlResp, htmlBody := env.do(http.MethodGet, tc.webPath, nil, map[string]string{"Accept": "text/html"})
			if htmlResp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s HTML = %d, want 200", tc.webPath, htmlResp.StatusCode)
			}
			apiResp, apiBody := env.do(http.MethodGet, tc.apiPath, nil, map[string]string{"Accept": "application/json"})
			if apiResp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s API = %d, want 200 (%s)", tc.apiPath, apiResp.StatusCode, apiBody)
			}
			var scr coreui.Screen
			if err := json.Unmarshal([]byte(apiBody), &scr); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.apiPath, err)
			}
			if scr.CountLabel != tc.wantCount {
				t.Fatalf("Desktop %s CountLabel = %q, want %q", tc.apiPath, scr.CountLabel, tc.wantCount)
			}
			if !strings.Contains(htmlBody, tc.wantCount) {
				t.Fatalf("Web Hub %s HTML missing count label %q", tc.webPath, tc.wantCount)
			}

			rowSet := map[string]bool{}
			for _, sec := range scr.Sections {
				if sec.ID == "memory-list" {
					for _, r := range sec.Rows {
						rowSet[r.Title] = true
					}
				}
			}
			for _, want := range tc.wantPresent {
				if !rowSet[want] {
					t.Fatalf("Desktop %s missing row %q (rows=%v)", tc.apiPath, want, rowSet)
				}
				if !strings.Contains(htmlBody, want) {
					t.Fatalf("Web Hub %s HTML missing note %q", tc.webPath, want)
				}
			}
			for _, bad := range tc.wantAbsent {
				if rowSet[bad] {
					t.Fatalf("Desktop %s leaked row %q (rows=%v)", tc.apiPath, bad, rowSet)
				}
				if strings.Contains(htmlBody, ">"+bad+"<") {
					t.Fatalf("Web Hub %s HTML leaked note %q", tc.webPath, bad)
				}
			}
		})
	}
}
