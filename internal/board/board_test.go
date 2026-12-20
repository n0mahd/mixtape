//go:build unix

package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/crypto"
)

func TestSecretTokenRedactsAndRefusesSerialization(t *testing.T) {
	raw := "mxt_secret_canary_9988776655"
	tok := NewSecretToken(raw)

	if s := fmt.Sprint(tok); strings.Contains(s, raw) || s != "<redacted>" {
		t.Fatalf("String() leaked or mismatched: %q", s)
	}
	if gs := fmt.Sprintf("%#v", tok); strings.Contains(gs, raw) || !strings.Contains(gs, "<redacted>") {
		t.Fatalf("GoString() leaked or mismatched: %q", gs)
	}
	if _, err := json.Marshal(tok); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("MarshalJSON expected ErrSecretSerialization, got %v", err)
	}
	if _, err := tok.MarshalText(); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("MarshalText expected ErrSecretSerialization, got %v", err)
	}
	// Value inside a struct must also fail JSON marshaling.
	if _, err := json.Marshal(struct{ T SecretToken }{T: tok}); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("struct MarshalJSON expected ErrSecretSerialization, got %v", err)
	}
	if tok.Expose() != raw {
		t.Fatalf("Expose() mismatch")
	}
	tok.Zero()
	if tok.Expose() != "" || !tok.IsEmpty() {
		t.Fatalf("Zero() did not clear token")
	}
}

func TestReadProjectBoardAndEnvironmentIDAndAttachments(t *testing.T) {
	tmp := t.TempDir()

	// 1. Project board.md: parses, redacts secrets, honors Merged != Done, refuses symlinks & oversized.
	ws := filepath.Join(tmp, "repo")
	t3Dir := filepath.Join(ws, ".t3-project")
	if err := os.MkdirAll(t3Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	boardFile := filepath.Join(t3Dir, "board.md")
	const boardContent = "## Waiting on You\n" +
		"- **Rotate:** key ghp_1234567890abcdef1234567890abcdef [choices: Now | Later]\n\n" + // pre-commit:allow-secret
		"## Merged (Awaiting Live Deploy)\n" +
		"| ID | Task | PR / Commit | Notes |\n" +
		"|---|---|---|---|\n" +
		"| T-1 | Ship core | #135 | Awaiting deploy |\n"
	if err := os.WriteFile(boardFile, []byte(boardContent), 0o600); err != nil {
		t.Fatal(err)
	}

	parsed, ok := ReadProjectBoard(ws)
	if !ok {
		t.Fatal("expected ReadProjectBoard to succeed")
	}
	if len(parsed.WaitingOnYou) != 1 {
		t.Fatalf("expected 1 waiting item, got %d", len(parsed.WaitingOnYou))
	}
	if parsed.WaitingOnYou[0].Detail == nil || strings.Contains(*parsed.WaitingOnYou[0].Detail, "ghp_") {
		t.Fatalf("secret was not redacted: %+v", parsed.WaitingOnYou[0].Detail)
	}
	if len(parsed.Workstreams) != 1 || parsed.Workstreams[0].Phase != coreboard.WorkstreamMergedAwaitingDeploy {
		t.Fatalf("expected MergedAwaitingDeploy workstream, got %+v", parsed.Workstreams)
	}

	// Symlinked board.md refused.
	outside := filepath.Join(tmp, "outside.md")
	if err := os.WriteFile(outside, []byte("## Waiting on You\n- **Leak:** hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(boardFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, boardFile); err != nil {
		t.Fatal(err)
	}
	if _, okSym := ReadProjectBoard(ws); okSym {
		t.Fatal("expected symlinked board.md to be refused")
	}

	// Symlinked .t3-project dir refused.
	wsSym := filepath.Join(tmp, "repo-sym")
	realT3 := filepath.Join(tmp, "real-t3")
	if err := os.MkdirAll(wsSym, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realT3, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realT3, "board.md"), []byte("## Waiting on You\n- **Hi:** ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realT3, filepath.Join(wsSym, ".t3-project")); err != nil {
		t.Fatal(err)
	}
	if _, okDirSym := ReadProjectBoard(wsSym); okDirSym {
		t.Fatal("expected symlinked .t3-project to be refused")
	}

	// 2. environment-id: valid, bad IDs, symlinked file & dir.
	userdata := filepath.Join(tmp, "userdata")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(userdata, "environment-id")
	if err := os.WriteFile(envFile, []byte("  env-abc-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envID, ok := ReadEnvironmentID(userdata)
	if !ok || envID != "env-abc-123" {
		t.Fatalf("ReadEnvironmentID = (%q, %v)", envID, ok)
	}
	for _, bad := range []string{"-flag", "../escape", "has space", "a/b", ""} {
		if err := os.WriteFile(envFile, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, okBad := ReadEnvironmentID(userdata); okBad {
			t.Fatalf("expected bad env id %q to be rejected, got %q", bad, got)
		}
	}

	// 3. Attachments: allowlist, symlink refusal (incl trailing /), FIFO refusal, size cap.
	attDir := filepath.Join(userdata, "attachments")
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		t.Fatal(err)
	}
	htmlPath := filepath.Join(attDir, "att_01.html")
	if err := os.WriteFile(htmlPath, []byte("<h1>Preview</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, okRead := ReadAttachmentBytes(attDir, "att_01", "html"); !okRead || string(data) != "<h1>Preview</h1>" {
		t.Fatalf("ReadAttachmentBytes html = (%q, %v)", string(data), okRead)
	}
	if err := os.WriteFile(filepath.Join(attDir, "att_01.svg"), []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, okSVG := ReadAttachmentBytes(attDir, "att_01", "svg"); okSVG {
		t.Fatal("expected svg attachment to be rejected")
	}
	// Symlinked attachment dir with trailing slash must be rejected.
	linkDir := filepath.Join(tmp, "att-link")
	if err := os.Symlink(attDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, okLink := ReadAttachmentBytes(linkDir+"/", "att_01", "html"); okLink {
		t.Fatal("expected symlinked attachments dir with trailing slash to be refused")
	}
	// FIFO attachment must be refused without blocking.
	fifoPath := filepath.Join(attDir, "fifo_01.html")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, okFifo := ReadAttachmentBytes(attDir, "fifo_01", "html"); okFifo {
		t.Fatal("expected FIFO attachment to be refused")
	}
}

func TestReadT3SnapshotRefusesSymlinkFIFOAndLeadingDash(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Leading '-' path refused.
	if _, _, err := ReadT3Snapshot(ctx, "-bad-dir", "", DefaultSQLiteTimeout); err == nil {
		t.Fatal("expected leading '-' userdata dir to be rejected")
	}

	// Symlinked statev2.sqlite refused.
	ud := filepath.Join(tmp, "ud-sym")
	if err := os.MkdirAll(ud, 0o700); err != nil {
		t.Fatal(err)
	}
	realDB := filepath.Join(tmp, "real.sqlite")
	if err := os.WriteFile(realDB, []byte("not-empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDB, filepath.Join(ud, "statev2.sqlite")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadT3Snapshot(ctx, ud, "", DefaultSQLiteTimeout); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink error, got %v", err)
	}

	// FIFO at statev2.sqlite refused.
	udFifo := filepath.Join(tmp, "ud-fifo")
	if err := os.MkdirAll(udFifo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(udFifo, "statev2.sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadT3Snapshot(ctx, udFifo, "", DefaultSQLiteTimeout); err == nil {
		t.Fatal("expected FIFO statev2.sqlite to be refused")
	}

	// Missing DB returns (zero, false, nil) cleanly.
	udMissing := filepath.Join(tmp, "ud-missing")
	if err := os.MkdirAll(udMissing, 0o700); err != nil {
		t.Fatal(err)
	}
	_, found, err := ReadT3Snapshot(ctx, udMissing, "", DefaultSQLiteTimeout)
	if err != nil || found {
		t.Fatalf("expected (false, nil) for missing DB, got (%v, %v)", found, err)
	}
}

func TestCollectMachineBoardWithRealSQLite3(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}

	tmp := t.TempDir()
	userdata := filepath.Join(tmp, ".t3", "userdata")
	attDir := filepath.Join(userdata, "attachments")
	ws := filepath.Join(tmp, "projects", "mixtape")
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userdata, "environment-id"), []byte("env-local-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "att-preview-1.html"), []byte("<h1>Demo</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "img-1.png"), []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	boardMd := "## Waiting on You\n" +
		"- **Pick rollout window:** Ready to deploy? [choices: Now | Tomorrow]\n\n" +
		"## Merged (Awaiting Live Deploy)\n" +
		"| ID | Task | PR / Commit | Notes |\n" +
		"|---|---|---|---|\n" +
		"| T-99 | Go port | #200 | Waiting on live deploy |\n\n" +
		"## Done\n" +
		"| ID | Task | PR / Commit | Notes | Completed |\n" +
		"|---|---|---|---|---|\n" +
		"| T-98 | Prior step | #199 | Verified live | 2026-12-19 |\n"
	if err := os.WriteFile(filepath.Join(ws, ".t3-project", "board.md"), []byte(boardMd), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(userdata, "statev2.sqlite")
	schemaAndData := fmt.Sprintf(`
CREATE TABLE projection_projects (
  project_id TEXT PRIMARY KEY,
  title TEXT,
  workspace_root TEXT,
  updated_at TEXT,
  deleted_at TEXT,
  archived_at TEXT
);
CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT PRIMARY KEY,
  project_id TEXT,
  title TEXT,
  updated_at TEXT,
  deleted_at TEXT,
  archived_at TEXT,
  payload_json TEXT
);
CREATE TABLE orchestration_v2_projection_runs (
  run_id TEXT PRIMARY KEY,
  thread_id TEXT,
  status TEXT,
  ordinal INTEGER,
  completed_at TEXT
);
CREATE TABLE orchestration_v2_projection_subagents (
  subagent_id TEXT PRIMARY KEY,
  thread_id TEXT,
  status TEXT
);
CREATE TABLE orchestration_v2_projection_runtime_requests (
  runtime_request_id TEXT PRIMARY KEY,
  thread_id TEXT,
  kind TEXT,
  status TEXT,
  created_at TEXT,
  payload_json TEXT
);
CREATE TABLE orchestration_v2_projection_turn_items (
  turn_item_id TEXT PRIMARY KEY,
  thread_id TEXT,
  type TEXT,
  status TEXT,
  updated_at TEXT,
  payload_json TEXT
);
CREATE TABLE orchestration_v2_projection_messages (
  message_id TEXT PRIMARY KEY,
  thread_id TEXT,
  role TEXT,
  created_at TEXT,
  payload_json TEXT
);
CREATE TABLE workflow_runs (
  run_id TEXT PRIMARY KEY,
  title TEXT,
  status TEXT,
  detail TEXT,
  subject_key TEXT,
  input_json TEXT
);
CREATE TABLE workflow_waits (
  run_id TEXT,
  name TEXT,
  workflow TEXT,
  opened_at TEXT,
  deadline TEXT,
  signalled_at TEXT,
  request_json TEXT
);

INSERT INTO projection_projects VALUES ('proj-1', 'Mixtape', '%s', '2026-12-20T01:00:00.000Z', NULL, NULL);

-- Coordinator thread (active)
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-coord', 'proj-1', 'Mixtape Coordinator', '2026-12-20T01:30:00.000Z', NULL, NULL,
  '{"branch":"main","unsettledAt":"2026-12-20T01:20:00.000Z","pullRequests":[{"repository":"n0mahd/mixtape","number":200,"url":"https://github.com/n0mahd/mixtape/pull/200","snapshot":{"title":"Go port","state":"open","isDraft":true,"checksState":"passing"}}]}'
);
-- Completed unsettled thread with assistant question + image preview
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-question', 'proj-1', 'Design Question', '2026-12-20T01:25:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:24:00.000Z"}'
);
-- Thread with secret_request (secret value in prompt/command must NEVER leak)
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-secret', 'proj-1', 'Secret Thread', '2026-12-20T01:22:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:21:00.000Z"}'
);
-- Settled thread (must be filtered out)
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-settled', 'proj-1', 'Done Thread', '2026-12-20T01:00:00.000Z', NULL, NULL,
  '{"settledOverride":"settled","unsettledAt":"2026-12-20T01:10:00.000Z"}'
);
-- Snoozed thread (must be filtered out)
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-snoozed', 'proj-1', 'Snoozed Thread', '2026-12-20T01:00:00.000Z', NULL, NULL,
  '{"snoozedUntil":"9999-12-31T23:59:59.000Z","unsettledAt":"2026-12-20T01:10:00.000Z"}'
);

INSERT INTO orchestration_v2_projection_runs VALUES ('run-1', 'thr-coord', 'running', 1, NULL);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-2', 'thr-question', 'completed', 1, '2026-12-20T01:25:00.000Z');
INSERT INTO orchestration_v2_projection_runs VALUES ('run-3', 'thr-secret', 'waiting', 1, NULL);

INSERT INTO orchestration_v2_projection_subagents VALUES ('sub-1', 'thr-coord', 'running');
INSERT INTO orchestration_v2_projection_subagents VALUES ('sub-2', 'thr-coord', 'completed');

INSERT INTO orchestration_v2_projection_runtime_requests VALUES (
  'req-secret-1', 'thr-secret', 'secret', 'pending', '2026-12-20T01:22:00.000Z',
  '{"title":"API Key Needed","prompt":"SUPER_SECRET_PROMPT_DO_NOT_LEAK","command":"SUPER_SECRET_CMD","reason":"Needed for deploy"}'
);

INSERT INTO orchestration_v2_projection_turn_items VALUES (
  'ti-html-1', 'thr-coord', 'dynamic_tool', 'completed', '2026-12-20T01:29:00.000Z',
  '{"toolName":"t3-code.html_render","output":"{\"htmlRender\":{\"attachmentId\":\"att-preview-1\",\"title\":\"Architecture Chart\",\"height\":480}}"}'
);

INSERT INTO orchestration_v2_projection_messages VALUES (
  'msg-q1', 'thr-question', 'assistant', '2026-12-20T01:25:00.000Z',
  '{"text":"I prepared both layouts. Which option should I ship?\n\n- **Option A**: Compact rail\n- **Option B**: Full drawer","attachments":[{"type":"image","id":"img-1","mimeType":"image/png","name":"Mockup"}]}'
);

INSERT INTO workflow_runs VALUES ('wf-run-1', 'Release Gate', 'waiting', 'Awaiting sign-off', 'thr-coord', '{"threadId":"thr-coord"}');
INSERT INTO workflow_waits VALUES ('wf-run-1', 'confirm_release', 'release', '2026-12-20T01:28:00.000Z', NULL, NULL, '{"question":"Approve v2 release?","choices":["Approve","Hold"]}');
`, strings.ReplaceAll(ws, "'", "''"))

	ctx := context.Background()
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	initCmd := exec.CommandContext(ctx, sqlite3Bin, dbPath)
	initCmd.Stdin = strings.NewReader(schemaAndData)
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 seed failed: %v: %s", err, string(out))
	}

	fixedNow := time.Date(2026, 12, 20, 1, 35, 0, 0, time.UTC)
	cfg := CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox-1",
		MachineName:   "Dev Box 1",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
		Now:           func() time.Time { return fixedNow },
	}
	report, err := CollectMachineBoard(ctx, cfg)
	if err != nil {
		t.Fatalf("CollectMachineBoard failed: %v", err)
	}

	if report.EnvironmentID == nil || *report.EnvironmentID != "env-local-1" {
		t.Fatalf("unexpected environment_id: %v", report.EnvironmentID)
	}
	if len(report.Projects) != 1 || !report.Projects[0].HasBoardMd {
		t.Fatalf("unexpected projects: %+v", report.Projects)
	}
	// Settled and snoozed threads must be excluded (only 3 active/unsettled threads).
	if len(report.Threads) != 3 {
		t.Fatalf("expected 3 threads, got %d: %+v", len(report.Threads), report.Threads)
	}

	// Verify serialized JSON never leaks secret prompt/command.
	rawJSON, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "SUPER_SECRET_PROMPT_DO_NOT_LEAK") ||
		strings.Contains(string(rawJSON), "SUPER_SECRET_CMD") {
		t.Fatalf("secret request fields leaked into report JSON: %s", string(rawJSON))
	}

	// Verify Merged != Done from board.md.
	if len(report.Workstreams) != 1 || report.Workstreams[0].Phase != coreboard.WorkstreamMergedAwaitingDeploy {
		t.Fatalf("unexpected workstreams: %+v", report.Workstreams)
	}
	if len(report.RecentDone) != 1 || report.RecentDone[0].ID != "T-98" {
		t.Fatalf("unexpected recent_done: %+v", report.RecentDone)
	}

	// Verify priority ordering in WaitingOnYou:
	// SecretRequest (95) > WorkflowWait (70) > BoardMdWaiting (50) > AssistantQuestion (30).
	if len(report.WaitingOnYou) != 4 {
		t.Fatalf("expected 4 waiting items, got %d: %+v", len(report.WaitingOnYou), report.WaitingOnYou)
	}
	gotKinds := []coreboard.BlockerKind{
		report.WaitingOnYou[0].Kind,
		report.WaitingOnYou[1].Kind,
		report.WaitingOnYou[2].Kind,
		report.WaitingOnYou[3].Kind,
	}
	wantKinds := []coreboard.BlockerKind{
		coreboard.BlockerSecretRequest,
		coreboard.BlockerWorkflowWait,
		coreboard.BlockerBoardMdWaiting,
		coreboard.BlockerAssistantQuestion,
	}
	for i := range wantKinds {
		if gotKinds[i] != wantKinds[i] {
			t.Fatalf("waiting[%d] kind = %q, want %q (all=%v)", i, gotKinds[i], wantKinds[i], gotKinds)
		}
	}
	if report.WaitingOnYou[0].CanReplyViaCLI {
		t.Fatal("secret_request must never be CanReplyViaCLI")
	}

	// Verify previews attached to coordinator (html_render) and question thread (image).
	var sawHTML, sawImg bool
	for _, th := range report.Threads {
		for _, p := range th.Previews {
			if p.AttachmentID == "att-preview-1" && p.Kind == coreboard.PreviewHTMLRender {
				sawHTML = true
			}
			if p.AttachmentID == "img-1" && p.Kind == coreboard.PreviewImage {
				sawImg = true
			}
		}
	}
	if !sawHTML || !sawImg {
		t.Fatalf("expected both html_render (%v) and image (%v) previews", sawHTML, sawImg)
	}
}

func TestExecuteBoardActionAllowlistStdinTimeoutAndRedaction(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. Validation fails BEFORE spawning anything.
	badAction := coreboard.Action{Value: coreboard.ActionReplyThread{ThreadID: "-bad-flag", Message: "hi"}}
	_, err := ExecuteBoardAction(ctx, ActionRunnerConfig{Home: tmp, T3Bin: "/nonexistent/t3"}, "a1", badAction)
	var actErr *ActionError
	if !errors.As(err, &actErr) || actErr.Kind != ActionErrValidation {
		t.Fatalf("expected ActionErrValidation, got %v", err)
	}

	// 2. Fake t3 binary that records argv and stdin, and echoes a secret in stdout to test redaction.
	argvLog := filepath.Join(tmp, "argv.txt")
	stdinLog := filepath.Join(tmp, "stdin.txt")
	fakeT3 := filepath.Join(tmp, "fake-t3")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\ncat > %q\nprintf '{\"message\":\"sent ok token=ghp_1234567890abcdef1234567890abcdef\"}\\n'\n", argvLog, stdinLog) // pre-commit:allow-secret
	//nolint:gosec // G306: test helper executable script inside t.TempDir().
	if writeErr := os.WriteFile(fakeT3, []byte(script), 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}

	cfg := ActionRunnerConfig{
		Home:    tmp,
		T3Bin:   fakeT3,
		BaseDir: "/tmp/t3-base",
		Timeout: 5 * time.Second,
	}
	replyAction := coreboard.Action{Value: coreboard.ActionReplyThread{
		ThreadID: "thr-123",
		Message:  "--not-a-flag hello world",
	}}
	res, err := ExecuteBoardAction(ctx, cfg, "act-1", replyAction)
	if err != nil {
		t.Fatalf("ExecuteBoardAction failed: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK result, got %+v", res)
	}
	if strings.Contains(res.Message, "ghp_") {
		t.Fatalf("expected secret in t3 output to be redacted, got %q", res.Message)
	}

	//nolint:gosec // G304: test reads temp file inside t.TempDir().
	gotArgv, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	wantArgv := "thread\nsend\n--base-dir=/tmp/t3-base\n--json\nthr-123\n-\n"
	if string(gotArgv) != wantArgv {
		t.Fatalf("argv mismatch:\ngot:\n%s\nwant:\n%s", string(gotArgv), wantArgv)
	}
	//nolint:gosec // G304: test reads temp file inside t.TempDir().
	gotStdin, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotStdin) != "--not-a-flag hello world" {
		t.Fatalf("stdin mismatch: %q", string(gotStdin))
	}

	// 3. Leading '-' in reason uses --reason=... and SignalWorkflow uses `--`.
	reason := "-leading-dash"
	args, _, hasStdin := BuildT3CommandSpec(coreboard.Action{
		Value: coreboard.ActionCancelWorkflow{RunID: "run-1", Reason: &reason},
	}, "")
	if hasStdin || !strings.Contains(strings.Join(args, " "), "--reason=-leading-dash") {
		t.Fatalf("unexpected cancel args: %v", args)
	}
	sigArgs, _, _ := BuildT3CommandSpec(coreboard.Action{
		Value: coreboard.ActionSignalWorkflow{RunID: "run-1", WaitName: "w1", ValueJSON: "-1"},
	}, "")
	if len(sigArgs) < 2 || sigArgs[len(sigArgs)-2] != "--" || sigArgs[len(sigArgs)-1] != "-1" {
		t.Fatalf("expected '-- -1' in signal args, got %v", sigArgs)
	}

	// 4. Timeout terminates slow t3 script cleanly.
	slowT3 := filepath.Join(tmp, "slow-t3")
	//nolint:gosec // G306: test helper executable script inside t.TempDir().
	if writeErr := os.WriteFile(slowT3, []byte("#!/bin/sh\nsleep 5\n"), 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}
	slowCfg := ActionRunnerConfig{Home: tmp, T3Bin: slowT3, Timeout: 80 * time.Millisecond}
	slowRes, err := ExecuteBoardAction(ctx, slowCfg, "act-timeout", coreboard.Action{
		Value: coreboard.ActionResumeWorkflow{RunID: "run-9"},
	})
	if err != nil {
		t.Fatalf("expected timeout result without error, got %v", err)
	}
	if slowRes.OK || !strings.Contains(slowRes.Message, "timed out") {
		t.Fatalf("expected timeout failure result, got %+v", slowRes)
	}
}

func TestSyncOnceFailClosedRemoteActionsGateAndHubRoundTrip(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}

	ctx := context.Background()
	tmp := t.TempDir()
	userdata := filepath.Join(tmp, ".t3", "userdata")
	attDir := filepath.Join(userdata, "attachments")
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "att-1.html"), []byte("<p>hi</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Create empty valid sqlite DB.
	dbPath := filepath.Join(userdata, "statev2.sqlite")
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	initCmd := exec.CommandContext(ctx, sqlite3Bin, dbPath, "CREATE TABLE t(x INT);")
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("init sqlite db failed: %v: %s", err, string(out))
	}

	// Fake t3 script that writes a marker file if executed.
	marker := filepath.Join(tmp, "t3-executed")
	fakeT3 := filepath.Join(tmp, "fake-t3")
	script := fmt.Sprintf("#!/bin/sh\ntouch %q\necho '{\"message\":\"replied\"}'\n", marker)
	//nolint:gosec // G306: test helper executable script inside t.TempDir().
	if writeErr := os.WriteFile(fakeT3, []byte(script), 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}

	var mu sync.Mutex
	var uploadedPreviews []string
	var actionResults []coreboard.ActionResult
	reportCount := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-machine-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/board/report":
			reportCount++
			resp := coreboard.ReportResponse{
				Changed:         true,
				MissingPreviews: []string{"att-1.html"},
				Actions: []coreboard.ActionRequest{{
					ID:              "act-remote-1",
					TargetMachineID: "devbox",
					Action: coreboard.Action{Value: coreboard.ActionReplyThread{
						ThreadID: "thr-1",
						Message:  "Proceed!",
					}},
					CreatedAt: 100,
					ExpiresAt: 400,
				}},
			}
			// Only send action on first push of each test cycle.
			if reportCount%2 == 0 {
				resp.Actions = nil
				resp.MissingPreviews = nil
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(resp); err != nil {
				t.Errorf("encode response: %v", err)
			}
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/board/previews/"):
			if _, err := io.ReadAll(r.Body); err != nil {
				t.Errorf("read preview: %v", err)
			}
			uploadedPreviews = append(uploadedPreviews, strings.TrimPrefix(r.URL.Path, "/api/board/previews/"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/board/actions/"):
			var res coreboard.ActionResult
			if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
				t.Errorf("decode action result: %v", err)
			}
			actionResults = append(actionResults, res)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewHubClient(srv.URL, NewSecretToken("test-machine-token"), srv.Client())
	colCfg := CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
	}
	runCfg := ActionRunnerConfig{Home: tmp, T3Bin: fakeT3, Timeout: 5 * time.Second}

	// 1. Fail-closed: RemoteActionsEnabled == false MUST NEVER execute returned actions!
	var state1 SyncState
	out1, err := SyncOnce(ctx, SyncConfig{RemoteActionsEnabled: false}, client, &state1, colCfg, runCfg, true)
	if err != nil {
		t.Fatalf("SyncOnce (disabled) failed: %v", err)
	}
	if out1.Kind != SyncSynced || out1.ActionsExecuted != 0 || out1.PreviewsUploaded != 1 {
		t.Fatalf("unexpected outcome (disabled): %+v", out1)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("FAIL-CLOSED VIOLATION: t3 action executed while RemoteActionsEnabled == false")
	}

	// 2. Unchanged content without force skips upload.
	outUnchanged, err := SyncOnce(ctx, SyncConfig{RemoteActionsEnabled: false}, client, &state1, colCfg, runCfg, false)
	if err != nil || outUnchanged.Kind != SyncUnchanged {
		t.Fatalf("expected SyncUnchanged, got (%+v, %v)", outUnchanged, err)
	}

	// 3. Opt-in: RemoteActionsEnabled == true executes action and reports result.
	mu.Lock()
	reportCount = 0
	mu.Unlock()
	var state2 SyncState
	out2, err := SyncOnce(ctx, SyncConfig{RemoteActionsEnabled: true}, client, &state2, colCfg, runCfg, true)
	if err != nil {
		t.Fatalf("SyncOnce (enabled) failed: %v", err)
	}
	if out2.Kind != SyncSynced || out2.ActionsExecuted != 1 {
		t.Fatalf("unexpected outcome (enabled): %+v", out2)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("expected fake t3 to run when opted in: %v", statErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(actionResults) != 1 || !actionResults[0].OK || actionResults[0].ID != "act-remote-1" {
		t.Fatalf("unexpected action results: %+v", actionResults)
	}
	if len(uploadedPreviews) < 2 {
		t.Fatalf("expected preview uploads, got %v", uploadedPreviews)
	}
}

func TestSyncStateBackoffAndWalStampSymlinkRefusal(t *testing.T) {
	var state SyncState
	t0 := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)

	if state.BackoffDuration() != 0 || state.InBackoffAt(t0) {
		t.Fatal("initial state must have zero backoff")
	}
	wantSecs := []int64{10, 30, 60, 300, 300}
	cur := t0
	for i, want := range wantSecs {
		state.RecordAttempt(cur, false)
		if got := state.BackoffDuration(); got != time.Duration(want)*time.Second {
			t.Fatalf("err #%d backoff = %v, want %ds", i+1, got, want)
		}
		if !state.InBackoffAt(cur.Add(time.Duration(want-1) * time.Second)) {
			t.Fatalf("err #%d should still be in backoff", i+1)
		}
		if state.InBackoffAt(cur.Add(time.Duration(want) * time.Second)) {
			t.Fatalf("err #%d should exit backoff at boundary", i+1)
		}
		cur = cur.Add(time.Duration(want) * time.Second)
	}
	state.RecordAttempt(cur, true)
	if state.ConsecutiveErrors != 0 || state.BackoffDuration() != 0 {
		t.Fatal("success must reset backoff")
	}

	// WalStamp refuses symlinked DB and symlinked dir.
	tmp := t.TempDir()
	realDB := filepath.Join(tmp, "outside.sqlite")
	if err := os.WriteFile(realDB, []byte("sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	ud := filepath.Join(tmp, "ud")
	if err := os.MkdirAll(ud, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDB, filepath.Join(ud, "statev2.sqlite")); err != nil {
		t.Fatal(err)
	}
	if ReadWalStamp(ud).HasT3DB() {
		t.Fatal("WalStamp must ignore symlinked statev2.sqlite")
	}
}

func TestClientSettingsAndReplyToThread(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "client.toml")
	initial := "# Keep this comment\nhub = \"https://hub.example.ts.net\"\ntoken = \"tok_123\"\nmachine = \"devbox\"\n\n[t3]\noverlay = true\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	s0, err := ReadClientSettings(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if s0.Hub != "https://hub.example.ts.net" || s0.Machine != "devbox" || s0.BoardRemoteActions {
		t.Fatalf("unexpected initial settings: %+v", s0)
	}
	if s0.Token.Expose() != "tok_123" {
		t.Fatalf("token mismatch")
	}

	if enabled, errUp := UpdateBoardRemoteActions(cfgPath, true); errUp != nil || !enabled {
		t.Fatalf("UpdateBoardRemoteActions(true) = (%v, %v)", enabled, errUp)
	}
	//nolint:gosec // G304: test reads temp file inside t.TempDir().
	updated, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "# Keep this comment") || !strings.Contains(string(updated), "[t3]\noverlay = true") {
		t.Fatalf("comments or sections lost:\n%s", string(updated))
	}
	s1, err := ReadClientSettings(cfgPath)
	if err != nil || !s1.BoardRemoteActions {
		t.Fatalf("expected BoardRemoteActions=true, got (%+v, %v)", s1, err)
	}

	// Test ReplyToThread resolution via mock AdminTransport.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/board":
			snap := coreboard.AdminSnapshot{
				Machines: []coreboard.MachineSummary{{MachineID: "devbox", MachineName: "Devbox"}},
				Reports: []coreboard.MachineReport{{
					SchemaVersion: coreboard.SchemaVersion,
					MachineID:     "devbox",
					MachineName:   "Devbox",
					Threads:       []coreboard.Thread{{ThreadID: "thr-abc", ProjectID: "p1"}},
				}},
			}
			if encErr := json.NewEncoder(w).Encode(snap); encErr != nil {
				t.Errorf("encode snap: %v", encErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/board/action":
			var req coreboard.ActionEnqueueRequest
			if decErr := json.NewDecoder(r.Body).Decode(&req); decErr != nil {
				http.Error(w, decErr.Error(), http.StatusBadRequest)
				return
			}
			if encErr := json.NewEncoder(w).Encode(coreboard.ActionEnqueueResponse{
				OK:              true,
				ID:              "act-queued-1",
				TargetMachineID: req.TargetMachineID,
				ExpiresAt:       999,
			}); encErr != nil {
				t.Errorf("encode action resp: %v", encErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	admin := NewHubClient(srv.URL, NewSecretToken("cli-tok"), srv.Client())
	resp, err := ReplyToThread(context.Background(), admin, "thr-abc", "Ship it", "")
	if err != nil {
		t.Fatalf("ReplyToThread failed: %v", err)
	}
	if !resp.OK || resp.TargetMachineID != "devbox" || resp.ID != "act-queued-1" {
		t.Fatalf("unexpected ReplyToThread response: %+v", resp)
	}
}
