//! Sensitive-action passkey confirmation ceremonies and single-use grant binding.

use axum::Json;
use axum::extract::State;
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Response};
use serde::{Deserialize, Serialize};

use super::{SignInFinish, Started, Writer, csrf_header, forbidden, writer};
use crate::auth::Flow;
use crate::{AppError, AppState};

/// Actions that need a fresh tap from an enrolled passkey, on top of a session.
pub(super) const CONFIRM_ENROL: &str = "enrol";
pub(super) const CONFIRM_CREATE_TOKEN: &str = "create_token";
pub(crate) const CONFIRM_PASSKEY_WINDOW: &str = "settings:passkey-window";
pub(crate) const CONFIRM_IMPORT_REMOTE_HOOK: &str = "import_remote_hook";
pub(crate) const CONFIRM_IMPORT_TOOL_SKILL: &str = "import_tool_skill";
pub(crate) const CONFIRM_IMPORT_ALL_SKILLS: &str = "import_all_skills";
pub(crate) const CONFIRM_HUB_UPDATE: &str = "hub_update";

pub(super) fn confirm_remove_key(id: &str) -> String {
    format!("remove_key:{id}")
}

#[derive(Deserialize)]
pub struct ConfirmStart {
    action: String,
}

/// Whether `action` is a known sensitive owner action that can be confirmed with a fresh tap.
pub(crate) fn known_confirm_action(s: &AppState, w: &Writer, action: &str) -> bool {
    action == CONFIRM_ENROL
        || action == CONFIRM_CREATE_TOKEN
        || action == CONFIRM_PASSKEY_WINDOW
        || action == CONFIRM_IMPORT_REMOTE_HOOK
        || action == CONFIRM_IMPORT_TOOL_SKILL
        || action == CONFIRM_IMPORT_ALL_SKILLS
        || action == CONFIRM_HUB_UPDATE
        || action == crate::dream::CONFIRM_DREAM
        || (s.cookies.is_some()
            && (action == crate::cookies::pages::CONFIRM_COOKIES_ON
                || action == crate::cookies::pages::CONFIRM_COOKIES_BLOCKLIST
                || action == crate::cookies::pages::CONFIRM_COOKIES_REVOKE_ALL))
        || w.signer
            .keys()
            .iter()
            .any(|k| action == confirm_remove_key(&k.id))
        || crate::mcp_keys::known_action(s, action)
        || action
            .strip_prefix(crate::proposal_review::CONFIRM_APPROVE_PREFIX)
            .is_some_and(|id| {
                w.proposals
                    .get_waiting(id)
                    .is_some_and(|p| crate::proposal_review::needs_confirm_grant(&p))
            })
        || s.gateway.as_ref().is_some_and(|gw| {
            gw.tokens
                .list()
                .iter()
                .any(|r| r.active() && action == crate::gateway::confirm_revoke(&r.client))
        })
}

/// Signing a brand-new unauthenticated desktop app into the hub, applying a Mixtape Hub
/// binary self-update, or approving a browser hand-off for any such action always requires
/// a fresh passkey tap even when the browser session is already unlocked.
fn requires_fresh_tap(w: &Writer, action: &str) -> bool {
    if crate::app_signin::action_requires_fresh_tap(action) {
        return true;
    }
    action.strip_prefix("app_confirm:").is_some_and(|id| {
        w.auth
            .confirm_handoffs
            .pending_action(id)
            .is_none_or(|inner| crate::app_signin::action_requires_fresh_tap(&inner))
    })
}

/// Starts a confirmation for one sensitive action, by the signed-in owner. If the owner
/// already passed a passkey tap within the configured verification window (and the action
/// isn't a new desktop sign-in hand-off), returns a single-use grant immediately without
/// prompting.
pub(crate) async fn confirm_start(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(req): Json<ConfirmStart>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let Some(session) = w
        .authorised(&headers, csrf_header(&headers))
        .then(|| w.auth.session_key(&headers))
        .flatten()
    else {
        return Ok(forbidden("Sign in again first.\n"));
    };
    // Resolve `app_confirm:<id>` once under a single lock so both existence and the
    // fresh-tap decision observe the same hand-off state (no double-lock TOCTOU).
    let (known, fresh_tap) = if let Some(id) = req.action.strip_prefix("app_confirm:") {
        match w.auth.confirm_handoffs.pending_action(id) {
            Some(inner) => (true, crate::app_signin::action_requires_fresh_tap(&inner)),
            None => (false, true),
        }
    } else {
        let known = known_confirm_action(&s, w, &req.action)
            || req
                .action
                .strip_prefix("app_signin:")
                .is_some_and(|id| w.auth.handoffs.waiting(id));
        (known, requires_fresh_tap(w, &req.action))
    };
    if !known {
        return Err(AppError::Bad(
            "That confirmation expired or was already used. Start the action again.".into(),
        ));
    }
    if !fresh_tap && w.auth.is_verified(&session) {
        return Ok(Json(Granted {
            grant: w.auth.grant(&session, &req.action),
        })
        .into_response());
    }
    let Some((options, state)) = w
        .signer
        .start_sign_in()
        .map_err(|e| AppError::Bad(e.to_string()))?
    else {
        return Ok(forbidden("No passkey yet.\n"));
    };
    let flow = w.auth.start_flow(Flow::Confirm {
        state: Box::new(state),
        action: req.action,
        session,
    });
    Ok(Json(Started { flow, options }).into_response())
}

#[derive(Serialize)]
struct Granted {
    grant: String,
}

/// Checks the tap and answers a grant: single-use, for that action and session only.
/// Always refreshes the shared owner verification window on any verified passkey tap.
pub(crate) async fn confirm_finish(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(req): Json<SignInFinish>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if !w.authorised(&headers, csrf_header(&headers)) {
        return Ok(forbidden("Sign in again first.\n"));
    }
    let Some(Flow::Confirm {
        state,
        action,
        session,
    }) = w.auth.take_flow(&req.flow)
    else {
        return Ok(forbidden("That passkey request expired. Try again.\n"));
    };
    if w.auth.session_key(&headers).as_deref() != Some(session.as_str()) {
        return Ok(forbidden("Sign in again first.\n"));
    }
    if w.signer.finish_sign_in(&req.credential, &state).is_err() {
        return Ok(forbidden("That passkey didn't check out.\n"));
    }
    w.auth.mark_verified(&session);
    Ok(Json(Granted {
        grant: w.auth.grant(&session, &action),
    })
    .into_response())
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use super::*;

    #[test]
    fn requires_fresh_tap_fails_closed_for_missing_app_confirm() {
        let tmp = tempfile::tempdir().unwrap();
        let w = Writer::open("https://hub.test", tmp.path(), Duration::from_mins(30)).unwrap();

        assert!(
            requires_fresh_tap(&w, "app_confirm:missing-or-expired"),
            "unknown/expired app_confirm hand-offs must fail closed"
        );
        assert!(requires_fresh_tap(&w, CONFIRM_HUB_UPDATE));
        assert!(requires_fresh_tap(&w, "app_signin:missing"));
        assert!(!requires_fresh_tap(&w, CONFIRM_CREATE_TOKEN));
    }
}
