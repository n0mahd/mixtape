//! Passkey delegation for routine background sync.
//!
//! One passkey tap authorises an ephemeral Ed25519 keypair held by the hub for the lifetime
//! the owner chose (24 hours by default, up to a year, or until locked:
//! [`DelegationLifetime`]) with `DelegationScope::RoutineOnly`. Routine updates (skills,
//! instructions, memory, placements, non-executing commands/subagents) can then
//! auto-release without another passkey tap, while every client machine (`mixtaped`) cryptographically enforces the
//! routine-only scope before applying any delegated release.
//!
//! The active delegation and its ephemeral Ed25519 secret key are stored in
//! `<state>/delegation.json` (mode `0600`), wrapped in [`zeroize::Zeroizing`] in memory,
//! cleared automatically on expiry or revoke, and never logged or returned in HTTP
//! responses or `Debug`. A delegation that never expires ends only with Lock (and, on
//! the machines, the revocation epoch the next owner-signed update carries).

use std::collections::HashMap;
use std::fmt;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::{Duration, Instant};

use axum::Json;
use axum::body::Bytes;
use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Redirect, Response};
use ed25519_dalek::{Signer as _, SigningKey};
use mixtape_core::release::{
    DelegatedSignature, Delegation, DelegationLifetime, DelegationScope, FORMAT,
    MAX_DELEGATION_TTL, Signature, SignedDelegation,
};
use serde::{Deserialize, Serialize};
use zeroize::Zeroizing;

use crate::distribute::{AutoReleaseOutcome, rp_id};
use crate::edit::{Writer, csrf_header, wants_json};
use crate::{AppError, AppState, auth};

/// How long a delegation start ceremony waits for its passkey tap (matches `FLOW_TTL`).
const CEREMONY_TTL: Duration = Duration::from_mins(5);

/// Maximum concurrent pending delegation ceremonies per session.
const CEREMONIES_PER_SESSION: usize = 4;

/// Public status of the hub's timed delegation. Never includes any secret key material.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
pub struct DelegationStatus {
    pub active: bool,
    /// When an active delegation ends; `None` while locked or when it never expires.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<u64>,
    /// Active with no expiry: it lasts until Lock now.
    pub never_expires: bool,
}

impl DelegationStatus {
    fn active(expires_at: Option<u64>) -> Self {
        Self {
            active: true,
            expires_at,
            never_expires: expires_at.is_none(),
        }
    }
}

/// Whether a delegation ending at `expires_at` (never, when `None`) is still live at `now`.
fn live(expires_at: Option<u64>, now: u64) -> bool {
    expires_at.is_none_or(|e| now < e)
}

/// Active delegation held in memory. Deliberately has no `Debug` impl so the secret key
/// can never be logged.
struct ActiveDelegation {
    delegation: SignedDelegation,
    secret_key: Zeroizing<[u8; 32]>,
    issued_at: u64,
    expires_at: Option<u64>,
}

/// A delegation ceremony waiting for the owner's passkey tap.
struct PendingDelegation {
    delegation_bytes: Vec<u8>,
    secret_key: Zeroizing<[u8; 32]>,
    issued_at: u64,
    expires_at: Option<u64>,
    session: String,
    expires: Instant,
}

impl PendingDelegation {
    fn usable_by(&self, session: &str) -> bool {
        self.expires > Instant::now() && auth::same_secret(&self.session, session)
    }
}

/// Base64url secret string wrapped in [`Zeroizing`] so no plain `String` copy lingers
/// unzeroized in memory when serialised or deserialised.
struct ZeroizingString(Zeroizing<String>);

impl Serialize for ZeroizingString {
    fn serialize<S>(&self, serializer: S) -> Result<S::Ok, S::Error>
    where
        S: serde::Serializer,
    {
        serializer.serialize_str(&self.0)
    }
}

impl<'de> Deserialize<'de> for ZeroizingString {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: serde::Deserializer<'de>,
    {
        String::deserialize(deserializer).map(|s| Self(Zeroizing::new(s)))
    }
}

/// On-disk JSON representation stored at `<state>/delegation.json` (mode `0600`).
/// `issued_at` and `expires_at` are copies for people reading the file; loading takes both
/// from the owner-signed delegation bytes.
#[derive(Serialize, Deserialize)]
struct StoredDelegation {
    delegation: SignedDelegation,
    secret_key: ZeroizingString,
    issued_at: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    expires_at: Option<u64>,
}

/// On-disk JSON representation stored at `<state>/delegation-revoked.json` (mode `0600`).
#[derive(Serialize, Deserialize)]
struct StoredRevocation {
    revoked_before: u64,
}

/// Stores the active timed delegation on disk (`0600`), the monotonic revocation epoch,
/// and pending ceremonies in memory.
pub struct DelegationStore {
    path: PathBuf,
    revoked_path: PathBuf,
    active: Mutex<Option<ActiveDelegation>>,
    revoked_before: Mutex<Option<u64>>,
    pending: Mutex<HashMap<String, PendingDelegation>>,
}

impl fmt::Debug for DelegationStore {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("DelegationStore")
            .field("active", &self.status(crate::clients::now()))
            .field("revoked_before", &self.revoked_before())
            .finish_non_exhaustive()
    }
}

/// Generates 32 bytes directly from the OS CSPRNG for an ephemeral Ed25519 signing key.
fn fresh_secret_seed() -> Result<Zeroizing<[u8; 32]>, String> {
    let mut seed = Zeroizing::new([0u8; 32]);
    getrandom::fill(&mut *seed).map_err(|e| format!("OS randomness unavailable: {e}"))?;
    Ok(seed)
}

impl DelegationStore {
    /// Opens `<state_dir>/delegation.json`, loading an active unexpired delegation if one
    /// is present and removing any expired or corrupt file, plus any persisted revocation
    /// epoch from `<state_dir>/delegation-revoked.json`.
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let path = state_dir.join("delegation.json");
        let revoked_path = state_dir.join("delegation-revoked.json");
        let revoked_before = load_revoked_from_disk(&revoked_path);
        let loaded = load_from_disk(&path, crate::clients::now(), revoked_before);
        Self {
            path,
            revoked_path,
            active: Mutex::new(loaded),
            revoked_before: Mutex::new(revoked_before),
            pending: Mutex::new(HashMap::new()),
        }
    }

    /// Monotonic client-side revocation cutoff (`delegations_not_before`) persisted across
    /// revocations and passkey removals. Included in subsequent owner-signed manifests so
    /// paired machines cryptographically reject earlier delegations.
    #[must_use]
    pub fn revoked_before(&self) -> Option<u64> {
        self.revoked_before.lock().ok().and_then(|g| *g)
    }

    /// Current status at Unix time `now`. Automatically clears and removes an expired
    /// delegation; one without an expiry stays active until revoked.
    #[must_use]
    pub fn status(&self, now: u64) -> DelegationStatus {
        let Ok(mut slot) = self.active.lock() else {
            return DelegationStatus::default();
        };
        if let Some(a) = slot.as_ref() {
            if live(a.expires_at, now) {
                return DelegationStatus::active(a.expires_at);
            }
            *slot = None;
            remove_file_quiet(&self.path);
        }
        DelegationStatus::default()
    }

    /// True if a live delegation (unexpired, or without an expiry) is active at `now`.
    #[must_use]
    pub fn is_active(&self, now: u64) -> bool {
        self.status(now).active
    }

    /// Revokes any active delegation, zeroizing the secret key in memory, deleting
    /// `<state>/delegation.json`, and advancing the persisted `revoked_before` epoch so
    /// the next owner-signed update cryptographically revokes earlier delegations on all
    /// paired machines.
    ///
    /// # Errors
    /// If persisting `<state>/delegation-revoked.json` fails (the active hub key is still
    /// cleared in memory and removed from disk first).
    pub fn revoke(&self) -> Result<(), String> {
        let active_issued = self
            .active
            .lock()
            .ok()
            .and_then(|mut slot| slot.take().map(|a| a.issued_at));
        remove_file_quiet(&self.path);

        let now = crate::clients::now();
        let min_cutoff = active_issued.map_or(now, |issued| now.max(issued.saturating_add(1)));
        if let Ok(mut guard) = self.revoked_before.lock() {
            let next = guard.map_or(min_cutoff, |prev| prev.max(min_cutoff));
            *guard = Some(next);
            write_private_json(
                &self.revoked_path,
                &StoredRevocation {
                    revoked_before: next,
                },
            )
            .map_err(|e| format!("couldn't persist delegation revocation epoch: {e}"))?;
        }
        Ok(())
    }

    /// Starts a delegation ceremony: generates a fresh ephemeral Ed25519 keypair, builds
    /// the [`Delegation`] bytes (`issued_at`, `expires_at = issued_at + ttl`, or no expiry
    /// when `ttl_secs` is `None`), stores the pending ceremony bound to `session`, and
    /// returns `(pending_id, challenge_digest, expires_at)`.
    ///
    /// # Errors
    /// If OS randomness fails or the delegation JSON cannot be serialised.
    pub fn start_ceremony(
        &self,
        hub_origin: &str,
        session: String,
        now: u64,
        ttl_secs: Option<u64>,
    ) -> Result<(String, [u8; 32], Option<u64>), String> {
        let issued_at = now.max(self.revoked_before().unwrap_or(0));
        let expires_at =
            ttl_secs.map(|ttl| issued_at.saturating_add(ttl.clamp(1, MAX_DELEGATION_TTL)));
        let secret_key = fresh_secret_seed()?;
        let signing = SigningKey::from_bytes(&secret_key);
        let delegate_public_key = mixtape_verify::encode(signing.verifying_key().as_bytes());

        let delegation = Delegation {
            format: FORMAT,
            hub: hub_origin.to_owned(),
            delegate_public_key,
            issued_at,
            expires_at,
            scope: DelegationScope::RoutineOnly,
        };
        let delegation_bytes = serde_json::to_vec(&delegation).map_err(|e| e.to_string())?;
        let digest = mixtape_verify::delegation_challenge(&delegation_bytes);

        let id = auth::token();
        if let Ok(mut map) = self.pending.lock() {
            let instant_now = Instant::now();
            map.retain(|_, p| p.expires > instant_now);
            let mine: Vec<(String, Instant)> = map
                .iter()
                .filter(|(_, p)| auth::same_secret(&p.session, &session))
                .map(|(k, p)| (k.clone(), p.expires))
                .collect();
            if mine.len() >= CEREMONIES_PER_SESSION
                && let Some((oldest, _)) = mine.iter().min_by_key(|(_, e)| *e)
            {
                map.remove(oldest);
            }
            map.insert(
                id.clone(),
                PendingDelegation {
                    delegation_bytes,
                    secret_key,
                    issued_at,
                    expires_at,
                    session,
                    expires: instant_now + CEREMONY_TTL,
                },
            );
        }
        Ok((id, digest, expires_at))
    }

    fn take_ceremony(&self, id: &str, session: &str) -> Option<PendingDelegation> {
        let mut map = self.pending.lock().ok()?;
        let pending = map.remove(id)?;
        pending.usable_by(session).then_some(pending)
    }

    /// Persists a verified delegation (`0600`) and activates it in memory.
    ///
    /// # Errors
    /// If `<state>/delegation.json` cannot be written.
    fn activate(&self, active: ActiveDelegation) -> Result<(), String> {
        let stored = StoredDelegation {
            delegation: active.delegation.clone(),
            secret_key: ZeroizingString(Zeroizing::new(mixtape_verify::encode(
                &*active.secret_key,
            ))),
            issued_at: active.issued_at,
            expires_at: active.expires_at,
        };
        write_private_json(&self.path, &stored)?;
        if let Ok(mut slot) = self.active.lock() {
            *slot = Some(active);
        }
        Ok(())
    }

    /// Signs `manifest_digest` (`SHA-256(manifest_bytes)`) using the active ephemeral
    /// Ed25519 key if the delegation is live at `now`. Clears an expired delegation.
    #[must_use]
    pub fn sign_manifest(
        &self,
        manifest_digest: &[u8; 32],
        now: u64,
    ) -> Option<DelegatedSignature> {
        let mut slot = self.active.lock().ok()?;
        let active = slot.as_ref()?;
        if !live(active.expires_at, now) {
            *slot = None;
            remove_file_quiet(&self.path);
            return None;
        }
        let signing = SigningKey::from_bytes(&active.secret_key);
        let sig = signing.sign(manifest_digest);
        Some(DelegatedSignature {
            delegation: active.delegation.clone(),
            signature: mixtape_verify::encode(&sig.to_bytes()),
        })
    }

    /// Test helper: activates a delegation directly (only with `test` or `testing` feature).
    #[cfg(any(test, feature = "testing"))]
    #[doc(hidden)]
    pub fn install_for_test(
        &self,
        delegation: SignedDelegation,
        secret_key: [u8; 32],
        issued_at: u64,
        expires_at: Option<u64>,
    ) -> Result<(), String> {
        self.activate(ActiveDelegation {
            delegation,
            secret_key: Zeroizing::new(secret_key),
            issued_at,
            expires_at,
        })
    }
}

fn remove_file_quiet(path: &Path) {
    if std::fs::symlink_metadata(path).is_ok() {
        let _ = std::fs::remove_file(path);
    }
}

fn load_revoked_from_disk(path: &Path) -> Option<u64> {
    let raw = std::fs::read(path).ok()?;
    serde_json::from_slice::<StoredRevocation>(&raw)
        .ok()
        .map(|s| s.revoked_before)
}

fn load_from_disk(path: &Path, now: u64, revoked_before: Option<u64>) -> Option<ActiveDelegation> {
    let raw = Zeroizing::new(std::fs::read(path).ok()?);
    let Ok(stored) = serde_json::from_slice::<StoredDelegation>(&raw) else {
        remove_file_quiet(path);
        return None;
    };
    // The times come from the bytes the owner's passkey signed, never the plain copies.
    let Ok(signed) = serde_json::from_slice::<Delegation>(&stored.delegation.bytes) else {
        remove_file_quiet(path);
        return None;
    };
    if !live(signed.expires_at, now)
        || revoked_before.is_some_and(|cutoff| signed.issued_at < cutoff)
    {
        remove_file_quiet(path);
        return None;
    }
    let key_bytes = match crate::distribute::decode_b64(&stored.secret_key.0) {
        Some(b) if b.len() == 32 => Zeroizing::new(b),
        _ => {
            remove_file_quiet(path);
            return None;
        }
    };
    let mut arr = Zeroizing::new([0u8; 32]);
    arr.copy_from_slice(&key_bytes);
    Some(ActiveDelegation {
        delegation: stored.delegation,
        secret_key: arr,
        issued_at: signed.issued_at,
        expires_at: signed.expires_at,
    })
}

/// Writes `value` as JSON to `path` (0600) through a fresh temp file (`create_new`),
/// `sync_all` and a rename, so a reader sees the old file or the new one, never half.
pub(crate) fn write_private_json<T: Serialize>(path: &Path, value: &T) -> Result<(), String> {
    use std::io::Write as _;
    use std::os::unix::fs::OpenOptionsExt as _;

    if let Some(dir) = path.parent() {
        std::fs::create_dir_all(dir).map_err(|e| e.to_string())?;
    }
    let bytes = Zeroizing::new(serde_json::to_vec(value).map_err(|e| e.to_string())?);
    let name = path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("delegation");
    let tmp = path.with_file_name(format!(".{name}.{}.tmp", uuid::Uuid::new_v4()));
    let mut f = std::fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .mode(0o600)
        .open(&tmp)
        .map_err(|e| e.to_string())?;
    let res = (|| -> Result<(), String> {
        f.write_all(&bytes).map_err(|e| e.to_string())?;
        f.sync_all().map_err(|e| e.to_string())?;
        drop(f);
        std::fs::rename(&tmp, path).map_err(|e| e.to_string())
    })();
    if res.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    res
}

// ---------------------------------------------------------------- What pages show

/// Background sync as Home and Settings show it to a signed-in owner. Signed-out visitors
/// never get one, so a page can't tell them whether the hub holds a live delegation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct SyncView {
    pub active: bool,
    /// Active and without an expiry: it lasts until Lock now.
    pub never: bool,
    /// Unix time the delegation ends, for the page script's countdown (0 when it never does).
    pub expires_at: u64,
    /// "22h 15m" or "6d 23h", what is left of an active delegation.
    pub left: String,
    /// "09:40 UTC", "tomorrow 09:40 UTC" or "2026-12-11 09:40 UTC", when it ends.
    pub until: String,
    /// No update is signed with the owner's passkey yet, so nothing can sync on its own:
    /// machines learn the owner's keys from that first tap.
    pub first: bool,
    /// The lifetime the next unlock asks for (the owner's setting).
    pub lifetime: DelegationLifetime,
    /// Paired machines whose mixtaped is too old to accept a never-expiring delegation
    /// (`clients::older_machines`), by name.
    pub older: Vec<String>,
}

impl SyncView {
    /// The setting's short name, for the Go live button's `data-delegation-ttl`.
    pub(crate) fn ttl(&self) -> &'static str {
        self.lifetime.key()
    }

    /// "for 24 hours", or "until you lock it", to end a sentence about going live.
    pub(crate) fn for_how_long(&self) -> String {
        match self.lifetime.ttl_secs() {
            Some(_) => format!("for {}", self.lifetime.label()),
            None => "until you lock it".to_owned(),
        }
    }

    /// Whether the notice about older machines applies now: a never-expiring key is in use
    /// or is what the next unlock asks for. (Settings also shows it while the picker is
    /// on Never expire, before Save.)
    pub(crate) fn warns_older(&self) -> bool {
        !self.older.is_empty() && (self.never || self.lifetime == DelegationLifetime::Never)
    }

    /// "laptop runs an older mixtaped, …": which machines won't take a never-expiring key.
    pub(crate) fn older_note(&self) -> String {
        let names = match self.older.as_slice() {
            [] => return String::new(),
            [one] => one.clone(),
            [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        };
        let (runs, it) = if self.older.len() == 1 {
            ("runs", "it")
        } else {
            ("run", "them")
        };
        format!(
            "{names} {runs} an older mixtaped, which won't accept a never-expiring key: routine \
             updates wait there for your passkey until mixtaped is updated on {it}."
        )
    }

    /// The choices Settings offers, as `(key, label, chosen)`.
    pub(crate) fn lifetimes(&self) -> Vec<(&'static str, &'static str, bool)> {
        DelegationLifetime::ALL
            .into_iter()
            .map(|l| (l.key(), l.label(), l == self.lifetime))
            .collect()
    }
}

impl SyncView {
    /// The view for this request, or `None` for a read-only hub, a visitor who isn't
    /// signed in, or a hub without a passkey that can sign.
    pub(crate) fn of(s: &AppState, signed_in: bool) -> Option<Self> {
        let w = s.writer.as_ref()?;
        if !signed_in || w.signer.owner_keys().is_empty() {
            return None;
        }
        let now = crate::clients::now();
        let status = w.delegation.status(now);
        let first = !crate::distribute::has_owner_release(w);
        let mut view = Self::at(status, first, now, w.settings().delegation_ttl);
        view.older = crate::clients::older_machines(&w.clients.list());
        Some(view)
    }

    fn at(status: DelegationStatus, first: bool, now: u64, lifetime: DelegationLifetime) -> Self {
        let never = status.active && status.expires_at.is_none();
        let expires_at = status.expires_at.filter(|_| status.active).unwrap_or(0);
        Self {
            active: never || (status.active && expires_at > now),
            never,
            expires_at,
            left: time_left(expires_at.saturating_sub(now)),
            until: until(expires_at, now),
            first,
            lifetime,
            older: Vec::new(),
        }
    }
}

/// "6d 23h", "22h 15m", "40m" or "under a minute".
pub(crate) fn time_left(secs: u64) -> String {
    let (d, h, m) = (secs / 86_400, (secs % 86_400) / 3600, (secs % 3600) / 60);
    match (d, h, m) {
        (0, 0, 0) => "under a minute".to_owned(),
        (0, 0, m) => format!("{m}m"),
        // Under two days reads in hours, as a day's unlock always has.
        (0 | 1, _, m) => format!("{}h {m}m", secs / 3600),
        (d, h, _) => format!("{d}d {h}h"),
    }
}

/// When `at` falls, in UTC: the time alone on the same UTC day as `now`, "tomorrow" on the
/// next, and the date after that.
fn until(at: u64, now: u64) -> String {
    let clock = format!("{:02}:{:02} UTC", (at / 3600) % 24, (at / 60) % 60);
    match (at / 86_400).saturating_sub(now / 86_400) {
        0 => clock,
        1 => format!("tomorrow {clock}"),
        _ => crate::edit::when(at),
    }
}

// ---------------------------------------------------------------- HTTP routes

fn writer(s: &AppState) -> Result<&std::sync::Arc<Writer>, AppError> {
    s.writer.as_ref().ok_or(AppError::NotFound)
}

fn forbidden(msg: &'static str) -> Response {
    (StatusCode::FORBIDDEN, msg).into_response()
}

fn session_of(w: &Writer, headers: &HeaderMap) -> Option<String> {
    w.auth.session(headers).map(|s| s.csrf)
}

#[derive(Default, Deserialize)]
struct StartRequest {
    /// One of the presets (`24h`, `1w`, `3m`, `1y`, `never`). Left out, the hub's setting.
    #[serde(default)]
    ttl: Option<String>,
    /// An exact lifetime in seconds, for tests and scripts; at most a year.
    #[serde(default)]
    ttl_secs: Option<u64>,
}

#[derive(Serialize)]
struct AllowedKey {
    id: String,
    #[serde(rename = "type")]
    kind: &'static str,
}

#[derive(Serialize)]
struct StartOptions {
    challenge: String,
    #[serde(rename = "rpId")]
    rp_id: String,
    #[serde(rename = "allowCredentials")]
    allow: Vec<AllowedKey>,
    #[serde(rename = "userVerification")]
    user_verification: &'static str,
    timeout: u32,
    pending: String,
    expires_at: Option<u64>,
}

/// `POST /delegation/start`: creates a fresh ephemeral Ed25519 keypair, builds the
/// `Delegation` bytes (`RoutineOnly`, for the requested preset or the hub's setting; a
/// preset named here also becomes the setting), stores the 5-minute pending ceremony, and
/// returns WebAuthn `PublicKeyCredentialRequestOptions` with challenge
/// `SHA-256(DELEGATION_CHALLENGE_DOMAIN || delegation.bytes)`.
pub(crate) async fn start(
    State(s): State<AppState>,
    headers: HeaderMap,
    body: Bytes,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if !w.authorised(&headers, csrf_header(&headers)) {
        return Ok(forbidden("Sign in again to go live.\n"));
    }
    let Some(session) = session_of(w, &headers) else {
        return Ok(forbidden("Sign in again to go live.\n"));
    };
    let req: StartRequest = if body.is_empty() {
        StartRequest::default()
    } else {
        serde_json::from_slice(&body)
            .map_err(|_| AppError::Bad("Invalid delegation request.".into()))?
    };
    let keys = w.signer.owner_keys();
    if keys.is_empty() {
        return Err(AppError::Bad(
            "Add a passkey that can sign (ES256 or Ed25519) first.".into(),
        ));
    }
    let ttl = match (req.ttl.as_deref(), req.ttl_secs) {
        (Some(key), _) => {
            let Some(lifetime) = DelegationLifetime::from_key(key) else {
                return Err(AppError::Bad(
                    "Choose 24 hours, 1 week, 3 months, 1 year or Never expire.".into(),
                ));
            };
            let settings = w.settings();
            if settings.delegation_ttl != lifetime {
                w.save_settings(crate::edit::Settings {
                    delegation_ttl: lifetime,
                    ..settings
                })
                .map_err(AppError::Bad)?;
            }
            lifetime.ttl_secs()
        }
        (None, Some(secs)) => {
            if secs == 0 || secs > MAX_DELEGATION_TTL {
                return Err(AppError::Bad(
                    "Delegation duration must be between 1 second and one year.".into(),
                ));
            }
            Some(secs)
        }
        (None, None) => w.settings().delegation_ttl.ttl_secs(),
    };
    let now = crate::clients::now();
    let (pending, digest, expires_at) = w
        .delegation
        .start_ceremony(w.origin(), session, now, ttl)
        .map_err(AppError::Bad)?;
    let allow = keys
        .into_iter()
        .map(|k| AllowedKey {
            id: k.credential_id,
            kind: "public-key",
        })
        .collect();
    Ok(Json(StartOptions {
        challenge: mixtape_signer::b64url(&digest),
        rp_id: rp_id(w),
        allow,
        user_verification: "required",
        timeout: 120_000,
        pending,
        expires_at,
    })
    .into_response())
}

#[derive(Deserialize)]
pub(crate) struct FinishRequest {
    pending: String,
    credential: Signature,
}

#[derive(Serialize)]
struct FinishResponse {
    active: bool,
    expires_at: Option<u64>,
    never_expires: bool,
    released: Option<u64>,
}

/// `POST /delegation/finish`: verifies the passkey assertion with
/// [`mixtape_verify::verify_delegation`], persists the active delegation (`0600`), triggers
/// [`crate::distribute::try_auto_release`], and returns `{ active, expires_at, released }`.
pub(crate) async fn finish(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(req): Json<FinishRequest>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if !w.authorised(&headers, csrf_header(&headers)) {
        return Ok(forbidden("Sign in again to go live.\n"));
    }
    let Some(session) = session_of(w, &headers) else {
        return Ok(forbidden("Sign in again to go live.\n"));
    };
    let Some(pending) = w.delegation.take_ceremony(&req.pending, &session) else {
        return Ok(forbidden("That delegation request expired. Try again.\n"));
    };
    let signed = SignedDelegation {
        bytes: pending.delegation_bytes,
        signature: req.credential,
    };
    let now = crate::clients::now();
    let keys = w.signer.owner_keys();
    if let Err(e) = mixtape_verify::verify_delegation_at(
        &signed,
        w.origin(),
        &keys,
        now,
        w.delegation.revoked_before(),
    ) {
        tracing::warn!("delegation signature refused: {e:?}");
        return Ok(forbidden(
            "That passkey signature didn't check out, so sync stays Locked.\n",
        ));
    }
    w.delegation
        .activate(ActiveDelegation {
            delegation: signed,
            secret_key: pending.secret_key,
            issued_at: pending.issued_at,
            expires_at: pending.expires_at,
        })
        .map_err(|e| {
            tracing::error!("couldn't persist active delegation: {e}");
            AppError::Internal
        })?;
    if let Some(at) = pending.expires_at {
        tracing::warn!("routine background sync delegation unlocked (expires at {at})");
    } else {
        tracing::warn!("routine background sync delegation unlocked (no expiry; ends with Lock)");
    }
    let released = match crate::distribute::try_auto_release(&s).await {
        AutoReleaseOutcome::Released(n) => Some(n),
        _ => None,
    };
    Ok(Json(FinishResponse {
        active: true,
        expires_at: pending.expires_at,
        never_expires: pending.expires_at.is_none(),
        released,
    })
    .into_response())
}

/// `POST /delegation/revoke`: deletes `<state>/delegation.json` and zeroizes the ephemeral
/// key in memory. Accepts CSRF via `X-Mixtape-CSRF` header or form `csrf` field; a form
/// post returns to its local `next` (Settings by default).
pub(crate) async fn revoke(
    State(s): State<AppState>,
    headers: HeaderMap,
    body: Bytes,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let header_csrf = csrf_header(&headers);
    let form_csrf = if header_csrf.is_empty() {
        form_urlencoded::parse(&body)
            .find(|(k, _)| k == "csrf")
            .map_or_default(|(_, v)| v.into_owned())
    } else {
        String::new()
    };
    let csrf = if header_csrf.is_empty() {
        form_csrf.as_str()
    } else {
        header_csrf
    };
    if !w.authorised(&headers, csrf) {
        return Ok(forbidden("Sign in again to lock sync.\n"));
    }
    if let Err(e) = w.delegation.revoke() {
        tracing::error!("{e}");
        return Ok(if wants_json(&headers) {
            (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(serde_json::json!({
                    "error": "Background sync was locked in memory, but the revocation timestamp couldn't be saved to disk."
                })),
            )
                .into_response()
        } else {
            (
                StatusCode::INTERNAL_SERVER_ERROR,
                "Background sync was locked in memory, but the revocation timestamp couldn't be saved to disk.\n",
            )
                .into_response()
        });
    }
    tracing::warn!("timed background sync delegation revoked");
    if wants_json(&headers) {
        Ok(Json(DelegationStatus::default()).into_response())
    } else {
        // A Lock form names the page it sits on; anything else goes to Settings.
        let next = form_urlencoded::parse(&body)
            .find(|(k, _)| k == "next")
            .map_or_else(|| "/settings".to_owned(), |(_, v)| auth::safe_next(&v));
        Ok(Redirect::to(&next).into_response())
    }
}

/// `GET /delegation/status`: requires an authenticated passkey session and returns
/// `{ active, expires_at, never_expires }` (never secret key material).
pub(crate) async fn status(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.auth.session(&headers).is_none() {
        return Ok((
            StatusCode::UNAUTHORIZED,
            "Sign in to view background sync status.\n",
        )
            .into_response());
    }
    Ok(Json(s.delegation_status()).into_response())
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::PermissionsExt as _;
    use std::sync::Arc;

    use axum::body::Body;
    use axum::http::{Request, StatusCode, header};
    use serde_json::{Value, json};
    use sha2::Digest as _;
    use tower::ServiceExt as _;

    use super::*;
    use crate::distribute::tests::{LOGIN, ORIGIN, SendHub, assertion, call, git};

    #[test]
    fn pages_say_how_long_background_sync_has_left() {
        assert_eq!(time_left(0), "under a minute");
        assert_eq!(time_left(59), "under a minute");
        assert_eq!(time_left(40 * 60), "40m");
        assert_eq!(time_left(22 * 3600 + 15 * 60 + 30), "22h 15m");
        // 2026-12-03 09:00 UTC, unlocked until 10:30 the same day or 08:00 the next.
        let now = 1_796_288_400;
        assert_eq!(until(now + 5400, now), "10:30 UTC");
        assert_eq!(until(now + 23 * 3600, now), "tomorrow 08:00 UTC");
        // Longer lifetimes: days and a date.
        assert_eq!(time_left(30 * 3600 + 60), "30h 1m");
        assert_eq!(time_left(7 * 86_400 - 60), "6d 23h");
        assert_eq!(time_left(365 * 86_400), "365d 0h");
        assert_eq!(until(now + 7 * 86_400, now), "2026-12-10 09:00 UTC");
        let day = DelegationLifetime::Day;
        let on = DelegationStatus::active(Some(now + 3600));
        let v = SyncView::at(on, false, now, day);
        assert!(v.active && !v.never && v.left == "1h 0m" && v.expires_at == now + 3600);
        let off = SyncView::at(DelegationStatus::default(), true, now, day);
        assert!(!off.active && off.first && off.expires_at == 0);
        assert_eq!(off.for_how_long(), "for 24 hours");

        // Never expire: active with no countdown.
        let never = SyncView::at(
            DelegationStatus::active(None),
            false,
            now,
            DelegationLifetime::Never,
        );
        assert!(never.active && never.never && never.expires_at == 0);
        assert_eq!(never.for_how_long(), "until you lock it");
        assert_eq!(never.ttl(), "never");
        // Machines whose mixtaped won't take a never-expiring key are named, calmly.
        assert!(!never.warns_older(), "no older machines, no notice");
        let older = SyncView {
            older: vec!["laptop".to_owned(), "pi".to_owned()],
            ..never.clone()
        };
        assert!(older.warns_older());
        assert_eq!(
            older.older_note(),
            "laptop and pi run an older mixtaped, which won't accept a never-expiring key: \
             routine updates wait there for your passkey until mixtaped is updated on them."
        );
        let bounded = SyncView {
            older: vec!["laptop".to_owned()],
            ..v.clone()
        };
        assert!(
            !bounded.warns_older(),
            "a key that expires works on every build"
        );
        let picked = SyncView {
            lifetime: DelegationLifetime::Never,
            ..bounded
        };
        assert!(picked.warns_older(), "the next unlock would never expire");
        assert!(
            picked
                .older_note()
                .starts_with("laptop runs an older mixtaped")
        );
    }

    async fn unlock(hub: &SendHub) -> Value {
        unlock_with(hub, "{}").await
    }

    async fn unlock_with(hub: &SendHub, request: &str) -> Value {
        let (status, body) = call(&hub.app, hub.post("/delegation/start", request, true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let start: Value = serde_json::from_str(&body).unwrap();
        let pending = start["pending"].as_str().unwrap();
        let challenge =
            crate::distribute::decode_b64(start["challenge"].as_str().unwrap()).unwrap();
        let finish_body = assertion(&challenge, pending);
        let (status, body) =
            call(&hub.app, hub.post("/delegation/finish", &finish_body, true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        serde_json::from_str(&body).unwrap()
    }

    #[tokio::test]
    async fn delegation_lifecycle_security_persistence_and_expiry() {
        let hub = SendHub::new();

        // Auth checks: unauthenticated, wrong CSRF, wrong origin are all refused.
        let (st, _) = call(&hub.app, hub.post("/delegation/start", "{}", false)).await;
        assert_eq!(st, StatusCode::FORBIDDEN);
        let bad_origin = Request::post("/delegation/start")
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, "https://evil.test")
            .header("x-mixtape-csrf", &hub.csrf)
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::from("{}"))
            .unwrap();
        let (st, _) = call(&hub.app, bad_origin).await;
        assert_eq!(st, StatusCode::FORBIDDEN);

        // L5: Unauthenticated GET /delegation/status (no passkey session cookie) returns 401.
        let unauth_status = Request::get("/delegation/status")
            .header("tailscale-user-login", LOGIN)
            .body(Body::empty())
            .unwrap();
        let (st, _) = call(&hub.app, unauth_status).await;
        assert_eq!(
            st,
            StatusCode::UNAUTHORIZED,
            "GET /delegation/status must require an authenticated passkey session"
        );

        // Initially inactive (authenticated).
        let (st, body) = call(&hub.app, hub.get("/delegation/status")).await;
        assert_eq!(st, StatusCode::OK);
        let status_json: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(status_json["active"], false);
        assert!(status_json.get("secret_key").is_none());

        // Start & finish with valid passkey assertion.
        let done = unlock(&hub).await;
        assert_eq!(done["active"], true);
        let expires_at = done["expires_at"].as_u64().unwrap();
        assert!(expires_at > crate::clients::now());
        // No prior owner release yet, so nothing auto-released on unlock.
        assert!(done["released"].is_null());

        // Disk file exists with mode 0600.
        let file = hub.writer().state_dir.join("delegation.json");
        assert!(file.exists());
        let mode = std::fs::metadata(&file).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);

        // Secret key never appears in status HTTP response or Debug output.
        let raw_disk = std::fs::read_to_string(&file).unwrap();
        let stored: Value = serde_json::from_str(&raw_disk).unwrap();
        let secret = stored["secret_key"].as_str().unwrap();
        let (_, status_body) = call(&hub.app, hub.get("/delegation/status")).await;
        assert!(!status_body.contains(secret));
        let debug_str = format!("{:?}", hub.writer().delegation);
        assert!(!debug_str.contains(secret));

        // Persists across restart while unexpired.
        let reopened = DelegationStore::open(&hub.writer().state_dir);
        assert!(reopened.is_active(crate::clients::now()));
        // Automatically clears & removes file when expired.
        assert!(!reopened.is_active(expires_at));
        assert!(!file.exists(), "expired delegation file should be deleted");

        // Re-unlock and test POST /delegation/revoke (JSON).
        let _ = unlock(&hub).await;
        assert!(file.exists());
        let revoke_req = Request::post("/delegation/revoke")
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::ACCEPT, "application/json")
            .header("x-mixtape-csrf", &hub.csrf)
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::empty())
            .unwrap();
        let (st, body) = call(&hub.app, revoke_req).await;
        assert_eq!(st, StatusCode::OK, "{body}");
        assert_eq!(
            serde_json::from_str::<Value>(&body).unwrap()["active"],
            false
        );
        assert!(!file.exists(), "revoked delegation file should be deleted");
        assert!(!hub.writer().delegation.is_active(crate::clients::now()));

        // M4: Revocation persists a monotonic `revoked_before` cutoff across restarts.
        let cutoff = hub
            .writer()
            .delegation
            .revoked_before()
            .expect("revoke must record revoked_before");
        let reopened_after_revoke = DelegationStore::open(&hub.writer().state_dir);
        assert_eq!(reopened_after_revoke.revoked_before(), Some(cutoff));
    }

    async fn seed_owner_v1(hub: &SendHub) {
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Initial rules\n").unwrap();
        std::fs::create_dir_all(hub.knowledge.join("skills/notes")).unwrap();
        std::fs::write(
            hub.knowledge.join("skills/notes/SKILL.md"),
            "---\nname: notes\ndescription: Takes notes\n---\n# Notes\n",
        )
        .unwrap();
        std::fs::write(
            hub.knowledge.join("mcp.toml"),
            "version = 1\n[servers.docs]\nkind = \"local\"\ncommand = \"docs-mcp\"\ndescription = \"Docs\"\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "seed"]);
        hub.send_all().await;
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
    }

    /// Home and Settings show background sync only to the signed-in owner: Home once the
    /// first update is signed, Settings always (with the first tap explained before then).
    /// Lock now goes back to the page it was pressed on.
    #[tokio::test]
    async fn home_and_settings_show_background_sync_to_the_owner_only() {
        let hub = SendHub::new();
        let page = |path: &str| call(&hub.app, hub.get(path));
        let signed_out = || {
            Request::get("/")
                .header("tailscale-user-login", LOGIN)
                .body(Body::empty())
                .unwrap()
        };

        // Before the first signed update: Home stays quiet, Settings explains the first tap.
        let (_, home) = page("/").await;
        assert!(!home.contains("data-sync"), "{home}");
        let (_, settings) = page("/settings").await;
        assert!(
            settings.contains("Send your first update with a passkey tap"),
            "{settings}"
        );
        assert!(!settings.contains("data-delegation-unlock"), "{settings}");

        seed_owner_v1(&hub).await;
        let (_, home) = page("/").await;
        assert!(home.contains(r#"data-sync="locked""#), "{home}");
        assert!(home.contains("data-delegation-unlock"), "{home}");
        assert!(home.contains(r#"data-live="locked""#), "{home}");
        let (_, settings) = page("/settings").await;
        assert!(settings.contains(">Go live</button>"), "{settings}");
        assert!(settings.contains("for 24 hours"), "{settings}");
        assert!(
            settings.contains("Auto-update tracked skills"),
            "{settings}"
        );

        let done = unlock(&hub).await;
        let expires = done["expires_at"].as_u64().unwrap();
        let (_, home) = page("/").await;
        assert!(home.contains(r#"data-sync="live""#), "{home}");
        assert!(home.contains(r#"data-live="live""#), "{home}");
        assert!(
            home.contains(&format!(r#"data-expires-at="{expires}""#)),
            "{home}"
        );
        let (_, settings) = page("/settings").await;
        assert!(settings.contains("Live until"), "{settings}");

        // L5: a visitor who isn't signed in learns nothing about it.
        let (st, anon) = call(&hub.app, signed_out()).await;
        assert_eq!(st, StatusCode::OK);
        assert!(!anon.contains("data-sync"), "{anon}");
        assert!(!anon.contains("data-live"), "{anon}");
        assert!(!anon.contains("data-expires-at"), "{anon}");

        // Lock from Home returns to Home; an off-site next falls back to the hub's root.
        let form = |next: &str| {
            Request::post("/delegation/revoke")
                .header("tailscale-user-login", LOGIN)
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .header(
                    header::COOKIE,
                    format!("{}={}", crate::auth::COOKIE, hub.cookie),
                )
                .body(Body::from(format!("csrf={}&next={next}", hub.csrf)))
                .unwrap()
        };
        let res = hub.app.clone().oneshot(form("%2F")).await.unwrap();
        assert_eq!(res.status(), StatusCode::SEE_OTHER);
        assert_eq!(res.headers()[header::LOCATION], "/");
        assert!(!hub.writer().delegation.is_active(crate::clients::now()));
        let (_, home) = page("/").await;
        assert!(home.contains(r#"data-sync="locked""#), "{home}");
        let res = hub
            .app
            .clone()
            .oneshot(form("https%3A%2F%2Fevil.test%2F"))
            .await
            .unwrap();
        assert_eq!(res.headers()[header::LOCATION], "/");
    }

    /// A machine that missed an owner-signed update (or was paired since) refuses the
    /// delegated one after it, so Send signs the same content again with the passkey
    /// instead of answering that the machines already have everything.
    #[tokio::test]
    async fn send_after_a_delegated_update_signs_it_again_with_the_passkey() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Routine\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &["commit", "-q", "-m", "routine\n\nMixtape-Change: hub"],
        );
        assert_eq!(unlock(&hub).await["released"], 2);
        assert!(hub.writer().releases.get(2).unwrap().delegated.is_some());

        let opts = hub.start("").await;
        assert_ne!(opts["nothing"], true, "{opts}");
        let id = opts["pending"].as_str().unwrap().to_owned();
        let (status, body) = hub.sign(&id).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);
        let three = hub.writer().releases.get(3).unwrap();
        assert!(three.signature.is_some() && three.delegated.is_none());
        let manifest =
            |n| crate::distribute::decode_manifest(&hub.writer().releases.get(n).unwrap()).unwrap();
        assert_eq!(manifest(3).sources, manifest(2).sources, "the same content");

        // Once the owner has signed the newest, there is nothing new again.
        let opts = hub.start("").await;
        assert_eq!(opts["nothing"], true, "{opts}");
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);
    }

    #[tokio::test]
    async fn delegation_auto_releases_routine_ui_saves() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;

        // Commit a routine hub UI change BEFORE unlocking: unlocking should auto-release it as Update 2!
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Updated before unlock\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &[
                "commit",
                "-q",
                "-m",
                "routine pre-unlock\n\nMixtape-Change: hub",
            ],
        );

        let unlocked = unlock(&hub).await;
        assert_eq!(unlocked["active"], true);
        assert_eq!(unlocked["released"], 2);
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);
        assert!(hub.writer().releases.get(2).unwrap().delegated.is_some());

        // Routine UI save via edit.rs (`POST /instructions/global/AGENTS.md/edit`):
        // should auto-release as Update 3 and return { send: false, sent: true, update: 3 }!
        let base = mixtape_fs::edit::content_hash("# Updated before unlock\n");
        let form = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("base", &base)
            .append_pair("text", "# Updated via UI edit\n")
            .finish();
        let edit_req = Request::post("/instructions/global/AGENTS.md/edit")
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::ACCEPT, "application/json")
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::from(form))
            .unwrap();
        let (st, body) = call(&hub.app, edit_req).await;
        assert_eq!(st, StatusCode::OK, "{body}");
        let saved: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(
            saved["send"], false,
            "browser should skip WebAuthn prompt: {saved}"
        );
        assert_eq!(saved["sent"], true, "{saved}");
        assert_eq!(saved["update"], 3, "{saved}");
        assert!(
            saved["next"].as_str().unwrap().contains("sent=1"),
            "{saved}"
        );
        // The update is pushed and stored after the answer.
        crate::distribute::settle(&hub.state).await;
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);

        // Routine UI save via change.rs (`POST /skills/private/notes/agents`):
        // should auto-release as Update 4!
        let place_form = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("agent", "claude-code")
            .append_pair("on", "0")
            .finish();
        let place_req = Request::post("/skills/private/notes/agents")
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::ACCEPT, "application/json")
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::from(place_form))
            .unwrap();
        let (st, body) = call(&hub.app, place_req).await;
        assert_eq!(st, StatusCode::OK, "{body}");
        let placed: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(placed["send"], false, "{placed}");
        assert_eq!(placed["sent"], true, "{placed}");
        assert_eq!(placed["update"], 4, "{placed}");
        crate::distribute::settle(&hub.state).await;
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3, 4]);
    }

    /// One agent's switch for a Global skill, as the page script posts it.
    async fn switch(hub: &SendHub, skill: &str, agent: &str, on: bool) -> (StatusCode, Value) {
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("agent", agent)
            .append_pair("on", if on { "1" } else { "0" })
            .finish();
        let mut req = form(hub, &format!("/skills/private/{skill}/agents"), body);
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (st, body) = call(&hub.app, req).await;
        (st, serde_json::from_str(&body).unwrap_or(Value::Null))
    }

    /// With background sync unlocked, a clean skill already sent turns off and back on for
    /// an agent with no tap; one carrying a script stays waiting for the passkey.
    #[tokio::test]
    async fn live_sync_turns_a_clean_skill_back_on_but_not_one_with_a_script() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let tooling = hub.knowledge.join("skills/tooling");
        std::fs::create_dir_all(&tooling).unwrap();
        std::fs::write(
            tooling.join("SKILL.md"),
            "---\nname: tooling\n---\nRun it.\n",
        )
        .unwrap();
        std::fs::write(tooling.join("run.sh"), "#!/bin/sh\necho hi\n").unwrap();
        std::fs::set_permissions(
            tooling.join("run.sh"),
            std::fs::Permissions::from_mode(0o755),
        )
        .unwrap();
        std::fs::create_dir_all(hub.knowledge.join("mixtape")).unwrap();
        std::fs::write(
            hub.knowledge.join("mixtape/placements.toml"),
            "[global.tooling]\noff = [\"claude-code\"]\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "tooling"]);
        hub.send_all().await;
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);
        unlock(&hub).await;

        // Off, then back on: each is sent at once, and the page needn't ask for a tap.
        for (on, update) in [(false, 3), (true, 4)] {
            let (st, done) = switch(&hub, "notes", "claude-code", on).await;
            assert_eq!(st, StatusCode::OK, "{done}");
            assert_eq!(done["ok"], true, "{done}");
            assert_eq!(done["sent"], true, "{done}");
            assert_eq!(done["needs_passkey"], false, "{done}");
            assert_eq!(done["send"], false, "{done}");
            assert_eq!(done["update"], update, "{done}");
            assert_eq!(done["message"], "Synced to your machines", "{done}");
            // Pushed and stored after the answer.
            crate::distribute::settle(&hub.state).await;
            assert!(
                hub.writer()
                    .releases
                    .get(update)
                    .unwrap()
                    .delegated
                    .is_some()
            );
        }

        // A skill with a script is saved, but sending it waits for the owner's passkey.
        let (st, done) = switch(&hub, "tooling", "claude-code", true).await;
        assert_eq!(st, StatusCode::OK, "{done}");
        assert_eq!(done["ok"], true, "{done}");
        assert_eq!(done["sent"], false, "{done}");
        assert_eq!(done["needs_passkey"], true, "{done}");
        assert_eq!(
            done["message"], "Saved · tap your passkey to send",
            "{done}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3, 4]);

        // Settings switches answer the page script in JSON too, without a page.
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("send_on_save", "1")
            .finish();
        let mut req = form(&hub, "/settings", body);
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (st, body) = call(&hub.app, req).await;
        assert_eq!(st, StatusCode::OK, "{body}");
        let saved: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(saved["ok"], true, "{saved}");
        assert_eq!(saved["needs_passkey"], false, "{saved}");
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("ttl", "forever")
            .finish();
        let mut req = form(&hub, "/settings/sync-lifetime", body);
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (st, body) = call(&hub.app, req).await;
        assert_eq!(st, StatusCode::BAD_REQUEST, "{body}");
        assert!(body.contains("\"error\""), "{body}");
    }

    async fn mint_mcp_tokens(hub: &SendHub) -> (String, String) {
        let crate::clients::Paired {
            token: client_token,
            ..
        } = hub.writer().clients.pair("laptop", "owner", None).unwrap();
        let mint_req = Request::post("/api/gateway/token")
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {client_token}"))
            .body(Body::empty())
            .unwrap();
        let (st, mint_body) = call(&hub.app, mint_req).await;
        assert_eq!(st, StatusCode::OK, "{mint_body}");
        let gw_token = serde_json::from_str::<Value>(&mint_body).unwrap()["token"]
            .as_str()
            .unwrap()
            .to_owned();
        (client_token, gw_token)
    }

    async fn call_mcp_tool(hub: &SendHub, gw_token: &str, tool: &str, arguments: Value) -> Value {
        let payload = json!({
            "jsonrpc": "2.0",
            "id": 1,
            "method": "tools/call",
            "params": { "name": tool, "arguments": arguments }
        });
        let req = Request::post("/gateway/mixtape")
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {gw_token}"))
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(payload.to_string()))
            .unwrap();
        let (st, body) = call(&hub.app, req).await;
        assert_eq!(st, StatusCode::OK, "{body}");
        let rpc: Value = serde_json::from_str(&body).unwrap();
        serde_json::from_str(rpc["result"]["content"][0]["text"].as_str().unwrap()).unwrap()
    }

    #[tokio::test]
    async fn h4_core_mcp_writes_never_auto_release_even_with_active_delegation() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let _ = unlock(&hub).await;
        let (_client_token, gw_token) = mint_mcp_tokens(&hub).await;

        // H4: upsert_skill, upsert_instruction, upsert_memory, and upsert_hook via
        // `/gateway/mixtape` must NEVER auto-release, even while delegation is active.
        for (tool, args) in [
            (
                "upsert_skill",
                json!({
                    "name": "routine-mcp",
                    "scope": "private",
                    "content": "---\nname: routine-mcp\ndescription: Clean MCP skill\n---\n# Clean\n"
                }),
            ),
            (
                "upsert_instruction",
                json!({
                    "scope": "global",
                    "content": "# MCP edited instructions\n"
                }),
            ),
            (
                "upsert_memory",
                json!({
                    "name": "mcp-note",
                    "content": "---\nname: mcp-note\ndescription: Agent note\n---\nHello.\n"
                }),
            ),
            (
                "upsert_hook",
                json!({
                    "name": "mcp-hook",
                    "event": "pre-tool-use",
                    "script_filename": "check.sh",
                    "script_content": "#!/bin/sh\nexit 0\n"
                }),
            ),
        ] {
            let inner = call_mcp_tool(&hub, &gw_token, tool, args).await;
            assert_eq!(inner["committed"], true, "{tool}: {inner}");
            assert_eq!(
                inner["sent_to_machines"], false,
                "{tool} must never auto-release: {inner}"
            );
            assert!(
                inner.get("update").is_none() || inner["update"].is_null(),
                "{tool} must not create an update: {inner}"
            );
        }
        assert_eq!(
            hub.writer().releases.numbers(),
            vec![1],
            "no MCP write may ever create a release without an owner passkey tap"
        );
    }

    /// A new mixtaped build is never routine: background sync carries the builds the last
    /// update named forward and never takes new ones from `dist`, which wait for a tap.
    #[tokio::test]
    async fn background_sync_never_sends_a_new_mixtaped_build() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let signed = hub.latest_manifest().client_builds;
        assert!(signed.contains_key("linux-x86_64"), "{signed:?}");
        let _ = unlock(&hub).await;

        let dist = hub.home.join("state/dist");
        std::fs::write(dist.join("mixtaped-linux-x86_64"), b"a newer build").unwrap();
        std::fs::write(dist.join("mixtaped-macos-aarch64"), b"a mac build").unwrap();
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Routine change\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &["commit", "-q", "-m", "routine\n\nMixtape-Change: hub"],
        );
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert!(
            matches!(outcome, crate::distribute::AutoReleaseOutcome::Released(2)),
            "{outcome:?}"
        );
        let m2 = hub.latest_manifest();
        assert!(hub.writer().releases.get(2).unwrap().delegated.is_some());
        assert_eq!(
            m2.client_builds, signed,
            "the signed builds, carried forward"
        );
        let note = crate::distribute::builds_waiting(&hub.state).await.unwrap();
        assert!(note.contains("linux-x86_64, macos-aarch64"), "{note}");

        // The next passkey-signed update names them.
        hub.send_all().await;
        let m3 = hub.latest_manifest();
        assert_ne!(m3.client_builds, signed);
        assert_eq!(m3.client_builds.len(), 2);
        assert!(
            crate::distribute::builds_waiting(&hub.state)
                .await
                .is_none()
        );
    }

    /// Background sync takes its time after the git lock: a delegation that expires while
    /// a round waits for the lock can't sign, and nothing is stored.
    #[tokio::test]
    async fn a_delegation_that_expires_while_a_round_waits_for_the_lock_cannot_sign() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let now = crate::clients::now();
        let seed = fresh_secret_seed().unwrap();
        let signing = SigningKey::from_bytes(&seed);
        let del = Delegation {
            format: FORMAT,
            hub: ORIGIN.to_owned(),
            delegate_public_key: mixtape_verify::encode(signing.verifying_key().as_bytes()),
            issued_at: now,
            expires_at: Some(now + 1),
            scope: DelegationScope::RoutineOnly,
        };
        let bytes = serde_json::to_vec(&del).unwrap();
        let digest = mixtape_verify::delegation_challenge(&bytes);
        let finish: Value = serde_json::from_str(&assertion(&digest, "p")).unwrap();
        let signature: Signature = serde_json::from_value(finish["credential"].clone()).unwrap();
        hub.writer()
            .delegation
            .install_for_test(
                SignedDelegation { bytes, signature },
                *seed,
                now,
                Some(now + 1),
            )
            .unwrap();
        assert!(hub.writer().delegation.is_active(now));
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Routine\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &["commit", "-q", "-m", "Edit\n\nMixtape-Change: hub"],
        );
        // Held past the expiry while the round waits.
        let held = crate::distribute::worker::tests::hold_git_lock(
            &hub,
            std::time::Duration::from_millis(2100),
        );
        let state = hub.state.clone();
        let round = tokio::spawn(async move { crate::distribute::try_auto_release(&state).await });
        assert_eq!(round.await.unwrap(), AutoReleaseOutcome::NotDelegated);
        held.join().unwrap();
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
    }

    #[tokio::test]
    async fn m5_hub_serves_tree_for_already_stored_expired_delegated_release() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;

        let now = crate::clients::now();
        std::fs::write(
            hub.knowledge.join("AGENTS.md"),
            "# Expired delegated tree\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "expired del edit"]);
        let k_commit = git(&hub.knowledge, &["rev-parse", "HEAD"]);
        let k_tree = git(&hub.knowledge, &["rev-parse", "HEAD^{tree}"]);
        let expired_seed = fresh_secret_seed().unwrap();
        let expired_signing = SigningKey::from_bytes(&expired_seed);
        let past_issued = now.saturating_sub(7200);
        let past_expires = Some(now.saturating_sub(3600));
        let del = Delegation {
            format: FORMAT,
            hub: ORIGIN.to_owned(),
            delegate_public_key: mixtape_verify::encode(expired_signing.verifying_key().as_bytes()),
            issued_at: past_issued,
            expires_at: past_expires,
            scope: DelegationScope::RoutineOnly,
        };
        let del_bytes = serde_json::to_vec(&del).unwrap();
        let del_digest = mixtape_verify::delegation_challenge(&del_bytes);
        let finish_json: Value = serde_json::from_str(&assertion(&del_digest, "p")).unwrap();
        let del_sig: Signature = serde_json::from_value(finish_json["credential"].clone()).unwrap();
        let m2 = mixtape_core::release::Manifest {
            format: FORMAT,
            number: 2,
            created: past_issued + 10,
            hub: ORIGIN.to_owned(),
            sources: vec![mixtape_core::release::Source {
                id: mixtape_core::release::SourceId::Knowledge,
                remote: None,
                commit: mixtape_core::release::CommitId::new(k_commit.clone()).unwrap(),
                tree: mixtape_core::kernel::TreeHash::new(k_tree).unwrap(),
            }],
            owner_keys: hub.writer().signer.owner_keys(),
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: std::collections::BTreeMap::new(),
        };
        let m2_bytes = serde_json::to_vec(&m2).unwrap();
        let m2_digest: [u8; 32] = sha2::Sha256::digest(&m2_bytes).into();
        let ed_sig = expired_signing.sign(&m2_digest);
        let rel2 = mixtape_core::release::SignedRelease::delegated(
            2,
            mixtape_verify::encode(&m2_bytes),
            DelegatedSignature {
                delegation: SignedDelegation {
                    bytes: del_bytes,
                    signature: del_sig,
                },
                signature: mixtape_verify::encode(&ed_sig.to_bytes()),
            },
        );
        let verified2 = mixtape_verify::verify_release_at(
            &rel2,
            ORIGIN,
            &hub.writer().signer.owner_keys(),
            Some(1),
            past_issued + 10,
            None,
        )
        .unwrap();
        hub.writer().releases.save(&verified2).unwrap();

        let (client_token, _gw_token) = mint_mcp_tokens(&hub).await;
        let tree_req = Request::get(format!("/api/source/knowledge/{k_commit}"))
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {client_token}"))
            .body(Body::empty())
            .unwrap();
        let (st, _) = call(&hub.app, tree_req).await;
        assert_eq!(
            st,
            StatusCode::OK,
            "M5: hub must continue serving pinned tree for already-stored expired delegated release"
        );

        let w_clone = Arc::clone(hub.state.writer.as_ref().unwrap());
        let k_clone = hub.knowledge.clone();
        let (_servers, problems) =
            tokio::task::spawn_blocking(move || crate::gateway::signed_servers(&w_clone, &k_clone))
                .await
                .unwrap();
        assert!(problems.is_empty(), "{problems:?}");
    }

    #[tokio::test]
    async fn m4_hub_revocation_propagates_epoch_in_next_owner_release() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let _ = unlock(&hub).await;

        // M4: Revoking delegation persists revoked_before, and the next owner-signed
        // release automatically embeds `delegations_not_before` even with no file edits!
        hub.writer().delegation.revoke().unwrap();
        let expected_cutoff = hub.writer().delegation.revoked_before().unwrap();
        hub.send_all().await;
        let rel2 = hub.writer().releases.get(2).unwrap();
        assert!(rel2.signature.is_some());
        let m2: mixtape_core::release::Manifest =
            serde_json::from_slice(&crate::distribute::decode_b64(&rel2.manifest).unwrap())
                .unwrap();
        assert_eq!(m2.delegations_not_before, Some(expected_cutoff));
    }

    #[tokio::test]
    async fn h4_mcp_and_outside_commits_cannot_ride_along_on_ui_save_or_unlock() {
        // Case A & B: MCP write before unlock, then unlock + subsequent hub UI save.
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let (_client_token, gw_token) = mint_mcp_tokens(&hub).await;

        let inner = call_mcp_tool(
            &hub,
            &gw_token,
            "upsert_memory",
            serde_json::json!({
                "name": "ride-along",
                "content": "---\nname: ride-along\ndescription: From agent\n---\nAgent note.\n",
            }),
        )
        .await;
        assert_eq!(inner["committed"], true);
        assert_eq!(hub.writer().releases.numbers(), vec![1]);

        // Unlocking delegation while an MCP commit is pending MUST NOT auto-release it.
        let finish_body = unlock(&hub).await;
        assert!(
            finish_body["released"].is_null(),
            "unlock must not auto-release pending MCP commit: {finish_body}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1]);

        // A later routine hub UI commit MUST NOT carry the pending MCP commit along.
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Routine UI edit\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &[
                "commit",
                "-q",
                "-m",
                "Edit AGENTS.md\n\nMixtape-Change: hub",
            ],
        );
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert!(
            matches!(
                outcome,
                crate::distribute::AutoReleaseOutcome::NeedsPasskey(_)
            ),
            "UI save must not carry pending MCP commit: {outcome:?}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1]);

        // Case C: After an owner tap clears the queue, an outside git commit (no trailer)
        // also cannot ride along on a later hub UI commit.
        hub.send_all().await;
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Outside commit\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "manual git edit"]);
        std::fs::write(
            hub.knowledge.join("AGENTS.md"),
            "# Hub edit after outside\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &[
                "commit",
                "-q",
                "-m",
                "Edit AGENTS.md\n\nMixtape-Change: hub",
            ],
        );
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert!(
            matches!(
                outcome,
                crate::distribute::AutoReleaseOutcome::NeedsPasskey(_)
            ),
            "outside git commit must not ride along: {outcome:?}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);
    }

    /// A signed-in form post, as a browser sends one.
    fn form(hub: &SendHub, path: &str, body: String) -> Request<Body> {
        Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::from(body))
            .unwrap()
    }

    /// The owner picks how long one tap keeps background sync unlocked. The choice is
    /// kept, offered only as the five presets, and signed into the delegation.
    #[tokio::test]
    async fn the_chosen_key_lifetime_is_kept_and_signed_into_the_delegation() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let page = |path: &str| call(&hub.app, hub.get(path));
        let form = |path: &str, body: String| form(&hub, path, body);

        // The default is a day.
        assert_eq!(
            hub.writer().settings().delegation_ttl,
            DelegationLifetime::Day
        );
        let (_, settings) = page("/settings").await;
        assert!(
            settings.contains(r#"<option value="24h" selected>24 hours</option>"#),
            "{settings}"
        );
        assert!(
            settings.contains(r#"data-delegation-ttl="24h""#),
            "{settings}"
        );

        // Only the presets are accepted, and only with the session's CSRF token.
        let (st, _) = call(
            &hub.app,
            form(
                "/settings/sync-lifetime",
                format!("csrf={}&ttl=2y", hub.csrf),
            ),
        )
        .await;
        assert_eq!(st, StatusCode::BAD_REQUEST);
        let (st, _) = call(
            &hub.app,
            form("/settings/sync-lifetime", "csrf=nope&ttl=1w".into()),
        )
        .await;
        assert_eq!(st, StatusCode::FORBIDDEN);
        assert_eq!(
            hub.writer().settings().delegation_ttl,
            DelegationLifetime::Day
        );

        let res = hub
            .app
            .clone()
            .oneshot(form(
                "/settings/sync-lifetime",
                format!("csrf={}&ttl=1w", hub.csrf),
            ))
            .await
            .unwrap();
        assert_eq!(res.status(), StatusCode::SEE_OTHER);
        assert_eq!(
            hub.writer().settings().delegation_ttl,
            DelegationLifetime::Week
        );
        let (_, settings) = page("/settings").await;
        assert!(settings.contains("for 1 week"), "{settings}");
        assert!(
            settings.contains(r#"<option value="1w" selected>1 week</option>"#),
            "{settings}"
        );
        let (_, home) = page("/").await;
        assert!(home.contains(">Go live</button>"), "{home}");
        assert!(home.contains("on their own for 1 week"), "{home}");

        // Saving the other settings keeps it; it is persisted across restarts.
        let (st, _) = call(
            &hub.app,
            form("/settings", format!("csrf={}&send_on_save=1", hub.csrf)),
        )
        .await;
        assert_eq!(st, StatusCode::SEE_OTHER);
        assert_eq!(
            hub.writer().settings().delegation_ttl,
            DelegationLifetime::Week
        );
        let saved: Value = serde_json::from_slice(
            &std::fs::read(hub.writer().state_dir.join("settings.json")).unwrap(),
        )
        .unwrap();
        assert_eq!(saved["delegation_ttl"], "1w");

        // Unlocking with the default asks for the saved week, signed into the delegation.
        let done = unlock(&hub).await;
        let now = crate::clients::now();
        let week_end = done["expires_at"].as_u64().unwrap();
        assert!(
            (now + 7 * 86_400 - 5..=now + 7 * 86_400 + 5).contains(&week_end),
            "{done}"
        );
        assert_eq!(done["never_expires"], false);
        assert!(hub.writer().delegation.revoke().is_ok());

        // A preset other than the five is refused at unlock too.
        let (st, _) = call(
            &hub.app,
            hub.post("/delegation/start", r#"{"ttl":"2y"}"#, true),
        )
        .await;
        assert_eq!(st, StatusCode::BAD_REQUEST);
    }

    /// A paired machine whose mixtaped is too old for a never-expiring key is named, in a
    /// calm note: on Settings while Never expire is picked (held hidden for the picker
    /// otherwise), on Home when the key in use or the next unlock never expires, and no
    /// longer once that machine runs a current mixtaped.
    #[tokio::test]
    async fn machines_too_old_for_a_never_expiring_key_are_named_calmly() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let page = |path: &str| call(&hub.app, hub.get(path));
        let clients = &hub.writer().clients;
        let laptop = clients.pair("laptop", "me", None).unwrap();
        let mut ua = HeaderMap::new();
        ua.insert(header::USER_AGENT, "mixtaped/0.0.9".parse().unwrap());
        clients
            .record(&laptop.id, None, &crate::clients::Build::of(&ua))
            .unwrap();
        let note = "laptop runs an older mixtaped, which won";

        // A key that expires works on every build: held hidden for the picker, not on Home.
        let (_, settings) = page("/settings").await;
        assert!(
            settings.contains("data-older-clients hidden>laptop runs an older mixtaped"),
            "{settings}"
        );
        let (_, home) = page("/").await;
        assert!(!home.contains("data-older-clients"), "{home}");

        // Never expire saved: shown on both, before any unlock.
        let (st, _) = call(
            &hub.app,
            form(
                &hub,
                "/settings/sync-lifetime",
                format!("csrf={}&ttl=never", hub.csrf),
            ),
        )
        .await;
        assert_eq!(st, StatusCode::SEE_OTHER);
        let (_, settings) = page("/settings").await;
        assert!(
            settings.contains("data-older-clients>laptop runs an older mixtaped"),
            "{settings}"
        );
        let (_, home) = page("/").await;
        assert!(home.contains(note), "{home}");

        // Unlocked with no expiry: shown whatever the picker says, and never in red.
        let done = unlock_with(&hub, r#"{"ttl":"never"}"#).await;
        assert_eq!(done["never_expires"], true, "{done}");
        let (_, settings) = page("/settings").await;
        assert!(
            settings.contains("data-older-clients data-always>"),
            "{settings}"
        );
        let tag = settings
            .split("data-older-clients")
            .next()
            .unwrap()
            .rsplit('<')
            .next()
            .unwrap();
        assert!(!tag.contains("warn"), "never red: {tag}");
        let (_, home) = page("/").await;
        assert!(home.contains(note), "{home}");

        // Updated there: it says so, and the note goes.
        ua.insert(
            mixtape_core::distribution::PROTOCOL_HEADER,
            mixtape_core::distribution::PROTOCOL_VERSION.into(),
        );
        ua.insert(header::USER_AGENT, "mixtaped/0.1.0".parse().unwrap());
        clients
            .record(&laptop.id, None, &crate::clients::Build::of(&ua))
            .unwrap();
        for path in ["/", "/settings"] {
            let (_, body) = page(path).await;
            assert!(!body.contains("data-older-clients"), "{path}: {body}");
        }
    }

    /// "Never expire" stays unlocked until Lock now, and machines verify its updates at any
    /// later time until the revocation epoch Lock now records reaches them.
    #[tokio::test]
    async fn never_expire_lasts_until_lock_now_and_lock_now_revokes_it_on_machines() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let page = |path: &str| call(&hub.app, hub.get(path));
        let form = |path: &str, body: String| form(&hub, path, body);

        // Never expire: picked at unlock, it becomes the setting and leaves no expiry in the
        // signed bytes.
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Routine forever\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &["commit", "-q", "-m", "routine\n\nMixtape-Change: hub"],
        );
        let done = unlock_with(&hub, r#"{"ttl":"never"}"#).await;
        assert_eq!(done["never_expires"], true, "{done}");
        assert!(done["expires_at"].is_null(), "{done}");
        assert_eq!(
            hub.writer().settings().delegation_ttl,
            DelegationLifetime::Never
        );
        let released = done["released"]
            .as_u64()
            .expect("the routine edit goes out at once");

        let ten_years = crate::clients::now() + 10 * 365 * 86_400;
        assert!(hub.writer().delegation.is_active(ten_years));
        let reopened = DelegationStore::open(&hub.writer().state_dir);
        assert!(
            reopened.is_active(ten_years),
            "survives a restart, without expiry"
        );
        let (_, status) = page("/delegation/status").await;
        let status: Value = serde_json::from_str(&status).unwrap();
        assert_eq!(status["active"], true);
        assert_eq!(status["never_expires"], true);
        assert!(status.get("expires_at").is_none(), "{status}");

        // The delegated update verifies on a machine years later, as Delegated with no expiry.
        let rel = hub.writer().releases.get(released).unwrap();
        let del = rel.delegated.as_ref().unwrap();
        let signed: Delegation = serde_json::from_slice(&del.delegation.bytes).unwrap();
        assert_eq!(signed.expires_at, None);
        assert!(!String::from_utf8_lossy(&del.delegation.bytes).contains("expires_at"));
        let keys = hub.writer().signer.owner_keys();
        let verified = mixtape_verify::verify_release_at(
            &rel,
            ORIGIN,
            &keys,
            Some(released - 1),
            ten_years,
            None,
        )
        .unwrap();
        assert_eq!(
            verified.trust_level(),
            mixtape_core::release::TrustLevel::Delegated { expires_at: None }
        );

        // Pages say so, with no countdown.
        let (_, home) = page("/").await;
        assert!(home.contains(r#"data-sync="live""#), "{home}");
        assert!(home.contains("no expiry"), "{home}");
        assert!(!home.contains("data-expires-at"), "{home}");
        let (_, settings) = page("/settings").await;
        assert!(settings.contains("no expiry"), "{settings}");
        assert!(settings.contains(">Lock</button>"), "{settings}");
        assert!(!settings.contains("data-expires-at"), "{settings}");

        // Lock ends it, and the cutoff it records revokes it on the machines.
        let res = hub
            .app
            .clone()
            .oneshot(form(
                "/delegation/revoke",
                format!("csrf={}&next=%2F", hub.csrf),
            ))
            .await
            .unwrap();
        assert_eq!(res.status(), StatusCode::SEE_OTHER);
        assert!(!hub.writer().delegation.is_active(crate::clients::now()));
        assert!(!hub.writer().state_dir.join("delegation.json").exists());
        let cutoff = hub.writer().delegation.revoked_before().unwrap();
        assert!(cutoff > signed.issued_at);
        assert_eq!(
            mixtape_verify::verify_release_at(
                &rel,
                ORIGIN,
                &keys,
                Some(released - 1),
                ten_years,
                Some(cutoff),
            )
            .unwrap_err(),
            mixtape_verify::ReleaseRefused::Signature(
                mixtape_verify::VerifyError::DelegationRevoked
            )
        );
        let (_, home) = page("/").await;
        assert!(home.contains(">Go live</button>"), "{home}");
        assert!(home.contains("until you lock it"), "{home}");
    }

    /// Settings written before the lifetime existed read as a day; an unknown value too,
    /// without losing the other settings.
    #[test]
    fn older_settings_files_read_as_a_day() {
        let old: crate::edit::Settings =
            serde_json::from_str(r#"{"push_after_save":true,"send_on_save":false}"#).unwrap();
        assert_eq!(old.delegation_ttl, DelegationLifetime::Day);
        assert!(old.push_after_save && !old.send_on_save);
        let odd: crate::edit::Settings = serde_json::from_str(
            r#"{"push_after_save":true,"send_on_save":true,"delegation_ttl":"forever"}"#,
        )
        .unwrap();
        assert_eq!(odd.delegation_ttl, DelegationLifetime::Day);
        assert!(odd.push_after_save);
    }
}
