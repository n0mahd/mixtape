//! Paired-machine sync routes (`/api/board/*`) and owner CLI admin routes
//! (`/api/admin/board*`) for the Live Work Board.
//!
//! Security invariants:
//! - Paired-machine routes authenticate via `w.clients.authenticate(&headers)` and bind every
//!   report, preview, action claim, and action result strictly to the authenticated client's
//!   canonical collision-free machine slug (`canonical_machine_id`) so no machine can read,
//!   overwrite, or prune another machine's state.
//! - `POST /api/board/report` returns claimed pending actions ONLY when the calling machine
//!   explicitly declares `remote_actions_enabled = true` in the report JSON body.
//! - `POST /api/board/actions/{id}/result` ALWAYS stamps `finished_at` from the Hub's server
//!   clock (`crate::clients::now()`) — NEVER trusting client-supplied `finished_at` (REV-135b).

use std::sync::Arc;

use axum::Json;
use axum::body::Bytes;
use axum::extract::{Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use mixtape_core::board::{
    BoardActionEnqueueRequest, BoardActionEnqueueResponse, BoardActionRequest, BoardActionResult,
    BoardReportResponse, BoardStore as _, BoardStoreError, MAX_REPORT_BYTES, MachineBoardReport,
    is_valid_t3_id, sanitize_machine_slug,
};

use super::{HubBoardStore, canonical_machine_id};
use crate::AppState;
use crate::admin_api::Cli;
use crate::change::json_error;
use crate::edit::Writer;

/// Default TTL (5 minutes) for queued remote actions before they expire unclaimed/uncompleted.
pub(crate) const ACTION_TTL_SECS: u64 = 300;
/// Maximum JSON body accepted for `POST /api/board/actions/{id}/result`.
pub(crate) const MAX_ACTION_RESULT_BODY_BYTES: usize = 32 * 1024;
/// Maximum JSON body accepted for `POST /api/admin/board/action`.
pub(crate) const MAX_ACTION_ENQUEUE_BODY_BYTES: usize = 32 * 1024;

fn refused(status: StatusCode, msg: &'static str) -> Response {
    (status, msg).into_response()
}

fn machine_auth(
    s: &AppState,
    headers: &HeaderMap,
) -> Result<(Arc<Writer>, Arc<HubBoardStore>, crate::clients::Client), Box<Response>> {
    let (Some(w), Some(board)) = (s.writer.as_ref(), s.board.as_ref()) else {
        return Err(Box::new(refused(
            StatusCode::NOT_FOUND,
            "Not in the mixtape.\n",
        )));
    };
    let Some(client) = w.clients.authenticate(headers) else {
        return Err(Box::new(refused(
            StatusCode::UNAUTHORIZED,
            "Unknown client token.\n",
        )));
    };
    Ok((Arc::clone(w), Arc::clone(board), client))
}

/// `POST /api/board/report`: ingests a paired machine's bounded [`MachineBoardReport`],
/// returns any missing preview filenames and (ONLY when `remote_actions_enabled == true`)
/// pending claimed [`BoardActionRequest`]s for that machine.
pub(crate) async fn post_report(
    State(s): State<AppState>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    let (w, board, client) = match machine_auth(&s, &headers) {
        Ok(m) => m,
        Err(r) => return *r,
    };
    if body.len() > MAX_REPORT_BYTES {
        return refused(
            StatusCode::PAYLOAD_TOO_LARGE,
            "Board report is too large.\n",
        );
    }
    let Ok(mut report) = serde_json::from_slice::<MachineBoardReport>(&body) else {
        return refused(StatusCode::BAD_REQUEST, "Invalid board report JSON.\n");
    };
    drop(body);

    // Bind report identity strictly to the authenticated paired machine so a compromised
    // machine token cannot spoof another machine's report or waiting items.
    let all_clients = w.clients.list();
    let canonical_id = canonical_machine_id(&all_clients, &client);
    let canonical_name = client.machine.clone();
    let remote_enabled = report.remote_actions_enabled;
    report.machine_id.clone_from(&canonical_id);
    report.machine_name.clone_from(&canonical_name);
    for need in &mut report.waiting_on_you {
        need.machine_id.clone_from(&canonical_id);
        need.machine_name.clone_from(&canonical_name);
    }

    let _ = w
        .clients
        .record(&client.id, None, &crate::clients::Build::of(&headers));

    let now = crate::clients::now();
    let board2 = Arc::clone(&board);
    let machine_id_for_claim = canonical_id.clone();
    let res = tokio::task::spawn_blocking(move || {
        let (changed, missing_previews) = board2.ingest_report(report, now, remote_enabled)?;
        let actions = if remote_enabled {
            board2.claim_actions(&machine_id_for_claim, now)
        } else {
            Vec::new()
        };
        Ok::<_, BoardStoreError>(BoardReportResponse {
            changed,
            missing_previews,
            actions,
        })
    })
    .await;

    match res {
        Ok(Ok(answer)) => Json(answer).into_response(),
        Ok(Err(BoardStoreError::Invalid(msg))) => {
            (StatusCode::BAD_REQUEST, format!("{msg}\n")).into_response()
        }
        Ok(Err(e)) => {
            tracing::warn!("board report from {} failed: {e}", client.machine);
            refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n")
        }
        Err(_) => refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n"),
    }
}

/// `PUT /api/board/previews/{file}`: uploads a missing preview attachment referenced by the
/// authenticated machine's current board report.
pub(crate) async fn put_preview(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(file): Path<String>,
    body: Bytes,
) -> Response {
    let (w, board, client) = match machine_auth(&s, &headers) {
        Ok(m) => m,
        Err(r) => return *r,
    };
    let canonical_id = canonical_machine_id(&w.clients.list(), &client);
    let res =
        tokio::task::spawn_blocking(move || board.store_preview(&canonical_id, &file, &body)).await;
    match res {
        Ok(Ok(stored)) => Json(serde_json::json!({ "ok": true, "stored": stored })).into_response(),
        Ok(Err(BoardStoreError::Invalid(msg))) => {
            (StatusCode::BAD_REQUEST, format!("{msg}\n")).into_response()
        }
        Ok(Err(e)) => {
            tracing::warn!("board preview upload from {} failed: {e}", client.machine);
            refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n")
        }
        Err(_) => refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n"),
    }
}

/// `POST /api/board/actions/{id}/result`: records the execution result of an action claimed by
/// the authenticated machine.
///
/// **CRITICAL SECURITY INVARIANT (`REV-135b`):** ALWAYS stamps `finished_at` from the Hub's
/// server clock (`crate::clients::now()`), ignoring any client-supplied `finished_at`, and
/// scopes lease pruning strictly to the authenticated machine.
pub(crate) async fn post_action_result(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(action_id): Path<String>,
    body: Bytes,
) -> Response {
    let (w, board, client) = match machine_auth(&s, &headers) {
        Ok(m) => m,
        Err(r) => return *r,
    };
    if !is_valid_t3_id(&action_id) {
        return refused(StatusCode::BAD_REQUEST, "Invalid action id.\n");
    }
    let Ok(mut result) = serde_json::from_slice::<BoardActionResult>(&body) else {
        return refused(StatusCode::BAD_REQUEST, "Invalid action result JSON.\n");
    };
    drop(body);

    // Bind action ID to the route parameter and stamp `finished_at` strictly from the Hub clock.
    result.id = action_id;
    result.finished_at = crate::clients::now();

    let canonical_id = canonical_machine_id(&w.clients.list(), &client);
    let res =
        tokio::task::spawn_blocking(move || board.record_action_result(&canonical_id, result))
            .await;
    match res {
        Ok(Ok(())) => Json(serde_json::json!({ "ok": true })).into_response(),
        Ok(Err(BoardStoreError::NotClaimed { .. })) => {
            refused(StatusCode::CONFLICT, "Action is not claimed or expired.\n")
        }
        Ok(Err(BoardStoreError::Invalid(msg))) => {
            (StatusCode::BAD_REQUEST, format!("{msg}\n")).into_response()
        }
        Ok(Err(e)) => {
            tracing::warn!("board action result from {} failed: {e}", client.machine);
            refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n")
        }
        Err(_) => refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n"),
    }
}

/// Generates a random, `is_valid_t3_id`-compliant action identifier (`act-<32 hex>`).
pub(crate) fn new_action_id() -> String {
    let mut bytes = [0u8; 16];
    getrandom::fill(&mut bytes).expect("OS CSPRNG");
    let mut id = String::with_capacity(36);
    id.push_str("act-");
    for b in bytes {
        use std::fmt::Write as _;
        let _ = write!(id, "{b:02x}");
    }
    id
}

/// Structured failure returned by [`enqueue_board_action`] so both JSON APIs and
/// redirect-based HTML forms can render plain-English errors without reflected query text or
/// Markdown backticks.
#[derive(Debug)]
pub(crate) enum EnqueueError {
    UnknownMachine(String),
    RemoteDisabled(String),
    Invalid(String),
    QueueFull(String),
    Conflict(String),
    Internal,
}

impl EnqueueError {
    #[must_use]
    pub(crate) const fn err_code(&self) -> &'static str {
        match self {
            Self::UnknownMachine(_) => "unknown-machine",
            Self::RemoteDisabled(_) => "remote-disabled",
            Self::Invalid(_) => "invalid-action",
            Self::QueueFull(_) => "queue-full",
            Self::Conflict(_) => "conflict",
            Self::Internal => "failed",
        }
    }

    #[must_use]
    pub(crate) fn status_and_message(&self) -> (StatusCode, String) {
        match self {
            Self::UnknownMachine(m) => (
                StatusCode::BAD_REQUEST,
                format!("Machine {m} has not reported to the Live Work Board."),
            ),
            Self::RemoteDisabled(name) => (
                StatusCode::BAD_REQUEST,
                format!(
                    "Remote replies are disabled on {name}. Run mxtp board remote-actions enable on that machine first."
                ),
            ),
            Self::Invalid(msg) => (StatusCode::BAD_REQUEST, msg.replace('`', "")),
            Self::QueueFull(m) => (
                StatusCode::TOO_MANY_REQUESTS,
                format!("Action queue for machine {m} is full."),
            ),
            Self::Conflict(id) => (StatusCode::CONFLICT, format!("Action {id} already exists.")),
            Self::Internal => (
                StatusCode::INTERNAL_SERVER_ERROR,
                "Something went wrong.".to_owned(),
            ),
        }
    }
}

/// Shared non-axum enqueue helper used by both `/board/action` (Owner UI) and
/// `/api/admin/board/action` (CLI token).
pub(crate) fn enqueue_board_action(
    board: &HubBoardStore,
    target_machine_raw: &str,
    action: mixtape_core::board::BoardAction,
) -> Result<BoardActionEnqueueResponse, EnqueueError> {
    let target_machine_id = sanitize_machine_slug(target_machine_raw);
    let Some(stored) = board.get_stored_report(&target_machine_id) else {
        return Err(EnqueueError::UnknownMachine(target_machine_id));
    };
    if !stored.remote_actions_enabled {
        return Err(EnqueueError::RemoteDisabled(stored.report.machine_name));
    }
    let created_at = crate::clients::now();
    let expires_at = created_at.saturating_add(ACTION_TTL_SECS);
    let id = new_action_id();
    let req = BoardActionRequest {
        id: id.clone(),
        target_machine_id: target_machine_id.clone(),
        action,
        created_at,
        expires_at,
    };
    board.enqueue_action(req).map_err(|e| match e {
        BoardStoreError::Invalid(msg) => EnqueueError::Invalid(msg),
        BoardStoreError::QueueFull(m) => EnqueueError::QueueFull(m),
        BoardStoreError::Conflict(id) => EnqueueError::Conflict(id),
        BoardStoreError::NotClaimed { .. } | BoardStoreError::Failed(_) => EnqueueError::Internal,
    })?;
    Ok(BoardActionEnqueueResponse {
        ok: true,
        id,
        target_machine_id,
        expires_at,
    })
}

/// `GET /api/admin/board`: returns the aggregate multi-machine Live Work Board snapshot for
/// `mxtp board status` and scripts.
pub(crate) async fn api_admin_board(State(s): State<AppState>, _cli: Cli) -> Response {
    let Some(board) = s.board.as_ref() else {
        return json_error(StatusCode::FORBIDDEN, "This hub is read-only.");
    };
    let board = Arc::clone(board);
    match tokio::task::spawn_blocking(move || board.admin_snapshot()).await {
        Ok(snapshot) => Json(snapshot).into_response(),
        Err(_) => json_error(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong."),
    }
}

/// `POST /api/admin/board/action`: enqueues a typed [`BoardAction`] for a paired machine
/// (`mxtp board reply ...`).
pub(crate) async fn api_admin_board_action(
    State(s): State<AppState>,
    _cli: Cli,
    body: Bytes,
) -> Response {
    let Some(board) = s.board.as_ref() else {
        return json_error(StatusCode::FORBIDDEN, "This hub is read-only.");
    };
    let Ok(req) = serde_json::from_slice::<BoardActionEnqueueRequest>(&body) else {
        return json_error(
            StatusCode::BAD_REQUEST,
            "Invalid board action request JSON.",
        );
    };
    drop(body);
    let board = Arc::clone(board);
    match tokio::task::spawn_blocking(move || {
        enqueue_board_action(&board, &req.target_machine_id, req.action)
    })
    .await
    {
        Ok(Ok(answer)) => Json(answer).into_response(),
        Ok(Err(err)) => {
            let (status, msg) = err.status_and_message();
            json_error(status, &msg)
        }
        Err(_) => json_error(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong."),
    }
}
