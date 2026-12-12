//! Strictly read-only T3 `statev2.sqlite` collector over the `sqlite3` CLI.
//!
//! Real `~/.t3/userdata/statev2.sqlite` databases can exceed 3 GiB with active `-wal`/`-shm`
//! files, so this module NEVER loads the database into RAM. Instead it invokes `sqlite3`
//! directly (zero shell) with `-init /dev/null -bail -readonly -json`, executes
//! `PRAGMA query_only = ON; PRAGMA busy_timeout = 500;` before bounded indexed `SELECT`s,
//! and enforces fixed wall-clock timeouts and stdout/stderr byte caps.

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::fs;
use std::io::{Read, Write as _};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use mixtape_core::board::{MAX_PROJECTS, MAX_THREADS};
use serde_json::Value;

use crate::fsx;

/// Default wall-clock timeout for a single `sqlite3` CLI query invocation.
pub const DEFAULT_SQLITE_TIMEOUT: Duration = Duration::from_secs(5);
/// Tight wall-clock timeout for the best-effort `html_render` preview query so cold-cache scans
/// never fail core board collection.
const HTML_RENDER_TIMEOUT: Duration = Duration::from_secs(2);
/// Maximum stdout bytes accepted from `sqlite3` before aborting the query.
pub const MAX_SQLITE_STDOUT_BYTES: usize = 8 * 1024 * 1024;
/// Maximum stderr bytes captured from `sqlite3` for error reporting.
const MAX_SQLITE_STDERR_BYTES: usize = 16 * 1024;
/// Maximum number of recent active/unsettled threads scanned for best-effort `html_render` previews.
const MAX_HTML_RENDER_THREADS: usize = 48;
/// Maximum `html_render` rows returned per snapshot.
const MAX_HTML_RENDER_ROWS: usize = 64;
/// Maximum number of question-candidate threads receiving a multi-KiB assistant message tail.
const MAX_QUESTION_CANDIDATE_THREADS: usize = 48;
/// Trailing characters extracted from the latest assistant message on question-candidate threads.
const MAX_QUESTION_ASSISTANT_TAIL_CHARS: usize = 8 * 1024;
/// Trailing characters extracted from the latest assistant message on all other active threads
/// (plenty for `extract_assistant_snippet`'s 800-byte cap while keeping stdout well below cap).
const MAX_OTHER_ASSISTANT_TAIL_CHARS: usize = 1024;

/// Raw snapshot extracted read-only from T3's `statev2.sqlite`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct T3SqliteSnapshot {
    pub projects: Vec<RawProject>,
    pub threads: Vec<RawThread>,
    pub latest_runs: Vec<RawLatestRun>,
    pub subagent_counts: Vec<RawSubagentRollup>,
    pub runtime_requests: Vec<RawRuntimeRequest>,
    pub blocker_turn_items: Vec<RawBlockerTurnItem>,
    pub html_renders: Vec<RawHtmlRender>,
    pub assistant_messages: Vec<RawAssistantMessage>,
    pub workflow_waits: Vec<RawWorkflowWait>,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawProject {
    pub project_id: String,
    pub title: String,
    pub workspace_root: String,
    pub updated_at: String,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawThread {
    pub thread_id: String,
    pub project_id: String,
    pub title: String,
    pub updated_at: String,
    pub branch: Option<String>,
    pub parent_thread_id: Option<String>,
    pub root_thread_id: Option<String>,
    pub relationship: Option<String>,
    pub settled_override: Option<String>,
    pub settled_at: Option<String>,
    pub unsettled_at: Option<String>,
    pub snoozed_until: Option<String>,
    pub pull_requests_json: Option<String>,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawLatestRun {
    pub thread_id: String,
    pub run_id: String,
    pub status: String,
    pub completed_at: Option<String>,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawSubagentRollup {
    pub thread_id: String,
    pub running: u32,
    pub completed: u32,
    pub failed: u32,
    pub total: u32,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawRuntimeRequest {
    pub runtime_request_id: String,
    pub thread_id: String,
    pub kind: String,
    pub status: String,
    pub created_at: String,
    pub title: Option<String>,
    pub prompt: Option<String>,
    pub reason: Option<String>,
    pub label: Option<String>,
    pub hint: Option<String>,
    pub command: Option<String>,
    pub questions_json: Option<String>,
    pub options_json: Option<String>,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawBlockerTurnItem {
    pub turn_item_id: String,
    pub thread_id: String,
    pub item_type: String,
    pub status: String,
    pub updated_at: String,
    pub request_id: Option<String>,
    pub title: Option<String>,
    pub label: Option<String>,
    pub reason: Option<String>,
    pub prompt: Option<String>,
    pub hint: Option<String>,
    pub questions_json: Option<String>,
    pub options_json: Option<String>,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawHtmlRender {
    pub thread_id: String,
    pub turn_item_id: String,
    pub updated_at: String,
    pub output_text: String,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawAssistantMessage {
    pub thread_id: String,
    pub text_tail: Option<String>,
    pub attachments_json: Option<String>,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RawWorkflowWait {
    pub run_id: String,
    pub wait_name: String,
    pub workflow: String,
    pub opened_at: String,
    pub deadline: Option<String>,
    pub request_json: Option<String>,
    pub run_title: Option<String>,
    pub run_status: Option<String>,
    pub run_detail: Option<String>,
    pub subject_key: Option<String>,
    pub input_json: Option<String>,
}

/// Locates the `sqlite3` CLI binary via `$PATH` or standard system directories.
#[must_use]
pub fn find_sqlite3_binary() -> Option<PathBuf> {
    fsx::find_in_path_env("sqlite3", std::env::var_os("PATH").as_deref()).or_else(|| {
        [
            Path::new("/usr/bin/sqlite3"),
            Path::new("/usr/local/bin/sqlite3"),
            Path::new("/opt/homebrew/bin/sqlite3"),
        ]
        .into_iter()
        .find(|p| fsx::is_executable(p))
        .map(Path::to_path_buf)
    })
}

/// Reads a bounded read-only snapshot from `<t3_userdata_dir>/statev2.sqlite`.
///
/// Returns `Ok(None)` cleanly if `sqlite3` is not installed or `statev2.sqlite` does not
/// exist yet. Refuses symlinked or non-regular database files.
///
/// # Errors
/// If `statev2.sqlite` is a symlink/non-regular file, `sqlite3` fails, times out, or
/// exceeds [`MAX_SQLITE_STDOUT_BYTES`].
pub fn read_t3_snapshot(
    t3_userdata_dir: &Path,
    sqlite3_bin: Option<&Path>,
    timeout: Duration,
) -> Result<Option<T3SqliteSnapshot>, String> {
    // Strip trailing `/` or `/.` so POSIX `lstat` inspects the directory entry itself rather
    // than following a symlinked userdata directory (matching `mixtape_fs::board`).
    let normalized_dir: PathBuf = t3_userdata_dir.components().collect();
    if normalized_dir.as_os_str().is_empty() {
        return Err("refusing to open statev2.sqlite in empty userdata directory".to_owned());
    }
    let dir_meta = match fs::symlink_metadata(&normalized_dir) {
        Ok(m) => m,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(format!("can't inspect {}: {e}", normalized_dir.display())),
    };
    if dir_meta.file_type().is_symlink() || !dir_meta.is_dir() {
        return Err(
            "refusing to open statev2.sqlite inside symlinked or non-directory userdata path"
                .to_owned(),
        );
    }

    let db_path = normalized_dir.join("statev2.sqlite");
    let meta = match fs::symlink_metadata(&db_path) {
        Ok(m) => m,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(format!("can't inspect {}: {e}", db_path.display())),
    };
    if meta.file_type().is_symlink() || !meta.is_file() {
        return Err("refusing to open non-regular or symlinked statev2.sqlite".to_owned());
    }

    let resolved_bin: PathBuf = match sqlite3_bin {
        Some(p) => {
            if !fsx::is_executable(p) {
                return Ok(None);
            }
            p.to_path_buf()
        }
        None => match find_sqlite3_binary() {
            Some(p) => p,
            None => return Ok(None),
        },
    };

    let (tables, proj_cols) = discover_schema(&resolved_bin, &db_path, timeout)?;
    if tables.is_empty() {
        return Ok(Some(T3SqliteSnapshot::default()));
    }

    let sql = build_snapshot_sql(&tables, &proj_cols);
    if sql.is_empty() {
        return Ok(Some(T3SqliteSnapshot::default()));
    }

    let rows = run_sqlite3_json(&resolved_bin, &db_path, &sql, timeout)?;
    let mut snapshot = parse_snapshot_rows(rows);

    // Best-effort `html_render` preview lookup: isolated with its own tight timeout and
    // narrowed to the top 48 most-recently-updated active/unsettled threads so a cold-cache
    // scan can never fail core board collection.
    if tables.contains("orchestration_v2_projection_threads")
        && tables.contains("orchestration_v2_projection_turn_items")
    {
        let html_sql = build_html_render_sql();
        let html_timeout = timeout.min(HTML_RENDER_TIMEOUT);
        if let Ok(html_rows) = run_sqlite3_json(&resolved_bin, &db_path, &html_sql, html_timeout) {
            for row in html_rows {
                if row.get("_k").and_then(Value::as_str) == Some("html_render") {
                    push_html_render_row(&row, &mut snapshot.html_renders);
                }
            }
        }
    }

    Ok(Some(snapshot))
}

fn discover_schema(
    sqlite3_bin: &Path,
    db_path: &Path,
    timeout: Duration,
) -> Result<(BTreeSet<String>, BTreeSet<String>), String> {
    const DISCOVERY_SQL: &str = "\
SELECT 'table' AS _k, name FROM sqlite_master WHERE type = 'table' AND name IN (
  'projection_projects',
  'orchestration_v2_projection_threads',
  'orchestration_v2_projection_runs',
  'orchestration_v2_projection_subagents',
  'orchestration_v2_projection_turn_items',
  'orchestration_v2_projection_runtime_requests',
  'orchestration_v2_projection_messages',
  'workflow_runs',
  'workflow_waits'
);
SELECT 'proj_col' AS _k, name FROM pragma_table_info('projection_projects');
";
    let rows = run_sqlite3_json(sqlite3_bin, db_path, DISCOVERY_SQL, timeout)?;
    let mut tables = BTreeSet::new();
    let mut proj_cols = BTreeSet::new();
    for row in rows {
        match row.get("_k").and_then(Value::as_str) {
            Some("table") => {
                if let Some(name) = row.get("name").and_then(Value::as_str) {
                    tables.insert(name.to_owned());
                }
            }
            Some("proj_col") => {
                if let Some(name) = row.get("name").and_then(Value::as_str) {
                    proj_cols.insert(name.to_owned());
                }
            }
            _ => {}
        }
    }
    Ok((tables, proj_cols))
}

fn build_snapshot_sql(tables: &BTreeSet<String>, proj_cols: &BTreeSet<String>) -> String {
    let mut sql = String::with_capacity(4096);

    if tables.contains("projection_projects") {
        let archived_clause = if proj_cols.contains("archived_at") {
            " AND archived_at IS NULL"
        } else {
            ""
        };
        let _ = writeln!(
            sql,
            "SELECT 'project' AS _k, project_id, title, workspace_root, updated_at \
             FROM projection_projects \
             WHERE deleted_at IS NULL{archived_clause} \
             ORDER BY updated_at DESC \
             LIMIT {MAX_PROJECTS};"
        );
    }

    if tables.contains("orchestration_v2_projection_threads") {
        append_thread_queries(&mut sql, tables);
    }
    if tables.contains("workflow_waits") {
        append_workflow_queries(
            &mut sql,
            tables.contains("workflow_runs"),
            tables.contains("orchestration_v2_projection_threads"),
        );
    }

    sql
}

/// Shared SQLite predicate matching T3 Code's exact `settled` semantics on `payload_json`.
///
/// Excludes threads with `settledOverride = 'settled'` or a non-empty `settledAt` unless
/// `settledOverride = 'unsettled'` or `unsettledAt > settledAt`. Normalizes ISO-8601 values
/// with `strftime('%Y-%m-%dT%H:%M:%fZ', ...)` so timestamps with/without fractional seconds
/// or timezone offsets compare accurately.
const SQL_THREAD_NOT_SETTLED: &str = "\
  AND COALESCE(json_extract(payload_json, '$.settledOverride'), '') != 'settled' \
  AND (\
    json_extract(payload_json, '$.settledOverride') = 'unsettled' \
    OR NULLIF(trim(COALESCE(json_extract(payload_json, '$.settledAt'), '')), '') IS NULL \
    OR (\
      NULLIF(trim(COALESCE(json_extract(payload_json, '$.unsettledAt'), '')), '') IS NOT NULL \
      AND COALESCE(\
        strftime('%Y-%m-%dT%H:%M:%fZ', json_extract(payload_json, '$.unsettledAt')), \
        trim(json_extract(payload_json, '$.unsettledAt'))\
      ) > COALESCE(\
        strftime('%Y-%m-%dT%H:%M:%fZ', json_extract(payload_json, '$.settledAt')), \
        trim(json_extract(payload_json, '$.settledAt'))\
      )\
    )\
  )";

fn sql_thread_not_settled(payload_col: &str) -> String {
    SQL_THREAD_NOT_SETTLED.replace("payload_json", payload_col)
}

fn sql_thread_not_actively_snoozed(payload_col: &str) -> String {
    format!(
        "COALESCE(\
          strftime('%Y-%m-%dT%H:%M:%fZ', NULLIF(trim(COALESCE(json_extract({payload_col}, '$.snoozedUntil'), '')), '')), \
          ''\
        ) <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now')"
    )
}

fn sql_thread_explicitly_unsettled(payload_col: &str) -> String {
    format!(
        "(\
          json_extract({payload_col}, '$.settledOverride') = 'unsettled' \
          OR (\
            NULLIF(trim(COALESCE(json_extract({payload_col}, '$.unsettledAt'), '')), '') IS NOT NULL \
            AND (\
              NULLIF(trim(COALESCE(json_extract({payload_col}, '$.settledAt'), '')), '') IS NULL \
              OR COALESCE(\
                strftime('%Y-%m-%dT%H:%M:%fZ', json_extract({payload_col}, '$.unsettledAt')), \
                trim(json_extract({payload_col}, '$.unsettledAt'))\
              ) > COALESCE(\
                strftime('%Y-%m-%dT%H:%M:%fZ', json_extract({payload_col}, '$.settledAt')), \
                trim(json_extract({payload_col}, '$.settledAt'))\
              )\
            )\
          )\
        )"
    )
}

fn sql_active_thread_where() -> String {
    let not_snoozed = sql_thread_not_actively_snoozed("payload_json");
    format!(
        "deleted_at IS NULL \
         AND archived_at IS NULL \
         AND instr(thread_id, '%') = 0 \
         AND (NOT json_valid(payload_json) OR (\
           json_extract(payload_json, '$.deletedAt') IS NULL \
           AND json_extract(payload_json, '$.archivedAt') IS NULL \
           {SQL_THREAD_NOT_SETTLED} \
           AND {not_snoozed}\
         ))"
    )
}

fn append_thread_queries(sql: &mut String, tables: &BTreeSet<String>) {
    let active_where = sql_active_thread_where();
    let active_cte = format!(
        "WITH active_threads AS (\
           SELECT thread_id \
           FROM orchestration_v2_projection_threads \
           WHERE {active_where} \
           ORDER BY updated_at DESC \
           LIMIT {MAX_THREADS}\
         ) "
    );

    let _ = writeln!(
        sql,
        "SELECT 'thread' AS _k, \
           thread_id, project_id, title, updated_at, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.branch') END AS branch, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.lineage.parentThreadId') END AS parent_thread_id, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.lineage.rootThreadId') END AS root_thread_id, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.lineage.relationshipToParent') END AS relationship, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.settledOverride') END AS settled_override, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.settledAt') END AS settled_at, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.unsettledAt') END AS unsettled_at, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.snoozedUntil') END AS snoozed_until, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.pullRequests') END AS pull_requests_json \
         FROM orchestration_v2_projection_threads \
         WHERE {active_where} \
         ORDER BY updated_at DESC \
         LIMIT {MAX_THREADS};"
    );

    if tables.contains("orchestration_v2_projection_runs") {
        sql.push_str(&active_cte);
        sql.push_str(
            "SELECT 'latest_run' AS _k, r.thread_id, r.run_id, r.status, r.completed_at \
             FROM active_threads t \
             JOIN orchestration_v2_projection_runs r ON r.run_id = (\
               SELECT r2.run_id \
               FROM orchestration_v2_projection_runs r2 \
               WHERE r2.thread_id = t.thread_id \
               ORDER BY (r2.completed_at IS NULL) DESC, r2.completed_at DESC, r2.ordinal DESC, r2.run_id DESC \
               LIMIT 1\
             );\n",
        );
    }

    if tables.contains("orchestration_v2_projection_subagents") {
        sql.push_str(&active_cte);
        sql.push_str(
            "SELECT 'subagent_counts' AS _k, \
               thread_id, \
               SUM(CASE WHEN status IN ('running', 'queued', 'preparing', 'starting', 'waiting', 'pending') THEN 1 ELSE 0 END) AS running, \
               SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END) AS completed, \
               SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END) AS failed, \
               COUNT(*) AS total \
             FROM orchestration_v2_projection_subagents \
             WHERE thread_id IN (SELECT thread_id FROM active_threads) \
             GROUP BY thread_id;\n",
        );
    }

    if tables.contains("orchestration_v2_projection_runtime_requests") {
        append_runtime_request_query(sql, &active_cte);
    }

    if tables.contains("orchestration_v2_projection_turn_items") {
        append_turn_item_queries(sql, &active_cte);
    }

    if tables.contains("orchestration_v2_projection_messages") {
        append_assistant_message_query(sql, tables.contains("orchestration_v2_projection_runs"));
    }
}

fn append_runtime_request_query(sql: &mut String, active_cte: &str) {
    // Only extract safe metadata fields; never extract any secret value or answer.
    sql.push_str(active_cte);
    sql.push_str(
        "SELECT 'runtime_request' AS _k, \
           runtime_request_id, thread_id, kind, status, created_at, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.title') END AS title, \
           CASE WHEN json_valid(payload_json) AND lower(kind) != 'secret' THEN json_extract(payload_json, '$.prompt') END AS prompt, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.reason') END AS reason, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.label') END AS label, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.hint') END AS hint, \
           CASE WHEN json_valid(payload_json) AND lower(kind) != 'secret' THEN json_extract(payload_json, '$.command') END AS command, \
           CASE WHEN json_valid(payload_json) AND lower(kind) = 'user_input' THEN json_extract(payload_json, '$.questions') END AS questions_json, \
           CASE WHEN json_valid(payload_json) AND lower(kind) != 'secret' THEN json_extract(payload_json, '$.options') END AS options_json \
         FROM orchestration_v2_projection_runtime_requests \
         WHERE thread_id IN (SELECT thread_id FROM active_threads) \
           AND status != 'resolved' \
         ORDER BY created_at DESC \
         LIMIT 128;\n",
    );
}

fn append_assistant_message_query(sql: &mut String, has_runs: bool) {
    let not_running_clause = if has_runs {
        " AND COALESCE((\
            SELECT lower(r2.status) \
            FROM orchestration_v2_projection_runs r2 \
            WHERE r2.thread_id = t.thread_id \
            ORDER BY (r2.completed_at IS NULL) DESC, r2.completed_at DESC, r2.ordinal DESC, r2.run_id DESC \
            LIMIT 1\
          ), '') NOT IN ('running', 'queued', 'preparing', 'starting')"
    } else {
        ""
    };

    let active_where = sql_active_thread_where();
    let not_settled_t = sql_thread_not_settled("t.payload_json");
    let explicitly_unsettled_t = sql_thread_explicitly_unsettled("t.payload_json");
    let not_snoozed_t = sql_thread_not_actively_snoozed("t.payload_json");

    let _ = writeln!(
        sql,
        "WITH active_threads AS (\
           SELECT thread_id, updated_at, payload_json \
           FROM orchestration_v2_projection_threads \
           WHERE {active_where} \
           ORDER BY updated_at DESC \
           LIMIT {MAX_THREADS}\
         ), \
         question_candidates AS (\
           SELECT t.thread_id \
           FROM active_threads t \
           WHERE json_valid(t.payload_json) \
             {not_settled_t} \
             AND {explicitly_unsettled_t} \
             AND {not_snoozed_t}\
             {not_running_clause} \
           ORDER BY t.updated_at DESC \
           LIMIT {MAX_QUESTION_CANDIDATE_THREADS}\
         ) \
         SELECT 'assistant_message' AS _k, m.thread_id, \
           CASE WHEN json_valid(m.payload_json) THEN \
             CASE \
               WHEN t.thread_id IN (SELECT thread_id FROM question_candidates) THEN \
                 CASE WHEN length(COALESCE(json_extract(m.payload_json, '$.text'), '')) > {MAX_QUESTION_ASSISTANT_TAIL_CHARS} \
                   THEN substr(json_extract(m.payload_json, '$.text'), -{MAX_QUESTION_ASSISTANT_TAIL_CHARS}) \
                   ELSE json_extract(m.payload_json, '$.text') \
                 END \
               ELSE \
                 CASE WHEN length(COALESCE(json_extract(m.payload_json, '$.text'), '')) > {MAX_OTHER_ASSISTANT_TAIL_CHARS} \
                   THEN substr(json_extract(m.payload_json, '$.text'), -{MAX_OTHER_ASSISTANT_TAIL_CHARS}) \
                   ELSE json_extract(m.payload_json, '$.text') \
                 END \
             END \
           END AS text_tail, \
           CASE WHEN json_valid(m.payload_json) THEN json_extract(m.payload_json, '$.attachments') END AS attachments_json \
         FROM active_threads t \
         JOIN orchestration_v2_projection_messages m ON m.message_id = (\
           SELECT m2.message_id \
           FROM orchestration_v2_projection_messages m2 \
           WHERE m2.thread_id = t.thread_id AND m2.role = 'assistant' \
           ORDER BY m2.created_at DESC, m2.message_id DESC \
           LIMIT 1\
         );"
    );
}

fn append_turn_item_queries(sql: &mut String, active_cte: &str) {
    // Non-terminal blocker turn items: NEVER extract secret values for secret_request.
    sql.push_str(active_cte);
    sql.push_str(
        "SELECT 'blocker_turn_item' AS _k, \
           turn_item_id, thread_id, type AS item_type, status, updated_at, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.requestId') END AS request_id, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.title') END AS title, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.label') END AS label, \
           CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.reason') END AS reason, \
           CASE WHEN json_valid(payload_json) AND lower(type) != 'secret_request' THEN json_extract(payload_json, '$.prompt') END AS prompt, \
           CASE WHEN json_valid(payload_json) AND lower(type) != 'secret_request' THEN json_extract(payload_json, '$.hint') END AS hint, \
           CASE WHEN json_valid(payload_json) AND lower(type) = 'user_input_request' THEN json_extract(payload_json, '$.questions') END AS questions_json, \
           CASE WHEN json_valid(payload_json) AND lower(type) = 'approval_request' THEN json_extract(payload_json, '$.options') END AS options_json \
         FROM orchestration_v2_projection_turn_items \
         WHERE thread_id IN (SELECT thread_id FROM active_threads) \
           AND type IN ('user_input_request', 'approval_request', 'secret_request', 'link_request') \
           AND status NOT IN ('completed', 'failed', 'cancelled', 'interrupted', 'resolved') \
         ORDER BY updated_at DESC \
         LIMIT 128;\n",
    );
}

fn build_html_render_sql() -> String {
    let active_where = sql_active_thread_where();
    let explicitly_unsettled = sql_thread_explicitly_unsettled("payload_json");
    format!(
        "WITH active_threads AS (\
           SELECT thread_id, updated_at, \
             CASE \
               WHEN json_valid(payload_json) AND {explicitly_unsettled} THEN 1 \
               ELSE 0 \
             END AS is_unsettled \
           FROM orchestration_v2_projection_threads \
           WHERE {active_where} \
           ORDER BY updated_at DESC \
           LIMIT {MAX_THREADS}\
         ), \
         preview_threads AS (\
           SELECT thread_id \
           FROM active_threads \
           ORDER BY is_unsettled DESC, updated_at DESC \
           LIMIT {MAX_HTML_RENDER_THREADS}\
         ) \
         SELECT 'html_render' AS _k, \
           thread_id, turn_item_id, updated_at, \
           substr(COALESCE(json_extract(payload_json, '$.output'), ''), 1, 8192) AS output_text \
         FROM orchestration_v2_projection_turn_items \
         WHERE thread_id IN (SELECT thread_id FROM preview_threads) \
           AND type = 'dynamic_tool' \
           AND status = 'completed' \
           AND instr(payload_json, 'html_render') > 0 \
           AND json_valid(payload_json) \
           AND json_extract(payload_json, '$.toolName') IN ('t3-code.html_render', 'mcp__t3-code__html_render') \
         ORDER BY updated_at DESC \
         LIMIT {MAX_HTML_RENDER_ROWS};\n"
    )
}

fn append_workflow_queries(sql: &mut String, has_runs: bool, has_threads: bool) {
    if has_runs && has_threads {
        let not_settled_t = sql_thread_not_settled("t.payload_json");
        let not_snoozed_t = sql_thread_not_actively_snoozed("t.payload_json");
        let _ = writeln!(
            sql,
            "SELECT 'workflow_wait' AS _k, \
               w.run_id, w.name AS wait_name, w.workflow, w.opened_at, w.deadline, \
               substr(COALESCE(w.request_json, ''), 1, 8192) AS request_json, \
               r.title AS run_title, r.status AS run_status, r.detail AS run_detail, \
               r.subject_key, substr(COALESCE(r.input_json, ''), 1, 4096) AS input_json \
             FROM workflow_waits w \
             LEFT JOIN workflow_runs r ON r.run_id = w.run_id \
             LEFT JOIN orchestration_v2_projection_threads t ON t.thread_id = COALESCE(\
               CASE WHEN json_valid(r.input_json) THEN NULLIF(trim(COALESCE(json_extract(r.input_json, '$.threadId'), '')), '') END, \
               CASE WHEN json_valid(r.input_json) THEN NULLIF(trim(COALESCE(json_extract(r.input_json, '$.thread_id'), '')), '') END, \
               NULLIF(trim(COALESCE(r.subject_key, '')), '')\
             ) \
             WHERE w.signalled_at IS NULL \
               AND (\
                 t.thread_id IS NULL \
                 OR (\
                   t.deleted_at IS NULL \
                   AND t.archived_at IS NULL \
                   AND (NOT json_valid(t.payload_json) OR (\
                     json_extract(t.payload_json, '$.deletedAt') IS NULL \
                     AND json_extract(t.payload_json, '$.archivedAt') IS NULL \
                     {not_settled_t} \
                     AND {not_snoozed_t}\
                   ))\
                 )\
               ) \
             ORDER BY w.opened_at DESC \
             LIMIT 64;"
        );
    } else if has_runs {
        sql.push_str(
            "SELECT 'workflow_wait' AS _k, \
               w.run_id, w.name AS wait_name, w.workflow, w.opened_at, w.deadline, \
               substr(COALESCE(w.request_json, ''), 1, 8192) AS request_json, \
               r.title AS run_title, r.status AS run_status, r.detail AS run_detail, \
               r.subject_key, substr(COALESCE(r.input_json, ''), 1, 4096) AS input_json \
             FROM workflow_waits w \
             LEFT JOIN workflow_runs r ON r.run_id = w.run_id \
             WHERE w.signalled_at IS NULL \
             ORDER BY w.opened_at DESC \
             LIMIT 64;\n",
        );
    } else {
        sql.push_str(
            "SELECT 'workflow_wait' AS _k, \
               run_id, name AS wait_name, workflow, opened_at, deadline, \
               substr(COALESCE(request_json, ''), 1, 8192) AS request_json \
             FROM workflow_waits \
             WHERE signalled_at IS NULL \
             ORDER BY opened_at DESC \
             LIMIT 64;\n",
        );
    }
}

/// Runs a strictly read-only SQL script via the `sqlite3` CLI (`-init /dev/null -bail -readonly -json`),
/// prepending `PRAGMA query_only = ON; PRAGMA busy_timeout = 500;`, with fixed timeout and
/// bounded stdout/stderr caps.
fn run_sqlite3_json(
    sqlite3_bin: &Path,
    db_path: &Path,
    sql: &str,
    timeout: Duration,
) -> Result<Vec<Value>, String> {
    let safe_db_arg = safe_cli_path_arg(db_path);
    let mut cmd = Command::new(sqlite3_bin);
    cmd.arg("-init")
        .arg("/dev/null")
        .arg("-bail")
        .arg("-readonly")
        .arg("-json")
        .arg(&safe_db_arg)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    let mut child =
        spawn_retry_busy(&mut cmd).map_err(|e| format!("failed to launch sqlite3: {e}"))?;

    let mut stdin = child
        .stdin
        .take()
        .ok_or_else(|| "sqlite3 stdin pipe unavailable".to_owned())?;
    let stdout = child
        .stdout
        .take()
        .ok_or_else(|| "sqlite3 stdout pipe unavailable".to_owned())?;
    let stderr = child
        .stderr
        .take()
        .ok_or_else(|| "sqlite3 stderr pipe unavailable".to_owned())?;

    let full_sql = format!("PRAGMA query_only = ON;\nPRAGMA busy_timeout = 500;\n{sql}");
    let writer = std::thread::spawn(move || {
        let _ = stdin.write_all(full_sql.as_bytes());
        let _ = stdin.flush();
    });
    let out_reader = std::thread::spawn(move || read_bounded(stdout, MAX_SQLITE_STDOUT_BYTES));
    let err_reader = std::thread::spawn(move || read_bounded(stderr, MAX_SQLITE_STDERR_BYTES));

    let deadline = Instant::now() + timeout;
    let status = loop {
        match child.try_wait() {
            Ok(Some(s)) => break s,
            Ok(None) => {
                if Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    let _ = writer.join();
                    let _ = out_reader.join();
                    let _ = err_reader.join();
                    return Err(format!(
                        "sqlite3 query timed out after {}ms",
                        timeout.as_millis()
                    ));
                }
                std::thread::sleep(Duration::from_millis(10));
            }
            Err(e) => {
                let _ = child.kill();
                let _ = child.wait();
                let _ = writer.join();
                let _ = out_reader.join();
                let _ = err_reader.join();
                return Err(format!("sqlite3 wait failed: {e}"));
            }
        }
    };

    let _ = writer.join();
    let (stdout_bytes, stdout_truncated) = out_reader
        .join()
        .map_err(|_| "sqlite3 stdout reader panicked".to_owned())??;
    let (stderr_bytes, _) = err_reader
        .join()
        .map_err(|_| "sqlite3 stderr reader panicked".to_owned())??;

    if stdout_truncated {
        return Err(format!(
            "sqlite3 stdout exceeded {MAX_SQLITE_STDOUT_BYTES} byte cap"
        ));
    }
    if !status.success() {
        let err_msg = String::from_utf8_lossy(&stderr_bytes).trim().to_owned();
        return Err(if err_msg.is_empty() {
            format!("sqlite3 exited with status {status}")
        } else {
            format!("sqlite3 error: {err_msg}")
        });
    }

    parse_json_arrays(&stdout_bytes)
}

fn spawn_retry_busy(cmd: &mut Command) -> std::io::Result<std::process::Child> {
    let mut attempt = 0u8;
    loop {
        match cmd.spawn() {
            Ok(child) => return Ok(child),
            Err(e) if e.kind() == std::io::ErrorKind::ExecutableFileBusy && attempt < 8 => {
                attempt += 1;
                std::thread::sleep(Duration::from_millis(5 * u64::from(attempt)));
            }
            Err(e) => return Err(e),
        }
    }
}

fn safe_cli_path_arg(path: &Path) -> PathBuf {
    if path.to_string_lossy().starts_with('-') {
        Path::new(".").join(path)
    } else {
        path.to_path_buf()
    }
}

fn read_bounded(mut reader: impl Read, max_bytes: usize) -> Result<(Vec<u8>, bool), String> {
    let mut buf = Vec::new();
    let mut chunk = [0u8; 8192];
    let mut truncated = false;
    loop {
        let n = reader
            .read(&mut chunk)
            .map_err(|e| format!("pipe read error: {e}"))?;
        if n == 0 {
            break;
        }
        if !truncated {
            let remaining = max_bytes.saturating_sub(buf.len());
            if n <= remaining {
                buf.extend_from_slice(&chunk[..n]);
            } else {
                buf.extend_from_slice(&chunk[..remaining]);
                truncated = true;
            }
        }
    }
    Ok((buf, truncated))
}

fn parse_json_arrays(bytes: &[u8]) -> Result<Vec<Value>, String> {
    let trimmed = std::str::from_utf8(bytes)
        .map_err(|_| "sqlite3 output was not valid UTF-8".to_owned())?
        .trim();
    if trimmed.is_empty() {
        return Ok(Vec::new());
    }
    let mut rows = Vec::new();
    let stream = serde_json::Deserializer::from_str(trimmed).into_iter::<Vec<Value>>();
    for chunk in stream {
        let arr = chunk.map_err(|e| format!("failed to parse sqlite3 JSON output: {e}"))?;
        // Skip `PRAGMA busy_timeout = 500;` ack row `[{"timeout":500}]`.
        if arr.len() == 1
            && let Some(obj) = arr[0].as_object()
            && obj.len() == 1
            && obj.contains_key("timeout")
        {
            continue;
        }
        rows.extend(arr);
    }
    Ok(rows)
}

fn str_field(v: &Value, key: &str) -> Option<String> {
    match v.get(key) {
        Some(Value::String(s)) => Some(s.clone()),
        Some(Value::Number(n)) => Some(n.to_string()),
        Some(Value::Bool(b)) => Some(b.to_string()),
        _ => None,
    }
}

fn non_empty_str_field(v: &Value, key: &str) -> Option<String> {
    str_field(v, key).filter(|s| !s.trim().is_empty())
}

fn u32_field(v: &Value, key: &str) -> u32 {
    v.get(key)
        .and_then(Value::as_u64)
        .and_then(|n| u32::try_from(n).ok())
        .unwrap_or(0)
}

fn parse_snapshot_rows(rows: Vec<Value>) -> T3SqliteSnapshot {
    let mut snap = T3SqliteSnapshot::default();
    for row in rows {
        match row.get("_k").and_then(Value::as_str) {
            Some("project") => push_project_row(&row, &mut snap.projects),
            Some("thread") => push_thread_row(&row, &mut snap.threads),
            Some("latest_run") => push_latest_run_row(&row, &mut snap.latest_runs),
            Some("subagent_counts") => push_subagent_row(&row, &mut snap.subagent_counts),
            Some("runtime_request") => push_runtime_request_row(&row, &mut snap.runtime_requests),
            Some("blocker_turn_item") => {
                push_blocker_turn_item_row(&row, &mut snap.blocker_turn_items);
            }
            Some("html_render") => push_html_render_row(&row, &mut snap.html_renders),
            Some("assistant_message") => {
                push_assistant_message_row(&row, &mut snap.assistant_messages);
            }
            Some("workflow_wait") => push_workflow_wait_row(&row, &mut snap.workflow_waits),
            _ => {}
        }
    }
    snap
}

fn push_project_row(row: &Value, out: &mut Vec<RawProject>) {
    if let (Some(project_id), Some(workspace_root)) = (
        non_empty_str_field(row, "project_id"),
        non_empty_str_field(row, "workspace_root"),
    ) {
        out.push(RawProject {
            project_id,
            title: str_field(row, "title").unwrap_or_default(),
            workspace_root,
            updated_at: str_field(row, "updated_at").unwrap_or_default(),
        });
    }
}

fn push_thread_row(row: &Value, out: &mut Vec<RawThread>) {
    if let Some(thread_id) = non_empty_str_field(row, "thread_id") {
        out.push(RawThread {
            thread_id,
            project_id: str_field(row, "project_id").unwrap_or_default(),
            title: str_field(row, "title").unwrap_or_default(),
            updated_at: str_field(row, "updated_at").unwrap_or_default(),
            branch: non_empty_str_field(row, "branch"),
            parent_thread_id: non_empty_str_field(row, "parent_thread_id"),
            root_thread_id: non_empty_str_field(row, "root_thread_id"),
            relationship: non_empty_str_field(row, "relationship"),
            settled_override: non_empty_str_field(row, "settled_override"),
            settled_at: non_empty_str_field(row, "settled_at"),
            unsettled_at: non_empty_str_field(row, "unsettled_at"),
            snoozed_until: non_empty_str_field(row, "snoozed_until"),
            pull_requests_json: non_empty_str_field(row, "pull_requests_json"),
        });
    }
}

fn push_latest_run_row(row: &Value, out: &mut Vec<RawLatestRun>) {
    if let (Some(thread_id), Some(run_id)) = (
        non_empty_str_field(row, "thread_id"),
        non_empty_str_field(row, "run_id"),
    ) {
        out.push(RawLatestRun {
            thread_id,
            run_id,
            status: str_field(row, "status").unwrap_or_default(),
            completed_at: non_empty_str_field(row, "completed_at"),
        });
    }
}

fn push_subagent_row(row: &Value, out: &mut Vec<RawSubagentRollup>) {
    if let Some(thread_id) = non_empty_str_field(row, "thread_id") {
        out.push(RawSubagentRollup {
            thread_id,
            running: u32_field(row, "running"),
            completed: u32_field(row, "completed"),
            failed: u32_field(row, "failed"),
            total: u32_field(row, "total"),
        });
    }
}

fn push_runtime_request_row(row: &Value, out: &mut Vec<RawRuntimeRequest>) {
    if let (Some(runtime_request_id), Some(thread_id)) = (
        non_empty_str_field(row, "runtime_request_id"),
        non_empty_str_field(row, "thread_id"),
    ) {
        out.push(RawRuntimeRequest {
            runtime_request_id,
            thread_id,
            kind: str_field(row, "kind").unwrap_or_default(),
            status: str_field(row, "status").unwrap_or_default(),
            created_at: str_field(row, "created_at").unwrap_or_default(),
            title: non_empty_str_field(row, "title"),
            prompt: non_empty_str_field(row, "prompt"),
            reason: non_empty_str_field(row, "reason"),
            label: non_empty_str_field(row, "label"),
            hint: non_empty_str_field(row, "hint"),
            command: non_empty_str_field(row, "command"),
            questions_json: non_empty_str_field(row, "questions_json"),
            options_json: non_empty_str_field(row, "options_json"),
        });
    }
}

fn push_blocker_turn_item_row(row: &Value, out: &mut Vec<RawBlockerTurnItem>) {
    if let (Some(turn_item_id), Some(thread_id)) = (
        non_empty_str_field(row, "turn_item_id"),
        non_empty_str_field(row, "thread_id"),
    ) {
        out.push(RawBlockerTurnItem {
            turn_item_id,
            thread_id,
            item_type: str_field(row, "item_type").unwrap_or_default(),
            status: str_field(row, "status").unwrap_or_default(),
            updated_at: str_field(row, "updated_at").unwrap_or_default(),
            request_id: non_empty_str_field(row, "request_id"),
            title: non_empty_str_field(row, "title"),
            label: non_empty_str_field(row, "label"),
            reason: non_empty_str_field(row, "reason"),
            prompt: non_empty_str_field(row, "prompt"),
            hint: non_empty_str_field(row, "hint"),
            questions_json: non_empty_str_field(row, "questions_json"),
            options_json: non_empty_str_field(row, "options_json"),
        });
    }
}

fn push_html_render_row(row: &Value, out: &mut Vec<RawHtmlRender>) {
    if let (Some(thread_id), Some(turn_item_id), Some(output_text)) = (
        non_empty_str_field(row, "thread_id"),
        non_empty_str_field(row, "turn_item_id"),
        non_empty_str_field(row, "output_text"),
    ) {
        out.push(RawHtmlRender {
            thread_id,
            turn_item_id,
            updated_at: str_field(row, "updated_at").unwrap_or_default(),
            output_text,
        });
    }
}

fn push_assistant_message_row(row: &Value, out: &mut Vec<RawAssistantMessage>) {
    if let Some(thread_id) = non_empty_str_field(row, "thread_id") {
        out.push(RawAssistantMessage {
            thread_id,
            text_tail: non_empty_str_field(row, "text_tail"),
            attachments_json: non_empty_str_field(row, "attachments_json"),
        });
    }
}

fn push_workflow_wait_row(row: &Value, out: &mut Vec<RawWorkflowWait>) {
    if let (Some(run_id), Some(wait_name)) = (
        non_empty_str_field(row, "run_id"),
        non_empty_str_field(row, "wait_name"),
    ) {
        out.push(RawWorkflowWait {
            run_id,
            wait_name,
            workflow: str_field(row, "workflow").unwrap_or_default(),
            opened_at: str_field(row, "opened_at").unwrap_or_default(),
            deadline: non_empty_str_field(row, "deadline"),
            request_json: non_empty_str_field(row, "request_json"),
            run_title: non_empty_str_field(row, "run_title"),
            run_status: non_empty_str_field(row, "run_status"),
            run_detail: non_empty_str_field(row, "run_detail"),
            subject_key: non_empty_str_field(row, "subject_key"),
            input_json: non_empty_str_field(row, "input_json"),
        });
    }
}
