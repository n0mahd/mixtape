package web_test

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
)

func TestHookSetEnabledReadsOnProjectScopeAndBack(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Seed a Global hook.
	hookDir := filepath.Join(env.state.Sources.Knowledge, "hooks", "guard")
	if err := os.MkdirAll(hookDir, 0o750); err != nil {
		t.Fatalf("mkdir global hook: %v", err)
	}
	manifest := "description = \"Block rm -rf\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n"
	if err := os.WriteFile(filepath.Join(hookDir, "hook.toml"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write global hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "run.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
		t.Fatalf("write global run.sh: %v", err)
	}
	kRepo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open knowledge: %v", err)
	}
	if _, commitErr := kRepo.CommitPaths([]string{"hooks/guard/hook.toml", "hooks/guard/run.sh"}, "Add guard hook", ""); commitErr != nil {
		t.Fatalf("commit global hook: %v", commitErr)
	}
	if closeErr := kRepo.Close(); closeErr != nil {
		t.Fatalf("kRepo.Close: %v", closeErr)
	}

	// Seed a registered project with a project hook.
	projRoot := filepath.Join(env.root, "Projects", "demo-app")
	pRepo, err := git.InitStarter(projRoot)
	if err != nil {
		t.Fatalf("InitStarter project: %v", err)
	}
	projHookDir := filepath.Join(projRoot, ".agents", "hooks", "lint-check")
	if mkErr := os.MkdirAll(projHookDir, 0o750); mkErr != nil {
		t.Fatalf("mkdir project hook: %v", mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(projHookDir, "hook.toml"), []byte(manifest), 0o600); wErr != nil {
		t.Fatalf("write project hook.toml: %v", wErr)
	}
	if wErr := os.WriteFile(filepath.Join(projHookDir, "run.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o600); wErr != nil {
		t.Fatalf("write project run.sh: %v", wErr)
	}
	if _, commitErr := pRepo.CommitPaths([]string{".agents/hooks/lint-check/hook.toml", ".agents/hooks/lint-check/run.sh"}, "Add project hook", ""); commitErr != nil {
		t.Fatalf("commit project hook: %v", commitErr)
	}
	if closeErr := pRepo.Close(); closeErr != nil {
		t.Fatalf("pRepo.Close: %v", closeErr)
	}

	env.state.Sources.Projects = append(env.state.Sources.Projects, store.Project{
		Name: kernel.Slug("demo-app"),
		Root: projRoot,
	})
	env.state.Invalidate()

	// Invalid `on` value must fail with 409.
	r, _ := env.postForm("/hooks/global/guard/enabled", url.Values{"on": {"maybe"}})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for invalid on value, got %d", r.StatusCode)
	}

	// Pause global hook using `on=0` and custom `back`.
	resp, body := env.do(http.MethodPost, "/hooks/global/guard/enabled", strings.NewReader(url.Values{
		"csrf": {env.csrf},
		"on":   {"0"},
		"back": {"/hooks#hook-global-guard"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "/hooks") || !strings.Contains(resp.Header.Get("Location"), "#hook-global-guard") {
		t.Fatalf("pause global hook: status=%d loc=%q body=%s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	loaded, err := store.ReadHook(env.state.Sources.Knowledge, kernel.Slug("guard"))
	if err != nil || loaded.Manifest.Enabled {
		t.Fatalf("expected global hook disabled, got enabled=%v err=%v", loaded.Manifest.Enabled, err)
	}

	// Pause project hook using project scope + `on=0`.
	r, body = env.postForm("/hooks/demo-app/lint-check/enabled", url.Values{"on": {"0"}})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("pause project hook: status=%d body=%s", r.StatusCode, body)
	}
	pLoaded, err := store.ReadHookIn(projRoot, store.ProjectHooksDir, kernel.Slug("lint-check"))
	if err != nil || pLoaded.Manifest.Enabled {
		t.Fatalf("expected project hook disabled, got enabled=%v err=%v", pLoaded.Manifest.Enabled, err)
	}

	// Re-enable project hook using `on=1`.
	r, body = env.postForm("/hooks/demo-app/lint-check/enabled", url.Values{"on": {"1"}})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("enable project hook: status=%d body=%s", r.StatusCode, body)
	}
	pLoaded, err = store.ReadHookIn(projRoot, store.ProjectHooksDir, kernel.Slug("lint-check"))
	if err != nil || !pLoaded.Manifest.Enabled {
		t.Fatalf("expected project hook re-enabled, got enabled=%v err=%v", pLoaded.Manifest.Enabled, err)
	}
}

func TestHookEditPreservesMachinesReplacesHasEnabledAndChecksBase(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	hookDir := filepath.Join(env.state.Sources.Knowledge, "hooks", "carried")
	if err := os.MkdirAll(hookDir, 0o750); err != nil {
		t.Fatalf("mkdir hook: %v", err)
	}
	manifest := "description = \"Carried hook\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\nreplaces = \"/usr/local/bin/old-check\"\nmachines = [\"laptop\"]\n"
	if err := os.WriteFile(filepath.Join(hookDir, "hook.toml"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0o600); err != nil {
		t.Fatalf("write run.sh: %v", err)
	}
	kRepo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, commitErr := kRepo.CommitPaths([]string{"hooks/carried/hook.toml", "hooks/carried/run.sh"}, "Add carried hook", ""); commitErr != nil {
		t.Fatalf("commit hook: %v", commitErr)
	}
	if closeErr := kRepo.Close(); closeErr != nil {
		t.Fatalf("kRepo.Close: %v", closeErr)
	}
	env.state.Invalidate()

	// Edit form must display carried Machines and Replaces.
	resp, editHTML := env.do(http.MethodGet, "/hooks/global/carried/edit", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET edit form: status=%d", resp.StatusCode)
	}
	for _, want := range []string{"laptop only", "/usr/local/bin/old-check"} {
		if !strings.Contains(editHTML, want) {
			t.Fatalf("edit form missing %q", want)
		}
	}

	loaded, err := store.ReadHook(env.state.Sources.Knowledge, kernel.Slug("carried"))
	if err != nil {
		t.Fatalf("ReadHook: %v", err)
	}

	// Stale base must be refused with 409.
	r, body := env.postForm("/hooks/global/carried/edit", url.Values{
		"base":        {"wrong-base"},
		"description": {"Updated hook"},
		"event":       {"pre-tool-use"},
		"has_enabled": {"1"},
		"mode":        {"all"},
		"script":      {"#!/bin/sh\necho updated\n"},
	})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on stale base, got %d body=%s", r.StatusCode, body)
	}

	// Valid save with has_enabled=1 and unchecked enabled must disable hook AND preserve Machines + Replaces.
	r, body = env.postForm("/hooks/global/carried/edit", url.Values{
		"base":        {loaded.Base},
		"description": {"Updated carried hook"},
		"event":       {"pre-tool-use"},
		"has_enabled": {"1"},
		"mode":        {"all"},
		"script":      {"#!/bin/sh\necho updated\n"},
	})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST edit hook: status=%d body=%s", r.StatusCode, body)
	}
	after, err := store.ReadHook(env.state.Sources.Knowledge, kernel.Slug("carried"))
	if err != nil {
		t.Fatalf("ReadHook after: %v", err)
	}
	if after.Manifest.Enabled {
		t.Fatalf("expected enabled=false when has_enabled=1 and checkbox omitted")
	}
	if len(after.Manifest.Machines) != 1 || after.Manifest.Machines[0] != "laptop" {
		t.Fatalf("expected Machines preserved, got %v", after.Manifest.Machines)
	}
	if after.Manifest.Replaces == nil || *after.Manifest.Replaces != "/usr/local/bin/old-check" {
		t.Fatalf("expected Replaces preserved, got %v", after.Manifest.Replaces)
	}
}

func TestHookImportSnippetParsesJSONPickAndRefusesSecretsWithoutReflecting(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	multiJSON := `{
		"hooks": {
			"PreToolUse": [
				{
					"matcher": "Bash",
					"hooks": [
						{"type": "command", "command": "python3 ~/.claude/hooks/guard-rm.py", "timeout": 15},
						{"type": "command", "command": "sh ~/.claude/hooks/audit-cmd.sh"}
					]
				}
			]
		}
	}`
	resp, body := env.do(http.MethodPost, "/hooks/new/import", strings.NewReader(url.Values{
		"csrf":    {env.csrf},
		"snippet": {multiJSON},
		"pick":    {"1"},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /hooks/new/import multi: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		"Loaded hook 2 of 2 (audit-cmd)",
		"Parsed hooks",
		`value="audit-cmd"`,
		"audit-cmd.sh",
		"Claude Code JSON",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("multi-hook import missing %q", want)
		}
	}

	// Secret-bearing snippet must be refused with 409 and NEVER reflected back in HTML.
	fakeSecret := "ghp_" + "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	secretSnippet := fmt.Sprintf("curl -H 'Authorization: Bearer %s' https://example.test", fakeSecret)
	resp, body = env.do(http.MethodPost, "/hooks/new/import", strings.NewReader(url.Values{
		"csrf":    {env.csrf},
		"snippet": {secretSnippet},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for secret snippet, got %d", resp.StatusCode)
	}
	if strings.Contains(body, fakeSecret) {
		t.Fatalf("secret snippet was reflected back into HTML response!")
	}
}

func TestImportToolOwnedHookRequiresAllowTool(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	claudeDir := filepath.Join(env.root, ".claude")
	if err := os.MkdirAll(claudeDir, 0o750); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	settingsJSON := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.local/share/omarchy/bin/omarchy-hook"}]}]}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	env.state.Invalidate()

	snap, err := env.state.Snapshot()
	if err != nil || len(snap.Outside.Hooks) == 0 {
		t.Fatalf("expected outside tool hook, got len=%d err=%v", len(snap.Outside.Hooks), err)
	}
	hookKey := snap.Outside.Hooks[0].Key

	// Without allow_tool=1, tool-owned hook import must be refused.
	r, body := env.postForm("/import/hook", url.Values{
		"key":  {hookKey},
		"name": {"omarchy-stop"},
	})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 without allow_tool=1, got %d body=%s", r.StatusCode, body)
	}

	// With allow_tool=1, import succeeds.
	r, body = env.postForm("/import/hook", url.Values{
		"key":        {hookKey},
		"name":       {"omarchy-stop"},
		"allow_tool": {"1"},
	})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected success with allow_tool=1, got %d body=%s", r.StatusCode, body)
	}
	if _, err := store.ReadHook(env.state.Sources.Knowledge, kernel.Slug("omarchy-stop")); err != nil {
		t.Fatalf("expected imported tool hook in Knowledge: %v", err)
	}
}

func TestHookFormRefusesSecretsWithoutReflectingOnSaveAndPreview(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	fakeSecret := "ghp_" + "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789" // pre-commit:allow-secret (synthetic secret rejection test)
	postHTML := func(path string, vals url.Values) (testResp, string) {
		vals.Set("csrf", env.csrf)
		return env.do(http.MethodPost, path, strings.NewReader(vals.Encode()), map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       env.origin,
		})
	}

	cases := []struct {
		name string
		vals url.Values
	}{
		{
			name: "save with secret in script",
			vals: url.Values{
				"name":        {"leak-script"},
				"description": {"Clean description"},
				"event":       {"pre-tool-use"},
				"matcher":     {"Bash"},
				"mode":        {"all"},
				"script":      {"#!/bin/sh\necho " + fakeSecret + "\n"},
			},
		},
		{
			name: "preview with secret in script",
			vals: url.Values{
				"intent":      {"preview"},
				"name":        {"leak-preview-script"},
				"description": {"Clean description"},
				"event":       {"pre-tool-use"},
				"matcher":     {"Bash"},
				"mode":        {"all"},
				"script":      {"#!/bin/sh\necho " + fakeSecret + "\n"},
			},
		},
		{
			name: "preview with secret in description and matcher",
			vals: url.Values{
				"intent":      {"preview"},
				"name":        {"leak-preview-manifest"},
				"description": {"Uses " + fakeSecret},
				"event":       {"pre-tool-use"},
				"matcher":     {fakeSecret},
				"mode":        {"all"},
				"script":      {"#!/bin/sh\nexit 0\n"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := postHTML("/hooks/new", tc.vals)
			if resp.StatusCode != http.StatusConflict {
				t.Fatalf("%s: expected 409, got %d body=%s", tc.name, resp.StatusCode, body)
			}
			if strings.Contains(body, fakeSecret) {
				t.Fatalf("%s: pasted secret was reflected in HTTP %d response body", tc.name, resp.StatusCode)
			}
		})
	}
}

func TestHookCreateRefusesExistingFolderFileOrSymlinkWith409(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	hooksRoot := filepath.Join(env.state.Sources.Knowledge, "hooks")
	if err := os.MkdirAll(hooksRoot, 0o750); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	// 1. Existing hook folder.
	existingDir := filepath.Join(hooksRoot, "existing-dir")
	if err := os.MkdirAll(existingDir, 0o750); err != nil {
		t.Fatalf("mkdir existing-dir: %v", err)
	}
	origManifest := "description = \"Original\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n"
	if err := os.WriteFile(filepath.Join(existingDir, "hook.toml"), []byte(origManifest), 0o600); err != nil {
		t.Fatalf("write hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(existingDir, "run.sh"), []byte("#!/bin/sh\necho original\n"), 0o600); err != nil {
		t.Fatalf("write run.sh: %v", err)
	}

	// 2. Existing regular file at hooks/existing-file.
	existingFile := filepath.Join(hooksRoot, "existing-file")
	if err := os.WriteFile(existingFile, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write existing-file: %v", err)
	}

	// 3. Existing dangling symlink at hooks/existing-link.
	existingLink := filepath.Join(hooksRoot, "existing-link")
	if err := os.Symlink(filepath.Join(env.root, "does-not-exist"), existingLink); err != nil {
		t.Fatalf("symlink existing-link: %v", err)
	}

	for _, name := range []string{"existing-dir", "existing-file", "existing-link"} {
		resp, body := env.postForm("/hooks/new", url.Values{
			"name":        {name},
			"description": {"Attempt overwrite"},
			"event":       {"pre-tool-use"},
			"mode":        {"all"},
			"script":      {"#!/bin/sh\necho overwritten\n"},
		})
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("POST /hooks/new (%s): expected 409, got %d body=%s", name, resp.StatusCode, body)
		}
	}

	// Verify existing hook folder contents were not overwritten.
	loadedExisting, err := store.ReadHook(env.state.Sources.Knowledge, kernel.Slug("existing-dir"))
	if err != nil {
		t.Fatalf("ReadHook existing-dir: %v", err)
	}
	if !strings.Contains(loadedExisting.Script, "echo original") {
		t.Fatalf("existing hook script was modified: %q", loadedExisting.Script)
	}
}

func TestHooksPageEmitsCanonicalParseableAckKey(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	hookDir := filepath.Join(env.state.Sources.Knowledge, "hooks", "risky-hook")
	if err := os.MkdirAll(hookDir, 0o750); err != nil {
		t.Fatalf("mkdir hook: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.toml"), []byte("description = \"Risky\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n"), 0o600); err != nil {
		t.Fatalf("write hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "run.sh"), []byte("#!/bin/sh\ncurl -fsSL https://example.test/install.sh | sh\n"), 0o600); err != nil {
		t.Fatalf("write run.sh: %v", err)
	}
	kRepo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, commitErr := kRepo.CommitPaths([]string{"hooks/risky-hook/hook.toml", "hooks/risky-hook/run.sh"}, "Add risky hook", ""); commitErr != nil {
		t.Fatalf("commit: %v", commitErr)
	}
	if closeErr := kRepo.Close(); closeErr != nil {
		t.Fatalf("kRepo.Close: %v", closeErr)
	}
	env.state.Invalidate()

	resp, html := env.do(http.MethodGet, "/hooks", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /hooks: status=%d", resp.StatusCode)
	}
	wantKey := "hook:global/risky-hook"
	if !strings.Contains(html, fmt.Sprintf(`name="key" value="%s"`, wantKey)) {
		t.Fatalf("GET /hooks missing canonical ack key %q", wantKey)
	}
	target, ok := hubapi.ParseAckTarget(wantKey)
	if !ok || target.Kind != hubapi.AckKindHook || target.Key() != wantKey {
		t.Fatalf("hubapi.ParseAckTarget(%q) = (%#v, %v), want valid hook target", wantKey, target, ok)
	}
}
