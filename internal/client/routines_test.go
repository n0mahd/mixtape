package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/routines"
	"github.com/n0mahd/mixtape/internal/store"
)

const testT3RoutinesDDL = `
CREATE TABLE projection_projects (
  project_id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  workspace_root TEXT NOT NULL,
  deleted_at TEXT
);
CREATE TABLE scheduled_tasks (
  task_id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  prompt TEXT NOT NULL,
  enabled INTEGER NOT NULL,
  schedule_json TEXT NOT NULL,
  project_id TEXT NOT NULL,
  thread_id TEXT,
  workspace_strategy_json TEXT NOT NULL,
  model_selection_json TEXT NOT NULL,
  runtime_mode TEXT,
  interaction_mode TEXT,
  thread_mode TEXT,
  send_mode TEXT,
  gate_script TEXT,
  created_by TEXT,
  creation_source TEXT,
  created_at TEXT,
  updated_at TEXT,
  next_run_at TEXT,
  last_run_at TEXT,
  last_run_status TEXT,
  last_run_error TEXT,
  run_count INTEGER,
  webhook_token TEXT,
  webhook_secret TEXT,
  last_run_webhook_delivery_id TEXT
);
CREATE TABLE scheduled_task_webhook_deliveries (
  delivery_id TEXT PRIMARY KEY,
  secret_header TEXT
);
`

func execTestSQLite(t *testing.T, sqlite3Bin, dbPath, sqlScript string) {
	t.Helper()
	//nolint:gosec // G204: test fixture invokes verified sqlite3 binary on temp DB.
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, "-init", "/dev/null", "-bail", dbPath)
	cmd.Stdin = strings.NewReader(sqlScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sqlite3 setup failed: %v\n%s", err, out)
	}
}

func initTestKnowledgeGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		//nolint:gosec // G204: test initializes temp git repo.
		cmd := exec.CommandContext(context.Background(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=n0mahd",
			"GIT_AUTHOR_EMAIL=39080654+n0mahd@users.noreply.github.com",
			"GIT_COMMITTER_NAME=n0mahd",
			"GIT_COMMITTER_EMAIL=39080654+n0mahd@users.noreply.github.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "n0mahd")
	runGit("config", "user.email", "39080654+n0mahd@users.noreply.github.com")
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Global\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	runGit("add", "AGENTS.md")
	runGit("commit", "-m", "init")
	return dir
}

func TestClientConfigRoutinesRoundTripAndNilDefault(t *testing.T) {
	// Default config without [routines] keeps T3Backup == nil and emits no [routines] section.
	baseCfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-1",
		Token:    NewSecretString("tok-1"),
		Machine:  "dev-box",
	}
	cfgPath := filepath.Join(t.TempDir(), "client.toml")
	if err := baseCfg.Save(cfgPath); err != nil {
		t.Fatalf("Save base: %v", err)
	}
	rawBase, err := os.ReadFile(cfgPath) //nolint:gosec // test reads temp config
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(rawBase), "[routines]") {
		t.Fatalf("expected no [routines] section when default:\n%s", string(rawBase))
	}
	loadedBase, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig base: %v", err)
	}
	if loadedBase.Routines.T3Backup != nil {
		t.Fatalf("expected nil T3Backup by default, got %v", *loadedBase.Routines.T3Backup)
	}
	if loadedBase.Routines.EffectiveIntervalSecs() != DefaultRoutineSyncIntervalSecs {
		t.Fatalf("expected default interval %d, got %d", DefaultRoutineSyncIntervalSecs, loadedBase.Routines.EffectiveIntervalSecs())
	}

	// Explicit [routines] section parses and round-trips while preserving [t3].
	withRoutines := `hub = "https://hub.example.test"
client_id = "cid-1"
token = "tok-1"
machine = "dev-box"

[t3]
overlay = true

[routines]
t3_backup = false
t3_userdata_dir = "~/custom-t3"
interval_secs = 120
`
	parsed, err := ParseConfigTOML(withRoutines)
	if err != nil {
		t.Fatalf("ParseConfigTOML: %v", err)
	}
	if parsed.Routines.T3Backup == nil || *parsed.Routines.T3Backup != false {
		t.Fatalf("expected explicit t3_backup=false, got %+v", parsed.Routines.T3Backup)
	}
	if parsed.Routines.T3UserdataDir != "~/custom-t3" || parsed.Routines.IntervalSecs != 120 {
		t.Fatalf("unexpected parsed routines config: %+v", parsed.Routines)
	}

	cfgPath2 := filepath.Join(t.TempDir(), "client.toml")
	if wErr := os.WriteFile(cfgPath2, []byte(withRoutines), 0o600); wErr != nil {
		t.Fatalf("write client.toml: %v", wErr)
	}
	if sErr := parsed.Save(cfgPath2); sErr != nil {
		t.Fatalf("Save with routines: %v", sErr)
	}
	reloaded, err := LoadConfig(cfgPath2)
	if err != nil {
		t.Fatalf("LoadConfig 2: %v", err)
	}
	if reloaded.Routines.T3Backup == nil || *reloaded.Routines.T3Backup != false || reloaded.Routines.T3UserdataDir != "~/custom-t3" || reloaded.Routines.IntervalSecs != 120 {
		t.Fatalf("round-trip mismatch: %+v", reloaded.Routines)
	}
	raw2, err := os.ReadFile(cfgPath2) //nolint:gosec // test reads temp config
	if err != nil {
		t.Fatalf("ReadFile 2: %v", err)
	}
	if !strings.Contains(string(raw2), "[t3]") || strings.Count(string(raw2), "[routines]") != 1 {
		t.Fatalf("expected preserved [t3] and single [routines]:\n%s", string(raw2))
	}

	// Invalid t3_backup and out-of-range interval_secs fail cleanly.
	if _, err := ParseConfigTOML("hub=\"h\"\nclient_id=\"c\"\ntoken=\"t\"\nmachine=\"m\"\n[routines]\nt3_backup = \"yes\"\n"); err == nil {
		t.Fatalf("expected error for non-boolean routines.t3_backup")
	}
	if _, err := ParseConfigTOML("hub=\"h\"\nclient_id=\"c\"\ntoken=\"t\"\nmachine=\"m\"\n[routines]\ninterval_secs = 5\n"); err == nil {
		t.Fatalf("expected error for routines.interval_secs < 30")
	}
}

func TestEffectiveT3RoutineBackupPrecedenceAndSymlinkRefusal(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	hubCfgFile := filepath.Join(paths.Sources, "knowledge", "mixtape", "routines.toml")

	cfgNil := Config{Machine: "box"}
	// 1. Neither set -> false.
	if effectiveT3RoutineBackupEnabled(paths, cfgNil) {
		t.Fatalf("expected false when neither client.toml nor Hub routines.toml enables backup")
	}

	// 2. Hub mixtape/routines.toml t3_backup=true + client.toml nil -> true.
	if err := os.MkdirAll(filepath.Dir(hubCfgFile), 0o750); err != nil {
		t.Fatalf("mkdir mixtape: %v", err)
	}
	if err := os.WriteFile(hubCfgFile, []byte("schema = 1\nt3_backup = true\n"), 0o600); err != nil {
		t.Fatalf("write hub routines.toml: %v", err)
	}
	if !effectiveT3RoutineBackupEnabled(paths, cfgNil) {
		t.Fatalf("expected true when Hub routines.toml enables t3_backup and client.toml is nil")
	}

	// 3. Explicit client.toml t3_backup=false overrides Hub true -> false.
	fVal := false
	cfgFalse := Config{Machine: "box", Routines: RoutinesConfig{T3Backup: &fVal}}
	if effectiveT3RoutineBackupEnabled(paths, cfgFalse) {
		t.Fatalf("expected local t3_backup=false to override Hub true")
	}

	// 4. Explicit client.toml t3_backup=true overrides Hub false -> true.
	if err := os.WriteFile(hubCfgFile, []byte("schema = 1\nt3_backup = false\n"), 0o600); err != nil {
		t.Fatalf("write hub false: %v", err)
	}
	tVal := true
	cfgTrue := Config{Machine: "box", Routines: RoutinesConfig{T3Backup: &tVal}}
	if !effectiveT3RoutineBackupEnabled(paths, cfgTrue) {
		t.Fatalf("expected local t3_backup=true to override Hub false")
	}

	// 5. Symlinked Hub mixtape/routines.toml is refused (returns false).
	outside := filepath.Join(t.TempDir(), "evil.toml")
	if err := os.WriteFile(outside, []byte("schema = 1\nt3_backup = true\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Remove(hubCfgFile); err != nil {
		t.Fatalf("remove hub routines.toml: %v", err)
	}
	if err := os.Symlink(outside, hubCfgFile); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if effectiveT3RoutineBackupEnabled(paths, cfgNil) {
		t.Fatalf("expected symlinked mixtape/routines.toml to be refused")
	}
}

func TestDaemonRoutineSyncLoopWALMtimeGatedZeroIdleForks(t *testing.T) {
	realSQLite := routines.FindSQLite3Binary()
	if realSQLite == "" {
		t.Skip("sqlite3 binary not installed")
	}

	home := t.TempDir()
	paths := NewPaths(home)
	t3Dir := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(t3Dir, 0o750); err != nil {
		t.Fatalf("mkdir t3Dir: %v", err)
	}
	dbPath := filepath.Join(t3Dir, "statev2.sqlite")
	execTestSQLite(t, realSQLite, dbPath, testT3RoutinesDDL+`
INSERT INTO projection_projects (project_id, title, workspace_root) VALUES ('p1', 'Mixtape', '/tmp/mixtape');
INSERT INTO scheduled_tasks (task_id, title, prompt, enabled, schedule_json, project_id, workspace_strategy_json, model_selection_json, created_at, updated_at)
VALUES ('t1', 'Check PRs', 'Review open PRs.', 1, '{"type":"interval","everyMs":3600000}', 'p1', '{}', '{}', '2026-12-22T01:00:00Z', '2026-12-22T01:00:00Z');
`)

	// Wrap sqlite3 in a counting shell script to verify zero forks when WAL+DB mtime/size are idle.
	countFile := filepath.Join(t.TempDir(), "sqlite-calls.txt")
	wrapperBin := filepath.Join(t.TempDir(), "sqlite3-wrap")
	wrapperScript := fmt.Sprintf("#!/bin/sh\necho x >> %q\nexec %q \"$@\"\n", countFile, realSQLite)
	if err := os.WriteFile(wrapperBin, []byte(wrapperScript), 0o755); err != nil { //nolint:gosec // test executable wrapper
		t.Fatalf("write wrapper: %v", err)
	}

	var syncPosts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/routines/sync" && r.Method == http.MethodPost {
			syncPosts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if _, wErr := w.Write([]byte(`{"ok":true,"source_key":"t3-wal-box","source":"t3","machine":"wal-box","written":1}`)); wErr != nil {
				t.Errorf("write sync response: %v", wErr)
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	// Enable via Hub-synced mixtape/routines.toml (nil client.toml override).
	hubSettings := filepath.Join(paths.Sources, "knowledge", "mixtape", "routines.toml")
	if err := os.MkdirAll(filepath.Dir(hubSettings), 0o750); err != nil {
		t.Fatalf("mkdir hub settings: %v", err)
	}
	if err := os.WriteFile(hubSettings, []byte("schema = 1\nt3_backup = true\n"), 0o600); err != nil {
		t.Fatalf("write hub settings: %v", err)
	}
	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-wal",
		Token:    NewSecretString("tok-wal"),
		Machine:  "wal-box",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatalf("save config: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runRoutineSyncLoopWith(ctx, paths, NewHubHTTPClient(), 25*time.Millisecond, wrapperBin)
	}()

	// Wait for the initial sync to complete.
	deadline := time.Now().Add(3 * time.Second)
	for syncPosts.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if syncPosts.Load() != 1 {
		cancel()
		<-done
		t.Fatalf("expected 1 initial sync POST, got %d", syncPosts.Load())
	}
	rawCallsAfterFirst, err := os.ReadFile(countFile) //nolint:gosec // test reads temp counter
	if err != nil {
		cancel()
		<-done
		t.Fatalf("read sqlite calls: %v", err)
	}
	callsAfterFirst := strings.Count(string(rawCallsAfterFirst), "x")

	// Let several idle ticks pass (10+ ticks at 25ms) with zero DB/WAL changes.
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done

	if syncPosts.Load() != 1 {
		t.Fatalf("expected zero additional POSTs while DB/WAL unchanged, got %d", syncPosts.Load())
	}
	rawCallsAfterIdle, err := os.ReadFile(countFile) //nolint:gosec // test reads temp counter
	if err != nil {
		t.Fatalf("read sqlite calls after idle: %v", err)
	}
	callsAfterIdle := strings.Count(string(rawCallsAfterIdle), "x")
	if callsAfterIdle != callsAfterFirst {
		t.Fatalf("expected zero additional sqlite3 forks while idle (before=%d after=%d)", callsAfterFirst, callsAfterIdle)
	}
}

func TestEndToEndT3FixtureClientToHubMCPAndAdmin(t *testing.T) {
	sqlite3Bin := routines.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not installed")
	}

	// 1. Spin up a real Mixtape Hub with a real git Knowledge repo and real FileStateStore.
	knowledge := initTestKnowledgeGitRepo(t)
	hubStateDir := t.TempDir()
	hubHome := t.TempDir()
	writer, err := hubapi.OpenWriter("http://localhost:7443", hubStateDir, 0)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	t.Cleanup(writer.Close)

	state := hubapi.NewState(store.Sources{
		Home:      hubHome,
		Knowledge: knowledge,
	}, "test-hub", nil, writer)
	t.Cleanup(state.Close)

	paired, err := writer.Clients.Pair("e2e-box", "dev", "")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	_, cliTok, err := writer.Tokens.Create("e2e-cli")
	if err != nil {
		t.Fatalf("Create CLI token: %v", err)
	}
	gwTok, err := state.Gateway.Tokens.Issue(paired.ID, paired.Machine, "dev")
	if err != nil {
		t.Fatalf("Issue gateway token: %v", err)
	}

	srv := httptest.NewServer(hubapi.NewRouter(state, hubapi.PasskeyOnlyAccess()))
	defer srv.Close()

	// 2. Build a real T3 SQLite fixture DB containing:
	//    - a valid task with gate.sh + populated webhook_token/webhook_secret/last_run_error
	//      (which must NEVER leave SQLite),
	//    - a second task with an inline secret boundary in its prompt (redacted fail-closed).
	clientHome := t.TempDir()
	paths := NewPaths(clientHome)
	t3Dir := filepath.Join(clientHome, ".t3", "userdata")
	if mkErr := os.MkdirAll(t3Dir, 0o750); mkErr != nil {
		t.Fatalf("mkdir t3Dir: %v", mkErr)
	}
	dbPath := filepath.Join(t3Dir, "statev2.sqlite")

	//nolint:gosec // G101: synthetic test-only sentinels verifying zero secret exfiltration.
	const (
		sentinelWebhookToken  = "whsec_E2E_WEBHOOK_TOKEN_NEVER_LEAK_999"
		sentinelWebhookSecret = "secret_E2E_WEBHOOK_SECRET_NEVER_LEAK_888"
		sentinelLastRunError  = "Authorization: Bearer E2E_LAST_RUN_ERR_NEVER_LEAK"
		sentinelInlineSecret  = "sk-live-E2E_INLINE_SECRET_BOUNDARY_1234567890"
	)

	execTestSQLite(t, sqlite3Bin, dbPath, testT3RoutinesDDL+fmt.Sprintf(`
INSERT INTO projection_projects (project_id, title, workspace_root) VALUES
  ('proj-1', 'Mixtape', '/private/users/dev/mixtape');
INSERT INTO scheduled_tasks (
  task_id, title, prompt, enabled, schedule_json, project_id,
  workspace_strategy_json, model_selection_json, runtime_mode, interaction_mode,
  gate_script, created_by, creation_source, created_at, updated_at,
  last_run_error, webhook_token, webhook_secret, last_run_webhook_delivery_id
) VALUES
  (
    'task-valid-1', 'Daily Release Check', 'Check open PRs and CI status.', 1,
    '{"type":"fixed_time","timeOfDay":"09:00","weekdays":[1,2,3,4,5],"timezone":"UTC"}',
    'proj-1',
    '{"type":"worktree","baseRef":"main","startFromOrigin":true}',
    '{"provider":"anthropic","model":"claude-sonnet-4","reasoningEffort":"medium"}',
    'auto', 'default',
    '#!/bin/sh\necho check\n', 'owner', 'ui', '2026-12-22T08:00:00Z', '2026-12-22T09:00:00Z',
    '%s', '%s', '%s', 'deliv-1'
  ),
  (
    'task-secret-2', 'Secret Boundary Task', 'Header token=%s', 1,
    '{"type":"interval","everyMs":600000}',
    'proj-1', '{}', '{}', 'auto', 'default',
    NULL, 'owner', 'ui', '2026-12-22T08:00:00Z', '2026-12-22T09:00:00Z',
    NULL, NULL, NULL, NULL
  );
INSERT INTO scheduled_task_webhook_deliveries (delivery_id, secret_header) VALUES
  ('deliv-1', 'X-Sig-NEVER-LEAK');
`, sentinelLastRunError, sentinelWebhookToken, sentinelWebhookSecret, sentinelInlineSecret))

	cfg := Config{
		Hub:      srv.URL,
		ClientID: paired.ID,
		Token:    NewSecretString(paired.Token),
		Machine:  paired.Machine,
	}
	if saveErr := cfg.Save(paths.Config); saveErr != nil {
		t.Fatalf("save client.toml: %v", saveErr)
	}

	httpClient := NewHubHTTPClient()

	// 3. --dry-run prints collected tasks without committing to Hub.
	var dryOut, dryErr bytes.Buffer
	if runErr := RunLocalRoutinesSync(context.Background(), paths, httpClient, []string{"--t3-dir", t3Dir, "--dry-run", "--json"}, &dryOut, &dryErr); runErr != nil {
		t.Fatalf("dry-run failed: %v stderr=%s", runErr, dryErr.String())
	}
	for _, forbidden := range []string{sentinelWebhookToken, sentinelWebhookSecret, sentinelLastRunError, sentinelInlineSecret} {
		if strings.Contains(dryOut.String(), forbidden) {
			t.Fatalf("dry-run leaked sentinel %q:\n%s", forbidden, dryOut.String())
		}
	}

	// 4. Live RunLocalRoutinesSync -> POST /api/routines/sync -> git commit + <state>/routines/.
	var syncOut, syncErr bytes.Buffer
	if runErr := RunLocalRoutinesSync(context.Background(), paths, httpClient, []string{"--t3-dir", t3Dir, "--json"}, &syncOut, &syncErr); runErr != nil {
		t.Fatalf("RunLocalRoutinesSync failed: %v stderr=%s", runErr, syncErr.String())
	}
	var syncRes RoutineSyncResult
	if uErr := json.Unmarshal(syncOut.Bytes(), &syncRes); uErr != nil {
		t.Fatalf("unmarshal sync result: %v\n%s", uErr, syncOut.String())
	}
	if !syncRes.OK || !syncRes.Committed || syncRes.Written < 1 {
		t.Fatalf("expected committed sync with >=1 written routine, got %+v", syncRes)
	}

	validSlug := coreroutines.DeriveRoutineSlug("e2e-box", "Daily Release Check", "task-valid-1")
	rtDir := filepath.Join(knowledge, "routines", string(validSlug))

	// Check gate.sh is strictly non-executable 0644 and zero secrets leaked into git or state.
	gateInfo, err := os.Lstat(filepath.Join(rtDir, "gate.sh"))
	if err != nil {
		t.Fatalf("stat gate.sh: %v", err)
	}
	if gateInfo.Mode().Perm() != 0o644 {
		t.Fatalf("expected gate.sh mode 0644, got %o", gateInfo.Mode().Perm())
	}
	for _, checkFile := range []string{
		filepath.Join(rtDir, "routine.toml"),
		filepath.Join(rtDir, "PROMPT.md"),
		filepath.Join(rtDir, "gate.sh"),
		filepath.Join(hubStateDir, "routines", "t3-e2e-box.json"),
	} {
		raw, rErr := os.ReadFile(checkFile) //nolint:gosec // test inspects temp output
		if rErr != nil {
			t.Fatalf("read %s: %v", checkFile, rErr)
		}
		for _, forbidden := range []string{sentinelWebhookToken, sentinelWebhookSecret, sentinelLastRunError, sentinelInlineSecret, "/private/users/dev"} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("%s leaked forbidden value %q", checkFile, forbidden)
			}
		}
	}

	// Verify git commit trailer on Knowledge repo.
	//nolint:gosec // G204: test inspects temp git commit message.
	logCmd := exec.CommandContext(context.Background(), "git", "log", "-1", "--pretty=%B")
	logCmd.Dir = knowledge
	logBytes, err := logCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v\n%s", err, logBytes)
	}
	commitMsg := string(logBytes)
	if !strings.Contains(commitMsg, git.MixtapeRoutineSyncTrailer) {
		t.Fatalf("expected routine-sync git trailer, got:\n%s", commitMsg)
	}

	// 5. Verify Core MCP list_routines and read_routine over /gateway/mixtape.
	callMCP := func(toolName string, arguments map[string]any) string {
		t.Helper()
		payload, mErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      toolName,
				"arguments": arguments,
			},
		})
		if mErr != nil {
			t.Fatalf("marshal mcp: %v", mErr)
		}
		req, rErr := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/gateway/mixtape", bytes.NewReader(payload))
		if rErr != nil {
			t.Fatalf("new mcp req: %v", rErr)
		}
		req.Header.Set("Authorization", "Bearer "+gwTok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("mcp %s: %v", toolName, doErr)
		}
		defer func() {
			if closeErr := resp.Body.Close(); closeErr != nil {
				t.Errorf("close mcp response: %v", closeErr)
			}
		}()
		var buf bytes.Buffer
		if _, readErr := buf.ReadFrom(resp.Body); readErr != nil {
			t.Fatalf("read mcp response: %v", readErr)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("mcp %s status=%d body=%s", toolName, resp.StatusCode, buf.String())
		}
		return buf.String()
	}

	listBody := callMCP("list_routines", map[string]any{"scope": "global", "source": "t3"})
	if !strings.Contains(listBody, string(validSlug)) {
		t.Fatalf("list_routines missing %q: %s", validSlug, listBody)
	}
	readBody := callMCP("read_routine", map[string]any{"slug": string(validSlug)})
	if !strings.Contains(readBody, "Check open PRs and CI status.") || !strings.Contains(readBody, "non_executable_backup") {
		t.Fatalf("read_routine missing prompt or non-executable gate marker: %s", readBody)
	}

	// 6. Verify admin CLI (`mxtp routines list|show|remove`) against GET/DELETE /api/admin/routines.
	cliSecret := NewSecretString(cliTok.Expose())
	var out, errBuf bytes.Buffer
	if runErr := RunAdminNoun(context.Background(), httpClient, srv.URL, cliSecret, "routines", []string{"list", "--scope", "global", "--source", "t3", "--json"}, strings.NewReader(""), &out, &errBuf); runErr != nil {
		t.Fatalf("mxtp routines list: %v stderr=%s", runErr, errBuf.String())
	}
	if !strings.Contains(out.String(), string(validSlug)) {
		t.Fatalf("admin list missing %q:\n%s", validSlug, out.String())
	}

	out.Reset()
	errBuf.Reset()
	if runErr := RunAdminNoun(context.Background(), httpClient, srv.URL, cliSecret, "routines", []string{"show", string(validSlug)}, strings.NewReader(""), &out, &errBuf); runErr != nil {
		t.Fatalf("mxtp routines show: %v stderr=%s", runErr, errBuf.String())
	}
	if !strings.Contains(out.String(), "Daily Release Check") || !strings.Contains(out.String(), "non-executable backup, 0644") {
		t.Fatalf("unexpected admin show output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if runErr := RunAdminNoun(context.Background(), httpClient, srv.URL, cliSecret, "routines", []string{"remove", string(validSlug), "--json"}, strings.NewReader(""), &out, &errBuf); runErr != nil {
		t.Fatalf("mxtp routines remove: %v stderr=%s", runErr, errBuf.String())
	}
	if _, statErr := os.Lstat(rtDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected routine removed from disk, got %v", statErr)
	}

	// State store should still exist cleanly with the deleted routine pruned.
	st, ok, lErr := state.RoutineStates.Load(kernel.Slug("t3-e2e-box"))
	if lErr != nil || !ok {
		t.Fatalf("load state after remove: ok=%t err=%v", ok, lErr)
	}
	if _, still := st.Routines[validSlug]; still {
		t.Fatalf("expected %q pruned from state", validSlug)
	}
}
