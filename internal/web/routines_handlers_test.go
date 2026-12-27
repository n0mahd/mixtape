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

	// 0. /agents must NOT contain any carved-out Routines card/section or top-bar Routines button.
	agResp, agBody := env.do(http.MethodGet, "/agents", nil, nil)
	if agResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents: status=%d", agResp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /agents", agBody)
	for _, forbid := range []string{
		`id="routines"`,
		`id="routines-empty"`,
		`href="#routines"`,
		`href="/routines"`,
		"Automatic T3 Code task backup",
		"agent-routines-section",
	} {
		if strings.Contains(agBody, forbid) {
			t.Fatalf("GET /agents must not contain carved-out routines markup %q", forbid)
		}
	}

	// Verify standalone Routines link is NOT in the left nav rail.
	navStart := strings.Index(agBody, `<nav id="nav-rail"`)
	navEnd := strings.Index(agBody, `</nav>`)
	if navStart < 0 || navEnd <= navStart {
		t.Fatalf("GET /agents missing #nav-rail")
	}
	navHTML := agBody[navStart:navEnd]
	if strings.Contains(navHTML, `href="/routines"`) || strings.Contains(navHTML, `>Routines<`) {
		t.Fatalf("left nav rail must not contain standalone Routines item")
	}
	if !strings.Contains(navHTML, `href="/agents"`) {
		t.Fatalf("left nav rail missing Agents link")
	}

	// 1. /settings renders the quiet T3 Code tasks toggle (Off by default, no Open backed-up tasks link yet).
	setResp, setBody := env.do(http.MethodGet, "/settings", nil, nil)
	if setResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings: status=%d", setResp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /settings", setBody)
	for _, want := range []string{
		`id="t3-routines"`,
		"T3 Code tasks",
		`action="/routines/settings"`,
		`name="t3_backup" value="true"`,
		`name="back" value="/settings#t3-routines"`,
		"Back up T3 tasks",
	} {
		if !strings.Contains(setBody, want) {
			t.Fatalf("GET /settings missing %q", want)
		}
	}
	if strings.Contains(setBody, "Open backed-up tasks") {
		t.Fatalf("GET /settings should hide Open backed-up tasks link when disabled and 0 tasks exist")
	}

	// 1b. GET /routines renders routines.html directly (200, no 303 redirect) under Settings with BackHref to /settings#t3-routines.
	resp, body := env.do(http.MethodGet, "/routines", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines empty: status=%d want 200", resp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /routines empty", body)
	for _, want := range []string{
		`href="/settings#t3-routines"`,
		`href="/settings" title="Settings and passkeys" aria-label="Settings" aria-current="page"`,
		`id="routines-empty"`,
		"No T3 Code tasks backed up yet",
		"Automatic T3 Code task backup",
		`action="/routines/settings"`,
		`name="t3_backup" value="true"`,
		`name="back" value="/routines"`,
		"Advanced / CLI",
		"mxtp routines sync",
		"[routines]",
		string(webviews.IconRoutines),
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /routines empty missing %q", want)
		}
	}
	if strings.Contains(body, `id="agent-routines"`) || strings.Contains(body, "Agent workspace routines") {
		t.Fatalf("GET /routines must not aggregate agent workspace routines")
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

	// 5. Valid owner POST turns t3_backup on from /settings, commits mixtape/routines.toml, and redirects to /settings?t3_backup=true#t3-routines.
	onResp, onBody := env.postForm("/routines/settings", url.Values{
		"t3_backup": {"true"},
		"back":      {"/settings#t3-routines"},
	})
	if onResp.StatusCode != http.StatusOK && onResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /routines/settings true: status=%d body=%s", onResp.StatusCode, onBody)
	}
	if onResp.StatusCode == http.StatusSeeOther {
		if loc := onResp.Header.Get("Location"); loc != "/settings?t3_backup=true#t3-routines" {
			t.Fatalf("POST /routines/settings redirect=%q want /settings?t3_backup=true#t3-routines", loc)
		}
	}
	if !hubapi.ReadRoutineSettings(env.state.Sources.Knowledge).T3Backup {
		t.Fatalf("expected mixtape/routines.toml t3_backup=true after toggle")
	}

	// Re-fetch /settings?t3_backup=true and cached /settings: verify flash, toggle On, and Open backed-up tasks link.
	respOn, bodyOn := env.do(http.MethodGet, "/settings?t3_backup=true", nil, nil)
	if respOn.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings after toggle on: status=%d", respOn.StatusCode)
	}
	for _, want := range []string{
		"Automatic T3 Code task backup turned on.",
		`name="t3_backup" value="false"`,
		`aria-checked="true"`,
		`href="/routines">Open backed-up tasks`,
	} {
		if !strings.Contains(bodyOn, want) {
			t.Fatalf("GET /settings after toggle on missing %q", want)
		}
	}
	cachedOnResp, cachedOnBody := env.do(http.MethodGet, "/settings", nil, nil)
	if cachedOnResp.StatusCode != http.StatusOK || !strings.Contains(cachedOnBody, `name="t3_backup" value="false"`) {
		t.Fatalf("cached GET /settings did not invalidate after toggling t3_backup on")
	}

	// 5b. Toggling from /routines with back=/routines redirects back to /routines?t3_backup=...
	rtResp, _ := env.postForm("/routines/settings", url.Values{
		"t3_backup": {"false"},
		"back":      {"/routines"},
	})
	if rtResp.StatusCode == http.StatusSeeOther {
		if loc := rtResp.Header.Get("Location"); !strings.HasPrefix(loc, "/routines?") || !strings.Contains(loc, "t3_backup=false") {
			t.Fatalf("POST /routines/settings back=/routines redirect=%q", loc)
		}
	}
	if hubapi.ReadRoutineSettings(env.state.Sources.Knowledge).T3Backup {
		t.Fatalf("expected mixtape/routines.toml t3_backup=false after toggle off")
	}

	// 6. Toggle back on with unsafe external back -> falls back to /settings#t3-routines.
	unsafeResp, _ := env.postForm("/routines/settings", url.Values{
		"t3_backup": {"true"},
		"back":      {"https://evil.example/steal"},
	})
	if unsafeResp.StatusCode != http.StatusOK && unsafeResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /routines/settings unsafe back: status=%d", unsafeResp.StatusCode)
	}
	if unsafeResp.StatusCode == http.StatusSeeOther {
		if loc := unsafeResp.Header.Get("Location"); loc != "/settings?t3_backup=true#t3-routines" {
			t.Fatalf("unsafe back did not fall back to /settings#t3-routines: got %q", loc)
		}
	}
	// Toggle cleanly back off.
	_, _ = env.postForm("/routines/settings", url.Values{"t3_backup": {"false"}})
	if hubapi.ReadRoutineSettings(env.state.Sources.Knowledge).T3Backup {
		t.Fatalf("expected mixtape/routines.toml t3_backup=false after final toggle off")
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

	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:   coreroutines.SchemaVersion,
		Slug:     "manual-weekly-audit-778899",
		Source:   coreroutines.SourceManual,
		Title:    "Weekly Manual Audit",
		Enabled:  true,
		Schedule: coreroutines.ScheduleSpec{Type: coreroutines.ScheduleCron, Cron: "0 9 * * 1"},
	}, "Run manual weekly audit.", "")

	// Seed an OpenBot agent workspace with a routine (must stay ONLY inside /agents/openbot-ops, NEVER aggregated on /agents or /routines).
	seedAgentWorkspace(t, env, "openbot-ops", "OpenBot · Ops", map[string]string{
		"INSTRUCTIONS.md":            "# Ops Agent\n",
		"routines/nightly-triage.md": "# Nightly Triage\n\nReview alerts.\n",
	})

	// 0. /agents stays clean (no routines card), and /agents/openbot-ops?tab=routines shows nightly-triage inline.
	agResp, agBody := env.do(http.MethodGet, "/agents", nil, nil)
	if agResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents: status=%d", agResp.StatusCode)
	}
	for _, forbid := range []string{`id="routines"`, "Nightly Digest", "nightly-triage", `href="#routines"`} {
		if strings.Contains(agBody, forbid) {
			t.Fatalf("GET /agents must not render routines aggregate %q", forbid)
		}
	}
	agTabResp, agTabBody := env.do(http.MethodGet, "/agents/openbot-ops?tab=routines", nil, nil)
	if agTabResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-ops?tab=routines: status=%d", agTabResp.StatusCode)
	}
	if !strings.Contains(agTabBody, "nightly-triage") || !strings.Contains(agTabBody, `/agents/openbot-ops?file=routines%2Fnightly-triage.md`) {
		t.Fatalf("GET /agents/openbot-ops?tab=routines missing agent routine entry")
	}
	if strings.Contains(agTabBody, "View unified Routines") || strings.Contains(agTabBody, `href="/routines"`) || strings.Contains(agTabBody, `#routines`) {
		t.Fatalf("agent detail must not link out to an aggregate routines page")
	}

	// 0b. /settings shows Open backed-up tasks link because backed-up tasks exist even with toggle off.
	setResp, setBody := env.do(http.MethodGet, "/settings", nil, nil)
	if setResp.StatusCode != http.StatusOK || !strings.Contains(setBody, `href="/routines">Open backed-up tasks`) {
		t.Fatalf("GET /settings missing Open backed-up tasks link when routines exist")
	}

	// 1. GET /routines renders strictly T3 Code / machine scheduled tasks (routines/<slug>/ only — ZERO agent workspace aggregation).
	resp, body := env.do(http.MethodGet, "/routines", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines: status=%d", resp.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /routines", body)
	for _, want := range []string{
		`href="/settings#t3-routines"`,
		"Nightly Digest",
		"Mon/Wed/Fri at 09:00",
		"Deploy Webhook",
		"Webhook trigger",
		webviews.WebhookBackupNotice,
		"Health Ping",
		"Every 30m",
		"One-off Migration",
		"One-time · 2026-12-25T09:00:00Z",
		"Weekly Manual Audit",
		"Enabled",
		"Paused",
		"Drift",
		"Conflict",
		"Removed",
		"Synced",
		"T3 Code",
		"Manual",
		`href="/routines?source=t3"`,
		`href="/routines?source=manual"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /routines missing %q", want)
		}
	}
	for _, forbid := range []string{
		"nightly-triage",
		"Agent workspace routines",
		"agent:openbot-ops",
		`id="agent-routines"`,
		"OpenBot",
	} {
		if strings.Contains(body, forbid) {
			t.Fatalf("GET /routines must not aggregate agent workspace routine content %q", forbid)
		}
	}

	// 2. Filter by source=t3 and source=manual isolate T3 vs Manual tasks.
	respT3, bodyT3 := env.do(http.MethodGet, "/routines?source=t3", nil, nil)
	if respT3.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines?source=t3: status=%d", respT3.StatusCode)
	}
	if !strings.Contains(bodyT3, "Nightly Digest") || strings.Contains(bodyT3, "Weekly Manual Audit") {
		t.Fatalf("source=t3 filter failed to isolate T3 tasks")
	}
	respMan, bodyMan := env.do(http.MethodGet, "/routines?source=manual", nil, nil)
	if respMan.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines?source=manual: status=%d", respMan.StatusCode)
	}
	if !strings.Contains(bodyMan, "Weekly Manual Audit") || strings.Contains(bodyMan, "Nightly Digest") {
		t.Fatalf("source=manual filter failed to isolate Manual tasks")
	}

	// 4. Detail page GET /routines/{slug} renders metadata grid, sanitized markdown, gate.sh (0644) + scanner flags, Drift notice, Settings active in rail foot, and BackHref to /routines.
	respDet, bodyDet := env.do(http.MethodGet, "/routines/devbox-nightly-digest-a1b2c3", nil, nil)
	if respDet.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines/devbox-nightly-digest-a1b2c3: status=%d", respDet.StatusCode)
	}
	assertStrictCSPHygiene(t, "GET /routines/{slug}", bodyDet)
	for _, want := range []string{
		`href="/routines"`,
		`href="/settings" title="Settings and passkeys" aria-label="Settings" aria-current="page"`,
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

	// 5. Remove backup via POST /routines/{slug}/remove preserves git history, prunes RoutineStates, and redirects to /routines?routine_removed=...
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
		if loc := rmResp.Header.Get("Location"); !strings.HasPrefix(loc, "/routines?") || !strings.Contains(loc, "routine_removed=devbox-nightly-digest-a1b2c3") {
			t.Fatalf("POST remove redirect=%q want /routines?...routine_removed=devbox-nightly-digest-a1b2c3", loc)
		}
	}
	rmFlashResp, rmFlashBody := env.do(http.MethodGet, "/routines?routine_removed=devbox-nightly-digest-a1b2c3", nil, nil)
	if rmFlashResp.StatusCode != http.StatusOK || !strings.Contains(rmFlashBody, "Removed devbox-nightly-digest-a1b2c3 backup from Mixtape. Git history is preserved.") {
		t.Fatalf("GET /routines?routine_removed flash missing")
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

func TestHubRoutineRemoveParityPrunesStateAndRefusesSymlink(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()
	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok {
		t.Fatalf("expected live session key")
	}
	env.state.Writer.Auth.MarkVerified(sessKey)

	slug := kernel.Slug("ui-parity-task-222222")
	seedGlobalRoutine(t, env, coreroutines.RoutineConfig{
		Schema:     coreroutines.SchemaVersion,
		Slug:       slug,
		Source:     coreroutines.SourceT3,
		Machine:    "box-ui",
		ExternalID: "ext-222",
		Title:      "UI Parity Task",
		Enabled:    true,
		Schedule:   coreroutines.ScheduleSpec{Type: coreroutines.ScheduleInterval, EveryMS: 60000},
	}, "Check UI remove parity.\n", "")
	srcKey := hubapi.RoutineSourceKey(coreroutines.SourceT3, "box-ui")
	if err := env.state.RoutineStates.Save(coreroutines.SyncState{
		SourceKey: srcKey,
		Source:    coreroutines.SourceT3,
		Machine:   "box-ui",
		Routines: map[kernel.Slug]coreroutines.RoutineSyncEntry{
			slug: {Slug: slug, ExternalID: "ext-222"},
		},
	}); err != nil {
		t.Fatalf("RoutineStates.Save: %v", err)
	}

	// Remove via /api/ui/action routine_remove -> removes dir and prunes RoutineStates.
	code, _, raw := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"routine_remove","target":"ui-parity-task-222222"}`, true, true)
	if code != http.StatusOK {
		t.Fatalf("UI routine_remove failed: %d %s", code, raw)
	}
	if _, stErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "routines", string(slug))); !os.IsNotExist(stErr) {
		t.Fatalf("expected routine dir removed, err=%v", stErr)
	}
	if st, found, lErr := env.state.RoutineStates.Load(srcKey); lErr == nil && found {
		if _, exists := st.Routines[slug]; exists {
			t.Fatalf("expected routine slug pruned from RoutineStates after UI routine_remove")
		}
	}

	// Symlinked routine dir refused with 400 on both Web and UI.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(env.state.Sources.Knowledge, "routines", "sym-task-333333")); err != nil {
		t.Fatalf("symlink sym-task: %v", err)
	}
	if symCode, _, symRaw := env.doUIRequest(http.MethodPost, "/api/ui/action",
		`{"action":"routine_remove","target":"sym-task-333333"}`, true, true); symCode != http.StatusBadRequest {
		t.Fatalf("expected 400 refusing symlink in UI routine_remove, got %d %s", symCode, symRaw)
	}
	if webResp, webBody := env.postForm("/routines/sym-task-333333/remove", url.Values{}); webResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 refusing symlink in Web routine remove, got %d %s", webResp.StatusCode, webBody)
	}
}
