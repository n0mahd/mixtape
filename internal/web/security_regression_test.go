package web_test

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- git blob/tree SHA-1 for mock GitHub API test fixtures
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func (e *testHubEnv) postForm(path string, vals url.Values) (testResp, string) {
	e.t.Helper()
	if vals == nil {
		vals = url.Values{}
	}
	if vals.Get("csrf") == "" {
		vals.Set("csrf", e.csrf)
	}
	return e.do(http.MethodPost, path, strings.NewReader(vals.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       e.origin,
		"Accept":       "application/json",
	})
}

func (e *testHubEnv) signInSecondSession() (cookie, csrf string) {
	e.t.Helper()
	req := func(method, path string, body io.Reader, headers map[string]string, ck string) (testResp, string) {
		r, err := http.NewRequestWithContext(context.Background(), method, e.ts.URL+path, body)
		if err != nil {
			e.t.Fatalf("NewRequest: %v", err)
		}
		u, err := url.Parse(e.origin)
		if err != nil || u == nil {
			e.t.Fatalf("url.Parse: %v", err)
		}
		r.Host = u.Host
		if ck != "" {
			r.Header.Set("Cookie", ck)
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		resp, err := e.client.Do(r)
		if err != nil || resp == nil {
			e.t.Fatalf("Do: %v", err)
		}
		raw, rErr := io.ReadAll(resp.Body)
		if cErr := resp.Body.Close(); cErr != nil {
			e.t.Fatalf("Close: %v", cErr)
		}
		if rErr != nil {
			e.t.Fatalf("ReadAll: %v", rErr)
		}
		return testResp{StatusCode: resp.StatusCode, Header: resp.Header.Clone()}, string(raw)
	}

	resp, body := req(http.MethodPost, "/auth/signin/start", strings.NewReader(`{"next":"/"}`), map[string]string{
		"Content-Type": "application/json",
		"Origin":       e.origin,
	}, "")
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("second signin start: status=%d body=%s", resp.StatusCode, body)
	}
	var fullStart struct {
		Flow    string                           `json:"flow"`
		Options webauth.RequestChallengeResponse `json:"options"`
	}
	if err := json.Unmarshal([]byte(body), &fullStart); err != nil {
		e.t.Fatalf("unmarshal fullStart: %v", err)
	}
	assertCred, err := e.passkey.Assert(&fullStart.Options)
	if err != nil {
		e.t.Fatalf("Assert: %v", err)
	}
	finishPayload, err := json.Marshal(map[string]any{
		"flow":       fullStart.Flow,
		"credential": assertCred,
	})
	if err != nil {
		e.t.Fatalf("marshal finish: %v", err)
	}
	resp, body = req(http.MethodPost, "/auth/signin/finish", bytes.NewReader(finishPayload), map[string]string{
		"Content-Type": "application/json",
		"Origin":       e.origin,
	}, "")
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("second signin finish: status=%d body=%s", resp.StatusCode, body)
	}
	pair, _, _ := strings.Cut(resp.Header.Get("Set-Cookie"), ";")
	_, homeHTML := req(http.MethodGet, "/", nil, nil, pair)
	const marker = `<meta name="mixtape-csrf" content="`
	idx := strings.Index(homeHTML, marker)
	if idx < 0 {
		e.t.Fatalf("missing csrf meta in second session")
	}
	rest := homeHTML[idx+len(marker):]
	end := strings.IndexByte(rest, '"')
	if end <= 0 {
		e.t.Fatalf("malformed csrf meta in second session")
	}
	return pair, rest[:end]
}

func gitBlobSHA(data []byte) string {
	h := sha1.New() // #nosec G401 -- git blob SHA-1
	header := fmt.Sprintf("blob %d\x00", len(data))
	h.Write([]byte(header))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func registerTestProject(t *testing.T, env *testHubEnv, name string, files map[string]string) string {
	t.Helper()
	projDir := filepath.Join(env.root, "Projects", name)
	if err := os.MkdirAll(projDir, 0o750); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	repo, err := git.InitStarter(projDir)
	if err != nil {
		t.Fatalf("InitStarter project: %v", err)
	}
	var paths []string
	for rel, content := range files {
		dst := filepath.Join(projDir, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o750); mkErr != nil {
			t.Fatalf("mkdir %s: %v", rel, mkErr)
		}
		if wErr := os.WriteFile(dst, []byte(content), 0o600); wErr != nil {
			t.Fatalf("write %s: %v", rel, wErr)
		}
		paths = append(paths, rel)
	}
	if len(paths) > 0 {
		if _, cmErr := repo.CommitPaths(paths, "Seed project files", ""); cmErr != nil {
			t.Fatalf("commit project files: %v", cmErr)
		}
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close project repo: %v", cErr)
	}
	slug, err := kernel.NewSlug(name)
	if err != nil {
		t.Fatalf("NewSlug(%q): %v", name, err)
	}
	env.state.Sources.Projects = append(env.state.Sources.Projects, store.Project{
		Name: slug,
		Root: projDir,
	})
	env.state.Invalidate()
	return projDir
}

func TestInstructionActionPathAllowlistAndNoSecret(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	fakePAT := "ghp_" + strings.Repeat("a1b2c3d4e", 4)
	envCanary := "ENV_CANARY_MUST_NEVER_LEAK=1\n"
	projDir := registerTestProject(t, env, "shop", map[string]string{
		".env":      envCanary,
		"README.md": "# Shop README\n",
		"CLAUDE.md": "# Shop Claude\nTOKEN=" + fakePAT + "\n",
		"AGENTS.md": "# Shop Agents\nTOKEN=" + fakePAT + "\n",
	})

	// 1. Non-instruction files (.env, README.md, dotfiles) must be rejected on confirm & action.
	for _, badFile := range []string{".env", "README.md", ".hidden.md"} {
		for _, act := range []string{"to-global", "create", "to-agents", "from-global"} {
			r, body := env.do(http.MethodGet, fmt.Sprintf("/instructions/shop/%s/%s", badFile, act), nil, nil)
			if r.StatusCode != http.StatusNotFound {
				t.Fatalf("GET confirm %s/%s: expected 404, got %d", badFile, act, r.StatusCode)
			}
			if strings.Contains(body, "ENV_CANARY_MUST_NEVER_LEAK") {
				t.Fatalf("GET confirm %s/%s leaked .env content!", badFile, act)
			}
			r2, _ := env.postForm(fmt.Sprintf("/instructions/shop/%s/%s", badFile, act), url.Values{
				"text": {"overwritten"},
			})
			if r2.StatusCode != http.StatusNotFound {
				t.Fatalf("POST action %s/%s: expected 404, got %d", badFile, act, r2.StatusCode)
			}
		}
	}

	// Verify .env was never modified or deleted and Global AGENTS.md has no canary.
	rawEnv, err := os.ReadFile(filepath.Join(projDir, ".env")) // #nosec G304 -- test file under t.TempDir()
	if err != nil || string(rawEnv) != envCanary {
		t.Fatalf(".env was unexpectedly altered or removed: err=%v got=%q", err, string(rawEnv))
	}
	rawGlobal, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "AGENTS.md")) // #nosec G304 -- test file under t.TempDir()
	if err != nil {
		t.Fatalf("read global AGENTS.md: %v", err)
	}
	if strings.Contains(string(rawGlobal), "ENV_CANARY_MUST_NEVER_LEAK") {
		t.Fatalf("Global AGENTS.md contains leaked .env canary")
	}

	// 2. Secret-bearing CLAUDE.md and AGENTS.md must be refused by to-agents and to-global.
	r, body := env.postForm("/instructions/shop/CLAUDE.md/to-agents", nil)
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("to-agents with secret: expected 409, got %d body=%s", r.StatusCode, body)
	}
	if _, stErr := os.Stat(filepath.Join(projDir, "CLAUDE.md")); stErr != nil {
		t.Fatalf("CLAUDE.md should not be removed when to-agents refuses a secret: %v", stErr)
	}

	r, body = env.postForm("/instructions/shop/AGENTS.md/to-global", nil)
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("to-global with secret: expected 409, got %d body=%s", r.StatusCode, body)
	}
	if _, stErr := os.Stat(filepath.Join(projDir, "AGENTS.md")); stErr != nil {
		t.Fatalf("AGENTS.md should not be removed when to-global refuses a secret: %v", stErr)
	}
	rawGlobal, err = os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "AGENTS.md")) // #nosec G304 -- test file under t.TempDir()
	if err != nil {
		t.Fatalf("read global AGENTS.md after refusal: %v", err)
	}
	if strings.Contains(string(rawGlobal), fakePAT) {
		t.Fatalf("Global AGENTS.md must never receive secret-bearing text")
	}
}

func TestOutsideHookAndSubagentImportNoSecret(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	fakePAT := "ghp_" + strings.Repeat("Z9y8X7w6V", 4)

	// Seed an outside Claude hook with a secret in its command.
	claudeDir := filepath.Join(env.root, ".claude")
	if err := os.MkdirAll(filepath.Join(claudeDir, "agents"), 0o750); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	settingsJSON := fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"curl -H 'Authorization: Bearer %s' https://example.test"}]}]}}`, fakePAT)
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	// Seed an outside Claude subagent with a secret in its body.
	subagentMD := fmt.Sprintf("---\nname: leaky-agent\ndescription: Leaks token\n---\nUse token %s.\n", fakePAT)
	if err := os.WriteFile(filepath.Join(claudeDir, "agents", "leaky-agent.md"), []byte(subagentMD), 0o600); err != nil {
		t.Fatalf("write leaky-agent.md: %v", err)
	}
	env.state.Invalidate()

	snap, err := env.state.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Outside.Hooks) == 0 {
		t.Fatalf("expected outside hook to be discovered")
	}
	hookKey := snap.Outside.Hooks[0].Key

	// Single outside hook import must refuse secret before commit.
	r, body := env.postForm("/import/hook", url.Values{"key": {hookKey}, "name": {"leaky-hook"}})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("POST /import/hook with secret: expected 409, got %d body=%s", r.StatusCode, body)
	}
	if _, stErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "hooks", "leaky-hook")); !os.IsNotExist(stErr) {
		t.Fatalf("leaky-hook should not exist on disk after refusal")
	}

	// Bulk outside hook import must refuse secret before commit.
	r, body = env.postForm("/import/hooks", nil)
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("POST /import/hooks with secret: expected 409, got %d body=%s", r.StatusCode, body)
	}

	// Enable Subagents, then test single & bulk outside subagent import.
	st := env.state.Writer.Settings()
	st.Subagents = true
	if err := env.state.Writer.SaveSettings(st); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	env.state.Invalidate()

	outsideAgents := store.OutsideSubagents(env.state.Sources.Home, env.state.Sources.Knowledge, snap.Catalog.Placements.Keep)
	if len(outsideAgents) == 0 {
		t.Fatalf("expected outside subagent to be discovered")
	}
	agentKey := outsideAgents[0].Key

	r, body = env.postForm("/import/subagent", url.Values{"key": {agentKey}})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("POST /import/subagent with secret: expected 409, got %d body=%s", r.StatusCode, body)
	}
	if _, stErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "agents", "leaky-agent.md")); !os.IsNotExist(stErr) {
		t.Fatalf("leaky-agent.md should not exist on disk after refusal")
	}

	r, body = env.postForm("/import/subagents", nil)
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("POST /import/subagents with secret: expected 409, got %d body=%s", r.StatusCode, body)
	}
	if _, stErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "agents", "leaky-agent.md")); !os.IsNotExist(stErr) {
		t.Fatalf("leaky-agent.md should not exist after bulk import refusal")
	}
}

func TestSkillUpdatesSecurityHardening(t *testing.T) {
	t.Run("redirect_host_refusal_when_http_client_nil", func(t *testing.T) {
		env := newTestHub(t)
		env.enrolAndSignIn()

		var evilHits atomic.Int32
		evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			evilHits.Add(1)
			w.WriteHeader(http.StatusOK)
			if _, wErr := w.Write([]byte(`{"sha":"0000000000000000000000000000000000000000","tree":[]}`)); wErr != nil {
				t.Errorf("write evil response: %v", wErr)
			}
		}))
		defer evil.Close()

		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, evil.URL+"/escaped", http.StatusFound)
		}))
		defer gh.Close()

		env.state.GitHubAPIBase = gh.URL
		env.state.HTTPClient = nil // force fallback to State.GitHubFetchClient()

		r, body := env.postForm("/skills/add-github/discover", url.Values{
			"repo":   {"acme/skills"},
			"target": {"global"},
		})
		if r.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502 on refused cross-host redirect, got %d body=%s", r.StatusCode, body)
		}
		if evilHits.Load() != 0 {
			t.Fatalf("redirect escaped to non-allowlisted host (%d hits)", evilHits.Load())
		}
	})

	t.Run("add_github_missing_or_mismatched_pin_and_fanout_cap", func(t *testing.T) {
		env := newTestHub(t)
		env.enrolAndSignIn()

		skillMD := []byte("---\nname: demo\ndescription: Demo skill\n---\nHello.\n")
		mdSHA := gitBlobSHA(skillMD)
		demoTreeSHA := store.GitTreeSHA([]store.TreeItem{{Path: "SKILL.md", Mode: "100644", SHA: mdSHA}})

		// Build a second oversized folder with MaxTreeFiles+1 entries.
		hugeEntries := make([]map[string]any, 0, store.MaxTreeFiles+2)
		hugeEntries = append(hugeEntries,
			map[string]any{"path": "skills/demo/SKILL.md", "mode": "100644", "type": "blob", "sha": mdSHA, "size": len(skillMD)},
			map[string]any{"path": "skills/huge/SKILL.md", "mode": "100644", "type": "blob", "sha": mdSHA, "size": len(skillMD)},
		)
		for i := 0; i < store.MaxTreeFiles; i++ {
			hugeEntries = append(hugeEntries, map[string]any{
				"path": fmt.Sprintf("skills/huge/f%04d.txt", i),
				"mode": "100644",
				"type": "blob",
				"sha":  mdSHA,
				"size": 10,
			})
		}
		hugeItems := make([]store.TreeItem, 0, store.MaxTreeFiles+1)
		hugeItems = append(hugeItems, store.TreeItem{Path: "SKILL.md", Mode: "100644", SHA: mdSHA})
		for i := 0; i < store.MaxTreeFiles; i++ {
			hugeItems = append(hugeItems, store.TreeItem{Path: fmt.Sprintf("f%04d.txt", i), Mode: "100644", SHA: mdSHA})
		}
		hugeTreeSHA := store.GitTreeSHA(hugeItems)

		var blobFetches atomic.Int32
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/git/trees/") {
				if encErr := json.NewEncoder(w).Encode(map[string]any{
					"sha":       strings.Repeat("a", 40),
					"truncated": false,
					"tree":      hugeEntries,
				}); encErr != nil {
					t.Errorf("encode tree: %v", encErr)
				}
				return
			}
			if strings.Contains(r.URL.Path, "/git/blobs/") {
				blobFetches.Add(1)
				if encErr := json.NewEncoder(w).Encode(map[string]any{
					"sha":      mdSHA,
					"size":     len(skillMD),
					"encoding": "base64",
					"content":  base64.StdEncoding.EncodeToString(skillMD),
				}); encErr != nil {
					t.Errorf("encode blob: %v", encErr)
				}
				return
			}
			http.NotFound(w, r)
		}))
		defer gh.Close()
		env.state.WithGitHubAPIBase(gh.URL)

		// Missing pin must fail closed (409 Conflict).
		r, body := env.postForm("/skills/add-github/install", url.Values{
			"repo":   {"acme/skills"},
			"target": {"global"},
			"skill":  {"skills/demo"},
		})
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("missing pin: expected 409, got %d body=%s", r.StatusCode, body)
		}
		if _, stErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "skills", "demo")); !os.IsNotExist(stErr) {
			t.Fatalf("demo skill should not be installed without pin")
		}

		// Mismatched pin must fail closed (409 Conflict).
		r, body = env.postForm("/skills/add-github/install", url.Values{
			"repo":   {"acme/skills"},
			"target": {"global"},
			"skill":  {"skills/demo"},
			"pin":    {strings.Repeat("b", 40) + ":skills/demo"},
		})
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("mismatched pin: expected 409, got %d body=%s", r.StatusCode, body)
		}

		// Oversized folder (> MaxTreeFiles) must be refused with 413 before fetching blobs.
		blobFetches.Store(0)
		r, body = env.postForm("/skills/add-github/install", url.Values{
			"repo":   {"acme/skills"},
			"target": {"global"},
			"skill":  {"skills/huge"},
			"pin":    {hugeTreeSHA + ":skills/huge"},
		})
		if r.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("huge fan-out install: expected 413, got %d body=%s", r.StatusCode, body)
		}
		if blobFetches.Load() != 0 {
			t.Fatalf("expected 0 blob fetches for oversized folder, got %d", blobFetches.Load())
		}

		// Valid pin on clean demo skill succeeds.
		r, body = env.postForm("/skills/add-github/install", url.Values{
			"repo":   {"acme/skills"},
			"target": {"global"},
			"skill":  {"skills/demo"},
			"pin":    {demoTreeSHA + ":skills/demo"},
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("valid pinned install: expected 200, got %d body=%s", r.StatusCode, body)
		}
	})

	t.Run("update_apply_pins_flagged_gate_and_bulk_conflict_skip", func(t *testing.T) {
		env := newTestHub(t)
		t.Setenv("XDG_STATE_HOME", filepath.Join(env.root, ".local", "state"))
		env.enrolAndSignIn()

		// Seed three installed skills: clean-sk, conflict-sk (locally edited), flagged-sk (upstream adds 0755 script).
		cleanV1 := "---\nname: clean-sk\ndescription: Clean\n---\nv1\n"
		cleanV2 := "---\nname: clean-sk\ndescription: Clean\n---\nv2\n"
		conflictBase := "---\nname: conflict-sk\ndescription: Conflict\n---\nbase\n"
		conflictMine := "---\nname: conflict-sk\ndescription: Conflict\n---\nlocal edit\n"
		conflictV2 := "---\nname: conflict-sk\ndescription: Conflict\n---\nupstream v2\n"
		flaggedV1 := "---\nname: flagged-sk\ndescription: Flagged\n---\nv1\n"
		flaggedV2 := "---\nname: flagged-sk\ndescription: Flagged\n---\nv2\n"
		flaggedRun := "#!/bin/sh\necho ok\n"

		for rel, content := range map[string]string{
			"skills/clean-sk/SKILL.md":    cleanV1,
			"skills/conflict-sk/SKILL.md": conflictMine,
			"skills/flagged-sk/SKILL.md":  flaggedV1,
		} {
			dst := filepath.Join(env.state.Sources.Knowledge, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				t.Fatalf("mkdir %s: %v", rel, err)
			}
			if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
				t.Fatalf("write %s: %v", rel, err)
			}
		}
		repo, err := git.Open(env.state.Sources.Knowledge)
		if err != nil {
			t.Fatalf("git.Open: %v", err)
		}
		if _, cmErr := repo.CommitPaths([]string{
			"skills/clean-sk/SKILL.md",
			"skills/conflict-sk/SKILL.md",
			"skills/flagged-sk/SKILL.md",
		}, "Seed tracked skills", ""); cmErr != nil {
			t.Fatalf("CommitPaths: %v", cmErr)
		}
		if cErr := repo.Close(); cErr != nil {
			t.Fatalf("close repo: %v", cErr)
		}

		cleanBaseSHA := store.GitTreeSHA([]store.TreeItem{{Path: "SKILL.md", Mode: "100644", SHA: gitBlobSHA([]byte(cleanV1))}})
		conflictBaseSHA := store.GitTreeSHA([]store.TreeItem{{Path: "SKILL.md", Mode: "100644", SHA: gitBlobSHA([]byte(conflictBase))}})
		flaggedBaseSHA := store.GitTreeSHA([]store.TreeItem{{Path: "SKILL.md", Mode: "100644", SHA: gitBlobSHA([]byte(flaggedV1))}})

		lockPath := filepath.Join(env.root, ".local", "state", "skills", ".skill-lock.json")
		if err := os.MkdirAll(filepath.Dir(lockPath), 0o750); err != nil {
			t.Fatalf("mkdir lock dir: %v", err)
		}
		lockPayload := map[string]any{
			"version": 3,
			"skills": map[string]any{
				"clean-sk":    map[string]any{"source": "acme/skills", "sourceType": "github", "skillPath": "skills/clean-sk/SKILL.md", "skillFolderHash": cleanBaseSHA},
				"conflict-sk": map[string]any{"source": "acme/skills", "sourceType": "github", "skillPath": "skills/conflict-sk/SKILL.md", "skillFolderHash": conflictBaseSHA},
				"flagged-sk":  map[string]any{"source": "acme/skills", "sourceType": "github", "skillPath": "skills/flagged-sk/SKILL.md", "skillFolderHash": flaggedBaseSHA},
			},
		}
		rawLock, mErr := json.Marshal(lockPayload)
		if mErr != nil {
			t.Fatalf("marshal lock: %v", mErr)
		}
		if err := os.WriteFile(lockPath, rawLock, 0o600); err != nil {
			t.Fatalf("write lock: %v", err)
		}
		env.state.Invalidate()

		blobs := map[string][]byte{
			gitBlobSHA([]byte(cleanV2)):    []byte(cleanV2),
			gitBlobSHA([]byte(conflictV2)): []byte(conflictV2),
			gitBlobSHA([]byte(flaggedV2)):  []byte(flaggedV2),
			gitBlobSHA([]byte(flaggedRun)): []byte(flaggedRun),
		}
		cleanUpSHA := store.GitTreeSHA([]store.TreeItem{{Path: "SKILL.md", Mode: "100644", SHA: gitBlobSHA([]byte(cleanV2))}})
		conflictUpSHA := store.GitTreeSHA([]store.TreeItem{{Path: "SKILL.md", Mode: "100644", SHA: gitBlobSHA([]byte(conflictV2))}})
		flaggedUpSHA := store.GitTreeSHA([]store.TreeItem{
			{Path: "SKILL.md", Mode: "100644", SHA: gitBlobSHA([]byte(flaggedV2))},
			{Path: "run.sh", Mode: "100755", SHA: gitBlobSHA([]byte(flaggedRun))},
		})
		conflictLocalSHA := store.GitTreeSHA([]store.TreeItem{{Path: "SKILL.md", Mode: "100644", SHA: gitBlobSHA([]byte(conflictMine))}})

		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/git/trees/") {
				if encErr := json.NewEncoder(w).Encode(map[string]any{
					"sha": strings.Repeat("c", 40),
					"tree": []map[string]any{
						{"path": "skills/clean-sk/SKILL.md", "mode": "100644", "type": "blob", "sha": gitBlobSHA([]byte(cleanV2)), "size": len(cleanV2)},
						{"path": "skills/conflict-sk/SKILL.md", "mode": "100644", "type": "blob", "sha": gitBlobSHA([]byte(conflictV2)), "size": len(conflictV2)},
						{"path": "skills/flagged-sk/SKILL.md", "mode": "100644", "type": "blob", "sha": gitBlobSHA([]byte(flaggedV2)), "size": len(flaggedV2)},
						{"path": "skills/flagged-sk/run.sh", "mode": "100755", "type": "blob", "sha": gitBlobSHA([]byte(flaggedRun)), "size": len(flaggedRun)},
					},
				}); encErr != nil {
					t.Errorf("encode tree: %v", encErr)
				}
				return
			}
			if idx := strings.Index(r.URL.Path, "/git/blobs/"); idx >= 0 {
				sha := r.URL.Path[idx+len("/git/blobs/"):]
				if data, ok := blobs[sha]; ok {
					if encErr := json.NewEncoder(w).Encode(map[string]any{
						"sha":      sha,
						"size":     len(data),
						"encoding": "base64",
						"content":  base64.StdEncoding.EncodeToString(data),
					}); encErr != nil {
						t.Errorf("encode blob: %v", encErr)
					}
					return
				}
			}
			http.NotFound(w, r)
		}))
		defer gh.Close()
		env.state.WithGitHubAPIBase(gh.URL)

		// Run check for updates.
		r, body := env.postForm("/skills/updates/check", nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("check updates: status=%d body=%s", r.StatusCode, body)
		}

		// 1. handleSkillUpdateApply refuses missing/mismatched pins.
		r, body = env.postForm("/skills/private/flagged-sk/update", url.Values{
			"local":    {strings.Repeat("0", 40)},
			"upstream": {flaggedUpSHA},
		})
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("mismatched local pin: expected 409, got %d body=%s", r.StatusCode, body)
		}

		// 2. handleSkillUpdateApply refuses flagged/0755 update that has NOT been previewed.
		r, body = env.postForm("/skills/private/flagged-sk/update", url.Values{
			"local":    {flaggedBaseSHA},
			"upstream": {flaggedUpSHA},
		})
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("unpreviewed flagged update: expected 409, got %d body=%s", r.StatusCode, body)
		}
		if _, stErr := os.Stat(filepath.Join(env.state.Sources.Knowledge, "skills", "flagged-sk", "run.sh")); !os.IsNotExist(stErr) {
			t.Fatalf("flagged run.sh must not be written before preview gate")
		}

		// Visiting preview page unlocks single-skill apply for this session & exact pins.
		r, _ = env.do(http.MethodGet, "/skills/private/flagged-sk/update", nil, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET flagged-sk preview: expected 200, got %d", r.StatusCode)
		}
		r, body = env.postForm("/skills/private/flagged-sk/update", url.Values{
			"local":    {flaggedBaseSHA},
			"upstream": {flaggedUpSHA},
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("previewed flagged update: expected 200, got %d body=%s", r.StatusCode, body)
		}

		// 3. handleSkillUpdatesAllApply refuses mismatched pin.
		r, body = env.postForm("/skills/updates/all", url.Values{
			"s1": {"private/clean-sk"},
			"l1": {strings.Repeat("0", 40)},
			"u1": {cleanUpSHA},
		})
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("bulk apply wrong pin: expected 409, got %d body=%s", r.StatusCode, body)
		}

		// 4. handleSkillUpdatesAllApply updates clean-sk and SKIPS conflict-sk without overwriting local edits.
		r, body = env.postForm("/skills/updates/all", url.Values{
			"s1": {"private/clean-sk"},
			"l1": {cleanBaseSHA},
			"u1": {cleanUpSHA},
			"s2": {"private/conflict-sk"},
			"l2": {conflictLocalSHA},
			"u2": {conflictUpSHA},
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("bulk apply clean+conflict: expected 200, got %d body=%s", r.StatusCode, body)
		}
		gotClean, rcErr := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "skills", "clean-sk", "SKILL.md")) // #nosec G304 -- test file under t.TempDir()
		if rcErr != nil || string(gotClean) != cleanV2 {
			t.Fatalf("clean-sk was not updated: err=%v got=%q", rcErr, string(gotClean))
		}
		gotConflict, rcoErr := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, "skills", "conflict-sk", "SKILL.md")) // #nosec G304 -- test file under t.TempDir()
		if rcoErr != nil || string(gotConflict) != conflictMine {
			t.Fatalf("conflict-sk local edits were blindly overwritten: err=%v got=%q", rcoErr, string(gotConflict))
		}

		// 5. Nit #4: ?updated= only reflects positive integers, never arbitrary strings.
		r, html := env.do(http.MethodGet, "/skills/updates?updated=%3Cscript%3Ealert(1)%3C/script%3E", nil, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET /skills/updates: expected 200, got %d", r.StatusCode)
		}
		if strings.Contains(html, "alert(1)") {
			t.Fatalf("arbitrary ?updated= value must not be reflected into page flash")
		}
		r, html = env.do(http.MethodGet, "/skills/updates?updated=2", nil, nil)
		if r.StatusCode != http.StatusOK || !strings.Contains(html, "Updated 2 skills.") {
			t.Fatalf("expected positive int flash 'Updated 2 skills.', status=%d", r.StatusCode)
		}
	})
}

func TestSendReviewConcurrencySessionAndUnshownRefusal(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Seed a hook commit so Review.NeedsLook() == true.
	hookDir := filepath.Join(env.state.Sources.Knowledge, "hooks", "audit")
	if err := os.MkdirAll(hookDir, 0o750); err != nil {
		t.Fatalf("mkdir hook: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.toml"), []byte("description = \"Audit\"\nevent = \"stop\"\nrun = \"run.sh\"\nenabled = true\n"), 0o600); err != nil {
		t.Fatalf("write hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "run.sh"), []byte("#!/bin/sh\necho audit\n"), 0o755); err != nil { // #nosec G306 -- executable hook script
		t.Fatalf("write run.sh: %v", err)
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{"hooks/audit/hook.toml", "hooks/audit/run.sh"}, "Add audit hook", ""); cmErr != nil {
		t.Fatalf("CommitPaths: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	env.state.Invalidate()

	// Start pending send -> must require review.
	r, body := env.do(http.MethodPost, "/send/start", strings.NewReader(`{}`), map[string]string{
		"Content-Type":   "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("POST /send/start: status=%d body=%s", r.StatusCode, body)
	}
	var startResp struct {
		Review string `json:"review"`
	}
	if err := json.Unmarshal([]byte(body), &startResp); err != nil || !strings.HasPrefix(startResp.Review, "/send/review/") {
		t.Fatalf("expected review URL, got %q", body)
	}
	pendingID := strings.TrimPrefix(startResp.Review, "/send/review/")

	// Unshown NeedsLook() review MUST be refused by handleSendFinish.
	finishBody := fmt.Sprintf(`{"pending":%q}`, pendingID)
	r, body = env.do(http.MethodPost, "/send/finish", strings.NewReader(finishBody), map[string]string{
		"Content-Type":   "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("unshown send/finish: expected 403, got %d body=%s", r.StatusCode, body)
	}

	// Wrong session visiting /send/review/{id} MUST redirect AND NOT mark pr.shown = true.
	otherCookie, _ := env.signInSecondSession()
	r, _ = env.do(http.MethodGet, startResp.Review, nil, map[string]string{"Cookie": otherCookie})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("wrong-session review page: expected 303 redirect, got %d", r.StatusCode)
	}

	// Session 1's unshown finish MUST STILL be refused!
	r, body = env.do(http.MethodPost, "/send/finish", strings.NewReader(finishBody), map[string]string{
		"Content-Type":   "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("unshown send/finish after wrong-session view: expected 403, got %d body=%s", r.StatusCode, body)
	}

	// Concurrent handleSendStart(pending) + handleSendReviewPage must have zero -race violations.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			payload := fmt.Sprintf(`{"pending":%q}`, pendingID)
			resp, _ := env.do(http.MethodPost, "/send/start", strings.NewReader(payload), map[string]string{
				"Content-Type":   "application/json",
				"Origin":         env.origin,
				"X-Mixtape-CSRF": env.csrf,
			})
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent /send/start status=%d", resp.StatusCode)
			}
		}()
		go func() {
			defer wg.Done()
			resp, _ := env.do(http.MethodGet, startResp.Review, nil, nil)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent GET %s status=%d", startResp.Review, resp.StatusCode)
			}
		}()
	}
	wg.Wait()
}

func TestSubagentNewGuardAndMixedPathTraversal(t *testing.T) {
	env := newTestHub(t)

	// Nit #1: GET /subagents/new redirects when signed out.
	r, _ := env.do(http.MethodGet, "/subagents/new", nil, nil)
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("signed-out /subagents/new: expected 303, got %d", r.StatusCode)
	}

	env.enrolAndSignIn()

	// Signed-in owner reaches GET /subagents/new (200) matching Rust subagent_pages::new_form,
	// even while the Subagents nav toggle is off (required by screens.spec.mjs / a11y sweep).
	r, _ = env.do(http.MethodGet, "/subagents/new", nil, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("signed-in /subagents/new: expected 200, got %d", r.StatusCode)
	}

	// Enable Subagents -> GET /subagents/new continues to return 200.
	st := env.state.Writer.Settings()
	st.Subagents = true
	if err := env.state.Writer.SaveSettings(st); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	r, _ = env.do(http.MethodGet, "/subagents/new", nil, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("enabled /subagents/new: expected 200, got %d", r.StatusCode)
	}

	// Nit #5: mixed percent-encoded traversal forms must return 404.
	for _, p := range []string{
		"/skills/%2e./settings",
		"/skills/.%2e/settings",
		"/skills/%2E./settings",
		"/skills/.%2E/settings",
	} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, env.ts.URL+p, nil)
		if err != nil {
			t.Fatalf("NewRequest(%s): %v", p, err)
		}
		req.URL.RawPath = p
		u, parseErr := url.Parse(env.origin)
		if parseErr != nil || u == nil {
			t.Fatalf("url.Parse(%q): %v", env.origin, parseErr)
		}
		req.Host = u.Host
		req.Header.Set("Cookie", env.cookie)
		resp, err := env.client.Do(req)
		if err != nil || resp == nil {
			t.Fatalf("Do(%s): %v", p, err)
		}
		if cErr := resp.Body.Close(); cErr != nil {
			t.Fatalf("Close(%s): %v", p, cErr)
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s: expected 404 for mixed traversal, got %d", p, resp.StatusCode)
		}
	}
}
