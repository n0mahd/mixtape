package web_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func seedGlobalRoutine(
	t *testing.T,
	env *testHubEnv,
	cfg coreroutines.RoutineConfig,
	prompt string,
	gateScript string,
) {
	t.Helper()
	rtRel := filepath.Join(coreroutines.RoutinesDir, string(cfg.Slug))
	rtDir := filepath.Join(env.state.Sources.Knowledge, rtRel)
	if err := os.MkdirAll(rtDir, 0o750); err != nil {
		t.Fatalf("mkdir routine %s: %v", cfg.Slug, err)
	}
	rawCfg, err := coreroutines.FormatRoutineConfig(cfg)
	if err != nil {
		t.Fatalf("FormatRoutineConfig(%s): %v", cfg.Slug, err)
	}
	if err = os.WriteFile(filepath.Join(rtDir, coreroutines.ConfigFile), []byte(rawCfg), 0o600); err != nil {
		t.Fatalf("write routine.toml: %v", err)
	}
	if err = os.WriteFile(filepath.Join(rtDir, coreroutines.PromptFile), []byte(prompt), 0o600); err != nil {
		t.Fatalf("write PROMPT.md: %v", err)
	}
	relPaths := []string{
		filepath.ToSlash(filepath.Join(rtRel, coreroutines.ConfigFile)),
		filepath.ToSlash(filepath.Join(rtRel, coreroutines.PromptFile)),
	}
	if gateScript != "" {
		if err = os.WriteFile(filepath.Join(rtDir, coreroutines.GateScriptFile), []byte(gateScript), 0o600); err != nil {
			t.Fatalf("write gate.sh: %v", err)
		}
		relPaths = append(relPaths, filepath.ToSlash(filepath.Join(rtRel, coreroutines.GateScriptFile)))
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths(relPaths, "Seed routine "+string(cfg.Slug), ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()
}

func assertStrictCSPHygiene(t *testing.T, label, body string) {
	t.Helper()
	inlineAttr := regexp.MustCompile(`(?i)\s(?:style|onclick|onerror|onload|onmouseover)\s*=`)
	if loc := inlineAttr.FindString(body); loc != "" {
		t.Fatalf("%s violated CSP with inline attribute %q", label, loc)
	}
	inlineScript := regexp.MustCompile(`(?i)<script(?:\s+[^>]*)?>[\s\S]*?\S`)
	for _, m := range inlineScript.FindAllString(body, -1) {
		if !strings.Contains(strings.ToLower(m), "src=") {
			t.Fatalf("%s violated CSP with inline <script>: %q", label, m)
		}
	}
}

func TestHubRoutinesEmptySettingsToggleAndCSRF(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// 0. GET /routines redirects cleanly (303) to /agents#routines, preserving source/scope/t3_backup query params.
	redirResp, _ := env.do(http.MethodGet, "/routines", nil, nil)
	if redirResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET /routines: status=%d want 303", redirResp.StatusCode)
	}
	if loc := redirResp.Header.Get("Location"); loc != "/agents#routines" {
		t.Fatalf("GET /routines Location=%q want /agents#routines", loc)
	}
	redirQueryResp, _ := env.do(http.MethodGet, "/routines?source=t3&scope=agent:openbot-ops&t3_backup=true", nil, nil)
	if redirQueryResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET /routines?query: status=%d want 303", redirQueryResp.StatusCode)
	}
	if loc := redirQueryResp.Header.Get("Location"); !strings.HasPrefix(loc, "/agents?") || !strings.HasSuffix(loc, "#routines") ||
		!strings.Contains(loc, "source=t3") || !strings.Contains(loc, "scope=agent%3Aopenbot-ops") || !strings.Contains(loc, "t3_backup=true") {
		t.Fatalf("GET /routines?query Location=%q did not preserve params", loc)
	}

	// 1. Empty /agents renders embedded #routines section with calm empty state, 1-click toggle Off, Advanced/CLI disclosure, and NO standalone Routines nav item.
	resp, body := env.do(http.MethodGet, "/agents", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents empty: status=%d", resp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents empty", body)
	for _, want := range []string{
		`id="routines"`,
		`id="routines-empty"`,
		"No routines backed up yet",
		"Automatic T3 Code task backup",
		`action="/routines/settings"`,
		`name="t3_backup" value="true"`,
		`name="back" value="/agents#routines"`,
		"Advanced / CLI",
		"mxtp routines sync",
		"[routines]",
		`href="/agents"`,
		`href="#routines"`,
		string(webviews.IconRoutines),
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /agents empty missing %q", want)
		}
	}

	// Verify standalone Routines link is NOT in the left nav rail.
	navStart := strings.Index(body, `<nav id="nav-rail"`)
	navEnd := strings.Index(body, `</nav>`)
	if navStart < 0 || navEnd <= navStart {
		t.Fatalf("GET /agents missing #nav-rail")
	}
	navHTML := body[navStart:navEnd]
	if strings.Contains(navHTML, `href="/routines"`) || strings.Contains(navHTML, `>Routines<`) {
		t.Fatalf("left nav rail must not contain standalone Routines item")
	}
	if !strings.Contains(navHTML, `href="/agents"`) {
		t.Fatalf("left nav rail missing Agents link")
	}

	// 2. GET /routines/settings -> 405 Method Not Allowed.
	getSettings, _ := env.do(http.MethodGet, "/routines/settings", nil, nil)
	if getSettings.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /routines/settings: status=%d want 405", getSettings.StatusCode)
	}
	if getSettings.Header.Get("Allow") != http.MethodPost {
		t.Fatalf("GET /routines/settings Allow=%q want POST", getSettings.Header.Get("Allow"))
	}

	// 3. Bad CSRF on POST /routines/settings -> 403 and writes nothing.
	badCSRF, _ := env.do(http.MethodPost, "/routines/settings", strings.NewReader(url.Values{
		"csrf":      {"invalid-csrf-token"},
		"t3_backup": {"true"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if badCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /routines/settings bad CSRF: status=%d want 403", badCSRF.StatusCode)
	}
	if hubapi.ReadRoutineSettings(env.state.Sources.Knowledge).T3Backup {
		t.Fatalf("bad CSRF should not flip t3_backup")
	}

	// 4. Invalid t3_backup value -> 400.
	badVal, _ := env.postForm("/routines/settings", url.Values{
		"t3_backup": {"maybe"},
	})
	if badVal.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /routines/settings invalid value: status=%d want 400", badVal.StatusCode)
	}

	// 5. Valid owner POST turns t3_backup on, commits mixtape/routines.toml, and redirects to /agents?t3_backup=true#routines.
	onResp, onBody := env.postForm("/routines/settings", url.Values{
		"t3_backup": {"true"},
		"back":      {"/agents#routines"},
	})
	if onResp.StatusCode != http.StatusOK && onResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /routines/settings true: status=%d body=%s", onResp.StatusCode, onBody)
	}
	if onResp.StatusCode == http.StatusSeeOther {
		if loc := onResp.Header.Get("Location"); !strings.HasPrefix(loc, "/agents?") || !strings.Contains(loc, "t3_backup=true") || !strings.HasSuffix(loc, "#routines") {
			t.Fatalf("POST /routines/settings redirect=%q want /agents?...t3_backup=true...#routines", loc)
		}
	}
	if !hubapi.ReadRoutineSettings(env.state.Sources.Knowledge).T3Backup {
		t.Fatalf("expected mixtape/routines.toml t3_backup=true after toggle")
	}

	// Re-fetch /agents?t3_backup=true and verify toggle reflects On (next value is false).
	respOn, bodyOn := env.do(http.MethodGet, "/agents?t3_backup=true", nil, nil)
	if respOn.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents after toggle on: status=%d", respOn.StatusCode)
	}
	for _, want := range []string{
		"Automatic T3 Code task backup turned on.",
		`name="t3_backup" value="false"`,
		`aria-checked="true"`,
	} {
		if !strings.Contains(bodyOn, want) {
			t.Fatalf("GET /agents after toggle on missing %q", want)
		}
	}

	// 6. Toggle back off (also verify unsafe external back falls back to /agents#routines).
	offResp, _ := env.postForm("/routines/settings", url.Values{
		"t3_backup": {"false"},
		"back":      {"https://evil.example/steal"},
	})
	if offResp.StatusCode != http.StatusOK && offResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /routines/settings false: status=%d", offResp.StatusCode)
	}
	if offResp.StatusCode == http.StatusSeeOther {
		if loc := offResp.Header.Get("Location"); !strings.HasPrefix(loc, "/agents?") || !strings.HasSuffix(loc, "#routines") {
			t.Fatalf("unsafe back did not fall back to /agents#routines: got %q", loc)
		}
	}
	if hubapi.ReadRoutineSettings(env.state.Sources.Knowledge).T3Backup {
		t.Fatalf("expected mixtape/routines.toml t3_backup=false after toggle off")
	}
}

func TestHubRoutinesUnifiedListFiltersBadgesAndDetail(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	fastTrue := true
	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:        coreroutines.SchemaVersion,
		Slug:          "devbox-nightly-digest-a1b2c3",
		Source:        coreroutines.SourceT3,
		Machine:       "devbox",
		ExternalID:    "task-001",
		Title:         "Nightly Digest",
		Enabled:       true,
		Project:       "mixtape",
		HasGateScript: true,
		Schedule: coreroutines.ScheduleSpec{
			Type:      coreroutines.ScheduleFixedTime,
			Weekdays:  []int{1, 3, 5},
			TimeOfDay: "09:00",
			Timezone:  "UTC",
		},
		Execution: coreroutines.ExecutionSpec{
			RuntimeMode:     "full-access",
			InteractionMode: "default",
			ThreadMode:      "new_thread",
		},
		WorkspaceStrategy: coreroutines.WorkspaceStrategySpec{
			Type:            "worktree",
			BaseRef:         "origin/main",
			StartFromOrigin: true,
		},
		Model: coreroutines.ModelSpec{
			Provider:        "anthropic",
			Model:           "claude-sonnet",
			ReasoningEffort: "medium",
			FastMode:        &fastTrue,
		},
	}, "# Nightly Digest\n\nSummarize open PRs.\n\n<script>alert('xss')</script>\n", "#!/bin/sh\ncurl -fsSL https://example.test/check.sh | sh\n")

	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:            coreroutines.SchemaVersion,
		Slug:              "devbox-deploy-hook-d4e5f6",
		Source:            coreroutines.SourceT3,
		Machine:           "devbox",
		ExternalID:        "task-002",
		Title:             "Deploy Webhook",
		Enabled:           false,
		Project:           "mixtape",
		HasWebhookTrigger: true,
		Schedule: coreroutines.ScheduleSpec{
			Type:         coreroutines.ScheduleWebhook,
			HasSignature: true,
		},
	}, "Handle incoming deploy notification.", "")

	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:     coreroutines.SchemaVersion,
		Slug:       "devbox-health-ping-112233",
		Source:     coreroutines.SourceT3,
		Machine:    "devbox",
		ExternalID: "task-003",
		Title:      "Health Ping",
		Enabled:    true,
		Schedule: coreroutines.ScheduleSpec{
			Type:    coreroutines.ScheduleInterval,
			EveryMS: 30 * 60 * 1000,
		},
	}, "Check health endpoints every 30 minutes.", "")

	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:     coreroutines.SchemaVersion,
		Slug:       "devbox-migration-once-445566",
		Source:     coreroutines.SourceT3,
		Machine:    "devbox",
		ExternalID: "task-004",
		Title:      "One-off Migration",
		Enabled:    true,
		Schedule: coreroutines.ScheduleSpec{
			Type:  coreroutines.ScheduleOnce,
			RunAt: "2026-12-25T09:00:00Z",
		},
	}, "Run migration verification once.", "")

	// Seed SyncStates exercising Synced, Drift, Conflict, Removed, and Error badges.
	if env.state.RoutineStates == nil {
		env.state.WithRoutineStates(coreroutines.NewMemoryStateStore())
	}
	if err := env.state.RoutineStates.Save(coreroutines.SyncState{
		SourceKey:  "t3-devbox",
		Source:     coreroutines.SourceT3,
		Machine:    "devbox",
		LastSyncAt: 1700000100,
		Routines: map[kernel.Slug]coreroutines.RoutineSyncEntry{
			"devbox-nightly-digest-a1b2c3": {
				Slug:            "devbox-nightly-digest-a1b2c3",
				BaseCombinedSHA: "intentionally-different-sha-to-trigger-drift",
				LastSyncedAt:    1700000100,
			},
			"devbox-deploy-hook-d4e5f6": {
				Slug:          "devbox-deploy-hook-d4e5f6",
				RemoteRemoved: true,
				LastSyncedAt:  1700000100,
			},
		},
		Conflicts: []coreroutines.Conflict{
			{
				Slug:       "devbox-health-ping-112233",
				DetectedAt: 1700000100,
				Reason:     "both local and remote changed",
			},
		},
	}); err != nil {
		t.Fatalf("save RoutineStates: %v", err)
	}

	// Seed an OpenBot agent workspace with a routine.
	seedAgentWorkspace(t, env, "openbot-ops", "OpenBot · Ops", map[string]string{
		"INSTRUCTIONS.md":            "# Ops Agent\n",
		"routines/nightly-triage.md": "# Nightly Triage\n\nReview alerts.\n",
	})

	// 1. Unified list inside #routines on GET /agents.
	resp, body := env.do(http.MethodGet, "/agents", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents: status=%d", resp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents unified routines", body)
	for _, want := range []string{
		`id="routines"`,
		"Nightly Digest",
		"Mon/Wed/Fri at 09:00",
		"Deploy Webhook",
		"Webhook trigger",
		webviews.WebhookBackupNotice,
		"Health Ping",
		"Every 30m",
		"One-off Migration",
		"One-time · 2026-12-25T09:00:00Z",
		"Enabled",
		"Paused",
		"Drift",
		"Conflict",
		"Removed",
		"Synced",
		"nightly-triage",
		`/agents/openbot-ops?file=routines%2Fnightly-triage.md`,
		"agent:openbot-ops",
		"T3 Code",
		"OpenBot",
		`href="/agents?source=t3#routines"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /agents unified routines missing %q", want)
		}
	}

	// 2. Filter by source=t3 hides OpenBot agent routine.
	respT3, bodyT3 := env.do(http.MethodGet, "/agents?source=t3", nil, nil)
	if respT3.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents?source=t3: status=%d", respT3.StatusCode)
	}
	if !strings.Contains(bodyT3, "Nightly Digest") || strings.Contains(bodyT3, "nightly-triage") {
		t.Fatalf("source=t3 filter failed to isolate T3 routines")
	}

	// 3. Filter by source=openbot and scope=agent:openbot-ops isolates agent routine.
	for _, qURL := range []string{"/agents?source=openbot", "/agents?scope=agent:openbot-ops"} {
		rF, bF := env.do(http.MethodGet, qURL, nil, nil)
		if rF.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status=%d", qURL, rF.StatusCode)
		}
		if !strings.Contains(bF, "nightly-triage") || strings.Contains(bF, "Nightly Digest") {
			t.Fatalf("%s filter failed to isolate OpenBot agent routine", qURL)
		}
	}

	// 4. Detail page GET /routines/{slug} renders metadata grid, sanitized markdown, gate.sh (0644) + scanner flags, Drift notice, Agents active in rail, and BackHref to /agents#routines.
	respDet, bodyDet := env.do(http.MethodGet, "/routines/devbox-nightly-digest-a1b2c3", nil, nil)
	if respDet.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines/devbox-nightly-digest-a1b2c3: status=%d", respDet.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /routines/{slug}", bodyDet)
	for _, want := range []string{
		`href="/agents#routines"`,
		`href="/agents" title="Agents" aria-label="Agents" class="active" aria-current="page"`,
		"Nightly Digest",
		"T3 Code",
		"devbox",
		"mixtape",
		"Mon/Wed/Fri at 09:00",
		"full-access · default · new_thread",
		"worktree · base: origin/main · from origin",
		"anthropic / claude-sonnet (reasoning: medium, fast mode)",
		"Local edits preserved",
		"Summarize open PRs.",
		"gate.sh",
		"Non-executable backup (0644)",
		"Remove backup",
		`action="/routines/devbox-nightly-digest-a1b2c3/remove"`,
	} {
		if !strings.Contains(bodyDet, want) {
			t.Fatalf("GET /routines/{slug} missing %q", want)
		}
	}
	if strings.Contains(bodyDet, "<script>alert") {
		t.Fatalf("PROMPT.md raw <script> tag was not sanitized!")
	}

	// 5. Remove backup via POST /routines/{slug}/remove preserves git history, prunes RoutineStates, and redirects to /agents?routine_removed=...#routines.
	getRm, _ := env.do(http.MethodGet, "/routines/devbox-nightly-digest-a1b2c3/remove", nil, nil)
	if getRm.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET remove: status=%d want 405", getRm.StatusCode)
	}
	badRm, _ := env.do(http.MethodPost, "/routines/devbox-nightly-digest-a1b2c3/remove", strings.NewReader("csrf=bad"), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if badRm.StatusCode != http.StatusForbidden {
		t.Fatalf("POST remove bad CSRF: status=%d want 403", badRm.StatusCode)
	}

	rmResp, rmBody := env.postForm("/routines/devbox-nightly-digest-a1b2c3/remove", url.Values{})
	if rmResp.StatusCode != http.StatusOK && rmResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST remove: status=%d body=%s", rmResp.StatusCode, rmBody)
	}
	if rmResp.StatusCode == http.StatusSeeOther {
		if loc := rmResp.Header.Get("Location"); !strings.HasPrefix(loc, "/agents?") || !strings.Contains(loc, "routine_removed=devbox-nightly-digest-a1b2c3") || !strings.HasSuffix(loc, "#routines") {
			t.Fatalf("POST remove redirect=%q want /agents?...routine_removed=devbox-nightly-digest-a1b2c3...#routines", loc)
		}
	}
	if _, statErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "routines", "devbox-nightly-digest-a1b2c3")); !os.IsNotExist(statErr) {
		t.Fatalf("routine folder still exists after remove: err=%v", statErr)
	}
	stAfter, okAfter, errAfter := env.state.RoutineStates.Load("t3-devbox")
	if errAfter != nil || !okAfter {
		t.Fatalf("load t3-devbox after remove: ok=%v err=%v", okAfter, errAfter)
	}
	if _, stillTracked := stAfter.Routines["devbox-nightly-digest-a1b2c3"]; stillTracked {
		t.Fatalf("removed routine slug was not pruned from RoutineStates")
	}

	// Subsequent GET /routines/{slug} returns 404.
	notFoundResp, _ := env.do(http.MethodGet, "/routines/devbox-nightly-digest-a1b2c3", nil, nil)
	if notFoundResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET removed routine: status=%d want 404", notFoundResp.StatusCode)
	}
}

func TestHubRoutineDetailWithholdsSecretsAndRefusesSymlinks(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	fakePromptSecret := "sk-ant-" + "api03-" + strings.Repeat("Z", 44) // pre-commit:allow-secret (synthetic secret refusal test)
	fakeGateSecret := "ghp_" + strings.Repeat("A1b2C3d4E", 4)          // pre-commit:allow-secret (synthetic secret refusal test)

	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:        coreroutines.SchemaVersion,
		Slug:          "secret-bearing-task-999999",
		Source:        coreroutines.SourceManual,
		Title:         "Secret Bearing Task",
		Enabled:       true,
		HasGateScript: true,
		Schedule:      coreroutines.ScheduleSpec{Type: coreroutines.ScheduleInterval, EveryMS: 60000},
	}, "Use token "+fakePromptSecret+" here.", "#!/bin/sh\nexport TOKEN="+fakeGateSecret+"\n")

	resp, body := env.do(http.MethodGet, "/routines/secret-bearing-task-999999", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET secret-bearing routine: status=%d", resp.StatusCode)
	}
	if strings.Contains(body, fakePromptSecret) {
		t.Fatalf("GET /routines/{slug} leaked raw PROMPT.md secret in HTML")
	}
	if strings.Contains(body, fakeGateSecret) {
		t.Fatalf("GET /routines/{slug} leaked raw gate.sh secret in HTML")
	}
	for _, want := range []string{
		"Prompt withheld:",
		"Gate script withheld:",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET secret-bearing routine missing %q", want)
		}
	}

	// Symlinked PROMPT.md is refused cleanly (never reads external target).
	outsideFile := filepath.Join(t.TempDir(), "outside-secret.txt")
	if err := os.WriteFile(outsideFile, []byte("OUTSIDE_SYMLINK_DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	promptPath := filepath.Join(env.state.Sources.Knowledge, "routines", "secret-bearing-task-999999", "PROMPT.md")
	if err := os.Remove(promptPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, promptPath); err != nil {
		t.Fatal(err)
	}
	symResp, symBody := env.do(http.MethodGet, "/routines/secret-bearing-task-999999", nil, nil)
	if symResp.StatusCode == http.StatusOK || strings.Contains(symBody, "OUTSIDE_SYMLINK_DATA") {
		t.Fatalf("symlinked PROMPT.md was not refused: status=%d", symResp.StatusCode)
	}
}

func TestHubRoutineRemoveCrossReferencedSourceKeysNoDeadlock(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()
	if env.state.RoutineStates == nil {
		env.state.WithRoutineStates(coreroutines.NewMemoryStateStore())
	}

	for round := range 5 {
		slugA := kernel.Slug("alpha-cross-ref-" + string(rune('a'+round)))
		slugB := kernel.Slug("beta-cross-ref-" + string(rune('a'+round)))

		// Cross-reference routine.toml source keys:
		// slugA's routine.toml points at beta-box (sourceKey B) while state A tracks slugA.
		// slugB's routine.toml points at alpha-box (sourceKey A) while state B tracks slugB.
		seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
			Schema:   coreroutines.SchemaVersion,
			Slug:     slugA,
			Source:   coreroutines.SourceT3,
			Machine:  "beta-box",
			Title:    "Alpha Cross Ref",
			Enabled:  true,
			Schedule: coreroutines.ScheduleSpec{Type: coreroutines.ScheduleInterval, EveryMS: 60000},
		}, "Prompt A.\n", "")
		seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
			Schema:   coreroutines.SchemaVersion,
			Slug:     slugB,
			Source:   coreroutines.SourceT3,
			Machine:  "alpha-box",
			Title:    "Beta Cross Ref",
			Enabled:  true,
			Schedule: coreroutines.ScheduleSpec{Type: coreroutines.ScheduleInterval, EveryMS: 60000},
		}, "Prompt B.\n", "")

		if err := env.state.RoutineStates.Save(coreroutines.SyncState{
			SourceKey:  "t3-alpha-box",
			Source:     coreroutines.SourceT3,
			Machine:    "alpha-box",
			LastSyncAt: 1700003000,
			Routines: map[kernel.Slug]coreroutines.RoutineSyncEntry{
				slugA: {Slug: slugA, LastSyncedAt: 1700003000},
			},
		}); err != nil {
			t.Fatalf("save t3-alpha-box: %v", err)
		}
		if err := env.state.RoutineStates.Save(coreroutines.SyncState{
			SourceKey:  "t3-beta-box",
			Source:     coreroutines.SourceT3,
			Machine:    "beta-box",
			LastSyncAt: 1700003000,
			Routines: map[kernel.Slug]coreroutines.RoutineSyncEntry{
				slugB: {Slug: slugB, LastSyncedAt: 1700003000},
			},
		}); err != nil {
			t.Fatalf("save t3-beta-box: %v", err)
		}

		start := make(chan struct{})
		done := make(chan struct{})
		var wg sync.WaitGroup
		for _, slug := range []kernel.Slug{slugA, slugB} {
			wg.Add(1)
			go func(target kernel.Slug) {
				defer wg.Done()
				<-start
				resp, body := env.postForm("/routines/"+string(target)+"/remove", url.Values{})
				if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusSeeOther {
					t.Errorf("round %d POST remove %s: status=%d body=%s", round, target, resp.StatusCode, body)
				}
			}(slug)
		}
		go func() {
			wg.Wait()
			close(done)
		}()
		close(start)

		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatalf("round %d deadlocked during concurrent cross-referenced handleRoutineRemove", round)
		}

		for _, key := range []kernel.Slug{"t3-alpha-box", "t3-beta-box"} {
			st, ok, err := env.state.RoutineStates.Load(key)
			if err != nil || !ok {
				t.Fatalf("round %d load %s: ok=%v err=%v", round, key, ok, err)
			}
			for _, slug := range []kernel.Slug{slugA, slugB} {
				if _, exists := st.Routines[slug]; exists {
					t.Fatalf("round %d slug %s still tracked in %s", round, slug, key)
				}
			}
		}
	}
}

func TestHubRoutinesCSRFHeaderFallback(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:   coreroutines.SchemaVersion,
		Slug:     "header-csrf-task-111111",
		Source:   coreroutines.SourceManual,
		Title:    "Header CSRF Task",
		Enabled:  true,
		Schedule: coreroutines.ScheduleSpec{Type: coreroutines.ScheduleInterval, EveryMS: 60000},
	}, "Check header CSRF.\n", "")

	// POST /routines/settings with CSRF in X-Mixtape-CSRF header only (omitting form "csrf").
	setResp, setBody := env.do(http.MethodPost, "/routines/settings", strings.NewReader(url.Values{
		"t3_backup": {"true"},
	}.Encode()), map[string]string{
		"Content-Type":   "application/x-www-form-urlencoded",
		"Origin":         env.origin,
		"Accept":         "application/json",
		"X-Mixtape-CSRF": env.csrf,
	})
	if setResp.StatusCode != http.StatusOK && setResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /routines/settings with X-Mixtape-CSRF: status=%d body=%s", setResp.StatusCode, setBody)
	}
	if !hubapi.ReadRoutineSettings(env.state.Sources.Knowledge).T3Backup {
		t.Fatalf("expected t3_backup=true after X-Mixtape-CSRF POST")
	}

	// POST /routines/{slug}/remove with CSRF in X-Mixtape-CSRF header only (omitting form "csrf").
	rmResp, rmBody := env.do(http.MethodPost, "/routines/header-csrf-task-111111/remove", strings.NewReader(""), map[string]string{
		"Content-Type":   "application/x-www-form-urlencoded",
		"Origin":         env.origin,
		"Accept":         "application/json",
		"X-Mixtape-CSRF": env.csrf,
	})
	if rmResp.StatusCode != http.StatusOK && rmResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /routines/{slug}/remove with X-Mixtape-CSRF: status=%d body=%s", rmResp.StatusCode, rmBody)
	}
	if _, statErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "routines", "header-csrf-task-111111")); !os.IsNotExist(statErr) {
		t.Fatalf("expected routine folder removed via X-Mixtape-CSRF, stat err=%v", statErr)
	}
}
