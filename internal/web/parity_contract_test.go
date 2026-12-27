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
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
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

	var homeDoc *html.Node
	var homeScr coreui.Screen
	var cookiesDoc *html.Node
	var cookiesScr coreui.Screen
	var hooksDoc *html.Node
	var hooksScr coreui.Screen
	var settingsDoc *html.Node
	var settingsScr coreui.Screen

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

			switch route {
			case "/":
				homeDoc = doc
				homeScr = scr
			case "/cookies":
				cookiesDoc = doc
				cookiesScr = scr
			case "/hooks":
				hooksDoc = doc
				hooksScr = scr
			case "/settings":
				settingsDoc = doc
				settingsScr = scr
			}
		})
	}

	t.Run("home-parity", func(t *testing.T) {
		assertHomeParity(t, homeDoc, homeScr)
	})

	t.Run("cookies-on-parity", func(t *testing.T) {
		assertCookiesOnParity(t, cookiesDoc, cookiesScr)
	})

	t.Run("hooks-edit-proposal-parity", func(t *testing.T) {
		assertHooksEditProposalParity(t, hooksDoc, hooksScr)
	})

	t.Run("settings-updates-parity", func(t *testing.T) {
		assertSettingsUpdatesParity(t, settingsDoc, settingsScr)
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
