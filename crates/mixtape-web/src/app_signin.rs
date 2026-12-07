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
use axum::response::{Html, IntoResponse, Redirect, Response};
use serde::{Deserialize, Serialize};

use crate::auth;
use crate::change::Owner;
use crate::views::Page;
use crate::{AppError, AppState};

const HANDOFF_TTL: Duration = Duration::from_mins(5);
/// At most this many hand-offs wait at once.
const MAX_WAITING: usize = 16;

/// The confirmation action for approving hand-off `id`.
pub(crate) fn confirm_action(id: &str) -> String {
    format!("app_signin:{id}")
}

struct Handoff {
    /// The id in the approval link.
    id: String,
    /// What the app shows and the approval page repeats.
    code: String,
    next: String,
    expires: Instant,
    /// The passkey that approved it, once approved.
    approved_by: Option<String>,
}

/// Hand-offs waiting for approval, by the SHA-256 of their poll secret.
#[derive(Default)]
pub struct Handoffs(Mutex<HashMap<String, Handoff>>);

impl std::fmt::Debug for Handoffs {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Handoffs")
    }
}

/// What polling found.
#[derive(Debug, PartialEq, Eq)]
enum Polled {
    Waiting,
    /// Approved by this passkey; the hand-off is used up.
    Approved {
        credential: String,
        next: String,
    },
    Gone,
}

fn hashed(secret: &str) -> String {
    use sha2::{Digest as _, Sha256};
    Sha256::digest(secret.as_bytes())
        .iter()
        .fold(String::with_capacity(64), |mut out, b| {
            use std::fmt::Write as _;
            let _ = write!(out, "{b:02x}");
            out
        })
}

/// Six digits from fresh randomness, shown as `123 456`.
fn new_code() -> String {
    let n = uuid::Uuid::new_v4().as_u128() % 1_000_000;
    format!("{:03} {:03}", n / 1000, n % 1000)
}

impl Handoffs {
    /// Starts one; returns (poll secret, approval id, code).
    fn start(&self, next: String) -> (String, String, String) {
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
                Handoff {
                    id: id.clone(),
                    code: code.clone(),
                    next,
                    expires: now + HANDOFF_TTL,
                    approved_by: None,
                },
            );
        }
        (poll, id, code)
    }

    /// The code of live, unapproved hand-off `id`.
    fn code(&self, id: &str) -> Option<String> {
        let map = self.0.lock().ok()?;
        let now = Instant::now();
        map.values()
            .find(|h| h.id == id && h.expires > now && h.approved_by.is_none())
            .map(|h| h.code.clone())
    }

    /// Whether hand-off `id` is live and waiting, for the confirm tap.
    pub(crate) fn waiting(&self, id: &str) -> bool {
        self.code(id).is_some()
    }

    /// Approves live hand-off `id` with the passkey behind the approving session.
    fn approve(&self, id: &str, credential: &str) -> bool {
        let Ok(mut map) = self.0.lock() else {
            return false;
        };
        let now = Instant::now();
        map.values_mut()
            .find(|h| h.id == id && h.expires > now && h.approved_by.is_none())
            .map(|h| h.approved_by = Some(credential.to_owned()))
            .is_some()
    }

    fn poll(&self, secret: &str) -> Polled {
        let Ok(mut map) = self.0.lock() else {
            return Polled::Gone;
        };
        let key = hashed(secret);
        match map.get(&key) {
            Some(h) if h.expires <= Instant::now() => {
                map.remove(&key);
                Polled::Gone
            }
            Some(h) if h.approved_by.is_none() => Polled::Waiting,
            Some(_) => match map.remove(&key) {
                Some(Handoff {
                    approved_by: Some(credential),
                    next,
                    ..
                }) => Polled::Approved { credential, next },
                _ => Polled::Gone,
            },
            None => Polled::Gone,
        }
    }
}

fn refused(status: StatusCode, message: &str) -> Response {
    (status, Json(serde_json::json!({ "error": message }))).into_response()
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
    if !auth::same_origin(&headers, &w.origin) {
        return Ok(refused(StatusCode::FORBIDDEN, "Wrong origin."));
    }
    match w.auth.handoffs.poll(&body.poll) {
        Polled::Waiting => Ok(Json(serde_json::json!({ "waiting": true })).into_response()),
        Polled::Gone => Ok(refused(
            StatusCode::GONE,
            "That sign-in expired. Try again.",
        )),
        Polled::Approved { credential, next } => {
            // The passkey may have been removed since it approved.
            if !w.signer.keys().iter().any(|k| k.id == credential) {
                return Ok(refused(StatusCode::FORBIDDEN, "That passkey was removed."));
            }
            tracing::warn!("desktop app signed in through the browser");
            let id = w.auth.sign_in(&credential, None);
            let mut res = Json(serde_json::json!({ "next": next })).into_response();
            res.headers_mut()
                .insert(header::SET_COOKIE, auth::set_cookie(&id));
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
    Ok(Html(
        ApprovePage {
            page,
            id,
            code,
            done,
        }
        .render()?,
    )
    .into_response())
}

/// `GET /auth/app/approve/{id}`: the approval page, in the owner's browser.
pub(crate) async fn approve_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    if w.auth.session(&headers).is_none() {
        return Ok(
            Redirect::to(&auth::signin_href(&format!("/auth/app/approve/{id}"))).into_response(),
        );
    }
    let code = w.auth.handoffs.code(&id);
    render(&s, &headers, id, code, false).await
}

#[derive(Deserialize)]
pub(crate) struct ApproveForm {
    #[serde(default)]
    csrf: String,
    /// A fresh tap from an enrolled passkey.
    #[serde(default)]
    grant: String,
}

crate::change::csrf_field!(ApproveForm);

/// `POST /auth/app/approve/{id}`: approves with the fresh tap's grant.
pub(crate) async fn approve(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<ApproveForm>>,
) -> Result<Response, AppError> {
    let Some(session) = w.auth.session_key(&headers) else {
        return Ok(
            Redirect::to(&auth::signin_href(&format!("/auth/app/approve/{id}"))).into_response(),
        );
    };
    let Some(credential) = w.auth.session(&headers).map(|s| s.credential) else {
        return Err(AppError::Bad("Sign in again first.".into()));
    };
    if !w.auth.use_grant(&f.grant, &session, &confirm_action(&id)) {
        return Err(AppError::Bad(
            "That needs a fresh passkey tap. Try again.".into(),
        ));
    }
    let done = w.auth.handoffs.approve(&id, &credential);
    if done {
        tracing::warn!("desktop app sign-in approved");
    }
    render(&s, &headers, id, None, done).await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_handoff_gives_a_session_once_and_only_to_its_poll_secret() {
        let h = Handoffs::default();
        let (poll, id, code) = h.start("/skills".into());
        assert_eq!(code.len(), 7, "six digits, spaced: {code}");
        assert_eq!(h.code(&id).as_deref(), Some(code.as_str()));
        assert_eq!(h.poll(&poll), Polled::Waiting);
        assert_eq!(
            h.poll(&id),
            Polled::Gone,
            "the approval id isn't the secret"
        );
        assert!(h.approve(&id, "key-1"));
        assert!(!h.approve(&id, "key-2"), "approved once");
        assert!(!h.waiting(&id));
        assert_eq!(
            h.poll(&poll),
            Polled::Approved {
                credential: "key-1".into(),
                next: "/skills".into()
            }
        );
        assert_eq!(h.poll(&poll), Polled::Gone, "used up");
    }

    #[test]
    fn waiting_handoffs_stay_bounded() {
        let h = Handoffs::default();
        let first = h.start("/".into()).0;
        for _ in 0..MAX_WAITING {
            h.start("/".into());
        }
        assert_eq!(h.poll(&first), Polled::Gone, "the oldest made room");
        assert!(h.0.lock().unwrap().len() <= MAX_WAITING);
    }
}
