//! Owner-authenticated Hub Live Work Board page (`GET /board`), form/JSON action handler
//! (`POST /board/action`), sandboxed preview route (`GET /board/preview/{machine_id}/{file}`),
//! nav badge decoration, and `/` Overview "Needs you" banner.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;

use askama::Template;
use axum::Json;
use axum::extract::{Form, Path, Query, State};
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_core::board::{
    BlockerKind, BoardAction, BoardActionResult, BoardDoneItem, BoardPreviewRef, BoardStore as _,
    BoardThread, BoardWorkstream, PreviewKind, WorkstreamPhase, is_actively_snoozed,
    is_valid_machine_id, parse_preview_filename, unix_secs_to_iso8601,
};
use serde::Deserialize;

use super::api::enqueue_board_action;
use super::store::StoredReport;
use crate::artifacts::gate::{ArtifactResponse, FramesSelf};
use crate::change::{Owner, csrf_form, json_error, render_html};
use crate::compress::NoCompress;
use crate::views::{NavItem, Page, ago};
use crate::{AppError, AppState, icons};

/// Strict sandbox CSP for Hub-served HTML previews (`html_render` attachments):
/// opaque origin (ZERO `allow-same-origin`), `default-src 'none'`, self-contained inline
/// script/style/data-URI assets allowed, zero external network exfiltration, framed only by
/// the Hub (`frame-ancestors 'self'`).
pub(crate) const PREVIEW_CSP_HTML: &str = "sandbox allow-scripts allow-forms; default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; font-src data:; frame-ancestors 'self'";

/// Strict sandbox CSP for Hub-served image previews (no scripts, opaque origin).
pub(crate) const PREVIEW_CSP_IMAGE: &str =
    "sandbox; default-src 'none'; img-src 'self' data:; frame-ancestors 'self'";

const PREVIEW_PERMISSIONS: &str = "camera=(), microphone=(), geolocation=(), interest-cohort=()";

/// Compact "Needs you" banner shown at the top of Hub Overview (`/`) ONLY when `count > 0`.
#[derive(Clone, Debug)]
pub(crate) struct NeedsBanner {
    pub count: usize,
    pub top_headline: String,
    pub top_context: String,
}

impl NeedsBanner {
    #[must_use]
    pub(crate) fn heading(&self) -> String {
        if self.count == 1 {
            "1 item needs you".to_owned()
        } else {
            format!("{} items need you", self.count)
        }
    }
}

/// Computes the `/` Overview "Needs you" banner, returning `None` when nothing is waiting.
#[must_use]
pub(crate) fn needs_banner(s: &AppState) -> Option<NeedsBanner> {
    let board = s.board.as_ref()?;
    let (count, top) = board.needs_overview();
    if count == 0 {
        return None;
    }
    let (top_headline, top_context) = match top {
        Some((headline, project, machine)) => {
            let ctx = if project.is_empty() {
                machine
            } else if machine.is_empty() {
                project
            } else {
                format!("{project} · {machine}")
            };
            (headline, ctx)
        }
        None => (String::new(), String::new()),
    };
    Some(NeedsBanner {
        count,
        top_headline,
        top_context,
    })
}

/// Inserts the top-level **Board** nav item (`/board`, cyan `--stripe-board` stripe) into
/// `page.nav` with a quiet amber badge count when `Needs you > 0` (hidden when `0`).
pub(crate) fn decorate_nav(page: &mut Page, s: &AppState, section: &str) {
    if page.nav.iter().any(|n| n.href == "/board") {
        return;
    }
    let badge = s.board.as_ref().map_or(0, |b| b.needs_overview().0);
    // Insert Board at the top of the rail, followed by a subtle separator on Skills.
    if let Some(first) = page.nav.first_mut() {
        first.sep = true;
    }
    page.nav.insert(
        0,
        NavItem {
            stripe: "board",
            icon: icons::section("Board"),
            label: "Board",
            href: "/board".to_owned(),
            active: section == "/board",
            sep: false,
            badge,
        },
    );
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct BoardQuery {
    #[serde(default)]
    project: String,
    #[serde(default)]
    machine: String,
    #[serde(default)]
    queued: Option<String>,
    #[serde(default)]
    err: String,
}

#[derive(Clone, Debug)]
struct FilterPill {
    label: String,
    value: String,
    href: String,
    active: bool,
    freshness: &'static str,
}

#[derive(Clone, Debug)]
struct PreviewView {
    title: String,
    kind_label: &'static str,
    is_html: bool,
    url: String,
}

#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug)]
struct NeedCardView {
    id: String,
    machine_id: String,
    machine_name: String,
    project_slug: String,
    project_title: String,
    thread_id: String,
    headline: String,
    context_snippet: String,
    kind_label: &'static str,
    updated_label: String,
    choices: Vec<String>,
    is_local_only_kind: bool,
    local_only_reason: &'static str,
    remote_actions_enabled: bool,
    is_this_machine: bool,
    is_workflow_wait: bool,
    workflow_run_id: String,
    workflow_wait_name: String,
    previews: Vec<PreviewView>,
}

#[derive(Clone, Debug)]
struct WorkstreamRowView {
    id: String,
    title: String,
    project_slug: String,
    project_title: String,
    machine_id: String,
    machine_name: String,
    phase_class: &'static str,
    led_class: &'static str,
    status_label: String,
    status_tone: &'static str,
    branch: String,
    owned_paths: String,
    verification: String,
    notes: String,
    pr_number: Option<u64>,
    pr_url: String,
    preview: Option<PreviewView>,
}

#[derive(Clone, Debug)]
struct WorkstreamGroupView {
    key: &'static str,
    label: &'static str,
    subtitle: &'static str,
    led_class: &'static str,
    rows: Vec<WorkstreamRowView>,
}

#[derive(Clone, Debug)]
struct DoneRowView {
    title: String,
    project_slug: String,
    project_title: String,
    machine_id: String,
    pr_or_commit: String,
    pr_url: String,
    completed_at: String,
}

#[derive(Clone, Debug)]
struct MachineRowView {
    machine_id: String,
    machine_name: String,
    freshness_class: &'static str,
    freshness_label: &'static str,
    last_seen: String,
    remote_actions_enabled: bool,
    is_this_machine: bool,
    projects_count: usize,
    threads_count: usize,
    pending_actions: usize,
}

#[derive(Clone, Debug)]
struct ResultRowView {
    ok: bool,
    message: String,
    when: String,
}

#[derive(Template)]
#[template(path = "board.html")]
struct BoardPage {
    page: Page,
    selected_project: String,
    project_filters: Vec<FilterPill>,
    machine_filters: Vec<FilterPill>,
    needs: Vec<NeedCardView>,
    groups: Vec<WorkstreamGroupView>,
    done: Vec<DoneRowView>,
    machines: Vec<MachineRowView>,
    recent_results: Vec<ResultRowView>,
    multi_machine: bool,
    has_active_workstreams: bool,
    error_banner: &'static str,
}

/// Maps `?err=` query codes to a fixed allowlist of plain-English static messages so
/// arbitrary query strings are never reflected inside `<p role="alert">`.
fn board_error_banner(code: &str) -> &'static str {
    match code {
        "read-only" => "This hub is read-only.",
        "invalid-action" => "That board action is invalid or missing required fields.",
        "unknown-machine" => "That machine has not reported to the Live Work Board.",
        "remote-disabled" => {
            "Remote replies are disabled on that machine. Enable remote actions on that machine first."
        }
        "queue-full" => "The action queue for that machine is full. Try again shortly.",
        "conflict" => "That action was already queued.",
        "failed" => "Something went wrong while queueing that action.",
        _ => "",
    }
}

impl BoardPage {
    fn needs_count(&self) -> usize {
        self.needs.len()
    }

    fn deck_class(&self) -> &'static str {
        match self.needs.len() {
            0 => "deck-wrap empty",
            1 => "deck-wrap one",
            2 => "deck-wrap two",
            _ => "deck-wrap",
        }
    }
}

fn blocker_kind_label(kind: BlockerKind) -> &'static str {
    match kind {
        BlockerKind::ApprovalRequest => "Approval",
        BlockerKind::UserInputRequest => "Input needed",
        BlockerKind::SecretRequest => "Secret",
        BlockerKind::LinkRequest => "Link needed",
        BlockerKind::WorkflowWait => "Workflow wait",
        BlockerKind::AssistantQuestion => "Asked",
        BlockerKind::BoardMdWaiting => "Waiting",
    }
}

fn local_only_reason(kind: BlockerKind) -> Option<&'static str> {
    match kind {
        BlockerKind::ApprovalRequest => {
            Some("Open in T3 Code to approve — tool approvals stay local on that machine.")
        }
        BlockerKind::SecretRequest => {
            Some("Open in T3 Code to enter this secret — secrets never transit the Work Board.")
        }
        BlockerKind::LinkRequest => {
            Some("Open in T3 Code to link or authenticate this account locally.")
        }
        _ => None,
    }
}

fn freshness(received_at: u64, now: u64) -> (&'static str, &'static str) {
    let age = now.saturating_sub(received_at);
    if age < 180 {
        ("live", "Live")
    } else if age < 1800 {
        ("warn", "Quiet")
    } else {
        ("idle", "Offline")
    }
}

fn build_filter_href(project: &str, machine: &str) -> String {
    let mut parts = Vec::new();
    if !project.is_empty() && project != "all" {
        parts.push(format!("project={}", url_encode(project)));
    }
    if !machine.is_empty() && machine != "all" {
        parts.push(format!("machine={}", url_encode(machine)));
    }
    if parts.is_empty() {
        "/board".to_owned()
    } else {
        format!("/board?{}", parts.join("&"))
    }
}

fn url_encode(raw: &str) -> String {
    let mut out = String::with_capacity(raw.len());
    for b in raw.bytes() {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(char::from(b));
        } else {
            use std::fmt::Write as _;
            let _ = write!(out, "%{b:02X}");
        }
    }
    out
}

fn project_slug_of(title: &str) -> String {
    let slug = mixtape_core::board::sanitize_machine_slug(title);
    if slug.is_empty() {
        "project".to_owned()
    } else {
        slug
    }
}

fn preview_views(
    board: &super::HubBoardStore,
    machine_id: &str,
    refs: &[BoardPreviewRef],
) -> Vec<PreviewView> {
    refs.iter()
        .filter_map(|p| {
            let file = p.filename()?;
            if !board.has_preview(machine_id, &file) {
                return None;
            }
            let is_html = p.kind == PreviewKind::HtmlRender;
            Some(PreviewView {
                title: if p.title.trim().is_empty() {
                    if is_html {
                        "HTML Render".to_owned()
                    } else {
                        "Preview image".to_owned()
                    }
                } else {
                    p.title.clone()
                },
                kind_label: if is_html { "HTML Render" } else { "Image" },
                is_html,
                url: format!("/board/preview/{machine_id}/{file}"),
            })
        })
        .collect()
}

fn build_workstream_row(
    ws: &BoardWorkstream,
    sr: &StoredReport,
    project_titles: &BTreeMap<String, String>,
    thread_previews: &BTreeMap<String, PreviewView>,
) -> WorkstreamRowView {
    let project_title = project_titles
        .get(&ws.project_id)
        .cloned()
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| {
            if ws.project_id.is_empty() {
                "Workspace".to_owned()
            } else {
                ws.project_id.clone()
            }
        });
    let project_slug = project_slug_of(&project_title);
    let (phase_class, led_class, default_status, status_tone) = match ws.phase {
        WorkstreamPhase::Working => ("working", "pulse", "Working", "quiet"),
        WorkstreamPhase::ReadyForReview => ("review", "warn", "Ready for review", "warn"),
        WorkstreamPhase::MergedAwaitingDeploy => ("merged", "merged", "Awaiting deploy", "quiet"),
        WorkstreamPhase::Blocked => ("failed", "err", "Blocked", "err"),
        WorkstreamPhase::Done => ("done", "live", "Done", "ok"),
    };
    let status_label = ws
        .review_status
        .as_deref()
        .filter(|s| !s.trim().is_empty())
        .map_or_else(
            || {
                ws.pr_number.map_or_else(
                    || default_status.to_owned(),
                    |n| format!("PR #{n} · {default_status}"),
                )
            },
            str::to_owned,
        );
    let preview = ws
        .thread_ref
        .as_deref()
        .and_then(|tid| thread_previews.get(tid))
        .cloned();
    WorkstreamRowView {
        id: ws.id.clone(),
        title: ws.title.clone(),
        project_slug,
        project_title,
        machine_id: sr.report.machine_id.clone(),
        machine_name: sr.report.machine_name.clone(),
        phase_class,
        led_class,
        status_label,
        status_tone,
        branch: ws.branch.clone().unwrap_or_default(),
        owned_paths: ws.owned_paths.clone().unwrap_or_default(),
        verification: ws.verification.clone().unwrap_or_default(),
        notes: ws.notes.clone().unwrap_or_default(),
        pr_number: ws.pr_number,
        pr_url: ws.pr_url.clone().unwrap_or_default(),
        preview,
    }
}

fn build_done_row(
    done: &BoardDoneItem,
    sr: &StoredReport,
    project_titles: &BTreeMap<String, String>,
) -> DoneRowView {
    let project_title = project_titles
        .get(&done.project_id)
        .cloned()
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| {
            if done.project_id.is_empty() {
                "Workspace".to_owned()
            } else {
                done.project_id.clone()
            }
        });
    DoneRowView {
        title: done.title.clone(),
        project_slug: project_slug_of(&project_title),
        project_title,
        machine_id: sr.report.machine_id.clone(),
        pr_or_commit: done.pr_or_commit.clone().unwrap_or_default(),
        pr_url: done.pr_url.clone().unwrap_or_default(),
        completed_at: done.completed_at.clone().unwrap_or_default(),
    }
}

fn snoozed_thread_ids<'a>(threads: &'a [BoardThread], now_iso: &str) -> BTreeSet<&'a str> {
    threads
        .iter()
        .filter(|t| is_actively_snoozed(t.snoozed_until.as_deref(), now_iso))
        .map(|t| t.thread_id.as_str())
        .collect()
}

/// `GET /board`: Tactile Studio multi-machine Live Work Board page.
#[allow(clippy::too_many_lines)]
pub(crate) async fn board_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<BoardQuery>,
) -> Result<Response, AppError> {
    let frame = s.frame().await?;
    let mut page = s.page_frame(&headers, "/board", "Board", &frame);
    let local_board_machine_id: Option<String> = crate::cookies::pages::desktop_client_id(&headers)
        .and_then(|cid| {
            let clients = s.writer.as_ref()?.clients.list();
            let client = clients.iter().find(|c| c.id == cid)?;
            Some(super::canonical_machine_id(&clients, client))
        });
    let now = crate::clients::now();
    let now_iso = unix_secs_to_iso8601(now);

    let (stored_reports, recent_results, pending_counts, preview_lookup) =
        if let Some(board) = s.board.as_ref() {
            let board = Arc::clone(board);
            tokio::task::spawn_blocking(move || {
                let reports = board.list_stored_reports();
                let results = board.list_recent_results(12);
                let mut counts = BTreeMap::new();
                for sr in &reports {
                    counts.insert(
                        sr.report.machine_id.clone(),
                        board.pending_action_count(&sr.report.machine_id),
                    );
                }
                (reports, results, counts, Some(board))
            })
            .await
            .map_err(|_| AppError::Internal)?
        } else {
            (Vec::new(), Vec::new(), BTreeMap::new(), None)
        };

    // Collect distinct project and machine filters before applying query filters.
    let mut project_names: BTreeMap<String, String> = BTreeMap::new();
    let mut machine_rows: Vec<MachineRowView> = Vec::new();
    for sr in &stored_reports {
        for p in &sr.report.projects {
            let title = if p.title.trim().is_empty() {
                &p.repo_name
            } else {
                &p.title
            };
            if !title.trim().is_empty() {
                project_names
                    .entry(project_slug_of(title))
                    .or_insert_with(|| title.trim().to_owned());
            }
        }
        let snoozed_threads = snoozed_thread_ids(&sr.report.threads, &now_iso);

        for need in &sr.report.waiting_on_you {
            if !need.thread_id.is_empty() && snoozed_threads.contains(need.thread_id.as_str()) {
                continue;
            }
            if !need.project_title.trim().is_empty() {
                project_names
                    .entry(project_slug_of(&need.project_title))
                    .or_insert_with(|| need.project_title.trim().to_owned());
            }
        }
        let (f_class, f_label) = freshness(sr.received_at, now);
        let is_this_machine =
            local_board_machine_id.as_deref() == Some(sr.report.machine_id.as_str());
        machine_rows.push(MachineRowView {
            machine_id: sr.report.machine_id.clone(),
            machine_name: sr.report.machine_name.clone(),
            freshness_class: f_class,
            freshness_label: f_label,
            last_seen: ago(sr.received_at),
            remote_actions_enabled: sr.remote_actions_enabled,
            is_this_machine,
            projects_count: sr.report.projects.len(),
            threads_count: sr
                .report
                .threads
                .iter()
                .filter(|t| !is_actively_snoozed(t.snoozed_until.as_deref(), &now_iso))
                .count(),
            pending_actions: pending_counts
                .get(&sr.report.machine_id)
                .copied()
                .unwrap_or(0),
        });
    }

    let selected_project = if q.project.is_empty() || !project_names.contains_key(&q.project) {
        "all".to_owned()
    } else {
        q.project.clone()
    };
    let selected_machine =
        if q.machine.is_empty() || !machine_rows.iter().any(|m| m.machine_id == q.machine) {
            "all".to_owned()
        } else {
            q.machine.clone()
        };

    let mut project_filters = vec![FilterPill {
        label: "All".to_owned(),
        value: "all".to_owned(),
        href: build_filter_href("all", &selected_machine),
        active: selected_project == "all",
        freshness: "",
    }];
    for (slug, label) in &project_names {
        project_filters.push(FilterPill {
            label: label.clone(),
            value: slug.clone(),
            href: build_filter_href(slug, &selected_machine),
            active: selected_project == *slug,
            freshness: "",
        });
    }

    let mut machine_filters = vec![FilterPill {
        label: "All machines".to_owned(),
        value: "all".to_owned(),
        href: build_filter_href(&selected_project, "all"),
        active: selected_machine == "all",
        freshness: "",
    }];
    for m in &machine_rows {
        machine_filters.push(FilterPill {
            label: m.machine_name.clone(),
            value: m.machine_id.clone(),
            href: build_filter_href(&selected_project, &m.machine_id),
            active: selected_machine == m.machine_id,
            freshness: m.freshness_class,
        });
    }

    let mut all_needs: Vec<(u8, String, NeedCardView)> = Vec::new();
    let mut working_rows = Vec::new();
    let mut review_rows = Vec::new();
    let mut merged_rows = Vec::new();
    let mut blocked_rows = Vec::new();
    let mut done_rows = Vec::new();

    for sr in &stored_reports {
        if selected_machine != "all" && sr.report.machine_id != selected_machine {
            continue;
        }
        let project_titles: BTreeMap<String, String> = sr
            .report
            .projects
            .iter()
            .map(|p| {
                let t = if p.title.trim().is_empty() {
                    p.repo_name.clone()
                } else {
                    p.title.clone()
                };
                (p.project_id.clone(), t)
            })
            .collect();

        let mut thread_previews: BTreeMap<String, PreviewView> = BTreeMap::new();
        if let Some(board) = preview_lookup.as_deref() {
            for t in &sr.report.threads {
                if let Some(first) = preview_views(board, &sr.report.machine_id, &t.previews)
                    .into_iter()
                    .next()
                {
                    thread_previews.insert(t.thread_id.clone(), first);
                }
            }
        }

        let snoozed_threads = snoozed_thread_ids(&sr.report.threads, &now_iso);
        let is_this_machine =
            local_board_machine_id.as_deref() == Some(sr.report.machine_id.as_str());

        for need in &sr.report.waiting_on_you {
            if !need.thread_id.is_empty() && snoozed_threads.contains(need.thread_id.as_str()) {
                continue;
            }
            let p_slug = project_slug_of(&need.project_title);
            if selected_project != "all" && p_slug != selected_project {
                continue;
            }
            let previews = preview_lookup.as_deref().map_or_else(Vec::new, |b| {
                preview_views(b, &sr.report.machine_id, &need.previews)
            });
            let local_reason = local_only_reason(need.kind);
            let is_local_only = local_reason.is_some() || !need.can_reply_via_cli;
            all_needs.push((
                need.source_priority,
                need.updated_at.clone(),
                NeedCardView {
                    id: need.id.clone(),
                    machine_id: sr.report.machine_id.clone(),
                    machine_name: sr.report.machine_name.clone(),
                    project_slug: p_slug,
                    project_title: need.project_title.clone(),
                    thread_id: need.thread_id.clone(),
                    headline: need.headline.clone(),
                    context_snippet: need.context_snippet.clone(),
                    kind_label: blocker_kind_label(need.kind),
                    updated_label: if need.updated_at.trim().is_empty() {
                        ago(sr.received_at)
                    } else {
                        need.updated_at.clone()
                    },
                    choices: need.choices.clone(),
                    is_local_only_kind: is_local_only,
                    local_only_reason: local_reason
                        .unwrap_or("Open in T3 Code on this machine to respond to this item."),
                    remote_actions_enabled: sr.remote_actions_enabled,
                    is_this_machine,
                    is_workflow_wait: need.kind == BlockerKind::WorkflowWait
                        && need.workflow_run_id.is_some()
                        && need.workflow_wait_name.is_some(),
                    workflow_run_id: need.workflow_run_id.clone().unwrap_or_default(),
                    workflow_wait_name: need.workflow_wait_name.clone().unwrap_or_default(),
                    previews,
                },
            ));
        }

        // Workstreams from `.t3-project/board.md` (strictly honoring `Merged != Done`).
        let mut seen_workstreams: BTreeSet<String> = BTreeSet::new();
        for ws in &sr.report.workstreams {
            let row = build_workstream_row(ws, sr, &project_titles, &thread_previews);
            if selected_project != "all" && row.project_slug != selected_project {
                continue;
            }
            seen_workstreams.insert(format!("{}:{}", sr.report.machine_id, ws.id));
            match ws.phase {
                WorkstreamPhase::Working => working_rows.push(row),
                WorkstreamPhase::ReadyForReview => review_rows.push(row),
                WorkstreamPhase::MergedAwaitingDeploy => merged_rows.push(row),
                WorkstreamPhase::Blocked => blocked_rows.push(row),
                WorkstreamPhase::Done => done_rows.push(DoneRowView {
                    title: row.title,
                    project_slug: row.project_slug,
                    project_title: row.project_title,
                    machine_id: row.machine_id,
                    pr_or_commit: row.pr_number.map_or_else(String::new, |n| format!("#{n}")),
                    pr_url: row.pr_url,
                    completed_at: String::new(),
                }),
            }
        }

        // Synthesize active threads when a project has no `board.md` workstreams yet.
        let projects_with_ws: BTreeSet<&str> = sr
            .report
            .workstreams
            .iter()
            .map(|w| w.project_id.as_str())
            .collect();
        for t in &sr.report.threads {
            if projects_with_ws.contains(t.project_id.as_str())
                || is_actively_snoozed(t.snoozed_until.as_deref(), &now_iso)
            {
                continue;
            }
            if matches!(
                t.status,
                mixtape_core::board::ThreadStatus::Archived
                    | mixtape_core::board::ThreadStatus::Completed
                    | mixtape_core::board::ThreadStatus::Idle
            ) {
                continue;
            }
            let project_title = project_titles
                .get(&t.project_id)
                .cloned()
                .unwrap_or_else(|| t.project_id.clone());
            let project_slug = project_slug_of(&project_title);
            if selected_project != "all" && project_slug != selected_project {
                continue;
            }
            let pr = t.pull_requests.first();
            let (phase_class, led_class, status_label, status_tone, target_vec) = match t.status {
                mixtape_core::board::ThreadStatus::Failed => (
                    "failed",
                    "err",
                    "Failed".to_owned(),
                    "err",
                    &mut blocked_rows,
                ),
                mixtape_core::board::ThreadStatus::WaitingOnYou => (
                    "review",
                    "warn",
                    "Waiting".to_owned(),
                    "warn",
                    &mut review_rows,
                ),
                _ => (
                    "working",
                    "pulse",
                    if t.subagent_counts.running > 0 {
                        format!("{} running", t.subagent_counts.running)
                    } else {
                        "Active".to_owned()
                    },
                    "quiet",
                    &mut working_rows,
                ),
            };
            target_vec.push(WorkstreamRowView {
                id: t.thread_id.clone(),
                title: t.title.clone(),
                project_slug,
                project_title,
                machine_id: sr.report.machine_id.clone(),
                machine_name: sr.report.machine_name.clone(),
                phase_class,
                led_class,
                status_label,
                status_tone,
                branch: t.branch.clone().unwrap_or_default(),
                owned_paths: String::new(),
                verification: String::new(),
                notes: t.last_assistant_snippet.clone().unwrap_or_default(),
                pr_number: pr.map(|p| p.number),
                pr_url: pr.map_or_default(|p| p.url.clone()),
                preview: thread_previews.get(&t.thread_id).cloned(),
            });
        }

        for done in &sr.report.recent_done {
            let row = build_done_row(done, sr, &project_titles);
            if selected_project != "all" && row.project_slug != selected_project {
                continue;
            }
            done_rows.push(row);
        }
    }

    all_needs.sort_by(|a, b| {
        a.0.cmp(&b.0)
            .then_with(|| b.1.cmp(&a.1))
            .then_with(|| a.2.id.cmp(&b.2.id))
    });
    let needs: Vec<NeedCardView> = all_needs.into_iter().map(|(_, _, card)| card).collect();

    let mut groups = Vec::new();
    if !blocked_rows.is_empty() {
        groups.push(WorkstreamGroupView {
            key: "blocked",
            label: "Blocked",
            subtitle: "",
            led_class: "err",
            rows: blocked_rows,
        });
    }
    if !working_rows.is_empty() {
        groups.push(WorkstreamGroupView {
            key: "working",
            label: "Working",
            subtitle: "",
            led_class: "pulse",
            rows: working_rows,
        });
    }
    if !review_rows.is_empty() {
        groups.push(WorkstreamGroupView {
            key: "review",
            label: "Ready for review",
            subtitle: "",
            led_class: "warn",
            rows: review_rows,
        });
    }
    if !merged_rows.is_empty() {
        groups.push(WorkstreamGroupView {
            key: "merged",
            label: "Merged — awaiting deploy",
            subtitle: "Merged ≠ Done — awaiting live deploy & verification",
            led_class: "merged",
            rows: merged_rows,
        });
    }

    let has_active_workstreams = !groups.is_empty();
    let multi_machine = machine_rows.len() > 1;
    let total_machines = machine_rows.len();
    let live_machines = machine_rows
        .iter()
        .filter(|m| m.freshness_class == "live")
        .count();
    page.totals = if total_machines == 0 {
        "No machines reporting yet".to_owned()
    } else if total_machines == 1 {
        format!("1 machine · {live_machines} live")
    } else {
        format!("{total_machines} machines · {live_machines} live")
    };
    if q.queued.is_some() {
        "Action queued for the target machine.".clone_into(&mut page.flash);
    }

    let results_view: Vec<ResultRowView> = recent_results
        .into_iter()
        .map(|r: BoardActionResult| ResultRowView {
            ok: r.ok,
            message: r.message,
            when: ago(r.finished_at),
        })
        .collect();

    let mut res = render_html(BoardPage {
        page,
        selected_project,
        project_filters,
        machine_filters,
        needs,
        groups,
        done: done_rows,
        machines: machine_rows,
        recent_results: results_view,
        multi_machine,
        has_active_workstreams,
        error_banner: board_error_banner(&q.err),
    })?;
    // Allow framing sandboxed same-origin `/board/preview/...` previews on `/board`.
    res.extensions_mut().insert(FramesSelf);
    Ok(res)
}

csrf_form! {
    #[derive(Debug)]
    pub(crate) struct BoardActionForm {
        machine: String,
        action_type: String,
        #[serde(default)]
        thread_id: String,
        #[serde(default)]
        message: String,
        #[serde(default)]
        run_id: String,
        #[serde(default)]
        wait_name: String,
        #[serde(default)]
        value_json: String,
        #[serde(default)]
        reason: String,
    }
}

fn build_action_from_form(f: &BoardActionForm) -> Result<BoardAction, String> {
    let action = match f.action_type.as_str() {
        "reply_thread" => BoardAction::ReplyThread {
            thread_id: f.thread_id.trim().to_owned(),
            message: f.message.trim().to_owned(),
        },
        "signal_workflow" => {
            let value_json = if f.value_json.trim().is_empty() {
                serde_json::to_string(f.message.trim()).unwrap_or_else(|_| "\"\"".to_owned())
            } else {
                f.value_json.trim().to_owned()
            };
            BoardAction::SignalWorkflow {
                run_id: f.run_id.trim().to_owned(),
                wait_name: f.wait_name.trim().to_owned(),
                value_json,
                idempotency_key: None,
            }
        }
        "withdraw_workflow" => BoardAction::WithdrawWorkflow {
            run_id: f.run_id.trim().to_owned(),
            wait_name: f.wait_name.trim().to_owned(),
            reason: (!f.reason.trim().is_empty()).then(|| f.reason.trim().to_owned()),
        },
        "resume_workflow" => BoardAction::ResumeWorkflow {
            run_id: f.run_id.trim().to_owned(),
        },
        "cancel_workflow" => BoardAction::CancelWorkflow {
            run_id: f.run_id.trim().to_owned(),
            reason: (!f.reason.trim().is_empty()).then(|| f.reason.trim().to_owned()),
        },
        _ => return Err("Unsupported board action type.".to_owned()),
    };
    action
        .validate()
        .map_err(|e| e.to_string().replace('`', ""))?;
    Ok(action)
}

/// `POST /board/action`: Owner passkey + CSRF + same-origin route that enqueues a typed
/// [`BoardAction`] for the target machine. Supports both progressive-enhancement form posts
/// (redirecting to `/board?queued=1`) and JSON `Accept: application/json` requests.
pub(crate) async fn post_action(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Form(form), ..
    }: Owner<Form<BoardActionForm>>,
) -> Response {
    let wants_json = crate::edit::wants_json(&headers);
    let Some(board) = s.board.as_ref() else {
        return if wants_json {
            json_error(StatusCode::FORBIDDEN, "This hub is read-only.")
        } else {
            Redirect::to("/board?err=read-only").into_response()
        };
    };
    let action = match build_action_from_form(&form) {
        Ok(a) => a,
        Err(msg) => {
            return if wants_json {
                json_error(StatusCode::BAD_REQUEST, &msg)
            } else {
                Redirect::to("/board?err=invalid-action").into_response()
            };
        }
    };
    let machine = form.machine.clone();
    let board = Arc::clone(board);
    match tokio::task::spawn_blocking(move || enqueue_board_action(&board, &machine, action)).await
    {
        Ok(Ok(resp)) => {
            if wants_json {
                Json(resp).into_response()
            } else {
                Redirect::to("/board?queued=1").into_response()
            }
        }
        Ok(Err(err)) => {
            if wants_json {
                let (status, msg) = err.status_and_message();
                json_error(status, &msg)
            } else {
                Redirect::to(&format!("/board?err={}", err.err_code())).into_response()
            }
        }
        Err(_) => {
            if wants_json {
                json_error(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.")
            } else {
                Redirect::to("/board?err=failed").into_response()
            }
        }
    }
}

/// `GET /board/preview/{machine_id}/{file}`: owner-authenticated sandboxed preview route.
///
/// Serves stored `html_render` HTML documents and images with strict sandbox headers
/// matching `artifacts::gate::Surface::Hub`:
/// - `Content-Security-Policy: sandbox allow-scripts allow-forms; default-src 'none'; ...`
///   (ZERO `allow-same-origin`!)
/// - `X-Content-Type-Options: nosniff`
/// - `Referrer-Policy: no-referrer`
/// - `X-Frame-Options: SAMEORIGIN`
/// - `Cache-Control: private, no-store`
pub(crate) async fn get_preview(
    State(s): State<AppState>,
    Path((machine_id, file)): Path<(String, String)>,
) -> Response {
    if !is_valid_machine_id(&machine_id) {
        return (StatusCode::NOT_FOUND, "Not in the mixtape.\n").into_response();
    }
    let Some((_, ext)) = parse_preview_filename(&file) else {
        return (StatusCode::NOT_FOUND, "Not in the mixtape.\n").into_response();
    };
    let Some(board) = s.board.as_ref() else {
        return (StatusCode::NOT_FOUND, "Not in the mixtape.\n").into_response();
    };
    let is_html = ext == "html";
    let board = Arc::clone(board);
    let read = tokio::task::spawn_blocking(move || board.read_preview(&machine_id, &file)).await;
    let Ok(Some((bytes, content_type))) = read else {
        return (StatusCode::NOT_FOUND, "Not in the mixtape.\n").into_response();
    };

    let mut res = (
        [(header::CONTENT_TYPE, HeaderValue::from_static(content_type))],
        bytes,
    )
        .into_response();
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_SECURITY_POLICY,
        HeaderValue::from_static(if is_html {
            PREVIEW_CSP_HTML
        } else {
            PREVIEW_CSP_IMAGE
        }),
    );
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    h.insert(
        header::REFERRER_POLICY,
        HeaderValue::from_static("no-referrer"),
    );
    h.insert(
        header::X_FRAME_OPTIONS,
        HeaderValue::from_static("SAMEORIGIN"),
    );
    h.insert(
        "x-robots-tag",
        HeaderValue::from_static("noindex, nofollow"),
    );
    h.insert(
        "cross-origin-resource-policy",
        HeaderValue::from_static("same-origin"),
    );
    h.insert(
        "permissions-policy",
        HeaderValue::from_static(PREVIEW_PERMISSIONS),
    );
    h.insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static("private, no-store"),
    );
    h.insert(
        header::STRICT_TRANSPORT_SECURITY,
        HeaderValue::from_static("max-age=31536000"),
    );
    // Preserve sandbox headers in `security_headers` and avoid compressing untrusted HTML.
    res.extensions_mut().insert(ArtifactResponse);
    res.extensions_mut().insert(NoCompress);
    res
}
