//! Signing in the desktop app through the owner's browser (decision "The desktop app shows the hub itself and signs in through the browser").
//!
//! The desktop app shows the hub in a system webview that can't use passkeys (`WebKitGTK` has
//! no `WebAuthn`). So its sign-in hands off: the app asks for a hand-off (`POST
//! /auth/app/start`), opens the approval page in the system browser and shows a short code.
//! There the signed-in owner checks the code and approves with a fresh passkey tap, the
//! same tap the hub asks for before anything else that changes who can act. The app polls
//! (`POST /auth/app/poll`) with a secret only it holds, and the first poll after approval
//! answers with the app's own session cookie.
//!
//! The approval link alone gets nothing: the session goes only to whoever holds the poll
//! secret, which never leaves the app's page. A hand-off lasts five minutes and is used once.

use std::collections::HashMap;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use askama::Template;
use axum::Form;
use axum::Json;
use axum::extract::{Path, State};
use axum::http::{HeaderMap, StatusCode, header};
use axum::response::{IntoResponse, Response};
use serde::{Deserialize, Serialize};

use crate::auth;
use crate::change::{Owner, SignedIn, csrf_form, json_error, render_html};
use crate::views::Page;
use crate::{AppError, AppState};

const HANDOFF_TTL: Duration = Duration::from_mins(5);
/// At most this many hand-offs wait at once.
const MAX_WAITING: usize = 16;

/// The confirmation action for approving hand-off `id`.
pub(crate) fn confirm_action(id: &str) -> String {
    format!("app_signin:{id}")
}

/// One hand-off waiting in [`HandoffStore`].
struct Entry<P, A> {
    /// The id in the approval link.
    id: String,
    /// What the app shows and the approval page repeats.
    code: String,
    payload: P,
    expires: Instant,
    /// Populated once approved; single-use redemption consumes the whole entry.
    approved: Option<A>,
}

/// Generic single-use, TTL- and capacity-bounded browser hand-off store keyed by the
/// SHA-256 of each hand-off's poll secret.
pub struct HandoffStore<P, A = ()>(Mutex<HashMap<String, Entry<P, A>>>);

impl<P, A> Default for HandoffStore<P, A> {
    fn default() -> Self {
        Self(Mutex::new(HashMap::new()))
    }
}

impl<P, A> std::fmt::Debug for HandoffStore<P, A> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("HandoffStore")
    }
}

/// What polling a [`HandoffStore`] found.
#[derive(Debug, PartialEq, Eq)]
enum Polled<P, A> {
    Waiting,
    Approved { payload: P, approval: A },
    Gone,
}

fn hashed(secret: &str) -> String {
    crate::auth::stored_key(secret)
}

/// Six digits from fresh randomness, shown as `123 456`.
fn new_code() -> String {
    let n = uuid::Uuid::new_v4().as_u128() % 1_000_000;
    format!("{:03} {:03}", n / 1000, n % 1000)
}

impl<P, A> HandoffStore<P, A> {
    /// Starts a new hand-off; returns `(poll secret, approval id, 6-digit code)`.
    fn start(&self, payload: P) -> (String, String, String) {
        let (poll, id, code) = (auth::token(), auth::token(), new_code());
        if let Ok(mut map) = self.0.lock() {
            let now = Instant::now();
            map.retain(|_, h| h.expires > now);
            while map.len() >= MAX_WAITING {
                let Some(oldest) = map
                    .iter()
                    .min_by_key(|(_, h)| h.expires)
                    .map(|(k, _)| k.clone())
                else {
                    break;
                };
                map.remove(&oldest);
            }
            map.insert(
                hashed(&poll),
                Entry {
                    id: id.clone(),
                    code: code.clone(),
                    payload,
                    expires: now + HANDOFF_TTL,
                    approved: None,
                },
            );
        }
        (poll, id, code)
    }

    /// Reads a live, unapproved hand-off by its approval `id` (constant-time id compare).
    fn pending_map<R>(&self, id: &str, f: impl FnOnce(&str, &P) -> R) -> Option<R> {
        let map = self.0.lock().ok()?;
        let now = Instant::now();
        map.values()
            .find(|h| auth::same_secret(&h.id, id) && h.expires > now && h.approved.is_none())
            .map(|h| f(&h.code, &h.payload))
    }

    /// Whether hand-off `id` is live and waiting, for `/auth/confirm/start`.
    pub(crate) fn waiting(&self, id: &str) -> bool {
        self.pending_map(id, |_, _| ()).is_some()
    }

    /// Approves live, unapproved hand-off `id` once and returns `f(&payload)` if approved.
    fn approve_with<R>(&self, id: &str, approval: A, f: impl FnOnce(&P) -> R) -> Option<R> {
        let mut map = self.0.lock().ok()?;
        let now = Instant::now();
        map.values_mut()
            .find(|h| auth::same_secret(&h.id, id) && h.expires > now && h.approved.is_none())
            .map(|h| {
                h.approved = Some(approval);
                f(&h.payload)
            })
    }

    /// Clears every pending and approved hand-off (e.g. on Lock now).
    pub(crate) fn clear(&self) {
        if let Ok(mut map) = self.0.lock() {
            map.clear();
        }
    }

    /// Redeems a hand-off once when approved and `allowed(&payload)` holds; returns `Gone`
    /// without removing the entry when `allowed` rejects (e.g. wrong session).
    fn poll_if(&self, secret: &str, allowed: impl FnOnce(&P) -> bool) -> Polled<P, A> {
        let Ok(mut map) = self.0.lock() else {
            return Polled::Gone;
        };
        let key = hashed(secret);
        match map.get(&key) {
            Some(h) if h.expires <= Instant::now() => {
                map.remove(&key);
                Polled::Gone
            }
            Some(h) if !allowed(&h.payload) => Polled::Gone,
            Some(h) if h.approved.is_none() => Polled::Waiting,
            Some(_) => match map.remove(&key) {
                Some(Entry {
                    payload,
                    approved: Some(approval),
                    ..
                }) => Polled::Approved { payload, approval },
                _ => Polled::Gone,
            },
            None => Polled::Gone,
        }
    }
}

/// Sign-in hand-offs waiting for approval (payload: `next`, approval: passkey credential id).
pub type Handoffs = HandoffStore<String, String>;

/// Payload for a desktop sensitive-action confirmation hand-off.
pub struct ConfirmPayload {
    action: String,
    summary: String,
    /// Session key of the signed-in desktop app that started this hand-off.
    session: String,
}

impl std::fmt::Debug for ConfirmPayload {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ConfirmPayload")
            .field("action", &self.action)
            .finish_non_exhaustive()
    }
}

/// Desktop app sensitive-action confirmations waiting for a browser passkey tap.
pub type ConfirmHandoffs = HandoffStore<ConfirmPayload, ()>;

impl ConfirmHandoffs {
    /// Returns the inner sensitive action for a live, unapproved desktop confirmation hand-off.
    pub(crate) fn pending_action(&self, id: &str) -> Option<String> {
        self.pending_map(id, |_, p| p.action.clone())
    }
}

/// Whether confirming `action` always requires a fresh passkey tap (never satisfied by an
/// existing unlocked session verification window).
pub(crate) fn action_requires_fresh_tap(action: &str) -> bool {
    action.starts_with("app_signin:") || action == crate::edit::CONFIRM_HUB_UPDATE
}

fn refused(status: StatusCode, message: &str) -> Response {
    json_error(status, message)
}

fn rate_limited() -> Response {
    (
        StatusCode::TOO_MANY_REQUESTS,
        [(header::RETRY_AFTER, "60")],
        Json(serde_json::json!({ "error": "Too many requests. Wait a minute and try again." })),
    )
        .into_response()
}

fn authorised_session(w: &crate::edit::Writer, headers: &HeaderMap) -> Option<String> {
    w.authorised(headers, crate::edit::csrf_header(headers))
        .then(|| w.auth.session_key(headers))
        .flatten()
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct StartBody {
    #[serde(default)]
    next: String,
}

#[derive(Serialize)]
struct Started {
    poll: String,
    approve: String,
    code: String,
}

/// `POST /auth/app/start`: a new hand-off, from the app's sign-in page.
pub(crate) async fn start(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(body): Json<StartBody>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    if !w
        .auth
        .limits
        .allow("app_start", auth::LIMIT_APP_START, auth::RATE_WINDOW)
    {
        return Ok(rate_limited());
    }
    if !auth::same_origin(&headers, &w.origin) {
        return Ok(refused(StatusCode::FORBIDDEN, "Wrong origin."));
    }
    if !w.signer.has_keys() {
        return Ok(refused(
            StatusCode::FORBIDDEN,
            "This hub has no passkey yet. Set it up in your browser first.",
        ));
    }
    let (poll, id, code) = w.auth.handoffs.start(auth::safe_next(&body.next));
    Ok(Json(Started {
        poll,
        approve: format!("{}/auth/app/approve/{id}", w.origin()),
        code,
    })
    .into_response())
}

#[derive(Debug, Deserialize)]
pub(crate) struct PollBody {
    poll: String,
}

/// `POST /auth/app/poll`: `{waiting}` until approved, then `{next}` with the session cookie.
pub(crate) async fn poll(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(body): Json<PollBody>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    if !w
        .auth
        .limits
        .allow("app_poll", auth::LIMIT_APP_POLL, auth::RATE_WINDOW)
    {
        return Ok(rate_limited());
    }
    if !auth::same_origin(&headers, &w.origin) {
        return Ok(refused(StatusCode::FORBIDDEN, "Wrong origin."));
    }
    match w.auth.handoffs.poll_if(&body.poll, |_| true) {
        Polled::Waiting => Ok(Json(serde_json::json!({ "waiting": true })).into_response()),
        Polled::Gone => Ok(refused(
            StatusCode::GONE,
            "That sign-in expired. Try again.",
        )),
        Polled::Approved {
            payload: next,
            approval: credential,
        } => {
            // The passkey may have been removed since it approved.
            if !w.signer.keys().iter().any(|k| k.id == credential) {
                return Ok(refused(StatusCode::FORBIDDEN, "That passkey was removed."));
            }
            tracing::warn!("desktop app signed in through the browser");
            let id = w.auth.sign_in(&credential, None);
            let mut res = Json(serde_json::json!({ "next": next })).into_response();
            res.headers_mut()
                .insert(header::SET_COOKIE, w.auth.set_cookie(&id));
            Ok(res)
        }
    }
}

#[derive(Template)]
#[template(path = "app_signin.html")]
struct ApprovePage {
    page: Page,
    id: String,
    /// None once the hand-off expired or was used.
    code: Option<String>,
    done: bool,
}

async fn render(
    s: &AppState,
    headers: &HeaderMap,
    id: String,
    code: Option<String>,
    done: bool,
) -> Result<Response, AppError> {
    let frame = s.frame().await?;
    let page = s.page_frame(headers, "/settings", "Sign in the desktop app", &frame);
    render_html(ApprovePage {
        page,
        id,
        code,
        done,
    })
}

/// `GET /auth/app/approve/{id}`: the approval page, in the owner's browser.
pub(crate) async fn approve_page(
    State(s): State<AppState>,
    SignedIn { w }: SignedIn,
    headers: HeaderMap,
    Path(id): Path<String>,
) -> Result<Response, AppError> {
    let code = w.auth.handoffs.pending_map(&id, |code, _| code.to_owned());
    render(&s, &headers, id, code, false).await
}

csrf_form! {
    pub(crate) struct ApproveForm {
        /// A fresh tap from an enrolled passkey.
        #[serde(default)]
        grant: String,
    }
}

/// `POST /auth/app/approve/{id}`: approves with the fresh tap's grant.
pub(crate) async fn approve(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    owner: Owner<Form<ApproveForm>>,
) -> Result<Response, AppError> {
    owner.require_grant(&headers, &owner.body.0.grant, &confirm_action(&id))?;
    let Some(credential) = owner.w.auth.session(&headers).map(|s| s.credential) else {
        return Err(AppError::Bad("Sign in again first.".into()));
    };
    let done = owner
        .w
        .auth
        .handoffs
        .approve_with(&id, credential, |_| ())
        .is_some();
    if done {
        tracing::warn!("desktop app sign-in approved");
    }
    render(&s, &headers, id, None, done).await
}

/// The confirmation action for approving a desktop action hand-off `id`.
pub(crate) fn confirm_handoff_action(id: &str) -> String {
    format!("app_confirm:{id}")
}

pub(crate) struct PendingConfirm {
    pub(crate) code: String,
    pub(crate) summary: String,
}

/// Human-readable description shown on the browser confirmation page for `action`.
fn describe_action(w: &crate::edit::Writer, action: &str) -> String {
    match action {
        crate::cookies::pages::CONFIRM_COOKIES_BLOCKLIST => {
            "Switch browser sign-ins to All except blocked mode (every site syncs except those you block)."
                .to_owned()
        }
        crate::cookies::pages::CONFIRM_COOKIES_REVOKE_ALL => {
            "Revoke all synced browser cookies and empty the hub vault.".to_owned()
        }
        crate::cookies::pages::CONFIRM_COOKIES_ON => "Turn on browser sign-in sync.".to_owned(),
        crate::dream::CONFIRM_DREAM => "Change Memory Dreaming settings in Mixtape.".to_owned(),
        crate::edit::CONFIRM_PASSKEY_WINDOW => {
            "Change the sensitive-action passkey verification window.".to_owned()
        }
        crate::edit::CONFIRM_HUB_UPDATE => "Confirm updating Mixtape Hub.".to_owned(),
        "create_token" => "Create a new CLI token.".to_owned(),
        "enrol" => "Add a new passkey to this hub.".to_owned(),
        "set_key" => "Save an MCP secret key in the hub keystore.".to_owned(),
        "bring_in_key" => "Bring an MCP secret key into the hub keystore.".to_owned(),
        _ => {
            if let Some(name) = action.strip_prefix("drop_key:") {
                format!("Remove MCP key \"{name}\" from the hub keystore.")
            } else if let Some(id) = action.strip_prefix("remove_key:") {
                let label = w
                    .signer
                    .keys()
                    .into_iter()
                    .find(|k| k.id == id)
                    .map(|k| k.name)
                    .filter(|n| !n.is_empty());
                match label {
                    Some(name) => format!("Remove passkey \"{name}\" from this hub."),
                    None => "Remove a passkey from this hub.".to_owned(),
                }
            } else if action.starts_with("revoke_gateway:") {
                "Revoke a machine's MCP gateway token.".to_owned()
            } else {
                "Confirm this sensitive action in Mixtape.".to_owned()
            }
        }
    }
}

#[derive(Debug, Deserialize)]
pub(crate) struct ConfirmStartBody {
    action: String,
}

#[derive(Serialize)]
struct ConfirmStarted {
    poll: String,
    approve: String,
    code: String,
    summary: String,
}

/// `POST /auth/app/confirm/start`: starts a browser passkey confirmation for a desktop action.
pub(crate) async fn confirm_start(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(body): Json<ConfirmStartBody>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    let Some(session) = authorised_session(w, &headers) else {
        return Ok(refused(StatusCode::FORBIDDEN, "Sign in again first."));
    };
    if !crate::edit::known_confirm_action(&s, w, &body.action) {
        return Ok(refused(StatusCode::BAD_REQUEST, "Nothing to confirm."));
    }
    if !w.signer.has_keys() {
        return Ok(refused(StatusCode::FORBIDDEN, "No passkey yet."));
    }
    if !action_requires_fresh_tap(&body.action) && w.auth.is_verified(&session) {
        let grant = w.auth.grant(&session, &body.action);
        return Ok(Json(serde_json::json!({ "grant": grant })).into_response());
    }
    let summary = describe_action(w, &body.action);
    let (poll, id, code) = w.auth.confirm_handoffs.start(ConfirmPayload {
        action: body.action,
        summary: summary.clone(),
        session,
    });
    Ok(Json(ConfirmStarted {
        poll,
        approve: format!("{}/auth/app/confirm/{id}", w.origin()),
        code,
        summary,
    })
    .into_response())
}

/// `POST /auth/app/confirm/poll`: `{waiting}` until approved, then `{grant}` bound to this session.
pub(crate) async fn confirm_poll(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(body): Json<PollBody>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    let Some(session) = authorised_session(w, &headers) else {
        return Ok(refused(StatusCode::FORBIDDEN, "Sign in again first."));
    };
    match w
        .auth
        .confirm_handoffs
        .poll_if(&body.poll, |p| auth::same_secret(&p.session, &session))
    {
        Polled::Waiting => Ok(Json(serde_json::json!({ "waiting": true })).into_response()),
        Polled::Gone => Ok(refused(
            StatusCode::GONE,
            "That confirmation expired. Try again.",
        )),
        Polled::Approved { payload, .. } => {
            let grant = w.auth.grant(&session, &payload.action);
            Ok(Json(serde_json::json!({ "grant": grant })).into_response())
        }
    }
}

#[derive(Template)]
#[template(path = "app_confirm.html")]
struct ConfirmApprovePage {
    page: Page,
    id: String,
    pending: Option<PendingConfirm>,
    done: bool,
    /// Human-readable configured verification window (e.g. `"24 hours"`), or `None` for Always ask.
    verify_window_label: Option<&'static str>,
}

async fn render_confirm(
    s: &AppState,
    headers: &HeaderMap,
    id: String,
    pending: Option<PendingConfirm>,
    done: bool,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(s)?;
    let frame = s.frame().await?;
    let page = s.page_frame(headers, "/settings", "Confirm action", &frame);
    let verify_window_label = auth::verify_ttl_label(w.auth.verify_ttl_secs());
    render_html(ConfirmApprovePage {
        page,
        id,
        pending,
        done,
        verify_window_label,
    })
}

/// `GET /auth/app/confirm/{id}`: the confirmation page, in the owner's browser.
pub(crate) async fn confirm_page(
    State(s): State<AppState>,
    SignedIn { w }: SignedIn,
    headers: HeaderMap,
    Path(id): Path<String>,
) -> Result<Response, AppError> {
    let pending = w
        .auth
        .confirm_handoffs
        .pending_map(&id, |code, p| PendingConfirm {
            code: code.to_owned(),
            summary: p.summary.clone(),
        });
    render_confirm(&s, &headers, id, pending, false).await
}

/// `POST /auth/app/confirm/{id}`: approves the desktop action with the fresh tap's grant.
pub(crate) async fn confirm_approve(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    owner: Owner<Form<ApproveForm>>,
) -> Result<Response, AppError> {
    owner.require_grant(&headers, &owner.body.0.grant, &confirm_handoff_action(&id))?;
    let approved = owner
        .w
        .auth
        .confirm_handoffs
        .approve_with(&id, (), |p| p.action.clone());
    if let Some(action) = &approved {
        tracing::warn!(action = %action, "desktop app action confirmed");
    }
    render_confirm(&s, &headers, id, None, approved.is_some()).await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_handoff_gives_a_session_once_and_only_to_its_poll_secret() {
        let h = Handoffs::default();
        let (poll, id, code) = h.start("/skills".into());
        assert_eq!(code.len(), 7, "six digits, spaced: {code}");
        assert_eq!(
            h.pending_map(&id, |c, _| c.to_owned()).as_deref(),
            Some(code.as_str())
        );
        assert_eq!(h.poll_if(&poll, |_| true), Polled::Waiting);
        assert_eq!(
            h.poll_if(&id, |_| true),
            Polled::Gone,
            "the approval id isn't the secret"
        );
        assert!(h.approve_with(&id, "key-1".into(), |_| ()).is_some());
        assert!(
            h.approve_with(&id, "key-2".into(), |_| ()).is_none(),
            "approved once"
        );
        assert!(!h.waiting(&id));
        assert_eq!(
            h.poll_if(&poll, |_| true),
            Polled::Approved {
                payload: "/skills".into(),
                approval: "key-1".into(),
            }
        );
        assert_eq!(h.poll_if(&poll, |_| true), Polled::Gone, "used up");
    }

    #[test]
    fn a_confirm_handoff_binds_session_and_consumes_once() {
        let h = ConfirmHandoffs::default();
        let (poll, id, code) = h.start(ConfirmPayload {
            action: "cookies_blocklist".into(),
            summary: "Switch to Blocklist".into(),
            session: "sess-desktop".into(),
        });
        assert_eq!(code.len(), 7, "six digits, spaced: {code}");
        assert!(h.waiting(&id));
        assert!(matches!(
            h.poll_if(&poll, |p| auth::same_secret(&p.session, "sess-desktop")),
            Polled::Waiting
        ));
        assert!(
            matches!(
                h.poll_if(&poll, |p| auth::same_secret(&p.session, "sess-other")),
                Polled::Gone
            ),
            "different session cannot claim the grant"
        );
        assert_eq!(
            h.approve_with(&id, (), |p| p.action.clone()).as_deref(),
            Some("cookies_blocklist"),
            "approved once"
        );
        assert!(
            h.approve_with(&id, (), |p| p.action.clone()).is_none(),
            "cannot approve twice"
        );
        assert!(!h.waiting(&id));
        assert!(matches!(
            h.poll_if(&poll, |p| auth::same_secret(&p.session, "sess-desktop")),
            Polled::Approved { payload, .. } if payload.action == "cookies_blocklist"
        ));
        assert!(
            matches!(
                h.poll_if(&poll, |p| auth::same_secret(&p.session, "sess-desktop")),
                Polled::Gone
            ),
            "used up"
        );
    }

    #[test]
    fn waiting_handoffs_stay_bounded() {
        let h = Handoffs::default();
        let first = h.start("/".into()).0;
        for _ in 0..MAX_WAITING {
            h.start("/".into());
        }
        assert_eq!(
            h.poll_if(&first, |_| true),
            Polled::Gone,
            "the oldest made room"
        );
        assert!(h.0.lock().unwrap().len() <= MAX_WAITING);
    }
}
