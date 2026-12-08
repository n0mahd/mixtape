//! Passkey sign-in for writes (decision 0016).
//!
//! Reading needs only the owner's Tailscale login. Changing anything also needs a session
//! from a passkey sign-in: a `__Host-` cookie (`Secure`, `HttpOnly`, `SameSite=Strict`), a CSRF
//! token per session, and a request whose Origin is the hub's own.

use std::collections::{HashMap, VecDeque};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::{Duration, Instant};

use sha2::{Digest as _, Sha256};

use axum::http::{HeaderMap, HeaderValue, header};
use mixtape_signer::{PasskeyAuthentication, PasskeyRegistration};

pub const COOKIE: &str = "__Host-mixtape";
const SESSION_TTL: Duration = Duration::from_hours(24);
/// How long one passkey re-verification covers subsequent sensitive actions in this session.
pub const VERIFY_TTL: Duration = Duration::from_hours(24);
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

/// Sessions are kept under the SHA-256 of their cookie token, so the file on disk can't
/// be replayed as a cookie.
fn stored_key(id: &str) -> String {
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
    sessions: Mutex<HashMap<String, Session>>,
    privileged_flows: Mutex<HashMap<String, PendingFlow>>,
    signin_flows: Mutex<HashMap<String, PendingFlow>>,
    grants: Mutex<HashMap<String, Grant>>,
    /// Sliding-window rate limits for unauthenticated `/auth/*` and `/setup/*` endpoints.
    pub limits: RateLimits,
    /// Desktop app sign-ins waiting for the owner's browser (decision "The desktop app shows the hub itself and signs in through the browser").
    pub handoffs: crate::app_signin::Handoffs,
    /// Desktop app sensitive-action confirmations waiting for a browser passkey tap.
    pub confirm_handoffs: crate::app_signin::ConfirmHandoffs,
    path: Option<PathBuf>,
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
            sessions: Mutex::new(HashMap::new()),
            privileged_flows: Mutex::new(HashMap::new()),
            signin_flows: Mutex::new(HashMap::new()),
            grants: Mutex::new(HashMap::new()),
            limits: RateLimits::default(),
            handoffs: crate::app_signin::Handoffs::default(),
            confirm_handoffs: crate::app_signin::ConfirmHandoffs::default(),
            path: None,
        }
    }

    /// Sessions saved in `state_dir/sessions.json`, loading any still live.
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let path = state_dir.join("sessions.json");
        let now = crate::clients::now();
        let mut sessions: HashMap<String, Session> = std::fs::read(&path)
            .ok()
            .and_then(|b| serde_json::from_slice(&b).ok())
            .unwrap_or_default();
        // Every session names the passkey that opened it, so removing a key can end them.
        sessions.retain(|_, s| s.expires > now && !s.credential.is_empty());
        Self {
            sessions: Mutex::new(sessions),
            privileged_flows: Mutex::new(HashMap::new()),
            signin_flows: Mutex::new(HashMap::new()),
            grants: Mutex::new(HashMap::new()),
            limits: RateLimits::default(),
            handoffs: crate::app_signin::Handoffs::default(),
            confirm_handoffs: crate::app_signin::ConfirmHandoffs::default(),
            path: Some(path),
        }
    }

    fn save(&self, sessions: &HashMap<String, Session>) {
        let Some(path) = &self.path else { return };
        let result = serde_json::to_vec(sessions)
            .map_err(std::io::Error::other)
            .and_then(|bytes| mixtape_fs::atomic::write_private(path, &bytes));
        if let Err(e) = result {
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
    /// `notice` is shown once on the first page it opens.
    pub fn sign_in(&self, credential: &str, notice: Option<String>) -> String {
        let id = token();
        if let Ok(mut sessions) = self.sessions.lock() {
            let now = crate::clients::now();
            sessions.retain(|_, s| s.expires > now);
            sessions.insert(
                stored_key(&id),
                Session {
                    csrf: token(),
                    expires: now + SESSION_TTL.as_secs(),
                    credential: credential.to_owned(),
                    notice,
                    verified_until: None,
                },
            );
            self.save(&sessions);
        }
        id
    }

    pub fn sign_out(&self, headers: &HeaderMap) {
        if let (Some(id), Ok(mut sessions)) = (cookie(headers), self.sessions.lock())
            && sessions.remove(&stored_key(&id)).is_some()
        {
            self.save(&sessions);
        }
    }

    /// Ends every session opened by passkey `credential`. Returns how many ended.
    pub fn end_sessions_of(&self, credential: &str) -> usize {
        self.end_where(|s| s.credential == credential)
    }

    /// Ends every session, this one included.
    pub fn end_all(&self) -> usize {
        self.end_where(|_| true)
    }

    fn end_where(&self, ends: impl Fn(&Session) -> bool) -> usize {
        let Ok(mut sessions) = self.sessions.lock() else {
            return 0;
        };
        let before = sessions.len();
        sessions.retain(|_, s| !ends(s));
        let ended = before - sessions.len();
        if ended > 0 {
            self.save(&sessions);
        }
        if let Ok(mut grants) = self.grants.lock() {
            grants.retain(|_, g| sessions.contains_key(&g.session));
        }
        ended
    }

    /// The session behind this request's cookie, if it's live.
    #[must_use]
    pub fn session(&self, headers: &HeaderMap) -> Option<Session> {
        let id = cookie(headers)?;
        let sessions = self.sessions.lock().ok()?;
        sessions
            .get(&stored_key(&id))
            .filter(|s| s.expires > crate::clients::now())
            .cloned()
    }

    /// The key of the live session behind this request, which flows and grants are bound to.
    #[must_use]
    pub fn session_key(&self, headers: &HeaderMap) -> Option<String> {
        self.session(headers)?;
        cookie(headers).map(|id| stored_key(&id))
    }

    /// The session's one-time notice, which is then gone.
    pub fn take_notice(&self, headers: &HeaderMap) -> Option<String> {
        let id = cookie(headers)?;
        let mut sessions = self.sessions.lock().ok()?;
        let notice = sessions.get_mut(&stored_key(&id))?.notice.take()?;
        self.save(&sessions);
        Some(notice)
    }

    /// Marks `session_key` as freshly re-verified for sensitive actions for [`VERIFY_TTL`].
    pub fn mark_verified(&self, session_key: &str) {
        if let Ok(mut sessions) = self.sessions.lock()
            && let Some(s) = sessions.get_mut(session_key)
        {
            let now = crate::clients::now();
            if s.expires > now {
                s.verified_until = Some(now + VERIFY_TTL.as_secs());
                self.save(&sessions);
            }
        }
    }

    /// Whether `session_key` is live and still within its 24-hour sensitive-action verification window.
    #[must_use]
    pub fn is_verified(&self, session_key: &str) -> bool {
        let Ok(sessions) = self.sessions.lock() else {
            return false;
        };
        let now = crate::clients::now();
        sessions
            .get(session_key)
            .is_some_and(|s| s.expires > now && s.verified_until.is_some_and(|u| u > now))
    }

    #[cfg(test)]
    pub(crate) fn expire_verification(&self, session_key: &str) {
        if let Ok(mut sessions) = self.sessions.lock()
            && let Some(s) = sessions.get_mut(session_key)
        {
            s.verified_until = Some(crate::clients::now().saturating_sub(1));
            self.save(&sessions);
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

/// The session id from the request's cookie header.
fn cookie(headers: &HeaderMap) -> Option<String> {
    headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(';'))
        .find_map(|pair| {
            pair.trim()
                .strip_prefix(COOKIE)?
                .strip_prefix('=')
                .map(str::to_owned)
        })
        .filter(|v| v.len() == 64 && v.bytes().all(|b| b.is_ascii_hexdigit()))
}

#[must_use]
pub fn set_cookie(id: &str) -> HeaderValue {
    HeaderValue::from_str(&format!(
        "{COOKIE}={id}; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age={}",
        SESSION_TTL.as_secs()
    ))
    .unwrap_or_else(|_| HeaderValue::from_static(""))
}

#[must_use]
pub fn clear_cookie() -> HeaderValue {
    HeaderValue::from_static(
        "__Host-mixtape=; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=0",
    )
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
        let tmp = std::env::temp_dir().join(format!("mixtape-verify-test-{}", token()));
        std::fs::create_dir_all(&tmp).unwrap();
        let auth = Auth::open(&tmp);
        let id = auth.sign_in("cred-1", None);
        let mut h = HeaderMap::new();
        h.insert(header::COOKIE, format!("{COOKIE}={id}").parse().unwrap());
        let key = auth.session_key(&h).unwrap();
        assert!(!auth.is_verified(&key), "fresh sign-in starts unverified");

        auth.mark_verified(&key);
        assert!(auth.is_verified(&key));

        // Persists across hub restarts.
        let reopened = Auth::open(&tmp);
        assert!(reopened.is_verified(&key));

        // Expiry clears the 24h window.
        reopened.expire_verification(&key);
        assert!(!reopened.is_verified(&key));

        let _ = std::fs::remove_dir_all(&tmp);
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
}
