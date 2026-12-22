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
			if encErr := json.NewEncoder(w).Encode(resp); encErr != nil {
				t.Errorf("encode response: %v", encErr)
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

func TestCollectMultiTurnContextsPreviewsAndSyncUpload(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(attDir, "att-coord.html"), []byte("<h1>Chart</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "img-early.png"), []byte("PNG-EARLY"), 0o600); err != nil {
		t.Fatal(err)
	}
	boardMd := "## Waiting on You\n" +
		"- **Approve deploy:** Coordinator waiting on rollout sign-off [choices: Ship | Hold]\n"
	if err := os.WriteFile(filepath.Join(ws, ".t3-project", "board.md"), []byte(boardMd), 0o600); err != nil {
		t.Fatal(err)
	}

	earlyBody := strings.Repeat("a", 16*1024)
	newestTrimBody := strings.Repeat("b", 24*1024) + " Newest reply must remain intact."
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

INSERT INTO projection_projects VALUES ('proj-1', 'Mixtape', '%s', '2026-12-20T01:00:00.000Z', NULL, NULL);
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-coord', 'proj-1', 'Mixtape Coordinator', '2026-12-20T01:30:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:20:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-trim', 'proj-1', 'Large Thread', '2026-12-20T01:25:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:20:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-1', 'thr-coord', 'completed', 1, '2026-12-20T01:30:00.000Z');
INSERT INTO orchestration_v2_projection_runs VALUES ('run-2', 'thr-trim', 'completed', 1, '2026-12-20T01:25:00.000Z');
INSERT INTO orchestration_v2_projection_turn_items VALUES (
  'ti-1', 'thr-coord', 'dynamic_tool', 'completed', '2026-12-20T01:29:00.000Z',
  '{"toolName":"t3-code.html_render","output":"{\"htmlRender\":{\"attachmentId\":\"att-coord\",\"title\":\"Chart\",\"height\":320}}"}'
);

-- Coordinator multi-turn: earlier assistant message has image, streaming message must be excluded, secret redacted.
INSERT INTO orchestration_v2_projection_messages VALUES (
  'm1', 'thr-coord', 'user', '2026-12-20T01:01:00.000Z',
  '{"text":"Build the chart"}'
);
INSERT INTO orchestration_v2_projection_messages VALUES (
  'm2', 'thr-coord', 'assistant', '2026-12-20T01:02:00.000Z',
  '{"text":"Attached early mockup with key ghp_1234567890abcdef1234567890abcdef","attachments":[{"type":"image","id":"img-early","mimeType":"image/png","name":"Early Mockup"}]}'
);
INSERT INTO orchestration_v2_projection_messages VALUES (
  'm3', 'thr-coord', 'assistant', '2026-12-20T01:03:00.000Z',
  '{"text":"Final status update ready for review."}'
);
INSERT INTO orchestration_v2_projection_messages VALUES (
  'm4', 'thr-coord', 'assistant', '2026-12-20T01:04:00.000Z',
  '{"text":"Partial streaming token...","streaming":true}'
);

-- Large thread exceeding 128 KiB total (7 earlier 16 KiB turns + 24 KiB newest turn = 136 KiB):
-- oldest turns dropped, newest assistant reply preserved.
INSERT INTO orchestration_v2_projection_messages VALUES ('t1', 'thr-trim', 'user', '2026-12-20T01:01:00.000Z', '{"text":"%s"}');
INSERT INTO orchestration_v2_projection_messages VALUES ('t2', 'thr-trim', 'assistant', '2026-12-20T01:02:00.000Z', '{"text":"%s"}');
INSERT INTO orchestration_v2_projection_messages VALUES ('t3', 'thr-trim', 'user', '2026-12-20T01:03:00.000Z', '{"text":"%s"}');
INSERT INTO orchestration_v2_projection_messages VALUES ('t4', 'thr-trim', 'assistant', '2026-12-20T01:04:00.000Z', '{"text":"%s"}');
INSERT INTO orchestration_v2_projection_messages VALUES ('t5', 'thr-trim', 'user', '2026-12-20T01:05:00.000Z', '{"text":"%s"}');
INSERT INTO orchestration_v2_projection_messages VALUES ('t6', 'thr-trim', 'assistant', '2026-12-20T01:06:00.000Z', '{"text":"%s"}');
INSERT INTO orchestration_v2_projection_messages VALUES ('t7', 'thr-trim', 'user', '2026-12-20T01:07:00.000Z', '{"text":"%s"}');
INSERT INTO orchestration_v2_projection_messages VALUES ('t8', 'thr-trim', 'assistant', '2026-12-20T01:08:00.000Z', '{"text":"%s"}');
`, strings.ReplaceAll(ws, "'", "''"), earlyBody, earlyBody, earlyBody, earlyBody, earlyBody, earlyBody, earlyBody, newestTrimBody) // pre-commit:allow-secret

	ctx := context.Background()
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	initCmd := exec.CommandContext(ctx, sqlite3Bin, dbPath)
	initCmd.Stdin = strings.NewReader(schemaAndData)
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 seed failed: %v: %s", err, string(out))
	}

	colCfg := CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
	}
	collected, err := CollectMachineBoardWithContexts(ctx, colCfg)
	if err != nil {
		t.Fatalf("CollectMachineBoardWithContexts: %v", err)
	}

	// Verify coordinator thread context (chronological, streaming excluded, secret redacted, multi-message image preview).
	var coordThread, trimThread *coreboard.Thread
	for i := range collected.Report.Threads {
		switch collected.Report.Threads[i].ThreadID {
		case "thr-coord":
			coordThread = &collected.Report.Threads[i]
		case "thr-trim":
			trimThread = &collected.Report.Threads[i]
		}
	}
	if coordThread == nil || coordThread.ContextRef == nil {
		t.Fatalf("expected thr-coord with ContextRef, got %+v", coordThread)
	}
	coordBlob := collected.Contexts[coordThread.ContextRef.SHA256]
	var coordCtx coreboard.ThreadContext
	if decErr := json.Unmarshal(coordBlob, &coordCtx); decErr != nil {
		t.Fatalf("decode coord context: %v", decErr)
	}
	if len(coordCtx.Messages) != 3 {
		t.Fatalf("expected 3 non-streaming messages, got %d: %+v", len(coordCtx.Messages), coordCtx.Messages)
	}
	if coordCtx.Messages[0].ID != "m1" || coordCtx.Messages[1].ID != "m2" || coordCtx.Messages[2].ID != "m3" {
		t.Fatalf("expected chronological order [m1,m2,m3], got %+v", coordCtx.Messages)
	}
	if strings.Contains(coordCtx.Messages[1].Text, "ghp_") {
		t.Fatalf("expected secret in m2 to be redacted: %q", coordCtx.Messages[1].Text)
	}

	// Earlier assistant message's image + html_render both present on thread AND propagated to board_md_waiting need.
	var sawHTML, sawEarlyImg bool
	for _, p := range coordThread.Previews {
		if p.AttachmentID == "att-coord" {
			sawHTML = true
		}
		if p.AttachmentID == "img-early" {
			sawEarlyImg = true
		}
	}
	if !sawHTML || !sawEarlyImg {
		t.Fatalf("expected both html_render (%v) and earlier message image (%v) in previews: %+v", sawHTML, sawEarlyImg, coordThread.Previews)
	}

	if len(collected.Report.WaitingOnYou) != 1 {
		t.Fatalf("expected 1 board_md_waiting need, got %+v", collected.Report.WaitingOnYou)
	}
	need := collected.Report.WaitingOnYou[0]
	if need.ContextRef == nil || need.ContextRef.SHA256 != coordThread.ContextRef.SHA256 {
		t.Fatalf("board_md_waiting did not inherit coordinator ContextRef: %+v", need.ContextRef)
	}
	if len(need.Previews) != 2 {
		t.Fatalf("board_md_waiting did not inherit coordinator Previews: %+v", need.Previews)
	}

	// Verify trimmed large thread dropped oldest turns, kept newest reply, and stayed <= 128 KiB.
	if trimThread == nil || trimThread.ContextRef == nil {
		t.Fatalf("expected thr-trim with ContextRef")
	}
	trimBlob := collected.Contexts[trimThread.ContextRef.SHA256]
	if len(trimBlob) > coreboard.MaxThreadContextBytes {
		t.Fatalf("trimBlob exceeded 128 KiB: %d", len(trimBlob))
	}
	var trimCtx coreboard.ThreadContext
	if decErr := json.Unmarshal(trimBlob, &trimCtx); decErr != nil {
		t.Fatalf("decode trim context: %v", decErr)
	}
	if !trimCtx.Truncated || trimCtx.Messages[len(trimCtx.Messages)-1].ID != "t8" {
		t.Fatalf("expected truncated context preserving newest turn t8, got %+v", trimCtx)
	}

	// Verify SyncOnce uploads MissingContexts & MissingPreviews ONLY when requested.
	var mu sync.Mutex
	var uploadedContexts []string
	var uploadedPreviews []string
	wantMissing := true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/board/report":
			resp := coreboard.ReportResponse{Changed: true}
			if wantMissing {
				resp.MissingPreviews = []string{"att-coord.html", "img-early.png"}
				resp.MissingContexts = []string{coordThread.ContextRef.SHA256}
			}
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(resp); encErr != nil {
				t.Errorf("encode response: %v", encErr)
			}
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/board/previews/"):
			uploadedPreviews = append(uploadedPreviews, strings.TrimPrefix(r.URL.Path, "/api/board/previews/"))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/board/contexts/"):
			uploadedContexts = append(uploadedContexts, strings.TrimPrefix(r.URL.Path, "/api/board/contexts/"))
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewHubClient(srv.URL, NewSecretToken("tok"), srv.Client())
	var st SyncState
	out1, err := SyncOnce(ctx, SyncConfig{}, client, &st, colCfg, ActionRunnerConfig{Home: tmp}, true)
	if err != nil {
		t.Fatalf("SyncOnce #1: %v", err)
	}
	if out1.PreviewsUploaded != 2 || out1.ContextsUploaded != 1 {
		t.Fatalf("SyncOnce #1 unexpected counts: %+v", out1)
	}
	if len(uploadedContexts) != 1 || uploadedContexts[0] != coordThread.ContextRef.SHA256 {
		t.Fatalf("uploadedContexts = %v", uploadedContexts)
	}

	// Second sync when hub asks for nothing: 0 uploads.
	mu.Lock()
	wantMissing = false
	mu.Unlock()
	out2, err := SyncOnce(ctx, SyncConfig{}, client, &st, colCfg, ActionRunnerConfig{Home: tmp}, true)
	if err != nil {
		t.Fatalf("SyncOnce #2: %v", err)
	}
	if out2.PreviewsUploaded != 0 || out2.ContextsUploaded != 0 {
		t.Fatalf("SyncOnce #2 expected 0 uploads, got %+v", out2)
	}
}

func TestThreadMessagesIsolationBoundsPriorityAndImageOnlyTurns(t *testing.T) {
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
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "img-only.png"), []byte("PNG-ONLY"), 0o600); err != nil {
		t.Fatal(err)
	}

	var sqlBuf strings.Builder
	fmt.Fprintf(&sqlBuf, `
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
CREATE TABLE orchestration_v2_projection_messages (
  message_id TEXT PRIMARY KEY,
  thread_id TEXT,
  role TEXT,
  created_at TEXT,
  payload_json TEXT
);
INSERT INTO projection_projects VALUES ('proj-1', 'Mixtape', '%s', '2026-12-20T01:00:00.000Z', NULL, NULL);
`, strings.ReplaceAll(ws, "'", "''"))

	// Seed 26 active threads without unsettledAt (newer updated_at), PLUS 1 older explicitly unsettled thread.
	// Unsettled thread must be prioritized into the maxContextThreads (24) window ahead of newer non-unsettled threads.
	for i := 1; i <= maxContextThreads+2; i++ {
		tid := fmt.Sprintf("thr-idle-%02d", i)
		updated := fmt.Sprintf("2026-12-20T02:%02d:00.000Z", i)
		fmt.Fprintf(&sqlBuf,
			"INSERT INTO orchestration_v2_projection_threads VALUES ('%s', 'proj-1', 'Idle %d', '%s', NULL, NULL, '{}');\n"+
				"INSERT INTO orchestration_v2_projection_messages VALUES ('m-%s', '%s', 'assistant', '%s', '{\"text\":\"idle reply %d\"}');\n",
			tid, i, updated, tid, tid, updated, i,
		)
	}
	// Older unsettled thread with:
	// - m1: earlier text turn > 16 KiB (must be capped at 16 KiB in SQL) + oversized attachments (> 16 KiB, must be NULLed)
	// - m2: image-only turn with empty text (must be collected for previews, omitted from ThreadContext.Messages, not counted in TotalTurns)
	// - m3: newest text turn > 16 KiB (must keep up to 48 KiB)
	hugeAttachments := fmt.Sprintf(`[{"type":"image","id":"img-huge","mimeType":"image/png","name":"%s"}]`, strings.Repeat("x", maxContextAttachmentsJSONBytes+256))
	earlierLong := strings.Repeat("e", 24*1024)
	newestLong := strings.Repeat("n", 30*1024)
	fmt.Fprintf(&sqlBuf, `
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-unsettled-old', 'proj-1', 'Old Unsettled', '2026-12-20T00:10:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T00:09:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_messages VALUES (
  'u1', 'thr-unsettled-old', 'user', '2026-12-20T00:01:00.000Z',
  '{"text":"%s","attachments":%s}'
);
INSERT INTO orchestration_v2_projection_messages VALUES (
  'u2', 'thr-unsettled-old', 'assistant', '2026-12-20T00:02:00.000Z',
  '{"text":"","attachments":[{"type":"image","id":"img-only","mimeType":"image/png","name":"Image Only"}]}'
);
INSERT INTO orchestration_v2_projection_messages VALUES (
  'u3', 'thr-unsettled-old', 'assistant', '2026-12-20T00:03:00.000Z',
  '{"text":"%s"}'
);
`, earlierLong, hugeAttachments, newestLong)

	dbPath := filepath.Join(userdata, "statev2.sqlite")
	ctx := context.Background()
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	initCmd := exec.CommandContext(ctx, sqlite3Bin, dbPath)
	initCmd.Stdin = strings.NewReader(sqlBuf.String())
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 seed failed: %v: %s", err, string(out))
	}

	// 1. Verify priority, bounds, and image-only turn handling in ReadT3Snapshot + CollectMachineBoardWithContexts.
	snap, found, err := ReadT3Snapshot(ctx, userdata, sqlite3Bin, DefaultSQLiteTimeout)
	if err != nil || !found {
		t.Fatalf("ReadT3Snapshot = (%v, %v)", found, err)
	}
	queriedThreads := make(map[string]bool)
	var u1, u2, u3 *RawThreadMessage
	for i := range snap.ThreadMessages {
		m := &snap.ThreadMessages[i]
		queriedThreads[m.ThreadID] = true
		switch m.MessageID {
		case "u1":
			u1 = m
		case "u2":
			u2 = m
		case "u3":
			u3 = m
		}
	}
	if len(queriedThreads) != maxContextThreads {
		t.Fatalf("expected %d context threads, got %d", maxContextThreads, len(queriedThreads))
	}
	if !queriedThreads["thr-unsettled-old"] {
		t.Fatalf("expected unsettled thread thr-unsettled-old to be prioritized into context window")
	}
	if u1 == nil || u2 == nil || u3 == nil {
		t.Fatalf("expected u1, u2, u3 in ThreadMessages, got u1=%v u2=%v u3=%v", u1 != nil, u2 != nil, u3 != nil)
	}
	if len(u1.Text) != maxEarlierContextMessageBytes {
		t.Fatalf("expected earlier turn u1 capped at %d bytes, got %d", maxEarlierContextMessageBytes, len(u1.Text))
	}
	if u1.AttachmentsJSON != nil {
		t.Fatalf("expected oversized attachments_json (> %d bytes) to be NULLed, got len=%d", maxContextAttachmentsJSONBytes, len(*u1.AttachmentsJSON))
	}
	if len(u3.Text) != len(newestLong) {
		t.Fatalf("expected newest turn u3 to preserve %d bytes (up to 48 KiB), got %d", len(newestLong), len(u3.Text))
	}
	if u1.TotalTurns != 2 || u2.TotalTurns != 2 || u3.TotalTurns != 2 {
		t.Fatalf("expected TotalTurns=2 (text turns only), got u1=%d u2=%d u3=%d", u1.TotalTurns, u2.TotalTurns, u3.TotalTurns)
	}

	collected, err := CollectMachineBoardWithContexts(ctx, CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
	})
	if err != nil {
		t.Fatalf("CollectMachineBoardWithContexts: %v", err)
	}
	var unsettledThread *coreboard.Thread
	for i := range collected.Report.Threads {
		if collected.Report.Threads[i].ThreadID == "thr-unsettled-old" {
			unsettledThread = &collected.Report.Threads[i]
			break
		}
	}
	if unsettledThread == nil || unsettledThread.ContextRef == nil {
		t.Fatalf("expected thr-unsettled-old with ContextRef, got %+v", unsettledThread)
	}
	var sawImgOnly bool
	for _, p := range unsettledThread.Previews {
		if p.AttachmentID == "img-only" && p.Kind == coreboard.PreviewImage {
			sawImgOnly = true
		}
	}
	if !sawImgOnly {
		t.Fatalf("expected image-only earlier turn attachment img-only in previews: %+v", unsettledThread.Previews)
	}
	var tc coreboard.ThreadContext
	if decErr := json.Unmarshal(collected.Contexts[unsettledThread.ContextRef.SHA256], &tc); decErr != nil {
		t.Fatalf("decode thread context: %v", decErr)
	}
	if len(tc.Messages) != 2 || tc.Messages[0].ID != "u1" || tc.Messages[1].ID != "u3" {
		t.Fatalf("expected only text turns [u1, u3] in ThreadContext, got %+v", tc.Messages)
	}
	if tc.TotalTurns != 2 || tc.Truncated {
		t.Fatalf("expected TotalTurns=2 and Truncated=false, got TotalTurns=%d Truncated=%v", tc.TotalTurns, tc.Truncated)
	}

	// 2. Verify clean degradation when the isolated thread_message query errors or exceeds MaxSQLiteStdoutBytes.
	for _, tcMode := range []struct {
		name   string
		branch string
	}{
		{
			name:   "query_error",
			branch: `echo "simulated thread_message error" >&2; exit 1`,
		},
		{
			name:   "stdout_overflow",
			branch: `dd if=/dev/zero bs=1048576 count=9 2>/dev/null | tr '\0' 'a'`,
		},
	} {
		t.Run(tcMode.name, func(t *testing.T) {
			wrapper := filepath.Join(tmp, "sqlite3-"+tcMode.name)
			script := fmt.Sprintf("#!/bin/sh\n"+
				"sql=\"$(cat)\"\n"+
				"case \"$sql\" in\n"+
				"  *\"'thread_message'\"*)\n"+
				"    %s\n"+
				"    ;;\n"+
				"  *)\n"+
				"    printf '%%s' \"$sql\" | exec %q \"$@\"\n"+
				"    ;;\n"+
				"esac\n", tcMode.branch, sqlite3Bin)
			//nolint:gosec // G306: test helper executable script inside t.TempDir().
			if writeErr := os.WriteFile(wrapper, []byte(script), 0o700); writeErr != nil {
				t.Fatal(writeErr)
			}
			degraded, ok, readErr := ReadT3Snapshot(ctx, userdata, wrapper, DefaultSQLiteTimeout)
			if readErr != nil || !ok {
				t.Fatalf("expected clean degradation without error, got found=%v err=%v", ok, readErr)
			}
			if len(degraded.Projects) != 1 || len(degraded.Threads) != maxContextThreads+3 {
				t.Fatalf("expected valid core projects/threads, got projects=%d threads=%d", len(degraded.Projects), len(degraded.Threads))
			}
			if len(degraded.ThreadMessages) != 0 {
				t.Fatalf("expected empty ThreadMessages on degradation, got %d", len(degraded.ThreadMessages))
			}
		})
	}
}

const testCoordSchemaSQL = `
PRAGMA journal_mode=WAL;
CREATE TABLE IF NOT EXISTS tasks (
    id TEXT PRIMARY KEY,
    workstream TEXT NOT NULL,
    title TEXT NOT NULL,
    details TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('queued','working','ready','waiting','merged','done','canceled')),
    stage TEXT NOT NULL DEFAULT 'queued',
    kind TEXT NOT NULL DEFAULT 'assigned' CHECK (kind IN ('assigned','subtask','gap')),
    pool TEXT NOT NULL DEFAULT '',
    owner TEXT NOT NULL DEFAULT '',
    owned_paths TEXT NOT NULL DEFAULT '',
    branch TEXT NOT NULL DEFAULT '',
    pr_url TEXT NOT NULL DEFAULT '',
    thread_ref TEXT NOT NULL DEFAULT '',
    blocked_by TEXT NOT NULL DEFAULT '',
    requires_deploy INTEGER NOT NULL DEFAULT 0 CHECK (requires_deploy IN (0, 1)),
    verification TEXT NOT NULL DEFAULT '',
    deployed_at TEXT,
    cancel_reason TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    completed_at TEXT,
    CHECK (NOT (status = 'done' AND requires_deploy = 1 AND (deployed_at IS NULL OR trim(deployed_at) = ''))),
    CHECK (NOT (status = 'canceled' AND trim(cancel_reason) = ''))
);
`

func TestReadProjectCoordDBAndFallbackAndCollect(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}

	ctx := context.Background()
	tmp := t.TempDir()

	// 1. Real WAL-mode coord.db with all 6 statuses + canceled + secrets.
	wsCoord := filepath.Join(tmp, "proj-coord")
	coordDir := filepath.Join(wsCoord, ".t3-project")
	if err := os.MkdirAll(coordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Stale board.md that should NOT be preferred when coord.db is valid.
	if err := os.WriteFile(filepath.Join(coordDir, "board.md"), []byte("## Waiting on You\n- **Stale:** from markdown\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	coordDB := filepath.Join(coordDir, "coord.db")
	seedCoordSQL := testCoordSchemaSQL + `
INSERT INTO tasks VALUES (
  'T-1', 'Board', 'Approve release window [choices: Now | Tomorrow]',
  'Needs owner decision [choices: Skip] token ghp_1234567890abcdef1234567890abcdef',
  'waiting', 'sign-off', 'assigned', '', '', '', '', '', '', '', 0, '', NULL, '',
  '2026-12-20T01:00:00Z', '2026-12-20T01:10:00Z', NULL
);
INSERT INTO tasks VALUES (
  'T-2', 'Board', 'Coord DB collector',
  'Active implementation',
  'working', 'building', 'assigned', '', 'worker-2', 'internal/board/',
  'feat/t139a', 'https://github.com/n0mahd/mixtape/pull/220', 'thr-coord-2', '',
  0, '', NULL, '',
  '2026-12-20T01:00:00Z', '2026-12-20T01:09:00Z', NULL
);
INSERT INTO tasks VALUES (
  'T-2b', 'Board', 'Owner fallback & PR in details',
  'Tracking #225 with API_KEY=supersecretvalue9999999999',
  'working', 'working', 'assigned', '', 'worker-2b', 'internal/core/board/',
  'feat/t139b', '', '', '',
  0, '', NULL, '',
  '2026-12-20T01:00:00Z', '2026-12-20T01:08:00Z', NULL
);
INSERT INTO tasks VALUES (
  'T-3', 'Hub', 'Hook proposal mode',
  'Ready for final review',
  'ready', 'awaiting review', 'assigned', '', 'worker-3', 'internal/web/',
  'fix/t138', 'https://github.com/n0mahd/mixtape/pull/215', '', '',
  0, 'go test + playwright PNGs', NULL, '',
  '2026-12-20T01:00:00Z', '2026-12-20T01:07:00Z', NULL
);
INSERT INTO tasks VALUES (
  'T-4', 'Desktop', 'Local-first UI',
  'Roll out to hub',
  'merged', 'deploy & verify live', 'assigned', '', 'worker-4', 'desktop/',
  'feat/t136', 'https://github.com/n0mahd/mixtape/pull/213', '', '',
  1, 'desktop e2e green', NULL, '',
  '2026-12-20T01:00:00Z', '2026-12-20T01:06:00Z', NULL
);
INSERT INTO tasks VALUES (
  'T-5', 'Board', 'UI polish follow-up',
  '',
  'queued', 'queued', 'subtask', 'frontend', '', 'internal/webviews/',
  '', '', '', 'T-2',
  0, '', NULL, '',
  '2026-12-20T01:00:00Z', '2026-12-20T01:05:00Z', NULL
);
INSERT INTO tasks VALUES (
  'T-6', 'Desktop', 'Dual-origin IPC',
  '',
  'done', 'live', 'assigned', '', 'worker-6', 'desktop/',
  'feat/t136c', 'https://github.com/n0mahd/mixtape/pull/212', '', '',
  1, 'check.sh green', '2026-12-20T01:00:00Z', '',
  '2026-12-19T12:00:00Z', '2026-12-20T01:00:00Z', '2026-12-20T01:00:00Z'
);
INSERT INTO tasks VALUES (
  'T-7', 'Docs', 'Architecture doc update',
  '',
  'done', 'complete', 'assigned', '', 'worker-7', 'docs/',
  'docs/t136e', 'https://github.com/n0mahd/mixtape/pull/214', '', '',
  0, 'docs build check green', NULL, '',
  '2026-12-19T12:00:00Z', '2026-12-20T02:00:00Z', '2026-12-20T02:00:00Z'
);
INSERT INTO tasks VALUES (
  'T-99', 'Legacy', 'Canceled experiment',
  'Should never appear',
  'canceled', 'canceled', 'assigned', '', '', '',
  '', '', '', '',
  0, '', NULL, 'Superseded by T-2',
  '2026-12-18T00:00:00Z', '2026-12-18T01:00:00Z', NULL
);
`
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	seedCmd := exec.CommandContext(ctx, sqlite3Bin, coordDB)
	seedCmd.Stdin = strings.NewReader(seedCoordSQL)
	if out, err := seedCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed coord.db failed: %v: %s", err, string(out))
	}

	parsed, ok := ReadProjectCoordDB(ctx, wsCoord, sqlite3Bin, DefaultSQLiteTimeout)
	if !ok {
		t.Fatal("expected ReadProjectCoordDB to succeed")
	}

	// Waiting: T-1 with choices from title & details, secret scrubbed.
	if len(parsed.WaitingOnYou) != 1 {
		t.Fatalf("expected 1 waiting item, got %+v", parsed.WaitingOnYou)
	}
	w0 := parsed.WaitingOnYou[0]
	if w0.Headline != "Approve release window" {
		t.Fatalf("waiting headline = %q", w0.Headline)
	}
	if len(w0.Choices) != 3 || w0.Choices[0] != "Now" || w0.Choices[1] != "Tomorrow" || w0.Choices[2] != "Skip" {
		t.Fatalf("waiting choices = %+v", w0.Choices)
	}
	if w0.Detail == nil || strings.Contains(*w0.Detail, "ghp_") || !strings.Contains(*w0.Detail, "sign-off") {
		t.Fatalf("waiting detail mismatch or secret leak: %v", w0.Detail)
	}

	// Workstreams: T-2 (working), T-2b (working), T-3 (ready), T-4 (merged), T-5 (queued). T-99 (canceled) excluded!
	if len(parsed.Workstreams) != 5 {
		t.Fatalf("expected 5 workstreams, got %d: %+v", len(parsed.Workstreams), parsed.Workstreams)
	}
	byID := make(map[string]coreboard.Workstream, len(parsed.Workstreams))
	for _, ws := range parsed.Workstreams {
		byID[ws.ID] = ws
		if ws.ID == "T-99" {
			t.Fatal("canceled task T-99 must be excluded")
		}
	}
	if ws := byID["T-2"]; ws.Phase != coreboard.WorkstreamWorking ||
		ws.ThreadRef == nil || *ws.ThreadRef != "thr-coord-2" ||
		ws.PRNumber == nil || *ws.PRNumber != 220 ||
		ws.PRURL == nil || *ws.PRURL != "https://github.com/n0mahd/mixtape/pull/220" ||
		ws.OwnedPaths == nil || *ws.OwnedPaths != "internal/board/" ||
		ws.Branch == nil || *ws.Branch != "feat/t139a" {
		t.Fatalf("T-2 working mismatch: %+v", ws)
	}
	if ws := byID["T-2b"]; ws.Phase != coreboard.WorkstreamWorking ||
		ws.ThreadRef == nil || *ws.ThreadRef != "worker-2b" ||
		ws.PRNumber == nil || *ws.PRNumber != 225 ||
		ws.Notes == nil || strings.Contains(*ws.Notes, "supersecretvalue") {
		t.Fatalf("T-2b working mismatch or secret leak: %+v", ws)
	}
	if ws := byID["T-3"]; ws.Phase != coreboard.WorkstreamReadyForReview ||
		ws.PRNumber == nil || *ws.PRNumber != 215 ||
		ws.Verification == nil || *ws.Verification != "go test + playwright PNGs" ||
		ws.ReviewStatus == nil || *ws.ReviewStatus != "awaiting review" {
		t.Fatalf("T-3 ready mismatch: %+v", ws)
	}
	if ws := byID["T-4"]; ws.Phase != coreboard.WorkstreamMergedAwaitingDeploy || ws.Phase.IsDone() ||
		ws.PRNumber == nil || *ws.PRNumber != 213 ||
		ws.Verification == nil || *ws.Verification != "desktop e2e green" ||
		ws.Notes == nil || !strings.Contains(*ws.Notes, "deploy & verify live") {
		t.Fatalf("T-4 merged mismatch: %+v", ws)
	}
	if ws := byID["T-5"]; ws.Phase != coreboard.WorkstreamBlocked ||
		ws.OwnedPaths == nil || *ws.OwnedPaths != "internal/webviews/" ||
		ws.Notes == nil || !strings.Contains(*ws.Notes, "Blocked by: T-2") || !strings.Contains(*ws.Notes, "subtask (frontend)") {
		t.Fatalf("T-5 queued mismatch: %+v", ws)
	}

	// RecentDone: T-7 (2026-12-20T02:00:00Z) before T-6 (2026-12-20T01:00:00Z); T-4 (merged) & T-99 (canceled) excluded.
	if len(parsed.RecentDone) != 2 {
		t.Fatalf("expected 2 recent_done items, got %d: %+v", len(parsed.RecentDone), parsed.RecentDone)
	}
	if parsed.RecentDone[0].ID != "T-7" || parsed.RecentDone[1].ID != "T-6" {
		t.Fatalf("expected T-7 then T-6 ordered by completed_at DESC, got %+v", parsed.RecentDone)
	}
	if parsed.RecentDone[0].Notes == nil || !strings.Contains(*parsed.RecentDone[0].Notes, "Deploy: N/A") ||
		parsed.RecentDone[0].PRNumber == nil || *parsed.RecentDone[0].PRNumber != 214 {
		t.Fatalf("T-7 done mismatch: %+v", parsed.RecentDone[0])
	}
	if parsed.RecentDone[1].Notes == nil || !strings.Contains(*parsed.RecentDone[1].Notes, "Live (2026-12-20T01:00)") ||
		parsed.RecentDone[1].CompletedAt == nil || *parsed.RecentDone[1].CompletedAt != "2026-12-20T01:00:00Z" {
		t.Fatalf("T-6 done mismatch: %+v", parsed.RecentDone[1])
	}

	// 2. Symlink refusal on .t3-project and coord.db, empty DB, and leading '-'.
	wsSymDir := filepath.Join(tmp, "proj-sym-dir")
	if err := os.MkdirAll(wsSymDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(coordDir, filepath.Join(wsSymDir, ".t3-project")); err != nil {
		t.Fatal(err)
	}
	if _, okSym := ReadProjectCoordDB(ctx, wsSymDir, sqlite3Bin, DefaultSQLiteTimeout); okSym {
		t.Fatal("expected symlinked .t3-project dir to be refused")
	}

	wsSymFile := filepath.Join(tmp, "proj-sym-file")
	if err := os.MkdirAll(filepath.Join(wsSymFile, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(coordDB, filepath.Join(wsSymFile, ".t3-project", "coord.db")); err != nil {
		t.Fatal(err)
	}
	if _, okSymFile := ReadProjectCoordDB(ctx, wsSymFile, sqlite3Bin, DefaultSQLiteTimeout); okSymFile {
		t.Fatal("expected symlinked coord.db to be refused")
	}

	wsEmpty := filepath.Join(tmp, "proj-empty-db")
	if err := os.MkdirAll(filepath.Join(wsEmpty, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsEmpty, ".t3-project", "coord.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, okEmpty := ReadProjectCoordDB(ctx, wsEmpty, sqlite3Bin, DefaultSQLiteTimeout); okEmpty {
		t.Fatal("expected empty 0-byte coord.db to return false")
	}

	if _, okDash := ReadProjectCoordDB(ctx, "-bad-workspace", sqlite3Bin, DefaultSQLiteTimeout); okDash {
		t.Fatal("expected leading '-' workspaceRoot to be refused")
	}

	// 3. Fallback projects: missing coord.db, corrupt coord.db, and coord.db missing tasks table.
	wsAbsent := filepath.Join(tmp, "proj-absent")
	if err := os.MkdirAll(filepath.Join(wsAbsent, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsAbsent, ".t3-project", "board.md"),
		[]byte("## Working\n| ID | Task | Owned Paths | Branch | Delegate / Thread | Notes |\n|---|---|---|---|---|---|\n| L-1 | Legacy task | pkg/ | main | thr-l1 | From absent fallback |\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	wsCorrupt := filepath.Join(tmp, "proj-corrupt")
	if err := os.MkdirAll(filepath.Join(wsCorrupt, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsCorrupt, ".t3-project", "coord.db"), []byte("not-a-sqlite-database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsCorrupt, ".t3-project", "board.md"),
		[]byte("## Working\n| ID | Task | Owned Paths | Branch | Delegate / Thread | Notes |\n|---|---|---|---|---|---|\n| C-1 | Corrupt fallback | pkg/ | main | thr-c1 | From corrupt fallback |\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	wsNoTable := filepath.Join(tmp, "proj-notable")
	if err := os.MkdirAll(filepath.Join(wsNoTable, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	noTableCmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(wsNoTable, ".t3-project", "coord.db"))
	noTableCmd.Stdin = strings.NewReader("CREATE TABLE other_table (id TEXT PRIMARY KEY); INSERT INTO other_table VALUES ('x');\n")
	if out, err := noTableCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed notable db failed: %v: %s", err, string(out))
	}
	if err := os.WriteFile(filepath.Join(wsNoTable, ".t3-project", "board.md"),
		[]byte("## Working\n| ID | Task | Owned Paths | Branch | Delegate / Thread | Notes |\n|---|---|---|---|---|---|\n| N-1 | Missing table fallback | pkg/ | main | thr-n1 | From missing table fallback |\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. End-to-end CollectMachineBoardWithContexts picking up coord.db + all 3 fallbacks.
	userdata := filepath.Join(tmp, ".t3", "userdata")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	stateDB := filepath.Join(userdata, "statev2.sqlite")
	stateSQL := fmt.Sprintf(`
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
INSERT INTO projection_projects VALUES ('p-coord', 'CoordProj', '%s', '2026-12-20T04:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('p-absent', 'AbsentProj', '%s', '2026-12-20T03:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('p-corrupt', 'CorruptProj', '%s', '2026-12-20T02:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('p-notable', 'NoTableProj', '%s', '2026-12-20T01:00:00Z', NULL, NULL);
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-p-coord', 'p-coord', 'CoordProj — Coordinator', '2026-12-20T04:00:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-p-absent', 'p-absent', 'AbsentProj — Coordinator', '2026-12-20T03:00:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-p-corrupt', 'p-corrupt', 'CorruptProj — Coordinator', '2026-12-20T02:00:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-p-notable', 'p-notable', 'NoTableProj — Coordinator', '2026-12-20T01:00:00Z', NULL, NULL, '{}');
`,
		strings.ReplaceAll(wsCoord, "'", "''"),
		strings.ReplaceAll(wsAbsent, "'", "''"),
		strings.ReplaceAll(wsCorrupt, "'", "''"),
		strings.ReplaceAll(wsNoTable, "'", "''"),
	)
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	stateCmd := exec.CommandContext(ctx, sqlite3Bin, stateDB)
	stateCmd.Stdin = strings.NewReader(stateSQL)
	if out, err := stateCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed statev2.sqlite failed: %v: %s", err, string(out))
	}

	collected, err := CollectMachineBoardWithContexts(ctx, CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
	})
	if err != nil {
		t.Fatalf("CollectMachineBoardWithContexts failed: %v", err)
	}
	if len(collected.Report.Projects) != 4 {
		t.Fatalf("expected 4 projects, got %d", len(collected.Report.Projects))
	}
	for _, p := range collected.Report.Projects {
		if !p.HasBoardMd {
			t.Fatalf("expected HasBoardMd=true for project %s", p.ProjectID)
		}
	}
	if len(collected.ProjectRoots) != 4 {
		t.Fatalf("expected 4 tracked ProjectRoots, got %+v", collected.ProjectRoots)
	}
	// Verify coord.db took precedence over stale board.md for p-coord, and all 3 fallbacks worked.
	wsIDs := make(map[string]coreboard.WorkstreamPhase)
	for _, ws := range collected.Report.Workstreams {
		wsIDs[ws.ID] = ws.Phase
	}
	for _, want := range []struct {
		id    string
		phase coreboard.WorkstreamPhase
	}{
		{"T-2", coreboard.WorkstreamWorking},
		{"T-3", coreboard.WorkstreamReadyForReview},
		{"T-4", coreboard.WorkstreamMergedAwaitingDeploy},
		{"T-5", coreboard.WorkstreamBlocked},
		{"L-1", coreboard.WorkstreamWorking},
		{"C-1", coreboard.WorkstreamWorking},
		{"N-1", coreboard.WorkstreamWorking},
	} {
		if got, exists := wsIDs[want.id]; !exists || got != want.phase {
			t.Fatalf("workstream %s = (%q, %v), want %q", want.id, got, exists, want.phase)
		}
	}
	if len(collected.Report.WaitingOnYou) != 1 || collected.Report.WaitingOnYou[0].Headline != "Approve release window" {
		t.Fatalf("expected coord.db waiting item (not stale board.md), got %+v", collected.Report.WaitingOnYou)
	}

	// 5. Verify cheap stat fingerprint in sync.go detects coord.db / board.md updates and ignores symlinks.
	fp1 := ReadProjectBoardsStamp(collected.ProjectRoots)
	fp2 := ReadProjectBoardsStamp(collected.ProjectRoots)
	if fp1 != fp2 {
		t.Fatal("ReadProjectBoardsStamp should be deterministic when unchanged")
	}
	if writeErr := os.WriteFile(filepath.Join(wsAbsent, ".t3-project", "board.md"), []byte("## Waiting on You\n- **Updated:** now\n"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	fp3 := ReadProjectBoardsStamp(collected.ProjectRoots)
	if fp3 == fp1 {
		t.Fatal("ReadProjectBoardsStamp failed to detect board.md change")
	}
	// Symlinked .t3-project directory must not be followed by ReadProjectBoardsStamp.
	fpSym1 := ReadProjectBoardsStamp([]string{wsSymDir})
	if writeErr := os.WriteFile(filepath.Join(coordDir, "board.md"), []byte("mutated via target"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	fpSym2 := ReadProjectBoardsStamp([]string{wsSymDir})
	if fpSym1 != fpSym2 {
		t.Fatal("ReadProjectBoardsStamp followed symlinked .t3-project directory")
	}

	// Symlinked workspaceRoot itself must not be followed by ReadProjectBoardsStamp.
	wsSymRoot := filepath.Join(tmp, "proj-sym-root")
	if symErr := os.Symlink(wsCoord, wsSymRoot); symErr != nil {
		t.Fatal(symErr)
	}
	fpRoot1 := ReadProjectBoardsStamp([]string{wsSymRoot})
	if writeErr := os.WriteFile(filepath.Join(coordDir, "board.md"), []byte("mutated via root target"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	fpRoot2 := ReadProjectBoardsStamp([]string{wsSymRoot})
	if fpRoot1 != fpRoot2 {
		t.Fatal("ReadProjectBoardsStamp followed symlinked workspaceRoot")
	}

	// 6. Symlinked coord.db-wal and coord.db-shm sidecars must be refused before invoking sqlite3.
	wsSymSidecar := filepath.Join(tmp, "proj-sym-sidecar")
	sidecarDir := filepath.Join(wsSymSidecar, ".t3-project")
	if mkErr := os.MkdirAll(sidecarDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	sidecarSeed := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(sidecarDir, "coord.db"))
	sidecarSeed.Stdin = strings.NewReader(seedCoordSQL + "\nPRAGMA wal_checkpoint(TRUNCATE);\n")
	if out, seedErr := sidecarSeed.CombinedOutput(); seedErr != nil {
		t.Fatalf("seed sidecar coord.db failed: %v: %s", seedErr, string(out))
	}
	sidecarTarget := filepath.Join(tmp, "sidecar-target.bin")
	if writeErr := os.WriteFile(sidecarTarget, []byte("dummy"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	walLink := filepath.Join(sidecarDir, "coord.db-wal")
	if rmErr := os.Remove(walLink); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		t.Fatal(rmErr)
	}
	if symErr := os.Symlink(sidecarTarget, walLink); symErr != nil {
		t.Fatal(symErr)
	}
	if _, okWal := ReadProjectCoordDB(ctx, wsSymSidecar, sqlite3Bin, DefaultSQLiteTimeout); okWal {
		t.Fatal("expected symlinked coord.db-wal to be refused")
	}
	if rmErr := os.Remove(walLink); rmErr != nil {
		t.Fatal(rmErr)
	}
	shmLink := filepath.Join(sidecarDir, "coord.db-shm")
	if rmErr := os.Remove(shmLink); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		t.Fatal(rmErr)
	}
	if symErr := os.Symlink(sidecarTarget, shmLink); symErr != nil {
		t.Fatal(symErr)
	}
	if _, okShm := ReadProjectCoordDB(ctx, wsSymSidecar, sqlite3Bin, DefaultSQLiteTimeout); okShm {
		t.Fatal("expected symlinked coord.db-shm to be refused")
	}
	if rmErr := os.Remove(shmLink); rmErr != nil {
		t.Fatal(rmErr)
	}
	if _, okClean := ReadProjectCoordDB(ctx, wsSymSidecar, sqlite3Bin, DefaultSQLiteTimeout); !okClean {
		t.Fatal("expected valid coord.db without symlinked sidecars to succeed")
	}

	// 7. Multi-megabyte details & verification cells + >128 waiting rows must succeed,
	// truncate cleanly under MaxSQLiteStdoutBytes, and not starve workstreams.
	wsBig := filepath.Join(tmp, "proj-big-cells")
	bigDir := filepath.Join(wsBig, ".t3-project")
	if mkErr := os.MkdirAll(bigDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	bigDB := filepath.Join(bigDir, "coord.db")
	var bigSQL strings.Builder
	bigSQL.WriteString(`
PRAGMA journal_mode=WAL;
CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  workstream TEXT,
  title TEXT,
  details TEXT,
  status TEXT,
  stage TEXT,
  kind TEXT,
  pool TEXT,
  owner TEXT,
  owned_paths TEXT,
  branch TEXT,
  pr_url TEXT,
  thread_ref TEXT,
  blocked_by TEXT,
  requires_deploy INTEGER,
  verification TEXT,
  deployed_at TEXT,
  cancel_reason TEXT,
  created_at TEXT,
  updated_at TEXT,
  completed_at TEXT
);
INSERT INTO tasks VALUES (
  'T-BIG', 'Board', 'Huge cell task',
  'prefix-detail-' || replace(hex(zeroblob(3000000)), '00', 'A'),
  'ready', 'awaiting review', 'assigned', '', 'worker-big', 'internal/board/',
  'feat/big', 'https://github.com/n0mahd/mixtape/pull/999', 'thr-big', '',
  0, 'prefix-verify-' || replace(hex(zeroblob(3000000)), '00', 'B'), NULL, '',
  '2026-12-20T01:00:00Z', '2026-12-20T05:00:00Z', NULL
);
`)
	for i := range coreboard.MaxNeeds + 12 {
		fmt.Fprintf(&bigSQL,
			"INSERT INTO tasks VALUES ('W-%03d', 'Ops', 'Waiting item %d', 'detail %d', 'waiting', 'waiting', 'assigned', '', '', '', '', '', '', '', 0, '', NULL, '', '2026-12-20T01:00:00Z', '2026-12-20T04:00:%02dZ', NULL);\n",
			i, i, i, i%60,
		)
	}
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	bigCmd := exec.CommandContext(ctx, sqlite3Bin, bigDB)
	bigCmd.Stdin = strings.NewReader(bigSQL.String())
	if out, seedErr := bigCmd.CombinedOutput(); seedErr != nil {
		t.Fatalf("seed big coord.db failed: %v: %s", seedErr, string(out))
	}

	bigParsed, okBig := ReadProjectCoordDB(ctx, wsBig, sqlite3Bin, DefaultSQLiteTimeout)
	if !okBig {
		t.Fatal("expected ReadProjectCoordDB to succeed on multi-megabyte cells")
	}
	if len(bigParsed.WaitingOnYou) != coreboard.MaxNeeds {
		t.Fatalf("expected %d waiting items, got %d", coreboard.MaxNeeds, len(bigParsed.WaitingOnYou))
	}
	if len(bigParsed.Workstreams) != 1 || bigParsed.Workstreams[0].ID != "T-BIG" {
		t.Fatalf("expected T-BIG workstream not to be starved by >%d waiting rows, got %+v", coreboard.MaxNeeds, bigParsed.Workstreams)
	}
	bigWS := bigParsed.Workstreams[0]
	if bigWS.Notes == nil || !strings.HasPrefix(*bigWS.Notes, "prefix-detail-") || len(*bigWS.Notes) > coreboard.MaxSnippetBytes {
		t.Fatalf("expected truncated Notes starting with prefix-detail-, got len=%d val=%v", len(derefStr(bigWS.Notes)), bigWS.Notes)
	}
	if bigWS.Verification == nil || !strings.HasPrefix(*bigWS.Verification, "prefix-verify-") || len(*bigWS.Verification) > coreboard.MaxHeadlineBytes {
		t.Fatalf("expected truncated Verification starting with prefix-verify-, got len=%d val=%v", len(derefStr(bigWS.Verification)), bigWS.Verification)
	}
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestCoordDBReadOnlyImmutableFallbackAndURIEncoding(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain absolute path",
			in:   "/tmp/proj/.t3-project/coord.db",
			want: "file:/tmp/proj/.t3-project/coord.db?mode=ro&immutable=1",
		},
		{
			name: "spaces and percent question hash",
			in:   "/tmp/my proj 100% ?v=1#frag/.t3-project/coord.db",
			want: "file:/tmp/my proj 100%25 %3Fv=1%23frag/.t3-project/coord.db?mode=ro&immutable=1",
		},
		{
			name: "double leading slash collapsed",
			in:   "//tmp/proj/.t3-project/coord.db",
			want: "file:/tmp/proj/.t3-project/coord.db?mode=ro&immutable=1",
		},
	}
	for _, tc := range cases {
		if got := sqlite3ReadOnlyImmutableURI(tc.in); got != tc.want {
			t.Fatalf("%s: sqlite3ReadOnlyImmutableURI(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}

	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 CLI not found on PATH")
	}
	ctx := t.Context()

	// Guardrails: runSQLite3JSON rejects leading '-' and 'file:' URIs;
	// runSQLite3JSONImmutable rejects relative paths, leading '-', and 'file:' URIs.
	if _, err := runSQLite3JSON(ctx, sqlite3Bin, "-readonly", "SELECT 1;", DefaultSQLiteTimeout); err == nil {
		t.Fatal("expected runSQLite3JSON to reject leading '-'")
	}
	if _, err := runSQLite3JSON(ctx, sqlite3Bin, "file:/tmp/x.db?mode=ro", "SELECT 1;", DefaultSQLiteTimeout); err == nil {
		t.Fatal("expected runSQLite3JSON to reject file: URI")
	}
	if _, err := runSQLite3JSONImmutable(ctx, sqlite3Bin, "relative/coord.db", "SELECT 1;", DefaultSQLiteTimeout); err == nil {
		t.Fatal("expected runSQLite3JSONImmutable to reject relative path")
	}
	if _, err := runSQLite3JSONImmutable(ctx, sqlite3Bin, "file:/tmp/x.db", "SELECT 1;", DefaultSQLiteTimeout); err == nil {
		t.Fatal("expected runSQLite3JSONImmutable to reject file: URI")
	}

	// End-to-end: checkpointed WAL coord.db with no -wal/-shm sidecars inside a
	// workspace path containing spaces, '?', '#', and '%'.
	tmp := t.TempDir()
	wsSpecial := filepath.Join(tmp, "proj with spaces 100% ?q=1#hash")
	t3Dir := filepath.Join(wsSpecial, ".t3-project")
	if err := os.MkdirAll(t3Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t3Dir, "coord.db")
	seedSQL := `
PRAGMA journal_mode=WAL;
CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  workstream TEXT,
  title TEXT,
  details TEXT,
  status TEXT,
  stage TEXT,
  kind TEXT,
  pool TEXT,
  owner TEXT,
  owned_paths TEXT,
  branch TEXT,
  pr_url TEXT,
  thread_ref TEXT,
  blocked_by TEXT,
  requires_deploy INTEGER,
  verification TEXT,
  deployed_at TEXT,
  cancel_reason TEXT,
  created_at TEXT,
  updated_at TEXT,
  completed_at TEXT
);
INSERT INTO tasks VALUES (
  'T-IMM', 'Board', 'Immutable WAL fallback task', 'verified via URI',
  'working', 'implementing', 'assigned', '', 'worker-imm', 'internal/board/',
  'feat/imm', '', 'thr-imm', '', 0, '', NULL, '',
  '2026-12-21T01:00:00Z', '2026-12-21T02:00:00Z', NULL
);
PRAGMA wal_checkpoint(TRUNCATE);
`
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	seedCmd := exec.CommandContext(ctx, sqlite3Bin, dbPath)
	seedCmd.Stdin = strings.NewReader(seedSQL)
	if out, err := seedCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed special coord.db failed: %v: %s", err, string(out))
	}
	for _, sidecar := range []string{"coord.db-wal", "coord.db-shm"} {
		if err := os.Remove(filepath.Join(t3Dir, sidecar)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}

	// Directly verify runSQLite3JSONImmutable opens the special-char WAL DB.
	immRows, err := runSQLite3JSONImmutable(ctx, sqlite3Bin, dbPath, "SELECT id, title FROM tasks;", DefaultSQLiteTimeout)
	if err != nil {
		t.Fatalf("runSQLite3JSONImmutable failed: %v", err)
	}
	if len(immRows) != 1 || mapStr(immRows[0], "id") != "T-IMM" {
		t.Fatalf("unexpected immutable rows: %+v", immRows)
	}

	// Verify ReadProjectCoordDB succeeds with no sidecars in normal mode.
	parsed, ok := ReadProjectCoordDB(ctx, wsSpecial, sqlite3Bin, DefaultSQLiteTimeout)
	if !ok || len(parsed.Workstreams) != 1 || parsed.Workstreams[0].ID != "T-IMM" {
		t.Fatalf("expected ReadProjectCoordDB to succeed on special-char WAL DB without sidecars, ok=%v parsed=%+v", ok, parsed)
	}

	// Force the immutable fallback path deterministically on Linux/macOS by removing
	// any sidecars and making .t3-project read-only (0500) so plain `sqlite3 -readonly`
	// cannot create -shm.
	if os.Geteuid() != 0 {
		for _, sidecar := range []string{"coord.db-wal", "coord.db-shm"} {
			if err := os.Remove(filepath.Join(t3Dir, sidecar)); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
		//nolint:gosec // G302: directory requires execute bit (0500) for traversal while blocking -shm creation.
		if err := os.Chmod(t3Dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			//nolint:gosec // G302: restore owner-only directory permissions for t.TempDir cleanup.
			if err := os.Chmod(t3Dir, 0o700); err != nil {
				t.Errorf("restore dir permissions: %v", err)
			}
		})

		if _, plainErr := runSQLite3JSON(ctx, sqlite3Bin, dbPath, "SELECT id FROM tasks;", DefaultSQLiteTimeout); plainErr == nil {
			t.Fatal("expected plain sqlite3 -readonly to fail on 0500 dir without -shm")
		}
		parsedRO, okRO := ReadProjectCoordDB(ctx, wsSpecial, sqlite3Bin, DefaultSQLiteTimeout)
		if !okRO || len(parsedRO.Workstreams) != 1 || parsedRO.Workstreams[0].ID != "T-IMM" {
			t.Fatalf("expected ReadProjectCoordDB immutable fallback to succeed on read-only dir without sidecars, ok=%v parsed=%+v", okRO, parsedRO)
		}
	}
}

func TestWaitingAndSubagentCoordinatorThreadsMarkedActive(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 CLI not installed in test environment")
	}

	tmp := t.TempDir()
	userdata := filepath.Join(tmp, "t3-userdata")
	ws := filepath.Join(tmp, "workspace-repo")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws, 0o700); err != nil {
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

INSERT INTO projection_projects VALUES ('proj-1', 'Mixtape', '%s', '2026-12-20T01:00:00.000Z', NULL, NULL);

-- 1. Coordinator with completed run + live subagent row + question-like assistant message:
--    must be promoted to ThreadActive and NOT classified as assistant_question.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-parent-subagent', 'proj-1', 'Coordinator with running subagent', '2026-12-20T01:30:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:20:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-ps', 'thr-parent-subagent', 'completed', 1, '2026-12-20T01:29:00.000Z');
INSERT INTO orchestration_v2_projection_subagents VALUES ('sub-live-1', 'thr-parent-subagent', 'running');
INSERT INTO orchestration_v2_projection_messages VALUES (
  'msg-ps', 'thr-parent-subagent', 'assistant', '2026-12-20T01:29:00.000Z',
  '{"text":"Dispatched worker subagent. Should we merge once green?\n\n- **Option A**: Auto-merge\n- **Option B**: Wait for review"}'
);

-- 2. Coordinator with completed run + active child thread in lineage (no subagent table row):
--    must be promoted to ThreadActive.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-parent-child', 'proj-1', 'Coordinator with active child thread', '2026-12-20T01:28:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:18:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-pc', 'thr-parent-child', 'completed', 1, '2026-12-20T01:27:00.000Z');
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-child-active', 'proj-1', 'Child worker', '2026-12-20T01:28:30.000Z', NULL, NULL,
  '{"lineage":{"parentThreadId":"thr-parent-child","rootThreadId":"thr-parent-child","relationshipToParent":"subagent"},"unsettledAt":"2026-12-20T01:27:30.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-ca', 'thr-child-active', 'running', 1, NULL);

-- 3. Thread with run status 'waiting' and zero blockers -> ThreadActive.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-waiting-clean', 'proj-1', 'Waiting run no blockers', '2026-12-20T01:26:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:25:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-wc', 'thr-waiting-clean', 'waiting', 1, NULL);

-- 4. Thread with run status 'waiting_for_children' and zero blockers -> ThreadActive.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-waiting-children', 'proj-1', 'Waiting for children', '2026-12-20T01:25:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:24:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-wfc', 'thr-waiting-children', 'waiting_for_children', 1, NULL);

-- 5. Thread with secret_request blocker stays ThreadWaitingOnYou.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-secret-blocker', 'proj-1', 'Secret blocker', '2026-12-20T01:24:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:23:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-sb', 'thr-secret-blocker', 'waiting', 1, NULL);
INSERT INTO orchestration_v2_projection_runtime_requests VALUES (
  'req-sb', 'thr-secret-blocker', 'secret', 'pending', '2026-12-20T01:24:00.000Z',
  '{"title":"Deploy Token","reason":"Needed to push"}'
);

-- 6. Thread with approval_request blocker (even with running subagent) stays ThreadWaitingOnYou.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-approval-blocker', 'proj-1', 'Approval blocker', '2026-12-20T01:23:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:22:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-ab', 'thr-approval-blocker', 'completed', 1, '2026-12-20T01:22:30.000Z');
INSERT INTO orchestration_v2_projection_subagents VALUES ('sub-ab-1', 'thr-approval-blocker', 'running');
INSERT INTO orchestration_v2_projection_turn_items VALUES (
  'ti-ab', 'thr-approval-blocker', 'approval_request', 'pending', '2026-12-20T01:23:00.000Z',
  '{"requestId":"req-ab","title":"Approve shell command"}'
);

-- 7. Thread with failed run (even with running subagent) stays ThreadFailed.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-failed-subagent', 'proj-1', 'Failed with subagent', '2026-12-20T01:21:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:20:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-fs', 'thr-failed-subagent', 'failed', 1, '2026-12-20T01:21:00.000Z');
INSERT INTO orchestration_v2_projection_subagents VALUES ('sub-fs-1', 'thr-failed-subagent', 'running');

-- 8. Active "fork" child must NOT promote its completed parent to ThreadActive;
--    parent with a question-like assistant message must still classify assistant_question.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-parent-fork', 'proj-1', 'Parent with active fork', '2026-12-20T01:20:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:19:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-pf', 'thr-parent-fork', 'completed', 1, '2026-12-20T01:19:30.000Z');
INSERT INTO orchestration_v2_projection_messages VALUES (
  'msg-pf', 'thr-parent-fork', 'assistant', '2026-12-20T01:19:30.000Z',
  '{"text":"Forked an experiment branch. Which rollout strategy should we pick?\n\n- **Option A**: Canary\n- **Option B**: Blue-green"}'
);
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-child-fork', 'proj-1', 'Forked experiment', '2026-12-20T01:20:30.000Z', NULL, NULL,
  '{"lineage":{"parentThreadId":"thr-parent-fork","rootThreadId":"thr-parent-fork","relationshipToParent":"fork"},"unsettledAt":"2026-12-20T01:20:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-cf', 'thr-child-fork', 'running', 1, NULL);

-- 9. 2-hop active grandchild promotes both completed mid-subagent and root coordinator.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-grand-root', 'proj-1', 'Root coordinator', '2026-12-20T01:17:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:16:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-gr', 'thr-grand-root', 'completed', 1, '2026-12-20T01:16:30.000Z');
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-grand-mid', 'proj-1', 'Mid subagent', '2026-12-20T01:17:30.000Z', NULL, NULL,
  '{"lineage":{"parentThreadId":"thr-grand-root","rootThreadId":"thr-grand-root","relationshipToParent":"subagent"},"unsettledAt":"2026-12-20T01:17:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-gm', 'thr-grand-mid', 'completed', 1, '2026-12-20T01:17:20.000Z');
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-grand-leaf', 'proj-1', 'Active grandchild', '2026-12-20T01:18:00.000Z', NULL, NULL,
  '{"lineage":{"parentThreadId":"thr-grand-mid","rootThreadId":"thr-grand-root","relationshipToParent":"subagent"},"unsettledAt":"2026-12-20T01:17:45.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-gl', 'thr-grand-leaf', 'running', 1, NULL);

-- 10. Mixed-case subagent status ('Running') still promotes parent and suppresses assistant_question.
INSERT INTO orchestration_v2_projection_threads VALUES (
  'thr-mixed-case-sub', 'proj-1', 'Mixed case subagent parent', '2026-12-20T01:15:00.000Z', NULL, NULL,
  '{"unsettledAt":"2026-12-20T01:14:00.000Z"}'
);
INSERT INTO orchestration_v2_projection_runs VALUES ('run-mcs', 'thr-mixed-case-sub', 'completed', 1, '2026-12-20T01:14:30.000Z');
INSERT INTO orchestration_v2_projection_subagents VALUES ('sub-mcs-1', 'thr-mixed-case-sub', 'Running');
INSERT INTO orchestration_v2_projection_messages VALUES (
  'msg-mcs', 'thr-mixed-case-sub', 'assistant', '2026-12-20T01:14:30.000Z',
  '{"text":"Started worker. Should we deploy tonight?\n\n- **Option A**: Yes\n- **Option B**: Wait"}'
);
`, strings.ReplaceAll(ws, "'", "''"))

	ctx := context.Background()
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	initCmd := exec.CommandContext(ctx, sqlite3Bin, dbPath)
	initCmd.Stdin = strings.NewReader(schemaAndData)
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 seed failed: %v: %s", err, string(out))
	}

	report, err := CollectMachineBoard(ctx, CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox-1",
		MachineName:   "Dev Box 1",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
		Now:           func() time.Time { return time.Date(2026, 12, 20, 1, 35, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("CollectMachineBoard failed: %v", err)
	}

	byID := make(map[string]coreboard.Thread, len(report.Threads))
	for _, th := range report.Threads {
		byID[th.ThreadID] = th
	}

	wantStatus := map[string]coreboard.ThreadStatus{
		"thr-parent-subagent":  coreboard.ThreadActive,
		"thr-parent-child":     coreboard.ThreadActive,
		"thr-child-active":     coreboard.ThreadActive,
		"thr-waiting-clean":    coreboard.ThreadActive,
		"thr-waiting-children": coreboard.ThreadActive,
		"thr-secret-blocker":   coreboard.ThreadWaitingOnYou,
		"thr-approval-blocker": coreboard.ThreadWaitingOnYou,
		"thr-failed-subagent":  coreboard.ThreadFailed,
		"thr-parent-fork":      coreboard.ThreadWaitingOnYou,
		"thr-child-fork":       coreboard.ThreadActive,
		"thr-grand-root":       coreboard.ThreadActive,
		"thr-grand-mid":        coreboard.ThreadActive,
		"thr-grand-leaf":       coreboard.ThreadActive,
		"thr-mixed-case-sub":   coreboard.ThreadActive,
	}
	for tid, want := range wantStatus {
		th, ok := byID[tid]
		if !ok {
			t.Fatalf("missing thread %s in report", tid)
		}
		if th.Status != want {
			t.Errorf("thread %s status = %q, want %q (blockers=%+v, subagents=%+v)", tid, th.Status, want, th.Blockers, th.SubagentCounts)
		}
	}

	if len(byID["thr-parent-subagent"].Blockers) != 0 {
		t.Errorf("thr-parent-subagent must not be falsely classified as assistant_question: blockers=%+v", byID["thr-parent-subagent"].Blockers)
	}
	if len(byID["thr-mixed-case-sub"].Blockers) != 0 {
		t.Errorf("thr-mixed-case-sub must not be falsely classified as assistant_question: blockers=%+v", byID["thr-mixed-case-sub"].Blockers)
	}
	for _, need := range report.WaitingOnYou {
		if (need.ThreadID == "thr-parent-subagent" || need.ThreadID == "thr-mixed-case-sub") &&
			need.Kind == coreboard.BlockerAssistantQuestion {
			t.Errorf("%s leaked into WaitingOnYou as assistant_question: %+v", need.ThreadID, need)
		}
	}

	// Verify active fork child did NOT suppress parent's assistant_question classification.
	foundForkParentQuestion := false
	for _, b := range byID["thr-parent-fork"].Blockers {
		if b.Kind == coreboard.BlockerAssistantQuestion {
			foundForkParentQuestion = true
		}
	}
	if !foundForkParentQuestion {
		t.Errorf("thr-parent-fork should still classify as assistant_question when only a fork child is active: blockers=%+v", byID["thr-parent-fork"].Blockers)
	}
}

func TestIndexSnapshotSubagentPromotionGuards(t *testing.T) {
	t.Parallel()

	strPtr := func(s string) *string { return &s }
	nowISO := "2026-12-20T01:35:00Z"

	snap := T3SqliteSnapshot{
		Threads: []RawThread{
			// 1. Parent + active "fork" child -> parent stays completed.
			{ThreadID: "thr-fork-parent", ProjectID: "p1", Title: "Fork parent", UpdatedAt: "2026-12-20T01:20:00Z"},
			{
				ThreadID:       "thr-fork-child",
				ProjectID:      "p1",
				Title:          "Fork child",
				UpdatedAt:      "2026-12-20T01:21:00Z",
				ParentThreadID: strPtr("thr-fork-parent"),
				Relationship:   strPtr("fork"),
			},

			// 2. Parent + settled active subagent child -> parent stays completed.
			{ThreadID: "thr-settled-parent", ProjectID: "p1", Title: "Settled child parent", UpdatedAt: "2026-12-20T01:20:00Z"},
			{
				ThreadID:        "thr-settled-child",
				ProjectID:       "p1",
				Title:           "Settled child",
				UpdatedAt:       "2026-12-20T01:21:00Z",
				ParentThreadID:  strPtr("thr-settled-parent"),
				Relationship:    strPtr("subagent"),
				SettledOverride: strPtr("settled"),
			},

			// 3. Parent + actively snoozed subagent child -> parent stays completed.
			{ThreadID: "thr-snoozed-parent", ProjectID: "p1", Title: "Snoozed child parent", UpdatedAt: "2026-12-20T01:20:00Z"},
			{
				ThreadID:       "thr-snoozed-child",
				ProjectID:      "p1",
				Title:          "Snoozed child",
				UpdatedAt:      "2026-12-20T01:21:00Z",
				ParentThreadID: strPtr("thr-snoozed-parent"),
				Relationship:   strPtr("subagent"),
				SnoozedUntil:   strPtr("2026-12-20T02:00:00Z"),
			},

			// 4. 2-hop active grandchild -> promotes middle and root.
			{ThreadID: "thr-2hop-root", ProjectID: "p1", Title: "2-hop root", UpdatedAt: "2026-12-20T01:20:00Z"},
			{
				ThreadID:       "thr-2hop-mid",
				ProjectID:      "p1",
				Title:          "2-hop mid",
				UpdatedAt:      "2026-12-20T01:21:00Z",
				ParentThreadID: strPtr("thr-2hop-root"),
				Relationship:   strPtr("subagent"),
			},
			{
				ThreadID:       "thr-2hop-leaf",
				ProjectID:      "p1",
				Title:          "2-hop leaf",
				UpdatedAt:      "2026-12-20T01:22:00Z",
				ParentThreadID: strPtr("thr-2hop-mid"),
				Relationship:   strPtr("subagent"),
			},

			// 5. 2-hop active grandchild through a settled middle ancestor -> root stays completed.
			{ThreadID: "thr-blocked-root", ProjectID: "p1", Title: "Blocked root", UpdatedAt: "2026-12-20T01:20:00Z"},
			{
				ThreadID:        "thr-blocked-mid",
				ProjectID:       "p1",
				Title:           "Settled mid",
				UpdatedAt:       "2026-12-20T01:21:00Z",
				ParentThreadID:  strPtr("thr-blocked-root"),
				Relationship:    strPtr("subagent"),
				SettledOverride: strPtr("settled"),
			},
			{
				ThreadID:       "thr-blocked-leaf",
				ProjectID:      "p1",
				Title:          "Active leaf under settled mid",
				UpdatedAt:      "2026-12-20T01:22:00Z",
				ParentThreadID: strPtr("thr-blocked-mid"),
				Relationship:   strPtr("subagent"),
			},

			// 6. Cyclic parent chain (A -> B -> A) must terminate cleanly without looping.
			{
				ThreadID:       "thr-cycle-a",
				ProjectID:      "p1",
				Title:          "Cycle A",
				UpdatedAt:      "2026-12-20T01:20:00Z",
				ParentThreadID: strPtr("thr-cycle-b"),
				Relationship:   strPtr("subagent"),
			},
			{
				ThreadID:       "thr-cycle-b",
				ProjectID:      "p1",
				Title:          "Cycle B",
				UpdatedAt:      "2026-12-20T01:21:00Z",
				ParentThreadID: strPtr("thr-cycle-a"),
				Relationship:   strPtr("subagent"),
			},
		},
		LatestRuns: []RawLatestRun{
			{ThreadID: "thr-fork-parent", RunID: "r1", Status: "completed"},
			{ThreadID: "thr-fork-child", RunID: "r2", Status: "running"},
			{ThreadID: "thr-settled-parent", RunID: "r3", Status: "completed"},
			{ThreadID: "thr-settled-child", RunID: "r4", Status: "running"},
			{ThreadID: "thr-snoozed-parent", RunID: "r5", Status: "completed"},
			{ThreadID: "thr-snoozed-child", RunID: "r6", Status: "running"},
			{ThreadID: "thr-2hop-root", RunID: "r7", Status: "completed"},
			{ThreadID: "thr-2hop-mid", RunID: "r8", Status: "completed"},
			{ThreadID: "thr-2hop-leaf", RunID: "r9", Status: "running"},
			{ThreadID: "thr-blocked-root", RunID: "r10", Status: "completed"},
			{ThreadID: "thr-blocked-mid", RunID: "r11", Status: "completed"},
			{ThreadID: "thr-blocked-leaf", RunID: "r12", Status: "running"},
			{ThreadID: "thr-cycle-a", RunID: "r13", Status: "completed"},
			{ThreadID: "thr-cycle-b", RunID: "r14", Status: "running"},
		},
	}

	threads, _, _ := collectThreads(&snap, "", nowISO)
	byID := make(map[string]coreboard.Thread, len(threads))
	for _, th := range threads {
		byID[th.ThreadID] = th
	}

	want := map[string]coreboard.ThreadStatus{
		"thr-fork-parent":    coreboard.ThreadCompleted,
		"thr-fork-child":     coreboard.ThreadActive,
		"thr-settled-parent": coreboard.ThreadCompleted,
		"thr-snoozed-parent": coreboard.ThreadCompleted,
		"thr-2hop-root":      coreboard.ThreadActive,
		"thr-2hop-mid":       coreboard.ThreadActive,
		"thr-2hop-leaf":      coreboard.ThreadActive,
		"thr-blocked-root":   coreboard.ThreadCompleted,
		"thr-blocked-leaf":   coreboard.ThreadActive,
		"thr-cycle-a":        coreboard.ThreadActive,
		"thr-cycle-b":        coreboard.ThreadActive,
	}
	for tid, wantStatus := range want {
		th, ok := byID[tid]
		if !ok {
			t.Fatalf("missing thread %s", tid)
		}
		if th.Status != wantStatus {
			t.Errorf("thread %s status = %q, want %q", tid, th.Status, wantStatus)
		}
	}
}

const testFullCoordSchemaSQL = testCoordSchemaSQL + `
CREATE TABLE IF NOT EXISTS workstreams (
    name TEXT PRIMARY KEY,
    goal TEXT NOT NULL DEFAULT '',
    next_milestone TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS locks (
    resource TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    acquired_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS announce (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    author TEXT NOT NULL DEFAULT 'coordinator',
    scope TEXT NOT NULL DEFAULT 'all',
    message TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS notes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    author TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    topic TEXT NOT NULL DEFAULT 'general',
    message TEXT NOT NULL,
    created_at TEXT NOT NULL
);
`

func TestCoordDBJournalSidecarRefusalAndRollupsLocksNotes(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}
	ctx := t.Context()
	tmp := t.TempDir()
	nowISO := "2026-12-21T12:00:00Z"

	// 1. Seed full coord.db with workstreams, active+expired locks, announce & notes containing secrets.
	ws := filepath.Join(tmp, "proj-rich")
	t3Dir := filepath.Join(ws, ".t3-project")
	if err := os.MkdirAll(t3Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t3Dir, "coord.db")
	seedSQL := testFullCoordSchemaSQL + `
INSERT INTO workstreams VALUES ('Offline Sync', 'Zero lost offline edits', 'Ship v2.4 beta', '2026-12-20T01:00:00Z', '2026-12-21T11:50:00Z');
INSERT INTO workstreams VALUES ('Device Pairing', 'One-scan Wi-Fi pairing', 'Live in v2.3.8', '2026-12-19T01:00:00Z', '2026-12-21T11:40:00Z');
INSERT INTO workstreams VALUES ('Fast Search', 'Sub-120ms cold start', 'Finish cleanup batching', '2026-12-20T01:00:00Z', '2026-12-21T11:30:00Z');

INSERT INTO tasks VALUES ('T-1', 'Offline Sync', 'Retry pauses', '', 'merged', 'deploy & verify live', 'assigned', '', 'w1', '', 'feat/retry', 'https://github.com/n0mahd/mixtape/pull/101', '', '', 1, '14 tests green', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:00:00Z', NULL);
INSERT INTO tasks VALUES ('T-2', 'Offline Sync', 'Sign Mac app', '', 'working', 'signing', 'assigned', '', 'w2', '', 'feat/sign', '', 'thr-active-1', '', 1, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:55:00Z', NULL);
INSERT INTO tasks VALUES ('T-3', 'Offline Sync', 'Save edits offline', '', 'done', 'live', 'assigned', '', 'w3', '', 'feat/save', '', '', '', 1, 'verified', '2026-12-21T09:00:00Z', '', '2026-12-20T01:00:00Z', '2026-12-21T09:00:00Z', '2026-12-21T09:00:00Z');

INSERT INTO tasks VALUES ('T-4', 'Device Pairing', 'QR pairing', '', 'done', 'live', 'assigned', '', 'w4', '', 'feat/qr', '', '', '', 1, '12 checks green', '2026-12-21T08:00:00Z', '', '2026-12-20T01:00:00Z', '2026-12-21T08:00:00Z', '2026-12-21T08:00:00Z');
INSERT INTO tasks VALUES ('T-5', 'Fast Search', 'Cold-start benchmark', '', 'working', 'testing', 'assigned', '', 'w5', '', 'feat/bench', '', '', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:50:00Z', NULL);
INSERT INTO tasks VALUES ('T-6', 'Fast Search', 'Canceled search idea', '', 'canceled', 'canceled', 'assigned', '', '', '', '', '', '', '', 0, '', NULL, 'superseded', '2026-12-21T10:00:00Z', '2026-12-21T10:10:00Z', NULL);

INSERT INTO locks VALUES ('mac-build', 'w2', 'T-2', '2026-12-21T11:45:00Z', '2026-12-21T12:15:00Z');
INSERT INTO locks VALUES ('expired-sim', 'w9', 'T-9', '2026-12-21T10:00:00Z', '2026-12-21T11:30:00Z');

INSERT INTO announce(author, scope, message, created_at) VALUES ('coordinator', 'Release', 'Holding DB format changes until beta ships.', '2026-12-21T11:52:00Z');
INSERT INTO notes(author, task_id, topic, message, created_at) VALUES ('w5', 'T-5', 'Tests', 'Retry passed cleanly. Scrubbed token ghp_1234567890abcdef1234567890abcdef from log.', '2026-12-21T11:49:00Z');
`
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	seedCmd := exec.CommandContext(ctx, sqlite3Bin, dbPath)
	seedCmd.Stdin = strings.NewReader(seedSQL)
	if out, err := seedCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed full coord.db failed: %v: %s", err, string(out))
	}

	parsed, ok := ReadProjectCoordDBAt(ctx, ws, sqlite3Bin, DefaultSQLiteTimeout, nowISO)
	if !ok {
		t.Fatal("expected ReadProjectCoordDBAt to succeed")
	}

	// Verify 3 WorkstreamSummaries (canceled T-6 excluded from Fast Search total).
	if len(parsed.WorkstreamSummaries) != 3 {
		t.Fatalf("expected 3 workstream summaries, got %+v", parsed.WorkstreamSummaries)
	}
	byTitle := map[string]coreboard.WorkstreamSummary{}
	for _, s := range parsed.WorkstreamSummaries {
		byTitle[s.Title] = s
	}
	if s := byTitle["Offline Sync"]; s.Status != coreboard.SummaryReadyToDeploy || s.DoneCount != 1 || s.TotalCount != 3 || s.MergedCount != 1 || s.Slug != "offline-sync" || s.NextMilestone != "Ship v2.4 beta" {
		t.Fatalf("Offline Sync summary mismatch: %+v", s)
	}
	if s := byTitle["Device Pairing"]; s.Status != coreboard.SummaryLive || s.DoneCount != 1 || s.TotalCount != 1 || s.MergedCount != 0 {
		t.Fatalf("Device Pairing summary mismatch: %+v", s)
	}
	if s := byTitle["Fast Search"]; s.Status != coreboard.SummaryInProgress || s.DoneCount != 0 || s.TotalCount != 1 {
		t.Fatalf("Fast Search summary mismatch: %+v", s)
	}

	// Verify active lock kept with TaskTitle and expired lock omitted.
	if len(parsed.ActiveLocks) != 1 {
		t.Fatalf("expected 1 active unexpired lock, got %+v", parsed.ActiveLocks)
	}
	if lk := parsed.ActiveLocks[0]; lk.Resource != "mac-build" || lk.TaskID != "T-2" || lk.TaskTitle != "Sign Mac app" {
		t.Fatalf("active lock mismatch: %+v", lk)
	}

	// Verify announce + notes order, mandatory secret redaction, and Redacted flag.
	if len(parsed.AgentNotes) != 2 {
		t.Fatalf("expected 2 agent notes, got %+v", parsed.AgentNotes)
	}
	if parsed.AgentNotes[0].Kind != coreboard.AgentNoteAnnounce || parsed.AgentNotes[0].Redacted {
		t.Fatalf("expected newest clean announce first, got %+v", parsed.AgentNotes[0])
	}
	if parsed.AgentNotes[1].Kind != coreboard.AgentNoteEntry || !parsed.AgentNotes[1].Redacted || strings.Contains(parsed.AgentNotes[1].Message, "ghp_") {
		t.Fatalf("expected redacted worker note with zero secret leak, got %+v", parsed.AgentNotes[1])
	}

	// 2. Hardening: symlinked coord.db-journal must be refused BEFORE invoking sqlite3.
	targetFile := filepath.Join(tmp, "journal-target.bin")
	if err := os.WriteFile(targetFile, []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}
	journalLink := filepath.Join(t3Dir, "coord.db-journal")
	if err := os.Symlink(targetFile, journalLink); err != nil {
		t.Fatal(err)
	}
	if _, okJ := ReadProjectCoordDBAt(ctx, ws, sqlite3Bin, DefaultSQLiteTimeout, nowISO); okJ {
		t.Fatal("expected symlinked coord.db-journal to be refused")
	}
	if err := os.Remove(journalLink); err != nil {
		t.Fatal(err)
	}

	// 3. Hardening: hot regular coord.db-journal must prevent coordSidecarsAbsent from returning true.
	if err := os.WriteFile(journalLink, []byte("hot-journal"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t3Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuiet(root)
	if coordSidecarsAbsent(root) {
		t.Fatal("expected coordSidecarsAbsent to return false when coord.db-journal exists")
	}
}

func TestSettledArchivedSnoozedExclusionAndCoordinatorGuard(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}
	ctx := t.Context()
	tmp := t.TempDir()
	fixedNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	seedCoordProject := func(name, taskID, title, threadRef, waitingRef string) string {
		ws := filepath.Join(tmp, name)
		dir := filepath.Join(ws, ".t3-project")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		sqlText := testFullCoordSchemaSQL + fmt.Sprintf(`
INSERT INTO workstreams VALUES ('Feature %s', 'Goal', 'Next', '2026-12-21T10:00:00Z', '2026-12-21T11:00:00Z');
INSERT INTO tasks VALUES ('%s', 'Feature %s', '%s', 'Active details', 'working', 'building', 'assigned', '', 'w1', '', 'feat/x', '', '%s', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:00:00Z', NULL);
INSERT INTO tasks VALUES ('%s-wait', 'Feature %s', 'Waiting on %s', 'Detail', 'waiting', 'waiting', 'assigned', '', '', '', '', '', '%s', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:05:00Z', NULL);
INSERT INTO tasks VALUES ('%s-done', 'Feature %s', 'Shipped in %s', '', 'done', 'live', 'assigned', '', 'w1', '', '', '', '', '', 0, 'ok', NULL, '', '2026-12-21T09:00:00Z', '2026-12-21T09:00:00Z', '2026-12-21T09:00:00Z');
INSERT INTO locks VALUES ('lock-%s', 'w1', '%s', '2026-12-21T11:50:00Z', '2026-12-21T12:30:00Z');
INSERT INTO notes(author, task_id, topic, message, created_at) VALUES ('w1', '%s', 'Sync', 'Note for %s', '2026-12-21T11:55:00Z');
`, name, taskID, name, title, threadRef, taskID, name, name, waitingRef, taskID, name, name, name, taskID, taskID, name)
		//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
		cmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(dir, "coord.db"))
		cmd.Stdin = strings.NewReader(sqlText)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seed %s coord.db: %v: %s", name, err, string(out))
		}
		return ws
	}

	// Project A: ZERO active threads (all settled/snoozed/archived) -> MUST NEVER surface coord.db!
	wsSettledOnly := seedCoordProject("proj-settled-only", "TA-1", "Stale task A", "thr-a-settled", "")
	// Project B: Settled Coordinator thread + one unrelated active thread -> MUST NOT surface stale coordinator board, MUST keep active thread!
	wsSettledCoord := seedCoordProject("proj-settled-coord", "TB-1", "Stale coord task B", "", "")
	// Project C: Snoozed Coordinator thread + one unrelated active thread -> MUST NOT surface stale coordinator board!
	wsSnoozedCoord := seedCoordProject("proj-snoozed-coord", "TC-1", "Stale snoozed coord task C", "", "")
	// Project D: Active Coordinator thread (rotated after older settled Coordinator) + tasks with mixed active/settled/snoozed thread_refs!
	wsActiveCoord := filepath.Join(tmp, "proj-active-coord")
	if err := os.MkdirAll(filepath.Join(wsActiveCoord, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	activeCoordSQL := testFullCoordSchemaSQL + `
INSERT INTO workstreams VALUES ('Live Feature', 'Goal', 'Ship', '2026-12-21T10:00:00Z', '2026-12-21T11:55:00Z');
INSERT INTO tasks VALUES ('TD-ACTIVE', 'Live Feature', 'Keep active workstream', 'Still running', 'working', 'building', 'assigned', '', 'w1', '', 'feat/live', '', 'thr-d-worker-active', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:55:00Z', NULL);
INSERT INTO tasks VALUES ('TD-SETTLED-REF', 'Live Feature', 'Drop settled ref workstream', 'Stale', 'working', 'building', 'assigned', '', 'w2', '', 'feat/old', '', 'thr-d-worker-settled', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:50:00Z', NULL);
INSERT INTO tasks VALUES ('TD-SNOOZED-REF', 'Live Feature', 'Drop snoozed ref workstream', 'Snoozed', 'working', 'building', 'assigned', '', 'w3', '', 'feat/snooze', '', 'thr-d-worker-snoozed', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:45:00Z', NULL);
INSERT INTO tasks VALUES ('TD-ARCHIVED-REF', 'Live Feature', 'Drop archived ref waiting', 'Archived', 'waiting', 'waiting', 'assigned', '', '', '', '', '', 'thr-d-worker-archived', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:40:00Z', NULL);
INSERT INTO tasks VALUES ('TD-WAIT-OK', 'Live Feature', 'Keep active waiting', 'Need call', 'waiting', 'waiting', 'assigned', '', '', '', '', '', 'thr-d-coord-new', '', 0, '', NULL, '', '2026-12-21T10:00:00Z', '2026-12-21T11:58:00Z', NULL);
INSERT INTO locks VALUES ('mac-build', 'w1', 'TD-ACTIVE', '2026-12-21T11:50:00Z', '2026-12-21T12:30:00Z');
INSERT INTO notes(author, task_id, topic, message, created_at) VALUES ('w1', 'TD-ACTIVE', 'Build', 'Active project note', '2026-12-21T11:56:00Z');
`
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	seedD := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(wsActiveCoord, ".t3-project", "coord.db"))
	seedD.Stdin = strings.NewReader(activeCoordSQL)
	if out, err := seedD.CombinedOutput(); err != nil {
		t.Fatalf("seed active coord db: %v: %s", err, string(out))
	}

	userdata := filepath.Join(tmp, "userdata")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	stateSQL := fmt.Sprintf(`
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
INSERT INTO projection_projects VALUES ('p-a', 'SettledOnly', '%s', '2026-12-21T11:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('p-b', 'SettledCoord', '%s', '2026-12-21T11:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('p-c', 'SnoozedCoord', '%s', '2026-12-21T11:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('p-d', 'ActiveCoord', '%s', '2026-12-21T11:00:00Z', NULL, NULL);

-- Project A: only settled & snoozed threads
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-a-settled', 'p-a', 'SettledOnly — Coordinator', '2026-12-21T10:00:00Z', NULL, NULL, '{"settledAt":"2026-12-21T10:30:00Z"}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-a-snoozed', 'p-a', 'Snoozed work', '2026-12-21T10:00:00Z', NULL, NULL, '{"snoozedUntil":"2099-01-01T00:00:00Z"}');

-- Project B: settled Coordinator + unrelated active plain thread
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-b-coord-settled', 'p-b', 'SettledCoord — Coordinator', '2026-12-21T10:00:00Z', NULL, NULL, '{"settledOverride":"settled"}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-b-plain-active', 'p-b', 'Quick README typo fix', '2026-12-21T11:50:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_runs VALUES ('run-b-plain', 'thr-b-plain-active', 'running', 1, NULL);

-- Project C: snoozed Coordinator + unrelated active plain thread
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-c-coord-snoozed', 'p-c', 'SnoozedCoord — Coordinator', '2026-12-21T10:00:00Z', NULL, NULL, '{"snoozedUntil":"2026-12-21T18:00:00Z"}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-c-plain-active', 'p-c', 'Docs edit', '2026-12-21T11:50:00Z', NULL, NULL, '{}');

-- Project D: old settled Coordinator + NEW active Coordinator + mixed worker threads
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-d-coord-old', 'p-d', 'ActiveCoord — Coordinator', '2026-12-21T08:00:00Z', NULL, NULL, '{"settledAt":"2026-12-21T09:00:00Z"}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-d-coord-new', 'p-d', 'ActiveCoord — Coordinator', '2026-12-21T11:55:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-d-worker-active', 'p-d', 'Active worker', '2026-12-21T11:54:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-d-worker-settled', 'p-d', 'Settled worker', '2026-12-21T11:00:00Z', NULL, NULL, '{"settledAt":"2026-12-21T11:10:00Z"}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-d-worker-snoozed', 'p-d', 'Snoozed worker', '2026-12-21T11:00:00Z', NULL, NULL, '{"snoozedUntil":"2026-12-21T20:00:00Z"}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-d-worker-archived', 'p-d', 'Archived worker', '2026-12-21T11:00:00Z', NULL, '2026-12-21T11:15:00Z', '{}');
`,
		strings.ReplaceAll(wsSettledOnly, "'", "''"),
		strings.ReplaceAll(wsSettledCoord, "'", "''"),
		strings.ReplaceAll(wsSnoozedCoord, "'", "''"),
		strings.ReplaceAll(wsActiveCoord, "'", "''"),
	)
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	stateCmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(userdata, "statev2.sqlite"))
	stateCmd.Stdin = strings.NewReader(stateSQL)
	if out, err := stateCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed statev2.sqlite: %v: %s", err, string(out))
	}

	report, err := CollectMachineBoard(ctx, CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
		Now:           func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CollectMachineBoard: %v", err)
	}

	// Only p-d should have HasBoardMd=true!
	projByID := map[string]coreboard.Project{}
	for _, p := range report.Projects {
		projByID[p.ProjectID] = p
	}
	if projByID["p-a"].HasBoardMd || projByID["p-b"].HasBoardMd || projByID["p-c"].HasBoardMd {
		t.Fatalf("expected HasBoardMd=false for p-a/p-b/p-c, got %+v", projByID)
	}
	if !projByID["p-d"].HasBoardMd {
		t.Fatalf("expected HasBoardMd=true for p-d with rotated active coordinator")
	}

	// Plain active threads in p-b and p-c must still appear, while zero board items from p-a/p-b/p-c appear.
	seenThreads := map[string]bool{}
	for _, th := range report.Threads {
		seenThreads[th.ThreadID] = true
	}
	if !seenThreads["thr-b-plain-active"] || !seenThreads["thr-c-plain-active"] || !seenThreads["thr-d-coord-new"] {
		t.Fatalf("expected active threads present, got %+v", seenThreads)
	}

	// Only TD-ACTIVE should survive in Workstreams (TD-SETTLED-REF, TD-SNOOZED-REF, TA-1, TB-1, TC-1 excluded).
	if len(report.Workstreams) != 1 || report.Workstreams[0].ID != "TD-ACTIVE" {
		t.Fatalf("expected only TD-ACTIVE workstream, got %+v", report.Workstreams)
	}
	// Only TD-WAIT-OK should survive in WaitingOnYou (TD-ARCHIVED-REF and p-a/b/c waiting items excluded).
	if len(report.WaitingOnYou) != 1 || report.WaitingOnYou[0].Headline != "Keep active waiting" {
		t.Fatalf("expected only TD-WAIT-OK waiting item, got %+v", report.WaitingOnYou)
	}
	// Only p-d summaries, locks, and notes should appear.
	if len(report.WorkstreamSummaries) != 1 || report.WorkstreamSummaries[0].ProjectID != "p-d" {
		t.Fatalf("expected only p-d workstream summary, got %+v", report.WorkstreamSummaries)
	}
	if len(report.ActiveLocks) != 1 || report.ActiveLocks[0].ProjectID != "p-d" || report.ActiveLocks[0].Resource != "mac-build" {
		t.Fatalf("expected only p-d active lock, got %+v", report.ActiveLocks)
	}
	if len(report.AgentNotes) != 1 || report.AgentNotes[0].ProjectID != "p-d" || report.AgentNotes[0].Message != "Active project note" {
		t.Fatalf("expected only p-d agent note, got %+v", report.AgentNotes)
	}
}

func TestCoordDBOlderMinimalSchemaBackwardCompat(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}
	ctx := t.Context()
	tmp := t.TempDir()
	nowISO := "2026-12-21T12:00:00Z"

	// Older coord.db schema: tasks lacks workstream/stage/kind/pool/blocked_by/requires_deploy/deployed_at/completed_at,
	// workstreams lacks goal/next_milestone/updated_at, locks lacks task_id/acquired_at,
	// announce lacks scope, notes lacks task_id/topic.
	ws := filepath.Join(tmp, "proj-old-schema")
	t3Dir := filepath.Join(ws, ".t3-project")
	if err := os.MkdirAll(t3Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldSQL := `
CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  details TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  owner TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE workstreams (
  name TEXT PRIMARY KEY
);
CREATE TABLE locks (
  resource TEXT PRIMARY KEY,
  owner TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE TABLE announce (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  author TEXT NOT NULL,
  message TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE notes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  author TEXT NOT NULL,
  message TEXT NOT NULL,
  created_at TEXT NOT NULL
);
INSERT INTO workstreams VALUES ('Legacy Stream');
INSERT INTO tasks VALUES ('L-1', 'Active legacy task', 'Working cleanly', 'working', 'worker-1', '2026-12-21T11:50:00Z');
INSERT INTO tasks VALUES ('L-2', 'Waiting legacy task', 'Need sign-off', 'waiting', '', '2026-12-21T11:55:00Z');
INSERT INTO tasks VALUES ('L-3', 'Done legacy task', 'Verified', 'done', 'worker-1', '2026-12-21T11:00:00Z');
INSERT INTO locks VALUES ('mac-build', 'worker-1', '2026-12-21T12:30:00Z');
INSERT INTO announce(author, message, created_at) VALUES ('coordinator', 'Legacy announce ok', '2026-12-21T11:52:00Z');
INSERT INTO notes(author, message, created_at) VALUES ('worker-1', 'Legacy note ok', '2026-12-21T11:51:00Z');
`
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	cmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(t3Dir, "coord.db"))
	cmd.Stdin = strings.NewReader(oldSQL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed old coord.db: %v: %s", err, string(out))
	}

	parsed, ok := ReadProjectCoordDBAt(ctx, ws, sqlite3Bin, DefaultSQLiteTimeout, nowISO)
	if !ok {
		t.Fatal("expected ReadProjectCoordDBAt to succeed on older minimal schema")
	}
	if len(parsed.WaitingOnYou) != 1 || parsed.WaitingOnYou[0].Headline != "Waiting legacy task" {
		t.Fatalf("waiting mismatch: %+v", parsed.WaitingOnYou)
	}
	if len(parsed.Workstreams) != 1 || parsed.Workstreams[0].ID != "L-1" {
		t.Fatalf("workstreams mismatch: %+v", parsed.Workstreams)
	}
	if len(parsed.RecentDone) != 1 || parsed.RecentDone[0].ID != "L-3" {
		t.Fatalf("done mismatch: %+v", parsed.RecentDone)
	}
	if len(parsed.ActiveLocks) != 1 || parsed.ActiveLocks[0].Resource != "mac-build" || parsed.ActiveLocks[0].TaskTitle != "" {
		t.Fatalf("active locks mismatch: %+v", parsed.ActiveLocks)
	}
	if len(parsed.AgentNotes) != 2 {
		t.Fatalf("expected 2 agent notes from minimal announce/notes, got %+v", parsed.AgentNotes)
	}
}

func TestThreadRefMatchesInactiveAndBoardMdWaitingAndNullSafeSQL(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}
	ctx := t.Context()
	tmp := t.TempDir()
	fixedNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	// 1. Unit checks for URL query/fragment, t3:/thread: prefix, and mixed-case thread_ref matching.
	inactive := map[string]bool{
		"thr-dead-1": true,
		"Thr-Mixed":  true,
	}
	for _, ref := range []string{
		"thr-dead-1",
		"THR-DEAD-1",
		"t3:thr-dead-1",
		"thread:THR-DEAD-1",
		"https://t3.local/threads/THR-DEAD-1?tab=chat#msg=42",
		"https://t3.local/open?thread=thr-dead-1&mode=split",
		"t3:thr-mixed",
	} {
		if !threadRefMatchesInactive(ref, inactive) {
			t.Errorf("expected threadRefMatchesInactive(%q) = true", ref)
		}
	}
	if threadRefMatchesInactive("t3:thr-alive-99?tab=chat", inactive) {
		t.Errorf("expected active ref not to match inactive")
	}

	// 2. board.md waiting table thread_ref exclusion + NULL thread_id safety in inactive_thread SQL.
	ws := filepath.Join(tmp, "proj-md")
	if err := os.MkdirAll(filepath.Join(ws, ".t3-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	md := "## Waiting on You\n" +
		"| ID | Task | Thread | Notes |\n" +
		"|---|---|---|---|\n" +
		"| W-1 | Drop stale waiting | `https://t3.local/threads/THR-SETTLED-MD?tab=1#top` | Old |\n" +
		"| W-2 | Drop prefixed waiting | `t3:thr-archived-md` | Archived |\n" +
		"| W-3 | Keep live waiting | `thr-live-md` | Still open |\n"
	if err := os.WriteFile(filepath.Join(ws, ".t3-project", "board.md"), []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}

	userdata := filepath.Join(tmp, "userdata")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	longTitle := strings.Repeat("A", 400)
	stateSQL := fmt.Sprintf(`
CREATE TABLE projection_projects (
  project_id TEXT PRIMARY KEY,
  title TEXT,
  workspace_root TEXT,
  updated_at TEXT,
  deleted_at TEXT,
  archived_at TEXT
);
CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT,
  project_id TEXT,
  title TEXT,
  updated_at TEXT,
  deleted_at TEXT,
  archived_at TEXT,
  payload_json TEXT
);
INSERT INTO projection_projects VALUES ('p-md', 'MDProj', '%s', '2026-12-21T11:00:00Z', NULL, NULL);
INSERT INTO orchestration_v2_projection_threads VALUES (NULL, 'p-md', 'Null ID row', '2026-12-21T11:00:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-live-md', 'p-md', 'MDProj — Coordinator', '2026-12-21T11:55:00Z', NULL, NULL, '{}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-settled-md', 'p-md', '%s', '2026-12-21T11:00:00Z', NULL, NULL, '{"settledAt":"2026-12-21T11:10:00Z"}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-archived-md', 'p-md', 'Archived worker', '2026-12-21T11:00:00Z', NULL, '2026-12-21T11:15:00Z', '{}');
`, strings.ReplaceAll(ws, "'", "''"), longTitle)
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	stateCmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(userdata, "statev2.sqlite"))
	stateCmd.Stdin = strings.NewReader(stateSQL)
	if out, err := stateCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed statev2.sqlite: %v: %s", err, string(out))
	}

	snap, found, err := ReadT3Snapshot(ctx, userdata, sqlite3Bin, DefaultSQLiteTimeout)
	if err != nil || !found {
		t.Fatalf("ReadT3Snapshot: found=%v err=%v", found, err)
	}
	var sawSettled bool
	for _, inact := range snap.InactiveThreads {
		if inact.ThreadID == "thr-settled-md" {
			sawSettled = true
			if len(inact.Title) > 256 {
				t.Fatalf("expected inactive thread title capped at 256, got %d", len(inact.Title))
			}
		}
	}
	if !sawSettled {
		t.Fatalf("expected thr-settled-md in InactiveThreads despite NULL thread_id row, got %+v", snap.InactiveThreads)
	}

	report, err := CollectMachineBoard(ctx, CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		SQLite3Bin:    sqlite3Bin,
		SQLiteTimeout: DefaultSQLiteTimeout,
		Now:           func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CollectMachineBoard: %v", err)
	}
	if len(report.WaitingOnYou) != 1 || report.WaitingOnYou[0].Headline != "Keep live waiting" {
		t.Fatalf("expected only W-3 to survive waiting exclusion, got %+v", report.WaitingOnYou)
	}
}

func TestReadT3SnapshotInactiveThreadsScaleAndCorrectness(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not on PATH")
	}

	for _, tc := range []struct {
		name             string
		withSubagentsTbl bool
	}{
		{name: "with_subagents_table", withSubagentsTbl: true},
		{name: "without_subagents_table", withSubagentsTbl: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tmp := t.TempDir()
			userdata := filepath.Join(tmp, "userdata")
			if err := os.MkdirAll(userdata, 0o700); err != nil {
				t.Fatal(err)
			}

			var seed strings.Builder
			seed.Grow(512 * 1024)
			seed.WriteString(`
PRAGMA journal_mode = OFF;
PRAGMA synchronous = OFF;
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
`)
			if tc.withSubagentsTbl {
				seed.WriteString(`
CREATE TABLE orchestration_v2_projection_subagents (
  subagent_id TEXT PRIMARY KEY,
  thread_id TEXT,
  status TEXT
);
`)
			}
			seed.WriteString(`
BEGIN;
INSERT INTO projection_projects VALUES ('proj-scale', 'Scale Project', '/tmp/scale', '2026-12-21T12:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('proj-coord-lineage', 'Lineage Coord', '/tmp/coord-l', '2026-12-21T12:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('proj-coord-subagent', 'Subagent Coord', '/tmp/coord-s', '2026-12-21T12:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('proj-plain-settled', 'Plain Settled', '/tmp/plain-s', '2026-12-21T12:00:00Z', NULL, NULL);
`)

			// 1. 300 active threads (> MaxThreads=256) so we verify active threads beyond LIMIT 256
			//    are still excluded from InactiveThreads.
			const activeCount = 300
			for i := range activeCount {
				fmt.Fprintf(&seed,
					"INSERT INTO orchestration_v2_projection_threads VALUES ('thr-active-%04d', 'proj-scale', 'Active thread %d', '2026-12-21T%02d:%02d:%02dZ', NULL, NULL, "+
						"'{\"branch\":\"feat/active-%d\",\"model\":\"neon\",\"unsettledAt\":\"2026-12-21T08:00:00Z\",\"lineage\":{\"rootThreadId\":\"thr-active-%04d\"},\"metadata\":{\"tokens\":%d,\"summary\":\"realistic multi-field active payload for scale test\"}}');\n",
					i, i, 10+(i/3600), (i/60)%60, i%60, i, i, 1000+i,
				)
			}

			// 2. Settled coordinators (ordinary titles so coordinator detection relies on has_subagents)
			//    plus specific inactive edge cases at the newest timestamps so they are within LIMIT 1024.
			seed.WriteString(`
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-coord-lineage', 'proj-coord-lineage', 'Release Workstream', '2026-12-21T23:59:59Z', NULL, NULL, '{"branch":"main","settledAt":"2026-12-21T23:50:00Z","metadata":{"tokens":9900,"summary":"settled parent via lineage"}}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-child-of-coord-lineage', 'proj-coord-lineage', 'Child worker', '2026-12-21T23:59:58Z', NULL, NULL, '{"branch":"feat/child","settledAt":"2026-12-21T23:51:00Z","lineage":{"parentThreadId":"thr-coord-lineage","rootThreadId":"thr-coord-lineage","relationshipToParent":"subagent"},"metadata":{"tokens":4100}}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-coord-subagent', 'proj-coord-subagent', 'Infra Workstream', '2026-12-21T23:59:57Z', NULL, NULL, '{"branch":"main","settledOverride":"settled","metadata":{"tokens":8800,"summary":"settled parent via subagents table"}}');
`)
			if tc.withSubagentsTbl {
				seed.WriteString("INSERT INTO orchestration_v2_projection_subagents VALUES ('sub-scale-1', 'thr-coord-subagent', 'completed');\n")
			}
			seed.WriteString(`
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-settled-plain', 'proj-plain-settled', 'Plain Settled Thread', '2026-12-21T23:59:56Z', NULL, NULL, '{"branch":"main","settledAt":"2026-12-21T23:40:00Z","metadata":{"tokens":1200,"summary":"plain settled no subagents"}}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-snoozed-scale', 'proj-scale', 'Snoozed Thread', '2026-12-21T23:59:55Z', NULL, NULL, '{"branch":"main","snoozedUntil":"9999-12-31T23:59:59Z","metadata":{"tokens":500}}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-delegated%001', 'proj-scale', 'Delegated Thread', '2026-12-21T23:59:54Z', NULL, NULL, '{"branch":"main","metadata":{"tokens":500}}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-deleted-scale', 'proj-scale', 'Deleted Thread', '2026-12-21T23:59:53Z', '2026-12-21T23:55:00Z', NULL, '{"branch":"main","metadata":{"tokens":500}}');
INSERT INTO orchestration_v2_projection_threads VALUES ('thr-archived-scale', 'proj-scale', 'Archived Thread', '2026-12-21T23:59:52Z', NULL, '2026-12-21T23:55:00Z', '{"branch":"main","metadata":{"tokens":500}}');
`)

			// 3. Remaining 1,692 synthetic inactive threads (total = 2,000 threads) with realistic multi-field payload_json.
			const bulkInactiveCount = 2000 - activeCount - 8
			for i := range bulkInactiveCount {
				ts := fmt.Sprintf("2026-12-20T%02d:%02d:%02dZ", (i/3600)%24, (i/60)%60, i%60)
				switch i % 4 {
				case 0:
					// Settled via settledAt
					fmt.Fprintf(&seed,
						"INSERT INTO orchestration_v2_projection_threads VALUES ('thr-bulk-settled-%04d', 'proj-scale', 'Bulk settled %d', '%s', NULL, NULL, "+
							"'{\"branch\":\"fix/b-%d\",\"settledAt\":\"2026-12-20T01:00:00Z\",\"lineage\":{\"rootThreadId\":\"thr-bulk-settled-%04d\"},\"pullRequests\":[{\"number\":%d,\"state\":\"merged\"}],\"metadata\":{\"tokens\":%d,\"summary\":\"bulk settled thread payload\"}}');\n",
						i, i, ts, i, i, 100+i, 2000+i,
					)
				case 1:
					// Archived via column
					fmt.Fprintf(&seed,
						"INSERT INTO orchestration_v2_projection_threads VALUES ('thr-bulk-arch-%04d', 'proj-scale', 'Bulk archived %d', '%s', NULL, '2026-12-20T02:00:00Z', "+
							"'{\"branch\":\"feat/a-%d\",\"model\":\"carbon\",\"metadata\":{\"tokens\":%d,\"summary\":\"bulk archived thread payload\"}}');\n",
						i, i, ts, i, 3000+i,
					)
				case 2:
					// Delegated '%' thread with lineage pointing to a bulk settled thread
					parentIdx := i - 2
					fmt.Fprintf(&seed,
						"INSERT INTO orchestration_v2_projection_threads VALUES ('thr-bulk-del%%%04d', 'proj-scale', 'Bulk delegated %d', '%s', NULL, NULL, "+
							"'{\"branch\":\"feat/d-%d\",\"lineage\":{\"parentThreadId\":\"thr-bulk-settled-%04d\",\"relationshipToParent\":\"subagent\"},\"metadata\":{\"tokens\":%d,\"summary\":\"bulk delegated child payload\"}}');\n",
						i, i, ts, i, parentIdx, 1500+i,
					)
				default:
					// Settled via JSON archivedAt
					fmt.Fprintf(&seed,
						"INSERT INTO orchestration_v2_projection_threads VALUES ('thr-bulk-jarch-%04d', 'proj-scale', 'Bulk json archived %d', '%s', NULL, NULL, "+
							"'{\"branch\":\"chore/j-%d\",\"archivedAt\":\"2026-12-20T03:00:00Z\",\"metadata\":{\"tokens\":%d,\"summary\":\"bulk json archived payload\"}}');\n",
						i, i, ts, i, 2500+i,
					)
				}
			}
			seed.WriteString("COMMIT;\n")

			//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
			initCmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(userdata, "statev2.sqlite"))
			initCmd.Stdin = strings.NewReader(seed.String())
			if out, err := initCmd.CombinedOutput(); err != nil {
				t.Fatalf("seed 2000-thread sqlite DB failed: %v: %s", err, string(out))
			}

			start := time.Now()
			snap, found, err := ReadT3Snapshot(ctx, userdata, sqlite3Bin, DefaultSQLiteTimeout)
			elapsed := time.Since(start)
			if err != nil || !found {
				t.Fatalf("ReadT3Snapshot failed after %v: found=%v err=%v", elapsed, found, err)
			}
			if elapsed >= 1500*time.Millisecond {
				t.Fatalf("ReadT3Snapshot took %v on 2,000 threads, expected < 1.5s", elapsed)
			}

			if len(snap.Threads) != coreboard.MaxThreads {
				t.Fatalf("expected %d active threads (capped at MaxThreads), got %d", coreboard.MaxThreads, len(snap.Threads))
			}
			for _, th := range snap.Threads {
				if !strings.HasPrefix(th.ThreadID, "thr-active-") {
					t.Fatalf("unexpected inactive thread in snap.Threads: %q", th.ThreadID)
				}
			}

			if len(snap.InactiveThreads) != 1024 {
				t.Fatalf("expected 1024 inactive threads (LIMIT 1024), got %d", len(snap.InactiveThreads))
			}

			inactiveByID := make(map[string]RawInactiveThread, len(snap.InactiveThreads))
			for _, inact := range snap.InactiveThreads {
				if strings.HasPrefix(inact.ThreadID, "thr-active-") {
					t.Fatalf("active thread %q leaked into InactiveThreads", inact.ThreadID)
				}
				if _, dup := inactiveByID[inact.ThreadID]; dup {
					t.Fatalf("duplicate thread_id %q in InactiveThreads", inact.ThreadID)
				}
				inactiveByID[inact.ThreadID] = inact
			}

			// Verify has_subagents and parent_thread_id accuracy.
			coordLineage, ok := inactiveByID["thr-coord-lineage"]
			if !ok || !coordLineage.HasSubagents {
				t.Fatalf("expected thr-coord-lineage in InactiveThreads with HasSubagents=true, got ok=%v row=%+v", ok, coordLineage)
			}
			coordSubagent, ok := inactiveByID["thr-coord-subagent"]
			if !ok || coordSubagent.HasSubagents != tc.withSubagentsTbl {
				t.Fatalf("expected thr-coord-subagent in InactiveThreads with HasSubagents=%v, got ok=%v row=%+v", tc.withSubagentsTbl, ok, coordSubagent)
			}
			plainSettled, ok := inactiveByID["thr-settled-plain"]
			if !ok || plainSettled.HasSubagents {
				t.Fatalf("expected thr-settled-plain in InactiveThreads with HasSubagents=false, got ok=%v row=%+v", ok, plainSettled)
			}
			childRow, ok := inactiveByID["thr-child-of-coord-lineage"]
			if !ok || childRow.HasSubagents || childRow.ParentThreadID == nil || *childRow.ParentThreadID != "thr-coord-lineage" {
				t.Fatalf("unexpected child row: ok=%v row=%+v", ok, childRow)
			}
			for _, mustExist := range []string{"thr-snoozed-scale", "thr-delegated%001", "thr-deleted-scale", "thr-archived-scale"} {
				if _, exists := inactiveByID[mustExist]; !exists {
					t.Fatalf("expected %q in InactiveThreads", mustExist)
				}
			}

			// Verify settled coordinator detection uses HasSubagents accurately for lineage (and subagents table when present).
			_, _, state := collectThreads(&snap, "", "2026-12-22T00:00:00Z")
			if !state.inactiveCoordByProject["proj-coord-lineage"] {
				t.Fatal("expected proj-coord-lineage to be detected as having a settled coordinator")
			}
			if state.inactiveCoordByProject["proj-coord-subagent"] != tc.withSubagentsTbl {
				t.Fatalf("expected proj-coord-subagent inactiveCoordByProject=%v, got %v", tc.withSubagentsTbl, state.inactiveCoordByProject["proj-coord-subagent"])
			}
			if state.inactiveCoordByProject["proj-plain-settled"] {
				t.Fatal("expected proj-plain-settled NOT to be detected as having a settled coordinator")
			}
		})
	}
}

func TestCollectMachineBoardPreservesUUIDProjectIDsAndBenignTitles(t *testing.T) {
	sqlite3Bin := FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not available")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	userdata := filepath.Join(tmp, "userdata")
	if err := os.MkdirAll(userdata, 0o750); err != nil {
		t.Fatalf("mkdir userdata: %v", err)
	}
	projAlphaDir := filepath.Join(tmp, "alpha-growth")
	if err := os.MkdirAll(filepath.Join(projAlphaDir, ".t3-project"), 0o750); err != nil {
		t.Fatalf("mkdir .t3-project: %v", err)
	}
	projMixtapeDir := filepath.Join(tmp, "mixtape")
	if err := os.MkdirAll(projMixtapeDir, 0o750); err != nil {
		t.Fatalf("mkdir mixtape: %v", err)
	}

	const (
		uuidAlpha  = "a1b2c3d4-9e66-4a5e-b747-3d2ea03fee71"
		uuidMCP    = "mcp:e86c0d0b-9e66-4a5e-b747-3d2ea03fee71"
		uuidNoProj = "f0e1d2c3-1111-4222-8333-444455556666"
		gitSHA     = "78c8600131033e08efbd51e95aea9eed3c770025"
	)

	// Seed coord.db with benign Done title + benign note + secret-bearing note.
	coordSQL := fmt.Sprintf(`
CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  workstream TEXT,
  title TEXT,
  details TEXT,
  status TEXT,
  branch TEXT,
  pr_url TEXT,
  verification TEXT,
  completed_at TEXT,
  updated_at TEXT
);
CREATE TABLE notes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  author TEXT,
  task_id TEXT,
  topic TEXT,
  message TEXT,
  created_at TEXT
);
INSERT INTO tasks VALUES (
  'T-146b-cli-board',
  'Board',
  '%s Committed 3 fixes',
  'Verified t3-cd488261-93b130f81a0faf6c cleanly',
  'done',
  'fix/t146b-cli-help-board-redaction-and-mcp-discover',
  'https://github.com/n0mahd/mixtape/pull/245',
  'go test green',
  '2026-12-22T12:00:00Z',
  '2026-12-22T12:00:00Z'
);
INSERT INTO notes (author, task_id, topic, message, created_at) VALUES (
  'worker-1',
  'T-146b-cli-board',
  'T-146b-cli-help-board-redaction',
  '%s Committed 3 fixes on fix/t146b-cli-help-board-redaction-and-mcp-discover',
  '2026-12-22T12:01:00Z'
);
INSERT INTO notes (author, task_id, topic, message, created_at) VALUES (
  'worker-2',
  'T-146b-cli-board',
  'Secret leak check',
  'Captured token ghp_1234567890abcdef1234567890abcdef in trace',
  '2026-12-22T12:02:00Z'
);
`, gitSHA, gitSHA)
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	coordCmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(projAlphaDir, ".t3-project", "coord.db"))
	coordCmd.Stdin = strings.NewReader(coordSQL)
	if out, err := coordCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed coord.db failed: %v: %s", err, string(out))
	}

	// Seed T3 statev2.sqlite with bare UUID and mcp:<uuid> project IDs.
	t3SQL := fmt.Sprintf(`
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
INSERT INTO projection_projects VALUES ('%s', 'alpha-growth', '%s', '2026-12-22T12:00:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('%s', 'mixtape', '%s', '2026-12-22T11:59:00Z', NULL, NULL);
INSERT INTO projection_projects VALUES ('%s', 'No project', '%s', '2026-12-22T11:58:00Z', NULL, NULL);
INSERT INTO orchestration_v2_projection_threads VALUES (
  'a6544253-af22-4cb2-b941-2f73ce8aceeb',
  '%s',
  'T-146b-cli-help-board-redaction',
  '2026-12-22T12:05:00Z',
  NULL,
  NULL,
  '{"branch":"fix/t146b-cli-help-board-redaction-and-mcp-discover"}'
);
`, uuidAlpha, projAlphaDir, uuidMCP, projMixtapeDir, uuidNoProj, tmp, uuidAlpha)
	//nolint:gosec // G204: test seeds a temporary sqlite3 database inside t.TempDir().
	t3Cmd := exec.CommandContext(ctx, sqlite3Bin, filepath.Join(userdata, "statev2.sqlite"))
	t3Cmd.Stdin = strings.NewReader(t3SQL)
	if out, err := t3Cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed statev2.sqlite failed: %v: %s", err, string(out))
	}

	report, err := CollectMachineBoard(ctx, CollectorConfig{
		T3UserdataDir: userdata,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		SQLite3Bin:    sqlite3Bin,
		Now:           func() time.Time { return time.Date(2026, 12, 22, 12, 10, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("CollectMachineBoard: %v", err)
	}

	projByTitle := make(map[string]coreboard.Project, len(report.Projects))
	for _, p := range report.Projects {
		projByTitle[p.Title] = p
	}
	if got := projByTitle["alpha-growth"].ProjectID; got != uuidAlpha {
		t.Errorf("alpha-growth ProjectID = %q, want %q", got, uuidAlpha)
	}
	if got := projByTitle["mixtape"].ProjectID; got != uuidMCP {
		t.Errorf("mixtape ProjectID = %q, want %q", got, uuidMCP)
	}
	if got := projByTitle["No project"].ProjectID; got != uuidNoProj {
		t.Errorf("No project ProjectID = %q, want %q", got, uuidNoProj)
	}

	if len(report.RecentDone) != 1 {
		t.Fatalf("expected 1 RecentDone item, got %+v", report.RecentDone)
	}
	done := report.RecentDone[0]
	wantDoneTitle := gitSHA + " Committed 3 fixes"
	if done.ProjectID != uuidAlpha || done.Title != wantDoneTitle {
		t.Errorf("RecentDone falsely redacted: ProjectID=%q Title=%q (want %q / %q)", done.ProjectID, done.Title, uuidAlpha, wantDoneTitle)
	}
	if done.PRURL == nil || *done.PRURL != "https://github.com/n0mahd/mixtape/pull/245" {
		t.Errorf("RecentDone PRURL dropped/redacted: %+v", done.PRURL)
	}

	if len(report.AgentNotes) != 2 {
		t.Fatalf("expected 2 AgentNotes, got %+v", report.AgentNotes)
	}
	var benignNote, secretNote *coreboard.AgentNote
	for i := range report.AgentNotes {
		n := &report.AgentNotes[i]
		switch n.Author {
		case "worker-1":
			benignNote = n
		case "worker-2":
			secretNote = n
		}
	}
	if benignNote == nil || benignNote.Redacted || benignNote.ProjectID != uuidAlpha || !strings.Contains(benignNote.Message, gitSHA) {
		t.Errorf("benign AgentNote falsely redacted: %+v", benignNote)
	}
	if secretNote == nil || !secretNote.Redacted || strings.Contains(secretNote.Message, "ghp_") || !strings.Contains(secretNote.Message, "••••") {
		t.Errorf("secret-bearing AgentNote not properly redacted: %+v", secretNote)
	}
}
