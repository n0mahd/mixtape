//! Assembles a validated, secret-redacted [`MachineBoardReport`] from T3's read-only
//! `statev2.sqlite` snapshot, `environment-id`, verified local preview attachments, and each
//! project's `.t3-project/board.md`.

use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Path, PathBuf};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use mixtape_core::board::{
    BOARD_SCHEMA_VERSION, BlockerKind, BoardBlocker, BoardDoneItem, BoardNeedItem, BoardPr,
    BoardPreviewRef, BoardProject, BoardThread, BoardWorkstream, ChecksState,
    MAX_BLOCKERS_PER_THREAD, MAX_CHOICES, MAX_NEEDS, MAX_PREVIEWS_PER_ITEM, MAX_PROJECTS,
    MAX_PRS_PER_THREAD, MAX_RECENT_DONE, MAX_REPORT_BYTES, MAX_SNIPPET_BYTES, MAX_THREADS,
    MAX_WORKSTREAMS, MachineBoardReport, ParsedBoardMd, PrState, PreviewKind, SubagentCounts,
    ThreadStatus, classify_assistant_turn, is_actively_snoozed, is_safe_http_url,
    is_thread_settled, is_thread_unsettled, is_valid_attachment_id, is_valid_t3_id,
    needs_you_priority, sanitize_machine_slug, thread_is_question_candidate, unix_secs_to_iso8601,
};
use mixtape_fs::board::{read_environment_id, read_project_board, resolve_attachment_path};
use serde_json::Value;

use super::t3_sqlite::{
    DEFAULT_SQLITE_TIMEOUT, RawAssistantMessage, RawBlockerTurnItem, RawHtmlRender, RawProject,
    RawRuntimeRequest, RawWorkflowWait, T3SqliteSnapshot, read_t3_snapshot,
};

/// Configuration for collecting a local [`MachineBoardReport`].
#[derive(Clone, Debug)]
pub struct BoardCollectorConfig {
    /// Path to T3 Code's `userdata` directory (default `~/.t3/userdata`).
    pub t3_userdata_dir: PathBuf,
    /// Stable machine identifier (normalized via [`sanitize_machine_slug`]).
    pub machine_id: String,
    /// Human-readable machine display name.
    pub machine_name: String,
    /// Optional explicit path to the `sqlite3` CLI binary (defaults to `$PATH` lookup).
    pub sqlite3_bin: Option<PathBuf>,
    /// Wall-clock timeout for `sqlite3` CLI invocations.
    pub sqlite_timeout: Duration,
}

impl BoardCollectorConfig {
    /// Builds default collector config for a home directory and machine label.
    #[must_use]
    pub fn for_home(home: &Path, machine_name: &str) -> Self {
        let display = if machine_name.trim().is_empty() {
            "This machine".to_owned()
        } else {
            machine_name.trim().to_owned()
        };
        Self {
            t3_userdata_dir: home.join(".t3").join("userdata"),
            machine_id: sanitize_machine_slug(&display),
            machine_name: display,
            sqlite3_bin: None,
            sqlite_timeout: DEFAULT_SQLITE_TIMEOUT,
        }
    }
}

/// Collects, sanitizes, and validates this machine's Live Work Board snapshot.
///
/// Degrades gracefully to an empty valid [`MachineBoardReport`] when `sqlite3` or
/// `statev2.sqlite` is absent.
///
/// # Errors
/// If `statev2.sqlite` exists and is unsafe/unreadable, `sqlite3` fails/times out, or the
/// assembled report fails [`MachineBoardReport::validate`].
pub fn collect_machine_board(cfg: &BoardCollectorConfig) -> Result<MachineBoardReport, String> {
    let collected_at = now_unix_secs();
    let machine_id = sanitize_machine_slug(&cfg.machine_id);
    let machine_name = if cfg.machine_name.trim().is_empty() {
        machine_id.clone()
    } else {
        cfg.machine_name.trim().to_owned()
    };
    let environment_id = read_environment_id(&cfg.t3_userdata_dir);
    let attachments_dir = cfg.t3_userdata_dir.join("attachments");

    let Some(snapshot) = read_t3_snapshot(
        &cfg.t3_userdata_dir,
        cfg.sqlite3_bin.as_deref(),
        cfg.sqlite_timeout,
    )?
    else {
        let mut empty = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id,
            machine_name,
            environment_id,
            collected_at,
            ..MachineBoardReport::default()
        };
        empty.sanitize();
        empty
            .validate()
            .map_err(|e| format!("empty board report invalid: {e}"))?;
        return Ok(empty);
    };

    let now_iso = unix_secs_to_iso8601(collected_at);
    let project_bundle = collect_projects(&snapshot.projects);
    let mut threads = collect_threads(
        &snapshot,
        &attachments_dir,
        &project_bundle.project_has_board,
        &now_iso,
    );
    let project_coordinator =
        assign_coordinators(&mut threads, &project_bundle.project_has_board, &now_iso);
    let waiting_on_you = collect_waiting_on_you(
        &threads,
        &snapshot.workflow_waits,
        &project_bundle,
        &project_coordinator,
        &machine_id,
        &machine_name,
        environment_id.as_deref(),
        &now_iso,
    );

    let mut report = MachineBoardReport {
        schema_version: BOARD_SCHEMA_VERSION,
        machine_id,
        machine_name,
        environment_id,
        collected_at,
        remote_actions_enabled: false,
        projects: project_bundle.projects,
        threads,
        waiting_on_you,
        workstreams: project_bundle.workstreams,
        recent_done: project_bundle.recent_done,
    };

    report.sanitize();
    trim_to_report_budget(&mut report);
    report
        .validate()
        .map_err(|e| format!("assembled board report failed validation: {e}"))?;
    Ok(report)
}

struct ProjectBundle {
    projects: Vec<BoardProject>,
    project_titles: BTreeMap<String, String>,
    project_has_board: BTreeSet<String>,
    parsed_boards: Vec<(String, String, ParsedBoardMd)>,
    workstreams: Vec<BoardWorkstream>,
    recent_done: Vec<BoardDoneItem>,
}

fn collect_projects(raw_projects: &[RawProject]) -> ProjectBundle {
    let mut projects: Vec<BoardProject> = Vec::new();
    let mut project_titles: BTreeMap<String, String> = BTreeMap::new();
    let mut project_has_board: BTreeSet<String> = BTreeSet::new();
    let mut parsed_boards: Vec<(String, String, ParsedBoardMd)> = Vec::new();
    let mut workstreams: Vec<BoardWorkstream> = Vec::new();
    let mut recent_done: Vec<BoardDoneItem> = Vec::new();
    let mut seen_projects: BTreeSet<String> = BTreeSet::new();

    for raw in raw_projects {
        if projects.len() >= MAX_PROJECTS || !seen_projects.insert(raw.project_id.clone()) {
            continue;
        }
        let ws_path = Path::new(&raw.workspace_root);
        let repo_name = ws_path
            .file_name()
            .and_then(|s| s.to_str())
            .filter(|s| !s.trim().is_empty())
            .map_or_else(|| raw.title.clone(), str::to_owned);
        let title = if raw.title.trim().is_empty() {
            repo_name.clone()
        } else {
            raw.title.trim().to_owned()
        };

        let board_md = read_project_board(ws_path);
        let has_board_md = board_md.is_some();
        if let Some(parsed) = board_md {
            project_has_board.insert(raw.project_id.clone());
            for mut ws in parsed.workstreams.clone() {
                if workstreams.len() >= MAX_WORKSTREAMS {
                    break;
                }
                ws.project_id.clone_from(&raw.project_id);
                workstreams.push(ws);
            }
            for mut done in parsed.recent_done.clone() {
                if recent_done.len() >= MAX_RECENT_DONE {
                    break;
                }
                done.project_id.clone_from(&raw.project_id);
                recent_done.push(done);
            }
            parsed_boards.push((raw.project_id.clone(), title.clone(), parsed));
        }

        project_titles.insert(raw.project_id.clone(), title.clone());
        projects.push(BoardProject {
            project_id: raw.project_id.clone(),
            title,
            repo_name,
            has_board_md,
        });
    }

    ProjectBundle {
        projects,
        project_titles,
        project_has_board,
        parsed_boards,
        workstreams,
        recent_done,
    }
}

struct ThreadIndexes<'a> {
    latest_runs: BTreeMap<&'a str, &'a str>,
    subagent_counts: BTreeMap<&'a str, SubagentCounts>,
    reqs_by_thread: BTreeMap<&'a str, Vec<&'a RawRuntimeRequest>>,
    blocker_items_by_thread: BTreeMap<&'a str, Vec<&'a RawBlockerTurnItem>>,
    html_renders_by_thread: BTreeMap<&'a str, Vec<&'a RawHtmlRender>>,
    assistant_by_thread: BTreeMap<&'a str, &'a RawAssistantMessage>,
}

fn index_snapshot(snapshot: &T3SqliteSnapshot) -> ThreadIndexes<'_> {
    let latest_runs = snapshot
        .latest_runs
        .iter()
        .map(|r| (r.thread_id.as_str(), r.status.as_str()))
        .collect();
    let subagent_counts = snapshot
        .subagent_counts
        .iter()
        .map(|s| {
            (
                s.thread_id.as_str(),
                SubagentCounts {
                    running: s.running,
                    completed: s.completed,
                    failed: s.failed,
                    total: s.total,
                },
            )
        })
        .collect();
    let mut reqs_by_thread: BTreeMap<&str, Vec<&RawRuntimeRequest>> = BTreeMap::new();
    for req in &snapshot.runtime_requests {
        reqs_by_thread
            .entry(req.thread_id.as_str())
            .or_default()
            .push(req);
    }
    let mut blocker_items_by_thread: BTreeMap<&str, Vec<&RawBlockerTurnItem>> = BTreeMap::new();
    for item in &snapshot.blocker_turn_items {
        blocker_items_by_thread
            .entry(item.thread_id.as_str())
            .or_default()
            .push(item);
    }
    let mut html_renders_by_thread: BTreeMap<&str, Vec<&RawHtmlRender>> = BTreeMap::new();
    for hr in &snapshot.html_renders {
        html_renders_by_thread
            .entry(hr.thread_id.as_str())
            .or_default()
            .push(hr);
    }
    let assistant_by_thread = snapshot
        .assistant_messages
        .iter()
        .map(|m| (m.thread_id.as_str(), m))
        .collect();

    ThreadIndexes {
        latest_runs,
        subagent_counts,
        reqs_by_thread,
        blocker_items_by_thread,
        html_renders_by_thread,
        assistant_by_thread,
    }
}

fn collect_threads(
    snapshot: &T3SqliteSnapshot,
    attachments_dir: &Path,
    project_has_board: &BTreeSet<String>,
    now_iso: &str,
) -> Vec<BoardThread> {
    let idx = index_snapshot(snapshot);
    let mut threads: Vec<BoardThread> = Vec::new();
    let mut seen_threads: BTreeSet<String> = BTreeSet::new();

    for raw in &snapshot.threads {
        if threads.len() >= MAX_THREADS
            || !is_valid_t3_id(&raw.thread_id)
            || is_thread_settled(
                raw.settled_override.as_deref(),
                raw.settled_at.as_deref(),
                raw.unsettled_at.as_deref(),
            )
            || is_actively_snoozed(raw.snoozed_until.as_deref(), now_iso)
            || !seen_threads.insert(raw.thread_id.clone())
        {
            continue;
        }
        threads.push(build_board_thread(
            raw,
            &idx,
            attachments_dir,
            project_has_board,
            now_iso,
        ));
    }

    threads
}

fn build_board_thread(
    raw: &super::t3_sqlite::RawThread,
    idx: &ThreadIndexes<'_>,
    attachments_dir: &Path,
    project_has_board: &BTreeSet<String>,
    now_iso: &str,
) -> BoardThread {
    let tid = raw.thread_id.as_str();
    let parent_thread_id = raw
        .parent_thread_id
        .as_deref()
        .filter(|id| is_valid_t3_id(id))
        .map(str::to_owned);
    let root_thread_id = raw
        .root_thread_id
        .as_deref()
        .filter(|id| is_valid_t3_id(id))
        .map(str::to_owned);
    let relationship = raw
        .relationship
        .as_deref()
        .filter(|r| *r == "subagent" || *r == "fork")
        .map(str::to_owned);
    let unsettled = is_thread_unsettled(
        raw.settled_override.as_deref(),
        raw.settled_at.as_deref(),
        raw.unsettled_at.as_deref(),
    );

    let counts = idx.subagent_counts.get(tid).copied().unwrap_or_default();
    let pull_requests = raw
        .pull_requests_json
        .as_deref()
        .map_or_default(parse_pull_requests);
    let assistant_msg = idx.assistant_by_thread.get(tid).copied();
    let previews = collect_thread_previews(
        idx.html_renders_by_thread.get(tid).map(Vec::as_slice),
        assistant_msg,
        attachments_dir,
    );
    let mut blockers = collect_thread_blockers(
        idx.blocker_items_by_thread.get(tid).map(Vec::as_slice),
        idx.reqs_by_thread.get(tid).map(Vec::as_slice),
    );

    let mut status = if blockers.is_empty() {
        map_run_status(idx.latest_runs.get(tid).copied())
    } else {
        ThreadStatus::WaitingOnYou
    };

    let assistant_text = assistant_msg.and_then(|m| m.text_tail.as_deref());
    if blockers.is_empty()
        && thread_is_question_candidate(status, unsettled, raw.snoozed_until.as_deref(), now_iso)
        && let Some(text) = assistant_text
        && let Some(q) = classify_assistant_turn(text)
    {
        let detail = (!q.context_snippet.trim().is_empty()).then_some(q.context_snippet);
        blockers.push(BoardBlocker {
            kind: BlockerKind::AssistantQuestion,
            request_id: None,
            headline: q.headline,
            detail,
            choices: q.choices,
            can_reply_via_cli: true,
            workflow_run_id: None,
            workflow_wait_name: None,
        });
        status = ThreadStatus::WaitingOnYou;
    }

    let last_assistant_snippet = assistant_text.and_then(extract_assistant_snippet);
    let is_coordinator = parent_thread_id.is_none()
        && project_has_board.contains(&raw.project_id)
        && (counts.total > 0 || raw.title.to_ascii_lowercase().contains("coordinator"));

    BoardThread {
        thread_id: raw.thread_id.clone(),
        project_id: raw.project_id.clone(),
        title: raw.title.clone(),
        parent_thread_id,
        root_thread_id,
        relationship,
        status,
        branch: raw.branch.clone(),
        updated_at: raw.updated_at.clone(),
        unsettled,
        snoozed_until: raw.snoozed_until.clone(),
        subagent_counts: counts,
        pull_requests,
        blockers,
        previews,
        last_assistant_snippet,
        is_coordinator,
    }
}

fn collect_thread_previews(
    html_renders: Option<&[&RawHtmlRender]>,
    assistant_msg: Option<&RawAssistantMessage>,
    attachments_dir: &Path,
) -> Vec<BoardPreviewRef> {
    let mut previews: Vec<BoardPreviewRef> = Vec::new();
    let mut seen_att_ids: BTreeSet<String> = BTreeSet::new();
    if let Some(renders) = html_renders {
        for render in renders {
            if previews.len() >= MAX_PREVIEWS_PER_ITEM {
                break;
            }
            if let Some(preview) = parse_html_render_preview(&render.output_text, attachments_dir)
                && seen_att_ids.insert(preview.attachment_id.clone())
            {
                previews.push(preview);
            }
        }
    }
    if let Some(msg) = assistant_msg
        && let Some(att_json) = msg.attachments_json.as_deref()
    {
        for preview in parse_image_previews(att_json, attachments_dir) {
            if previews.len() >= MAX_PREVIEWS_PER_ITEM {
                break;
            }
            if seen_att_ids.insert(preview.attachment_id.clone()) {
                previews.push(preview);
            }
        }
    }
    previews
}

fn collect_thread_blockers(
    turn_items: Option<&[&RawBlockerTurnItem]>,
    runtime_requests: Option<&[&RawRuntimeRequest]>,
) -> Vec<BoardBlocker> {
    let mut blockers: Vec<BoardBlocker> = Vec::new();
    let mut seen_req_ids: BTreeSet<String> = BTreeSet::new();

    if let Some(items) = turn_items {
        for item in items {
            if blockers.len() >= MAX_BLOCKERS_PER_THREAD {
                break;
            }
            if let Some(blocker) = blocker_from_turn_item(item) {
                if let Some(rid) = blocker.request_id.as_ref() {
                    seen_req_ids.insert(rid.clone());
                }
                seen_req_ids.insert(item.turn_item_id.clone());
                blockers.push(blocker);
            }
        }
    }
    if let Some(reqs) = runtime_requests {
        for req in reqs {
            if blockers.len() >= MAX_BLOCKERS_PER_THREAD {
                break;
            }
            if seen_req_ids.contains(&req.runtime_request_id) {
                continue;
            }
            seen_req_ids.insert(req.runtime_request_id.clone());
            blockers.push(blocker_from_runtime_request(req));
        }
    }
    blockers
}

fn assign_coordinators(
    threads: &mut [BoardThread],
    project_has_board: &BTreeSet<String>,
    now_iso: &str,
) -> BTreeMap<String, String> {
    let mut project_coordinator: BTreeMap<String, String> = BTreeMap::new();
    for thread in threads.iter_mut() {
        if is_actively_snoozed(thread.snoozed_until.as_deref(), now_iso) {
            thread.is_coordinator = false;
            continue;
        }
        if thread.is_coordinator {
            project_coordinator
                .entry(thread.project_id.clone())
                .or_insert_with(|| thread.thread_id.clone());
        }
    }
    for thread in threads.iter_mut() {
        if !is_actively_snoozed(thread.snoozed_until.as_deref(), now_iso)
            && thread.parent_thread_id.is_none()
            && project_has_board.contains(&thread.project_id)
            && !project_coordinator.contains_key(&thread.project_id)
        {
            thread.is_coordinator = true;
            project_coordinator.insert(thread.project_id.clone(), thread.thread_id.clone());
        }
    }
    project_coordinator
}

#[allow(clippy::too_many_arguments)]
fn collect_waiting_on_you(
    threads: &[BoardThread],
    workflow_waits: &[RawWorkflowWait],
    project_bundle: &ProjectBundle,
    project_coordinator: &BTreeMap<String, String>,
    machine_id: &str,
    machine_name: &str,
    environment_id: Option<&str>,
    now_iso: &str,
) -> Vec<BoardNeedItem> {
    let mut waiting_on_you: Vec<BoardNeedItem> = Vec::new();

    for thread in threads {
        if is_actively_snoozed(thread.snoozed_until.as_deref(), now_iso) {
            continue;
        }
        let project_title = project_bundle
            .project_titles
            .get(&thread.project_id)
            .cloned()
            .unwrap_or_else(|| thread.project_id.clone());
        for (idx, blocker) in thread.blockers.iter().enumerate() {
            let need_id = blocker.request_id.as_deref().map_or_else(
                || format!("thread:{}:{idx}", thread.thread_id),
                |rid| format!("req:{rid}"),
            );
            let context_snippet = blocker
                .detail
                .clone()
                .or_else(|| thread.last_assistant_snippet.clone())
                .unwrap_or_default();
            waiting_on_you.push(BoardNeedItem {
                id: need_id,
                machine_id: machine_id.to_owned(),
                machine_name: machine_name.to_owned(),
                project_title: project_title.clone(),
                thread_id: thread.thread_id.clone(),
                environment_id: environment_id.map(str::to_owned),
                headline: blocker.headline.clone(),
                context_snippet,
                kind: blocker.kind,
                choices: blocker.choices.clone(),
                can_reply_via_cli: blocker.can_reply_via_cli,
                workflow_run_id: blocker.workflow_run_id.clone(),
                workflow_wait_name: blocker.workflow_wait_name.clone(),
                previews: thread.previews.clone(),
                updated_at: thread.updated_at.clone(),
                source_priority: needs_you_priority(blocker.kind),
            });
        }
    }

    for wait in workflow_waits {
        if let Some(need) = need_from_workflow_wait(wait, machine_id, machine_name, environment_id)
        {
            waiting_on_you.push(need);
        }
    }

    for (project_id, project_title, parsed) in &project_bundle.parsed_boards {
        let coord_tid = project_coordinator
            .get(project_id)
            .cloned()
            .unwrap_or_default();
        let can_reply_via_cli = is_valid_t3_id(&coord_tid);
        for (idx, item) in parsed.waiting_on_you.iter().enumerate() {
            waiting_on_you.push(BoardNeedItem {
                id: format!("boardmd:{project_id}:{idx}"),
                machine_id: machine_id.to_owned(),
                machine_name: machine_name.to_owned(),
                project_title: project_title.clone(),
                thread_id: coord_tid.clone(),
                environment_id: environment_id.map(str::to_owned),
                headline: item.headline.clone(),
                context_snippet: item.detail.clone().unwrap_or_default(),
                kind: BlockerKind::BoardMdWaiting,
                choices: item.choices.clone(),
                can_reply_via_cli,
                workflow_run_id: None,
                workflow_wait_name: None,
                previews: Vec::new(),
                updated_at: String::new(),
                source_priority: needs_you_priority(BlockerKind::BoardMdWaiting),
            });
        }
    }

    waiting_on_you.sort_by(|a, b| {
        Reverse(a.source_priority)
            .cmp(&Reverse(b.source_priority))
            .then_with(|| Reverse(&a.updated_at).cmp(&Reverse(&b.updated_at)))
            .then_with(|| a.id.cmp(&b.id))
    });
    waiting_on_you.truncate(MAX_NEEDS);
    waiting_on_you
}

fn now_unix_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn map_run_status(status: Option<&str>) -> ThreadStatus {
    match status.map(str::to_ascii_lowercase).as_deref() {
        Some("running" | "queued" | "preparing" | "starting") => ThreadStatus::Active,
        Some("waiting") => ThreadStatus::WaitingOnYou,
        Some("completed") => ThreadStatus::Completed,
        Some("failed") => ThreadStatus::Failed,
        Some("archived") => ThreadStatus::Archived,
        _ => ThreadStatus::Idle,
    }
}

fn parse_pull_requests(raw_json: &str) -> Vec<BoardPr> {
    let Ok(Value::Array(items)) = serde_json::from_str::<Value>(raw_json) else {
        return Vec::new();
    };
    let mut out = Vec::new();
    for item in items.into_iter().take(MAX_PRS_PER_THREAD) {
        let Some(obj) = item.as_object() else {
            continue;
        };
        let snap = obj.get("snapshot").and_then(Value::as_object);
        let number = obj.get("number").and_then(Value::as_u64).unwrap_or(0);
        let url = obj
            .get("url")
            .and_then(Value::as_str)
            .filter(|u| is_safe_http_url(u))
            .unwrap_or_default()
            .to_owned();
        let repository = obj
            .get("repository")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned();
        if number == 0 && url.is_empty() {
            continue;
        }
        let title = snap
            .and_then(|s| s.get("title"))
            .or_else(|| obj.get("title"))
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned();
        let state_str = snap
            .and_then(|s| s.get("state"))
            .or_else(|| obj.get("state"))
            .and_then(Value::as_str)
            .unwrap_or("open");
        let state = match state_str.to_ascii_lowercase().as_str() {
            "merged" => PrState::Merged,
            "closed" => PrState::Closed,
            _ => PrState::Open,
        };
        let is_draft = snap
            .and_then(|s| s.get("isDraft"))
            .or_else(|| obj.get("isDraft"))
            .and_then(Value::as_bool)
            .unwrap_or(false);
        let checks_str = snap
            .and_then(|s| s.get("checksState"))
            .or_else(|| obj.get("checksState"))
            .and_then(Value::as_str)
            .unwrap_or("");
        let checks_state = match checks_str.to_ascii_lowercase().as_str() {
            "passing" | "success" => ChecksState::Passing,
            "failing" | "failure" | "error" => ChecksState::Failing,
            "pending" | "in_progress" | "queued" => ChecksState::Pending,
            _ => ChecksState::Unknown,
        };
        let review_decision = snap
            .and_then(|s| s.get("reviewDecision"))
            .or_else(|| obj.get("reviewDecision"))
            .and_then(Value::as_str)
            .filter(|s| !s.trim().is_empty())
            .map(str::to_owned);
        let head_branch = snap
            .and_then(|s| s.get("headBranch"))
            .or_else(|| obj.get("headBranch"))
            .and_then(Value::as_str)
            .filter(|s| !s.trim().is_empty())
            .map(str::to_owned);

        out.push(BoardPr {
            repository,
            number,
            url,
            title,
            state,
            is_draft,
            checks_state,
            review_decision,
            head_branch,
        });
    }
    out
}

fn parse_html_render_preview(output_text: &str, attachments_dir: &Path) -> Option<BoardPreviewRef> {
    let parsed: Value = serde_json::from_str(output_text).ok()?;
    let hr = parsed.get("htmlRender").unwrap_or(&parsed);
    let attachment_id = hr.get("attachmentId").and_then(Value::as_str)?.trim();
    if !is_valid_attachment_id(attachment_id) {
        return None;
    }
    let resolved = resolve_attachment_path(attachments_dir, attachment_id, "html")?;
    let size_bytes = fs::metadata(&resolved).ok().map(|m| m.len());
    let title = hr
        .get("title")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or("HTML preview")
        .to_owned();
    let height = hr
        .get("height")
        .and_then(Value::as_u64)
        .and_then(|h| u32::try_from(h).ok())
        .filter(|&h| h > 0);

    Some(BoardPreviewRef {
        attachment_id: attachment_id.to_owned(),
        kind: PreviewKind::HtmlRender,
        title,
        mime_type: Some("text/html".to_owned()),
        height,
        sha256: None,
        size_bytes,
    })
}

fn parse_image_previews(attachments_json: &str, attachments_dir: &Path) -> Vec<BoardPreviewRef> {
    let Ok(Value::Array(items)) = serde_json::from_str::<Value>(attachments_json) else {
        return Vec::new();
    };
    let mut out = Vec::new();
    for item in items.into_iter().take(MAX_PREVIEWS_PER_ITEM) {
        let Some(obj) = item.as_object() else {
            continue;
        };
        if obj.get("type").and_then(Value::as_str) != Some("image") {
            continue;
        }
        let Some(id) = obj.get("id").and_then(Value::as_str).map(str::trim) else {
            continue;
        };
        if !is_valid_attachment_id(id) {
            continue;
        }
        let mime = obj
            .get("mimeType")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_ascii_lowercase();
        let exts: &[&str] = match mime.as_str() {
            "image/png" => &["png"],
            "image/jpeg" | "image/jpg" => &["jpg", "jpeg"],
            "image/webp" => &["webp"],
            _ => &["png", "jpg", "jpeg", "webp"],
        };
        let Some((ext, resolved)) = exts
            .iter()
            .find_map(|&ext| resolve_attachment_path(attachments_dir, id, ext).map(|p| (ext, p)))
        else {
            continue;
        };
        let size_bytes = fs::metadata(&resolved).ok().map(|m| m.len());
        let title = obj
            .get("name")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .unwrap_or("Image preview")
            .to_owned();
        let normalized_mime = match ext {
            "png" => "image/png",
            "jpg" | "jpeg" => "image/jpeg",
            "webp" => "image/webp",
            _ => continue,
        };
        out.push(BoardPreviewRef {
            attachment_id: id.to_owned(),
            kind: PreviewKind::Image,
            title,
            mime_type: Some(normalized_mime.to_owned()),
            height: None,
            sha256: None,
            size_bytes,
        });
    }
    out
}

fn make_blocker(
    kind: BlockerKind,
    request_id: Option<String>,
    headline: String,
    detail: Option<String>,
    choices: Vec<String>,
    can_reply_via_cli: bool,
) -> BoardBlocker {
    BoardBlocker {
        kind,
        request_id,
        headline,
        detail,
        choices,
        can_reply_via_cli,
        workflow_run_id: None,
        workflow_wait_name: None,
    }
}

fn first_non_empty<'a>(candidates: &[Option<&'a str>], fallback: &'a str) -> String {
    candidates
        .iter()
        .flatten()
        .map(|s| s.trim())
        .find(|s| !s.is_empty())
        .unwrap_or(fallback)
        .to_owned()
}

fn blocker_from_turn_item(item: &RawBlockerTurnItem) -> Option<BoardBlocker> {
    let request_id = item
        .request_id
        .as_deref()
        .filter(|id| is_valid_t3_id(id))
        .or_else(|| is_valid_t3_id(&item.turn_item_id).then_some(item.turn_item_id.as_str()))
        .map(str::to_owned);

    match item.item_type.as_str() {
        "secret_request" => {
            // NEVER extract or expose any secret value: metadata headline only, never CLI-replyable.
            let headline = first_non_empty(
                &[item.title.as_deref(), item.label.as_deref()],
                "Secret requested",
            );
            Some(make_blocker(
                BlockerKind::SecretRequest,
                request_id,
                headline,
                item.reason.clone(),
                Vec::new(),
                false,
            ))
        }
        "user_input_request" => {
            let (q_headline, q_detail, choices) = item
                .questions_json
                .as_deref()
                .map_or_default(extract_user_input_question);
            let headline = first_non_empty(
                &[
                    q_headline.as_deref(),
                    item.title.as_deref(),
                    item.prompt.as_deref(),
                    item.reason.as_deref(),
                ],
                "Input requested",
            );
            Some(make_blocker(
                BlockerKind::UserInputRequest,
                request_id,
                headline,
                q_detail.or_else(|| item.reason.clone()),
                choices,
                true,
            ))
        }
        "approval_request" => {
            let headline = first_non_empty(
                &[
                    item.title.as_deref(),
                    item.prompt.as_deref(),
                    item.reason.as_deref(),
                ],
                "Approval requested",
            );
            let detail = item
                .reason
                .as_deref()
                .or(item.prompt.as_deref())
                .filter(|s| *s != headline)
                .map(str::to_owned);
            let choices = item
                .options_json
                .as_deref()
                .map_or_default(extract_option_labels);
            Some(make_blocker(
                BlockerKind::ApprovalRequest,
                request_id,
                headline,
                detail,
                choices,
                false,
            ))
        }
        "link_request" => {
            let headline = first_non_empty(
                &[
                    item.title.as_deref(),
                    item.hint.as_deref(),
                    item.reason.as_deref(),
                ],
                "Link requested",
            );
            let detail = item
                .reason
                .as_deref()
                .or(item.hint.as_deref())
                .filter(|s| *s != headline)
                .map(str::to_owned);
            Some(make_blocker(
                BlockerKind::LinkRequest,
                request_id,
                headline,
                detail,
                Vec::new(),
                false,
            ))
        }
        _ => None,
    }
}

fn blocker_from_runtime_request(req: &RawRuntimeRequest) -> BoardBlocker {
    let request_id =
        is_valid_t3_id(&req.runtime_request_id).then(|| req.runtime_request_id.clone());
    match req.kind.to_ascii_lowercase().as_str() {
        "secret" => make_blocker(
            BlockerKind::SecretRequest,
            request_id,
            first_non_empty(
                &[req.title.as_deref(), req.label.as_deref()],
                "Secret requested",
            ),
            req.reason.clone(),
            Vec::new(),
            false,
        ),
        "user_input" => {
            let (q_headline, q_detail, choices) = req
                .questions_json
                .as_deref()
                .map_or_default(extract_user_input_question);
            let headline = first_non_empty(
                &[
                    q_headline.as_deref(),
                    req.title.as_deref(),
                    req.prompt.as_deref(),
                ],
                "Input requested",
            );
            make_blocker(
                BlockerKind::UserInputRequest,
                request_id,
                headline,
                q_detail.or_else(|| req.reason.clone()),
                choices,
                true,
            )
        }
        "link" => make_blocker(
            BlockerKind::LinkRequest,
            request_id,
            first_non_empty(
                &[
                    req.title.as_deref(),
                    req.hint.as_deref(),
                    req.reason.as_deref(),
                ],
                "Link requested",
            ),
            req.reason.clone(),
            Vec::new(),
            false,
        ),
        _ => make_blocker(
            BlockerKind::ApprovalRequest,
            request_id,
            first_non_empty(
                &[
                    req.title.as_deref(),
                    req.prompt.as_deref(),
                    req.command.as_deref(),
                    req.reason.as_deref(),
                ],
                "Approval requested",
            ),
            req.reason.clone(),
            req.options_json
                .as_deref()
                .map_or_default(extract_option_labels),
            false,
        ),
    }
}

fn extract_user_input_question(raw_json: &str) -> (Option<String>, Option<String>, Vec<String>) {
    let Ok(Value::Array(questions)) = serde_json::from_str::<Value>(raw_json) else {
        return (None, None, Vec::new());
    };
    let Some(first) = questions.first().and_then(Value::as_object) else {
        return (None, None, Vec::new());
    };
    let headline = first
        .get("question")
        .or_else(|| first.get("prompt"))
        .or_else(|| first.get("header"))
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned);
    let detail = first
        .get("description")
        .or_else(|| first.get("detail"))
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned);
    let choices = first
        .get("options")
        .or_else(|| first.get("choices"))
        .map_or_default(extract_option_labels_value);
    (headline, detail, choices)
}

fn extract_option_labels(raw_json: &str) -> Vec<String> {
    let Ok(val) = serde_json::from_str::<Value>(raw_json) else {
        return Vec::new();
    };
    extract_option_labels_value(&val)
}

fn extract_option_labels_value(val: &Value) -> Vec<String> {
    let Some(arr) = val.as_array() else {
        return Vec::new();
    };
    let mut out = Vec::new();
    for entry in arr.iter().take(MAX_CHOICES) {
        let label = match entry {
            Value::String(s) => Some(s.trim()),
            Value::Object(map) => map
                .get("label")
                .or_else(|| map.get("title"))
                .or_else(|| map.get("value"))
                .or_else(|| map.get("name"))
                .and_then(Value::as_str)
                .map(str::trim),
            _ => None,
        };
        if let Some(label) = label
            && !label.is_empty()
            && !out.iter().any(|existing| existing == label)
        {
            out.push(label.to_owned());
        }
    }
    out
}

fn need_from_workflow_wait(
    wait: &RawWorkflowWait,
    machine_id: &str,
    machine_name: &str,
    environment_id: Option<&str>,
) -> Option<BoardNeedItem> {
    if !is_valid_t3_id(&wait.run_id) || !is_valid_t3_id(&wait.wait_name) {
        return None;
    }
    let req_val = wait
        .request_json
        .as_deref()
        .and_then(|raw| serde_json::from_str::<Value>(raw).ok());
    let headline = req_val
        .as_ref()
        .and_then(|v| {
            v.get("question")
                .or_else(|| v.get("prompt"))
                .or_else(|| v.get("headline"))
                .or_else(|| v.get("title"))
                .and_then(Value::as_str)
        })
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
        .or_else(|| wait.run_title.clone())
        .unwrap_or_else(|| format!("Workflow {} waiting on {}", wait.workflow, wait.wait_name));

    let context_snippet = req_val
        .as_ref()
        .and_then(|v| {
            v.get("detail")
                .or_else(|| v.get("description"))
                .or_else(|| v.get("context"))
                .or_else(|| v.get("reason"))
                .and_then(Value::as_str)
        })
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
        .or_else(|| wait.run_detail.clone())
        .unwrap_or_default();

    let choices = req_val
        .as_ref()
        .and_then(|v| v.get("choices").or_else(|| v.get("options")))
        .map_or_default(extract_option_labels_value);

    // Prefer an explicit threadId from workflow input/subject; fall back to run_id so
    // `BoardNeedItem::thread_id` is always a valid T3 ID.
    let thread_id = wait
        .input_json
        .as_deref()
        .and_then(|raw| serde_json::from_str::<Value>(raw).ok())
        .and_then(|v| {
            v.get("threadId")
                .or_else(|| v.get("thread_id"))
                .and_then(Value::as_str)
                .map(str::to_owned)
        })
        .filter(|id| is_valid_t3_id(id))
        .or_else(|| {
            wait.subject_key
                .as_deref()
                .filter(|id| is_valid_t3_id(id))
                .map(str::to_owned)
        })
        .unwrap_or_else(|| wait.run_id.clone());

    let project_title = if wait.workflow.trim().is_empty() {
        "Workflow".to_owned()
    } else {
        wait.workflow.trim().to_owned()
    };

    Some(BoardNeedItem {
        id: format!("wait:{}:{}", wait.run_id, wait.wait_name),
        machine_id: machine_id.to_owned(),
        machine_name: machine_name.to_owned(),
        project_title,
        thread_id,
        environment_id: environment_id.map(str::to_owned),
        headline,
        context_snippet,
        kind: BlockerKind::WorkflowWait,
        choices,
        can_reply_via_cli: true,
        workflow_run_id: Some(wait.run_id.clone()),
        workflow_wait_name: Some(wait.wait_name.clone()),
        previews: Vec::new(),
        updated_at: wait.opened_at.clone(),
        source_priority: needs_you_priority(BlockerKind::WorkflowWait),
    })
}

fn extract_assistant_snippet(text: &str) -> Option<String> {
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return None;
    }
    if trimmed.len() <= MAX_SNIPPET_BYTES {
        return Some(trimmed.to_owned());
    }

    let window_start = trimmed.ceil_char_boundary(trimmed.len() - MAX_SNIPPET_BYTES);
    let prefix = &trimmed[..window_start];
    let tail = &trimmed[window_start..];

    // If the trailing window already starts cleanly right after a paragraph break, keep it intact.
    if prefix.ends_with("\n\n") || prefix.ends_with("\r\n\r\n") {
        let candidate = tail.trim();
        if !candidate.is_empty() {
            return Some(candidate.to_owned());
        }
    }

    // Prefer the cleanest trailing boundary inside the window:
    // paragraph break -> line break -> sentence boundary -> whitespace/word boundary -> UTF-8 tail.
    let candidate = find_after_paragraph_break(tail)
        .or_else(|| find_after_line_break(tail))
        .or_else(|| find_after_sentence_boundary(tail))
        .or_else(|| find_after_whitespace(tail))
        .unwrap_or_else(|| tail.trim());

    (!candidate.is_empty()).then(|| candidate.to_owned())
}

fn find_after_paragraph_break(s: &str) -> Option<&str> {
    let split = match (s.find("\r\n\r\n"), s.find("\n\n")) {
        (Some(a), Some(b)) => {
            if a <= b {
                Some(a + 4)
            } else {
                Some(b + 2)
            }
        }
        (Some(a), None) => Some(a + 4),
        (None, Some(b)) => Some(b + 2),
        (None, None) => None,
    }?;
    let after = s[split..].trim();
    (!after.is_empty()).then_some(after)
}

fn find_after_line_break(s: &str) -> Option<&str> {
    let pos = s.find('\n')?;
    let after = s[pos + 1..].trim();
    (!after.is_empty()).then_some(after)
}

fn find_after_sentence_boundary(s: &str) -> Option<&str> {
    for (idx, ch) in s.char_indices() {
        if matches!(ch, '.' | '?' | '!') {
            let next_idx = idx + ch.len_utf8();
            if let Some(rest) = s.get(next_idx..)
                && rest.starts_with(char::is_whitespace)
            {
                let after = rest.trim();
                if !after.is_empty() {
                    return Some(after);
                }
            }
        }
    }
    None
}

fn find_after_whitespace(s: &str) -> Option<&str> {
    let pos = s.find(char::is_whitespace)?;
    let after = s[pos..].trim();
    (!after.is_empty()).then_some(after)
}

/// Ensures an extraordinarily dense snapshot stays strictly within [`MAX_REPORT_BYTES`] by
/// shedding lowest-priority entries (recent done, workstreams, idle threads, lowest-priority
/// needs) before validation.
fn trim_to_report_budget(report: &mut MachineBoardReport) {
    while report.estimated_bytes() > MAX_REPORT_BYTES {
        if !report.recent_done.is_empty() {
            report.recent_done.pop();
        } else if !report.workstreams.is_empty() {
            report.workstreams.pop();
        } else if let Some(pos) = report
            .threads
            .iter()
            .rposition(|t| !matches!(t.status, ThreadStatus::Active | ThreadStatus::WaitingOnYou))
        {
            report.threads.remove(pos);
        } else if !report.threads.is_empty() {
            report.threads.pop();
        } else if !report.waiting_on_you.is_empty() {
            report.waiting_on_you.pop();
        } else {
            break;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn extract_assistant_snippet_prefers_clean_trailing_boundaries() {
        assert_eq!(extract_assistant_snippet("   "), None);
        assert_eq!(
            extract_assistant_snippet("  Short reply.  ").as_deref(),
            Some("Short reply.")
        );

        // Exceeds MAX_SNIPPET_BYTES with a clean trailing paragraph -> starts at paragraph boundary.
        let long_intro = "Earlier build output line. ".repeat(40);
        let with_para = format!("{long_intro}\n\nFinal trailing summary paragraph.");
        assert!(with_para.len() > MAX_SNIPPET_BYTES);
        let para_snippet = extract_assistant_snippet(&with_para).unwrap();
        assert_eq!(para_snippet, "Final trailing summary paragraph.");
        assert!(para_snippet.len() <= MAX_SNIPPET_BYTES);

        // Single huge paragraph with multiple sentences -> starts cleanly at a sentence boundary.
        let sentences = (1..=30)
            .map(|i| format!("Sentence number {i:02} completed cleanly with verified status."))
            .collect::<Vec<_>>()
            .join(" ");
        assert!(sentences.len() > MAX_SNIPPET_BYTES);
        let sent_snippet = extract_assistant_snippet(&sentences).unwrap();
        assert!(sent_snippet.len() <= MAX_SNIPPET_BYTES);
        assert!(
            sent_snippet.starts_with("Sentence number "),
            "expected clean sentence start, got: {sent_snippet:?}"
        );
        assert!(
            sent_snippet.ends_with("Sentence number 30 completed cleanly with verified status.")
        );

        // Single unbroken sentence without punctuation -> starts cleanly at a word boundary.
        let words = "alpha beta gamma delta ".repeat(50);
        assert!(words.len() > MAX_SNIPPET_BYTES);
        let word_snippet = extract_assistant_snippet(&words).unwrap();
        assert!(word_snippet.len() <= MAX_SNIPPET_BYTES);
        let first_word = word_snippet.split_whitespace().next().unwrap();
        assert!(
            matches!(first_word, "alpha" | "beta" | "gamma" | "delta"),
            "sliced mid-word: {first_word:?}"
        );

        // Unbroken single token fallback stays within cap and valid UTF-8.
        let solid = "x".repeat(MAX_SNIPPET_BYTES + 200);
        let solid_snippet = extract_assistant_snippet(&solid).unwrap();
        assert_eq!(solid_snippet.len(), MAX_SNIPPET_BYTES);
    }

    #[test]
    fn collector_defensively_skips_settled_and_snoozed_threads_in_synthetic_snapshots() {
        use super::super::t3_sqlite::{RawLatestRun, RawThread};

        let now_iso = "2026-12-12T12:00:00.000Z";
        let snapshot = T3SqliteSnapshot {
            threads: vec![
                RawThread {
                    thread_id: "t-settled-override".into(),
                    project_id: "p1".into(),
                    title: "Settled Override".into(),
                    updated_at: "2026-12-12T11:00:00Z".into(),
                    settled_override: Some("settled".into()),
                    unsettled_at: Some("2026-12-12T11:30:00Z".into()),
                    ..RawThread::default()
                },
                RawThread {
                    thread_id: "t-auto-settled".into(),
                    project_id: "p1".into(),
                    title: "Auto Settled".into(),
                    updated_at: "2026-12-12T11:00:00Z".into(),
                    settled_at: Some("2026-12-12T11:00:00.000Z".into()),
                    unsettled_at: Some("2026-12-12T10:00:00.000Z".into()),
                    ..RawThread::default()
                },
                RawThread {
                    thread_id: "t-snoozed-future".into(),
                    project_id: "p1".into(),
                    title: "Indefinitely Snoozed Coordinator".into(),
                    updated_at: "2026-12-12T11:00:00Z".into(),
                    unsettled_at: Some("2026-12-12T10:00:00.000Z".into()),
                    snoozed_until: Some("9999-12-31T23:59:59.000Z".into()),
                    ..RawThread::default()
                },
                RawThread {
                    thread_id: "t-reunsettled".into(),
                    project_id: "p1".into(),
                    title: "Re-unsettled".into(),
                    updated_at: "2026-12-12T11:50:00Z".into(),
                    settled_at: Some("2026-12-12T10:00:00.000Z".into()),
                    unsettled_at: Some("2026-12-12T11:00:00.000Z".into()),
                    ..RawThread::default()
                },
                RawThread {
                    thread_id: "t-expired-snooze".into(),
                    project_id: "p1".into(),
                    title: "Expired Snooze".into(),
                    updated_at: "2026-12-12T11:40:00Z".into(),
                    unsettled_at: Some("2026-12-12T11:00:00.000Z".into()),
                    snoozed_until: Some("2026-12-12T11:30:00.000Z".into()),
                    ..RawThread::default()
                },
            ],
            latest_runs: vec![
                RawLatestRun {
                    thread_id: "t-reunsettled".into(),
                    run_id: "r1".into(),
                    status: "completed".into(),
                    completed_at: Some("2026-12-12T11:50:00Z".into()),
                },
                RawLatestRun {
                    thread_id: "t-expired-snooze".into(),
                    run_id: "r2".into(),
                    status: "completed".into(),
                    completed_at: Some("2026-12-12T11:40:00Z".into()),
                },
            ],
            assistant_messages: vec![RawAssistantMessage {
                thread_id: "t-expired-snooze".into(),
                text_tail: Some("Should I proceed with the release?".into()),
                attachments_json: None,
            }],
            ..T3SqliteSnapshot::default()
        };

        let mut has_board = BTreeSet::new();
        has_board.insert("p1".to_owned());
        let threads = collect_threads(&snapshot, Path::new("/nonexistent"), &has_board, now_iso);
        let ids: Vec<&str> = threads.iter().map(|t| t.thread_id.as_str()).collect();
        assert_eq!(ids, vec!["t-reunsettled", "t-expired-snooze"]);
        assert!(threads[0].unsettled);
        assert_eq!(threads[1].status, ThreadStatus::WaitingOnYou);
        assert_eq!(threads[1].blockers.len(), 1);
        assert_eq!(threads[1].blockers[0].kind, BlockerKind::AssistantQuestion);
    }

    #[test]
    fn snoozed_threads_are_never_selected_as_coordinator_or_emitted_as_needs() {
        let now_iso = "2026-12-12T12:00:00.000Z";
        let mut has_board = BTreeSet::new();
        has_board.insert("p1".to_owned());

        // Defensive check: even if an actively snoozed BoardThread is passed directly into
        // `assign_coordinators` / `collect_waiting_on_you`, it is never selected or emitted.
        let mut direct_threads = vec![
            BoardThread {
                thread_id: "t-snoozed".into(),
                project_id: "p1".into(),
                title: "Snoozed Project — Coordinator".into(),
                status: ThreadStatus::WaitingOnYou,
                unsettled: true,
                snoozed_until: Some("9999-12-31T23:59:59.000Z".into()),
                is_coordinator: true,
                blockers: vec![BoardBlocker {
                    kind: BlockerKind::UserInputRequest,
                    request_id: Some("req-1".into()),
                    headline: "Snoozed blocker".into(),
                    detail: None,
                    choices: Vec::new(),
                    can_reply_via_cli: true,
                    workflow_run_id: None,
                    workflow_wait_name: None,
                }],
                ..BoardThread::default()
            },
            BoardThread {
                thread_id: "t-active".into(),
                project_id: "p1".into(),
                title: "Active thread".into(),
                status: ThreadStatus::Active,
                ..BoardThread::default()
            },
        ];
        let coords = assign_coordinators(&mut direct_threads, &has_board, now_iso);
        assert!(!direct_threads[0].is_coordinator);
        assert!(direct_threads[1].is_coordinator);
        assert_eq!(coords.get("p1").map(String::as_str), Some("t-active"));

        let bundle = ProjectBundle {
            projects: Vec::new(),
            project_titles: BTreeMap::from([("p1".to_owned(), "mixtape".to_owned())]),
            project_has_board: has_board,
            parsed_boards: Vec::new(),
            workstreams: Vec::new(),
            recent_done: Vec::new(),
        };
        let needs = collect_waiting_on_you(
            &direct_threads,
            &[],
            &bundle,
            &coords,
            "m1",
            "Machine",
            None,
            now_iso,
        );
        assert!(
            needs.is_empty(),
            "snoozed thread must not emit needs: {needs:?}"
        );
    }
}
