//! Passkey sign-in pages, setup links, enrolment/sign-in ceremonies, and sign-out.

use std::sync::Arc;

use askama::Template;
use axum::Json;
use axum::extract::{Form, Path, Query, State};
use axum::http::{HeaderMap, StatusCode, header};
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_signer::{PublicKeyCredential, RegisterPublicKeyCredential};
use serde::{Deserialize, Serialize};

use super::confirm::CONFIRM_ENROL;
use super::{
    CsrfForm, Writer, csrf_header, forbidden, hours_minutes, too_many_requests, when, writer,
};
use crate::auth::{self, Authority, Flow};
use crate::change::Owner;
use crate::views::Page;
use crate::{AppError, AppState};

#[derive(Template)]
#[template(path = "signin.html")]
struct SignInPage {
    page: Page,
    mode: SignInMode,
    next: String,
    /// The Tailscale login on first run.
    login: String,
    /// How long the first-run window stays open, as "11 h 56 min".
    time_left: String,
    /// The setup link's token.
    token: String,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum SignInMode {
    /// No passkey yet, and the first-run window is open (Tailscale mode only).
    FirstRun,
    /// No passkey yet in standalone passkey-only mode: requires a one-time setup link.
    SetupRequired,
    /// No passkey yet, and the window has closed (Tailscale mode).
    Closed,
    /// A setup link from `mixtape-hub setup`.
    SetupLink,
    /// The usual passkey sign-in.
    SignIn,
}

#[derive(Debug, Default, Deserialize)]
pub struct NextQuery {
    #[serde(default)]
    next: String,
}

pub(crate) async fn signin_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<NextQuery>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let next = auth::safe_next(&q.next);
    if w.auth.session(&headers).is_some() {
        return Ok(Redirect::to(&next).into_response());
    }
    let mode = if w.signer.has_keys() {
        SignInMode::SignIn
    } else if s.passkey_only {
        SignInMode::SetupRequired
    } else if w.first_run_open() {
        SignInMode::FirstRun
    } else {
        SignInMode::Closed
    };
    let title = if mode == SignInMode::SignIn {
        "Sign in"
    } else {
        "Welcome to Mixtape"
    };
    render_signin(&s, &headers, mode, title, next, String::new()).await
}

async fn render_signin(
    s: &AppState,
    headers: &HeaderMap,
    mode: SignInMode,
    title: &str,
    next: String,
    token: String,
) -> Result<Response, AppError> {
    let w = writer(s)?;
    let page = if s.passkey_only && w.auth.session(headers).is_none() {
        // Fail-closed: never read the store or expose hub name, nav flags, projects,
        // machines, or problem counts before the owner authenticates.
        Page {
            title: title.to_owned(),
            section: "/signin",
            can_sign_in: true,
            passkey_only: true,
            ..Page::default()
        }
    } else {
        let frame = s.frame().await?;
        s.page_frame(headers, "/signin", title, &frame)
    };
    Ok(Html(
        SignInPage {
            page,
            mode,
            next,
            login: if s.passkey_only {
                String::new()
            } else {
                login(headers)
            },
            time_left: hours_minutes(w.first_run_minutes_left()),
            token,
        }
        .render()?,
    )
    .into_response())
}

/// A setup link from `mixtape-hub setup`: one passkey, no sign-in needed.
pub(crate) async fn setup_link(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(token): Path<String>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if !w
        .auth
        .limits
        .allow("setup_link", auth::LIMIT_SETUP_LINK, auth::RATE_WINDOW)
    {
        return Ok(too_many_requests());
    }
    if !mixtape_signer::setup::is_valid(&w.state_dir, &token) {
        return Ok((
            StatusCode::NOT_FOUND,
            "This setup link has expired or was already used. On the hub, run: mxtp hub setup\n",
        )
            .into_response());
    }
    render_signin(
        &s,
        &headers,
        SignInMode::SetupLink,
        "Add a passkey",
        "/settings".into(),
        token,
    )
    .await
}

#[derive(Deserialize)]
pub struct EnrolStart {
    #[serde(default)]
    name: String,
    /// A setup link's token, when enrolling through one.
    #[serde(default)]
    token: String,
    /// A fresh tap from an enrolled passkey, when adding another while signed in.
    #[serde(default)]
    grant: String,
}

#[derive(Serialize)]
pub(super) struct Started<T: Serialize> {
    pub(super) flow: String,
    pub(super) options: T,
}

pub(crate) async fn enrol_start(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(req): Json<EnrolStart>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.auth.session(&headers).is_none()
        && !w
            .auth
            .limits
            .allow("enrol_start", auth::LIMIT_ENROL_START, auth::RATE_WINDOW)
    {
        return Ok(too_many_requests());
    }
    if !auth::same_origin(&headers, &w.origin) {
        return Ok(forbidden("Wrong origin.\n"));
    }
    let token = Some(req.token).filter(|t| !t.is_empty());
    let (added_by, authority) = if let Some(t) = token {
        // A setup link from `mixtape-hub setup`: whoever ran it controls the hub.
        if !mixtape_signer::setup::is_valid(&w.state_dir, &t) {
            return Ok(forbidden(
                "This setup link has expired or was already used. Run mxtp hub setup for a new one.\n",
            ));
        }
        ("setup link".to_owned(), Authority::SetupLink(t))
    } else if w.signer.has_keys() {
        // Adding another passkey needs a session, its token, and a fresh tap from a
        // passkey already enrolled.
        let csrf = csrf_header(&headers);
        let Some(session) = w
            .authorised(&headers, csrf)
            .then(|| w.auth.session_key(&headers))
            .flatten()
        else {
            return Ok(forbidden("Sign in to add another passkey.\n"));
        };
        if !w.auth.use_grant(&req.grant, &session, CONFIRM_ENROL) {
            return Ok(forbidden(
                "Confirm with a passkey you already have, then add the new one.\n",
            ));
        }
        ("signed in".to_owned(), Authority::Session(session))
    } else if !s.passkey_only && w.first_run_open() {
        // First run: Tailscale already told us who this is (the login check ran first).
        (login(&headers), Authority::FirstRun)
    } else if s.passkey_only {
        return Ok(forbidden(
            "A one-time setup link is required to register your first passkey. On the hub, run mxtp hub setup for a link.\n",
        ));
    } else {
        return Ok(forbidden(
            "The first-run window has closed. On the hub, run mxtp hub setup for a link.\n",
        ));
    };
    let (options, state) = w
        .signer
        .start_enrol()
        .map_err(|e| AppError::Bad(e.to_string()))?;
    let flow = w.auth.start_flow(Flow::Enrol {
        state: Box::new(state),
        name: req.name,
        added_by,
        authority,
    });
    Ok(Json(Started { flow, options }).into_response())
}

/// The Tailscale login `tailscale serve` put on this request. Handlers run only after
/// `require_login` has checked that tailscaled made the connection.
fn login(headers: &HeaderMap) -> String {
    headers
        .get(mixtape_tailscale::LOGIN_HEADER)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("unknown login")
        .chars()
        .filter(|c| !c.is_control())
        .take(120)
        .collect()
}

#[derive(Deserialize)]
pub struct EnrolFinish {
    flow: String,
    credential: RegisterPublicKeyCredential,
}

#[derive(Serialize)]
struct Done {
    next: String,
}

#[derive(Serialize)]
struct Enrolled {
    next: String,
    /// The page should run the sign-in tap at once, which turns on background sync.
    verify: bool,
}

pub(crate) async fn enrol_finish(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(req): Json<EnrolFinish>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.auth.session(&headers).is_none()
        && !w
            .auth
            .limits
            .allow("enrol_finish", auth::LIMIT_ENROL_FINISH, auth::RATE_WINDOW)
    {
        return Ok(too_many_requests());
    }
    if !auth::same_origin(&headers, &w.origin) {
        return Ok(forbidden("Wrong origin.\n"));
    }
    let Some(Flow::Enrol {
        state,
        name,
        added_by,
        authority,
    }) = w.auth.take_flow(&req.flow)
    else {
        return Ok(forbidden("That passkey request expired. Try again.\n"));
    };
    // Finish only under the authority the enrolment started with, checked again now.
    let still_allowed = match &authority {
        // First run is claimed once: no passkey may exist yet (Tailscale mode only).
        Authority::FirstRun => !s.passkey_only && w.first_run_open(),
        // A link is used once.
        Authority::SetupLink(t) => mixtape_signer::setup::redeem(&w.state_dir, t)
            .map_err(|e| AppError::Bad(e.to_string()))?,
        // The same live session that started it.
        Authority::Session(session) => {
            w.auth.session_key(&headers).as_deref() == Some(session.as_str())
        }
    };
    if !still_allowed {
        return Ok(forbidden(
            "This setup has already been used or has expired.\n",
        ));
    }
    let key = match w
        .signer
        .finish_enrol(&req.credential, &state, &name, &added_by)
    {
        Ok(key) => key,
        Err(e @ mixtape_signer::SignerError::CantSign) => {
            return Ok((StatusCode::BAD_REQUEST, format!("{e}\n")).into_response());
        }
        Err(e) => return Err(AppError::Bad(e.to_string())),
    };
    tracing::warn!("passkey \"{}\" enrolled ({added_by})", key.name);
    s.ui_events.bump();
    // A new owner (first run, or a setup link) checks the passkey once more right away:
    // that tap signs in and turns on background sync for good (decision 0108).
    let verify = !matches!(authority, Authority::Session(_))
        && w.delegation.wants_activation(crate::clients::now());
    let mut res = Json(Enrolled {
        next: "/settings".into(),
        verify,
    })
    .into_response();
    match &authority {
        Authority::Session(session) => {
            w.auth.mark_verified(session);
        }
        Authority::FirstRun | Authority::SetupLink(_) => {
            let id = w.auth.sign_in(&key.id, None);
            res.headers_mut()
                .insert(header::SET_COOKIE, w.auth.set_cookie(&id));
        }
    }
    Ok(res)
}

pub(crate) async fn signin_start(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(q): Json<NextQuery>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if !w
        .auth
        .limits
        .allow("signin_start", auth::LIMIT_SIGNIN_START, auth::RATE_WINDOW)
    {
        return Ok(too_many_requests());
    }
    if !auth::same_origin(&headers, &w.origin) {
        return Ok(forbidden("Wrong origin.\n"));
    }
    let next = auth::safe_next(&q.next);
    let keys = w.signer.owner_keys();
    // Background sync isn't on (and the owner didn't pause it): this one tap also signs
    // the delegation that turns it on for good (decision 0108).
    if !keys.is_empty() && w.delegation.wants_activation(crate::clients::now()) {
        let bind = auth::token();
        let (pending, digest, _) = w
            .delegation
            .start_signin_ceremony(w.origin(), bind.clone(), crate::clients::now(), None)
            .map_err(AppError::Bad)?;
        let options = serde_json::json!({
            "publicKey": {
                "challenge": mixtape_signer::b64url(&digest),
                "rpId": crate::distribute::rp_id(w),
                "allowCredentials": crate::delegation::allowed(keys),
                "userVerification": "required",
                "timeout": 120_000,
            }
        });
        let flow = w.auth.start_flow(Flow::SignInSync {
            pending,
            bind,
            next,
        });
        return Ok(Json(Started { flow, options }).into_response());
    }
    let Some((options, state)) = w
        .signer
        .start_sign_in()
        .map_err(|e| AppError::Bad(e.to_string()))?
    else {
        return Ok(forbidden("No passkey yet. Add one with the setup code.\n"));
    };
    let flow = w.auth.start_flow(Flow::SignIn {
        state: Box::new(state),
        next,
    });
    Ok(Json(Started { flow, options }).into_response())
}

#[derive(Deserialize)]
pub struct SignInFinish {
    pub(super) flow: String,
    pub(super) credential: PublicKeyCredential,
}

pub(crate) async fn signin_finish(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(req): Json<SignInFinish>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if !w.auth.limits.allow(
        "signin_finish",
        auth::LIMIT_SIGNIN_FINISH,
        auth::RATE_WINDOW,
    ) {
        return Ok(too_many_requests());
    }
    if !auth::same_origin(&headers, &w.origin) {
        return Ok(forbidden("Wrong origin.\n"));
    }
    let (key, next) = match w.auth.take_flow(&req.flow) {
        Some(Flow::SignIn { state, next }) => {
            let Ok(key) = w.signer.finish_sign_in(&req.credential, &state) else {
                return Ok(forbidden("That passkey didn't check out.\n"));
            };
            (key, next)
        }
        Some(Flow::SignInSync {
            pending,
            bind,
            next,
        }) => match sign_in_with_sync(&s, w, &pending, &bind, &req.credential).await {
            Ok(key) => (key, next),
            Err(refused) => return Ok(*refused),
        },
        _ => return Ok(forbidden("That sign-in expired. Try again.\n")),
    };
    let notice = w
        .signer
        .take_new_keys(&key.id)
        .map_err(|e| AppError::Bad(e.to_string()))?
        .iter()
        .map(|k| format!("A passkey was added: {}, {}.", k.name, when(k.added)))
        .collect::<Vec<_>>()
        .join(" ");
    let id = w
        .auth
        .sign_in(&key.id, Some(notice).filter(|n| !n.is_empty()));
    let mut res = Json(Done { next }).into_response();
    res.headers_mut()
        .insert(header::SET_COOKIE, w.auth.set_cookie(&id));
    Ok(res)
}

/// The sign-in tap that also signs the background sync delegation: checks the assertion
/// with `mixtape-verify` exactly as a machine checks a delegation (one of the owner's keys,
/// this hub's origin and relying party, user present and verified, over the delegation's
/// fresh single-use challenge), then turns background sync on and sends what waits.
///
/// For a brand-new hub with no update stored yet (`w.releases.latest().is_none()`), Update #1
/// is awaited inline before returning so an immediate `mxtp run` never races into
/// `Fetched::Nothing`; subsequent auto-releases run in the background as before.
/// A delegation that checked out but couldn't be saved doesn't stop the sign-in: Home then
/// offers the check again.
async fn sign_in_with_sync(
    s: &AppState,
    w: &Arc<Writer>,
    pending: &str,
    bind: &str,
    credential: &PublicKeyCredential,
) -> Result<mixtape_signer::KeyInfo, Box<Response>> {
    let signature = mixtape_core::release::Signature {
        credential_id: mixtape_signer::b64url(&credential.raw_id),
        authenticator_data: mixtape_signer::b64url(&credential.response.authenticator_data),
        client_data_json: mixtape_signer::b64url(&credential.response.client_data_json),
        signature: mixtape_signer::b64url(&credential.response.signature),
    };
    let credential_id = signature.credential_id.clone();
    let now = crate::clients::now();
    match w
        .delegation
        .finish_ceremony(pending, bind, signature, w.origin(), &w.signer, now, false)
    {
        Ok(crate::delegation::Activated::On { .. }) => {
            s.ui_events.bump();
            if w.releases.latest().is_none() {
                crate::distribute::try_auto_release(s).await;
            } else {
                let state = s.clone();
                tokio::spawn(async move {
                    crate::distribute::try_auto_release(&state).await;
                });
            }
        }
        Ok(crate::delegation::Activated::StillPaused) => {}
        Err(crate::delegation::Finish::Expired) => {
            return Err(Box::new(forbidden("That sign-in expired. Try again.\n")));
        }
        Err(crate::delegation::Finish::Refused) => {
            return Err(Box::new(forbidden("That passkey didn't check out.\n")));
        }
        Err(crate::delegation::Finish::Failed(e)) => {
            tracing::error!("signed in, but background sync couldn't be turned on: {e}");
        }
    }
    // `finish_ceremony` recorded the key's counter and last use once it checked out.
    w.signer
        .keys()
        .into_iter()
        .find(|k| k.id == credential_id)
        .ok_or_else(|| Box::new(forbidden("That passkey didn't check out.\n")))
}

pub(crate) async fn signout(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { w, .. }: Owner<Form<CsrfForm>>,
) -> Result<Response, AppError> {
    w.auth.sign_out(&headers);
    let to = if s.passkey_only { "/signin" } else { "/" };
    let mut res = Redirect::to(to).into_response();
    res.headers_mut()
        .insert(header::SET_COOKIE, w.auth.clear_cookie());
    Ok(res)
}

/// Ends every session, this one included: each browser signs in again with a passkey.
pub(crate) async fn signout_everywhere(
    State(s): State<AppState>,
    Owner { w, .. }: Owner<Form<CsrfForm>>,
) -> Result<Response, AppError> {
    let ended = w.auth.end_all();
    s.ui_events.bump();
    tracing::warn!("signed out everywhere ({ended} sessions)");
    let mut res = Redirect::to("/signin?next=/settings").into_response();
    res.headers_mut()
        .insert(header::SET_COOKIE, w.auth.clear_cookie());
    Ok(res)
}
