//go:build unix

package routines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func requireSQLite3(t *testing.T) string {
	t.Helper()
	bin := FindSQLite3Binary()
	if bin == "" {
		t.Skip("sqlite3 binary not installed")
	}
	return bin
}

func execFixtureSQL(t *testing.T, sqlite3Bin, dbPath, sqlScript string) {
	t.Helper()
	//nolint:gosec // G204: test fixture builds a temporary sqlite3 database with verified binary path.
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, "-init", "/dev/null", "-bail", dbPath)
	cmd.Stdin = strings.NewReader(sqlScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sqlite3 fixture setup failed: %v\noutput: %s", err, out)
	}
}

const fullT3FixtureDDL = `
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
CREATE TABLE workflow_hooks (
  hook_id TEXT PRIMARY KEY,
  secret_payload TEXT
);
CREATE TABLE task_folders (
  folder_id TEXT PRIMARY KEY,
  secret_label TEXT
);
CREATE TABLE workflow_triggers (
  trigger_id TEXT PRIMARY KEY,
  secret_token TEXT
);
`

func TestCollectT3RoutinesAllScheduleShapesAndStrictAllowlist(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	userdata := t.TempDir()
	dbPath := filepath.Join(userdata, t3DBFilename)

	// Sentinel secrets populated in forbidden columns, webhook tables, and unknown JSON keys
	// must NEVER be queried or emitted anywhere in the snapshot or formatted TOML.
	const (
		sentinelWebhookToken  = "SENTINEL_WEBHOOK_TOKEN_NEVER_LEAK"
		sentinelWebhookSecret = "SENTINEL_WEBHOOK_SECRET_NEVER_LEAK"
		sentinelLastRunError  = "SENTINEL_LAST_RUN_ERROR_NEVER_LEAK"
		sentinelDeliveryID    = "SENTINEL_DELIVERY_ID_NEVER_LEAK"
		sentinelWebhookTable  = "SENTINEL_WEBHOOK_TABLE_NEVER_LEAK"
		sentinelWorkflowHook  = "SENTINEL_WORKFLOW_HOOK_NEVER_LEAK"
		sentinelTaskFolder    = "SENTINEL_TASK_FOLDER_NEVER_LEAK"
		sentinelWorkflowTrig  = "SENTINEL_WORKFLOW_TRIGGER_NEVER_LEAK"
		sentinelUnknownJSON   = "SENTINEL_UNKNOWN_JSON_KEY_NEVER_LEAK"
		sentinelSignatureVal  = "SENTINEL_SIGNATURE_SECRET_NEVER_LEAK"
		sentinelWorkspacePath = "/private/users/alice/secret-workspace-dir"
	)

	sqlScript := fullT3FixtureDDL + fmt.Sprintf(`
INSERT INTO projection_projects (project_id, title, workspace_root) VALUES
  ('proj-1', 'Mixtape Core', '%s'),
  ('proj-2', '', '/srv/repos/fallback-repo');

INSERT INTO scheduled_task_webhook_deliveries VALUES ('del-1', '%s');
INSERT INTO workflow_hooks VALUES ('wh-1', '%s');
INSERT INTO task_folders VALUES ('tf-1', '%s');
INSERT INTO workflow_triggers VALUES ('wt-1', '%s');

INSERT INTO scheduled_tasks (
  task_id, title, prompt, enabled, schedule_json, project_id, thread_id,
  workspace_strategy_json, model_selection_json,
  runtime_mode, interaction_mode, thread_mode, send_mode, gate_script,
  created_by, creation_source, created_at, updated_at,
  next_run_at, last_run_at, last_run_status, last_run_error, run_count,
  webhook_token, webhook_secret, last_run_webhook_delivery_id
) VALUES
(
  'task-interval', 'Hourly Health Check', '# Health Check\nVerify services.\n', 1,
  '{"type":"interval","everyMs":3600000,"extraSecret":"%s"}',
  'proj-1', 'thr-1',
  '{"type":"worktree","baseRef":"origin/main","startFromOrigin":true,"rawPath":"%s"}',
  '{"provider":"google","instanceId":"inst-1","model":"gemini-4-neon","apiKey":"%s","options":{"reasoningEffort":"medium","fastMode":true,"secretHeader":"%s"}}',
  'full-access', 'default', 'new', 'immediate', 'test -f go.mod' || char(10),
  'user', 'ui', '2026-12-20T00:00:00Z', '2026-12-22T10:00:00Z',
  '2026-12-22T11:00:00Z', '2026-12-22T10:00:00Z', 'ok', '%s', 42,
  '%s', '%s', '%s'
),
(
  'task-fixed', 'Weekday Morning Brief', '# Morning Brief\nSummarize open PRs.\n', 1,
  '{"type":"fixed_time","timeOfDay":"08:30","weekdays":[5,1,3],"timezone":"UTC"}',
  'proj-2', NULL,
  '{"type":"shared"}',
  '{"instanceId":"inst-2","model":"claude-sonnet","options":{"reasoningEffort":"low","fastMode":false}}',
  'auto', 'default', 'reuse', 'queued', '',
  'agent', 'tool', '2026-12-20T00:00:00Z', '2026-12-22T09:00:00Z',
  NULL, NULL, NULL, '%s', 5,
  '%s', '%s', '%s'
),
(
  'task-once', 'One-off Migration Check', '# Migration\nCheck schema version.\n', 0,
  '{"type":"once","runAt":"2026-12-25T12:00:00Z"}',
  'proj-1', NULL,
  '{}', '{}',
  '', '', '', '', '',
  'user', 'cli', '2026-12-20T00:00:00Z', '2026-12-22T08:00:00Z',
  NULL, NULL, NULL, NULL, 0,
  NULL, NULL, NULL
),
(
  'task-webhook', 'Deploy Hook Handler', '# Deploy Hook\nRun smoke checks.\n', 1,
  '{"type":"webhook","signature":{"header":"X-Sig","secret":"%s"},"maxDeliveryAgeMinutes":15}',
  'proj-1', NULL,
  '{}', '{}',
  'full-access', 'default', 'new', 'immediate', '',
  'user', 'ui', '2026-12-20T00:00:00Z', '2026-12-22T11:00:00Z',
  NULL, NULL, NULL, '%s', 7,
  '%s', '%s', '%s'
);
`,
		sentinelWorkspacePath,
		sentinelWebhookTable, sentinelWorkflowHook, sentinelTaskFolder, sentinelWorkflowTrig,
		sentinelUnknownJSON, sentinelWorkspacePath, sentinelUnknownJSON, sentinelUnknownJSON,
		sentinelLastRunError, sentinelWebhookToken, sentinelWebhookSecret, sentinelDeliveryID,
		sentinelLastRunError, sentinelWebhookToken, sentinelWebhookSecret, sentinelDeliveryID,
		sentinelSignatureVal,
		sentinelLastRunError, sentinelWebhookToken, sentinelWebhookSecret, sentinelDeliveryID,
	)

	execFixtureSQL(t, sqlite3Bin, dbPath, sqlScript)

	fixedNow := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	snap, err := CollectT3Routines(context.Background(), T3CollectOptions{
		UserdataDir: userdata,
		Machine:     "dev-box",
		SQLite3Bin:  sqlite3Bin,
		Now:         func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CollectT3Routines: %v", err)
	}
	if !snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory = true")
	}
	if len(snap.Routines) != 4 {
		t.Fatalf("expected 4 routines, got %d", len(snap.Routines))
	}

	// Verify no sentinel leaked anywhere in serialized snapshot or formatted TOML.
	snapJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snap: %v", err)
	}
	var allTOML strings.Builder
	byExtID := make(map[string]coreroutines.RemoteRoutine, len(snap.Routines))
	for _, rt := range snap.Routines {
		byExtID[rt.Config.ExternalID] = rt
		formatted, fmtErr := coreroutines.FormatRoutineConfig(rt.Config)
		if fmtErr != nil {
			t.Fatalf("FormatRoutineConfig(%s): %v", rt.Slug, fmtErr)
		}
		allTOML.WriteString(formatted)
	}
	combinedOutput := string(snapJSON) + "\n" + allTOML.String()
	for _, sentinel := range []string{
		sentinelWebhookToken,
		sentinelWebhookSecret,
		sentinelLastRunError,
		sentinelDeliveryID,
		sentinelWebhookTable,
		sentinelWorkflowHook,
		sentinelTaskFolder,
		sentinelWorkflowTrig,
		sentinelUnknownJSON,
		sentinelSignatureVal,
		sentinelWorkspacePath,
	} {
		if strings.Contains(combinedOutput, sentinel) {
			t.Fatalf("SECURITY VIOLATION: sentinel %q leaked into collected output!", sentinel)
		}
	}

	// Verify each of the 4 schedule shapes.
	intervalRT := byExtID["task-interval"]
	if intervalRT.Config.Schedule.Type != coreroutines.ScheduleInterval || intervalRT.Config.Schedule.EveryMS != 3600000 {
		t.Fatalf("interval schedule mismatch: %+v", intervalRT.Config.Schedule)
	}
	if intervalRT.Config.Project != "Mixtape Core" {
		t.Fatalf("expected project title 'Mixtape Core', got %q", intervalRT.Config.Project)
	}
	if !intervalRT.Config.HasGateScript || intervalRT.GateScript != "test -f go.mod\n" {
		t.Fatalf("gate script mismatch: has=%v body=%q", intervalRT.Config.HasGateScript, intervalRT.GateScript)
	}
	if intervalRT.Config.Model.ReasoningEffort != "medium" || intervalRT.Config.Model.FastMode == nil || !*intervalRT.Config.Model.FastMode {
		t.Fatalf("model options mismatch: %+v", intervalRT.Config.Model)
	}
	if intervalRT.Config.WorkspaceStrategy.Type != "worktree" || intervalRT.Config.WorkspaceStrategy.BaseRef != "origin/main" || !intervalRT.Config.WorkspaceStrategy.StartFromOrigin {
		t.Fatalf("workspace strategy mismatch: %+v", intervalRT.Config.WorkspaceStrategy)
	}

	fixedRT := byExtID["task-fixed"]
	if fixedRT.Config.Schedule.Type != coreroutines.ScheduleFixedTime ||
		fixedRT.Config.Schedule.TimeOfDay != "08:30" ||
		!slices.Equal(fixedRT.Config.Schedule.Weekdays, []int{1, 3, 5}) {
		t.Fatalf("fixed_time schedule mismatch: %+v", fixedRT.Config.Schedule)
	}
	// Empty project title falls back to sanitized basename only (never raw path).
	if fixedRT.Config.Project != "fallback-repo" {
		t.Fatalf("expected sanitized basename 'fallback-repo', got %q", fixedRT.Config.Project)
	}
	if fixedRT.Config.Model.FastMode == nil || *fixedRT.Config.Model.FastMode != false {
		t.Fatalf("expected FastMode = false on fixedRT, got %+v", fixedRT.Config.Model)
	}

	onceRT := byExtID["task-once"]
	if onceRT.Config.Schedule.Type != coreroutines.ScheduleOnce || onceRT.Config.Schedule.RunAt != "2026-12-25T12:00:00Z" || onceRT.Config.Enabled {
		t.Fatalf("once schedule mismatch: %+v", onceRT.Config)
	}

	whRT := byExtID["task-webhook"]
	if whRT.Config.Schedule.Type != coreroutines.ScheduleWebhook ||
		!whRT.Config.HasWebhookTrigger ||
		!whRT.Config.Schedule.HasSignature ||
		whRT.Config.Schedule.MaxDeliveryAgeMinutes != 15 {
		t.Fatalf("webhook schedule mismatch: %+v", whRT.Config)
	}
}

func TestCollectT3RoutinesRedactsAndFailsClosedOnSecrets(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	userdata := t.TempDir()
	dbPath := filepath.Join(userdata, t3DBFilename)

	// 1. Bounded PEM private key and single-quote secret in prompt/gate_script -> redacted cleanly.
	// 2. Unterminated heredoc secret in gate_script -> fails closed, omits routine, clears CompleteInventory.
	//nolint:gosec // G101: synthetic RSA PEM test fixture for redaction verification.
	pemBody := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA0123456789abcdefghij\n-----END RSA PRIVATE KEY-----" // pre-commit:allow-secret
	boundedSingleQuote := "API_KEY='0123456789abcdefghij\nline2secret0123456789'"
	unterminatedHeredoc := "SECRET_KEY=$(cat <<EOF\nunterminated-secret-body-0123456789abcdefghij\n"

	sqlScript := fullT3FixtureDDL + fmt.Sprintf(`
INSERT INTO scheduled_tasks (
  task_id, title, prompt, enabled, schedule_json, project_id,
  workspace_strategy_json, model_selection_json, gate_script
) VALUES
(
  'task-redacted', 'Redacted Routine',
  'Header line' || char(10) || '%s' || char(10) || 'Footer line' || char(10),
  1, '{"type":"interval","everyMs":60000}', '', '{}', '{}',
  'echo start' || char(10) || '%s' || char(10) || 'echo done' || char(10)
),
(
  'task-ambiguous', 'Ambiguous Secret Routine',
  'Normal prompt',
  1, '{"type":"interval","everyMs":60000}', '', '{}', '{}',
  '%s'
);
`, strings.ReplaceAll(pemBody, "'", "''"),
		strings.ReplaceAll(boundedSingleQuote, "'", "''"),
		strings.ReplaceAll(unterminatedHeredoc, "'", "''"))

	execFixtureSQL(t, sqlite3Bin, dbPath, sqlScript)

	snap, err := CollectT3Routines(context.Background(), T3CollectOptions{
		UserdataDir: userdata,
		Machine:     "dev-box",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectT3Routines: %v", err)
	}
	if snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory = false when an ambiguous secret routine is omitted fail-closed")
	}
	if len(snap.Routines) != 1 || snap.Routines[0].Config.ExternalID != "task-redacted" {
		t.Fatalf("expected only task-redacted to survive, got %+v", snap.Routines)
	}
	got := snap.Routines[0]
	if strings.Contains(got.Prompt, "PRIVATE KEY") || strings.Contains(got.Prompt, "MIIEow") {
		t.Fatalf("PEM key leaked into prompt: %q", got.Prompt)
	}
	if !strings.Contains(got.Prompt, secret.DefaultRedactedLineMarker) {
		t.Fatalf("expected redaction marker in prompt: %q", got.Prompt)
	}
	if strings.Contains(got.GateScript, "line2secret") || strings.Contains(got.GateScript, "0123456789abcdefghij") {
		t.Fatalf("single-quoted secret leaked into gate_script: %q", got.GateScript)
	}
	if !strings.Contains(got.GateScript, secret.DefaultRedactedLineMarker) {
		t.Fatalf("expected redaction marker in gate_script: %q", got.GateScript)
	}
}

func TestCollectT3RoutinesSymlinkDBAndSidecarRefusal(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	outside := t.TempDir()
	realDB := filepath.Join(outside, t3DBFilename)
	execFixtureSQL(t, sqlite3Bin, realDB, fullT3FixtureDDL)

	// 1. Symlinked statev2.sqlite refused.
	dir1 := t.TempDir()
	if err := os.Symlink(realDB, filepath.Join(dir1, t3DBFilename)); err != nil {
		t.Fatal(err)
	}
	if _, err := CollectT3Routines(context.Background(), T3CollectOptions{UserdataDir: dir1, SQLite3Bin: sqlite3Bin}); err == nil {
		t.Fatal("expected symlinked statev2.sqlite to be refused")
	}

	// 2. Symlinked -wal, -shm, and -journal sidecars each refused.
	dummyTarget := filepath.Join(outside, "dummy")
	if err := os.WriteFile(dummyTarget, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sidecar := range t3DBSidecars {
		t.Run("symlink_"+sidecar, func(t *testing.T) {
			dir := t.TempDir()
			dbCopy := filepath.Join(dir, t3DBFilename)
			execFixtureSQL(t, sqlite3Bin, dbCopy, fullT3FixtureDDL)
			if err := os.Symlink(dummyTarget, filepath.Join(dir, sidecar)); err != nil {
				t.Fatal(err)
			}
			if _, err := CollectT3Routines(context.Background(), T3CollectOptions{UserdataDir: dir, SQLite3Bin: sqlite3Bin}); err == nil {
				t.Fatalf("expected symlinked %s to be refused", sidecar)
			}
		})
	}
}

func TestCollectT3RoutinesLimit501ClearsCompleteInventory(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	userdata := t.TempDir()
	dbPath := filepath.Join(userdata, t3DBFilename)

	var b strings.Builder
	b.WriteString(fullT3FixtureDDL)
	b.WriteString("BEGIN TRANSACTION;\n")
	for i := range coreroutines.MaxRoutines + 5 {
		fmt.Fprintf(&b,
			"INSERT INTO scheduled_tasks (task_id, title, prompt, enabled, schedule_json, project_id, workspace_strategy_json, model_selection_json) VALUES ('task-%04d', 'Task %04d', 'Prompt %04d', 1, '{\"type\":\"interval\",\"everyMs\":60000}', '', '{}', '{}');\n",
			i, i, i,
		)
	}
	b.WriteString("COMMIT;\n")
	execFixtureSQL(t, sqlite3Bin, dbPath, b.String())

	snap, err := CollectT3Routines(context.Background(), T3CollectOptions{
		UserdataDir: userdata,
		Machine:     "dev-box",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectT3Routines: %v", err)
	}
	if snap.CompleteInventory {
		t.Fatal("expected CompleteInventory = false when rows exceed MaxRoutines (501+)")
	}
	if len(snap.Routines) != coreroutines.MaxRoutines {
		t.Fatalf("expected %d routines, got %d", coreroutines.MaxRoutines, len(snap.Routines))
	}
}

func TestCollectT3RoutinesMissingTableReturnsEmptyCleanly(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	userdata := t.TempDir()
	dbPath := filepath.Join(userdata, t3DBFilename)
	execFixtureSQL(t, sqlite3Bin, dbPath, `CREATE TABLE unrelated_table (id TEXT PRIMARY KEY);`)

	snap, err := CollectT3Routines(context.Background(), T3CollectOptions{
		UserdataDir: userdata,
		Machine:     "dev-box",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("expected clean empty snapshot for missing scheduled_tasks table, got err: %v", err)
	}
	if len(snap.Routines) != 0 {
		t.Fatalf("expected 0 routines, got %d", len(snap.Routines))
	}
	if snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory = false when scheduled_tasks table is absent")
	}
}

func TestCollectT3RoutinesUnsafePathsAndImmutableFallback(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)

	// Reject paths starting with '-' or 'file:' or containing NUL.
	for _, bad := range []string{"-weird-dir", "file:/tmp/db.sqlite", "bad\x00dir"} {
		if _, err := CollectT3Routines(context.Background(), T3CollectOptions{
			UserdataDir: bad,
			SQLite3Bin:  sqlite3Bin,
		}); err == nil {
			t.Fatalf("expected unsafe path %q to be refused", bad)
		}
	}

	// Verify immutable fallback works when all 3 sidecars are absent on a read-only DB in a read-only dir.
	roDir := t.TempDir()
	dbPath := filepath.Join(roDir, t3DBFilename)
	execFixtureSQL(t, sqlite3Bin, dbPath, fullT3FixtureDDL+`
INSERT INTO scheduled_tasks (
  task_id, title, prompt, enabled, schedule_json, project_id, workspace_strategy_json, model_selection_json
) VALUES (
  'task-ro', 'Readonly Task', 'Check logs.', 1, '{"type":"interval","everyMs":60000}', '', '{}', '{}'
);`)
	if err := os.Chmod(dbPath, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o500); err != nil { //nolint:gosec // G302: read+traverse directory permission for read-only test fixture
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if chErr := os.Chmod(roDir, 0o700); chErr != nil { //nolint:gosec // G302: restore test directory permissions for cleanup
			t.Errorf("restore dir perms: %v", chErr)
		}
		if chErr := os.Chmod(dbPath, 0o600); chErr != nil {
			t.Errorf("restore db perms: %v", chErr)
		}
	})

	snap, err := CollectT3Routines(context.Background(), T3CollectOptions{
		UserdataDir: roDir,
		Machine:     "ro-box",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectT3Routines on read-only dir: %v", err)
	}
	if !snap.CompleteInventory || len(snap.Routines) != 1 || snap.Routines[0].Config.ExternalID != "task-ro" {
		t.Fatalf("unexpected readonly snapshot: %+v", snap)
	}
}

func TestCollectT3RoutinesMetadataSecretsFailClosed(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	userdata := t.TempDir()
	dbPath := filepath.Join(userdata, t3DBFilename)

	// 1. Secret straddling the 256-char title truncation boundary (must be caught pre-truncation).
	straddlingToken := "ghp_0123456789abcdefghij0123456789abcd"
	straddlingTitle := strings.Repeat("a", 240) + " " + straddlingToken
	// 2. Control-character-split secret in title (must be caught post-sanitization).
	ctrlSplitTitle := "Prefix ghp_0123456789\x07abcdefghij0123456789abcd"
	// 3. Multiline PEM block in title, project title, created_by, schedule timezone, and model.
	//nolint:gosec // G101: synthetic RSA PEM test fixture for metadata secret rejection.
	pemBlock := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA0123456789abcdefghij\n-----END RSA PRIVATE KEY-----" // pre-commit:allow-secret

	escSQL := func(s string) string {
		return strings.ReplaceAll(s, "'", "''")
	}
	schedWithPEM, err := json.Marshal(map[string]any{
		"type":     "cron",
		"cron":     "0 9 * * *",
		"timezone": pemBlock,
	})
	if err != nil {
		t.Fatal(err)
	}
	modelWithPEM, err := json.Marshal(map[string]any{
		"provider": "google",
		"model":    pemBlock,
	})
	if err != nil {
		t.Fatal(err)
	}

	sqlScript := fullT3FixtureDDL + fmt.Sprintf(`
INSERT INTO projection_projects (project_id, title, workspace_root) VALUES
  ('proj-clean', 'Clean Repo', '/srv/repos/clean'),
  ('proj-pem', '%s', '/srv/repos/pem-repo');

INSERT INTO scheduled_tasks (
  task_id, title, prompt, enabled, schedule_json, project_id,
  workspace_strategy_json, model_selection_json, created_by
) VALUES
(
  'task-clean', 'Clean Routine', '# Clean\nAll good.\n', 1,
  '{"type":"interval","everyMs":60000}', 'proj-clean', '{}', '{}', 'user'
),
(
  'task-straddle', '%s', '# Clean\n', 1,
  '{"type":"interval","everyMs":60000}', 'proj-clean', '{}', '{}', 'user'
),
(
  'task-ctrl-split', '%s', '# Clean\n', 1,
  '{"type":"interval","everyMs":60000}', 'proj-clean', '{}', '{}', 'user'
),
(
  'task-title-pem', '%s', '# Clean\n', 1,
  '{"type":"interval","everyMs":60000}', 'proj-clean', '{}', '{}', 'user'
),
(
  'task-proj-pem', 'Routine With PEM Project', '# Clean\n', 1,
  '{"type":"interval","everyMs":60000}', 'proj-pem', '{}', '{}', 'user'
),
(
  'task-label-pem', 'Routine With PEM Label', '# Clean\n', 1,
  '{"type":"interval","everyMs":60000}', 'proj-clean', '{}', '{}', '%s'
),
(
  'task-sched-pem', 'Routine With PEM Schedule', '# Clean\n', 1,
  '%s', 'proj-clean', '{}', '{}', 'user'
),
(
  'task-model-pem', 'Routine With PEM Model', '# Clean\n', 1,
  '{"type":"interval","everyMs":60000}', 'proj-clean', '{}', '%s', 'user'
);
`,
		escSQL(pemBlock),
		escSQL(straddlingTitle),
		escSQL(ctrlSplitTitle),
		escSQL(pemBlock),
		escSQL(pemBlock),
		escSQL(string(schedWithPEM)),
		escSQL(string(modelWithPEM)),
	)

	execFixtureSQL(t, sqlite3Bin, dbPath, sqlScript)

	snap, err := CollectT3Routines(context.Background(), T3CollectOptions{
		UserdataDir: userdata,
		Machine:     "dev-box",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectT3Routines: %v", err)
	}
	if snap.CompleteInventory {
		t.Fatal("expected CompleteInventory = false when metadata-secret routines are omitted fail-closed")
	}
	if len(snap.Routines) != 1 || snap.Routines[0].Config.ExternalID != "task-clean" {
		t.Fatalf("expected only task-clean to survive, got %+v", snap.Routines)
	}
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	out := string(rawJSON)
	for _, forbidden := range []string{"ghp_", "BEGIN", "PRIVATE KEY", "MIIEow"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("secret fragment %q leaked into collected snapshot: %s", forbidden, out)
		}
	}
}

func TestCollectT3RoutinesImmutableFallbackAndSidecarBlocking(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dirImm := t.TempDir()
	dbImm := filepath.Join(dirImm, t3DBFilename)
	execFixtureSQL(t, sqlite3Bin, dbImm, fullT3FixtureDDL)

	// Fake sqlite3 script: fails on normal path open (simulating read-only dir / lock),
	// succeeds ONLY when invoked with an immutable=1 URI.
	fakeBin := filepath.Join(t.TempDir(), "fake-sqlite3.sh")
	script := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    *"immutable=1"*)
      printf '[{"ok":"immutable"}]\n'
      exit 0
      ;;
  esac
done
echo "database is locked" >&2
exit 1
`
	//nolint:gosec // G306: test-only executable wrapper script in t.TempDir().
	if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake sqlite3: %v", err)
	}

	root, err := safefs.OpenRootNoSymlinkAncestors(dirImm)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer closeQuiet(root)

	// Every regular sidecar (-wal, -shm, -journal) must block immutable=1 fallback.
	for _, sidecar := range t3DBSidecars {
		t.Run("blocks_"+sidecar, func(t *testing.T) {
			sidecarPath := filepath.Join(dirImm, sidecar)
			if err := os.WriteFile(sidecarPath, []byte("active-sidecar"), 0o600); err != nil {
				t.Fatalf("write %s: %v", sidecar, err)
			}
			defer func() {
				if rmErr := os.Remove(sidecarPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					t.Errorf("remove %s: %v", sidecar, rmErr)
				}
			}()

			if t3SidecarsAbsent(root) {
				t.Fatalf("expected t3SidecarsAbsent=false while %s exists", sidecar)
			}
			if _, qErr := queryT3SQLite(context.Background(), fakeBin, root, dbImm, "SELECT 1;", DefaultSQLiteTimeout); qErr == nil {
				t.Fatalf("expected queryT3SQLite to refuse immutable=1 fallback while %s exists", sidecar)
			}
		})
	}

	// With all three sidecars absent, immutable=1 fallback must succeed.
	if !t3SidecarsAbsent(root) {
		t.Fatal("expected t3SidecarsAbsent=true once all sidecars are absent")
	}
	rows, qErr := queryT3SQLite(context.Background(), fakeBin, root, dbImm, "SELECT 1;", DefaultSQLiteTimeout)
	if qErr != nil || len(rows) != 1 || mapStr(rows[0], "ok") != "immutable" {
		t.Fatalf("expected immutable=1 fallback to succeed when all sidecars are absent, got rows=%v err=%v", rows, qErr)
	}

	// Re-check before each pass: swapping in a symlinked sidecar must be refused with ErrSymlink.
	dummy := filepath.Join(t.TempDir(), "dummy")
	if err := os.WriteFile(dummy, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	symSidecar := filepath.Join(dirImm, t3DBFilename+"-wal")
	if err := os.Symlink(dummy, symSidecar); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rmErr := os.Remove(symSidecar); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			t.Errorf("remove symlink sidecar: %v", rmErr)
		}
	}()
	if _, qErr := queryT3SQLite(context.Background(), fakeBin, root, dbImm, "SELECT 1;", DefaultSQLiteTimeout); !errors.Is(qErr, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink on per-pass sidecar re-check, got %v", qErr)
	}
}
