//! Phase 2: passkey sign-in, settings, and editing skills, memory and instructions.
//!
//! Every save is one git commit of one file (strategy: nothing is lost). Writes need a
//! passkey session, its CSRF token and a same-origin request.

mod confirm;
mod editor;
mod passkeys;
mod settings;

#[cfg(test)]
mod tests;

use std::path::PathBuf;
use std::sync::{Arc, Mutex};

use axum::http::{HeaderMap, StatusCode, header};
use axum::response::{IntoResponse, Response};
use mixtape_signer::{PublicKeyCredential, Signer};
use serde::{Deserialize, Serialize};

use crate::auth::{self, Auth};
use crate::views::Page;
use crate::{AppError, AppState};

pub(crate) use crate::change::CsrfOnly as CsrfForm;
pub(crate) use confirm::{
    CONFIRM_HUB_UPDATE, CONFIRM_IMPORT_ALL_SKILLS, CONFIRM_IMPORT_REMOTE_HOOK,
    CONFIRM_IMPORT_TOOL_SKILL, CONFIRM_PASSKEY_WINDOW, confirm_finish, confirm_start,
    known_confirm_action,
};
pub use editor::EditForm;
pub(crate) use editor::{
    EditPage, edit_instructions, edit_memory, edit_skill, note_for, preview_markdown,
    save_instructions, save_memory, save_skill,
};
pub(crate) use passkeys::{
    enrol_finish, enrol_start, setup_link, signin_finish, signin_page, signin_start, signout,
    signout_everywhere,
};
pub(crate) use settings::{
    create_token, lock_passkey_verification, remove_key, remove_token, save_passkey_window,
    settings_page, settings_save, settings_saved,
};

/// JSON response returned when starting a WebAuthn enrolment, sign-in, or confirmation ceremony.
#[derive(Serialize)]
struct Started<T: Serialize> {
    flow: String,
    options: T,
}

/// JSON request body finishing a WebAuthn sign-in or sensitive-action confirmation ceremony.
#[derive(Deserialize)]
pub(crate) struct SignInFinish {
    flow: String,
    credential: PublicKeyCredential,
}

/// A newly created CLI token held in memory long enough to show once on Settings.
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
    /// it holds the raw token, and is dropped unshown after `NEW_TOKEN_TTL`.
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

    fn take_new_token(&self, session_key: &str) -> Option<NewToken> {
        self.new_tokens.lock().ok().and_then(|mut pending| {
            pending.retain(|_, t| t.fresh());
            pending.remove(session_key)
        })
    }

    fn store_new_token(&self, session_key: String, token: NewToken) {
        if let Ok(mut pending) = self.new_tokens.lock() {
            pending.retain(|_, t| t.fresh());
            pending.insert(session_key, token);
        }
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

/// The CSRF token a page's script sends in its header.
pub(crate) fn csrf_header(headers: &HeaderMap) -> &str {
    headers
        .get("x-mixtape-csrf")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default()
}

pub(crate) fn wants_json(headers: &HeaderMap) -> bool {
    headers
        .get(header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.contains("application/json"))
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

/// Minutes as people read them: "45 min", "2 h", "11 h 56 min".
#[must_use]
pub fn hours_minutes(minutes: u64) -> String {
    match (minutes / 60, minutes % 60) {
        (0, m) => format!("{m} min"),
        (h, 0) => format!("{h} h"),
        (h, m) => format!("{h} h {m} min"),
    }
}
