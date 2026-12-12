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
    BOARD_PREVIEW_CSP, BOARD_PREVIEW_GRANT_TTL_SECS, MAX_BOARD_ACTION_BODY_BYTES, T3_DESKTOP_ORIGIN,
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
            .stdout(std::process::Stdio::null())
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

    assert_eq!(report.threads.len(), 3);
    assert!(
        report
            .threads
            .iter()
            .all(|t| t.thread_id != "thread-archived" && t.thread_id != "thread-settled")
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

    // Settled thread is completely excluded from both `threads` and `waiting_on_you`.
    assert!(
        report
            .threads
            .iter()
            .all(|t| t.thread_id != "thread-settled")
    );
    assert!(
        report
            .waiting_on_you
            .iter()
            .all(|n| n.thread_id != "thread-settled")
    );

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

    // Nit #1: symlinked parent t3_userdata_dir (with or without trailing `/`) is refused.
    fs::write(userdata.join("statev2.sqlite"), b"").unwrap();
    let userdata_link = tmp.path().join("userdata-link");
    symlink(&userdata, &userdata_link).unwrap();
    for bad_dir in [
        userdata_link.clone(),
        PathBuf::from(format!("{}/", userdata_link.display())),
    ] {
        let mut sym_cfg = cfg.clone();
        sym_cfg.t3_userdata_dir = bad_dir;
        let err = collect_machine_board(&sym_cfg).unwrap_err();
        assert!(err.contains("symlink"), "{err}");
    }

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

    // 2. SignalWorkflow exact argv with idempotency key and `--` end-of-options separator.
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
        "workflow\nsignal\n--run\nwf-run-1\n--wait\ndeploy-approval\n--id\nidem-42\n--\n{\"choice\":\"Approve\"}\n"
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
fn allowlisted_t3_action_runner_protects_negative_signal_value_and_base_dir() {
    let tmp = tempfile::tempdir().unwrap();
    let (fake_t3, args_log, _) = make_recording_fake_t3(tmp.path());
    let mut cfg = ActionRunnerConfig::for_home(tmp.path());
    cfg.t3_bin = Some(fake_t3);
    cfg.base_dir = Some(PathBuf::from("-weird-dir"));

    // Blocking #3 regression: negative JSON number (`-1`) MUST follow `--` so CLI never
    // misparses it as an option flag; Nit #5: `--base-dir=<dir>` is passed defensively.
    let res = execute_board_action(
        &cfg,
        "act-sig-neg",
        &BoardAction::SignalWorkflow {
            run_id: "wf-run-1".into(),
            wait_name: "score".into(),
            value_json: "-1".into(),
            idempotency_key: None,
        },
    )
    .unwrap();
    assert!(res.ok);
    assert_eq!(
        fs::read_to_string(&args_log).unwrap(),
        "workflow\nsignal\n--base-dir=-weird-dir\n--run\nwf-run-1\n--wait\nscore\n--\n-1\n"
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
        timeout_res.message.contains("timed out after 120ms"),
        "expected sub-second ms timeout formatting, got: {}",
        timeout_res.message
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn collector_tolerates_html_render_timeout_bounds_tails_and_handles_uppercase_secret_kind() {
    let fx = BoardFixture::create();
    let sqlite3 = find_sqlite3_binary().expect("sqlite3 CLI must be installed");
    let db_path = fx.userdata.join("statev2.sqlite");

    // Add an uppercase `SECRET` runtime request, a non-question active completed thread, and
    // long (>10 KiB) assistant messages on both a question-candidate thread and a non-question
    // thread.
    let long_prefix = "Earlier build log line completed cleanly. ".repeat(300);
    let soft_long_text = format!(
        "{long_prefix}\n\nShould we roll out the new preview grants now?\n[choices: Ship | Hold]"
    );
    let summary_long_text =
        format!("{long_prefix}\n\nFinal clean summary paragraph for the active thread.");
    let secret_canary = format!("{}{}", "sk-proj-", "supersecretcanary1234567890abcdef");
    let extra_sql = format!(
        "INSERT INTO orchestration_v2_projection_runtime_requests VALUES \
           ('rr-upper-secret', 'thread-coord', 'n1', NULL, 'SECRET', 'pending', '2026-12-11T12:29:30Z', NULL, \
            '{{\"title\":\"Prod API Key\",\"prompt\":\"{secret_canary}\",\"command\":\"echo {secret_canary}\",\"options\":[\"{secret_canary}\"]}}');\n\
         INSERT INTO orchestration_v2_projection_threads VALUES \
           ('thread-summary', 'proj-mixtape', 'Summary Thread', 'codex', 'default', 'default', NULL, \
            '2026-12-11T11:05:00Z', '2026-12-11T12:15:00Z', NULL, NULL, '{{}}');\n\
         INSERT INTO orchestration_v2_projection_runs VALUES \
           ('run-summary-1', 'thread-summary', 1, 'codex', NULL, 'completed', '2026-12-11T12:00:00Z', '2026-12-11T12:14:00Z', '{{}}');\n\
         INSERT INTO orchestration_v2_projection_messages VALUES \
           ('msg-summary-1', 'thread-summary', 'run-summary-1', 'n1', 'assistant', 0, '2026-12-11T12:14:00Z', '2026-12-11T12:14:00Z', json_object('text', '{summary}'));\n\
         UPDATE orchestration_v2_projection_messages SET payload_json = json_object('text', '{soft}') WHERE message_id = 'msg-soft-1';\n",
        soft = soft_long_text.replace('\'', "''"),
        summary = summary_long_text.replace('\'', "''"),
    );
    let status = Command::new(&sqlite3)
        .arg("-init")
        .arg("/dev/null")
        .arg("-bail")
        .arg(&db_path)
        .arg(&extra_sql)
        .status()
        .unwrap();
    assert!(status.success());

    // Wrapper sqlite3 script that hangs ONLY on the best-effort `html_render` query so we prove
    // Blocking #1: a slow/timed-out preview scan NEVER fails core board collection.
    let wrapper = fx.tmp.path().join("sqlite3-slow-html-render");
    write_executable_script(
        &wrapper,
        &format!(
            "#!/bin/sh\nsql=$(cat)\ncase \"$sql\" in\n  *\"'html_render'\"*)\n    exec sleep 5\n    ;;\nesac\nprintf '%s' \"$sql\" | exec \"{real}\" \"$@\"\n",
            real = sqlite3.display(),
        ),
    );

    let mut cfg = BoardCollectorConfig::for_home(&fx.home, "Studio Linux");
    cfg.t3_userdata_dir = fx.userdata.clone();
    cfg.sqlite3_bin = Some(wrapper);
    cfg.sqlite_timeout = Duration::from_millis(600);

    let report = collect_machine_board(&cfg)
        .expect("core board collection must succeed even when html_render query times out");
    report.validate().unwrap();

    // Core threads, blockers, and image previews are intact; only html_render previews degraded.
    let coord = report
        .threads
        .iter()
        .find(|t| t.thread_id == "thread-coord")
        .expect("coord thread");
    assert!(
        coord
            .previews
            .iter()
            .any(|p| p.attachment_id == "att-img-01" && p.kind == PreviewKind::Image),
        "image preview from assistant_message should remain intact"
    );
    assert!(
        coord
            .previews
            .iter()
            .all(|p| p.kind != PreviewKind::HtmlRender),
        "timed-out html_render query should cleanly yield no HTML previews"
    );

    // Nit #3: uppercase `SECRET` runtime request must NEVER expose prompt/command/options.
    let serialized = serde_json::to_string(&report).unwrap();
    assert!(
        !serialized.contains(&secret_canary),
        "uppercase SECRET runtime request leaked secret fields: {serialized}"
    );
    assert!(
        coord
            .blockers
            .iter()
            .any(|b| b.kind == BlockerKind::SecretRequest && b.headline == "Prod API Key")
    );

    // Blocking #2 + Nit #4: question-candidate thread still classifies trailing question from
    // its 8 KiB tail, and non-question thread gets a clean trailing paragraph snippet (no mid-word cut),
    // while `thread-settled` remains excluded.
    let soft = report
        .threads
        .iter()
        .find(|t| t.thread_id == "thread-soft-q")
        .expect("soft question thread");
    assert_eq!(soft.status, ThreadStatus::WaitingOnYou);
    assert_eq!(soft.blockers[0].kind, BlockerKind::AssistantQuestion);
    assert_eq!(soft.blockers[0].choices, vec!["Ship", "Hold"]);

    let summary = report
        .threads
        .iter()
        .find(|t| t.thread_id == "thread-summary")
        .expect("summary thread");
    assert_eq!(
        summary.last_assistant_snippet.as_deref(),
        Some("Final clean summary paragraph for the active thread.")
    );
    assert!(
        report
            .threads
            .iter()
            .all(|t| t.thread_id != "thread-settled")
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn collector_filters_settled_and_actively_snoozed_threads_and_waits() {
    let fx = BoardFixture::create();
    let sqlite3 = find_sqlite3_binary().expect("sqlite3 CLI must be installed");
    let db_path = fx.userdata.join("statev2.sqlite");

    // Seed comprehensive settled / re-unsettled / snoozed / subagent / workflow_wait edge cases:
    // 1. `thread-settled` (settledOverride='settled') gets unresolved runtime_request,
    //    blocker_turn_item, workflow_wait, and open PR -> completely excluded.
    // 2. Auto-settled threads (`settledAt` with no `unsettledAt`, and `settledAt >= unsettledAt`)
    //    -> excluded.
    // 3. Re-unsettled threads (`settledOverride='unsettled'` with old `settledAt`,
    //    `unsettledAt > settledAt`, and brand-new all-NULL) -> included!
    // 4. Finished child subagent with `settledOverride='settled'` is NOT emitted as a standalone
    //    thread, while parent `thread-coord`'s `subagent_counts` still counts it!
    // 5. Active future snooze (`9999-12-31T23:59:59.000Z`) with blocker + workflow_wait + open PR
    //    -> excluded; expired past snooze (`2020-01-01T00:00:00.000Z`) -> included & eligible for
    //    question classification + workflow_wait!
    // 6. Standalone non-thread workflow_wait -> included; workflow_wait tied to deleted/archived/
    //    settled/snoozed thread (via input_json.threadId or subject_key) -> excluded.
    // 7. Percent-encoded delegated-task subagent thread IDs -> filtered in SQL.
    let extra_sql = r#"
INSERT INTO orchestration_v2_projection_threads VALUES
  ('thread-auto-settled-null', 'proj-mixtape', 'Auto Settled Null', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:28:00Z', NULL, NULL,
   '{"settledAt":"2026-12-11T12:20:00.000Z"}'),
  ('thread-auto-settled-ge', 'proj-mixtape', 'Auto Settled GE', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:27:00Z', NULL, NULL,
   '{"settledAt":"2026-12-11T12:20:00.500Z","unsettledAt":"2026-12-11T12:20:00Z"}'),
  ('thread-reunsettled-override', 'proj-mixtape', 'Re-unsettled Override', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:26:00Z', NULL, NULL,
   '{"settledOverride":"unsettled","settledAt":"2026-12-11T12:00:00.000Z"}'),
  ('thread-reunsettled-ts', 'proj-mixtape', 'Re-unsettled Timestamp', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:25:30Z', NULL, NULL,
   '{"settledAt":"2026-12-11T12:00:00Z","unsettledAt":"2026-12-11T12:00:00.500Z"}'),
  ('thread-brand-new', 'proj-mixtape', 'Brand New Thread', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:25:15Z', NULL, NULL,
   '{}'),
  ('thread-sub-settled', 'proj-mixtape', 'Finished Settled Subagent', 'codex', 'default', 'default', NULL,
   '2026-12-11T11:00:00Z', '2026-12-11T12:29:00Z', NULL, NULL,
   '{"settledOverride":"settled","settledAt":"2026-12-11T12:29:00Z","lineage":{"parentThreadId":"thread-coord","rootThreadId":"thread-coord","relationshipToParent":"subagent"}}'),
  ('thread:delegated-task:foo%20bar', 'proj-mixtape', 'Percent Encoded Subagent', 'codex', 'default', 'default', NULL,
   '2026-12-11T11:00:00Z', '2026-12-11T12:31:00Z', NULL, NULL,
   '{"lineage":{"parentThreadId":"thread-coord","rootThreadId":"thread-coord","relationshipToParent":"subagent"}}'),
  ('thread-snoozed-future', 'proj-mixtape', 'Snoozed Project — Coordinator', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:29:30Z', NULL, NULL,
   '{"unsettledAt":"2026-12-11T12:00:00Z","snoozedUntil":"9999-12-31T23:59:59.000Z","pullRequests":[{"repository":"n0mahd/mixtape","number":199,"url":"https://github.com/n0mahd/mixtape/pull/199","snapshot":{"state":"open"}}]}'),
  ('thread-snoozed-expired', 'proj-mixtape', 'Woken Up Snoozed Thread', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:24:00Z', NULL, NULL,
   '{"unsettledAt":"2026-12-11T12:00:00Z","snoozedUntil":"2020-01-01T00:00:00.000Z"}'),
  ('thread-deleted', 'proj-mixtape', 'Deleted Thread', 'codex', 'default', 'default', NULL,
   '2026-12-11T10:00:00Z', '2026-12-11T12:20:00Z', NULL, '2026-12-11T12:21:00Z', '{}');

UPDATE orchestration_v2_projection_threads
SET payload_json = '{"settledOverride":"settled","unsettledAt":"2026-12-11T12:00:00Z","pullRequests":[{"repository":"n0mahd/mixtape","number":188,"url":"https://github.com/n0mahd/mixtape/pull/188","snapshot":{"state":"open"}}]}'
WHERE thread_id = 'thread-settled';

INSERT INTO orchestration_v2_projection_runs VALUES
  ('run-reunsettled-1', 'thread-reunsettled-override', 1, 'codex', NULL, 'completed', '2026-12-11T12:00:00Z', '2026-12-11T12:26:00Z', '{}'),
  ('run-reunsettled-2', 'thread-reunsettled-ts', 1, 'codex', NULL, 'completed', '2026-12-11T12:00:00Z', '2026-12-11T12:25:30Z', '{}'),
  ('run-brand-new', 'thread-brand-new', 1, 'codex', NULL, 'running', '2026-12-11T12:25:00Z', NULL, '{}'),
  ('run-snoozed-future', 'thread-snoozed-future', 1, 'codex', NULL, 'completed', '2026-12-11T12:00:00Z', '2026-12-11T12:29:30Z', '{}'),
  ('run-snoozed-expired', 'thread-snoozed-expired', 1, 'codex', NULL, 'completed', '2026-12-11T12:00:00Z', '2026-12-11T12:24:00Z', '{}');

INSERT INTO orchestration_v2_projection_subagents VALUES
  ('sa-settled-child', 'thread-coord', 'run-coord-1', 'n1', 'codex', NULL, 'thread-sub-settled', 't3', 'completed', '2026-12-11T12:01:00Z', '2026-12-11T12:29:00Z', '2026-12-11T12:29:00Z', '{}');

INSERT INTO orchestration_v2_projection_runtime_requests VALUES
  ('rr-settled-stale', 'thread-settled', 'n1', NULL, 'command', 'pending', '2026-12-11T12:29:00Z', NULL, '{"title":"Stale approval on settled thread"}'),
  ('rr-snoozed-stale', 'thread-snoozed-future', 'n1', NULL, 'command', 'pending', '2026-12-11T12:29:00Z', NULL, '{"title":"Approval on snoozed thread"}');

INSERT INTO orchestration_v2_projection_turn_items VALUES
  ('ti-settled-stale', 'thread-settled', 'run-settled-1', 'n1', NULL, NULL, NULL, 1, 'user_input_request', 'waiting', '2026-12-11T12:28:00Z',
   '{"requestId":"req-settled-1","questions":[{"question":"Stale settled input?"}]}'),
  ('ti-snoozed-stale', 'thread-snoozed-future', 'run-snoozed-future', 'n1', NULL, NULL, NULL, 1, 'user_input_request', 'waiting', '2026-12-11T12:28:00Z',
   '{"requestId":"req-snoozed-1","questions":[{"question":"Snoozed input?"}]}');

INSERT INTO orchestration_v2_projection_messages VALUES
  ('msg-snoozed-expired', 'thread-snoozed-expired', 'run-snoozed-expired', 'n1', 'assistant', 0, '2026-12-11T12:24:00Z', '2026-12-11T12:24:00Z',
   '{"text":"Snooze timer elapsed.\n\nShould I resume the migration now?\n[choices: Resume | Skip]"}');

INSERT INTO workflow_runs VALUES
  ('wf-settled-in', 'release-pipeline', 1, 'v1', 'idem-s1', 'Settled via input', 'waiting', NULL, NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, '{"threadId":"thread-settled"}', NULL),
  ('wf-settled-subj', 'release-pipeline', 1, 'v1', 'idem-s2', 'Settled via subject', 'waiting', NULL, NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, NULL, 'thread-auto-settled-null'),
  ('wf-snoozed', 'release-pipeline', 1, 'v1', 'idem-s3', 'Snoozed workflow', 'waiting', NULL, NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, '{"threadId":"thread-snoozed-future"}', NULL),
  ('wf-deleted', 'release-pipeline', 1, 'v1', 'idem-s4', 'Deleted workflow', 'waiting', NULL, NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, '{"threadId":"thread-deleted"}', NULL),
  ('wf-archived', 'release-pipeline', 1, 'v1', 'idem-s5', 'Archived workflow', 'waiting', NULL, NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, NULL, 'thread-archived'),
  ('wf-expired-snooze', 'release-pipeline', 1, 'v1', 'idem-s6', 'Woken workflow', 'waiting', NULL, NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, '{"threadId":"thread-snoozed-expired"}', NULL),
  ('wf-standalone', 'nightly-audit', 1, 'v1', 'idem-s7', 'Standalone workflow', 'waiting', NULL, NULL, 0, '2026-12-11T12:00:00Z', '2026-12-11T12:22:00Z', NULL, '{}', 'non-thread-subject');

INSERT INTO workflow_waits VALUES
  ('wf-settled-in', 'gate', 'release-pipeline', 't-s1', NULL, '{}', '{"question":"Settled wait?"}', NULL, '2026-12-11T12:22:00Z', NULL),
  ('wf-settled-subj', 'gate', 'release-pipeline', 't-s2', NULL, '{}', '{"question":"Auto-settled wait?"}', NULL, '2026-12-11T12:22:00Z', NULL),
  ('wf-snoozed', 'gate', 'release-pipeline', 't-s3', NULL, '{}', '{"question":"Snoozed wait?"}', NULL, '2026-12-11T12:22:00Z', NULL),
  ('wf-deleted', 'gate', 'release-pipeline', 't-s4', NULL, '{}', '{"question":"Deleted wait?"}', NULL, '2026-12-11T12:22:00Z', NULL),
  ('wf-archived', 'gate', 'release-pipeline', 't-s5', NULL, '{}', '{"question":"Archived wait?"}', NULL, '2026-12-11T12:22:00Z', NULL),
  ('wf-expired-snooze', 'gate', 'release-pipeline', 't-s6', NULL, '{}', '{"question":"Woken wait?"}', NULL, '2026-12-11T12:22:00Z', NULL),
  ('wf-standalone', 'gate', 'nightly-audit', 't-s7', NULL, '{}', '{"question":"Standalone wait?"}', NULL, '2026-12-11T12:22:00Z', NULL);
"#;

    let status = Command::new(&sqlite3)
        .arg("-init")
        .arg("/dev/null")
        .arg("-bail")
        .arg(&db_path)
        .arg(extra_sql)
        .status()
        .unwrap();
    assert!(status.success(), "extra fixture SQL failed: {status}");

    let mut cfg = BoardCollectorConfig::for_home(&fx.home, "Studio Linux");
    cfg.t3_userdata_dir = fx.userdata.clone();
    let report = collect_machine_board(&cfg).expect("collect_machine_board should succeed");
    report.validate().expect("report must validate");

    let thread_ids: Vec<&str> = report
        .threads
        .iter()
        .map(|t| t.thread_id.as_str())
        .collect();

    // Excluded threads (settled override, auto-settled, settled subagent, percent-encoded, snoozed, deleted, archived).
    for excluded in [
        "thread-settled",
        "thread-auto-settled-null",
        "thread-auto-settled-ge",
        "thread-sub-settled",
        "thread:delegated-task:foo%20bar",
        "thread-snoozed-future",
        "thread-deleted",
        "thread-archived",
    ] {
        assert!(
            !thread_ids.contains(&excluded),
            "expected `{excluded}` to be excluded from threads, got: {thread_ids:?}"
        );
        assert!(
            report
                .waiting_on_you
                .iter()
                .all(|n| n.thread_id != excluded),
            "expected `{excluded}` to be excluded from waiting_on_you"
        );
    }

    // Included threads (re-unsettled override, re-unsettled timestamp, brand-new, expired snooze).
    for included in [
        "thread-coord",
        "thread-sub-1",
        "thread-soft-q",
        "thread-reunsettled-override",
        "thread-reunsettled-ts",
        "thread-brand-new",
        "thread-snoozed-expired",
    ] {
        assert!(
            thread_ids.contains(&included),
            "expected `{included}` to be included in threads, got: {thread_ids:?}"
        );
    }

    // Verify `unsettled` flag accuracy.
    let by_id = |id: &str| {
        report
            .threads
            .iter()
            .find(|t| t.thread_id == id)
            .unwrap_or_else(|| panic!("missing thread {id}"))
    };
    assert!(by_id("thread-reunsettled-override").unsettled);
    assert!(by_id("thread-reunsettled-ts").unsettled);
    assert!(!by_id("thread-brand-new").unsettled);

    // Subagent rollup on active parent thread STILL counts the settled child subagent!
    let coord = by_id("thread-coord");
    assert_eq!(coord.subagent_counts.completed, 3);
    assert_eq!(coord.subagent_counts.total, 6);

    // Expired snooze woke up: classified its assistant question into `waiting_on_you`!
    let woken = by_id("thread-snoozed-expired");
    assert_eq!(woken.status, ThreadStatus::WaitingOnYou);
    assert_eq!(woken.blockers.len(), 1);
    assert_eq!(woken.blockers[0].kind, BlockerKind::AssistantQuestion);
    assert!(report.waiting_on_you.iter().any(
        |n| n.thread_id == "thread-snoozed-expired" && n.kind == BlockerKind::AssistantQuestion
    ));

    // Workflow waits: standalone + expired-snooze + active coord remain; settled/snoozed/deleted/archived are gone!
    let wf_run_ids: Vec<&str> = report
        .waiting_on_you
        .iter()
        .filter_map(|n| n.workflow_run_id.as_deref())
        .collect();
    assert!(wf_run_ids.contains(&"wf-run-1"), "{wf_run_ids:?}");
    assert!(wf_run_ids.contains(&"wf-expired-snooze"), "{wf_run_ids:?}");
    assert!(wf_run_ids.contains(&"wf-standalone"), "{wf_run_ids:?}");
    for excluded_wf in [
        "wf-settled-in",
        "wf-settled-subj",
        "wf-snoozed",
        "wf-deleted",
        "wf-archived",
    ] {
        assert!(
            !wf_run_ids.contains(&excluded_wf),
            "expected workflow wait `{excluded_wf}` to be excluded, got: {wf_run_ids:?}"
        );
    }
}

struct BoardOverlayServer {
    _fx: BoardFixture,
    origin: String,
    base: String,
    port: u16,
    auth: String,
    stdin_log: PathBuf,
    client: reqwest::Client,
    _handle: tokio::task::JoinHandle<()>,
}

async fn spawn_board_overlay_with(
    customize: impl FnOnce(&BoardFixture, &mut OverlayState),
) -> BoardOverlayServer {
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
    customize(&fx, &mut state);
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
        origin: format!("http://127.0.0.1:{port}"),
        base: format!("http://127.0.0.1:{port}/__mixtape__/api"),
        port,
        auth: format!("Bearer {token}"),
        stdin_log,
        client,
        _handle: handle,
    }
}

async fn spawn_board_overlay() -> BoardOverlayServer {
    spawn_board_overlay_with(|_, _| {}).await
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

#[tokio::test]
async fn overlay_board_preview_grant_loads_iframe_and_img_without_bearer() {
    let srv = spawn_board_overlay().await;

    // Grant minting endpoint is strictly Bearer + Origin gated under `api_gate`.
    let no_auth = srv
        .client
        .get(format!("{}/board/preview-grant/att-html-01.html", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .send()
        .await
        .unwrap();
    assert_eq!(no_auth.status(), reqwest::StatusCode::UNAUTHORIZED);

    let bad_origin = srv
        .client
        .get(format!("{}/board/preview-grant/att-html-01.html", srv.base))
        .header(header::ORIGIN, "https://evil.example")
        .header(header::AUTHORIZATION, &srv.auth)
        .send()
        .await
        .unwrap();
    assert_eq!(bad_origin.status(), reqwest::StatusCode::FORBIDDEN);

    let bad_file = srv
        .client
        .get(format!("{}/board/preview-grant/att-html-01.svg", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .send()
        .await
        .unwrap();
    assert_eq!(bad_file.status(), reqwest::StatusCode::BAD_REQUEST);

    for missing in ["att-sym-01.html", "does-not-exist.html"] {
        let resp = srv
            .client
            .get(format!("{}/board/preview-grant/{missing}", srv.base))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, &srv.auth)
            .send()
            .await
            .unwrap();
        assert_eq!(resp.status(), reqwest::StatusCode::NOT_FOUND, "{missing}");
    }

    // Mint valid grants for HTML (`<iframe src>`) and image (`<img src>`) and load them
    // WITHOUT `Authorization: Bearer`.
    for (file, expected_ct, expected_prefix) in [
        (
            "att-html-01.html",
            "text/html; charset=utf-8",
            b"<!doctype html>".as_slice(),
        ),
        ("att-img-01.png", "image/png", b"\x89PNG".as_slice()),
    ] {
        let mint = srv
            .client
            .get(format!("{}/board/preview-grant/{file}", srv.base))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, &srv.auth)
            .send()
            .await
            .unwrap();
        assert_eq!(mint.status(), reqwest::StatusCode::OK, "{file}");
        let body: serde_json::Value = mint.json().await.unwrap();
        let url = body["url"].as_str().expect("url field");
        assert!(
            url.starts_with("/__mixtape__/board-preview/~") && url.ends_with(&format!("/{file}")),
            "unexpected grant url: {url}"
        );
        assert_eq!(body["expires_in_secs"], BOARD_PREVIEW_GRANT_TTL_SECS);

        // Load with NO Authorization header (simulating browser `<iframe src>` / `<img src>`).
        let granted = srv
            .client
            .get(format!("{}{url}", srv.origin))
            .send()
            .await
            .unwrap();
        assert_eq!(granted.status(), reqwest::StatusCode::OK, "{file}");
        let headers = granted.headers().clone();
        let csp = headers
            .get(header::CONTENT_SECURITY_POLICY)
            .expect("CSP header must be present")
            .to_str()
            .unwrap();
        assert_eq!(csp, BOARD_PREVIEW_CSP);
        assert!(!csp.contains("allow-same-origin"), "CSP: {csp}");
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
        let bytes = granted.bytes().await.unwrap();
        assert!(bytes.starts_with(expected_prefix), "{file}");
    }
}

#[tokio::test]
async fn overlay_board_preview_grant_rejects_tamper_wrong_file_expired_and_bad_host() {
    let srv = spawn_board_overlay().await;

    let mint = srv
        .client
        .get(format!("{}/board/preview-grant/att-html-01.html", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .send()
        .await
        .unwrap();
    assert_eq!(mint.status(), reqwest::StatusCode::OK);
    let body: serde_json::Value = mint.json().await.unwrap();
    let html_grant_url = body["url"].as_str().unwrap().to_owned();

    // Wrong-file grant returns 403.
    let wrong_file_url = html_grant_url.replace("/att-html-01.html", "/att-html-02.html");
    let wrong_file = srv
        .client
        .get(format!("{}{wrong_file_url}", srv.origin))
        .send()
        .await
        .unwrap();
    assert_eq!(wrong_file.status(), reqwest::StatusCode::FORBIDDEN);

    // Tampered grant signature returns 403.
    let grant_part = html_grant_url
        .strip_prefix("/__mixtape__/board-preview/~")
        .unwrap()
        .strip_suffix("/att-html-01.html")
        .unwrap();
    let flipped = if grant_part.ends_with('A') { 'B' } else { 'A' };
    let tampered_url = format!(
        "/__mixtape__/board-preview/~{}{flipped}/att-html-01.html",
        &grant_part[..grant_part.len() - 1]
    );
    let tampered = srv
        .client
        .get(format!("{}{tampered_url}", srv.origin))
        .send()
        .await
        .unwrap();
    assert_eq!(tampered.status(), reqwest::StatusCode::FORBIDDEN);

    // Missing `~` prefix returns 403.
    let no_tilde = srv
        .client
        .get(format!(
            "{}/__mixtape__/board-preview/{grant_part}/att-html-01.html",
            srv.origin
        ))
        .send()
        .await
        .unwrap();
    assert_eq!(no_tilde.status(), reqwest::StatusCode::FORBIDDEN);

    // Non-loopback `Host` header is rejected with 403 even with a valid grant.
    let bad_host = srv
        .client
        .get(format!("{}{html_grant_url}", srv.origin))
        .header(header::HOST, format!("evil.example:{}", srv.port))
        .send()
        .await
        .unwrap();
    assert_eq!(bad_host.status(), reqwest::StatusCode::FORBIDDEN);

    // Expired grant returns 403.
    let expired_srv = spawn_board_overlay_with(|_, state| {
        state.board_preview_grant_ttl = Duration::ZERO;
    })
    .await;
    let mint_expired = expired_srv
        .client
        .get(format!(
            "{}/board/preview-grant/att-html-01.html",
            expired_srv.base
        ))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &expired_srv.auth)
        .send()
        .await
        .unwrap();
    assert_eq!(mint_expired.status(), reqwest::StatusCode::OK);
    let exp_body: serde_json::Value = mint_expired.json().await.unwrap();
    let exp_url = exp_body["url"].as_str().unwrap();
    let expired_res = expired_srv
        .client
        .get(format!("{}{exp_url}", expired_srv.origin))
        .send()
        .await
        .unwrap();
    assert_eq!(expired_res.status(), reqwest::StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn overlay_board_cache_generation_prevents_stale_repopulation_after_action() {
    let real_sqlite = find_sqlite3_binary().expect("sqlite3 CLI must be installed");
    let started_marker = Arc::new(std::sync::Mutex::new(PathBuf::new()));
    let release_marker = Arc::new(std::sync::Mutex::new(PathBuf::new()));
    let call_count_file = Arc::new(std::sync::Mutex::new(PathBuf::new()));

    let sm = Arc::clone(&started_marker);
    let rm = Arc::clone(&release_marker);
    let cf = Arc::clone(&call_count_file);
    let srv = spawn_board_overlay_with(move |fx, state| {
        let started = fx.tmp.path().join("first-get-started");
        let release = fx.tmp.path().join("first-get-release");
        let calls = fx.tmp.path().join("sqlite-calls.log");
        *sm.lock().unwrap() = started.clone();
        *rm.lock().unwrap() = release.clone();
        *cf.lock().unwrap() = calls.clone();

        // First core snapshot pauses until `release` exists, letting `POST /board/action`
        // run and bump the cache generation while the first `GET /board` is in flight.
        let wrapper = fx.tmp.path().join("sqlite3-gate");
        write_executable_script(
            &wrapper,
            &format!(
                "#!/bin/sh\nsql=$(cat)\ncase \"$sql\" in\n  *\"'project'\"*)\n    printf '1\\n' >> \"{calls}\"\n    if [ ! -f \"{started}\" ]; then\n      : > \"{started}\"\n      i=0\n      while [ ! -f \"{release}\" ] && [ $i -lt 200 ]; do\n        sleep 0.02\n        i=$((i + 1))\n      done\n    fi\n    ;;\nesac\nprintf '%s' \"$sql\" | exec \"{real}\" \"$@\"\n",
                calls = calls.display(),
                started = started.display(),
                release = release.display(),
                real = real_sqlite.display(),
            ),
        );
        state.board_sqlite3_bin_override = Some(wrapper);
        state.board_cache_ttl = Duration::from_secs(30);
    })
    .await;

    let started = started_marker.lock().unwrap().clone();
    let release = release_marker.lock().unwrap().clone();
    let calls = call_count_file.lock().unwrap().clone();

    // 1. Start an in-flight GET /board.
    let get1_client = srv.client.clone();
    let get1_url = format!("{}/board", srv.base);
    let get1_auth = srv.auth.clone();
    let get1_task = tokio::spawn(async move {
        get1_client
            .get(get1_url)
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, get1_auth)
            .send()
            .await
            .unwrap()
    });

    // 2. Wait until GET #1 is mid-query inside sqlite3.
    for _ in 0..150 {
        if started.exists() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert!(started.exists(), "first GET /board should have started");

    // 3. Execute POST /board/action while GET #1 is still in flight -> bumps cache generation.
    let act_resp = srv
        .client
        .post(format!("{}/board/action", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .json(&json!({ "type": "resume_workflow", "run_id": "wf-run-1" }))
        .send()
        .await
        .unwrap();
    assert_eq!(act_resp.status(), reqwest::StatusCode::OK);

    // 4. Release GET #1 and wait for it to finish; it must NOT populate stale cache state.
    fs::write(&release, b"go").unwrap();
    let get1_resp = get1_task.await.unwrap();
    assert_eq!(get1_resp.status(), reqwest::StatusCode::OK);

    // 5. Follow-up GET #2 must miss cache (calling sqlite3 a second time) and populate cache.
    let get2_resp = srv
        .client
        .get(format!("{}/board", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .send()
        .await
        .unwrap();
    assert_eq!(get2_resp.status(), reqwest::StatusCode::OK);

    // 6. Follow-up GET #3 hits the freshly populated cache (no third sqlite3 call).
    let get3_resp = srv
        .client
        .get(format!("{}/board", srv.base))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, &srv.auth)
        .send()
        .await
        .unwrap();
    assert_eq!(get3_resp.status(), reqwest::StatusCode::OK);

    let call_lines = fs::read_to_string(&calls).unwrap().lines().count();
    assert_eq!(
        call_lines, 2,
        "expected exactly 2 sqlite3 core runs (GET #1 stale-discarded, GET #2 populated cache, GET #3 cache hit)"
    );
}

#[test]
fn board_remote_actions_defaults_false_and_cli_toggles_client_toml() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = mixtape_client::config::Paths::new(tmp.path());
    mixtape_client::config::Config {
        hub: "https://hub.example.ts.net".into(),
        client_id: "c1".into(),
        token: "tok".into(),
        machine: "laptop".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: mixtape_client::config::CookiesConfig::default(),
        artifacts: mixtape_client::config::ArtifactsConfig::default(),
        board_remote_actions: false,
    }
    .save(&paths.config)
    .unwrap();

    // Default is false.
    assert!(
        !mixtape_client::config::Config::load(&paths.config)
            .unwrap()
            .board_remote_actions
    );
    assert_eq!(
        mixtape_client::board::cli::run_cli(&paths, &["remote-actions", "status"]).unwrap(),
        std::process::ExitCode::SUCCESS
    );

    // Enable -> true.
    assert_eq!(
        mixtape_client::board::cli::run_cli(&paths, &["remote-actions", "enable"]).unwrap(),
        std::process::ExitCode::SUCCESS
    );
    assert!(
        mixtape_client::config::Config::load(&paths.config)
            .unwrap()
            .board_remote_actions
    );

    // Disable -> false.
    assert_eq!(
        mixtape_client::board::cli::run_cli(&paths, &["remote-actions", "disable"]).unwrap(),
        std::process::ExitCode::SUCCESS
    );
    assert!(
        !mixtape_client::config::Config::load(&paths.config)
            .unwrap()
            .board_remote_actions
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn board_sync_skips_cleanly_when_t3_not_installed_and_enforces_local_consent_gate() {
    use std::io::{BufRead as _, Read as _, Write as _};
    use std::sync::{Arc, Mutex};

    let tmp = tempfile::tempdir().unwrap();
    let paths = mixtape_client::config::Paths::new(tmp.path());
    let base_cfg = mixtape_client::config::Config {
        hub: "http://127.0.0.1:9".into(),
        client_id: "c1".into(),
        token: "tok".into(),
        machine: "laptop".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: mixtape_client::config::CookiesConfig::default(),
        artifacts: mixtape_client::config::ArtifactsConfig::default(),
        board_remote_actions: false,
    };

    // 1. Without T3 installed (`statev2.sqlite` missing), sync skips cleanly with 0 faults.
    let mut state = mixtape_client::board::BoardSyncState::default();
    let collector_cfg = mixtape_client::board::BoardCollectorConfig::for_home(tmp.path(), "laptop");
    let runner_cfg = mixtape_client::board::ActionRunnerConfig::for_home(tmp.path());
    assert_eq!(
        mixtape_client::board::sync_once_with(
            &paths,
            &base_cfg,
            &mut state,
            &collector_cfg,
            &runner_cfg,
            true,
        )
        .unwrap(),
        mixtape_client::board::BoardSyncOutcome::Skipped
    );

    // 2. Stand up a tiny local HTTP server returning a queued action on /api/board/report,
    //    and a fake `t3` script that logs any invocation to a file.
    let t3_dir = tmp.path().join(".t3/userdata");
    fs::create_dir_all(&t3_dir).unwrap();
    fs::write(t3_dir.join("statev2.sqlite"), b"dummy").unwrap();
    let fake_sqlite = tmp.path().join("fake-sqlite3");
    fs::write(&fake_sqlite, "#!/bin/sh\nprintf '[]'\n").unwrap();
    fs::set_permissions(&fake_sqlite, fs::Permissions::from_mode(0o755)).unwrap();

    let t3_log = tmp.path().join("t3-invocations.log");
    let fake_t3 = tmp.path().join("fake-t3");
    fs::write(
        &fake_t3,
        format!(
            "#!/bin/sh\necho \"$*\" >> '{}'\nprintf '{{\"status\":\"sent\"}}'\n",
            t3_log.display()
        ),
    )
    .unwrap();
    fs::set_permissions(&fake_t3, fs::Permissions::from_mode(0o755)).unwrap();

    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let hub_url = format!("http://{}", listener.local_addr().unwrap());
    let seen_results: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));
    let seen_results_bg = Arc::clone(&seen_results);
    std::thread::spawn(move || {
        let mut report_count = 0usize;
        for conn in listener.incoming().take(5) {
            let Ok(conn) = conn else { break };
            let mut reader = std::io::BufReader::new(conn);
            let mut first = String::new();
            if reader.read_line(&mut first).unwrap_or(0) == 0 {
                break;
            }
            let mut len = 0usize;
            loop {
                let mut line = String::new();
                if reader.read_line(&mut line).unwrap_or(0) == 0 || line == "\r\n" {
                    break;
                }
                if let Some(v) = line.to_ascii_lowercase().strip_prefix("content-length:") {
                    len = v.trim().parse().unwrap_or(0);
                }
            }
            let mut body = vec![0u8; len];
            let _ = reader.read_exact(&mut body);
            let resp_body = if first.starts_with("POST /api/board/report") {
                report_count += 1;
                if report_count <= 2 {
                    json!({
                        "changed": true,
                        "missing_previews": [],
                        "actions": [{
                            "id": "act-test-1",
                            "target_machine_id": "laptop",
                            "action": {
                                "type": "reply_thread",
                                "thread_id": "thread-1",
                                "message": "Proceed"
                            },
                            "created_at": 100,
                            "expires_at": 400
                        }]
                    })
                    .to_string()
                } else {
                    json!({ "changed": false, "missing_previews": [], "actions": [] }).to_string()
                }
            } else if first.starts_with("POST /api/board/actions/act-test-1/result") {
                seen_results_bg
                    .lock()
                    .unwrap()
                    .push(String::from_utf8_lossy(&body).into_owned());
                json!({ "ok": true }).to_string()
            } else {
                json!({ "ok": true }).to_string()
            };
            let reply = format!(
                "HTTP/1.1 200 OK\r\ncontent-type: application/json\r\ncontent-length: {}\r\nconnection: close\r\n\r\n{resp_body}",
                resp_body.len()
            );
            let _ = reader.get_mut().write_all(reply.as_bytes());
        }
    });

    let mut client_cfg = base_cfg;
    client_cfg.hub = hub_url;
    let mut board_collector = collector_cfg;
    board_collector.sqlite3_bin = Some(fake_sqlite);
    let mut action_runner = runner_cfg;
    action_runner.t3_bin = Some(fake_t3);

    // With `board_remote_actions == false`, client MUST IGNORE returned actions!
    let out_off = mixtape_client::board::sync_once_with(
        &paths,
        &client_cfg,
        &mut state,
        &board_collector,
        &action_runner,
        true,
    )
    .unwrap();
    assert_eq!(
        out_off,
        mixtape_client::board::BoardSyncOutcome::Synced {
            changed: true,
            previews_uploaded: 0,
            actions_executed: 0,
        }
    );
    assert!(
        !t3_log.exists(),
        "t3 must NEVER run when board_remote_actions is false"
    );

    // With `board_remote_actions == true`, client executes the action and reports the result!
    client_cfg.board_remote_actions = true;
    let out_on = mixtape_client::board::sync_once_with(
        &paths,
        &client_cfg,
        &mut state,
        &board_collector,
        &action_runner,
        true,
    )
    .unwrap();
    assert_eq!(
        out_on,
        mixtape_client::board::BoardSyncOutcome::Synced {
            changed: true,
            previews_uploaded: 0,
            actions_executed: 1,
        }
    );
    assert!(
        t3_log.exists(),
        "t3 must execute when board_remote_actions is true"
    );
    assert_eq!(seen_results.lock().unwrap().len(), 1);
}

#[test]
fn board_cli_status_and_reply_roundtrip_via_fake_io() {
    struct FakeIo {
        calls: Vec<(String, String, Option<serde_json::Value>)>,
    }
    impl mixtape_client::cli::Io for FakeIo {
        fn call(
            &mut self,
            method: &str,
            path: &str,
            body: Option<&serde_json::Value>,
        ) -> Result<serde_json::Value, String> {
            self.calls
                .push((method.to_owned(), path.to_owned(), body.cloned()));
            if method == "GET" && path == "/api/admin/board" {
                Ok(json!({
                    "machines": [{
                        "machine_id": "laptop",
                        "machine_name": "laptop",
                        "collected_at": 100,
                        "received_at": 101,
                        "remote_actions_enabled": true,
                        "projects": 1,
                        "threads": 1,
                        "waiting_on_you": 1,
                        "workstreams": 0
                    }],
                    "reports": [{
                        "schema_version": 1,
                        "machine_id": "laptop",
                        "machine_name": "laptop",
                        "collected_at": 100,
                        "remote_actions_enabled": true,
                        "projects": [],
                        "threads": [{
                            "thread_id": "thread-99",
                            "project_id": "p1",
                            "title": "Board PR"
                        }],
                        "waiting_on_you": [],
                        "workstreams": [],
                        "recent_done": []
                    }],
                    "recent_results": []
                }))
            } else if method == "POST" && path == "/api/admin/board/action" {
                Ok(json!({
                    "ok": true,
                    "id": "act-123",
                    "target_machine_id": "laptop",
                    "expires_at": 500
                }))
            } else {
                Err(format!("unexpected {method} {path}"))
            }
        }
        fn read_text(&mut self, _: &str) -> Result<String, String> {
            Err("unused".into())
        }
        fn read_skill(&mut self, _: &str) -> Result<(String, Vec<(String, String)>), String> {
            Err("unused".into())
        }
        fn read_secret(&mut self, _: &str) -> Result<String, String> {
            Err("unused".into())
        }
        fn exists(&self, _: &str) -> bool {
            false
        }
        fn say(&mut self, _: &str) {}
        fn note(&mut self, _: &str) {}
    }

    let mut io = FakeIo { calls: Vec::new() };
    assert_eq!(
        mixtape_client::board::cli::run_hub(&mut io, &["status", "--json"]).unwrap(),
        std::process::ExitCode::SUCCESS
    );
    assert_eq!(
        mixtape_client::board::cli::run_hub(&mut io, &["reply", "thread-99", "Ship", "it"])
            .unwrap(),
        std::process::ExitCode::SUCCESS
    );
    assert_eq!(io.calls.len(), 3);
    assert_eq!(io.calls[2].0, "POST");
    assert_eq!(io.calls[2].1, "/api/admin/board/action");
    let payload = io.calls[2].2.as_ref().unwrap();
    assert_eq!(payload["target_machine_id"], "laptop");
    assert_eq!(payload["action"]["thread_id"], "thread-99");
    assert_eq!(payload["action"]["message"], "Ship it");
}
