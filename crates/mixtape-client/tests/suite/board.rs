//! Integration tests for the Live Work Board client collector (`mixtape_client::board`),
//! allowlisted local `t3` action runner, and `/__mixtape__/api/board*` overlay routes.

use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::Arc;
use std::time::Duration;

use axum::http::header;
use mixtape_client::board::{
    ActionError, ActionRunnerConfig, BoardCollectorConfig, collect_machine_board,
    execute_board_action, find_sqlite3_binary,
};
use mixtape_client::config::Paths;
use mixtape_client::t3_overlay::api::{
    BOARD_PREVIEW_CSP, MAX_BOARD_ACTION_BODY_BYTES, T3_DESKTOP_ORIGIN,
};
use mixtape_client::t3_overlay::{OverlayIdentity, OverlayState, UpstreamOrigin, app};
use mixtape_core::board::{
    BOARD_SCHEMA_VERSION, BlockerKind, BoardAction, BoardActionResult, ChecksState,
    MachineBoardReport, PrState, PreviewKind, ThreadStatus, WorkstreamPhase,
};
use serde_json::json;

const FIXTURE_SCHEMA_SQL: &str = r"
PRAGMA journal_mode = WAL;

CREATE TABLE projection_projects (
  project_id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  workspace_root TEXT NOT NULL,
  scripts_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  deleted_at TEXT,
  archived_at TEXT
);

CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  title TEXT NOT NULL,
  default_provider TEXT NOT NULL,
  runtime_mode TEXT NOT NULL,
  interaction_mode TEXT NOT NULL,
  active_provider_thread_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  archived_at TEXT,
  deleted_at TEXT,
  payload_json TEXT NOT NULL
);

CREATE TABLE orchestration_v2_projection_runs (
  run_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  ordinal INTEGER NOT NULL,
  provider TEXT NOT NULL,
  provider_thread_id TEXT,
  status TEXT NOT NULL,
  requested_at TEXT NOT NULL,
  completed_at TEXT,
  payload_json TEXT NOT NULL
);

CREATE TABLE orchestration_v2_projection_subagents (
  subagent_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  run_id TEXT,
  parent_node_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  provider_thread_id TEXT,
  child_thread_id TEXT,
  origin TEXT NOT NULL,
  status TEXT NOT NULL,
  started_at TEXT NOT NULL,
  completed_at TEXT,
  updated_at TEXT NOT NULL,
  payload_json TEXT NOT NULL
);

CREATE TABLE orchestration_v2_projection_runtime_requests (
  runtime_request_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  provider_turn_id TEXT,
  kind TEXT NOT NULL,
  status TEXT NOT NULL,
  created_at TEXT NOT NULL,
  resolved_at TEXT,
  payload_json TEXT NOT NULL
);

CREATE TABLE orchestration_v2_projection_turn_items (
  turn_item_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  run_id TEXT,
  node_id TEXT,
  provider_thread_id TEXT,
  provider_turn_id TEXT,
  parent_item_id TEXT,
  ordinal INTEGER NOT NULL,
  type TEXT NOT NULL,
  status TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  payload_json TEXT NOT NULL
);

CREATE TABLE orchestration_v2_projection_messages (
  message_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  run_id TEXT,
  node_id TEXT,
  role TEXT NOT NULL,
  streaming INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  payload_json TEXT NOT NULL
);

CREATE TABLE workflow_runs (
  run_id TEXT PRIMARY KEY,
  workflow TEXT NOT NULL,
  version INTEGER NOT NULL,
  engine_tag TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  title TEXT NOT NULL,
  status TEXT NOT NULL,
  detail TEXT,
  result_json TEXT,
  pauses INTEGER NOT NULL DEFAULT 0,
  started_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  ended_at TEXT,
  input_json TEXT,
  subject_key TEXT
);

CREATE TABLE workflow_waits (
  run_id TEXT NOT NULL,
  name TEXT NOT NULL,
  workflow TEXT NOT NULL,
  token TEXT NOT NULL,
  key TEXT,
  schema_json TEXT NOT NULL,
  request_json TEXT,
  deadline TEXT,
  opened_at TEXT NOT NULL,
  signalled_at TEXT,
  PRIMARY KEY (run_id, name)
);
";

const SAMPLE_BOARD_MD: &str = r"# Project Board

## Waiting on You
- **Live deploy sign-off:** Ready to deploy v0.12 to hub? [choices: Deploy now | Hold]

## Working (Active Ownership)
| ID | Task | Owned Paths | Branch | Delegate / Thread | Notes |
|---|---|---|---|---|---|
| `T-109b` | Board collector & overlay | `crates/mixtape-client/src/board/` | `feat/work-board-client-collector` | `thread-coord` | In progress |

## Merged (Awaiting Live Deploy)
| ID | Task | PR / Commit | Notes |
|---|---|---|---|
| `T-109a` | Board core & fs | [#135](https://github.com/n0mahd/mixtape/pull/135) | Merged to main; awaiting live deploy |

## Done (Recent)
| ID | Task | PR / Commit | Notes |
|---|---|---|---|
| `T-106` | Per-machine skill controls | [#133](https://github.com/n0mahd/mixtape/pull/133) | Deployed and verified live |
";

fn write_executable_script(path: &Path, body: &str) {
    fs::write(path, body).unwrap();
    fs::set_permissions(path, fs::Permissions::from_mode(0o755)).unwrap();
}

fn fixture_seed_sql(ws_sql: &str, canary_secret: &str) -> String {
    format!(
        r#"
INSERT INTO projection_projects VALUES
  ('proj-mixtape', 'Mixtape', '{ws_sql}', '[]', '2026-12-01T00:00:00Z', '2026-12-11T12:00:00Z', NULL, NULL),
  ('proj-archived', 'Archived', '/tmp/archived', '[]', '2026-12-01T00:00:00Z', '2026-12-10T00:00:00Z', NULL, '2026-12-10T01:00:00Z'),
  ('proj-deleted', 'Deleted', '/tmp/deleted', '[]', '2026-12-01T00:00:00Z', '2026-12-10T00:00:00Z', '2026-12-10T01:00:00Z', NULL);

INSERT INTO orchestration_v2_projection_threads VALUES
  ('thread-coord', 'proj-mixtape', 'Mixtape Coordinator', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:30:00Z', NULL, NULL,
   '{{"branch":"feat/work-board-client-collector","unsettledAt":"2026-12-11T12:20:00Z","pullRequests":[{{"repository":"n0mahd/mixtape","number":137,"url":"https://github.com/n0mahd/mixtape/pull/137","snapshot":{{"state":"open","title":"feat(board): client collector","isDraft":true,"checksState":"passing","reviewDecision":"REVIEW_REQUIRED","headBranch":"feat/work-board-client-collector"}}}}]}}'),
  ('thread-sub-1', 'proj-mixtape', 'Subagent Worker', 'codex', 'default', 'default', NULL,
   '2026-12-11T11:00:00Z', '2026-12-11T12:25:00Z', NULL, NULL,
   '{{"branch":"feat/sub-1","lineage":{{"parentThreadId":"thread-coord","rootThreadId":"thread-coord","relationshipToParent":"subagent"}}}}'),
  ('thread-soft-q', 'proj-mixtape', 'Design Check', 'codex', 'default', 'default', NULL,
   '2026-12-11T11:10:00Z', '2026-12-11T12:20:00Z', NULL, NULL,
   '{{"branch":"feat/ui","unsettledAt":"2026-12-11T12:19:00Z"}}'),
  ('thread-settled', 'proj-mixtape', 'Settled Thread', 'codex', 'default', 'default', NULL,
   '2026-12-11T11:05:00Z', '2026-12-11T12:15:00Z', NULL, NULL,
   '{{"settledOverride":"settled","unsettledAt":"2026-12-11T12:00:00Z"}}'),
  ('thread-archived', 'proj-mixtape', 'Old Archived', 'codex', 'default', 'default', NULL,
   '2026-12-11T09:00:00Z', '2026-12-11T09:00:00Z', '2026-12-11T09:30:00Z', NULL, '{{}}');

INSERT INTO orchestration_v2_projection_runs VALUES
  ('run-coord-1', 'thread-coord', 1, 'codex', NULL, 'running', '2026-12-11T12:00:00Z', NULL, '{{}}'),
  ('run-sub-1', 'thread-sub-1', 1, 'codex', NULL, 'waiting', '2026-12-11T12:00:00Z', NULL, '{{}}'),
  ('run-soft-1', 'thread-soft-q', 1, 'codex', NULL, 'completed', '2026-12-11T12:00:00Z', '2026-12-11T12:19:00Z', '{{}}'),
  ('run-settled-1', 'thread-settled', 1, 'codex', NULL, 'completed', '2026-12-11T12:00:00Z', '2026-12-11T12:14:00Z', '{{}}');

INSERT INTO orchestration_v2_projection_subagents VALUES
  ('sa-1', 'thread-coord', 'run-coord-1', 'n1', 'codex', NULL, 'thread-sub-1', 't3', 'running', '2026-12-11T12:01:00Z', NULL, '2026-12-11T12:25:00Z', '{{}}'),
  ('sa-2', 'thread-coord', 'run-coord-1', 'n1', 'codex', NULL, NULL, 't3', 'completed', '2026-12-11T12:01:00Z', '2026-12-11T12:05:00Z', '2026-12-11T12:05:00Z', '{{}}'),
  ('sa-3', 'thread-coord', 'run-coord-1', 'n1', 'codex', NULL, NULL, 't3', 'completed', '2026-12-11T12:01:00Z', '2026-12-11T12:06:00Z', '2026-12-11T12:06:00Z', '{{}}'),
  ('sa-4', 'thread-coord', 'run-coord-1', 'n1', 'codex', NULL, NULL, 't3', 'failed', '2026-12-11T12:01:00Z', '2026-12-11T12:07:00Z', '2026-12-11T12:07:00Z', '{{}}'),
  ('sa-5', 'thread-coord', 'run-coord-1', 'n1', 'codex', NULL, NULL, 't3', 'cancelled', '2026-12-11T12:01:00Z', '2026-12-11T12:08:00Z', '2026-12-11T12:08:00Z', '{{}}');

INSERT INTO orchestration_v2_projection_runtime_requests VALUES
  ('rr-pending-1', 'thread-coord', 'n1', NULL, 'command', 'pending', '2026-12-11T12:29:00Z', NULL, '{{"title":"Approve git push","reason":"Push branch to origin"}}'),
  ('rr-resolved-1', 'thread-coord', 'n1', NULL, 'user_input', 'resolved', '2026-12-11T12:00:00Z', '2026-12-11T12:01:00Z', '{{"title":"Already answered"}}');

INSERT INTO orchestration_v2_projection_turn_items VALUES
  ('ti-secret-1', 'thread-sub-1', 'run-sub-1', 'n1', NULL, NULL, NULL, 1, 'secret_request', 'waiting', '2026-12-11T12:24:00Z',
   '{{"title":"GitHub API token","label":"GH_TOKEN","reason":"Need token for release","secretValue":"{canary_secret}","value":"{canary_secret}"}}'),
  ('ti-input-1', 'thread-sub-1', 'run-sub-1', 'n1', NULL, NULL, NULL, 2, 'user_input_request', 'waiting', '2026-12-11T12:23:00Z',
   '{{"requestId":"req-ui-1","questions":[{{"id":"q1","question":"Pick target environment?","options":[{{"label":"Staging"}},{{"label":"Production"}}]}}]}}'),
  ('ti-input-done', 'thread-sub-1', 'run-sub-1', 'n1', NULL, NULL, NULL, 3, 'user_input_request', 'completed', '2026-12-11T12:00:00Z',
   '{{"requestId":"req-ui-done","questions":[{{"question":"Old question?"}}]}}'),
  ('ti-hr-1', 'thread-coord', 'run-coord-1', 'n1', NULL, NULL, NULL, 4, 'dynamic_tool', 'completed', '2026-12-11T12:28:00Z',
   '{{"toolName":"t3-code.html_render","output":"{{\"htmlRender\":{{\"attachmentId\":\"att-html-01\",\"title\":\"Board Chart\",\"height\":540}}}}"}}'),
  ('ti-hr-2', 'thread-coord', 'run-coord-1', 'n1', NULL, NULL, NULL, 5, 'dynamic_tool', 'completed', '2026-12-11T12:27:00Z',
   '{{"toolName":"mcp__t3-code__html_render","output":"{{\"htmlRender\":{{\"attachmentId\":\"att-html-02\",\"title\":\"Second Preview\",\"height\":320}}}}"}}'),
  ('ti-hr-sym', 'thread-coord', 'run-coord-1', 'n1', NULL, NULL, NULL, 6, 'dynamic_tool', 'completed', '2026-12-11T12:26:00Z',
   '{{"toolName":"t3-code.html_render","output":"{{\"htmlRender\":{{\"attachmentId\":\"att-sym-01\",\"title\":\"Symlink Escape\",\"height\":400}}}}"}}'),
  ('ti-hr-missing', 'thread-coord', 'run-coord-1', 'n1', NULL, NULL, NULL, 7, 'dynamic_tool', 'completed', '2026-12-11T12:25:00Z',
   '{{"toolName":"t3-code.html_render","output":"{{\"htmlRender\":{{\"attachmentId\":\"att-missing\",\"title\":\"Missing\",\"height\":400}}}}"}}');

INSERT INTO orchestration_v2_projection_messages VALUES
  ('msg-coord-1', 'thread-coord', 'run-coord-1', 'n1', 'assistant', 0, '2026-12-11T12:28:00Z', '2026-12-11T12:28:00Z',
   '{{"text":"Latest screenshot attached. Using token {canary_secret} locally.","attachments":[{{"type":"image","id":"att-img-01","name":"dashboard.png","mimeType":"image/png","sizeBytes":12}}]}}'),
  ('msg-soft-1', 'thread-soft-q', 'run-soft-1', 'n1', 'assistant', 0, '2026-12-11T12:19:00Z', '2026-12-11T12:19:00Z',
   '{{"text":"Both prototypes compiled cleanly.\n\nShould I ship the compact card density?\n[choices: Compact | Comfortable]"}}'),
  ('msg-settled-1', 'thread-settled', 'run-settled-1', 'n1', 'assistant', 0, '2026-12-11T12:14:00Z', '2026-12-11T12:14:00Z',
   '{{"text":"Should I continue?"}}');

INSERT INTO workflow_runs VALUES
  ('wf-run-1', 'release-pipeline', 1, 'v1', 'idem-1', 'Release v0.12', 'waiting', 'Awaiting owner approval', NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, '{{"threadId":"thread-coord"}}', 'pr-137');

INSERT INTO workflow_waits VALUES
  ('wf-run-1', 'deploy-approval', 'release-pipeline', 'tok-1', NULL, '{{}}', '{{"question":"Approve production deploy?","choices":["Approve","Cancel"]}}', NULL, '2026-12-11T12:22:00Z', NULL),
  ('wf-run-1', 'already-done', 'release-pipeline', 'tok-2', NULL, '{{}}', '{{"question":"Done wait"}}', NULL, '2026-12-11T12:10:00Z', '2026-12-11T12:11:00Z');
"#
    )
}

struct BoardFixture {
    tmp: tempfile::TempDir,
    home: PathBuf,
    userdata: PathBuf,
}

impl BoardFixture {
    fn create() -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let userdata = home.join(".t3").join("userdata");
        let attachments = userdata.join("attachments");
        let workspace = tmp.path().join("projects").join("mixtape");

        fs::create_dir_all(&attachments).unwrap();
        fs::create_dir_all(workspace.join(".t3-project")).unwrap();
        fs::write(userdata.join("environment-id"), "env-workstation-01\n").unwrap();
        fs::write(
            workspace.join(".t3-project").join("board.md"),
            SAMPLE_BOARD_MD,
        )
        .unwrap();

        fs::write(
            attachments.join("att-html-01.html"),
            b"<!doctype html><html><body><h1>Board Chart</h1></body></html>",
        )
        .unwrap();
        fs::write(
            attachments.join("att-html-02.html"),
            b"<!doctype html><html><body><p>Second Preview</p></body></html>",
        )
        .unwrap();
        fs::write(attachments.join("att-img-01.png"), b"\x89PNG\r\n\x1a\nfake").unwrap();
        fs::write(
            attachments.join("att-img-02.jpg"),
            b"\xff\xd8\xff\xe0fakejpg",
        )
        .unwrap();
        fs::write(attachments.join("att-img-03.webp"), b"RIFFxxxxWEBP").unwrap();
        let outside_secret = tmp.path().join("outside-secret.html");
        fs::write(&outside_secret, b"<h1>EXFILTRATED</h1>").unwrap();
        symlink(&outside_secret, attachments.join("att-sym-01.html")).unwrap();

        let db_path = userdata.join("statev2.sqlite");
        let sqlite3 = find_sqlite3_binary().expect("sqlite3 CLI must be installed for tests");
        let ws_sql = workspace.to_str().unwrap().replace('\'', "''");
        let canary_secret = format!("{}{}", "ghp_", "1234567890abcdef1234567890abcdef");
        let full_sql = format!(
            "{FIXTURE_SCHEMA_SQL}\n{}",
            fixture_seed_sql(&ws_sql, &canary_secret)
        );

        let status = Command::new(&sqlite3)
            .arg("-init")
            .arg("/dev/null")
            .arg("-bail")
            .arg(&db_path)
            .arg(&full_sql)
            .status()
            .expect("sqlite3 fixture creation should run");
        assert!(status.success(), "sqlite3 fixture setup failed: {status}");

        Self {
            tmp,
            home,
            userdata,
        }
    }
}

#[test]
fn collector_reads_wal_sqlite_board_md_and_honors_merged_not_done() {
    let fx = BoardFixture::create();
    let mut cfg = BoardCollectorConfig::for_home(&fx.home, "Studio Linux");
    cfg.t3_userdata_dir = fx.userdata.clone();

    let report = collect_machine_board(&cfg).expect("collect_machine_board should succeed");
    report.validate().expect("collected report must validate");

    assert_eq!(report.schema_version, BOARD_SCHEMA_VERSION);
    assert_eq!(report.machine_id, "studio-linux");
    assert_eq!(report.machine_name, "Studio Linux");
    assert_eq!(report.environment_id.as_deref(), Some("env-workstation-01"));

    assert_eq!(report.projects.len(), 1);
    assert_eq!(report.projects[0].project_id, "proj-mixtape");
    assert_eq!(report.projects[0].repo_name, "mixtape");
    assert!(report.projects[0].has_board_md);

    // Merged != Done invariant strictly honored.
    assert!(report.workstreams.iter().any(|w| {
        w.id == "T-109a" && w.phase == WorkstreamPhase::MergedAwaitingDeploy && !w.phase.is_done()
    }));
    assert!(
        report
            .workstreams
            .iter()
            .any(|w| w.id == "T-109b" && w.phase == WorkstreamPhase::Working)
    );
    assert_eq!(report.recent_done.len(), 1);
    assert_eq!(report.recent_done[0].id, "T-106");
    assert!(report.recent_done.iter().all(|d| d.id != "T-109a"));

    // Canary secret and symlink target MUST NEVER leak anywhere in the serialized report.
    let serialized = serde_json::to_string(&report).unwrap();
    assert!(
        !serialized.contains("ghp_1234567890"),
        "canary secret leaked into board report: {serialized}"
    );
    assert!(!serialized.contains("EXFILTRATED"));
}

#[test]
fn collector_extracts_threads_subagents_and_verified_previews() {
    let fx = BoardFixture::create();
    let mut cfg = BoardCollectorConfig::for_home(&fx.home, "Studio Linux");
    cfg.t3_userdata_dir = fx.userdata.clone();
    let report = collect_machine_board(&cfg).unwrap();

    assert_eq!(report.threads.len(), 4);
    assert!(
        report
            .threads
            .iter()
            .all(|t| t.thread_id != "thread-archived")
    );

    let coord = report
        .threads
        .iter()
        .find(|t| t.thread_id == "thread-coord")
        .expect("coord thread");
    assert!(coord.is_coordinator);
    assert_eq!(coord.status, ThreadStatus::WaitingOnYou);
    assert_eq!(
        coord.branch.as_deref(),
        Some("feat/work-board-client-collector")
    );
    assert_eq!(coord.subagent_counts.running, 1);
    assert_eq!(coord.subagent_counts.completed, 2);
    assert_eq!(coord.subagent_counts.failed, 1);
    assert_eq!(coord.subagent_counts.total, 5);
    assert_eq!(coord.pull_requests.len(), 1);
    assert_eq!(coord.pull_requests[0].number, 137);
    assert_eq!(coord.pull_requests[0].state, PrState::Open);
    assert!(coord.pull_requests[0].is_draft);
    assert_eq!(coord.pull_requests[0].checks_state, ChecksState::Passing);

    let preview_ids: Vec<&str> = coord
        .previews
        .iter()
        .map(|p| p.attachment_id.as_str())
        .collect();
    assert_eq!(
        preview_ids,
        vec!["att-html-01", "att-html-02", "att-img-01"]
    );
    assert_eq!(coord.previews[0].kind, PreviewKind::HtmlRender);
    assert_eq!(coord.previews[0].height, Some(540));
    assert!(coord.previews[0].size_bytes.unwrap_or(0) > 0);
    assert_eq!(coord.previews[2].kind, PreviewKind::Image);
    assert_eq!(coord.previews[2].mime_type.as_deref(), Some("image/png"));
}

#[test]
fn collector_extracts_blockers_soft_questions_workflow_waits_and_priority_order() {
    let fx = BoardFixture::create();
    let mut cfg = BoardCollectorConfig::for_home(&fx.home, "Studio Linux");
    cfg.t3_userdata_dir = fx.userdata.clone();
    let report = collect_machine_board(&cfg).unwrap();

    let sub = report
        .threads
        .iter()
        .find(|t| t.thread_id == "thread-sub-1")
        .expect("subagent thread");
    assert_eq!(sub.parent_thread_id.as_deref(), Some("thread-coord"));
    assert_eq!(sub.root_thread_id.as_deref(), Some("thread-coord"));
    assert_eq!(sub.relationship.as_deref(), Some("subagent"));
    assert_eq!(sub.blockers.len(), 2);
    let secret_b = sub
        .blockers
        .iter()
        .find(|b| b.kind == BlockerKind::SecretRequest)
        .expect("secret blocker");
    assert!(!secret_b.can_reply_via_cli);
    assert_eq!(secret_b.headline, "GitHub API token");
    let ui_b = sub
        .blockers
        .iter()
        .find(|b| b.kind == BlockerKind::UserInputRequest)
        .expect("user input blocker");
    assert!(ui_b.can_reply_via_cli);
    assert_eq!(ui_b.choices, vec!["Staging", "Production"]);

    let soft_q = report
        .threads
        .iter()
        .find(|t| t.thread_id == "thread-soft-q")
        .expect("soft question thread");
    assert_eq!(soft_q.status, ThreadStatus::WaitingOnYou);
    assert_eq!(soft_q.blockers[0].kind, BlockerKind::AssistantQuestion);
    assert_eq!(soft_q.blockers[0].choices, vec!["Compact", "Comfortable"]);

    let settled = report
        .threads
        .iter()
        .find(|t| t.thread_id == "thread-settled")
        .expect("settled thread");
    assert_eq!(settled.status, ThreadStatus::Completed);
    assert_eq!(settled.blockers.len(), 0);

    let kinds: Vec<BlockerKind> = report.waiting_on_you.iter().map(|n| n.kind).collect();
    assert_eq!(
        kinds,
        vec![
            BlockerKind::ApprovalRequest,
            BlockerKind::SecretRequest,
            BlockerKind::UserInputRequest,
            BlockerKind::WorkflowWait,
            BlockerKind::BoardMdWaiting,
            BlockerKind::AssistantQuestion,
        ]
    );
    let wf_need = report
        .waiting_on_you
        .iter()
        .find(|n| n.kind == BlockerKind::WorkflowWait)
        .expect("workflow wait need");
    assert_eq!(wf_need.workflow_run_id.as_deref(), Some("wf-run-1"));
    assert_eq!(
        wf_need.workflow_wait_name.as_deref(),
        Some("deploy-approval")
    );
    assert_eq!(wf_need.choices, vec!["Approve", "Cancel"]);

    let md_need = report
        .waiting_on_you
        .iter()
        .find(|n| n.kind == BlockerKind::BoardMdWaiting)
        .expect("board.md waiting need");
    assert_eq!(md_need.thread_id, "thread-coord");
    assert_eq!(md_need.choices, vec!["Deploy now", "Hold"]);
    assert!(md_need.can_reply_via_cli);
}

#[test]
fn collector_degrades_gracefully_when_sqlite_missing_and_refuses_symlinks_or_timeouts() {
    let tmp = tempfile::tempdir().unwrap();
    let userdata = tmp.path().join("userdata");
    fs::create_dir_all(&userdata).unwrap();

    let mut cfg = BoardCollectorConfig::for_home(tmp.path(), "Empty Box");
    cfg.t3_userdata_dir = userdata.clone();
    let empty = collect_machine_board(&cfg).expect("missing db should gracefully return empty");
    assert_eq!(empty.projects.len(), 0);
    assert_eq!(empty.threads.len(), 0);
    empty.validate().unwrap();

    let target = tmp.path().join("other.sqlite");
    fs::write(&target, b"").unwrap();
    symlink(&target, userdata.join("statev2.sqlite")).unwrap();
    let err = collect_machine_board(&cfg).unwrap_err();
    assert!(err.contains("symlink"), "{err}");
    fs::remove_file(userdata.join("statev2.sqlite")).unwrap();

    fs::write(userdata.join("statev2.sqlite"), b"").unwrap();
    cfg.sqlite3_bin = Some(tmp.path().join("nonexistent-sqlite3"));
    let fallback = collect_machine_board(&cfg).expect("missing sqlite3 should fallback cleanly");
    assert_eq!(fallback.threads.len(), 0);

    let slow_bin = tmp.path().join("slow-sqlite3");
    write_executable_script(&slow_bin, "#!/bin/sh\nexec sleep 5\n");
    cfg.sqlite3_bin = Some(slow_bin);
    cfg.sqlite_timeout = Duration::from_millis(120);
    let err = collect_machine_board(&cfg).unwrap_err();
    assert!(err.contains("timed out"), "{err}");
}

fn make_recording_fake_t3(dir: &Path) -> (PathBuf, PathBuf, PathBuf) {
    let args_log = dir.join("args.log");
    let stdin_log = dir.join("stdin.log");
    let fake_t3 = dir.join("fake-t3");
    write_executable_script(
        &fake_t3,
        &format!(
            "#!/bin/sh\n: > \"{args}\"\nfor a in \"$@\"; do\n  printf '%s\\n' \"$a\" >> \"{args}\"\ndone\ncat > \"{stdin}\"\nprintf '{{\"message\":\"Sent cleanly\"}}\\n'\n",
            args = args_log.display(),
            stdin = stdin_log.display(),
        ),
    );
    (fake_t3, args_log, stdin_log)
}

#[test]
fn allowlisted_t3_action_runner_executes_all_five_actions_with_stdin_delivery() {
    let tmp = tempfile::tempdir().unwrap();
    let (fake_t3, args_log, stdin_log) = make_recording_fake_t3(tmp.path());
    let mut cfg = ActionRunnerConfig::for_home(tmp.path());
    cfg.t3_bin = Some(fake_t3);

    // 1. ReplyThread delivers message strictly via stdin, NEVER argv.
    let tricky_msg = "--dangerous-flag $(whoami)\nline two with 'quotes'";
    let res = execute_board_action(
        &cfg,
        "act-reply-1",
        &BoardAction::ReplyThread {
            thread_id: "thread-abc-123".into(),
            message: tricky_msg.into(),
        },
    )
    .unwrap();
    assert!(res.ok);
    assert_eq!(res.message, "Sent cleanly");
    let recorded_args = fs::read_to_string(&args_log).unwrap();
    assert_eq!(recorded_args, "thread\nsend\n--json\nthread-abc-123\n-\n");
    assert!(!recorded_args.contains("dangerous-flag"));
    assert_eq!(fs::read_to_string(&stdin_log).unwrap(), tricky_msg);

    // 2. SignalWorkflow exact argv with idempotency key.
    let _ = execute_board_action(
        &cfg,
        "act-sig-1",
        &BoardAction::SignalWorkflow {
            run_id: "wf-run-1".into(),
            wait_name: "deploy-approval".into(),
            value_json: r#"{"choice":"Approve"}"#.into(),
            idempotency_key: Some("idem-42".into()),
        },
    )
    .unwrap();
    assert_eq!(
        fs::read_to_string(&args_log).unwrap(),
        "workflow\nsignal\n--run\nwf-run-1\n--wait\ndeploy-approval\n--id\nidem-42\n{\"choice\":\"Approve\"}\n"
    );

    // 3. WithdrawWorkflow normal reason AND leading-dash reason (flag-safe).
    let _ = execute_board_action(
        &cfg,
        "act-wd-1",
        &BoardAction::WithdrawWorkflow {
            run_id: "wf-run-1".into(),
            wait_name: "deploy-approval".into(),
            reason: Some("Owner skipped".into()),
        },
    )
    .unwrap();
    assert_eq!(
        fs::read_to_string(&args_log).unwrap(),
        "workflow\nwithdraw\n--run\nwf-run-1\n--wait\ndeploy-approval\n--reason\nOwner skipped\n--json\n"
    );
    let _ = execute_board_action(
        &cfg,
        "act-wd-2",
        &BoardAction::WithdrawWorkflow {
            run_id: "wf-run-1".into(),
            wait_name: "deploy-approval".into(),
            reason: Some("--help".into()),
        },
    )
    .unwrap();
    assert_eq!(
        fs::read_to_string(&args_log).unwrap(),
        "workflow\nwithdraw\n--run\nwf-run-1\n--wait\ndeploy-approval\n--reason=--help\n--json\n"
    );

    // 4. ResumeWorkflow & CancelWorkflow.
    let _ = execute_board_action(
        &cfg,
        "act-res-1",
        &BoardAction::ResumeWorkflow {
            run_id: "wf-run-1".into(),
        },
    )
    .unwrap();
    assert_eq!(
        fs::read_to_string(&args_log).unwrap(),
        "workflow\nresume\nwf-run-1\n--json\n"
    );

    let _ = execute_board_action(
        &cfg,
        "act-can-1",
        &BoardAction::CancelWorkflow {
            run_id: "wf-run-1".into(),
            reason: Some("No longer needed".into()),
        },
    )
    .unwrap();
    assert_eq!(
        fs::read_to_string(&args_log).unwrap(),
        "workflow\ncancel\nwf-run-1\n--reason\nNo longer needed\n--json\n"
    );
}

#[test]
fn allowlisted_t3_action_runner_rejects_flag_injection_sanitizes_and_times_out() {
    let tmp = tempfile::tempdir().unwrap();
    let (fake_t3, args_log, _) = make_recording_fake_t3(tmp.path());
    let mut cfg = ActionRunnerConfig::for_home(tmp.path());
    cfg.t3_bin = Some(fake_t3);

    for bad in [
        BoardAction::ReplyThread {
            thread_id: "--exec".into(),
            message: "hi".into(),
        },
        BoardAction::SignalWorkflow {
            run_id: "wf-1".into(),
            wait_name: "w-1".into(),
            value_json: "--flag".into(),
            idempotency_key: None,
        },
        BoardAction::ResumeWorkflow {
            run_id: "../escape".into(),
        },
        BoardAction::ReplyThread {
            thread_id: "t-1".into(),
            message: "bad\0nul".into(),
        },
    ] {
        let err = execute_board_action(&cfg, "act-bad", &bad).unwrap_err();
        assert!(matches!(err, ActionError::Validation(_)), "{err:?}");
        assert!(
            !args_log.exists(),
            "fake_t3 must NEVER be spawned when validation fails"
        );
    }

    let leaky_t3 = tmp.path().join("leaky-t3");
    let leak_tok = format!("{}{}", "ghp_", "abcdef1234567890abcdef1234567890");
    write_executable_script(
        &leaky_t3,
        &format!("#!/bin/sh\necho 'auth failed with {leak_tok}' >&2\nexit 1\n"),
    );
    cfg.t3_bin = Some(leaky_t3);
    let fail_res = execute_board_action(
        &cfg,
        "act-fail",
        &BoardAction::ResumeWorkflow {
            run_id: "wf-1".into(),
        },
    )
    .unwrap();
    assert!(!fail_res.ok);
    assert!(
        !fail_res.message.contains("ghp_abcdef"),
        "secret leaked in action result: {}",
        fail_res.message
    );

    let slow_t3 = tmp.path().join("slow-t3");
    write_executable_script(&slow_t3, "#!/bin/sh\nexec sleep 5\n");
    cfg.t3_bin = Some(slow_t3);
    cfg.timeout = Duration::from_millis(120);
    let timeout_res = execute_board_action(
        &cfg,
        "act-timeout",
        &BoardAction::ResumeWorkflow {
            run_id: "wf-1".into(),
        },
    )
    .unwrap();
    assert!(!timeout_res.ok);
    assert!(
        timeout_res.message.contains("timed out"),
        "{}",
        timeout_res.message
    );
}

struct BoardOverlayServer {
    _fx: BoardFixture,
    base: String,
    auth: String,
    stdin_log: PathBuf,
    client: reqwest::Client,
    _handle: tokio::task::JoinHandle<()>,
}

async fn spawn_board_overlay() -> BoardOverlayServer {
    let fx = BoardFixture::create();
    let paths = Paths::new(&fx.home);
    let (fake_t3, _, stdin_log) = make_recording_fake_t3(fx.tmp.path());

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token = identity.api_token().to_owned();
    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::fixed("http://127.0.0.1:1", port),
        port,
    )
    .unwrap();
    state.disable_local_sync = true;
    state.t3_userdata_override = Some(fx.userdata.clone());
    state.board_t3_bin_override = Some(fake_t3);
    let state = Arc::new(state);
    let router = app(Arc::clone(&state));
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });

    let client = reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();

    BoardOverlayServer {
        _fx: fx,
        base: format!("http://127.0.0.1:{port}/__mixtape__/api"),
        auth: format!("Bearer {token}"),
        stdin_log,
        client,
        _handle: handle,
    }
}

#[tokio::test]
async fn overlay_board_routes_enforce_auth_and_cache_snapshot() {
    let srv = spawn_board_overlay().await;

    for path in ["/board", "/board/preview/att-html-01.html"] {
        let no_auth = srv
            .client
            .get(format!("{}{path}", srv.base))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .send()
            .await
            .unwrap();
        assert_eq!(
            no_auth.status(),
            reqwest::StatusCode::UNAUTHORIZED,
            "{path}"
        );

        let bad_origin = srv
            .client
            .get(format!("{}{path}", srv.base))
            .header(header::ORIGIN, "https://evil.example")
            .header(header::AUTHORIZATION, &srv.auth)
            .send()
            .await
            .unwrap();
        assert_eq!(
            bad_origin.status(),
            reqwest::StatusCode::FORBIDDEN,
            "{path}"
        );
    }
    let post_no_auth = srv
        .client
        .post(format!("{}/board/action", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .json(&json!({"type": "resume_workflow", "run_id": "wf-1"}))
        .send()
        .await
        .unwrap();
    assert_eq!(post_no_auth.status(), reqwest::StatusCode::UNAUTHORIZED);

    let board_resp = srv
        .client
        .get(format!("{}/board", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .send()
        .await
        .unwrap();
    assert_eq!(board_resp.status(), reqwest::StatusCode::OK);
    let report: MachineBoardReport = board_resp.json().await.unwrap();
    report.validate().unwrap();
    assert_eq!(report.projects.len(), 1);
    assert!(
        report
            .workstreams
            .iter()
            .any(|w| { w.id == "T-109a" && w.phase == WorkstreamPhase::MergedAwaitingDeploy })
    );

    let cached: MachineBoardReport = srv
        .client
        .get(format!("{}/board", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(cached.collected_at, report.collected_at);
}

#[tokio::test]
async fn overlay_board_action_route_executes_validates_and_enforces_body_cap() {
    let srv = spawn_board_overlay().await;

    let act_resp = srv
        .client
        .post(format!("{}/board/action", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .json(&json!({
            "type": "reply_thread",
            "thread_id": "thread-coord",
            "message": "Ship compact density"
        }))
        .send()
        .await
        .unwrap();
    assert_eq!(act_resp.status(), reqwest::StatusCode::OK);
    let act_result: BoardActionResult = act_resp.json().await.unwrap();
    assert!(act_result.ok);
    assert_eq!(
        fs::read_to_string(&srv.stdin_log).unwrap(),
        "Ship compact density"
    );

    let bad_act = srv
        .client
        .post(format!("{}/board/action", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .json(&json!({
            "type": "reply_thread",
            "thread_id": "--flag-inject",
            "message": "nope"
        }))
        .send()
        .await
        .unwrap();
    assert_eq!(bad_act.status(), reqwest::StatusCode::BAD_REQUEST);

    let too_big = srv
        .client
        .post(format!("{}/board/action", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .header(header::CONTENT_TYPE, "application/json")
        .body(vec![b'a'; MAX_BOARD_ACTION_BODY_BYTES + 128])
        .send()
        .await
        .unwrap();
    assert_eq!(too_big.status(), reqwest::StatusCode::PAYLOAD_TOO_LARGE);
}

#[tokio::test]
async fn overlay_board_preview_enforces_sandbox_csp_mime_and_symlink_refusal() {
    let srv = spawn_board_overlay().await;

    for (file, expected_ct, expected_prefix) in [
        (
            "att-html-01.html",
            "text/html; charset=utf-8",
            b"<!doctype html>".as_slice(),
        ),
        ("att-img-01.png", "image/png", b"\x89PNG".as_slice()),
        ("att-img-02.jpg", "image/jpeg", b"\xff\xd8\xff".as_slice()),
        ("att-img-03.webp", "image/webp", b"RIFF".as_slice()),
    ] {
        let resp = srv
            .client
            .get(format!("{}/board/preview/{file}", srv.base))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, &srv.auth)
            .send()
            .await
            .unwrap();
        assert_eq!(resp.status(), reqwest::StatusCode::OK, "{file}");
        let headers = resp.headers().clone();
        let csp = headers
            .get(header::CONTENT_SECURITY_POLICY)
            .expect("CSP header must be present")
            .to_str()
            .unwrap();
        assert_eq!(csp, BOARD_PREVIEW_CSP);
        assert!(
            !csp.contains("allow-same-origin"),
            "preview CSP must NEVER allow-same-origin: {csp}"
        );
        assert_eq!(headers.get(header::CONTENT_TYPE).unwrap(), expected_ct);
        assert_eq!(
            headers.get(header::X_CONTENT_TYPE_OPTIONS).unwrap(),
            "nosniff"
        );
        assert_eq!(headers.get(header::REFERRER_POLICY).unwrap(), "no-referrer");
        assert_eq!(
            headers.get(header::CACHE_CONTROL).unwrap(),
            "private, no-store"
        );
        let bytes = resp.bytes().await.unwrap();
        assert!(bytes.starts_with(expected_prefix), "{file}");
    }

    for bad in [
        "att-html-01.svg",
        "att-html-01.HTML",
        "-flag.html",
        "a.b.html",
    ] {
        let resp = srv
            .client
            .get(format!("{}/board/preview/{bad}", srv.base))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, &srv.auth)
            .send()
            .await
            .unwrap();
        assert_eq!(resp.status(), reqwest::StatusCode::BAD_REQUEST, "{bad}");
    }

    for missing in ["att-sym-01.html", "does-not-exist.html"] {
        let resp = srv
            .client
            .get(format!("{}/board/preview/{missing}", srv.base))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, &srv.auth)
            .send()
            .await
            .unwrap();
        assert_eq!(resp.status(), reqwest::StatusCode::NOT_FOUND, "{missing}");
    }
}
