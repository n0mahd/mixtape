//! Phase 2: passkey sign-in, settings, and editing skills, memory and instructions.
//!
//! Every save is one git commit of one file (strategy: nothing is lost). Writes need a
//! passkey session, its CSRF token and a same-origin request.

use std::path::PathBuf;
use std::sync::{Arc, Mutex};

use askama::Template;
use axum::Json;
use axum::extract::{Form, Path, Query, State};
use axum::http::{HeaderMap, StatusCode, header};
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_core::catalog::SkillHome;
use mixtape_core::catalog::edit::{EditTarget, RepoKind};
use mixtape_core::kernel::{Scope, Slug};
use mixtape_fs::edit::{EditError, Located};
use mixtape_signer::{PublicKeyCredential, RegisterPublicKeyCredential, Signer};
use serde::{Deserialize, Serialize};

use crate::auth::{self, Auth, Authority, Flow};
use crate::change::{Apply, ChangeError, Owner, RepoChange};
use crate::views::Page;
use crate::{AppError, AppState};

/// The owner's settings, kept in the hub's state folder. Files from before decision 0108
/// also hold `send_on_save` and `delegation_ttl`, which are read past: every save syncs
/// in the background, and background sync lasts until Pause sync.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Settings {
    /// Push project repos after each saved edit. Knowledge is pushed by sending; the public
    /// skills repo never is.
    #[serde(default)]
    pub push_after_save: bool,
    /// Cookie sync (decision 0110). Turning it on takes a passkey tap; off, never.
    #[serde(default)]
    pub cookies: bool,
    /// Show the Subagents section in the hub nav and Home tiles (opt-in, default off).
    #[serde(default)]
    pub subagents: bool,
}

/// Everything writes need. Absent when the hub has no public address configured, in
/// which case Mixtape stays read-only.
pub struct Writer {
    pub signer: Signer,
    pub auth: Auth,
    /// The hub's own origin, such as `https://hub.example.ts.net:7443`.
    pub origin: String,
    settings: crate::json_store::JsonStore<Settings>,
    /// One save (or push before sending) at a time: git can't take two at once.
    pub(crate) git: Mutex<()>,
    /// Passkeys, setup links and settings.
    pub state_dir: PathBuf,
    started: std::time::Instant,
    /// How long after start the first passkey can be made without a setup link.
    first_run: std::time::Duration,
    /// Paired machines and their clients' tokens.
    pub clients: crate::clients::Clients,
    /// Tracked machine names (seeded from `hub.toml`, editable via UI and CLI).
    pub machines: crate::clients::Machines,
    /// Passkey-issued tokens for the remote CLI (`mxtp machines ...`).
    pub tokens: crate::tokens::CliTokens,
    /// OAuth 2.1 clients, auth codes, and hashed tokens for Remote MCP (`/mcp`).
    pub oauth: crate::mcp_oauth::OAuthStore,
    /// What paired machines asked to bring into Mixtape, kept out of git until decided.
    pub proposals: crate::proposals::Proposals,
    /// Recent background dreaming runs reported by paired machines.
    pub dream_runs: crate::dream::DreamRuns,
    /// Owner-only, SHA-256-pinned content scanner flag dismissals (`flag-acks.json`).
    pub flag_acks: crate::flag_acks::FlagAcks,
    /// Sent updates (signed releases).
    pub releases: crate::release::Store,
    /// Wakes paired machines' `mxtp wake` when an update is stored, and ends the
    /// stream of a machine that is unpaired (`events`).
    pub wake: crate::events::Wake,
    /// Routine background sync delegation, for the lifetime the owner chose.
    pub delegation: crate::delegation::DelegationStore,
    /// Updates built and waiting for the owner's signature, by id.
    pub pending: Mutex<std::collections::HashMap<String, crate::distribute::Pending>>,
    /// The update this hub last stored and what else it changed, for the notice after.
    pub(crate) last_sent: Mutex<Option<(u64, crate::review::Others)>>,
    /// A CLI token just created, by session key, waiting to be shown once. Memory only:
    /// it holds the raw token, and is dropped unshown after [`NEW_TOKEN_TTL`].
    new_tokens: Mutex<std::collections::HashMap<String, NewToken>>,
    /// Repos opened once, by the folder asked for, so a save doesn't look each up again.
    repos: Mutex<std::collections::HashMap<PathBuf, mixtape_git::Repo>>,
    /// Background sync: the delegated update that follows routine saves, coalesced and
    /// pushed off the request ([`crate::distribute::worker`]).
    pub(crate) sync: crate::distribute::worker::Worker,
    /// Verified tree packs machines fetched, kept for the next (`trees`).
    pub(crate) packs: crate::trees::PackCache,
}

impl std::fmt::Debug for Writer {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Writer")
            .field("origin", &self.origin)
            .finish_non_exhaustive()
    }
}

impl Writer {
    /// Opens the passkey store and settings in `state_dir` for a hub served at `public_url`.
    /// While no passkey exists, the first one can be made without a setup link for
    /// `first_run` after start, by an allowed Tailscale login.
    ///
    /// # Errors
    /// If the address isn't a usable https origin or the state can't be read.
    pub fn open(
        public_url: &str,
        state_dir: &std::path::Path,
        first_run: std::time::Duration,
    ) -> Result<Self, String> {
        let url = mixtape_signer::Url::parse(public_url).map_err(|e| e.to_string())?;
        // Browsers and WebAuthn allow passkeys on https, or on plain http for localhost
        // (IP addresses like 127.0.0.1 are not valid WebAuthn RP IDs).
        if url.host_str().is_some_and(|h| {
            h.trim_matches(['[', ']'])
                .parse::<std::net::IpAddr>()
                .is_ok()
        }) {
            return Err(
                "public_url must use a domain name, not an IP address (WebAuthn passkeys require a domain; use http://localhost:<port> for local testing)"
                    .to_owned(),
            );
        }
        let local = url.scheme() == "http" && url.host_str() == Some("localhost");
        if url.scheme() != "https" && !local {
            return Err(
                "public_url must be https (or http://localhost:<port> for local testing)"
                    .to_owned(),
            );
        }
        let signer = Signer::open(&url, state_dir).map_err(|e| e.to_string())?;
        let settings = crate::json_store::JsonStore::open(crate::json_store::JsonFile::new(
            state_dir.join("settings.json"),
        ));
        let wake = crate::events::Wake::new();
        let origin = url.origin().ascii_serialization();
        let auth = Auth::open(state_dir).with_secure_cookie(!auth::is_local_http_origin(&origin));
        Ok(Self {
            signer,
            auth,
            origin,
            settings,
            git: Mutex::new(()),
            state_dir: state_dir.to_path_buf(),
            started: std::time::Instant::now(),
            first_run,
            clients: crate::clients::Clients::open(state_dir).waking(wake.clone()),
            machines: crate::clients::Machines::open(state_dir),
            tokens: crate::tokens::CliTokens::open(state_dir),
            oauth: crate::mcp_oauth::OAuthStore::open(state_dir),
            proposals: crate::proposals::Proposals::open(state_dir),
            dream_runs: crate::dream::DreamRuns::open(state_dir),
            flag_acks: crate::flag_acks::FlagAcks::open(state_dir),
            releases: crate::release::Store::new(state_dir).waking(wake.clone()),
            wake,
            delegation: crate::delegation::DelegationStore::open(state_dir),
            pending: Mutex::new(std::collections::HashMap::new()),
            last_sent: Mutex::new(None),
            new_tokens: Mutex::new(std::collections::HashMap::new()),
            repos: Mutex::new(std::collections::HashMap::new()),
            sync: crate::distribute::worker::Worker::default(),
            packs: crate::trees::PackCache::default(),
        })
    }

    /// The repo whose top folder is `root`, opened the first time it is asked for. Only a
    /// repo that opened is kept, so a folder that becomes one later is found then.
    ///
    /// # Errors
    /// `root` isn't the top folder of a repo.
    pub(crate) fn repo(&self, root: &std::path::Path) -> Result<mixtape_git::Repo, String> {
        if let Some(repo) = self.repos.lock().ok().and_then(|m| m.get(root).cloned()) {
            return Ok(repo);
        }
        let repo = mixtape_git::Repo::open(root).map_err(|e| e.to_string())?;
        if let Ok(mut map) = self.repos.lock() {
            map.insert(root.to_path_buf(), repo.clone());
        }
        Ok(repo)
    }

    /// The public address, for links printed elsewhere.
    #[must_use]
    pub fn origin(&self) -> &str {
        &self.origin
    }

    /// Whether the first passkey can still be made without a setup link.
    #[must_use]
    pub fn first_run_open(&self) -> bool {
        !self.signer.has_keys() && self.started.elapsed() < self.first_run
    }

    /// Whole minutes left in the first-run window, rounded up.
    fn first_run_minutes_left(&self) -> u64 {
        self.first_run
            .saturating_sub(self.started.elapsed())
            .as_secs()
            .div_ceil(60)
    }

    pub(crate) fn settings(&self) -> Settings {
        self.settings.get()
    }

    pub(crate) fn save_settings(&self, new: Settings) -> Result<(), String> {
        self.settings.write(new)
    }

    /// A fresh signed-in session for the crate's HTTP tests, as `(cookie header, CSRF
    /// token)`. Only with the `testing` feature, which the hub binary never enables.
    #[cfg(feature = "testing")]
    #[doc(hidden)]
    #[must_use]
    pub fn test_session(&self) -> (String, String) {
        let token = self.auth.sign_in("test-key", None);
        let cookie = format!("{}={token}", self.auth.cookie_name());
        let mut h = HeaderMap::new();
        if let Ok(v) = cookie.parse() {
            h.insert(axum::http::header::COOKIE, v);
        }
        let csrf = self.auth.session(&h).map_or_else(String::new, |s| s.csrf);
        (cookie, csrf)
    }

    /// A fresh tap's grant for `action`, for the session `cookie` (as [`Self::test_session`]
    /// gave it), as `/auth/confirm/finish` would answer it. Only with the `testing`
    /// feature, which the hub binary never enables.
    #[cfg(feature = "testing")]
    #[doc(hidden)]
    #[must_use]
    pub fn test_grant(&self, cookie: &str, action: &str) -> String {
        let mut h = HeaderMap::new();
        if let Ok(v) = cookie.parse() {
            h.insert(axum::http::header::COOKIE, v);
        }
        self.auth
            .session_key(&h)
            .map_or_else(String::new, |s| self.auth.grant(&s, action))
    }

    /// Marks the session `cookie` as recently passkey-verified (24-hour `verified_until`
    /// window), as `/auth/confirm/finish` does. Only with the `testing` feature.
    #[cfg(feature = "testing")]
    #[doc(hidden)]
    pub fn test_verify_session(&self, cookie: &str) {
        let mut h = HeaderMap::new();
        if let Ok(v) = cookie.parse() {
            h.insert(axum::http::header::COOKIE, v);
        }
        if let Some(s) = self.auth.session_key(&h) {
            self.auth.mark_verified(&s);
        }
    }

    /// The live session's id: its CSRF secret, which ceremonies and built updates are
    /// bound to.
    pub(crate) fn session_id(&self, headers: &HeaderMap) -> Option<String> {
        self.auth.session(headers).map(|s| s.csrf)
    }

    /// The live session, if this is a same-origin request carrying the session's token.
    pub(crate) fn authorised(&self, headers: &HeaderMap, csrf: &str) -> bool {
        auth::same_origin(headers, &self.origin)
            && self
                .auth
                .session(headers)
                .is_some_and(|s| auth::csrf_matches(&s.csrf, csrf))
    }
}

/// Adds sign-in state to a page's frame.
pub(crate) fn decorate(page: &mut Page, state: &AppState, headers: &HeaderMap) {
    if let Some(w) = &state.writer {
        page.can_sign_in = true;
        if let Some(s) = w.auth.session(headers) {
            page.signed_in = true;
            if headers.get(crate::ui_events::ALLOW_LIVE_REFRESH).is_some()
                && headers.get(crate::fragments::INTERNAL).is_none()
            {
                page.ui_gen = Some(state.ui_events.current());
            }
            // Masked afresh for this answer (`auth::mask_csrf`).
            page.csrf = auth::mask_csrf(&s.csrf);
            // The hub drawing a page for a save's fragments leaves the notice for the
            // owner's next real page.
            if headers.get(crate::fragments::INTERNAL).is_none() {
                page.notice = w.auth.take_notice(headers).unwrap_or_default();
            }
            if !w.signer.owner_keys().is_empty() {
                page.sync = Some(crate::delegation::SyncState::of(w, crate::clients::now()));
            }
        }
    }
}

pub(crate) fn writer(state: &AppState) -> Result<&Arc<Writer>, AppError> {
    state.writer.as_ref().ok_or(AppError::NotFound)
}

pub(crate) fn forbidden(msg: &'static str) -> Response {
    (StatusCode::FORBIDDEN, msg).into_response()
}

pub(crate) fn too_many_requests() -> Response {
    (
        StatusCode::TOO_MANY_REQUESTS,
        [(header::RETRY_AFTER, "60")],
        "Too many requests. Wait a minute and try again.\n",
    )
        .into_response()
}

// ---------------------------------------------------------------- sign-in pages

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
struct Started<T: Serialize> {
    flow: String,
    options: T,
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

/// The CSRF token a page's script sends in its header.
pub(crate) fn csrf_header(headers: &HeaderMap) -> &str {
    headers
        .get("x-mixtape-csrf")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default()
}

/// Actions that need a fresh tap from an enrolled passkey, on top of a session.
const CONFIRM_ENROL: &str = "enrol";
const CONFIRM_CREATE_TOKEN: &str = "create_token";
pub(crate) const CONFIRM_PASSKEY_WINDOW: &str = "settings:passkey-window";
fn confirm_remove_key(id: &str) -> String {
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
                    .is_some_and(|p| p.proposal.kind == mixtape_core::proposal::Kind::Hook)
            })
        || s.gateway.as_ref().is_some_and(|gw| {
            gw.tokens
                .list()
                .iter()
                .any(|r| r.active() && action == crate::gateway::confirm_revoke(&r.client))
        })
}

/// Signing a brand-new unauthenticated desktop app into the hub always requires a fresh
/// browser passkey tap, even when the browser session is already unlocked.
fn requires_fresh_tap(action: &str) -> bool {
    action.starts_with("app_signin:")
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
    let known = known_confirm_action(&s, w, &req.action)
        || req
            .action
            .strip_prefix("app_signin:")
            .is_some_and(|id| w.auth.handoffs.waiting(id))
        || req
            .action
            .strip_prefix("app_confirm:")
            .is_some_and(|id| w.auth.confirm_handoffs.waiting(id));
    if !known {
        return Err(AppError::Bad(
            "That confirmation expired or was already used. Start the action again.".into(),
        ));
    }
    if !requires_fresh_tap(&req.action) && w.auth.is_verified(&session) {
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
    flow: String,
    credential: PublicKeyCredential,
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

pub(crate) use crate::change::CsrfOnly as CsrfForm;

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

// ---------------------------------------------------------------- settings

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

struct NewToken {
    name: String,
    /// `mxtp login <origin>`: it asks for the token without echoing it, so the token
    /// stays out of shell history and the process list.
    command: String,
    token: String,
    made: std::time::Instant,
}

/// How long a created CLI token waits in memory to be shown once. Past it, the owner
/// revokes it and makes another.
const NEW_TOKEN_TTL: std::time::Duration = std::time::Duration::from_mins(5);

impl NewToken {
    fn fresh(&self) -> bool {
        self.made.elapsed() < NEW_TOKEN_TTL
    }
}

/// Days since the epoch to a civil date (Howard Hinnant's algorithm).
fn civil(secs: u64) -> (i64, i64, i64) {
    let days = i64::try_from(secs / 86_400).unwrap_or(0);
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = yoe + era * 400 + i64::from(m <= 2);
    (y, m, d)
}

/// A moment such as "2026-11-27 14:05 UTC".
pub(crate) fn when(secs: u64) -> String {
    format!(
        "{} {:02}:{:02} UTC",
        day(secs),
        secs % 86_400 / 3600,
        secs % 3600 / 60
    )
}

pub(crate) fn day(secs: u64) -> String {
    let (y, m, d) = civil(secs);
    format!("{y}-{m:02}-{d:02}")
}

/// A short date such as "27 Nov".
pub(crate) fn day_month(secs: u64) -> String {
    const MONTHS: [&str; 12] = [
        "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
    ];
    let (_, m, d) = civil(secs);
    let month = usize::try_from(m - 1).map_or("", |i| MONTHS.get(i).copied().unwrap_or(""));
    format!("{d} {month}")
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
    let new_token = w.auth.session_key(&headers).and_then(|k| {
        w.new_tokens.lock().ok().and_then(|mut pending| {
            pending.retain(|_, t| t.fresh());
            pending.remove(&k)
        })
    });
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
    let frame = s.frame().await?;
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
            .is_some_and(super::delegation::SyncView::offers_send);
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
            if let Ok(mut pending) = w.new_tokens.lock() {
                pending.retain(|_, t| t.fresh());
                pending.insert(session, new);
            }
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

// ---------------------------------------------------------------- editing

#[derive(Template)]
#[template(path = "edit.html")]
pub(crate) struct EditPage {
    pub(crate) page: Page,
    pub(crate) shown: String,
    pub(crate) text: String,
    pub(crate) base: String,
    pub(crate) back: String,
    pub(crate) error: String,
    pub(crate) note: String,
    /// Saving also sends the change (the page's script asks for the passkey).
    pub(crate) send_on_save: bool,
    /// Whether to offer the Edit / Preview toggle for rendered markdown.
    pub(crate) preview: bool,
}

/// Where an edit's form lives and where to go after saving.
struct Item {
    target: EditTarget,
    title: String,
    section: &'static str,
    view: String,
    edit: String,
    label: String,
}

fn skill_item(home: &str, name: &str, snap_projects: &[Slug]) -> Option<Item> {
    let slug = Slug::new(name).ok()?;
    let home_kind = match home {
        "private" => SkillHome::Private,
        "public" => SkillHome::Public,
        p => SkillHome::Project(snap_projects.iter().find(|s| s.as_str() == p)?.clone()),
    };
    Some(Item {
        target: EditTarget::Skill {
            home: home_kind,
            name: slug,
        },
        title: name.to_owned(),
        section: "/skills",
        view: format!("/skills/{home}/{name}"),
        edit: format!("/skills/{home}/{name}/edit"),
        label: format!("skill {name}"),
    })
}

/// A store memory note (global or project-scoped), found by name and scope in the catalog.
fn memory_item(
    catalog: &mixtape_core::catalog::Catalog,
    name: &str,
    scope_raw: &str,
) -> Option<Item> {
    let page = catalog.memory.iter().find(|m| {
        if !m.in_store() || m.name != name || !crate::memory_ops::validate_memory_rel(&m.file) {
            return false;
        }
        if scope_raw.is_empty() || scope_raw == "global" {
            m.scope == Scope::Global
        } else {
            matches!(&m.scope, Scope::Project(p) if p.as_str() == scope_raw)
        }
    })?;
    let name_pct = crate::library::pct(name);
    let (view, edit) = match &page.scope {
        Scope::Global => (
            format!("/memory/{name_pct}"),
            format!("/memory/{name_pct}/edit"),
        ),
        Scope::Project(p) => (
            format!("/memory/{name_pct}?scope={p}"),
            format!("/memory/{name_pct}/edit?scope={p}"),
        ),
    };
    Some(Item {
        target: EditTarget::Memory {
            name: name.to_owned(),
            file: page.file.clone(),
        },
        title: name.to_owned(),
        section: "/memory",
        view,
        edit,
        label: format!("memory {name}"),
    })
}

fn instruction_item(scope: &str, file: &str, projects: &[Slug]) -> Option<Item> {
    let scope_v = if scope == "global" {
        Scope::Global
    } else {
        Scope::Project(projects.iter().find(|s| s.as_str() == scope)?.clone())
    };
    Some(Item {
        target: EditTarget::Instructions {
            scope: scope_v,
            file: file.to_owned(),
        },
        title: if scope == "global" {
            format!("Global {file}")
        } else {
            format!("{scope} · {file}")
        },
        section: "/instructions",
        view: format!("/instructions/{scope}/{file}"),
        edit: format!("/instructions/{scope}/{file}/edit"),
        label: format!(
            "{} {file}",
            if scope == "global" { "global" } else { scope }
        ),
    })
}

fn projects(s: &AppState) -> Vec<Slug> {
    s.sources.projects.iter().map(|p| p.name.clone()).collect()
}

pub(crate) fn note_for(kind: &RepoKind, settings: &Settings) -> String {
    match kind {
        RepoKind::PublicSkills => "Saving commits to the public skills repo. Mixtape never pushes it: check it for private details, then push by hand.".to_owned(),
        RepoKind::Project(p) => format!("Saving commits to {p}'s main branch{}.", if kind.may_push(settings.push_after_save) { " and pushes it, which may deploy it" } else { "" }),
        RepoKind::Knowledge => "Saving commits to the knowledge repo and syncs it to your machines.".to_owned(),
    }
}

async fn show_edit(s: &AppState, headers: &HeaderMap, item: Item) -> Result<Response, AppError> {
    let w = writer(s)?;
    if w.auth.session(headers).is_none() {
        return Ok(Redirect::to(&auth::signin_href(&item.edit)).into_response());
    }
    let sources = Arc::clone(&s.sources);
    let target = item.target.clone();
    let loaded = tokio::task::spawn_blocking(move || {
        let located = mixtape_fs::edit::locate(&sources, &target).ok_or(EditError::NotFound)?;
        let text = mixtape_fs::edit::read_raw(&located)?;
        Ok::<_, EditError>((located, text))
    })
    .await
    .map_err(|_| AppError::Internal)?;
    let (located, text) = match loaded {
        Ok(v) => v,
        Err(EditError::NotFound) => return Err(AppError::NotFound),
        Err(e) => return Err(AppError::Bad(e.to_string())),
    };
    render_edit(
        s,
        headers,
        &item,
        &located,
        &text,
        &mixtape_fs::edit::content_hash(&text),
        String::new(),
    )
    .await
}

async fn render_edit(
    s: &AppState,
    headers: &HeaderMap,
    item: &Item,
    located: &Located,
    text: &str,
    base: &str,
    error: String,
) -> Result<Response, AppError> {
    let w = writer(s)?;
    let frame = s.frame().await?;
    let page = s.page_frame(
        headers,
        item.section,
        format!("Edit {}", item.title),
        &frame,
    );
    let settings = w.settings();
    let note = note_for(&located.kind, &settings);
    let send_on_save = located.kind == RepoKind::Knowledge;
    let status = if error.is_empty() {
        StatusCode::OK
    } else {
        StatusCode::CONFLICT
    };
    Ok((
        status,
        Html(
            EditPage {
                page,
                shown: located.shown.clone(),
                text: text.to_owned(),
                base: base.to_owned(),
                back: item.view.clone(),
                error,
                note,
                send_on_save,
                preview: true,
            }
            .render()?,
        ),
    )
        .into_response())
}

#[derive(Deserialize)]
pub struct EditForm {
    #[serde(default)]
    pub(crate) csrf: String,
    #[serde(default)]
    pub(crate) base: String,
    #[serde(default)]
    pub(crate) text: String,
}

pub(crate) fn wants_json(headers: &HeaderMap) -> bool {
    headers
        .get(header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.contains("application/json"))
}

/// Saves the editor's text as one commit through the one commit pipeline
/// ([`crate::change::commit_change`]): the git lock, `main` for projects, a clean file,
/// the file put back if the commit fails. The item is located first, so a refusal shows
/// the editor again with the owner's text; the text is written under the lock only if
/// the file still holds what the editor loaded (`base`).
async fn save(
    s: &AppState,
    headers: &HeaderMap,
    item: Item,
    form: EditForm,
) -> Result<Response, AppError> {
    let w = writer(s)?;
    if !w.authorised(headers, &form.csrf) {
        tracing::warn!(
            "save refused: origin {:?}, signed in {}",
            headers.get(header::ORIGIN),
            w.auth.session(headers).is_some()
        );
        if wants_json(headers) {
            return Ok(ChangeError::Refused(
                "Your session ended. Sign in again in another tab; your text is still here, not saved."
                    .to_owned(),
            )
            .into_response(headers));
        }
        return Ok(forbidden(
            "Your session ended. Sign in again; your text wasn't saved.\n",
        ));
    }
    let sources = Arc::clone(&s.sources);
    let target = item.target.clone();
    let located = tokio::task::spawn_blocking(move || mixtape_fs::edit::locate(&sources, &target))
        .await
        .map_err(|_| AppError::Internal)?;
    let Some(located) = located else {
        s.invalidate().await;
        let msg = "That item no longer exists.".to_owned();
        if wants_json(headers) {
            return Ok(ChangeError::Refused(msg).into_response(headers));
        }
        return Err(AppError::Bad(msg));
    };
    let refused = async |msg: String| {
        // The page script shows the reason in place, with the text still in the editor;
        // answering it with a page would make it post the form again.
        if wants_json(headers) {
            return Ok(ChangeError::Refused(msg).into_response(headers));
        }
        render_edit(s, headers, &item, &located, &form.text, &form.base, msg).await
    };
    let prepared = match mixtape_core::catalog::edit::prepare(&form.text, located.markdown) {
        Ok(p) => p,
        Err(e) => return refused(e.to_string()).await,
    };
    if let Err(msg) = crate::change::no_secret(&located.rel, &prepared) {
        return refused(msg).await;
    }
    let repos = vec![RepoChange {
        kind: located.kind.clone(),
        root: located.root.clone(),
        paths: vec![PathBuf::from(&located.rel)],
        message: format!("Edit {} in Mixtape", item.label),
    }];
    let (file, base) = (located.clone(), form.base.clone());
    let apply: Apply = Box::new(move || {
        match mixtape_fs::edit::write_if_unchanged(&file, &base, &prepared) {
            Ok(()) => Ok(()),
            Err(EditError::Changed) => Err(
                "The file changed since you opened it. Your text is below; copy what you need and reload."
                    .to_owned(),
            ),
            Err(e) => Err(e.to_string()),
        }
    });
    match crate::change::commit_change(s, headers, &form.csrf, repos, apply).await {
        // A full page that follows a save shows the update stored, so it waits for
        // background sync's round before answering.
        Ok(outcome) => Ok(crate::change::respond_settled(s, headers, &outcome, &item.view).await),
        Err(ChangeError::Refused(msg)) => refused(msg).await,
        Err(e) => Ok(e.into_response(headers)),
    }
}

pub(crate) async fn edit_skill(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
) -> Result<Response, AppError> {
    let item = skill_item(&home, &name, &projects(&s)).ok_or(AppError::NotFound)?;
    show_edit(&s, &headers, item).await
}

pub(crate) async fn save_skill(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Form(f): Form<EditForm>,
) -> Result<Response, AppError> {
    let item = skill_item(&home, &name, &projects(&s)).ok_or(AppError::NotFound)?;
    save(&s, &headers, item, f).await
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct ScopeQuery {
    #[serde(default)]
    scope: String,
}

pub(crate) async fn edit_memory(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Query(q): Query<ScopeQuery>,
) -> Result<Response, AppError> {
    let catalog = s.catalog().await?;
    let item = memory_item(&catalog, &name, &q.scope).ok_or(AppError::NotFound)?;
    show_edit(&s, &headers, item).await
}

pub(crate) async fn save_memory(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Query(q): Query<ScopeQuery>,
    Form(f): Form<EditForm>,
) -> Result<Response, AppError> {
    let catalog = s.catalog().await?;
    let item = memory_item(&catalog, &name, &q.scope).ok_or(AppError::NotFound)?;
    save(&s, &headers, item, f).await
}

pub(crate) async fn edit_instructions(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((scope, file)): Path<(String, String)>,
) -> Result<Response, AppError> {
    let item = instruction_item(&scope, &file, &projects(&s)).ok_or(AppError::NotFound)?;
    show_edit(&s, &headers, item).await
}

pub(crate) async fn save_instructions(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((scope, file)): Path<(String, String)>,
    Form(f): Form<EditForm>,
) -> Result<Response, AppError> {
    let item = instruction_item(&scope, &file, &projects(&s)).ok_or(AppError::NotFound)?;
    save(&s, &headers, item, f).await
}

/// Minutes as people read them: "45 min", "2 h", "11 h 56 min".
#[must_use]
pub fn hours_minutes(minutes: u64) -> String {
    match (minutes / 60, minutes % 60) {
        (0, m) => format!("{m} min"),
        (h, 0) => format!("{h} h"),
        (h, m) => format!("{h} h {m} min"),
    }
}

crate::change::csrf_form! {
    pub struct PreviewForm {
        #[serde(default)]
        text: String,
    }
}

/// `POST /preview/markdown`: renders markdown from an open editor as sanitised HTML.
/// Authenticated and CSRF-checked via [`Owner`]; never writes anything.
pub(crate) async fn preview_markdown(
    State(s): State<AppState>,
    Owner { body: Form(f), .. }: Owner<Form<PreviewForm>>,
) -> Result<Response, AppError> {
    let catalog = s.catalog().await?;
    let names: std::collections::HashSet<&str> =
        catalog.memory.iter().map(|m| m.name.as_str()).collect();
    let rendered = crate::markdown::render_preview(&f.text, &names);
    let html = if rendered.is_empty() {
        r#"<p class="empty">Nothing to preview yet.</p>"#.to_owned()
    } else {
        rendered
    };
    let mut res = Html(html).into_response();
    res.extensions_mut().insert(crate::compress::NoCompress);
    Ok(res)
}

#[cfg(test)]
mod tests {
    #[test]
    fn minutes_read_as_hours_and_minutes() {
        assert_eq!(super::hours_minutes(716), "11 h 56 min");
        assert_eq!(super::hours_minutes(120), "2 h");
        assert_eq!(super::hours_minutes(1), "1 min");
    }

    use std::fs;
    use std::path::Path;
    use std::process::Command;

    use axum::body::{Body, to_bytes};
    use axum::http::{Request, StatusCode, header};
    use mixtape_core::kernel::Slug;
    use mixtape_fs::{Project, Sources};
    use tower::ServiceExt;

    use crate::AppState;
    use crate::auth::Auth;

    const ORIGIN: &str = "https://hub.test";
    const LOGIN: &str = "owner@github";

    #[test]
    fn days_are_civil_dates() {
        assert_eq!(super::day(0), "1970-01-01");
        assert_eq!(super::day(1_795_737_600), "2026-11-27");
    }

    fn git(dir: &Path, args: &[&str]) -> String {
        let out = Command::new("git")
            .args(args)
            .current_dir(dir)
            .output()
            .unwrap();
        assert!(
            out.status.success(),
            "git {args:?}: {}",
            String::from_utf8_lossy(&out.stderr)
        );
        String::from_utf8_lossy(&out.stdout).into_owned()
    }

    fn repo(dir: &Path, files: &[(&str, &str)]) {
        fs::create_dir_all(dir).unwrap();
        git(dir, &["init", "-q", "-b", "main"]);
        git(dir, &["config", "user.name", "Test"]);
        git(dir, &["config", "user.email", "test@example.com"]);
        for (rel, text) in files {
            let path = dir.join(rel);
            fs::create_dir_all(path.parent().unwrap()).unwrap();
            fs::write(path, text).unwrap();
        }
        git(dir, &["add", "-A"]);
        git(dir, &["commit", "-q", "-m", "start"]);
    }

    struct Hub {
        state: std::path::PathBuf,
        _tmp: tempfile::TempDir,
        knowledge: std::path::PathBuf,
        project: std::path::PathBuf,
        app_state: AppState,
        app: axum::Router,
        cookie: String,
        csrf: String,
    }

    fn hub() -> Hub {
        hub_with(std::time::Duration::from_mins(30))
    }

    fn hub_with(first_run: std::time::Duration) -> Hub {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().to_path_buf();
        let knowledge = home.join("Knowledge");
        repo(
            &knowledge,
            &[
                ("AGENTS.md", "# Rules\n"),
                (
                    "memory/fact.md",
                    "---\nname: fact\ndescription: A fact\nmetadata:\n  type: user\n---\nOld body.\n",
                ),
                ("memory/other.md", "---\nname: other\n---\nUntouched.\n"),
            ],
        );
        let project = home.join("Projects/shop");
        repo(
            &project,
            &[
                ("AGENTS.md", "# Shop\n"),
                (
                    ".agents/skills/stock/SKILL.md",
                    "---\ndescription: Count\n---\nBody\n",
                ),
            ],
        );
        let sources = Sources {
            home: home.clone(),
            knowledge: knowledge.clone(),
            public_skills: None,
            projects: vec![Project {
                name: Slug::new("shop").unwrap(),
                root: project.clone(),
            }],
        };
        let writer = super::Writer::open(ORIGIN, &home.join("state"), first_run).unwrap();
        let cookie = writer.auth.sign_in("test-key", None);
        let csrf = writer
            .auth
            .session(&{
                let mut h = axum::http::HeaderMap::new();
                h.insert(
                    header::COOKIE,
                    format!("{}={cookie}", crate::auth::COOKIE).parse().unwrap(),
                );
                h
            })
            .unwrap()
            .csrf;
        let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
        let app = crate::test_router(state.clone(), &[LOGIN]);
        Hub {
            state: home.join("state"),
            _tmp: tmp,
            knowledge,
            project,
            app_state: state,
            app,
            cookie,
            csrf,
        }
    }

    async fn send(hub: &Hub, req: Request<Body>) -> (StatusCode, String, String) {
        let res = hub.app.clone().oneshot(req).await.unwrap();
        let status = res.status();
        let location = res
            .headers()
            .get(header::LOCATION)
            .map_or_else(String::new, |v| v.to_str().unwrap().to_owned());
        let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
        (
            status,
            location,
            String::from_utf8_lossy(&body).into_owned(),
        )
    }

    fn get(hub: &Hub, path: &str, signed_in: bool) -> Request<Body> {
        let mut req = Request::get(path).header("tailscale-user-login", LOGIN);
        if signed_in {
            req = req.header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            );
        }
        req.body(Body::empty()).unwrap()
    }

    fn post(
        hub: &Hub,
        path: &str,
        fields: &[(&str, &str)],
        origin: &str,
        signed_in: bool,
    ) -> Request<Body> {
        let body: String = fields
            .iter()
            .map(|(k, v)| format!("{k}={}", urlencode(v)))
            .collect::<Vec<_>>()
            .join("&");
        let mut req = Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
        if signed_in {
            req = req.header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            );
        }
        req.body(Body::from(body)).unwrap()
    }

    fn urlencode(s: &str) -> String {
        s.bytes()
            .map(|b| match b {
                b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                    (b as char).to_string()
                }
                _ => format!("%{b:02X}"),
            })
            .collect()
    }

    fn base_of(page: &str) -> String {
        let at = page.find(r#"name="base" value=""#).unwrap() + r#"name="base" value=""#.len();
        page[at..at + 32].to_owned()
    }

    /// After sign-in the hub goes back to `next`, which must be a page on this hub.
    #[tokio::test]
    async fn signing_in_returns_only_to_a_page_on_this_hub() {
        let hub = hub();
        let back = |next: &'static str| {
            let hub = &hub;
            async move {
                let path = format!("/signin?next={}", urlencode(next));
                let (status, location, _) = send(hub, get(hub, &path, true)).await;
                assert_eq!(status, StatusCode::SEE_OTHER, "{next:?}");
                location
            }
        };
        for good in ["/skills?scope=x", "/settings#cli-tokens", "/memory/a%20b"] {
            assert_eq!(back(good).await, good);
        }
        for bad in [
            "//evil.example",
            "https://evil.example",
            "javascript:x",
            "/\\evil.example",
            "/\t/evil.example",
            "/\n/evil.example",
            "/\r/evil.example",
            "/%09/evil.example",
            "/%0a/evil.example",
            "/%0d/evil.example",
            "/%5Cevil.example",
            "/%5c/evil.example",
            "/%2F/evil.example",
            "/%2fevil.example",
            "/%zz",
            "/caf\u{e9}",
        ] {
            assert_eq!(back(bad).await, "/", "{bad:?}");
        }
    }

    /// Routes whose handler takes `change::Owner`: a wrong token, another origin or no
    /// session is refused before the handler runs, and nothing is committed or changed.
    #[tokio::test]
    async fn every_owner_route_refuses_before_its_handler_runs() {
        let hub = hub();
        let head = || git(&hub.knowledge, &["rev-parse", "HEAD"]);
        let before = head();
        let files = |hub: &Hub| {
            [
                "settings.json",
                "tokens.json",
                "sessions.json",
                "delegation.json",
            ]
            .map(|f| fs::read(hub.state.join(f)).ok())
        };
        let state_before = files(&hub);
        for path in [
            "/settings",
            "/settings/sync/pause",
            "/settings/tokens",
            "/settings/signout-everywhere",
            "/settings/passkey-window",
            "/settings/passkey-lock",
            "/auth/signout",
            "/send/review",
            "/machines/pair",
            "/machines/forget",
            "/skills/new",
            "/skills/bulk",
            "/skills/tidy",
            "/memory/bulk",
            "/import/skill",
            "/delegation/start",
            "/delegation/revoke",
        ] {
            for (csrf, origin, signed_in) in [
                ("wrong", ORIGIN, true),
                (hub.csrf.as_str(), "https://evil.test", true),
                (hub.csrf.as_str(), ORIGIN, false),
            ] {
                let req = post(&hub, path, &[("csrf", csrf)], origin, signed_in);
                let (status, ..) = send(&hub, req).await;
                assert_eq!(status, StatusCode::FORBIDDEN, "{path} {origin} {signed_in}");
            }
        }
        assert_eq!(head(), before);
        assert_eq!(files(&hub), state_before, "no state file changed");
        let (status, ..) = send(&hub, get(&hub, "/settings", true)).await;
        assert_eq!(status, StatusCode::OK, "the session is still live");
    }

    #[tokio::test]
    async fn editing_needs_a_session() {
        let hub = hub();
        let (status, location, _) = send(&hub, get(&hub, "/memory/fact/edit", false)).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/signin?next=/memory/fact/edit");
        let (status, ..) = send(
            &hub,
            post(
                &hub,
                "/memory/fact/edit",
                &[("csrf", &hub.csrf), ("base", "x"), ("text", "x")],
                ORIGIN,
                false,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let (status, ..) = send(
            &hub,
            post(
                &hub,
                "/memory/fact/edit",
                &[("csrf", &hub.csrf), ("base", "x"), ("text", "x")],
                "https://evil.test",
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN, "another origin");
        let (status, ..) = send(
            &hub,
            post(
                &hub,
                "/memory/fact/edit",
                &[("csrf", "wrong"), ("base", "x"), ("text", "x")],
                ORIGIN,
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN, "bad csrf");
        assert!(
            fs::read_to_string(hub.knowledge.join("memory/fact.md"))
                .unwrap()
                .contains("Old body.")
        );
    }

    #[tokio::test]
    async fn a_save_is_one_commit_of_one_file() {
        let hub = hub();
        fs::write(hub.knowledge.join("memory/other.md"), "dirty, not ours\n").unwrap();
        let (status, _, page) = send(&hub, get(&hub, "/memory/fact/edit", true)).await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("Old body."));
        let base = base_of(&page);
        let new = "---\r\nname: fact\r\ndescription: A fact\r\nmetadata:\r\n  type: user\r\n---\r\nNew body.\r\n";
        let (status, location, _) = send(
            &hub,
            post(
                &hub,
                "/memory/fact/edit",
                &[("csrf", &hub.csrf), ("base", &base), ("text", new)],
                ORIGIN,
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert!(location.starts_with("/memory/fact?saved="), "{location}");
        let on_disk = fs::read_to_string(hub.knowledge.join("memory/fact.md")).unwrap();
        assert!(on_disk.ends_with("New body.\n") && !on_disk.contains('\r'));
        assert_eq!(
            git(&hub.knowledge, &["log", "-1", "--format=%s"]).trim(),
            "Edit memory fact in Mixtape"
        );
        assert_eq!(
            git(
                &hub.knowledge,
                &["show", "--name-only", "--format=", "HEAD"]
            )
            .trim(),
            "memory/fact.md"
        );
        assert_eq!(
            fs::read_to_string(hub.knowledge.join("memory/other.md")).unwrap(),
            "dirty, not ours\n"
        );
        let (_, _, view) = send(&hub, get(&hub, &location, true)).await;
        assert!(view.contains("Saved and committed as"));
        // The cached read of the store was dropped by the save, so the page is current.
        assert!(view.contains("New body."), "stale page after save");
    }

    #[tokio::test]
    async fn a_save_from_the_page_script_answers_where_to_go_and_whether_to_send() {
        let hub = hub();
        let (_, _, page) = send(&hub, get(&hub, "/memory/fact/edit", true)).await;
        assert!(
            page.contains("data-send-on-save"),
            "sending is on by default"
        );
        let base = base_of(&page);
        let mut req = post(
            &hub,
            "/memory/fact/edit",
            &[
                ("csrf", &hub.csrf),
                ("base", &base),
                ("text", "---\nname: fact\n---\nNew.\n"),
            ],
            ORIGIN,
            true,
        );
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (status, _, body) = send(&hub, req).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let saved: serde_json::Value = serde_json::from_str(&body).unwrap();
        let sha = git(&hub.knowledge, &["rev-parse", "--short=10", "HEAD"]);
        assert_eq!(
            saved["next"].as_str().unwrap(),
            format!("/memory/fact?saved={}", sha.trim())
        );
        // Never a tap per save (decision 0108): background sync sends it, or it waits for
        // sync to be turned on.
        assert_eq!(saved["send"], false);
        assert_eq!(saved["needs_passkey"], false);
        let (_, _, view) = send(
            &hub,
            get(
                &hub,
                &format!("/memory/fact?saved={}&notsent=1", sha.trim()),
                true,
            ),
        )
        .await;
        assert!(
            view.contains("Saved. Not on your machines yet")
                && view.contains(r#"data-action="send""#),
            "{view}"
        );
        let (_, _, view) = send(
            &hub,
            get(
                &hub,
                &format!("/memory/fact?saved={}&sent=1", sha.trim()),
                true,
            ),
        )
        .await;
        assert!(view.contains("Saved"), "{view}");

        // Project repos aren't sent to machines, so their saves don't ask for a tap.
        let (_, _, page) = send(&hub, get(&hub, "/skills/shop/stock/edit", true)).await;
        assert!(!page.contains("data-send-on-save"));
        let mut req = post(
            &hub,
            "/skills/shop/stock/edit",
            &[
                ("csrf", &hub.csrf),
                ("base", &base_of(&page)),
                ("text", "---\ndescription: Count\n---\nNew\n"),
            ],
            ORIGIN,
            true,
        );
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (status, _, body) = send(&hub, req).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(body.contains(r#""send":false"#), "{body}");
    }

    #[tokio::test]
    async fn a_file_changed_meanwhile_is_not_overwritten() {
        let hub = hub();
        let (_, _, page) = send(&hub, get(&hub, "/instructions/global/AGENTS.md/edit", true)).await;
        let base = base_of(&page);
        fs::write(
            hub.knowledge.join("AGENTS.md"),
            "# Rules\nchanged elsewhere\n",
        )
        .unwrap();
        git(&hub.knowledge, &["commit", "-qam", "elsewhere"]);
        let (status, _, page) = send(
            &hub,
            post(
                &hub,
                "/instructions/global/AGENTS.md/edit",
                &[("csrf", &hub.csrf), ("base", &base), ("text", "# Mine\n")],
                ORIGIN,
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT);
        assert!(page.contains("changed since you opened it") && page.contains("# Mine"));
        assert!(
            fs::read_to_string(hub.knowledge.join("AGENTS.md"))
                .unwrap()
                .contains("changed elsewhere")
        );
    }

    #[tokio::test]
    async fn a_refused_save_answers_the_page_script_in_json_so_it_never_posts_twice() {
        let hub = hub();
        let (_, _, page) = send(&hub, get(&hub, "/instructions/global/AGENTS.md/edit", true)).await;
        let base = base_of(&page);
        fs::write(hub.knowledge.join("AGENTS.md"), "# Rules\nelsewhere\n").unwrap();
        git(&hub.knowledge, &["commit", "-qam", "elsewhere"]);
        let mut req = post(
            &hub,
            "/instructions/global/AGENTS.md/edit",
            &[("csrf", &hub.csrf), ("base", &base), ("text", "# Mine\n")],
            ORIGIN,
            true,
        );
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (status, _, body) = send(&hub, req).await;
        assert_eq!(status, StatusCode::CONFLICT);
        let v: serde_json::Value = serde_json::from_str(&body).expect("JSON, not a page");
        assert!(
            v["error"]
                .as_str()
                .is_some_and(|e| e.contains("changed since you opened it")),
            "{body}"
        );
        assert!(
            fs::read_to_string(hub.knowledge.join("AGENTS.md"))
                .unwrap()
                .contains("elsewhere")
        );
    }

    /// A key pasted into an editor is refused before anything is written or committed,
    /// naming the line, never repeating it, and keeping the owner's text in the editor.
    #[tokio::test]
    async fn a_secret_in_an_editor_save_is_refused_and_nothing_is_committed() {
        let hub = hub();
        // Built here, so no key-shaped literal sits in the source.
        let key = format!("{}{}", "ghp_", "Q7xK2mP9vR4tY8wZ3nB6cF1hJ5aD0sL9");
        let before = git(&hub.knowledge, &["rev-parse", "HEAD"]);
        for (path, text) in [
            (
                "/memory/fact/edit",
                format!("---\nname: fact\ndescription: A fact\n---\nToken {key} here.\n"),
            ),
            (
                "/instructions/global/AGENTS.md/edit",
                format!("# Rules\nexport GH_TOKEN={key}\n"),
            ),
        ] {
            let (_, _, page) = send(&hub, get(&hub, path, true)).await;
            let base = base_of(&page);
            let (status, _, page) = send(
                &hub,
                post(
                    &hub,
                    path,
                    &[("csrf", &hub.csrf), ("base", &base), ("text", &text)],
                    ORIGIN,
                    true,
                ),
            )
            .await;
            assert_eq!(status, StatusCode::CONFLICT, "{path}: the editor again");
            assert!(
                page.contains("looks like a key, token or password"),
                "{page}"
            );
            assert!(page.contains("Line "), "{page}");
            // The text stays in the editor (escaped), so it can be fixed and saved.
            assert!(
                page.contains("here.") || page.contains("GH_TOKEN"),
                "{page}"
            );

            let mut req = post(
                &hub,
                path,
                &[("csrf", &hub.csrf), ("base", &base), ("text", &text)],
                ORIGIN,
                true,
            );
            req.headers_mut()
                .insert(header::ACCEPT, "application/json".parse().unwrap());
            let (_, _, body) = send(&hub, req).await;
            let v: serde_json::Value = serde_json::from_str(&body).expect("JSON");
            let error = v["error"].as_str().unwrap();
            assert!(error.contains("secrets never go in git"), "{body}");
            assert!(!error.contains(&key), "never repeated: {body}");
        }
        assert_eq!(git(&hub.knowledge, &["rev-parse", "HEAD"]), before);
        assert!(
            !fs::read_to_string(hub.knowledge.join("memory/fact.md"))
                .unwrap()
                .contains(&key)
        );
    }

    #[tokio::test]
    async fn projects_save_only_on_main() {
        let hub = hub();
        git(&hub.project, &["checkout", "-q", "-b", "feature"]);
        let (_, _, page) = send(&hub, get(&hub, "/skills/shop/stock/edit", true)).await;
        let base = base_of(&page);
        let (status, _, page) = send(
            &hub,
            post(
                &hub,
                "/skills/shop/stock/edit",
                &[
                    ("csrf", &hub.csrf),
                    ("base", &base),
                    ("text", "---\ndescription: Count\n---\nNew\n"),
                ],
                ORIGIN,
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT);
        assert!(page.contains("is on feature, not main"), "{page}");
        assert!(
            fs::read_to_string(hub.project.join(".agents/skills/stock/SKILL.md"))
                .unwrap()
                .ends_with("Body\n")
        );
    }

    #[tokio::test]
    async fn links_are_not_edited_through() {
        let hub = hub();
        fs::write(hub.project.join("real.md"), "# Real\n").unwrap();
        fs::remove_file(hub.project.join("AGENTS.md")).unwrap();
        std::os::unix::fs::symlink("real.md", hub.project.join("AGENTS.md")).unwrap();
        let (status, _, body) =
            send(&hub, get(&hub, "/instructions/shop/AGENTS.md/edit", true)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        assert!(body.contains("link"), "{body}");
    }

    fn json(path: &str, body: &str, origin: &str) -> Request<Body> {
        Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(body.to_owned()))
            .unwrap()
    }

    #[tokio::test]
    async fn first_run_trusts_the_tailscale_login_while_open() {
        let hub = hub();
        let (status, _, page) = send(&hub, get(&hub, "/signin", false)).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            page.contains(LOGIN) && page.contains("Create passkey"),
            "{page}"
        );
        assert!(!page.contains("setup code"));
        let (status, _, body) = send(
            &hub,
            json("/auth/enrol/start", r#"{"name":"Laptop"}"#, ORIGIN),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(body.contains(r#""flow""#) && body.contains("publicKey"));
        let (status, ..) = send(
            &hub,
            json("/auth/enrol/start", r#"{"name":"x"}"#, "https://evil.test"),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
    }

    #[tokio::test]
    async fn a_closed_first_run_points_to_the_setup_command() {
        let hub = hub_with(std::time::Duration::ZERO);
        let (_, _, page) = send(&hub, get(&hub, "/signin", false)).await;
        assert!(
            page.contains("mxtp hub setup") && !page.contains("Create passkey"),
            "{page}"
        );
        let (status, _, body) =
            send(&hub, json("/auth/enrol/start", r#"{"name":"x"}"#, ORIGIN)).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert!(body.contains("mxtp hub setup"));
    }

    #[tokio::test]
    async fn setup_links_work_once() {
        let hub = hub_with(std::time::Duration::ZERO);
        let token =
            mixtape_signer::setup::issue(&hub.state, std::time::Duration::from_mins(15)).unwrap();
        let (status, _, page) = send(&hub, get(&hub, &format!("/setup/{token}"), false)).await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains(&format!(r#"name="token" value="{token}""#)));
        let start = format!(r#"{{"name":"Phone","token":"{token}"}}"#);
        let (status, _, body) = send(&hub, json("/auth/enrol/start", &start, ORIGIN)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let (status, ..) = send(
            &hub,
            get(&hub, &format!("/setup/{}", "0".repeat(64)), false),
        )
        .await;
        assert_eq!(status, StatusCode::NOT_FOUND);
        assert!(mixtape_signer::setup::redeem(&hub.state, &token).unwrap());
        let (status, ..) = send(&hub, get(&hub, &format!("/setup/{token}"), false)).await;
        assert_eq!(status, StatusCode::NOT_FOUND, "used up");
        let (status, ..) = send(&hub, json("/auth/enrol/start", &start, ORIGIN)).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
    }

    // ------------------------------------------------------------ passkeys end to end

    use crate::test_passkey::{Authenticator, Kind};

    /// A browser: its cookie and the page's CSRF token once signed in.
    #[derive(Clone, Default)]
    struct Browser {
        cookie: String,
        csrf: String,
    }

    /// Posts JSON as the page's script does; returns status, the new cookie if one was
    /// set, and the body.
    async fn call_json(
        hub: &Hub,
        path: &str,
        body: &serde_json::Value,
        browser: &Browser,
    ) -> (StatusCode, Option<String>, String) {
        let mut req = Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/json")
            .header("x-mixtape-csrf", &browser.csrf);
        if !browser.cookie.is_empty() {
            req = req.header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, browser.cookie),
            );
        }
        let res = hub
            .app
            .clone()
            .oneshot(req.body(Body::from(body.to_string())).unwrap())
            .await
            .unwrap();
        let status = res.status();
        let cookie = res
            .headers()
            .get(header::SET_COOKIE)
            .and_then(|v| v.to_str().ok())
            .and_then(|v| v.strip_prefix("__Host-mixtape="))
            .and_then(|v| v.split(';').next())
            .filter(|v| !v.is_empty())
            .map(str::to_owned);
        let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
        (status, cookie, String::from_utf8_lossy(&body).into_owned())
    }

    /// A GET as `browser`: status, Location and body.
    async fn page_as(hub: &Hub, path: &str, browser: &Browser) -> (StatusCode, String, String) {
        let mut req = Request::get(path).header("tailscale-user-login", LOGIN);
        if !browser.cookie.is_empty() {
            req = req.header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, browser.cookie),
            );
        }
        send(hub, req.body(Body::empty()).unwrap()).await
    }

    /// A form POST as `browser`.
    async fn form_as(
        hub: &Hub,
        path: &str,
        fields: &[(&str, &str)],
        browser: &Browser,
    ) -> (StatusCode, String, String) {
        let body: String = fields
            .iter()
            .map(|(k, v)| format!("{k}={}", urlencode(v)))
            .collect::<Vec<_>>()
            .join("&");
        let req = Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, browser.cookie),
            )
            .body(Body::from(body))
            .unwrap();
        send(hub, req).await
    }

    /// Fills in the CSRF token from a page, as the browser would have it.
    async fn with_csrf(hub: &Hub, cookie: String) -> Browser {
        let mut b = Browser {
            cookie,
            csrf: String::new(),
        };
        let (status, _, page) = page_as(hub, "/settings", &b).await;
        assert_eq!(status, StatusCode::OK, "signed in");
        let marker = r#"<meta name="mixtape-csrf" content=""#;
        let at = page.find(marker).unwrap() + marker.len();
        // Masked for each answer (`auth::mask_csrf`), so read to the closing quote.
        let end = at + page[at..].find('"').unwrap();
        b.csrf = page[at..end].to_owned();
        b
    }

    fn options(body: &str) -> (String, serde_json::Value) {
        let v: serde_json::Value = serde_json::from_str(body).unwrap();
        (v["flow"].as_str().unwrap().to_owned(), v["options"].clone())
    }

    /// Starts an enrolment; answers the flow and options.
    async fn enrol_start(
        hub: &Hub,
        browser: &Browser,
        body: serde_json::Value,
    ) -> (String, serde_json::Value) {
        let (status, _, body) = call_json(hub, "/auth/enrol/start", &body, browser).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        options(&body)
    }

    async fn enrol_finish(
        hub: &Hub,
        browser: &Browser,
        flow: &str,
        options: &serde_json::Value,
        key: &mut Authenticator,
    ) -> (StatusCode, Option<String>, String) {
        let credential = key.register(options);
        call_json(
            hub,
            "/auth/enrol/finish",
            &serde_json::json!({ "flow": flow, "credential": credential }),
            browser,
        )
        .await
    }

    /// Enrols the first passkey in the first-run window; the browser is then signed in.
    async fn first_passkey(hub: &Hub, key: &mut Authenticator) -> Browser {
        let anon = Browser::default();
        let (flow, opts) = enrol_start(hub, &anon, serde_json::json!({ "name": "Laptop" })).await;
        let (status, cookie, body) = enrol_finish(hub, &anon, &flow, &opts, key).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        with_csrf(hub, cookie.unwrap()).await
    }

    async fn sign_in_with(hub: &Hub, key: &mut Authenticator) -> Browser {
        let anon = Browser::default();
        let (status, _, body) = call_json(
            hub,
            "/auth/signin/start",
            &serde_json::json!({ "next": "/settings" }),
            &anon,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let (flow, opts) = options(&body);
        let credential = key.assert(&opts);
        let (status, cookie, body) = call_json(
            hub,
            "/auth/signin/finish",
            &serde_json::json!({ "flow": flow, "credential": credential }),
            &anon,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        Browser {
            cookie: cookie.unwrap(),
            csrf: String::new(),
        }
    }

    /// One confirmation for `action`; uses a fresh tap or reuses the session's 24h window.
    async fn confirm(
        hub: &Hub,
        browser: &Browser,
        key: &mut Authenticator,
        action: &str,
    ) -> Result<String, StatusCode> {
        let (status, _, body) = call_json(
            hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": action }),
            browser,
        )
        .await;
        if status != StatusCode::OK {
            return Err(status);
        }
        if let Some(grant) = serde_json::from_str::<serde_json::Value>(&body)
            .ok()
            .and_then(|v| {
                v.get("grant")
                    .and_then(serde_json::Value::as_str)
                    .map(ToOwned::to_owned)
            })
        {
            return Ok(grant);
        }
        let (flow, opts) = options(&body);
        let credential = key.assert(&opts);
        let (status, _, body) = call_json(
            hub,
            "/auth/confirm/finish",
            &serde_json::json!({ "flow": flow, "credential": credential }),
            browser,
        )
        .await;
        if status != StatusCode::OK {
            return Err(status);
        }
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        Ok(v["grant"].as_str().unwrap().to_owned())
    }

    /// Adds a second passkey from a signed-in browser, with a tap from `existing`.
    async fn add_passkey(
        hub: &Hub,
        browser: &Browser,
        existing: &mut Authenticator,
        new: &mut Authenticator,
        name: &str,
    ) {
        let grant = confirm(hub, browser, existing, "enrol").await.unwrap();
        let (flow, opts) = enrol_start(
            hub,
            browser,
            serde_json::json!({ "name": name, "grant": grant }),
        )
        .await;
        let (status, _, body) = enrol_finish(hub, browser, &flow, &opts, new).await;
        assert_eq!(status, StatusCode::OK, "{body}");
    }

    /// How many passkeys the hub holds, from its store on disk.
    fn writer_keys(hub: &Hub) -> usize {
        let text = fs::read_to_string(hub.state.join("passkeys.json")).unwrap_or_default();
        serde_json::from_str::<serde_json::Value>(&text)
            .ok()
            .and_then(|v| v["keys"].as_array().map(Vec::len))
            .unwrap_or(0)
    }

    fn stored_sessions(hub: &Hub) -> usize {
        let text = fs::read_to_string(hub.state.join("sessions.json")).unwrap();
        let value: serde_json::Value = serde_json::from_str(&text).unwrap();
        value
            .get("sessions")
            .and_then(serde_json::Value::as_object)
            .or_else(|| value.as_object())
            .unwrap()
            .len()
    }

    #[tokio::test]
    async fn adding_a_passkey_asks_for_a_tap_from_an_enrolled_one() {
        let hub = hub();
        let mut laptop = Authenticator::new(11, Kind::Es256, ORIGIN);
        let mut phone = Authenticator::new(12, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;

        // A session and its CSRF token alone don't add a passkey.
        let (status, _, body) = call_json(
            &hub,
            "/auth/enrol/start",
            &serde_json::json!({ "name": "Phone" }),
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{body}");

        // A tap for another action, or from another session, doesn't count.
        let other = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;
        for (grant, who) in [
            (
                confirm(&hub, &owner, &mut laptop, "create_token")
                    .await
                    .unwrap(),
                &owner,
            ),
            (
                confirm(&hub, &other, &mut laptop, "enrol").await.unwrap(),
                &owner,
            ),
        ] {
            let (status, ..) = call_json(
                &hub,
                "/auth/enrol/start",
                &serde_json::json!({ "name": "Phone", "grant": grant }),
                who,
            )
            .await;
            assert_eq!(status, StatusCode::FORBIDDEN);
        }

        // One tap, then the enrolment; the tap is used up by it.
        let grant = confirm(&hub, &owner, &mut laptop, "enrol").await.unwrap();
        let start = serde_json::json!({ "name": "Phone", "grant": grant });
        let (flow, opts) = enrol_start(&hub, &owner, start.clone()).await;
        let (status, ..) = call_json(&hub, "/auth/enrol/start", &start, &owner).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "a grant works once");
        let (status, _, body) = enrol_finish(&hub, &owner, &flow, &opts, &mut phone).await;
        assert_eq!(status, StatusCode::OK, "{body}");

        // The next sign-in with a key the owner already had says so, once; the new
        // key's own sign-in doesn't use that up.
        let by_phone = sign_in_with(&hub, &mut phone).await;
        let (_, _, page) = page_as(&hub, "/settings", &by_phone).await;
        assert!(!page.contains("A passkey was added"));
        let next = sign_in_with(&hub, &mut laptop).await;
        let (_, _, page) = page_as(&hub, "/settings", &next).await;
        assert!(page.contains("A passkey was added: Phone, "), "{page}");
        let (_, _, page) = page_as(&hub, "/settings", &next).await;
        assert!(!page.contains("A passkey was added"));
        let later = sign_in_with(&hub, &mut laptop).await;
        let (_, _, page) = page_as(&hub, "/", &later).await;
        assert!(!page.contains("A passkey was added"), "told once");
    }

    #[tokio::test]
    async fn removing_a_passkey_asks_for_a_tap_and_ends_its_sessions() {
        let hub = hub();
        let mut laptop = Authenticator::new(21, Kind::Es256, ORIGIN);
        let mut phone = Authenticator::new(22, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;
        add_passkey(&hub, &owner, &mut laptop, &mut phone, "Phone").await;
        let on_phone = sign_in_with(&hub, &mut phone).await;
        let path = format!("/settings/keys/{}/remove", phone.id());

        let (status, location, _) = form_as(&hub, &path, &[("csrf", &owner.csrf)], &owner).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/settings?flash=unconfirmed_key");
        let laptop_action = format!("remove_key:{}", laptop.id());
        let wrong = confirm(&hub, &owner, &mut laptop, &laptop_action)
            .await
            .unwrap();
        let _ = form_as(
            &hub,
            &path,
            &[("csrf", &owner.csrf), ("grant", &wrong)],
            &owner,
        )
        .await;
        assert_eq!(writer_keys(&hub), 2, "a tap for another key");

        let sessions_before = stored_sessions(&hub);
        let grant = confirm(
            &hub,
            &owner,
            &mut laptop,
            &format!("remove_key:{}", phone.id()),
        )
        .await
        .unwrap();
        let (status, location, _) = form_as(
            &hub,
            &path,
            &[("csrf", &owner.csrf), ("grant", &grant)],
            &owner,
        )
        .await;
        assert_eq!(
            (status, location.as_str()),
            (StatusCode::SEE_OTHER, "/settings?flash=removed")
        );
        assert_eq!(writer_keys(&hub), 1);
        let (status, location, _) = page_as(&hub, "/settings", &on_phone).await;
        assert_eq!(
            (status, location.as_str()),
            (StatusCode::SEE_OTHER, "/signin?next=/settings"),
            "the removed key's session ended"
        );
        assert_eq!(stored_sessions(&hub), sessions_before - 1, "and on disk");
        let (status, _, settings_after) = page_as(&hub, "/settings", &owner).await;
        assert_eq!(status, StatusCode::OK, "other sessions stay");
        assert!(
            settings_after.contains("Locked — next sensitive action will ask for your passkey"),
            "removing a passkey clears sensitive-action verification: {settings_after}"
        );
    }

    #[tokio::test]
    async fn signing_out_everywhere_ends_every_session() {
        let hub = hub();
        let mut laptop = Authenticator::new(31, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;
        let elsewhere = sign_in_with(&hub, &mut laptop).await;
        let (status, location, _) = form_as(
            &hub,
            "/settings/signout-everywhere",
            &[("csrf", &owner.csrf)],
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/signin?next=/settings");
        for b in [&owner, &elsewhere] {
            let (status, ..) = page_as(&hub, "/settings", b).await;
            assert_eq!(status, StatusCode::SEE_OTHER);
        }
        assert_eq!(stored_sessions(&hub), 0);
        let restarted = Auth::open(&hub.state);
        let mut h = axum::http::HeaderMap::new();
        h.insert(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, elsewhere.cookie)
                .parse()
                .unwrap(),
        );
        assert!(restarted.session(&h).is_none());
    }

    /// The desktop app signs in through the owner's browser (decision "The desktop app shows the hub itself and signs in through the browser"): the browser
    /// approves its code with a fresh tap, and only the app's poll secret gets the session.
    #[tokio::test]
    async fn the_desktop_app_signs_in_through_an_approving_browser() {
        let hub = hub();
        let mut laptop = Authenticator::new(43, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;
        let app = Browser::default();
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/start",
            &serde_json::json!({ "next": "/skills" }),
            &app,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        let (poll, code) = (v["poll"].as_str().unwrap(), v["code"].as_str().unwrap());
        let approve = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
        let id = approve.rsplit('/').next().unwrap();
        let poll_body = serde_json::json!({ "poll": poll });
        let polled = || call_json(&hub, "/auth/app/poll", &poll_body, &app);
        let (status, cookie, body) = polled().await;
        assert_eq!((status, cookie), (StatusCode::OK, None), "{body}");
        assert!(body.contains("waiting"));

        // Signed out, the link leads to sign-in and back.
        let (status, location, _) = page_as(&hub, approve, &Browser::default()).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert!(
            location.starts_with("/signin?next=%2Fauth%2Fapp%2Fapprove%2F")
                || location.starts_with("/signin?next=/auth/app/approve/"),
            "{location}"
        );
        let (_, _, page) = page_as(&hub, approve, &owner).await;
        assert!(
            page.contains(code) && page.contains(&format!("data-confirm=\"app_signin:{id}\"")),
            "{page}"
        );

        // Approving takes a fresh tap.
        let (status, ..) = form_as(&hub, approve, &[("csrf", &owner.csrf)], &owner).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        assert_eq!(polled().await.1, None, "still waiting");
        assert_eq!(
            confirm(&hub, &owner, &mut laptop, "app_signin:nope").await,
            Err(StatusCode::BAD_REQUEST)
        );
        let grant = confirm(&hub, &owner, &mut laptop, &format!("app_signin:{id}"))
            .await
            .unwrap();
        let (status, _, page) = form_as(
            &hub,
            approve,
            &[("csrf", &owner.csrf), ("grant", &grant)],
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("Approved"), "{page}");

        // The approval link gets nothing; the poll secret gets a session, once.
        let (status, ..) = call_json(
            &hub,
            "/auth/app/poll",
            &serde_json::json!({ "poll": id }),
            &app,
        )
        .await;
        assert_eq!(status, StatusCode::GONE);
        let (status, cookie, body) = polled().await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(body.contains("/skills"));
        let signed_in = with_csrf(&hub, cookie.unwrap()).await;
        assert_ne!(signed_in.csrf, "");
        assert_eq!(polled().await.0, StatusCode::GONE, "used up");
        let (status, ..) = call_json(
            &hub,
            "/auth/app/start",
            &serde_json::json!({}),
            &Browser::default(),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
    }

    /// A signed-in desktop app confirms a sensitive action through a dedicated browser
    /// confirmation page: only the desktop session that started it gets the single-use grant.
    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn the_desktop_app_confirms_sensitive_actions_through_an_approving_browser() {
        let hub = hub();
        let mut laptop = Authenticator::new(44, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;
        let desktop = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;

        // Signed-out callers or unknown actions are refused.
        let (status, ..) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &Browser::default(),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let (status, ..) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "nope" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::BAD_REQUEST);

        // Fresh sign-in immediately unlocks sensitive actions in Desktop (no hand-off).
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").and_then(serde_json::Value::as_str).is_some(),
            "fresh sign-in unlocks desktop immediately: {body}"
        );

        // Lock sensitive-action verification so Desktop must go through a browser hand-off.
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-lock",
            &[("csrf", &owner.csrf)],
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);

        // Start a hand-off for a valid action.
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        let (poll, code) = (v["poll"].as_str().unwrap(), v["code"].as_str().unwrap());
        let approve = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
        let id = approve.rsplit('/').next().unwrap();
        let poll_body = serde_json::json!({ "poll": poll });

        // Waiting until approved; a different session can never claim it.
        let (status, _, body) =
            call_json(&hub, "/auth/app/confirm/poll", &poll_body, &desktop).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(body.contains("waiting"));
        let (status, ..) = call_json(&hub, "/auth/app/confirm/poll", &poll_body, &owner).await;
        assert_eq!(status, StatusCode::GONE, "bound to desktop session");

        // The browser approval page shows the human summary, matching code, and passkey form.
        let (status, _, page) = page_as(&hub, approve, &owner).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            page.contains(code)
                && page.contains("Create a new CLI token.")
                && page.contains(&format!("data-confirm=\"app_confirm:{id}\"")),
            "{page}"
        );

        // Approving requires a fresh passkey tap for app_confirm:{id}.
        let (status, ..) = form_as(&hub, approve, &[("csrf", &owner.csrf)], &owner).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        let tap_grant = confirm(&hub, &owner, &mut laptop, &format!("app_confirm:{id}"))
            .await
            .unwrap();
        let (status, _, page) = form_as(
            &hub,
            approve,
            &[("csrf", &owner.csrf), ("grant", &tap_grant)],
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("Approved"), "{page}");

        // Desktop poll receives a single-use grant valid for `create_token` in its own session.
        let (status, _, body) =
            call_json(&hub, "/auth/app/confirm/poll", &poll_body, &desktop).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let grant = serde_json::from_str::<serde_json::Value>(&body).unwrap()["grant"]
            .as_str()
            .unwrap()
            .to_owned();
        assert_ne!(grant, "");
        let (status, ..) = call_json(&hub, "/auth/app/confirm/poll", &poll_body, &desktop).await;
        assert_eq!(status, StatusCode::GONE, "used up");

        // Using that grant from the desktop session succeeds.
        let (status, location, created) = form_as(
            &hub,
            "/settings/tokens",
            &[
                ("csrf", &desktop.csrf),
                ("name", "via-handoff"),
                ("grant", &grant),
            ],
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{created}");
        let (status, _, settings) = page_as(&hub, &location, &desktop).await;
        assert_eq!(status, StatusCode::OK);
        assert!(settings.contains("via-handoff"), "{settings}");

        // Now that the desktop session re-verified, a second sensitive action within 24h
        // returns a grant directly from /auth/app/confirm/start with no browser hand-off.
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").and_then(serde_json::Value::as_str).is_some(),
            "{body}"
        );
        assert!(
            v.get("approve").is_none(),
            "no second browser hand-off within configured window"
        );

        // The approving browser session is also unlocked across sessions.
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": "enrol" }),
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").and_then(serde_json::Value::as_str).is_some(),
            "browser tap for app_confirm also unlocks browser: {body}"
        );
    }

    /// Sign-in and passkey taps unlock subsequent sensitive actions across sessions for the
    /// configured window (default 24h), while new desktop sign-in approvals (`app_signin:`)
    /// always require a fresh browser passkey tap.
    #[tokio::test]
    async fn sensitive_action_verification_lasts_24_hours_and_desktop_approvals_still_tap() {
        let hub = hub();
        let mut laptop = Authenticator::new(45, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;

        // Fresh sign-in immediately covers sensitive actions without a second prompt.
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").and_then(serde_json::Value::as_str).is_some(),
            "fresh sign-in unlocks sensitive actions immediately: {body}"
        );
        assert!(v.get("options").is_none(), "no second passkey prompt");

        // After locking, the next sensitive action asks for a WebAuthn passkey tap.
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-lock",
            &[("csrf", &owner.csrf)],
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(v.get("grant").is_none(), "locked session must tap");
        let (flow, opts) = options(&body);
        let cred = laptop.assert(&opts);
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/finish",
            &serde_json::json!({ "flow": flow, "credential": cred }),
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");

        // Second sensitive action within the window gets a single-use grant immediately.
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": "enrol" }),
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").and_then(serde_json::Value::as_str).is_some(),
            "reuses verification window: {body}"
        );
        assert!(v.get("options").is_none(), "no second passkey prompt");

        // Cross-session desktop sign-in approval (`app_signin:`) STILL demands a fresh tap.
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/start",
            &serde_json::json!({ "next": "/" }),
            &Browser::default(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let approve = serde_json::from_str::<serde_json::Value>(&body).unwrap()["approve"]
            .as_str()
            .unwrap()
            .to_owned();
        let id = approve.rsplit('/').next().unwrap();
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": format!("app_signin:{id}") }),
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").is_none(),
            "desktop sign-in approval always taps"
        );
        assert!(v.get("options").is_some(), "{body}");

        // A fresh sign-in also immediately unlocks sensitive actions across sessions.
        let fresh = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &fresh,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").and_then(serde_json::Value::as_str).is_some(),
            "fresh passkey sign-in unlocks sensitive actions: {body}"
        );
    }

    /// Settings controls for the configurable sensitive-action passkey verification window:
    /// shortening applies immediately without a passkey grant, `Always ask` forces a tap
    /// every time, lengthening requires `settings:passkey-window` confirmation, invalid
    /// values are rejected cleanly, and `Lock now` clears verification across all sessions.
    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn configurable_passkey_window_settings_and_lock_now_work_end_to_end() {
        let hub = hub();
        let mut laptop = Authenticator::new(46, Kind::Es256, ORIGIN);
        let browser = first_passkey(&hub, &mut laptop).await;
        let desktop = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;

        // Default Settings page shows 24h selected, unlocked status, Lock now, and helper note.
        let (status, _, page) = page_as(&hub, "/settings", &browser).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            page.contains("Sensitive-action verification")
                && page.contains(r#"data-confirm-above="86400""#)
                && page.contains(r#"value="86400" selected"#)
                && page.contains("Unlocked for sensitive actions (")
                && page.contains("Lock now")
                && page.contains("Applies across your browser and Mixtape Desktop."),
            "{page}"
        );

        // Invalid durations are rejected with 400 Bad Request.
        for bad in ["", "abc", "-1", "999", "120", "9999999"] {
            let (status, ..) = form_as(
                &hub,
                "/settings/passkey-window",
                &[("csrf", &browser.csrf), ("window", bad)],
                &browser,
            )
            .await;
            assert_eq!(status, StatusCode::BAD_REQUEST, "bad window: {bad}");
        }

        // Shortening 24h -> 1h succeeds immediately with CSRF and no grant.
        let (status, location, _) = form_as(
            &hub,
            "/settings/passkey-window",
            &[("csrf", &browser.csrf), ("window", "3600")],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/settings?flash=window_saved#passkeys");
        let (_, _, page) = page_as(&hub, "/settings", &browser).await;
        assert!(page.contains(r#"value="3600" selected"#), "{page}");
        assert!(
            page.contains("Unlocked for sensitive actions (1h left)")
                || page.contains("Unlocked for sensitive actions (59m left)")
                || page.contains("Unlocked for sensitive actions (60m left)"),
            "shortening clamps active window: {page}"
        );

        // Lock now immediately clears verification across BOTH browser and desktop.
        let (status, location, _) = form_as(
            &hub,
            "/settings/passkey-lock",
            &[("csrf", &browser.csrf)],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/settings?flash=locked#passkeys");
        let (_, _, page) = page_as(&hub, "/settings", &browser).await;
        assert!(
            page.contains("Locked — next sensitive action will ask for your passkey"),
            "{page}"
        );
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(
            serde_json::from_str::<serde_json::Value>(&body).unwrap()["grant"].is_null(),
            "desktop is locked too: {body}"
        );

        // Browser passkey confirmation tap unlocks Desktop too (no hand-off!).
        let _ = confirm(&hub, &browser, &mut laptop, "create_token")
            .await
            .unwrap();
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(
            serde_json::from_str::<serde_json::Value>(&body).unwrap()["grant"].is_string(),
            "browser tap immediately unlocks desktop: {body}"
        );

        // Setting Always ask (0) applies immediately, locks, and forces a tap every time.
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-window",
            &[("csrf", &browser.csrf), ("window", "0")],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (_, _, page) = page_as(&hub, "/settings", &browser).await;
        assert!(page.contains(r#"value="0" selected"#), "{page}");
        assert!(
            page.contains("Locked — next sensitive action will ask for your passkey"),
            "{page}"
        );
        // Even right after a passkey tap, Always ask still prompts again on the next action.
        let _ = confirm(&hub, &browser, &mut laptop, "create_token")
            .await
            .unwrap();
        let (status, _, body) = call_json(
            &hub,
            "/auth/confirm/start",
            &serde_json::json!({ "action": "enrol" }),
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").is_none(),
            "Always ask must prompt every time"
        );
        assert!(v.get("options").is_some(), "{body}");

        // Lengthening Always ask (0) -> 7d (604800) without grant or with wrong grant is 403.
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-window",
            &[("csrf", &browser.csrf), ("window", "604800")],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let wrong = confirm(&hub, &browser, &mut laptop, "create_token")
            .await
            .unwrap();
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-window",
            &[
                ("csrf", &browser.csrf),
                ("window", "604800"),
                ("grant", &wrong),
            ],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);

        // Lengthening with a valid `settings:passkey-window` grant succeeds.
        let grant = confirm(&hub, &browser, &mut laptop, super::CONFIRM_PASSKEY_WINDOW)
            .await
            .unwrap();
        let (status, location, _) = form_as(
            &hub,
            "/settings/passkey-window",
            &[
                ("csrf", &browser.csrf),
                ("window", "604800"),
                ("grant", &grant),
            ],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/settings?flash=window_saved#passkeys");
        let (_, _, page) = page_as(&hub, "/settings", &browser).await;
        assert!(page.contains(r#"value="604800" selected"#), "{page}");
        assert!(page.contains(r#"data-confirm-above="604800""#), "{page}");
    }

    /// Locking verification (`POST /settings/passkey-lock`) immediately invalidates minted
    /// single-use grants and pending or already-approved desktop confirm hand-offs, and
    /// `confirm_approve` / `confirm_poll` never re-unlock or extend `owner_verified_until`
    /// without a fresh WebAuthn tap.
    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn lock_now_invalidates_grants_and_handoffs_and_approve_never_extends_window() {
        let hub = hub();
        let mut laptop = Authenticator::new(47, Kind::Es256, ORIGIN);
        let browser = first_passkey(&hub, &mut laptop).await;
        let desktop = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;

        // 1. A grant minted before Lock now cannot be redeemed after Lock now.
        let pre_lock_grant = confirm(&hub, &browser, &mut laptop, "create_token")
            .await
            .unwrap();
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-lock",
            &[("csrf", &browser.csrf)],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, location, _) = form_as(
            &hub,
            "/settings/tokens",
            &[
                ("csrf", &browser.csrf),
                ("name", "after-lock"),
                ("grant", &pre_lock_grant),
            ],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(
            location, "/settings?flash=unconfirmed#cli-tokens",
            "Lock now must invalidate previously minted grants"
        );

        // 2. An approved desktop confirm hand-off waiting to be polled is invalidated by Lock
        //    now and cannot issue a grant or re-unlock Desktop.
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        let poll = v["poll"].as_str().unwrap().to_owned();
        let approve = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
        let id = approve.rsplit('/').next().unwrap();

        let tap_grant = confirm(&hub, &browser, &mut laptop, &format!("app_confirm:{id}"))
            .await
            .unwrap();
        let (status, _, _) = form_as(
            &hub,
            approve,
            &[("csrf", &browser.csrf), ("grant", &tap_grant)],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::OK);

        // Owner clicks Lock now before Desktop polls.
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-lock",
            &[("csrf", &browser.csrf)],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);

        // Desktop poll is now rejected (410 Gone) and Desktop remains locked.
        let (status, ..) = call_json(
            &hub,
            "/auth/app/confirm/poll",
            &serde_json::json!({ "poll": poll }),
            &desktop,
        )
        .await;
        assert_eq!(
            status,
            StatusCode::GONE,
            "Lock now must clear approved confirm hand-offs"
        );
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/start",
            &serde_json::json!({ "action": "create_token" }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let v: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            v.get("grant").is_none(),
            "Desktop must stay locked after Lock now: {body}"
        );
        let poll2 = v["poll"].as_str().unwrap().to_owned();
        let approve2 = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
        let id2 = approve2.rsplit('/').next().unwrap();

        // 3. Verify dynamic window copy on `/auth/app/confirm/{id}` matches the configured window.
        let (status, _, page) = page_as(&hub, approve2, &browser).await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("for 24 hours."), "{page}");
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-window",
            &[("csrf", &browser.csrf), ("window", "3600")],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, _, page) = page_as(&hub, approve2, &browser).await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("for 1 hour."), "{page}");
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-window",
            &[("csrf", &browser.csrf), ("window", "0")],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, _, page) = page_as(&hub, approve2, &browser).await;
        assert_eq!(status, StatusCode::OK);
        assert!(!page.contains("Approving also covers"), "{page}");

        // 4. Approving a desktop confirm hand-off while already unlocked (no fresh tap) does
        //    NOT extend `owner_verified_until` past its remaining time.
        let grant_24h = confirm(&hub, &browser, &mut laptop, super::CONFIRM_PASSKEY_WINDOW)
            .await
            .unwrap();
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-window",
            &[
                ("csrf", &browser.csrf),
                ("window", "86400"),
                ("grant", &grant_24h),
            ],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);

        // Unlock via a real tap, clamp in-memory verification to 120s, and approve `approve2`
        // without a fresh WebAuthn tap (confirm_start grants directly since already unlocked).
        let _ = confirm(&hub, &browser, &mut laptop, "create_token")
            .await
            .unwrap();
        let auth = &hub.app_state.writer.as_ref().unwrap().auth;
        let short_window_until = crate::clients::now() + 120;
        auth.set_verified_until_for_test(short_window_until);
        let direct_grant = confirm(&hub, &browser, &mut laptop, &format!("app_confirm:{id2}"))
            .await
            .unwrap();
        let (status, _, _) = form_as(
            &hub,
            approve2,
            &[("csrf", &browser.csrf), ("grant", &direct_grant)],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        let (status, _, body) = call_json(
            &hub,
            "/auth/app/confirm/poll",
            &serde_json::json!({ "poll": poll2 }),
            &desktop,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");

        let mut h = axum::http::HeaderMap::new();
        h.insert(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, browser.cookie)
                .parse()
                .unwrap(),
        );
        let key = auth.session_key(&h).unwrap();
        let rem = auth.verified_remaining_secs(&key).unwrap();
        assert!(
            rem <= 120,
            "confirm_approve/confirm_poll must not extend owner_verified_until without a tap (rem={rem}s)"
        );
    }

    #[tokio::test]
    async fn a_cli_token_asks_for_a_tap_and_is_shown_on_one_page_view() {
        let hub = hub();
        let mut laptop = Authenticator::new(41, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;
        let (status, location, _) = form_as(
            &hub,
            "/settings/tokens",
            &[("csrf", &owner.csrf), ("name", "desk")],
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/settings?flash=unconfirmed#cli-tokens");
        let (_, _, page) = page_as(&hub, "/settings", &owner).await;
        assert!(!page.contains("mxtp login"));

        let grant = confirm(&hub, &owner, &mut laptop, "create_token")
            .await
            .unwrap();
        let fields = [
            ("csrf", owner.csrf.as_str()),
            ("name", "desk"),
            ("grant", &grant),
        ];
        let (status, location, body) = form_as(&hub, "/settings/tokens", &fields, &owner).await;
        assert_eq!(status, StatusCode::SEE_OTHER, "post, then redirect: {body}");
        assert_eq!(location, "/settings#cli-tokens");
        assert!(!location.contains("mxtp") && !body.contains("mxtp login"));
        let (_, _, page) = page_as(&hub, "/settings", &owner).await;
        // The command asks for the token; it never carries it into shell history.
        assert!(
            page.contains(&format!(">mxtp login {ORIGIN}</pre>")),
            "{page}"
        );
        assert!(!page.contains("mxtp auth"), "{page}");
        assert!(
            page.contains("<pre class=\"ink-block wrap\" data-token>"),
            "{page}"
        );
        let (_, _, page) = page_as(&hub, "/settings", &owner).await;
        assert!(
            !page.contains("mxtp login") && !page.contains("data-token"),
            "a reload doesn't show it again"
        );
        assert!(page.contains("desk"));

        // The tap was used up: the same form again creates nothing.
        let (_, location, _) = form_as(&hub, "/settings/tokens", &fields, &owner).await;
        assert_eq!(location, "/settings?flash=unconfirmed#cli-tokens");
        // Only the session that made it sees it.
        let grant = confirm(&hub, &owner, &mut laptop, "create_token")
            .await
            .unwrap();
        let fields = [
            ("csrf", owner.csrf.as_str()),
            ("name", "desk2"),
            ("grant", &grant),
        ];
        let _ = form_as(&hub, "/settings/tokens", &fields, &owner).await;
        let other = sign_in_with(&hub, &mut laptop).await;
        let (_, _, page) = page_as(&hub, "/settings", &other).await;
        assert!(!page.contains("mxtp login"));
    }

    /// A signed-in enrolment started after a tap.
    async fn signed_in_enrol_start(
        hub: &Hub,
        b: &Browser,
        key: &mut Authenticator,
    ) -> (String, serde_json::Value) {
        let grant = confirm(hub, b, key, "enrol").await.unwrap();
        enrol_start(hub, b, serde_json::json!({ "name": "C", "grant": grant })).await
    }

    #[tokio::test]
    async fn enrolment_finishes_only_under_the_authority_it_started_with() {
        let hub = hub();
        let anon = Browser::default();
        let mut laptop = Authenticator::new(51, Kind::Es256, ORIGIN);
        let mut late = Authenticator::new(52, Kind::Es256, ORIGIN);

        // First run is claimed once, even by flows started while it was open.
        let (f1, o1) = enrol_start(&hub, &anon, serde_json::json!({ "name": "A" })).await;
        let (f2, o2) = enrol_start(&hub, &anon, serde_json::json!({ "name": "B" })).await;
        let (status, cookie, _) = enrol_finish(&hub, &anon, &f1, &o1, &mut laptop).await;
        assert_eq!(status, StatusCode::OK);
        let (status, cookie2, _) = enrol_finish(&hub, &anon, &f2, &o2, &mut late).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert!(cookie2.is_none());
        assert_eq!(writer_keys(&hub), 1);

        // A signed-in flow finishes only with the same live session.
        let owner = with_csrf(&hub, cookie.unwrap()).await;
        let other = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;
        let (flow, opts) = signed_in_enrol_start(&hub, &owner, &mut laptop).await;
        let (status, ..) = enrol_finish(&hub, &other, &flow, &opts, &mut late).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "another session");
        let (flow, opts) = signed_in_enrol_start(&hub, &other, &mut laptop).await;
        let (status, ..) = form_as(&hub, "/auth/signout", &[("csrf", &other.csrf)], &other).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, ..) = enrol_finish(&hub, &other, &flow, &opts, &mut late).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "signed out meanwhile");
        let (status, ..) = enrol_finish(&hub, &anon, &flow, &opts, &mut late).await;
        assert_eq!(status, StatusCode::FORBIDDEN);

        // A setup-link flow finishes only while that link is unused.
        let token =
            mixtape_signer::setup::issue(&hub.state, std::time::Duration::from_mins(15)).unwrap();
        let link = serde_json::json!({ "name": "D", "token": token });
        let (fa, oa) = enrol_start(&hub, &anon, link.clone()).await;
        let (fb, ob) = enrol_start(&hub, &anon, link).await;
        let (status, ..) = enrol_finish(&hub, &anon, &fa, &oa, &mut late).await;
        assert_eq!(status, StatusCode::OK);
        let mut third = Authenticator::new(53, Kind::Es256, ORIGIN);
        let (status, ..) = enrol_finish(&hub, &anon, &fb, &ob, &mut third).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "the link was used");
        assert_eq!(writer_keys(&hub), 2);
    }

    #[tokio::test]
    async fn a_passkey_that_cannot_sign_updates_is_refused_at_enrolment() {
        let hub = hub();
        let anon = Browser::default();
        let (flow, opts) = enrol_start(&hub, &anon, serde_json::json!({ "name": "Old key" })).await;
        let params = opts["publicKey"]["pubKeyCredParams"].as_array().unwrap();
        assert_eq!(params.len(), 1, "{params:?}");
        assert_eq!(params[0]["alg"], -7, "ES256 only");
        let mut rsa = Authenticator::new(61, Kind::Rs256, ORIGIN);
        let (status, cookie, body) = enrol_finish(&hub, &anon, &flow, &opts, &mut rsa).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        assert!(
            body.contains("Add a passkey that can sign (ES256 or Ed25519)"),
            "{body}"
        );
        assert!(cookie.is_none());
        assert_eq!(writer_keys(&hub), 0);
        // First run is still open for a key that can sign.
        let mut laptop = Authenticator::new(62, Kind::Es256, ORIGIN);
        let _ = first_passkey(&hub, &mut laptop).await;
    }

    /// The background sync delegation the hub holds, as `/delegation/status` tells the
    /// signed-in owner.
    async fn sync_status(hub: &Hub, browser: &Browser) -> serde_json::Value {
        let (status, _, body) = page_as(hub, "/delegation/status", browser).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        serde_json::from_str(&body).unwrap()
    }

    /// Decision 0108: after the first passkey is added, the one sign-in tap also signs a
    /// full-scope, never-expiring delegation, so background sync is on with no other tap.
    /// Pause is remembered: signing in again doesn't undo it, and Resume is one tap.
    #[tokio::test]
    #[allow(clippy::too_many_lines)] // one journey: enrol, sign in, pause, sign in, resume
    async fn one_sign_in_tap_turns_background_sync_on_for_good() {
        let hub = hub();
        let mut laptop = Authenticator::new(71, Kind::Es256, ORIGIN);

        // Enrolment asks the page to run the sign-in tap at once.
        let anon = Browser::default();
        let (flow, opts) = enrol_start(&hub, &anon, serde_json::json!({ "name": "Laptop" })).await;
        let (status, cookie, body) = enrol_finish(&hub, &anon, &flow, &opts, &mut laptop).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let enrolled: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert_eq!(enrolled["verify"], true, "{enrolled}");
        let first = with_csrf(&hub, cookie.unwrap()).await;
        assert_eq!(sync_status(&hub, &first).await["active"], false);

        // The sign-in tap: its challenge is the delegation's, and it signs the browser in.
        let (status, _, body) = call_json(
            &hub,
            "/auth/signin/start",
            &serde_json::json!({ "next": "/" }),
            &anon,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let (flow, opts) = options(&body);
        assert_eq!(opts["publicKey"]["userVerification"], "required");
        assert_eq!(
            opts["publicKey"]["allowCredentials"][0]["id"],
            laptop.id(),
            "{opts}"
        );
        let credential = laptop.assert(&opts);
        let (status, cookie, body) = call_json(
            &hub,
            "/auth/signin/finish",
            &serde_json::json!({ "flow": flow, "credential": credential }),
            &anon,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let owner = with_csrf(&hub, cookie.unwrap()).await;
        let on = sync_status(&hub, &owner).await;
        assert_eq!(on["active"], true, "{on}");
        assert_eq!(on["never_expires"], true, "{on}");
        let store = crate::delegation::DelegationStore::open(&hub.state);
        let later = crate::clients::now() + 5 * 365 * 86_400;
        assert_eq!(
            store.scope(later),
            Some(mixtape_core::release::DelegationScope::Full)
        );
        let mode = fs::metadata(hub.state.join("delegation.json"))
            .unwrap()
            .permissions();
        assert_eq!(
            std::os::unix::fs::PermissionsExt::mode(&mode) & 0o777,
            0o600
        );
        let (_, _, home) = page_as(&hub, "/", &owner).await;
        assert!(!home.contains(">Turn on sync</button>"), "{home}");

        // A wrong tap signs nothing in and turns nothing on.
        let mut stranger = Authenticator::new(72, Kind::Es256, ORIGIN);
        let (_, _, body) = call_json(
            &hub,
            "/auth/signin/start",
            &serde_json::json!({ "next": "/" }),
            &anon,
        )
        .await;
        let (flow, opts) = options(&body);
        let (status, cookie, _) = call_json(
            &hub,
            "/auth/signin/finish",
            &serde_json::json!({ "flow": flow, "credential": stranger.assert(&opts) }),
            &anon,
        )
        .await;
        assert!(status.is_client_error() && cookie.is_none(), "{status}");

        // Pause: signing in again keeps it paused.
        let (status, location, _) = form_as(
            &hub,
            "/settings/sync/pause",
            &[("csrf", &owner.csrf)],
            &owner,
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(location, "/settings#sync");
        let paused = sync_status(&hub, &owner).await;
        assert_eq!(
            (&paused["active"], &paused["paused"]),
            (&serde_json::json!(false), &serde_json::json!(true))
        );
        let again = sign_in_with(&hub, &mut laptop).await;
        let again = with_csrf(&hub, again.cookie).await;
        assert_eq!(sync_status(&hub, &again).await["paused"], true);
        let (_, _, home) = page_as(&hub, "/", &again).await;
        assert!(home.contains(r#"data-sync-notice="paused""#), "{home}");

        // Resume: one tap.
        let (status, _, body) =
            call_json(&hub, "/delegation/start", &serde_json::json!({}), &again).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let start: serde_json::Value = serde_json::from_str(&body).unwrap();
        let tap = laptop.assert(&serde_json::json!({ "publicKey": start }));
        let credential = serde_json::json!({
            "credential_id": tap["rawId"],
            "authenticator_data": tap["response"]["authenticatorData"],
            "client_data_json": tap["response"]["clientDataJSON"],
            "signature": tap["response"]["signature"],
        });
        let (status, _, body) = call_json(
            &hub,
            "/delegation/finish",
            &serde_json::json!({ "pending": start["pending"], "credential": credential }),
            &again,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let resumed = sync_status(&hub, &again).await;
        assert_eq!(
            (&resumed["active"], &resumed["paused"]),
            (&serde_json::json!(true), &serde_json::json!(false))
        );
    }

    /// Cookie sync turns on only with a fresh tap for exactly that, and the tap is spent;
    /// Revoke all needs its own.
    #[tokio::test]
    async fn cookie_sync_needs_its_own_fresh_tap() {
        let hub = hub();
        let mut laptop = Authenticator::new(43, Kind::Es256, ORIGIN);
        let owner = first_passkey(&hub, &mut laptop).await;
        let on = |grant: &str| {
            [
                ("csrf", owner.csrf.clone()),
                ("on", "1".to_owned()),
                ("grant", grant.to_owned()),
            ]
        };
        let post = |fields: [(&'static str, String); 3]| {
            let hub = &hub;
            let owner = &owner;
            async move {
                let f: Vec<(&str, &str)> = fields.iter().map(|(k, v)| (*k, v.as_str())).collect();
                form_as(hub, "/settings/cookies", &f, owner).await
            }
        };
        let is_on = || {
            fs::read(hub.state.join("settings.json"))
                .ok()
                .and_then(|b| serde_json::from_slice::<serde_json::Value>(&b).ok())
                .is_some_and(|v| v["cookies"] == true)
        };

        let (status, ..) = post(on("")).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "no tap, no cookie sync");
        // A tap for another action doesn't turn it on.
        let other = confirm(&hub, &owner, &mut laptop, "create_token")
            .await
            .unwrap();
        let (status, ..) = post(on(&other)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        let revoke = confirm(&hub, &owner, &mut laptop, "cookies_revoke_all")
            .await
            .unwrap();
        let (status, ..) = post(on(&revoke)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        assert!(!is_on());

        let grant = confirm(&hub, &owner, &mut laptop, "cookies_on")
            .await
            .unwrap();
        let (status, location, body) = post(on(&grant)).await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
        assert_eq!(location, "/settings#browser-signins");
        assert!(is_on());
        let (_, _, page) = page_as(&hub, "/", &owner).await;
        assert!(
            page.contains("href=\"/cookies\""),
            "Cookies in the nav once on"
        );

        // Off needs no tap; on again can't reuse the spent grant.
        let off = [("csrf", owner.csrf.as_str()), ("on", "0")];
        let (status, ..) = form_as(&hub, "/settings/cookies", &off, &owner).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert!(!is_on());
        let (status, ..) = post(on(&grant)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "a grant is used once");

        // Revoke all: a cookies_on tap is refused, its own tap works.
        let grant = confirm(&hub, &owner, &mut laptop, "cookies_on")
            .await
            .unwrap();
        let _ = post(on(&grant)).await;
        let wrong = confirm(&hub, &owner, &mut laptop, "cookies_on")
            .await
            .unwrap();
        let fields = [("csrf", owner.csrf.as_str()), ("grant", wrong.as_str())];
        let (status, ..) = form_as(&hub, "/cookies/revoke-all", &fields, &owner).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        let right = confirm(&hub, &owner, &mut laptop, "cookies_revoke_all")
            .await
            .unwrap();
        let fields = [("csrf", owner.csrf.as_str()), ("grant", right.as_str())];
        let (status, location, body) = form_as(&hub, "/cookies/revoke-all", &fields, &owner).await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
        assert_eq!(location, "/cookies");

        // Widening to a blocklist: another action's tap is refused, its own tap works.
        let blocklist = |grant: &str| {
            [
                ("csrf", owner.csrf.clone()),
                ("mode", "blocklist".to_owned()),
                ("grant", grant.to_owned()),
            ]
        };
        let wrong = confirm(&hub, &owner, &mut laptop, "cookies_on")
            .await
            .unwrap();
        let f = blocklist(&wrong);
        let f: Vec<(&str, &str)> = f.iter().map(|(k, v)| (*k, v.as_str())).collect();
        let (status, ..) = form_as(&hub, "/cookies/policy", &f, &owner).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let right = confirm(&hub, &owner, &mut laptop, "cookies_blocklist")
            .await
            .unwrap();
        let f = blocklist(&right);
        let f: Vec<(&str, &str)> = f.iter().map(|(k, v)| (*k, v.as_str())).collect();
        let (status, location, body) = form_as(&hub, "/cookies/policy", &f, &owner).await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
        assert_eq!(location, "/cookies#policy");
    }

    async fn run_passkey_req(
        app: &axum::Router,
        req: Request<Body>,
    ) -> (StatusCode, axum::http::HeaderMap, String) {
        let res = app.clone().oneshot(req).await.unwrap();
        let status = res.status();
        let headers = res.headers().clone();
        let bytes = to_bytes(res.into_body(), 1 << 20).await.unwrap();
        (
            status,
            headers,
            String::from_utf8_lossy(&bytes).into_owned(),
        )
    }

    fn make_passkey_only_hub(
        origin: &str,
    ) -> (tempfile::TempDir, tempfile::TempDir, AppState, axum::Router) {
        use std::time::Duration;

        let knowledge = crate::test_repo::repo(&[("AGENTS.md", "# Rules\n")]);
        let state_dir = tempfile::tempdir().unwrap();
        let sources = Sources {
            home: state_dir.path().to_path_buf(),
            knowledge: knowledge.path().to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let writer = super::Writer::open(origin, state_dir.path(), Duration::ZERO).unwrap();
        let state = AppState::new(sources, "local-hub", Vec::new(), Some(writer));
        let app = crate::router(state.clone(), crate::Access::passkey_only());
        (knowledge, state_dir, state, app)
    }

    async fn enrol_setup_passkey(
        app: &axum::Router,
        origin: &str,
        state_dir: &std::path::Path,
        key: &mut crate::test_passkey::Authenticator,
    ) -> String {
        use std::time::Duration;

        let setup_tok = mixtape_signer::setup::issue(state_dir, Duration::from_mins(15)).unwrap();
        let (status, _, start_body) = run_passkey_req(
            app,
            Request::post("/auth/enrol/start")
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    serde_json::json!({ "name": "Test key", "token": setup_tok, "grant": "" })
                        .to_string(),
                ))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{start_body}");
        let started: serde_json::Value = serde_json::from_str(&start_body).unwrap();
        let cred = key.register(&started["options"]);
        let (status, headers, finish_body) = run_passkey_req(
            app,
            Request::post("/auth/enrol/finish")
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    serde_json::json!({
                        "flow": started["flow"].as_str().unwrap(),
                        "credential": cred
                    })
                    .to_string(),
                ))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{finish_body}");
        headers
            .get(header::SET_COOKIE)
            .and_then(|v| v.to_str().ok())
            .expect("enrol_finish sets cookie")
            .to_owned()
    }

    #[tokio::test]
    async fn local_http_passkey_ceremonies_use_non_secure_cookie_and_omit_hsts() {
        use axum::http::HeaderMap;

        use crate::test_passkey::{Authenticator, Kind};

        let origin = "http://localhost:7443";
        let (_k, state_dir, state, app) = make_passkey_only_hub(origin);

        // Unauthenticated GET / redirects to /signin?next=/ and omits HSTS.
        let (status, headers, _) =
            run_passkey_req(&app, Request::get("/").body(Body::empty()).unwrap()).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(
            headers.get(header::LOCATION).and_then(|v| v.to_str().ok()),
            Some("/signin?next=/")
        );
        assert!(headers.get(header::STRICT_TRANSPORT_SECURITY).is_none());

        // Enrolment emits `mixtape=...; HttpOnly; SameSite=Strict` (NO Secure, NO __Host-).
        let mut key = Authenticator::new(11, Kind::Es256, origin);
        let set_cookie = enrol_setup_passkey(&app, origin, state_dir.path(), &mut key).await;
        assert!(set_cookie.starts_with("mixtape="), "{set_cookie}");
        assert!(!set_cookie.contains("__Host-"), "{set_cookie}");
        assert!(!set_cookie.contains("Secure"), "{set_cookie}");
        assert!(set_cookie.contains("HttpOnly"), "{set_cookie}");
        assert!(set_cookie.contains("SameSite=Strict"), "{set_cookie}");
        let id = set_cookie
            .strip_prefix("mixtape=")
            .unwrap()
            .split(';')
            .next()
            .unwrap()
            .to_owned();
        let cookie_hdr = format!("mixtape={id}");

        // Valid `mixtape=` loads GET / 200 OK; `__Host-mixtape=` is rejected.
        let (status, headers, _) = run_passkey_req(
            &app,
            Request::get("/")
                .header(header::COOKIE, &cookie_hdr)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(headers.get(header::STRICT_TRANSPORT_SECURITY).is_none());
        let (status, _, _) = run_passkey_req(
            &app,
            Request::get("/")
                .header(header::COOKIE, format!("__Host-mixtape={id}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);

        // Authenticated POST and sign-out work with `mixtape=`.
        let mut ch = HeaderMap::new();
        ch.insert(header::COOKIE, cookie_hdr.parse().unwrap());
        let csrf = state
            .writer
            .as_ref()
            .unwrap()
            .auth
            .session(&ch)
            .unwrap()
            .csrf;
        let (status, headers, _) = run_passkey_req(
            &app,
            Request::post("/settings")
                .header(header::COOKIE, &cookie_hdr)
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={csrf}&push_after_save=1")))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(
            headers.get(header::LOCATION).and_then(|v| v.to_str().ok()),
            Some("/settings?flash=saved")
        );

        let (status, headers, _) = run_passkey_req(
            &app,
            Request::post("/auth/signout")
                .header(header::COOKIE, &cookie_hdr)
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={csrf}")))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(
            headers
                .get(header::SET_COOKIE)
                .and_then(|v| v.to_str().ok()),
            Some("mixtape=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0")
        );
    }

    #[tokio::test]
    async fn local_http_signin_and_app_handoff_emit_non_secure_cookie() {
        use axum::http::HeaderMap;

        use crate::test_passkey::{Authenticator, Kind};

        let origin = "http://localhost:7443";
        let (_k, state_dir, state, app) = make_passkey_only_hub(origin);
        let mut key = Authenticator::new(13, Kind::Es256, origin);
        let _ = enrol_setup_passkey(&app, origin, state_dir.path(), &mut key).await;

        let (status, _, start_body) = run_passkey_req(
            &app,
            Request::post("/auth/signin/start")
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(r#"{"next":"/"}"#))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{start_body}");
        let started: serde_json::Value = serde_json::from_str(&start_body).unwrap();
        let finish_payload = serde_json::json!({
            "flow": started["flow"].as_str().unwrap(),
            "credential": key.assert(&started["options"]),
        });
        let (status, headers, finish_body) = run_passkey_req(
            &app,
            Request::post("/auth/signin/finish")
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(finish_payload.to_string()))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{finish_body}");
        let signin_cookie = headers[header::SET_COOKIE].to_str().unwrap();
        assert!(signin_cookie.starts_with("mixtape="), "{signin_cookie}");
        assert!(!signin_cookie.contains("__Host-"), "{signin_cookie}");
        assert!(!signin_cookie.contains("Secure"), "{signin_cookie}");
        let pair = signin_cookie.split(';').next().unwrap();
        let (status, _, _) = run_passkey_req(
            &app,
            Request::get("/")
                .header(header::COOKIE, pair)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK);

        // Desktop app hand-off poll emits `mixtape=` without `Secure` too.
        let (status, _, app_start_body) = run_passkey_req(
            &app,
            Request::post("/auth/app/start")
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(r#"{"next":"/"}"#))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{app_start_body}");
        let app_started: serde_json::Value = serde_json::from_str(&app_start_body).unwrap();
        let approve_id = app_started["approve"]
            .as_str()
            .unwrap()
            .rsplit('/')
            .next()
            .unwrap();
        let mut fh = HeaderMap::new();
        fh.insert(header::COOKIE, pair.parse().unwrap());
        let w = state.writer.as_ref().unwrap();
        let (sess_key, sess) = w.auth.session_with_key(&fh).unwrap();
        let grant = w.auth.grant(&sess_key, &format!("app_signin:{approve_id}"));
        let (status, _, body) = run_passkey_req(
            &app,
            Request::post(format!("/auth/app/approve/{approve_id}"))
                .header(header::COOKIE, pair)
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={}&grant={grant}", sess.csrf)))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let poll_payload = serde_json::json!({ "poll": app_started["poll"].as_str().unwrap() });
        let (status, headers, poll_body) = run_passkey_req(
            &app,
            Request::post("/auth/app/poll")
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(poll_payload.to_string()))
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{poll_body}");
        let poll_cookie = headers[header::SET_COOKIE].to_str().unwrap();
        assert!(poll_cookie.starts_with("mixtape="), "{poll_cookie}");
        assert!(!poll_cookie.contains("__Host-"), "{poll_cookie}");
        assert!(!poll_cookie.contains("Secure"), "{poll_cookie}");
    }

    #[tokio::test]
    async fn https_passkey_ceremony_emits_host_secure_cookie_hsts_and_rejects_plain_cookie() {
        use crate::test_passkey::{Authenticator, Kind};

        let origin = "https://hub.test";
        let (_k, state_dir, _state, app) = make_passkey_only_hub(origin);
        let mut key = Authenticator::new(12, Kind::Es256, origin);
        let set_cookie = enrol_setup_passkey(&app, origin, state_dir.path(), &mut key).await;
        assert!(set_cookie.starts_with("__Host-mixtape="), "{set_cookie}");
        assert!(set_cookie.contains("Secure"), "{set_cookie}");
        assert!(set_cookie.contains("HttpOnly"), "{set_cookie}");
        assert!(set_cookie.contains("SameSite=Strict"), "{set_cookie}");
        let id = set_cookie
            .strip_prefix("__Host-mixtape=")
            .unwrap()
            .split(';')
            .next()
            .unwrap();

        let (status, headers, _) = run_passkey_req(
            &app,
            Request::get("/")
                .header(header::COOKIE, format!("__Host-mixtape={id}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(
            headers
                .get(header::STRICT_TRANSPORT_SECURITY)
                .and_then(|v| v.to_str().ok()),
            Some("max-age=31536000")
        );

        let (status, _, _) = run_passkey_req(
            &app,
            Request::get("/")
                .header(header::COOKIE, format!("mixtape={id}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(
            status,
            StatusCode::SEE_OTHER,
            "https hub must reject insecure mixtape= cookie"
        );
    }
}
