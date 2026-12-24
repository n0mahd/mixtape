package web_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
)

var emptyListItemRE = regexp.MustCompile(`<li[^>]*>\s*</li>`)

func TestPendingHookProposalsRenderAndModeApproval(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Seed an existing live hook in Knowledge so we can test Edit + diff rendering.
	liveDir := filepath.Join(env.state.Sources.Knowledge, "hooks", "existing-guard")
	if err := os.MkdirAll(liveDir, 0o750); err != nil {
		t.Fatalf("mkdir live hook: %v", err)
	}
	liveManifest := "description = \"Old guard description\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 10\nharnesses = [\"claude-code\"]\n"
	liveScript := "#!/bin/sh\necho old-guard\n"
	if err := os.WriteFile(filepath.Join(liveDir, "hook.toml"), []byte(liveManifest), 0o600); err != nil {
		t.Fatalf("write live hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "run.sh"), []byte(liveScript), 0o600); err != nil {
		t.Fatalf("write live run.sh: %v", err)
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{"hooks/existing-guard/hook.toml", "hooks/existing-guard/run.sh"}, "Add existing-guard hook", ""); cmErr != nil {
		t.Fatalf("commit live hook: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}

	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	// 1. New hook proposal (staged by agent with enabled = false to test Approve & Enable).
	newProp, _, err := env.state.Writer.Proposals.SubmitAgent("laptop", catalog.NewProposal{
		Key:   "11111111111111111111111111111111",
		Kind:  catalog.ProposalHook,
		Name:  "fresh-guard",
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("description = \"Block risky shell deploys\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 15\nenabled = false\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64("#!/bin/sh\nset -e\necho fresh-check\n"),
				Executable: true,
			},
		},
	}, hubapi.AgentStageMeta{}, 1_700_000_300)
	if err != nil {
		t.Fatalf("SubmitAgent fresh-guard: %v", err)
	}

	// 2. Edit hook proposal targeting existing live hook (with changes to both hook.toml and run.sh).
	editProp, _, err := env.state.Writer.Proposals.SubmitAgent("oauth:claude-web", catalog.NewProposal{
		Key:   "22222222222222222222222222222222",
		Kind:  catalog.ProposalHook,
		Name:  "existing-guard",
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("description = \"Updated guard description\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash|Write\"\nrun = \"run.sh\"\ntimeout = 20\nharnesses = [\"claude-code\", \"codex\"]\nmachines = [\"laptop\"]\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64("#!/bin/sh\necho new-guard\n"),
				Executable: true,
			},
		},
	}, hubapi.AgentStageMeta{}, 1_700_000_301)
	if err != nil {
		t.Fatalf("SubmitAgent existing-guard: %v", err)
	}

	// 3. Malformed hook.toml proposal (must render as blocked fallback, never empty <li>).
	brokenProp, _, err := env.state.Writer.Proposals.SubmitAgent("laptop", catalog.NewProposal{
		Key:   "33333333333333333333333333333333",
		Kind:  catalog.ProposalHook,
		Name:  "broken-guard",
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("not valid toml = = =\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64("#!/bin/sh\necho broken\n"),
				Executable: true,
			},
		},
	}, hubapi.AgentStageMeta{}, 1_700_000_302)
	if err != nil {
		t.Fatalf("SubmitAgent broken-guard: %v", err)
	}

	// Verify both /hooks and /proposals render every hook proposal with full details and zero empty <li>.
	for _, route := range []string{"/hooks", "/proposals"} {
		resp, body := env.do(http.MethodGet, route, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status=%d", route, resp.StatusCode)
		}
		if emptyListItemRE.MatchString(body) {
			t.Fatalf("GET %s rendered an empty <li> element", route)
		}
		for _, want := range []string{
			`<details class="row proposal hook-proposal" data-proposal="fresh-guard" data-proposal-id="` + newProp.ID + `"`,
			`<details class="row proposal hook-proposal" data-proposal="existing-guard" data-proposal-id="` + editProp.ID + `"`,
			`<details class="row proposal hook-proposal" data-proposal="broken-guard" data-proposal-id="` + brokenProp.ID + `"`,
			"Block risky shell deploys",
			"New hook",
			"Edit existing hook",
			"Changes against live hook",
			"Agent on laptop",
			"Agent via claude-web",
			"every agent with this event",
			"All machines",
			"Claude and Codex",
			"pre-tool-use",
			"run.sh · 15s",
			"run.sh · 20s",
			`<span class="d-del del">-echo old-guard</span>`,
			`<span class="d-add add">&#43;echo new-guard</span>`,
			"hook.toml isn&#39;t valid",
			`name="mode" value="enable"`,
			`name="mode" value="paused"`,
			"Approve &amp; Enable",
			"Approve Paused",
			`aria-label="Reject hook broken-guard"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s missing expected content %q", route, want)
			}
		}
		// Malformed proposal must NOT show Approve buttons (only Reject).
		if strings.Contains(body, `aria-label="Approve and enable hook broken-guard"`) {
			t.Errorf("GET %s should not render Approve button for blocked proposal broken-guard", route)
		}

		// Verify top-of-drawer action placement and zero duplicate bottom buttons for each proposal.
		extractDrawer := func(propID string) string {
			t.Helper()
			marker := `data-proposal-id="` + propID + `"`
			start := strings.Index(body, marker)
			if start < 0 {
				t.Fatalf("GET %s missing proposal %s", route, propID)
			}
			rest := body[start:]
			drawerStart := strings.Index(rest, `<div class="drawer">`)
			drawerEnd := strings.Index(rest, `</details>`)
			if drawerStart < 0 || drawerEnd < 0 || drawerEnd <= drawerStart {
				t.Fatalf("GET %s malformed drawer for proposal %s", route, propID)
			}
			return rest[drawerStart:drawerEnd]
		}

		for _, tc := range []struct {
			id      string
			name    string
			hasDiff bool
		}{
			{id: newProp.ID, name: "fresh-guard", hasDiff: false},
			{id: editProp.ID, name: "existing-guard", hasDiff: true},
		} {
			drawer := extractDrawer(tc.id)
			if strings.Contains(drawer, `drawer-foot`) {
				t.Errorf("GET %s %s drawer must not contain bottom drawer-foot", route, tc.name)
			}
			if got := strings.Count(drawer, `drawer-head proposal-actions`); got != 1 {
				t.Errorf("GET %s %s drawer-head count = %d, want 1", route, tc.name, got)
			}
			if got := strings.Count(drawer, `Approve &amp; Enable`); got != 1 {
				t.Errorf("GET %s %s Approve & Enable count = %d, want 1", route, tc.name, got)
			}
			if got := strings.Count(drawer, `Approve Paused`); got != 1 {
				t.Errorf("GET %s %s Approve Paused count = %d, want 1", route, tc.name, got)
			}
			if got := strings.Count(drawer, `aria-label="Reject hook `+tc.name+`"`); got != 1 {
				t.Errorf("GET %s %s Reject count = %d, want 1", route, tc.name, got)
			}
			idxHead := strings.Index(drawer, `<div class="drawer-head proposal-actions">`)
			idxEnable := strings.Index(drawer, `Approve &amp; Enable`)
			idxPaused := strings.Index(drawer, `Approve Paused`)
			idxReject := strings.Index(drawer, `aria-label="Reject hook `+tc.name+`"`)
			idxFacts := strings.Index(drawer, `<dl class="facts">`)
			idxCode := strings.Index(drawer, `class="ink-block wrap proposal-code"`)
			if idxHead < 0 || idxHead >= idxEnable || idxEnable >= idxPaused || idxPaused >= idxReject || idxReject >= idxFacts || idxFacts >= idxCode {
				t.Errorf("GET %s %s action ordering invalid: head=%d enable=%d paused=%d reject=%d facts=%d code=%d",
					route, tc.name, idxHead, idxEnable, idxPaused, idxReject, idxFacts, idxCode)
			}
			if tc.hasDiff {
				idxDiff := strings.Index(drawer, `Changes against live hook`)
				if idxReject >= idxFacts || idxFacts >= idxDiff || idxDiff >= idxCode {
					t.Errorf("GET %s %s diff ordering invalid: reject=%d facts=%d diff=%d code=%d",
						route, tc.name, idxReject, idxFacts, idxDiff, idxCode)
				}
			}
		}

		brokenDrawer := extractDrawer(brokenProp.ID)
		if strings.Contains(brokenDrawer, `drawer-foot`) {
			t.Errorf("GET %s broken-guard drawer must not contain bottom drawer-foot", route)
		}
		if strings.Contains(brokenDrawer, `<div class="row-actions">`) {
			t.Errorf("GET %s broken-guard blocked drawer must not render empty row-actions", route)
		}
		if got := strings.Count(brokenDrawer, `aria-label="Reject hook broken-guard"`); got != 1 {
			t.Errorf("GET %s broken-guard Reject count = %d, want 1", route, got)
		}
		idxHead := strings.Index(brokenDrawer, `<div class="drawer-head proposal-actions">`)
		idxReject := strings.Index(brokenDrawer, `aria-label="Reject hook broken-guard"`)
		idxBlocked := strings.Index(brokenDrawer, `hook.toml isn&#39;t valid`)
		idxFacts := strings.Index(brokenDrawer, `<dl class="facts">`)
		idxCode := strings.Index(brokenDrawer, `class="ink-block wrap proposal-code"`)
		if idxHead < 0 || idxHead >= idxReject || idxReject >= idxBlocked || idxBlocked >= idxFacts || idxFacts >= idxCode {
			t.Errorf("GET %s broken-guard ordering invalid: head=%d reject=%d blocked=%d facts=%d code=%d",
				route, idxHead, idxReject, idxBlocked, idxFacts, idxCode)
		}
	}

	// Invalid mode must return 400 Bad Request and leave proposal untouched.
	r, body := env.postForm("/proposals/"+newProp.ID+"/approve", url.Values{"mode": {"bogus"}})
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST approve with invalid mode: expected 400, got %d body=%s", r.StatusCode, body)
	}
	if _, stErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "hooks", "fresh-guard", "hook.toml")); !os.IsNotExist(stErr) {
		t.Fatalf("invalid mode unexpectedly created fresh-guard")
	}

	// Missing passkey grant must still return 403 for both mode=paused and mode=enable.
	for _, m := range []string{"paused", "enable"} {
		r, body = env.postForm("/proposals/"+newProp.ID+"/approve", url.Values{"mode": {m}})
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("POST approve mode=%s without grant: expected 403, got %d body=%s", m, r.StatusCode, body)
		}
	}

	// Approve editProp with mode=paused + valid passkey grant -> writes enabled = false.
	pausedGrant := env.issueConfirmGrant("approve_proposal:" + editProp.ID)
	r, body = env.postForm("/proposals/"+editProp.ID+"/approve", url.Values{
		"grant": {pausedGrant},
		"mode":  {"paused"},
		"back":  {"/hooks"},
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("POST approve editProp mode=paused: expected 200, got %d body=%s", r.StatusCode, body)
	}
	pausedRaw, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "hooks", "existing-guard", "hook.toml"))
	if err != nil {
		t.Fatalf("read existing-guard/hook.toml: %v", err)
	}
	if !strings.Contains(string(pausedRaw), "enabled = false") {
		t.Fatalf("expected enabled = false after mode=paused approval, got:\n%s", pausedRaw)
	}
	parsedEdit, err := store.ParseHookManifest(string(pausedRaw))
	if err != nil || parsedEdit.Enabled {
		t.Fatalf("expected existing-guard to parse as disabled, err=%v enabled=%v", err, parsedEdit.Enabled)
	}

	// Approve newProp (staged with enabled = false) with mode=enable + valid passkey grant -> writes enabled hook.
	enableGrant := env.issueConfirmGrant("approve_proposal:" + newProp.ID)
	r, body = env.postForm("/proposals/"+newProp.ID+"/approve", url.Values{
		"grant": {enableGrant},
		"mode":  {"enable"},
		"back":  {"/hooks"},
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("POST approve newProp mode=enable: expected 200, got %d body=%s", r.StatusCode, body)
	}
	enabledRaw, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "hooks", "fresh-guard", "hook.toml"))
	if err != nil {
		t.Fatalf("read fresh-guard/hook.toml: %v", err)
	}
	if strings.Contains(string(enabledRaw), "enabled = false") {
		t.Fatalf("expected mode=enable approval not to write enabled = false, got:\n%s", enabledRaw)
	}
	parsedNew, err := store.ParseHookManifest(string(enabledRaw))
	if err != nil || !parsedNew.Enabled {
		t.Fatalf("expected fresh-guard to parse as enabled, err=%v enabled=%v", err, parsedNew.Enabled)
	}
}

func TestMultiFileProposeHookRendersGuardPyDiffAndCodeAndApprovesExecMode(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Seed an existing live hook with an older guard.py so we exercise diff + inline code rendering.
	liveDir := filepath.Join(env.state.Sources.Knowledge, "hooks", "py-multi")
	if err := os.MkdirAll(liveDir, 0o750); err != nil {
		t.Fatalf("mkdir live hook: %v", err)
	}
	liveManifest := "description = \"Python multi-file guard\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\n"
	liveScript := "#!/bin/sh\nexec \"$(dirname \"$0\")/guard.py\" \"$@\"\n"
	liveGuard := "#!/usr/bin/env python3\nprint('old-guard-helper')\n"
	if err := os.WriteFile(filepath.Join(liveDir, "hook.toml"), []byte(liveManifest), 0o600); err != nil {
		t.Fatalf("write live hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "run.sh"), []byte(liveScript), 0o600); err != nil {
		t.Fatalf("write live run.sh: %v", err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "guard.py"), []byte(liveGuard), 0o600); err != nil {
		t.Fatalf("write live guard.py: %v", err)
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{
		"hooks/py-multi/hook.toml",
		"hooks/py-multi/run.sh",
		"hooks/py-multi/guard.py",
	}, "Add py-multi hook", ""); cmErr != nil {
		t.Fatalf("commit live hook: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}

	// Stage an edit via MCP propose_hook updating guard.py and adding helper.txt.
	out := env.state.DispatchCoreMCPTool(context.Background(), "laptop", "propose_hook", map[string]any{
		"name":    "py-multi",
		"event":   "pre-tool-use",
		"matcher": "Bash",
		"script":  "#!/bin/sh\nexec \"$(dirname \"$0\")/guard.py\" \"$@\"\n",
		"files": []any{
			map[string]any{
				"path":       "guard.py",
				"content":    "#!/usr/bin/env python3\nprint('new-guard-helper')\n",
				"executable": true,
			},
			map[string]any{
				"path":    "helper.txt",
				"content": "allowlist-v2\n",
			},
		},
	})
	if !out.OK {
		t.Fatalf("propose_hook failed: reason=%q msg=%q", out.AuditReason, out.Message)
	}
	payload, ok := out.Value.(map[string]any)
	if !ok {
		t.Fatalf("unexpected payload type: %T", out.Value)
	}
	propID, ok := payload["id"].(string)
	if !ok || propID == "" {
		t.Fatalf("expected non-empty proposal id, got %+v", payload)
	}

	// Verify both /hooks and /proposals render guard.py's diff and inline code preview.
	for _, route := range []string{"/hooks", "/proposals"} {
		resp, body := env.do(http.MethodGet, route, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status=%d", route, resp.StatusCode)
		}
		for _, want := range []string{
			`<details class="row proposal hook-proposal" data-proposal="py-multi" data-proposal-id="` + propID + `"`,
			"Edit existing hook",
			"Changes against live hook",
			`<p class="drawer-note mono">guard.py</p>`,
			`<span class="d-del del">-print(&#39;old-guard-helper&#39;)</span>`,
			`<span class="d-add add">&#43;print(&#39;new-guard-helper&#39;)</span>`,
			`<pre class="ink-block wrap proposal-code">#!/usr/bin/env python3` + "\n" + `print(&#39;new-guard-helper&#39;)` + "\n" + `</pre>`,
			`<p class="drawer-note mono">helper.txt</p>`,
			`<span class="d-add add">&#43;allowlist-v2</span>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s missing expected content %q", route, want)
			}
		}
	}

	// Approve via POST /proposals/{id}/approve and verify guard.py lands with mode 0755.
	grant := env.issueConfirmGrant("approve_proposal:" + propID)
	r, body := env.postForm("/proposals/"+propID+"/approve", url.Values{
		"grant": {grant},
		"mode":  {"enable"},
		"back":  {"/hooks"},
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("POST approve py-multi: expected 200, got %d body=%s", r.StatusCode, body)
	}
	guardPath := filepath.Join(env.state.Sources.Knowledge, "hooks", "py-multi", "guard.py")
	guardBytes, err := os.ReadFile(guardPath) // #nosec G304 -- test path inside t.TempDir()
	if err != nil {
		t.Fatalf("read approved guard.py: %v", err)
	}
	if !strings.Contains(string(guardBytes), "new-guard-helper") {
		t.Fatalf("unexpected guard.py contents: %q", string(guardBytes))
	}
	guardInfo, err := os.Stat(guardPath)
	if err != nil {
		t.Fatalf("stat guard.py: %v", err)
	}
	if guardInfo.Mode().Perm() != 0o755 {
		t.Fatalf("expected guard.py mode 0755, got %04o", guardInfo.Mode().Perm())
	}
	helperInfo, err := os.Stat(filepath.Join(env.state.Sources.Knowledge, "hooks", "py-multi", "helper.txt"))
	if err != nil {
		t.Fatalf("stat helper.txt: %v", err)
	}
	if helperInfo.Mode().Perm() != 0o644 {
		t.Fatalf("expected helper.txt mode 0644, got %04o", helperInfo.Mode().Perm())
	}
}
