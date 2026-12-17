//! Hub Settings page: passkeys, sensitive-action verification window, CLI tokens, and toggles.

use std::sync::Arc;

use askama::Template;
use axum::extract::{Form, Path, Query, State};
use axum::http::HeaderMap;
use axum::response::{Html, IntoResponse, Redirect, Response};
use serde::Deserialize;

use super::confirm::{CONFIRM_CREATE_TOKEN, CONFIRM_PASSKEY_WINDOW, confirm_remove_key};
use super::{CsrfForm, NewToken, Settings, day, forbidden, wants_json, writer};
use crate::auth;
use crate::change::Owner;
use crate::views::Page;
use crate::{AppError, AppState};

#[derive(Template)]
#[template(path = "settings.html")]
#[allow(clippy::struct_excessive_bools)] // independent template toggle flags
struct SettingsPage {
    page: Page,
    keys: Vec<KeyRow>,
    tokens: Vec<TokenRow>,
    new_token: Option<NewToken>,
    token_error: String,
    push_after_save: bool,
    /// Cookie sync's switch: None on a hub without a cookie store.
    cookies: Option<bool>,
    /// Subagents' opt-in switch.
    subagents: bool,
    /// "3 changes aren't on your machines yet", when some are waiting.
    waiting: Option<String>,
    /// Offer Send (one passkey tap over the update): sync is paused or off, or an update
    /// needs the owner's own signature (new passkeys, new mxtp builds).
    offers_send: bool,
    /// Why an update waits for the owner's own passkey, when one does.
    needs_tap: Option<String>,
    /// New mxtp builds waiting for the next passkey-signed update.
    builds_waiting: Option<String>,
    updates: Vec<crate::distribute::UpdateRow>,
    /// Concise summary of recent MCP gateway calls (full table lives on `/mcp/activity`).
    gateway_summary: crate::gateway::GatewaySummary,
    /// Background sync (timed delegation), for the signed-in owner.
    sync: Option<crate::delegation::SyncView>,
    /// `[updates] auto-update-all` in placements.toml.
    auto_update_all: bool,
    /// The Artifacts switch and its listener, on a hub that has a store.
    artifacts: Option<crate::artifacts::pages::SettingsView>,
    /// Sensitive-action passkey verification window and lock state.
    passkey_verification: PasskeyVerificationView,
    /// Remote MCP endpoint URL (`<origin>/mcp`) and OAuth discovery URLs.
    remote_mcp_url: String,
    oauth_protected_resource_url: String,
    oauth_auth_server_url: String,
    /// Active OAuth 2.1 connected apps for Remote MCP.
    connected_apps: Vec<crate::mcp_oauth::ConnectedAppRow>,
    /// Dreaming 3-way scopes, schedule, machine, agent, and recent run history.
    dream: crate::views::DreamView,
    /// Current Mixtape Hub version and initial updater status (in-memory only, never reads catalog).
    hub_version: String,
    hub_update_status: String,
    hub_update_available: bool,
    hub_update_action_label: String,
}

struct PasskeyWindowOption {
    secs: u64,
    label: &'static str,
    selected: bool,
}

struct PasskeyVerificationView {
    current_secs: u64,
    options: Vec<PasskeyWindowOption>,
    /// Remaining unlocked time like `"23h 45m"`, or `None` when locked or set to `Always ask`.
    unlocked_left: Option<String>,
}

/// Formats remaining unlocked time concisely: `"45m"`, `"23h 45m"`, `"24h"`, `"6d 23h"`, `"7d"`.
fn format_verify_remaining(secs: u64) -> String {
    let mins = secs.div_ceil(60).max(1);
    if mins >= 24 * 60 {
        let days = mins / (24 * 60);
        let rem_hours = (mins % (24 * 60)) / 60;
        if rem_hours == 0 {
            format!("{days}d")
        } else {
            format!("{days}d {rem_hours}h")
        }
    } else if mins >= 60 {
        let hours = mins / 60;
        let rem_mins = mins % 60;
        if rem_mins == 0 {
            format!("{hours}h")
        } else {
            format!("{hours}h {rem_mins}m")
        }
    } else {
        format!("{mins}m")
    }
}

struct KeyRow {
    id: String,
    name: String,
    added: String,
    added_by: String,
    last_used: String,
}

struct TokenRow {
    id: String,
    name: String,
    created: String,
    last_used: String,
}

#[derive(Debug, Default, Deserialize)]
pub struct FlashQuery {
    #[serde(default)]
    flash: String,
}

pub(crate) async fn settings_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<FlashQuery>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.auth.session(&headers).is_none() {
        return Ok(Redirect::to(&auth::signin_href("/settings")).into_response());
    }
    let flash = match q.flash.as_str() {
        "saved" => "Settings saved.",
        "window_saved" => "Verification window updated.",
        "locked" => "Sensitive actions locked.",
        "removed" => "Passkey removed.",
        "last" => "That's your only passkey, so it stays.",
        "unconfirmed_key" => "Confirm with your passkey to remove one.",
        "sent" => SENT,
        "nothing" => crate::distribute::NOTHING_NEW,
        "token_removed" => "CLI token revoked.",
        "app_revoked" => "Connected app revoked.",
        _ => "",
    };
    let token_error = match q.flash.as_str() {
        "token_name" => "Name the token first, such as laptop.",
        "token_failed" => "The token couldn't be saved. Try again.",
        "unconfirmed" => "Confirm with your passkey to do that.",
        _ => "",
    };
    // A token just created shows on this one page view; a reload doesn't show it again.
    let new_token = w
        .auth
        .session_key(&headers)
        .and_then(|k| w.take_new_token(&k));
    render_settings(&s, &headers, flash, new_token, token_error.to_owned()).await
}

/// How a passkey was added, as the end of "added <day> …".
fn how_added(added_by: Option<&str>) -> String {
    match added_by {
        None | Some("") => String::new(),
        Some("signed in") => "while signed in".to_owned(),
        Some("setup link") => "from a setup link".to_owned(),
        // First run records the Tailscale login that enrolled it.
        Some(login) => format!("at first run, by {login}"),
    }
}

#[cfg(test)]
#[test]
fn a_passkey_row_says_how_it_was_added() {
    assert_eq!(how_added(Some("signed in")), "while signed in");
    assert_eq!(how_added(Some("setup link")), "from a setup link");
    assert_eq!(
        how_added(Some("owner@example.com")),
        "at first run, by owner@example.com"
    );
    assert_eq!(how_added(None), "");
}

/// How many gateway uses Settings shows.
const GATEWAY_LOG_ROWS: usize = 50;

/// The notice after an update was sent from Settings.
const SENT: &str = "Sent";

#[allow(clippy::too_many_lines)]
async fn render_settings(
    s: &AppState,
    headers: &HeaderMap,
    flash: &str,
    new_token: Option<NewToken>,
    token_error: String,
) -> Result<Response, AppError> {
    let w = writer(s)?;
    // CRITICAL: Settings is a light page (`the_light_pages_never_read_the_catalog`).
    // Load hub harness facts via `machine_facts()`, NEVER `s.snapshot()`.
    let (frame, facts) = tokio::try_join!(s.frame(), s.machine_facts())?;
    let mut page = s.page_frame(headers, "/settings", "Settings", &frame);
    page.flash = flash.to_owned();
    if flash == SENT {
        page.flash_more = crate::distribute::sent_others(s);
    }
    let keys = w
        .signer
        .keys()
        .into_iter()
        .map(|k| KeyRow {
            id: k.id,
            name: k.name,
            added: day(k.added),
            added_by: how_added(k.added_by.as_deref()),
            last_used: k.last_used.map_or_else(|| "never".to_owned(), day),
        })
        .collect();
    let tokens = w
        .tokens
        .list()
        .into_iter()
        .map(|t| TokenRow {
            id: t.id,
            name: t.name,
            created: day(t.created),
            last_used: t.last_used.map_or_else(|| "never".to_owned(), day),
        })
        .collect();
    let settings = w.settings();
    let waiting = crate::distribute::waiting(s).await.and_then(|w| w.text());
    let builds_waiting = crate::distribute::builds_waiting(s).await;
    let sync = crate::delegation::SyncView::of(s, page.signed_in);
    let offers_send = builds_waiting.is_some()
        || sync
            .as_ref()
            .is_some_and(crate::delegation::SyncView::offers_send);
    let needs_tap = sync.as_ref().and_then(|v| v.needs_tap.clone());
    // A page showing a just-created token is never compressed (`crate::compress`).
    let secret_shown = new_token.is_some();
    let w_hist = Arc::clone(w);
    let src_hist = Arc::clone(&s.sources);
    let updates =
        tokio::task::spawn_blocking(move || crate::distribute::history(&w_hist, &src_hist))
            .await
            .unwrap_or_default();
    let current_window = w.auth.verify_ttl_secs();
    let unlocked_left = w
        .auth
        .session_key(headers)
        .and_then(|k| w.auth.verified_remaining_secs(&k))
        .map(format_verify_remaining);
    let passkey_verification = PasskeyVerificationView {
        current_secs: current_window,
        options: auth::VERIFY_TTL_OPTIONS
            .iter()
            .map(|&(secs, label)| PasskeyWindowOption {
                secs,
                label,
                selected: secs == current_window,
            })
            .collect(),
        unlocked_left,
    };
    let dream_cfg = crate::dream::read_config(&s.sources.knowledge);
    let dream_clients = w.clients.list();
    let dream_runs = w.dream_runs.list();
    let dream = crate::views::dream(
        &dream_cfg,
        &dream_clients,
        &dream_runs,
        &s.hub,
        &facts.harnesses,
    );
    let hub_up = s.hub_updater.status();
    let hub_version = hub_up.current_version.clone();
    let latest_disp = hub_up.latest_version.as_deref().map(|v| {
        let trimmed = v.trim().trim_start_matches(['v', 'V']);
        format!("v{trimmed}")
    });
    let hub_update_available = matches!(hub_up.state, crate::hub_update::HubUpdateState::Available)
        && (hub_up.can_self_update_hub || hub_up.can_stage_clients);
    let hub_update_action_label = if hub_up.can_self_update_hub {
        latest_disp
            .as_deref()
            .map_or_else(|| "Update Hub".to_owned(), |v| format!("Update Hub to {v}"))
    } else {
        "Stage updates".to_owned()
    };
    let hub_update_status = match hub_up.state {
        crate::hub_update::HubUpdateState::UpToDate => "Up to date.".to_owned(),
        crate::hub_update::HubUpdateState::Checking => "Checking for updates…".to_owned(),
        crate::hub_update::HubUpdateState::Downloading => "Downloading update…".to_owned(),
        crate::hub_update::HubUpdateState::Applying => "Installing update…".to_owned(),
        crate::hub_update::HubUpdateState::Restarting => {
            "Restarting Mixtape Hub… This page will reload automatically.".to_owned()
        }
        crate::hub_update::HubUpdateState::Available => {
            if hub_up.can_self_update_hub {
                latest_disp.as_deref().map_or_else(
                    || "An update is ready.".to_owned(),
                    |v| format!("Mixtape Hub {v} is ready."),
                )
            } else if hub_up.can_stage_clients {
                latest_disp.as_deref().map_or_else(
                    || "An update is ready for your machines. This Hub binary is managed externally.".to_owned(),
                    |v| format!("Mixtape {v} is ready for your machines. This Hub binary is managed externally."),
                )
            } else {
                latest_disp.as_deref().map_or_else(
                    || "An update is available (managed externally).".to_owned(),
                    |v| format!("Mixtape Hub {v} is ready (managed externally)."),
                )
            }
        }
        crate::hub_update::HubUpdateState::Idle | crate::hub_update::HubUpdateState::Error => {
            "Checks quietly in the background.".to_owned()
        }
    };
    let mut res = Html(
        SettingsPage {
            page,
            keys,
            tokens,
            new_token,
            token_error,
            push_after_save: settings.push_after_save,
            cookies: s.cookies.is_some().then_some(settings.cookies),
            subagents: settings.subagents,
            waiting,
            offers_send,
            needs_tap,
            builds_waiting,
            updates,
            gateway_summary: crate::gateway::log_summary(s, GATEWAY_LOG_ROWS),
            sync,
            auto_update_all: mixtape_fs::library::read_placements(&s.sources.knowledge)
                .is_ok_and(|(p, _)| p.updates.auto_update_all),
            artifacts: crate::artifacts::pages::settings_view(s).await,
            passkey_verification,
            remote_mcp_url: format!("{}/mcp", w.origin().trim_end_matches('/')),
            oauth_protected_resource_url: format!(
                "{}/.well-known/oauth-protected-resource",
                w.origin().trim_end_matches('/')
            ),
            oauth_auth_server_url: format!(
                "{}/.well-known/oauth-authorization-server",
                w.origin().trim_end_matches('/')
            ),
            connected_apps: w.oauth.list_connected_apps(),
            dream,
            hub_version,
            hub_update_status,
            hub_update_available,
            hub_update_action_label,
        }
        .render()?,
    )
    .into_response();
    if secret_shown {
        res.extensions_mut().insert(crate::compress::NoCompress);
    }
    Ok(res)
}

crate::change::csrf_form! {
    pub struct TokenForm {
        #[serde(default)]
        name: String,
        /// A fresh tap from an enrolled passkey.
        #[serde(default)]
        grant: String,
    }
}

pub(crate) async fn create_token(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<TokenForm>>,
) -> Result<Response, AppError> {
    let f = &owner.body.0;
    let Some(session) = owner.session_key(&headers) else {
        return Ok(forbidden("Sign in again to create a CLI token.\n"));
    };
    if f.name.trim().is_empty() {
        return Ok(Redirect::to("/settings?flash=token_name#cli-tokens").into_response());
    }
    if !owner
        .w
        .auth
        .use_grant(&f.grant, &session, CONFIRM_CREATE_TOKEN)
    {
        return Ok(Redirect::to("/settings?flash=unconfirmed#cli-tokens").into_response());
    }
    let w = &owner.w;
    let flash = match w.tokens.create(&f.name) {
        Ok((record, raw)) => {
            s.ui_events.bump();
            tracing::warn!("CLI token \"{}\" created", record.name);
            let new = NewToken {
                name: record.name,
                command: format!("mxtp login {}", w.origin()),
                token: raw,
                made: std::time::Instant::now(),
            };
            w.store_new_token(session, new);
            ""
        }
        Err(e) => {
            tracing::warn!("CLI token not created: {e}");
            "?flash=token_failed"
        }
    };
    Ok(Redirect::to(&format!("/settings{flash}#cli-tokens")).into_response())
}

pub(crate) async fn remove_token(
    State(s): State<AppState>,
    Path(id): Path<String>,
    Owner { w, .. }: Owner<Form<CsrfForm>>,
) -> Result<Response, AppError> {
    w.tokens.remove(&id).map_err(AppError::Bad)?;
    s.ui_events.bump();
    Ok(Redirect::to("/settings?flash=token_removed#cli-tokens").into_response())
}

crate::change::csrf_form! {
    pub struct SettingsForm {
        #[serde(default)]
        push_after_save: Option<String>,
    }
}

pub(crate) async fn settings_save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<SettingsForm>>,
) -> Result<Response, AppError> {
    if let Err(e) = w.save_settings(Settings {
        push_after_save: f.push_after_save.is_some(),
        ..w.settings()
    }) {
        return Ok(crate::change::form_error(&headers, AppError::Bad(e)));
    }
    s.ui_events.bump();
    Ok(settings_saved(&headers, "/settings?flash=saved"))
}

/// The answer to a saved setting: JSON for the page script, which saves each switch in the
/// background as it changes, or the settings page again.
pub(crate) fn settings_saved(headers: &HeaderMap, next: &str) -> Response {
    if wants_json(headers) {
        return axum::Json(crate::change::Done::saved(next.to_owned())).into_response();
    }
    Redirect::to(next).into_response()
}

crate::change::csrf_form! {
    pub struct PasskeyWindowForm {
        #[serde(default)]
        window: String,
        #[serde(default)]
        grant: String,
    }
}

/// `POST /settings/passkey-window`: updates the sensitive-action passkey verification window.
///
/// Shortening (or keeping) the window takes effect immediately with owner session + CSRF and
/// clamps any active verification window. Lengthening requires a passkey confirmation grant
/// (`settings:passkey-window`).
pub(crate) async fn save_passkey_window(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<PasskeyWindowForm>>,
) -> Result<Response, AppError> {
    let Some(session_key) = owner.session_key(&headers) else {
        return Ok(forbidden(
            "Sign in again to change the verification window.\n",
        ));
    };
    let w = &owner.w;
    let f = &owner.body.0;
    let Ok(secs) = f.window.trim().parse::<u64>() else {
        return Ok(crate::change::form_error(
            &headers,
            AppError::Bad("Choose Always ask, 1 hour, 8 hours, 24 hours, or 7 days.".into()),
        ));
    };
    match w
        .auth
        .update_verify_ttl(secs, &session_key, &f.grant, CONFIRM_PASSKEY_WINDOW)
    {
        Ok(()) => {}
        Err(auth::WindowUpdateError::Invalid) => {
            return Ok(crate::change::form_error(
                &headers,
                AppError::Bad("Choose Always ask, 1 hour, 8 hours, 24 hours, or 7 days.".into()),
            ));
        }
        Err(auth::WindowUpdateError::NeedsConfirm) => {
            return Ok(forbidden(
                "Confirm with your passkey to lengthen the verification window.\n",
            ));
        }
        Err(auth::WindowUpdateError::Unavailable) => return Err(AppError::Internal),
    }
    s.ui_events.bump();
    tracing::warn!(secs, "sensitive-action passkey verification window updated");
    Ok(settings_saved(
        &headers,
        "/settings?flash=window_saved#passkeys",
    ))
}

/// `POST /settings/passkey-lock`: immediately clears the shared sensitive-action
/// verification window across all active sessions.
pub(crate) async fn lock_passkey_verification(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { w, .. }: Owner<Form<CsrfForm>>,
) -> Result<Response, AppError> {
    w.auth.lock_verification();
    s.ui_events.bump();
    tracing::warn!("sensitive-action passkey verification locked");
    Ok(settings_saved(&headers, "/settings?flash=locked#passkeys"))
}

crate::change::csrf_form! {
    pub struct RemoveKeyForm {
        /// A fresh tap from an enrolled passkey.
        #[serde(default)]
        grant: String,
    }
}

/// Removes a passkey after a fresh tap, and ends every session it opened.
pub(crate) async fn remove_key(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    owner: Owner<Form<RemoveKeyForm>>,
) -> Result<Response, AppError> {
    if !owner.use_grant(&headers, &owner.body.0.grant, &confirm_remove_key(&id)) {
        return Ok(Redirect::to("/settings?flash=unconfirmed_key").into_response());
    }
    let w = &owner.w;
    let flash = match w.signer.remove(&id) {
        Ok(()) => {
            let ended = w.auth.end_sessions_of(&id);
            w.auth.lock_verification();
            if let Err(e) = w.delegation.revoke() {
                tracing::error!("{e}");
            }
            s.ui_events.bump();
            tracing::warn!("passkey removed; {ended} of its sessions ended");
            "removed"
        }
        Err(mixtape_signer::SignerError::LastKey) => "last",
        Err(e) => return Err(AppError::Bad(e.to_string())),
    };
    Ok(Redirect::to(&format!("/settings?flash={flash}")).into_response())
}
