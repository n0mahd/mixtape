//! Passkey sign-in for writes (decision 0016).
//!
//! Reading needs only the owner's Tailscale login. Changing anything also needs a session
//! from a passkey sign-in: a `__Host-` cookie (`Secure`, `HttpOnly`, `SameSite=Strict`) on
//! HTTPS hubs — or a plain `mixtape` cookie (`HttpOnly`, `SameSite=Strict`, no `Secure`)
//! strictly on `http://localhost` hubs where Apple `WebKit` refuses `Secure` cookies over
//! plain HTTP — a CSRF token per session, and a request whose Origin is the hub's own.

use std::collections::{HashMap, VecDeque};
use std::path::Path;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use sha2::{Digest as _, Sha256};

use axum::http::{HeaderMap, HeaderValue, header};
use mixtape_signer::{PasskeyAuthentication, PasskeyRegistration};

pub const COOKIE: &str = "__Host-mixtape";
/// Session cookie name used ONLY on exact `http://localhost` / `http://localhost:<port>`
/// hubs, where Apple `WebKit` (`WKWebView` / Safari) refuses `Secure` and `__Host-` cookies
/// over plain HTTP.
pub const LOCAL_COOKIE: &str = "mixtape";
const SESSION_TTL: Duration = Duration::from_hours(24);

/// Whether `origin` is an exact `http://localhost` or `http://localhost:<port>` origin
/// (exact scheme `"http"` and exact host `"localhost"`, with no userinfo, path, query, or
/// fragment). Returns `false` for all `https://` origins and everything else.
#[must_use]
pub fn is_local_http_origin(origin: &str) -> bool {
    let Some(rest) = origin.strip_prefix("http://localhost") else {
        return false;
    };
    if rest.is_empty() {
        return true;
    }
    let Some(port) = rest.strip_prefix(':') else {
        return false;
    };
    !port.is_empty()
        && !port.starts_with('0')
        && port.bytes().all(|b| b.is_ascii_digit())
        && port.parse::<u16>().is_ok()
}
/// Default sensitive-action passkey verification window (24 hours).
pub const VERIFY_TTL: Duration = Duration::from_hours(24);
/// Default sensitive-action passkey verification window in seconds.
pub const DEFAULT_VERIFY_TTL_SECS: u64 = VERIFY_TTL.as_secs();
/// Allowlisted sensitive-action passkey verification windows (in seconds) with UI labels.
pub const VERIFY_TTL_OPTIONS: &[(u64, &str)] = &[
    (0, "Always ask"),
    (3_600, "1 hour"),
    (28_800, "8 hours"),
    (86_400, "24 hours"),
    (604_800, "7 days"),
];

/// Whether `secs` is one of the allowlisted sensitive-action verification windows.
#[must_use]
pub fn is_allowed_verify_ttl(secs: u64) -> bool {
    VERIFY_TTL_OPTIONS.iter().any(|(s, _)| *s == secs)
}

/// Human-readable label for a configured verification window (`None` for `0` / `Always ask`).
#[must_use]
pub fn verify_ttl_label(secs: u64) -> Option<&'static str> {
    if secs == 0 {
        return None;
    }
    VERIFY_TTL_OPTIONS
        .iter()
        .find_map(|&(s, label)| (s == secs).then_some(label))
}

/// Error returned by [`Auth::update_verify_ttl`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum WindowUpdateError {
    /// Duration is not in [`VERIFY_TTL_OPTIONS`].
    Invalid,
    /// Lengthening the window requires a valid passkey confirmation grant.
    NeedsConfirm,
    /// Session store lock could not be acquired.
    Unavailable,
}

const fn default_verify_ttl_secs() -> u64 {
    DEFAULT_VERIFY_TTL_SECS
}
const FLOW_TTL: Duration = Duration::from_mins(5);
/// How long a confirmation grant stands for the one action it was made for.
const GRANT_TTL: Duration = Duration::from_mins(2);

/// A random token: two v4 UUIDs, 244 random bits.
#[must_use]
pub fn token() -> String {
    format!(
        "{}{}",
        uuid::Uuid::new_v4().simple(),
        uuid::Uuid::new_v4().simple()
    )
}

/// A signed-in session.
#[derive(Clone, Debug, serde::Serialize, serde::Deserialize)]
pub struct Session {
    pub csrf: String,
    /// Unix seconds. Wall-clock, not `Instant`, so a session outlives a hub restart.
    expires: u64,
    /// The passkey (credential id) that opened this session; removing it ends it.
    #[serde(default)]
    pub credential: String,
    /// Shown once on the next page, such as "A passkey was added: …".
    #[serde(default, skip_serializing_if = "Option::is_none")]
    notice: Option<String>,
    /// Unix seconds until which sensitive actions in this session need no extra passkey tap.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    verified_until: Option<u64>,
}

/// On-disk state persisted in `sessions.json`.
#[derive(Clone, Debug, serde::Serialize, serde::Deserialize)]
struct SessionStore {
    #[serde(default)]
    sessions: HashMap<String, Session>,
    #[serde(default = "default_verify_ttl_secs")]
    verify_ttl_secs: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    owner_verified_until: Option<u64>,
}

impl Default for SessionStore {
    fn default() -> Self {
        Self {
            sessions: HashMap::new(),
            verify_ttl_secs: DEFAULT_VERIFY_TTL_SECS,
            owner_verified_until: None,
        }
    }
}

/// Structured v2 `sessions.json` shape (`sessions` required, no unknown fields) so legacy
/// flat `HashMap<String, Session>` files never match it accidentally.
#[derive(serde::Deserialize)]
#[serde(deny_unknown_fields)]
struct StoredSessionsV2 {
    sessions: HashMap<String, Session>,
    #[serde(default = "default_verify_ttl_secs")]
    verify_ttl_secs: u64,
    #[serde(default)]
    owner_verified_until: Option<u64>,
}

#[derive(serde::Deserialize)]
#[serde(untagged)]
enum StoredSessions {
    V2(StoredSessionsV2),
    Legacy(HashMap<String, Session>),
}

/// Sessions (and OAuth bearer tokens) are kept under the SHA-256 of their raw token, so
/// files on disk can't be replayed as credentials.
pub(crate) fn stored_key(id: &str) -> String {
    Sha256::digest(id.as_bytes())
        .iter()
        .fold(String::with_capacity(64), |mut out, b| {
            use std::fmt::Write as _;
            let _ = write!(out, "{b:02x}");
            out
        })
}

/// A passkey ceremony in progress, between its start and finish requests.
#[allow(
    missing_debug_implementations,
    reason = "holds WebAuthn state that must not be logged"
)]
pub enum Flow {
    Enrol {
        state: Box<PasskeyRegistration>,
        name: String,
        /// Who is enrolling: the Tailscale login, "setup link" or "signed in".
        added_by: String,
        /// What allowed the enrolment to start; finishing checks the same thing again.
        authority: Authority,
    },
    SignIn {
        state: Box<PasskeyAuthentication>,
        next: String,
    },
    /// A sign-in whose one passkey tap also signs a full-scope background sync delegation
    /// (decision 0108): the challenge is the delegation's, `pending` its ceremony in
    /// [`crate::delegation::DelegationStore`], bound to `bind`.
    SignInSync {
        pending: String,
        bind: String,
        next: String,
    },
    /// A fresh tap from an enrolled passkey for one sensitive action.
    Confirm {
        state: Box<PasskeyAuthentication>,
        action: String,
        /// The session (its key) that asked; only it can finish.
        session: String,
    },
}

/// What allowed an enrolment to start.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Authority {
    /// No passkey yet, inside the first-run window.
    FirstRun,
    /// A setup link from `mixtape-hub setup`, by its token.
    SetupLink(String),
    /// A signed-in session, by its key, with a fresh tap from an enrolled passkey.
    Session(String),
}

struct Grant {
    session: String,
    action: String,
    expires: Instant,
}

struct PendingFlow {
    flow: Flow,
    expires: Instant,
}

/// At most this many passkey ceremonies, and as many taps, wait at once: memory stays
/// bounded however often a page asks for one.
const MAX_PENDING: usize = 64;

/// Drops what has expired from `map`, then the entries that expire soonest (the oldest:
/// every entry gets the same time to live) until one more fits under [`MAX_PENDING`].
fn make_room<V>(map: &mut HashMap<String, V>, now: Instant, expires: impl Fn(&V) -> Instant) {
    map.retain(|_, v| expires(v) > now);
    while map.len() >= MAX_PENDING {
        let Some(oldest) = map
            .iter()
            .min_by_key(|(_, v)| expires(v))
            .map(|(k, _)| k.clone())
        else {
            break;
        };
        map.remove(&oldest);
    }
}

/// Sliding window for unauthenticated auth & setup rate limits.
pub const RATE_WINDOW: Duration = Duration::from_secs(60);
/// Per-minute limits per endpoint bucket (generous for legitimate human & parallel E2E
/// flows while capping abusive bursts and brute-force attempts).
pub const LIMIT_SIGNIN_START: usize = 30;
pub const LIMIT_SIGNIN_FINISH: usize = 30;
pub const LIMIT_ENROL_START: usize = 20;
pub const LIMIT_ENROL_FINISH: usize = 20;
pub const LIMIT_SETUP_LINK: usize = 20;
pub const LIMIT_APP_START: usize = 20;
/// Desktop sign-in polls every 1.5 s (~40/min per app window); 120/min allows up to 3
/// concurrent handoffs while still capping abusive polling floods.
pub const LIMIT_APP_POLL: usize = 120;

/// Per-bucket sliding-window rate limiter (in memory).
#[derive(Debug, Default)]
pub struct RateLimits {
    buckets: Mutex<HashMap<&'static str, VecDeque<Instant>>>,
}

impl RateLimits {
    /// Records one attempt in `bucket` if fewer than `limit` occurred within `window`.
    /// Returns `true` when permitted, `false` when the caller should get `429`.
    pub fn allow(&self, bucket: &'static str, limit: usize, window: Duration) -> bool {
        let Ok(mut map) = self.buckets.lock() else {
            return false;
        };
        let now = Instant::now();
        let entries = map.entry(bucket).or_default();
        while entries
            .front()
            .is_some_and(|t| now.saturating_duration_since(*t) >= window)
        {
            entries.pop_front();
        }
        if entries.len() >= limit {
            return false;
        }
        entries.push_back(now);
        true
    }
}

/// Sessions and passkey ceremonies. Sessions are saved to `sessions.json` in the hub's
/// state folder (0600, hashed ids) so restarting or redeploying the hub doesn't sign the
/// owner out; ceremonies stay in memory, since they last minutes.
///
/// Privileged ceremonies (`Flow::Enrol`, `Flow::Confirm`) are kept in a separate bounded
/// map from unauthenticated sign-in ceremonies (`Flow::SignIn`, `Flow::SignInSync`) so
/// flooding `/auth/signin/start` can never evict an active owner enrolment or confirmation.
pub struct Auth {
    store: Mutex<SessionStore>,
    privileged_flows: Mutex<HashMap<String, PendingFlow>>,
    signin_flows: Mutex<HashMap<String, PendingFlow>>,
    grants: Mutex<HashMap<String, Grant>>,
    /// Sliding-window rate limits for unauthenticated `/auth/*` and `/setup/*` endpoints.
    pub limits: RateLimits,
    /// Desktop app sign-ins waiting for the owner's browser (decision "The desktop app shows the hub itself and signs in through the browser").
    pub handoffs: crate::app_signin::Handoffs,
    /// Desktop app sensitive-action confirmations waiting for a browser passkey tap.
    pub confirm_handoffs: crate::app_signin::ConfirmHandoffs,
    /// True (default) for HTTPS hubs (`__Host-mixtape`, `Secure`); false ONLY for
    /// `http://localhost` hubs (`mixtape`, no `Secure`).
    secure_cookie: bool,
    file: Option<crate::json_store::JsonFile>,
}

impl std::fmt::Debug for Auth {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Auth")
    }
}

impl Default for Auth {
    fn default() -> Self {
        Self::new()
    }
}

impl Auth {
    /// Sessions in memory only.
    #[must_use]
    pub fn new() -> Self {
        Self {
            store: Mutex::new(SessionStore::default()),
            privileged_flows: Mutex::new(HashMap::new()),
            signin_flows: Mutex::new(HashMap::new()),
            grants: Mutex::new(HashMap::new()),
            limits: RateLimits::default(),
            handoffs: crate::app_signin::Handoffs::default(),
            confirm_handoffs: crate::app_signin::ConfirmHandoffs::default(),
            secure_cookie: true,
            file: None,
        }
    }

    /// Sessions saved in `state_dir/sessions.json`, loading any still live.
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let file = crate::json_store::JsonFile::new(state_dir.join("sessions.json")).compact();
        let now = crate::clients::now();
        let mut store = match file.load_optional::<StoredSessions>() {
            Some(StoredSessions::V2(v2)) => SessionStore {
                sessions: v2.sessions,
                verify_ttl_secs: if is_allowed_verify_ttl(v2.verify_ttl_secs) {
                    v2.verify_ttl_secs
                } else {
                    DEFAULT_VERIFY_TTL_SECS
                },
                owner_verified_until: v2.owner_verified_until,
            },
            Some(StoredSessions::Legacy(sessions)) => {
                let owner_verified_until = sessions
                    .values()
                    .filter(|s| s.expires > now && !s.credential.is_empty())
                    .filter_map(|s| s.verified_until)
                    .filter(|&u| u > now)
                    .max();
                SessionStore {
                    sessions,
                    verify_ttl_secs: DEFAULT_VERIFY_TTL_SECS,
                    owner_verified_until,
                }
            }
            None => SessionStore::default(),
        };
        // Every session names the passkey that opened it, so removing a key can end them.
        store
            .sessions
            .retain(|_, s| s.expires > now && !s.credential.is_empty());
        if store.verify_ttl_secs == 0 {
            store.owner_verified_until = None;
            for s in store.sessions.values_mut() {
                s.verified_until = None;
            }
        } else if store.owner_verified_until.is_some_and(|u| u <= now) {
            store.owner_verified_until = None;
        }
        Self {
            store: Mutex::new(store),
            privileged_flows: Mutex::new(HashMap::new()),
            signin_flows: Mutex::new(HashMap::new()),
            grants: Mutex::new(HashMap::new()),
            limits: RateLimits::default(),
            handoffs: crate::app_signin::Handoffs::default(),
            confirm_handoffs: crate::app_signin::ConfirmHandoffs::default(),
            secure_cookie: true,
            file: Some(file),
        }
    }

    /// Configures whether session cookies require `Secure` and the `__Host-` prefix.
    /// Defaults to `true`; pass `false` ONLY for exact `http://localhost` origins.
    #[must_use]
    pub const fn with_secure_cookie(mut self, secure: bool) -> Self {
        self.secure_cookie = secure;
        self
    }

    /// The session cookie name accepted and emitted by this hub (`__Host-mixtape` on HTTPS,
    /// `mixtape` only on `http://localhost`).
    #[must_use]
    pub const fn cookie_name(&self) -> &'static str {
        if self.secure_cookie {
            COOKIE
        } else {
            LOCAL_COOKIE
        }
    }

    /// Formats a `Set-Cookie` header value for session `id` matching this hub's transport.
    #[must_use]
    pub fn set_cookie(&self, id: &str) -> HeaderValue {
        let raw = if self.secure_cookie {
            format!(
                "{COOKIE}={id}; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age={}",
                SESSION_TTL.as_secs()
            )
        } else {
            format!(
                "{LOCAL_COOKIE}={id}; Path=/; HttpOnly; SameSite=Strict; Max-Age={}",
                SESSION_TTL.as_secs()
            )
        };
        HeaderValue::from_str(&raw).unwrap_or_else(|_| HeaderValue::from_static(""))
    }

    /// Formats a `Set-Cookie` header value that clears this hub's session cookie.
    #[must_use]
    pub const fn clear_cookie(&self) -> HeaderValue {
        if self.secure_cookie {
            HeaderValue::from_static(
                "__Host-mixtape=; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=0",
            )
        } else {
            HeaderValue::from_static("mixtape=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0")
        }
    }

    fn save(&self, store: &SessionStore) {
        let Some(file) = &self.file else { return };
        if let Err(e) = file.save(store) {
            tracing::warn!("couldn't save sessions: {e}");
        }
    }

    pub fn start_flow(&self, flow: Flow) -> String {
        let id = token();
        let bucket = match &flow {
            Flow::Enrol { .. } | Flow::Confirm { .. } => &self.privileged_flows,
            Flow::SignIn { .. } | Flow::SignInSync { .. } => &self.signin_flows,
        };
        if let Ok(mut flows) = bucket.lock() {
            let now = Instant::now();
            make_room(&mut flows, now, |f| f.expires);
            flows.insert(
                id.clone(),
                PendingFlow {
                    flow,
                    expires: now + FLOW_TTL,
                },
            );
        }
        id
    }

    /// Takes a ceremony by id; each can be finished once.
    pub fn take_flow(&self, id: &str) -> Option<Flow> {
        let pending = self
            .privileged_flows
            .lock()
            .ok()
            .and_then(|mut flows| flows.remove(id))
            .or_else(|| {
                self.signin_flows
                    .lock()
                    .ok()
                    .and_then(|mut flows| flows.remove(id))
            })?;
        (pending.expires > Instant::now()).then_some(pending.flow)
    }

    /// Starts a session opened by passkey `credential` and returns its cookie token.
    /// `notice` is shown once on the first page it opens. Because sign-in is a verified
    /// passkey tap, it also refreshes the owner's sensitive-action verification window when
    /// `verify_ttl_secs > 0`.
    pub fn sign_in(&self, credential: &str, notice: Option<String>) -> String {
        let id = token();
        if let Ok(mut store) = self.store.lock() {
            let now = crate::clients::now();
            store.sessions.retain(|_, s| s.expires > now);
            let verified_until =
                (store.verify_ttl_secs > 0).then(|| now.saturating_add(store.verify_ttl_secs));
            if let Some(until) = verified_until {
                store.owner_verified_until = Some(until);
                for s in store.sessions.values_mut() {
                    s.verified_until = Some(until);
                }
            }
            store.sessions.insert(
                stored_key(&id),
                Session {
                    csrf: token(),
                    expires: now + SESSION_TTL.as_secs(),
                    credential: credential.to_owned(),
                    notice,
                    verified_until,
                },
            );
            self.save(&store);
        }
        id
    }

    pub fn sign_out(&self, headers: &HeaderMap) {
        if let (Some(id), Ok(mut store)) = (cookie(headers, self.cookie_name()), self.store.lock())
            && store.sessions.remove(&stored_key(&id)).is_some()
        {
            self.save(&store);
        }
    }

    /// Ends every session opened by passkey `credential`. Returns how many ended.
    pub fn end_sessions_of(&self, credential: &str) -> usize {
        self.end_where(|s| s.credential == credential)
    }

    /// Ends every session, this one included, and clears sensitive-action verification,
    /// pending single-use grants, and desktop confirm hand-offs.
    pub fn end_all(&self) -> usize {
        let Ok(mut store) = self.store.lock() else {
            return 0;
        };
        let ended = store.sessions.len();
        let had_verified = store.owner_verified_until.is_some();
        store.sessions.clear();
        store.owner_verified_until = None;
        if ended > 0 || had_verified {
            self.save(&store);
        }
        drop(store);
        if let Ok(mut grants) = self.grants.lock() {
            grants.clear();
        }
        self.confirm_handoffs.clear();
        ended
    }

    fn end_where(&self, ends: impl Fn(&Session) -> bool) -> usize {
        let Ok(mut store) = self.store.lock() else {
            return 0;
        };
        let before = store.sessions.len();
        store.sessions.retain(|_, s| !ends(s));
        let ended = before - store.sessions.len();
        if ended > 0 {
            self.save(&store);
        }
        if let Ok(mut grants) = self.grants.lock() {
            grants.retain(|_, g| store.sessions.contains_key(&g.session));
        }
        ended
    }

    /// The key and session behind this request's cookie, if it's live.
    #[must_use]
    pub fn session_with_key(&self, headers: &HeaderMap) -> Option<(String, Session)> {
        let id = cookie(headers, self.cookie_name())?;
        let key = stored_key(&id);
        let store = self.store.lock().ok()?;
        store
            .sessions
            .get(&key)
            .filter(|s| s.expires > crate::clients::now())
            .cloned()
            .map(|s| (key, s))
    }

    /// The session behind this request's cookie, if it's live.
    #[must_use]
    pub fn session(&self, headers: &HeaderMap) -> Option<Session> {
        self.session_with_key(headers).map(|(_, s)| s)
    }

    /// The key of the live session behind this request, which flows and grants are bound to.
    #[must_use]
    pub fn session_key(&self, headers: &HeaderMap) -> Option<String> {
        self.session_with_key(headers).map(|(k, _)| k)
    }

    /// Whether a previously resolved session key is still live and unexpired.
    #[must_use]
    pub(crate) fn has_session_key(&self, key: &str) -> bool {
        self.store.lock().is_ok_and(|store| {
            store
                .sessions
                .get(key)
                .is_some_and(|s| s.expires > crate::clients::now())
        })
    }

    /// The session's one-time notice, which is then gone.
    pub fn take_notice(&self, headers: &HeaderMap) -> Option<String> {
        let id = cookie(headers, self.cookie_name())?;
        let mut store = self.store.lock().ok()?;
        let notice = store.sessions.get_mut(&stored_key(&id))?.notice.take()?;
        self.save(&store);
        Some(notice)
    }

    /// Configured sensitive-action passkey verification window in seconds (`0` = always ask).
    #[must_use]
    pub fn verify_ttl_secs(&self) -> u64 {
        self.store
            .lock()
            .map_or(DEFAULT_VERIFY_TTL_SECS, |s| s.verify_ttl_secs)
    }

    fn apply_verify_ttl(store: &mut SessionStore, secs: u64, now: u64) {
        store.verify_ttl_secs = secs;
        if secs == 0 {
            store.owner_verified_until = None;
            for s in store.sessions.values_mut() {
                s.verified_until = None;
            }
        } else {
            let max_until = now.saturating_add(secs);
            store.owner_verified_until = store
                .owner_verified_until
                .filter(|&u| u > now)
                .map(|u| u.min(max_until));
            for s in store.sessions.values_mut() {
                s.verified_until = s
                    .verified_until
                    .filter(|&u| u > now)
                    .map(|u| u.min(max_until));
            }
        }
    }

    /// Updates the sensitive-action passkey verification window (must be in
    /// [`VERIFY_TTL_OPTIONS`]), persists it, and clamps any active verification window to at
    /// most `now + secs` (or clears it when `secs == 0`). Production callers use
    /// [`Self::update_verify_ttl`], which enforces passkey confirmation on lengthening.
    #[cfg(test)]
    fn set_verify_ttl(&self, secs: u64) -> Result<(), &'static str> {
        if !is_allowed_verify_ttl(secs) {
            return Err("Choose Always ask, 1 hour, 8 hours, 24 hours, or 7 days.");
        }
        let Ok(mut store) = self.store.lock() else {
            return Err("Session store unavailable.");
        };
        Self::apply_verify_ttl(&mut store, secs, crate::clients::now());
        self.save(&store);
        Ok(())
    }

    /// Atomically checks whether `secs` lengthens the current verification window and applies
    /// the change under the store lock, preventing TOCTOU races between reading the current
    /// window and persisting the update. Lengthening consumes a single-use `action` grant for
    /// `session_key`; shortening or keeping applies immediately and consumes any unused grant.
    ///
    /// # Errors
    /// [`WindowUpdateError::Invalid`] if `secs` is not allowlisted,
    /// [`WindowUpdateError::NeedsConfirm`] if lengthening without a valid grant, or
    /// [`WindowUpdateError::Unavailable`] if the store lock is unavailable.
    pub fn update_verify_ttl(
        &self,
        secs: u64,
        session_key: &str,
        grant: &str,
        action: &str,
    ) -> Result<(), WindowUpdateError> {
        if !is_allowed_verify_ttl(secs) {
            return Err(WindowUpdateError::Invalid);
        }
        let Ok(mut store) = self.store.lock() else {
            return Err(WindowUpdateError::Unavailable);
        };
        if secs > store.verify_ttl_secs {
            if !self.use_grant(grant, session_key, action) {
                return Err(WindowUpdateError::NeedsConfirm);
            }
        } else if !grant.is_empty() {
            let _ = self.use_grant(grant, session_key, action);
        }
        Self::apply_verify_ttl(&mut store, secs, crate::clients::now());
        self.save(&store);
        Ok(())
    }

    /// Immediately clears sensitive-action verification across every active session and the
    /// shared owner window, invalidates all pending single-use confirmation grants and
    /// desktop confirm hand-offs, and persists the locked state.
    pub fn lock_verification(&self) {
        if let Ok(mut store) = self.store.lock() {
            store.owner_verified_until = None;
            for s in store.sessions.values_mut() {
                s.verified_until = None;
            }
            self.save(&store);
        }
        if let Ok(mut grants) = self.grants.lock() {
            grants.clear();
        }
        self.confirm_handoffs.clear();
    }

    /// Marks the owner (both `owner_verified_until` and every live session) as freshly
    /// passkey-verified for the configured verification window, when `session_key` is live.
    pub fn mark_verified(&self, session_key: &str) {
        if let Ok(mut store) = self.store.lock() {
            let now = crate::clients::now();
            if store
                .sessions
                .get(session_key)
                .is_none_or(|s| s.expires <= now)
            {
                return;
            }
            let until =
                (store.verify_ttl_secs > 0).then(|| now.saturating_add(store.verify_ttl_secs));
            store.owner_verified_until = until;
            for s in store.sessions.values_mut() {
                if s.expires > now {
                    s.verified_until = until;
                }
            }
            self.save(&store);
        }
    }

    /// Whether `session_key` is live and covered by an active sensitive-action verification
    /// window (`verify_ttl_secs > 0` and either this session or the shared owner window is
    /// still valid).
    #[must_use]
    pub fn is_verified(&self, session_key: &str) -> bool {
        self.verified_remaining_secs(session_key).is_some()
    }

    /// Seconds remaining in the active sensitive-action verification window for
    /// `session_key`, or `None` when locked, expired, or set to `Always ask`.
    #[must_use]
    pub fn verified_remaining_secs(&self, session_key: &str) -> Option<u64> {
        let store = self.store.lock().ok()?;
        if store.verify_ttl_secs == 0 {
            return None;
        }
        let now = crate::clients::now();
        let s = store
            .sessions
            .get(session_key)
            .filter(|s| s.expires > now)?;
        let until = [s.verified_until, store.owner_verified_until]
            .into_iter()
            .flatten()
            .max()?;
        (until > now).then(|| until - now)
    }

    #[cfg(test)]
    pub(crate) fn expire_verification(&self, session_key: &str) {
        if let Ok(mut store) = self.store.lock() {
            let expired = crate::clients::now().saturating_sub(1);
            store.owner_verified_until = None;
            if let Some(s) = store.sessions.get_mut(session_key) {
                s.verified_until = Some(expired);
            }
            self.save(&store);
        }
    }

    #[cfg(test)]
    pub(crate) fn set_verified_until_for_test(&self, until: u64) {
        if let Ok(mut store) = self.store.lock() {
            store.owner_verified_until = Some(until);
            for s in store.sessions.values_mut() {
                s.verified_until = Some(until);
            }
            self.save(&store);
        }
    }

    /// Records a fresh passkey tap for `action` by `session`, and returns its id.
    pub fn grant(&self, session: &str, action: &str) -> String {
        let id = token();
        if let Ok(mut grants) = self.grants.lock() {
            let now = Instant::now();
            make_room(&mut grants, now, |g| g.expires);
            grants.insert(
                id.clone(),
                Grant {
                    session: session.to_owned(),
                    action: action.to_owned(),
                    expires: now + GRANT_TTL,
                },
            );
        }
        id
    }

    /// Uses up a grant. True only once, within its time, for the same session and action.
    pub fn use_grant(&self, id: &str, session: &str, action: &str) -> bool {
        let Ok(mut grants) = self.grants.lock() else {
            return false;
        };
        grants.remove(id).is_some_and(|g| {
            g.expires > Instant::now() && g.session == session && g.action == action
        })
    }
}

/// The session id from the request's cookie header matching `name`.
fn cookie(headers: &HeaderMap, name: &str) -> Option<String> {
    headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(';'))
        .find_map(|pair| {
            pair.trim()
                .strip_prefix(name)?
                .strip_prefix('=')
                .map(str::to_owned)
        })
        .filter(|v| v.len() == 64 && v.bytes().all(|b| b.is_ascii_hexdigit()))
}

/// True when the request comes from a page served by this hub.
#[must_use]
pub fn same_origin(headers: &HeaderMap, origin: &str) -> bool {
    match headers.get(header::ORIGIN).and_then(|v| v.to_str().ok()) {
        Some(o) => o == origin,
        // Browsers send Origin on every POST; without it, accept only an explicit
        // same-origin fetch.
        None => headers.get("sec-fetch-site").and_then(|v| v.to_str().ok()) == Some("same-origin"),
    }
}

/// Compares secrets without stopping at the first difference.
#[must_use]
pub fn same_secret(a: &str, b: &str) -> bool {
    a.len() == b.len()
        && a.bytes()
            .zip(b.bytes())
            .fold(0u8, |acc, (x, y)| acc | (x ^ y))
            == 0
}

/// The secret's bytes: a session token is 64 hex characters, so 32 bytes; anything else
/// is taken as its own bytes.
fn secret_bytes(secret: &str) -> Vec<u8> {
    let hex = |b: u8| match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        _ => None,
    };
    let b = secret.as_bytes();
    if b.len().is_multiple_of(2)
        && let Some(out) = b
            .chunks(2)
            .map(|p| Some(hex(p[0])? << 4 | hex(p[1])?))
            .collect::<Option<Vec<u8>>>()
    {
        return out;
    }
    b.to_vec()
}

/// The session's CSRF token as a page carries it: masked afresh for every answer with a
/// random pad, `base64url(pad || pad XOR token)`, so no two answers hold the same bytes
/// and a compressed page leaks nothing about the token (BREACH; see `crate::compress`).
#[must_use]
pub fn mask_csrf(secret: &str) -> String {
    use base64::Engine as _;
    let raw = secret_bytes(secret);
    let mut out = vec![0u8; raw.len() * 2];
    if getrandom::fill(&mut out[..raw.len()]).is_err() {
        // Without randomness, the plain token: still correct, only not masked.
        return secret.to_owned();
    }
    for i in 0..raw.len() {
        out[raw.len() + i] = out[i] ^ raw[i];
    }
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(out)
}

/// Whether `presented` is the session's CSRF token: masked (as pages carry it) or plain.
/// Compared without stopping at the first difference.
#[must_use]
pub fn csrf_matches(secret: &str, presented: &str) -> bool {
    use base64::Engine as _;
    if presented.is_empty() || secret.is_empty() {
        return false;
    }
    let raw = secret_bytes(secret);
    if let Ok(masked) = base64::engine::general_purpose::URL_SAFE_NO_PAD.decode(presented)
        && masked.len() == raw.len() * 2
    {
        let (pad, xored) = masked.split_at(raw.len());
        let diff = pad
            .iter()
            .zip(xored)
            .zip(&raw)
            .fold(0u8, |acc, ((p, x), r)| acc | (p ^ x ^ r));
        return diff == 0;
    }
    same_secret(secret, presented)
}

/// A safe place to go after signing in: a path on this hub, else `/`.
///
/// Only plain URL characters are allowed, and the path must still be local once any
/// percent-encoding is decoded, so a browser can't read it as another site's address.
#[must_use]
/// The sign-in page's address that comes back to `next` (kept on this site) afterwards,
/// with `next` encoded so its own query string survives the trip.
pub fn signin_href(next: &str) -> String {
    let next = safe_next(next);
    let mut out = String::from("/signin?next=");
    for b in next.bytes() {
        if b.is_ascii_alphanumeric() || b"/-_.~".contains(&b) {
            out.push(char::from(b));
        } else {
            use std::fmt::Write as _;
            let _ = write!(out, "%{b:02X}");
        }
    }
    out
}

pub fn safe_next(next: &str) -> String {
    if is_local_path(next) {
        next.to_owned()
    } else {
        "/".to_owned()
    }
}

fn is_local_path(next: &str) -> bool {
    const ALLOWED: &[u8] = b"-._~/?=&%+#,:@!$*()";
    let bytes = next.as_bytes();
    if bytes.first() != Some(&b'/')
        || !bytes
            .iter()
            .all(|b| b.is_ascii_alphanumeric() || ALLOWED.contains(b))
    {
        return false;
    }
    // Decode percent-escapes once; what they stand for must be just as plain.
    let mut decoded = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' {
            let hex = bytes
                .get(i + 1..i + 3)
                .and_then(|h| std::str::from_utf8(h).ok())
                .and_then(|h| u8::from_str_radix(h, 16).ok());
            let Some(b) = hex else { return false };
            if b.is_ascii_control() || b == b'\\' || !b.is_ascii() {
                return false;
            }
            decoded.push(b);
            i += 3;
        } else {
            decoded.push(bytes[i]);
            i += 1;
        }
    }
    !decoded.starts_with(b"//")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sessions_round_trip_through_the_cookie() {
        let auth = Auth::new();
        let id = auth.sign_in("key", None);
        let mut headers = HeaderMap::new();
        headers.insert(
            header::COOKIE,
            HeaderValue::from_str(&format!("other=1; {COOKIE}={id}")).unwrap(),
        );
        assert!(auth.session(&headers).is_some());
        auth.sign_out(&headers);
        assert!(auth.session(&headers).is_none());
    }

    /// Redeploying the hub restarts it; that must not sign the owner out.
    #[test]
    fn sessions_survive_a_restart_and_are_stored_hashed() {
        use std::os::unix::fs::PermissionsExt as _;
        let dir = tempfile::tempdir().unwrap();
        let id = Auth::open(dir.path()).sign_in("key", None);
        let mut headers = HeaderMap::new();
        headers.insert(
            header::COOKIE,
            HeaderValue::from_str(&format!("{COOKIE}={id}")).unwrap(),
        );

        let file = dir.path().join("sessions.json");
        let text = std::fs::read_to_string(&file).unwrap();
        assert!(
            !text.contains(&id),
            "the raw session id must not be on disk"
        );
        assert_eq!(
            std::fs::metadata(&file).unwrap().permissions().mode() & 0o777,
            0o600
        );

        let restarted = Auth::open(dir.path());
        assert!(restarted.session(&headers).is_some());
        restarted.sign_out(&headers);
        assert!(Auth::open(dir.path()).session(&headers).is_none());
    }

    #[test]
    fn signin_links_keep_the_whole_next_address() {
        assert_eq!(signin_href("/settings"), "/signin?next=/settings");
        assert_eq!(
            signin_href("/skills/updates?scope=x&open=a"),
            "/signin?next=/skills/updates%3Fscope%3Dx%26open%3Da"
        );
        assert_eq!(signin_href("//evil.test"), "/signin?next=/");
    }

    #[test]
    fn next_stays_on_this_site() {
        assert_eq!(safe_next("/skills?scope=x"), "/skills?scope=x");
        for bad in [
            "//evil.example",
            "https://evil.example",
            "/\\evil",
            "javascript:x",
        ] {
            assert_eq!(safe_next(bad), "/");
        }
    }

    #[test]
    fn a_masked_csrf_token_differs_each_time_and_still_matches() {
        let secret = token();
        let a = mask_csrf(&secret);
        let b = mask_csrf(&secret);
        assert_ne!(a, b);
        assert!(!a.contains(&secret) && !b.contains(&secret));
        assert!(csrf_matches(&secret, &a) && csrf_matches(&secret, &b));
        // The plain token still counts (the CLI and the crate's tests send it).
        assert!(csrf_matches(&secret, &secret));
        let other = token();
        assert!(!csrf_matches(&other, &a));
        assert!(!csrf_matches(&secret, ""));
        assert!(!csrf_matches(&secret, "AAAA"));
        // One flipped character of a masked token is refused.
        let mut flipped = a.into_bytes();
        flipped[50] = if flipped[50] == b'A' { b'B' } else { b'A' };
        assert!(!csrf_matches(&secret, &String::from_utf8(flipped).unwrap()));
    }

    #[test]
    fn origin_must_match() {
        let mut h = HeaderMap::new();
        assert!(!same_origin(&h, "https://hub"));
        h.insert(header::ORIGIN, HeaderValue::from_static("https://evil"));
        assert!(!same_origin(&h, "https://hub"));
        h.insert(header::ORIGIN, HeaderValue::from_static("https://hub"));
        assert!(same_origin(&h, "https://hub"));
    }

    #[test]
    fn flows_finish_once() {
        let tmp = std::env::temp_dir().join(format!("mixtape-auth-test-{}", token()));
        let origin = mixtape_signer::Url::parse("https://hub.example").unwrap();
        let signer = mixtape_signer::Signer::open(&origin, &tmp).unwrap();
        let (_, state) = signer.start_enrol().unwrap();
        let _ = std::fs::remove_dir_all(&tmp);
        let auth = Auth::new();
        let id = auth.start_flow(Flow::Enrol {
            state: Box::new(state),
            name: String::new(),
            added_by: String::new(),
            authority: Authority::FirstRun,
        });
        assert!(auth.take_flow(&id).is_some());
        assert!(auth.take_flow(&id).is_none());
    }

    #[test]
    fn waiting_taps_are_capped_and_the_oldest_goes_first() {
        let auth = Auth::new();
        let first = auth.grant("s", "a");
        // So no later tap shares the first one's instant.
        std::thread::sleep(Duration::from_millis(2));
        let rest: Vec<String> = (0..MAX_PENDING).map(|_| auth.grant("s", "a")).collect();
        assert_eq!(auth.grants.lock().unwrap().len(), MAX_PENDING);
        assert!(!auth.use_grant(&first, "s", "a"), "the oldest was dropped");
        assert!(auth.use_grant(&rest[MAX_PENDING - 1], "s", "a"));
        assert!(auth.use_grant(&rest[1], "s", "a"));
    }

    #[test]
    fn sensitive_action_verification_persists_and_expires() {
        let tmp = tempfile::tempdir().unwrap();
        let auth = Auth::open(tmp.path());
        let id = auth.sign_in("cred-1", None);
        let mut h = HeaderMap::new();
        h.insert(header::COOKIE, format!("{COOKIE}={id}").parse().unwrap());
        let key = auth.session_key(&h).unwrap();
        assert!(
            auth.is_verified(&key),
            "fresh passkey sign-in immediately unlocks sensitive actions"
        );

        // Persists across hub restarts.
        let reopened = Auth::open(tmp.path());
        assert!(reopened.is_verified(&key));

        // Expiry clears the window, and mark_verified restores it.
        reopened.expire_verification(&key);
        assert!(!reopened.is_verified(&key));
        reopened.mark_verified(&key);
        assert!(reopened.is_verified(&key));
    }

    #[test]
    fn legacy_flat_sessions_json_loads_without_signing_out() {
        let tmp = tempfile::tempdir().unwrap();
        let raw_cookie = token();
        let now = crate::clients::now();
        let mut legacy = HashMap::new();
        legacy.insert(
            stored_key(&raw_cookie),
            Session {
                csrf: "legacy-csrf".to_owned(),
                expires: now + 3_600,
                credential: "cred-legacy".to_owned(),
                notice: None,
                verified_until: Some(now + 1_800),
            },
        );
        std::fs::write(
            tmp.path().join("sessions.json"),
            serde_json::to_vec(&legacy).unwrap(),
        )
        .unwrap();

        let reopened = Auth::open(tmp.path());
        let mut h = HeaderMap::new();
        h.insert(
            header::COOKIE,
            format!("{COOKIE}={raw_cookie}").parse().unwrap(),
        );
        let session = reopened.session(&h).expect("legacy session must stay live");
        assert_eq!(session.csrf, "legacy-csrf");
        assert_eq!(session.credential, "cred-legacy");
        assert_eq!(reopened.verify_ttl_secs(), DEFAULT_VERIFY_TTL_SECS);
        let key = reopened.session_key(&h).unwrap();
        assert!(reopened.is_verified(&key));

        // A second session added later upgrades the file cleanly to v2 without losing the first.
        let second = reopened.sign_in("cred-2", None);
        let reopened2 = Auth::open(tmp.path());
        assert!(reopened2.session(&h).is_some());
        let mut h2 = HeaderMap::new();
        h2.insert(
            header::COOKIE,
            format!("{COOKIE}={second}").parse().unwrap(),
        );
        assert!(reopened2.session(&h2).is_some());
    }

    #[test]
    fn verification_window_is_shared_configurable_clamped_and_lockable() {
        let tmp = tempfile::tempdir().unwrap();
        let auth = Auth::open(tmp.path());
        let browser = auth.sign_in("cred-1", None);
        let desktop = auth.sign_in("cred-1", None);
        let key_of = |id: &str| {
            let mut h = HeaderMap::new();
            h.insert(header::COOKIE, format!("{COOKIE}={id}").parse().unwrap());
            auth.session_key(&h).unwrap()
        };
        let b_key = key_of(&browser);
        let d_key = key_of(&desktop);
        assert!(auth.is_verified(&b_key) && auth.is_verified(&d_key));

        // Lock clears all sessions and persists across restart.
        auth.lock_verification();
        assert!(!auth.is_verified(&b_key) && !auth.is_verified(&d_key));
        assert!(!Auth::open(tmp.path()).is_verified(&d_key));

        // Verifying in browser immediately unlocks desktop as well.
        auth.mark_verified(&b_key);
        assert!(auth.is_verified(&b_key) && auth.is_verified(&d_key));

        // Shortening to 1 hour clamps active remaining time to <= 3600s and persists.
        assert!(auth.set_verify_ttl(999).is_err());
        auth.set_verify_ttl(3_600).unwrap();
        assert_eq!(auth.verify_ttl_secs(), 3_600);
        let rem = auth.verified_remaining_secs(&d_key).unwrap();
        assert!(rem <= 3_600, "clamped remaining: {rem}");
        let reopened = Auth::open(tmp.path());
        assert_eq!(reopened.verify_ttl_secs(), 3_600);
        assert!(reopened.verified_remaining_secs(&d_key).unwrap() <= 3_600);

        // Always ask (0) immediately clears verification and stays unverified even after sign-in/mark.
        reopened.set_verify_ttl(0).unwrap();
        assert!(!reopened.is_verified(&b_key) && !reopened.is_verified(&d_key));
        reopened.mark_verified(&b_key);
        assert!(!reopened.is_verified(&b_key));
        let third = reopened.sign_in("cred-1", None);
        let mut h3 = HeaderMap::new();
        h3.insert(header::COOKIE, format!("{COOKIE}={third}").parse().unwrap());
        let t_key = reopened.session_key(&h3).unwrap();
        assert!(!reopened.is_verified(&t_key));

        // end_all clears sessions and shared owner window.
        reopened.set_verify_ttl(86_400).unwrap();
        reopened.mark_verified(&b_key);
        assert!(reopened.is_verified(&b_key));
        assert_eq!(reopened.end_all(), 3);
        let after = Auth::open(tmp.path());
        assert!(!after.is_verified(&b_key));
    }

    /// Flooding unauthenticated sign-in ceremonies can never evict an active owner
    /// enrolment or confirmation ceremony.
    #[test]
    fn signin_flood_cannot_evict_active_enrol_or_confirm_flows() {
        let tmp = tempfile::tempdir().unwrap();
        let origin = mixtape_signer::Url::parse("https://hub.example").unwrap();
        let signer = mixtape_signer::Signer::open(&origin, tmp.path()).unwrap();
        let (_, enrol_state) = signer.start_enrol().unwrap();
        let auth = Auth::new();

        let enrol_id = auth.start_flow(Flow::Enrol {
            state: Box::new(enrol_state),
            name: "Owner key".into(),
            added_by: "setup link".into(),
            authority: Authority::SetupLink("tok".into()),
        });
        for i in 0..(MAX_PENDING * 2) {
            auth.start_flow(Flow::SignInSync {
                pending: format!("p-{i}"),
                bind: format!("b-{i}"),
                next: "/".into(),
            });
        }
        assert!(
            matches!(auth.take_flow(&enrol_id), Some(Flow::Enrol { .. })),
            "SignIn flood must never evict an active Enrol flow"
        );
    }

    #[test]
    fn rate_limiter_enforces_sliding_window_per_bucket() {
        let limits = RateLimits::default();
        let window = Duration::from_millis(20);
        assert!(limits.allow("a", 2, window));
        assert!(limits.allow("a", 2, window));
        assert!(!limits.allow("a", 2, window));
        // Separate bucket is unaffected.
        assert!(limits.allow("b", 1, window));
        assert!(!limits.allow("b", 1, window));
        // After the window slides past, requests succeed again.
        std::thread::sleep(Duration::from_millis(25));
        assert!(limits.allow("a", 2, window));
    }

    #[test]
    fn is_local_http_origin_matches_only_exact_http_localhost_origins() {
        for ok in [
            "http://localhost",
            "http://localhost:80",
            "http://localhost:7443",
            "http://localhost:65535",
        ] {
            assert!(is_local_http_origin(ok), "should match {ok}");
        }
        for bad in [
            "",
            "https://localhost",
            "https://localhost:7443",
            "https://hub.test",
            "https://hub.example.ts.net:7443",
            "http://hub.test",
            "http://127.0.0.1:7443",
            "http://[::1]:7443",
            "http://localhost/",
            "http://localhost:7443/",
            "http://localhost/path",
            "http://localhost:7443/path",
            "http://localhost?a=1",
            "http://localhost#frag",
            "http://localhost:7443?a=1",
            "http://localhost:7443#frag",
            "http://user@localhost:7443",
            "http://user:pass@localhost:7443",
            "http://localhost.evil.test",
            "http://localhost.evil.test:7443",
            "http://localhost@evil.test",
            "http://localhost:",
            "http://localhost:0",
            "http://localhost:080",
            "http://localhost:+7443",
            "http://localhost:99999",
            "http://localhost:abc",
            "HTTP://localhost:7443",
        ] {
            assert!(!is_local_http_origin(bad), "must reject {bad}");
        }
    }

    #[test]
    fn secure_and_local_cookies_are_strictly_isolated() {
        let https_auth = Auth::new();
        assert_eq!(https_auth.cookie_name(), COOKIE);
        let https_id = https_auth.sign_in("k1", Some("hi".into()));
        assert_eq!(
            https_auth.set_cookie(&https_id).to_str().unwrap(),
            format!(
                "__Host-mixtape={https_id}; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=86400"
            )
        );
        assert_eq!(
            https_auth.clear_cookie().to_str().unwrap(),
            "__Host-mixtape=; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=0"
        );

        let mut secure_hdr = HeaderMap::new();
        secure_hdr.insert(
            header::COOKIE,
            format!("{COOKIE}={https_id}").parse().unwrap(),
        );
        let mut plain_hdr = HeaderMap::new();
        plain_hdr.insert(
            header::COOKIE,
            format!("{LOCAL_COOKIE}={https_id}").parse().unwrap(),
        );
        assert!(https_auth.session(&secure_hdr).is_some());
        assert!(
            https_auth.session(&plain_hdr).is_none(),
            "HTTPS auth must never accept insecure mixtape= cookie"
        );
        assert!(https_auth.session_key(&plain_hdr).is_none());
        assert!(https_auth.take_notice(&plain_hdr).is_none());
        https_auth.sign_out(&plain_hdr);
        assert!(
            https_auth.session(&secure_hdr).is_some(),
            "sign_out with wrong cookie name must not affect live session"
        );
        assert_eq!(https_auth.take_notice(&secure_hdr).as_deref(), Some("hi"));
        https_auth.sign_out(&secure_hdr);
        assert!(https_auth.session(&secure_hdr).is_none());

        let local_auth = Auth::new().with_secure_cookie(false);
        assert_eq!(local_auth.cookie_name(), LOCAL_COOKIE);
        let local_id = local_auth.sign_in("k2", Some("local-hi".into()));
        assert_eq!(
            local_auth.set_cookie(&local_id).to_str().unwrap(),
            format!("mixtape={local_id}; Path=/; HttpOnly; SameSite=Strict; Max-Age=86400")
        );
        assert_eq!(
            local_auth.clear_cookie().to_str().unwrap(),
            "mixtape=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0"
        );

        let mut local_plain_hdr = HeaderMap::new();
        local_plain_hdr.insert(
            header::COOKIE,
            format!("{LOCAL_COOKIE}={local_id}").parse().unwrap(),
        );
        let mut local_host_hdr = HeaderMap::new();
        local_host_hdr.insert(
            header::COOKIE,
            format!("{COOKIE}={local_id}").parse().unwrap(),
        );
        assert!(local_auth.session(&local_plain_hdr).is_some());
        assert!(
            local_auth.session(&local_host_hdr).is_none(),
            "local HTTP auth must reject __Host-mixtape= cookie"
        );
        assert!(local_auth.session_key(&local_host_hdr).is_none());
        assert_eq!(
            local_auth.take_notice(&local_plain_hdr).as_deref(),
            Some("local-hi")
        );
        local_auth.sign_out(&local_plain_hdr);
        assert!(local_auth.session(&local_plain_hdr).is_none());
    }
}
