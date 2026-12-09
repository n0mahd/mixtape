//! Passkey delegation for seamless background sync (decision 0108).
//!
//! One passkey tap (the sign-in tap, or Resume sync) authorises an ephemeral hybrid
//! `Ed25519 + ML-DSA-87` keypair held by the hub with `DelegationScope::Full` and no
//! expiry. Every saved change (skills, instructions, memory, hooks, MCP servers, scripts,
//! projects, outside commits) then syncs in the background without another tap, while
//! every machine (`mxtp`) still refuses a delegated update that changes the trusted
//! passkeys or the mxtp builds (`mixtape_client::scope`). Delegations signed before
//! decision 0108 keep their routine-only scope and bounded lifetimes, and legacy classical
//! Ed25519 delegations on disk continue loading and signing until replaced.
//!
//! The active delegation and its ephemeral secret seeds are stored in
//! `<state>/delegation.json` (mode `0600`), wrapped in [`zeroize::Zeroizing`] in memory,
//! cleared on expiry, revoke or Pause, and never logged or returned in HTTP responses or
//! `Debug`. Pause sync ends it, advances the revocation epoch machines learn from the next
//! update, and is remembered (`<state>/delegation-revoked.json`), so a sign-in elsewhere
//! doesn't quietly turn sync back on.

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
    DelegatedSignature, Delegation, DelegationLifetime, DelegationScope, ED25519_PUBLIC_KEY_LEN,
    FORMAT, HYBRID_ML_DSA_87_PUBLIC_KEY_LEN, HYBRID_ML_DSA_87_SIGNATURE_LEN, KeyAlg,
    MAX_DELEGATION_TTL, ML_DSA_RELEASE_CONTEXT, Signature, SignedDelegation,
};
use ml_dsa::{Keypair as _, MlDsa87, Seed as MlDsaSeed, SigningKey as MlDsaSigningKey};
use serde::{Deserialize, Serialize};
use zeroize::Zeroizing;

use crate::change::Owner;
use crate::distribute::{AutoReleaseOutcome, rp_id};
use crate::edit::{forbidden, wants_json, writer};
use crate::{AppError, AppState, auth};

/// How long a delegation start ceremony waits for its passkey tap (matches `FLOW_TTL`).
const CEREMONY_TTL: Duration = Duration::from_mins(5);

/// Maximum concurrent pending delegation ceremonies per session.
const CEREMONIES_PER_SESSION: usize = 4;

/// Global cap on pending delegation ceremonies (bounds sign-in ceremonies, which each use
/// a fresh token).
const MAX_PENDING_CEREMONIES: usize = 32;

/// Public status of the hub's delegation. Never includes any secret key material.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
#[allow(clippy::struct_excessive_bools)] // HTTP JSON wire status flags
pub struct DelegationStatus {
    pub active: bool,
    /// When an active delegation ends; `None` while paused or when it never expires.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<u64>,
    /// Active with no expiry: it lasts until Pause sync.
    pub never_expires: bool,
    /// The owner paused background sync; only a passkey tap on Resume starts it again.
    pub paused: bool,
    /// Active delegation uses hybrid post-quantum `Ed25519 + ML-DSA-87` signing.
    pub post_quantum: bool,
}

impl DelegationStatus {
    fn active(expires_at: Option<u64>, post_quantum: bool) -> Self {
        Self {
            active: true,
            expires_at,
            never_expires: expires_at.is_none(),
            paused: false,
            post_quantum,
        }
    }
}

/// Whether a delegation ending at `expires_at` (never, when `None`) is still live at `now`.
fn live(expires_at: Option<u64>, now: u64) -> bool {
    expires_at.is_none_or(|e| now < e)
}

/// Active delegation held in memory. Deliberately has no `Debug` impl so the secret keys
/// can never be logged.
struct ActiveDelegation {
    delegation: SignedDelegation,
    secret_key: Zeroizing<[u8; 32]>,
    /// 32-byte FIPS 204 ML-DSA-87 seed when the delegation uses `ed25519+ml-dsa-87`, or
    /// `None` for legacy classical Ed25519 delegations loaded from disk.
    pq_secret_key: Option<Zeroizing<[u8; 32]>>,
    issued_at: u64,
    expires_at: Option<u64>,
    /// From the owner-signed bytes: what background sync may send under it.
    scope: DelegationScope,
}

/// A delegation ceremony waiting for the owner's passkey tap.
pub(crate) struct PendingDelegation {
    delegation_bytes: Vec<u8>,
    secret_key: Zeroizing<[u8; 32]>,
    pq_secret_key: Zeroizing<[u8; 32]>,
    issued_at: u64,
    expires_at: Option<u64>,
    scope: DelegationScope,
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
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_secret_key: Option<ZeroizingString>,
    issued_at: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    expires_at: Option<u64>,
}

/// On-disk JSON representation stored at `<state>/delegation-revoked.json` (mode `0600`):
/// the revocation epoch, and whether the owner paused background sync. Files written
/// before decision 0108 have no `paused` and read as not paused.
#[derive(Default, Serialize, Deserialize)]
struct StoredRevocation {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    revoked_before: Option<u64>,
    #[serde(default)]
    paused: bool,
}

/// Stores the active delegation on disk (`0600`), the monotonic revocation epoch and the
/// owner's pause, and pending ceremonies in memory.
pub struct DelegationStore {
    path: PathBuf,
    revoked_path: PathBuf,
    active: Mutex<Option<ActiveDelegation>>,
    /// The revocation epoch and the pause, as `<state>/delegation-revoked.json` holds them.
    revoked: Mutex<StoredRevocation>,
    /// Authenticated owner delegation ceremonies (`/delegation/start`).
    pending: Mutex<HashMap<String, PendingDelegation>>,
    /// Unauthenticated sign-in delegation ceremonies (`/auth/signin/start`), isolated from
    /// `pending` so sign-in floods can never evict an active owner ceremony.
    signin_pending: Mutex<HashMap<String, PendingDelegation>>,
}

impl fmt::Debug for DelegationStore {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("DelegationStore")
            .field("active", &self.status(crate::clients::now()))
            .field("revoked_before", &self.revoked_before())
            .finish_non_exhaustive()
    }
}

/// Generates 32 bytes directly from the OS CSPRNG for an ephemeral signing key seed
/// (used for both the Ed25519 and ML-DSA-87 halves of a hybrid delegation keypair).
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
        let revoked = load_revoked_from_disk(&revoked_path);
        let mut loaded = load_from_disk(&path, crate::clients::now(), revoked.revoked_before);
        if revoked.paused && loaded.take().is_some() {
            // Paused, yet a key was left on disk (a crash mid-pause): it goes now.
            remove_file_quiet(&path);
        }
        Self {
            path,
            revoked_path,
            active: Mutex::new(loaded),
            revoked: Mutex::new(revoked),
            pending: Mutex::new(HashMap::new()),
            signin_pending: Mutex::new(HashMap::new()),
        }
    }

    /// Monotonic client-side revocation cutoff (`delegations_not_before`) persisted across
    /// revocations, pauses and passkey removals. Carried in every later manifest so paired
    /// machines cryptographically reject earlier delegations.
    #[must_use]
    pub fn revoked_before(&self) -> Option<u64> {
        self.revoked.lock().ok().and_then(|g| g.revoked_before)
    }

    /// The owner paused background sync (Pause sync on Settings, or the CLI): signing in
    /// doesn't turn it back on; only Resume sync's passkey tap does.
    #[must_use]
    pub fn is_paused(&self) -> bool {
        self.revoked.lock().is_ok_and(|g| g.paused)
    }

    /// The scope of the live delegation at `now`, if one is active.
    #[must_use]
    pub fn scope(&self, now: u64) -> Option<DelegationScope> {
        let slot = self.active.lock().ok()?;
        slot.as_ref()
            .filter(|a| live(a.expires_at, now))
            .map(|a| a.scope)
    }

    /// Whether signing in should also turn background sync on (or upgrade an older
    /// routine-only delegation to full scope): the owner hasn't paused sync, and there
    /// isn't a live full-scope delegation yet.
    #[must_use]
    pub fn wants_activation(&self, now: u64) -> bool {
        !self.is_paused() && self.scope(now) != Some(DelegationScope::Full)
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
                return DelegationStatus::active(a.expires_at, a.pq_secret_key.is_some());
            }
            *slot = None;
            remove_file_quiet(&self.path);
        }
        DelegationStatus {
            paused: self.is_paused(),
            ..DelegationStatus::default()
        }
    }

    /// True if a live delegation (unexpired, or without an expiry) is active at `now`.
    #[must_use]
    pub fn is_active(&self, now: u64) -> bool {
        self.status(now).active
    }

    /// Revokes any active delegation, zeroizing the secret key in memory, deleting
    /// `<state>/delegation.json`, and advancing the persisted `revoked_before` epoch so
    /// the next update cryptographically revokes earlier delegations on all paired
    /// machines. Doesn't pause: removing a passkey revokes, and the next sign-in starts
    /// sync again.
    ///
    /// # Errors
    /// If persisting `<state>/delegation-revoked.json` fails (the active hub key is still
    /// cleared in memory and removed from disk first).
    pub fn revoke(&self) -> Result<(), String> {
        self.end(None)
    }

    /// Pause sync: [`revoke`](Self::revoke), and remember the pause so no sign-in turns
    /// it back on.
    ///
    /// # Errors
    /// As [`revoke`](Self::revoke).
    pub fn pause(&self) -> Result<(), String> {
        self.end(Some(true))
    }

    fn end(&self, paused: Option<bool>) -> Result<(), String> {
        // Lock `revoked` before `active` (same order as `finish_ceremony`) so Pause and a
        // finishing sign-in can never interleave and undo each other.
        let mut guard = self
            .revoked
            .lock()
            .map_err(|_| "delegation lock poisoned".to_owned())?;
        let active_issued = self
            .active
            .lock()
            .ok()
            .and_then(|mut slot| slot.take().map(|a| a.issued_at));
        remove_file_quiet(&self.path);

        let now = crate::clients::now();
        let min_cutoff = active_issued.map_or(now, |issued| now.max(issued.saturating_add(1)));
        let next = guard
            .revoked_before
            .map_or(min_cutoff, |prev| prev.max(min_cutoff));
        let stored = StoredRevocation {
            revoked_before: Some(next),
            paused: paused.unwrap_or(guard.paused),
        };
        write_private_json(&self.revoked_path, &stored)
            .map_err(|e| format!("couldn't persist delegation revocation epoch: {e}"))?;
        *guard = stored;
        Ok(())
    }

    /// Starts a delegation ceremony: generates a fresh ephemeral hybrid
    /// `Ed25519 + ML-DSA-87` keypair (two independent 32-byte OS CSPRNG seeds), builds the
    /// full-scope [`Delegation`] bytes (`issued_at`, `expires_at = issued_at + ttl`, or no
    /// expiry when `ttl_secs` is `None`, as background sync asks), stores the pending
    /// ceremony bound to `session`, and returns `(pending_id, challenge_digest, expires_at)`.
    /// The challenge, SHA-256 over the domain and those bytes, carries the fresh hybrid
    /// public key, so it is never reused.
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
        self.start_ceremony_in(&self.pending, hub_origin, session, now, ttl_secs)
    }

    /// Like [`start_ceremony`](Self::start_ceremony), but stores the pending ceremony in
    /// the separate unauthenticated sign-in pool so sign-in bursts cannot evict an active
    /// authenticated owner ceremony.
    ///
    /// # Errors
    /// As [`start_ceremony`](Self::start_ceremony).
    pub fn start_signin_ceremony(
        &self,
        hub_origin: &str,
        session: String,
        now: u64,
        ttl_secs: Option<u64>,
    ) -> Result<(String, [u8; 32], Option<u64>), String> {
        self.start_ceremony_in(&self.signin_pending, hub_origin, session, now, ttl_secs)
    }

    fn start_ceremony_in(
        &self,
        pool: &Mutex<HashMap<String, PendingDelegation>>,
        hub_origin: &str,
        session: String,
        now: u64,
        ttl_secs: Option<u64>,
    ) -> Result<(String, [u8; 32], Option<u64>), String> {
        let issued_at = now.max(self.revoked_before().unwrap_or(0));
        let expires_at =
            ttl_secs.map(|ttl| issued_at.saturating_add(ttl.clamp(1, MAX_DELEGATION_TTL)));
        let secret_key = fresh_secret_seed()?;
        let pq_secret_key = fresh_secret_seed()?;
        let signing = SigningKey::from_bytes(&secret_key);
        let pq_seed = Zeroizing::new(MlDsaSeed::from(*pq_secret_key));
        let pq_signing = MlDsaSigningKey::<MlDsa87>::from_seed(&pq_seed);
        let pq_vk = pq_signing.verifying_key().encode();
        let mut hybrid_pk = Vec::with_capacity(HYBRID_ML_DSA_87_PUBLIC_KEY_LEN);
        hybrid_pk.extend_from_slice(signing.verifying_key().as_bytes());
        hybrid_pk.extend_from_slice(pq_vk.as_slice());
        let delegate_public_key = mixtape_verify::encode(&hybrid_pk);

        let delegation = Delegation {
            format: FORMAT,
            hub: hub_origin.to_owned(),
            delegate_public_key,
            delegate_alg: Some(KeyAlg::Ed25519MlDsa87.name().to_owned()),
            issued_at,
            expires_at,
            scope: DelegationScope::Full,
        };
        let delegation_bytes = serde_json::to_vec(&delegation).map_err(|e| e.to_string())?;
        let digest = mixtape_verify::delegation_challenge(&delegation_bytes);

        let id = auth::token();
        if let Ok(mut map) = pool.lock() {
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
            while map.len() >= MAX_PENDING_CEREMONIES {
                let Some(oldest) = map
                    .iter()
                    .min_by_key(|(_, p)| p.expires)
                    .map(|(k, _)| k.clone())
                else {
                    break;
                };
                map.remove(&oldest);
            }
            map.insert(
                id.clone(),
                PendingDelegation {
                    delegation_bytes,
                    secret_key,
                    pq_secret_key,
                    issued_at,
                    expires_at,
                    scope: delegation.scope,
                    session,
                    expires: instant_now + CEREMONY_TTL,
                },
            );
        }
        Ok((id, digest, expires_at))
    }

    fn take_ceremony(&self, id: &str, session: &str) -> Option<PendingDelegation> {
        let pending = self
            .pending
            .lock()
            .ok()
            .and_then(|mut map| map.remove(id))
            .or_else(|| {
                self.signin_pending
                    .lock()
                    .ok()
                    .and_then(|mut map| map.remove(id))
            })?;
        pending.usable_by(session).then_some(pending)
    }

    /// Finishes a ceremony started with [`start_ceremony`](Self::start_ceremony) for
    /// `session`: checks the owner's passkey assertion over the challenge with
    /// [`mixtape_verify::verify_delegation_at`] (the exact hub origin and relying party,
    /// user present and verified, one of `passkeys`' keys, the revocation epoch), records
    /// the key's signature counter, refusing one that went backwards as a cloned
    /// authenticator would ([`mixtape_signer::Signer::record_assertion_use`]), then persists the
    /// delegation (`0600`), clears any pause, and makes it the live one. A ceremony is used
    /// once, whether or not it checks out. Answers [`Activated::StillPaused`] when it
    /// checked out but the owner paused sync meanwhile and this isn't `resume`.
    ///
    /// # Errors
    /// [`Finish::Expired`] for an unknown or expired ceremony, [`Finish::Refused`] when the
    /// assertion doesn't check out, [`Finish::Failed`] when it can't be saved.
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn finish_ceremony(
        &self,
        id: &str,
        session: &str,
        credential: Signature,
        origin: &str,
        passkeys: &mixtape_signer::Signer,
        now: u64,
        resume: bool,
    ) -> Result<Activated, Finish> {
        let pending = self.take_ceremony(id, session).ok_or(Finish::Expired)?;
        let keys = passkeys.owner_keys();
        let signed = SignedDelegation {
            bytes: pending.delegation_bytes,
            signature: credential,
        };
        // Hold `revoked` across verification, pause check, unpause and activation (same
        // lock order as `end()`) so a concurrent Pause can't be undone by a finishing
        // sign-in.
        let mut guard = self
            .revoked
            .lock()
            .map_err(|_| Finish::Failed("delegation lock poisoned".to_owned()))?;
        if let Err(e) =
            mixtape_verify::verify_delegation_at(&signed, origin, &keys, now, guard.revoked_before)
        {
            tracing::warn!("delegation signature refused: {e:?}");
            return Err(Finish::Refused);
        }
        let used = sign_count(&signed.signature)
            .ok_or(Finish::Refused)
            .and_then(|n| {
                passkeys
                    .record_assertion_use(&signed.signature.credential_id, n)
                    .map_err(|e| {
                        tracing::warn!("delegation signature refused: {e}");
                        Finish::Refused
                    })
            });
        used?;
        // A sign-in started before the owner paused sync elsewhere doesn't undo the pause.
        if !resume && guard.paused {
            return Ok(Activated::StillPaused);
        }
        if guard.paused {
            let stored = StoredRevocation {
                revoked_before: guard.revoked_before,
                paused: false,
            };
            write_private_json(&self.revoked_path, &stored).map_err(|e| {
                Finish::Failed(format!("couldn't save that background sync resumed: {e}"))
            })?;
            *guard = stored;
        }
        self.activate(ActiveDelegation {
            delegation: signed,
            secret_key: pending.secret_key,
            pq_secret_key: Some(pending.pq_secret_key),
            issued_at: pending.issued_at,
            expires_at: pending.expires_at,
            scope: pending.scope,
        })
        .map_err(Finish::Failed)?;
        drop(guard);
        if let Some(at) = pending.expires_at {
            tracing::warn!("background sync turned on (expires at {at})");
        } else {
            tracing::warn!("background sync turned on (no expiry; ends with Pause)");
        }
        Ok(Activated::On {
            expires_at: pending.expires_at,
        })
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
            pq_secret_key: active
                .pq_secret_key
                .as_ref()
                .map(|k| ZeroizingString(Zeroizing::new(mixtape_verify::encode(&**k)))),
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
    /// hybrid `Ed25519 + ML-DSA-87` key (or legacy Ed25519 key) if the delegation is live
    /// at `now`. Clears an expired delegation.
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
        let ed_sig = signing.sign(manifest_digest);
        let signature = if let Some(pq_seed_bytes) = &active.pq_secret_key {
            let pq_seed = Zeroizing::new(MlDsaSeed::from(**pq_seed_bytes));
            let pq_signing = MlDsaSigningKey::<MlDsa87>::from_seed(&pq_seed);
            let pq_sig = pq_signing
                .expanded_key()
                .sign_deterministic(manifest_digest, ML_DSA_RELEASE_CONTEXT)
                .ok()?;
            let mut hybrid_sig = Vec::with_capacity(HYBRID_ML_DSA_87_SIGNATURE_LEN);
            hybrid_sig.extend_from_slice(&ed_sig.to_bytes());
            hybrid_sig.extend_from_slice(pq_sig.encode().as_slice());
            mixtape_verify::encode(&hybrid_sig)
        } else {
            mixtape_verify::encode(&ed_sig.to_bytes())
        };
        Some(DelegatedSignature {
            delegation: active.delegation.clone(),
            signature,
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
        let scope = serde_json::from_slice::<Delegation>(&delegation.bytes)
            .map_err(|e| e.to_string())?
            .scope;
        self.activate(ActiveDelegation {
            delegation,
            secret_key: Zeroizing::new(secret_key),
            pq_secret_key: None,
            issued_at,
            expires_at,
            scope,
        })
    }
}

/// What a delegation ceremony that checked out turned on.
#[derive(Debug)]
pub(crate) enum Activated {
    /// Background sync is on with the new delegation, ending at `expires_at` (`None`: never).
    On { expires_at: Option<u64> },
    /// The assertion checked out, but sync was paused meanwhile and stays paused.
    StillPaused,
}

/// Why [`DelegationStore::finish_ceremony`] turned nothing on.
#[derive(Debug)]
pub(crate) enum Finish {
    /// Unknown, expired or someone else's.
    Expired,
    /// The passkey assertion didn't check out.
    Refused,
    /// It checked out but couldn't be saved.
    Failed(String),
}

fn remove_file_quiet(path: &Path) {
    mixtape_fs::atomic::remove_synced(path);
}

fn load_revoked_from_disk(path: &Path) -> StoredRevocation {
    std::fs::read(path)
        .ok()
        .and_then(|raw| serde_json::from_slice::<StoredRevocation>(&raw).ok())
        .unwrap_or_default()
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
    let Some(pk_bytes) = crate::distribute::decode_b64(&signed.delegate_public_key) else {
        remove_file_quiet(path);
        return None;
    };
    let ed_vk = SigningKey::from_bytes(&arr).verifying_key().to_bytes();

    let pq_secret_key = match signed.delegate_key_alg() {
        Some(KeyAlg::EdDsa) => {
            if stored.pq_secret_key.is_some() || pk_bytes.as_slice() != ed_vk.as_slice() {
                remove_file_quiet(path);
                return None;
            }
            None
        }
        Some(KeyAlg::Ed25519MlDsa87) => {
            let Some(pq_raw) = stored.pq_secret_key.as_ref() else {
                remove_file_quiet(path);
                return None;
            };
            let ml_dsa_seed_bytes = match crate::distribute::decode_b64(&pq_raw.0) {
                Some(b) if b.len() == 32 => Zeroizing::new(b),
                _ => {
                    remove_file_quiet(path);
                    return None;
                }
            };
            let mut pq_arr = Zeroizing::new([0u8; 32]);
            pq_arr.copy_from_slice(&ml_dsa_seed_bytes);
            let pq_seed = Zeroizing::new(MlDsaSeed::from(*pq_arr));
            let pq_vk = MlDsaSigningKey::<MlDsa87>::from_seed(&pq_seed)
                .verifying_key()
                .encode();
            if pk_bytes.len() != HYBRID_ML_DSA_87_PUBLIC_KEY_LEN
                || pk_bytes[..ED25519_PUBLIC_KEY_LEN] != ed_vk
                || pk_bytes[ED25519_PUBLIC_KEY_LEN..] != *pq_vk.as_slice()
            {
                remove_file_quiet(path);
                return None;
            }
            Some(pq_arr)
        }
        Some(KeyAlg::Es256) | None => {
            remove_file_quiet(path);
            return None;
        }
    };
    Some(ActiveDelegation {
        delegation: stored.delegation,
        secret_key: arr,
        pq_secret_key,
        issued_at: signed.issued_at,
        expires_at: signed.expires_at,
        scope: signed.scope,
    })
}

/// Writes `value` as JSON to `path` (0600) through a fresh temp file (`create_new`),
/// `sync_all` and a rename, so a reader sees the old file or the new one, never half.
pub(crate) fn write_private_json<T: Serialize>(path: &Path, value: &T) -> Result<(), String> {
    let bytes = Zeroizing::new(serde_json::to_vec(value).map_err(|e| e.to_string())?);
    mixtape_fs::atomic::write_private(path, &bytes).map_err(|e| e.to_string())
}

// ---------------------------------------------------------------- What pages show

/// Background sync's state, as the transport bar's key, Home and Settings show it.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SyncState {
    /// On, and nothing is being sent.
    Synced,
    /// On, and a round is checking, signing or pushing.
    Syncing,
    /// On, but the last round couldn't send (a remote out of reach, an update that needs
    /// the owner's own passkey): changes wait.
    Held,
    /// The owner paused it.
    Paused,
    /// Not turned on yet: one passkey check turns it on.
    Off,
}

impl SyncState {
    /// The word beside the LED.
    #[must_use]
    pub const fn word(self) -> &'static str {
        match self {
            Self::Synced => "Synced",
            Self::Syncing => "Syncing…",
            Self::Held => "Not synced",
            Self::Paused | Self::Off => "Paused",
        }
    }

    /// The LED's class: emerald, pulsing amber, or muted amber.
    #[must_use]
    pub const fn led(self) -> &'static str {
        match self {
            Self::Synced => "live",
            Self::Syncing => "syncing",
            Self::Held | Self::Paused | Self::Off => "locked",
        }
    }

    /// The key's `data-sync` value, for styles and tests.
    #[must_use]
    pub const fn key(self) -> &'static str {
        match self {
            Self::Synced => "synced",
            Self::Syncing => "syncing",
            Self::Held => "held",
            Self::Paused => "paused",
            Self::Off => "off",
        }
    }

    /// The key's tooltip.
    #[must_use]
    pub const fn title(self) -> &'static str {
        match self {
            Self::Synced => "Background sync is on: every change you save reaches your machines",
            Self::Syncing => "Background sync is sending your latest changes",
            Self::Held => "Background sync couldn't send the latest changes yet",
            Self::Paused => "Background sync is paused",
            Self::Off => "Background sync needs one passkey check",
        }
    }

    /// Background sync signs on its own.
    #[must_use]
    pub const fn on(self) -> bool {
        matches!(self, Self::Synced | Self::Syncing | Self::Held)
    }

    /// The state at `now`, from the store and the worker's last round. Cheap: no git.
    pub(crate) fn of(w: &crate::edit::Writer, now: u64) -> Self {
        if !w.delegation.is_active(now) {
            return if w.delegation.is_paused() {
                Self::Paused
            } else {
                Self::Off
            };
        }
        let (running, last) = w.sync.activity();
        if running {
            Self::Syncing
        } else if matches!(
            last,
            Some(AutoReleaseOutcome::Failed(_) | AutoReleaseOutcome::NeedsPasskey(_))
        ) {
            Self::Held
        } else {
            Self::Synced
        }
    }
}

/// Background sync as Home and Settings show it to a signed-in owner. Signed-out visitors
/// never get one, so a page can't tell them whether the hub holds a live delegation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct SyncView {
    pub state: SyncState,
    /// Why the last background round couldn't send, in calm words (a remote out of
    /// reach); never a request to tap a passkey.
    pub problem: Option<String>,
    /// What waits for the owner's own passkey: the trusted passkeys changed since the
    /// last update, or background sync held changes it may not sign on its own (an
    /// agent's commit under a routine-only delegation, a hook, an MCP server). Home and
    /// Settings then offer Send. (New mxtp builds are told apart, on Home's To review.)
    pub needs_tap: Option<String>,
    /// Live delegation is the older routine-only kind (from before decision 0108):
    /// Settings offers a one-tap upgrade to full background sync without pausing first.
    pub routine_only: bool,
}

/// The words for a round that couldn't send, as Home and Settings show them.
fn calm(outcome: &AutoReleaseOutcome) -> Option<String> {
    match outcome {
        AutoReleaseOutcome::Failed(e) if e.contains("couldn't be pushed") => Some(
            "Background sync couldn't reach Knowledge's remote. Your latest changes wait here; it retries on its own."
                .to_owned(),
        ),
        AutoReleaseOutcome::Failed(e) => Some(format!(
            "Background sync couldn't send your latest changes yet: {e}"
        )),
        _ => None,
    }
}

impl SyncView {
    /// The view for this request, or `None` for a read-only hub, a visitor who isn't
    /// signed in, or a hub without a passkey that can sign.
    pub(crate) fn of(s: &AppState, signed_in: bool) -> Option<Self> {
        let w = s.writer.as_ref()?;
        if !signed_in {
            return None;
        }
        let keys = w.signer.owner_keys();
        if keys.is_empty() {
            return None;
        }
        let now = crate::clients::now();
        let state = SyncState::of(w, now);
        let (_, last) = w.sync.activity();
        let problem = last.as_ref().filter(|_| state.on()).and_then(calm);
        let keys_changed = w
            .releases
            .latest()
            .and_then(|r| crate::distribute::decode_manifest(&r))
            .is_some_and(|m| m.owner_keys != keys);
        let needs_recovery =
            !keys_changed && crate::distribute::needs_trusted_key_recovery(w, &keys);
        let held = state.on() && matches!(last, Some(AutoReleaseOutcome::NeedsPasskey(_)));
        let needs_tap = if keys_changed {
            Some("Your passkeys changed. Machines take a new passkey list only from an update your passkey signs.".to_owned())
        } else if needs_recovery {
            Some("Your latest update wasn't signed by a passkey your machines trust yet. Send an update with an existing passkey so your machines can sync again.".to_owned())
        } else {
            held.then(|| {
                "Some changes need your passkey before they reach your machines.".to_owned()
            })
        };
        let routine_only =
            state.on() && w.delegation.scope(now) == Some(DelegationScope::RoutineOnly);
        Some(Self {
            state,
            problem,
            needs_tap,
            routine_only,
        })
    }

    /// Settings and Home offer Send (one passkey tap over the update itself): while sync
    /// is paused or off, or when the passkeys changed.
    pub(crate) fn offers_send(&self) -> bool {
        !self.state.on() || self.needs_tap.is_some()
    }
}

// ---------------------------------------------------------------- HTTP routes

#[derive(Default, Deserialize)]
struct StartRequest {
    /// One of the presets (`24h`, `1w`, `3m`, `1y`, `never`), for scripts. Left out, no
    /// expiry: background sync lasts until Pause sync.
    #[serde(default)]
    ttl: Option<String>,
    /// An exact lifetime in seconds, for tests and scripts; at most a year.
    #[serde(default)]
    ttl_secs: Option<u64>,
}

#[derive(Serialize)]
pub(crate) struct AllowedKey {
    pub id: String,
    #[serde(rename = "type")]
    pub kind: &'static str,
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

/// The owner's keys as WebAuthn's `allowCredentials`.
pub(crate) fn allowed(keys: Vec<mixtape_core::release::OwnerKey>) -> Vec<AllowedKey> {
    keys.into_iter()
        .map(|k| AllowedKey {
            id: k.credential_id,
            kind: "public-key",
        })
        .collect()
}

/// `POST /delegation/start` (Resume sync, or Turn on background sync): creates a fresh
/// ephemeral hybrid `Ed25519 + ML-DSA-87` keypair, builds the full-scope `Delegation`
/// bytes (no expiry unless a script asks for one), stores the 5-minute pending ceremony,
/// and returns WebAuthn `PublicKeyCredentialRequestOptions` with challenge
/// `SHA-256(DELEGATION_CHALLENGE_DOMAIN || delegation.bytes)`.
pub(crate) async fn start(Owner { w, session, body }: Owner<Bytes>) -> Result<Response, AppError> {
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
        (Some(key), _) => match DelegationLifetime::from_key(key) {
            Some(lifetime) => lifetime.ttl_secs(),
            None => {
                return Err(AppError::Bad("Choose 24h, 1w, 3m, 1y or never.".into()));
            }
        },
        (None, Some(secs)) => {
            if secs == 0 || secs > MAX_DELEGATION_TTL {
                return Err(AppError::Bad(
                    "Delegation duration must be between 1 second and one year.".into(),
                ));
            }
            Some(secs)
        }
        (None, None) => DelegationLifetime::default().ttl_secs(),
    };
    let now = crate::clients::now();
    let (pending, digest, expires_at) = w
        .delegation
        .start_ceremony(w.origin(), session, now, ttl)
        .map_err(AppError::Bad)?;
    Ok(Json(StartOptions {
        challenge: mixtape_signer::b64url(&digest),
        rp_id: rp_id(&w),
        allow: allowed(keys),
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

/// The signature counter in an assertion's authenticator data: the four big-endian bytes
/// after the relying party's hash (32 bytes) and the flags (1).
pub(crate) fn sign_count(signature: &Signature) -> Option<u32> {
    use base64::Engine as _;
    let data = base64::engine::general_purpose::URL_SAFE_NO_PAD
        .decode(signature.authenticator_data.trim_end_matches('='))
        .ok()?;
    let bytes: [u8; 4] = data.get(33..37)?.try_into().ok()?;
    Some(u32::from_be_bytes(bytes))
}

/// `POST /delegation/finish`: verifies the passkey assertion with
/// [`mixtape_verify::verify_delegation_at`], clears any pause, persists the active
/// delegation (`0600`), sends whatever is waiting
/// ([`crate::distribute::try_auto_release`]), and returns `{ active, expires_at, released }`.
pub(crate) async fn finish(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w,
        session,
        body: Json(req),
    }: Owner<Json<FinishRequest>>,
) -> Result<Response, AppError> {
    let now = crate::clients::now();
    let expires_at = match w.delegation.finish_ceremony(
        &req.pending,
        &session,
        req.credential,
        w.origin(),
        &w.signer,
        now,
        true,
    ) {
        Ok(Activated::On { expires_at }) => expires_at,
        Ok(Activated::StillPaused) | Err(Finish::Expired) => {
            return Ok(forbidden("That passkey request expired. Try again.\n"));
        }
        Err(Finish::Refused) => {
            return Ok(forbidden(
                "That passkey signature didn't check out, so sync stays paused.\n",
            ));
        }
        Err(Finish::Failed(e)) => {
            tracing::error!("couldn't persist active delegation: {e}");
            return Err(AppError::Internal);
        }
    };
    if let Some(session_key) = w.auth.session_key(&headers) {
        w.auth.mark_verified(&session_key);
    }
    s.ui_events.bump();
    let released = match crate::distribute::try_auto_release(&s).await {
        AutoReleaseOutcome::Released(n) => Some(n),
        _ => None,
    };
    Ok(Json(FinishResponse {
        active: true,
        expires_at,
        never_expires: expires_at.is_none(),
        released,
    })
    .into_response())
}

/// `POST /delegation/revoke` and `POST /settings/sync/pause`: Pause sync. Deletes
/// `<state>/delegation.json`, zeroizes the ephemeral key in memory, advances the
/// revocation epoch and remembers the pause. Accepts CSRF via `X-Mixtape-CSRF` header or
/// form `csrf` field; a form post returns to its local `next` (Settings by default).
pub(crate) async fn revoke(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { w, body, .. }: Owner<Bytes>,
) -> Result<Response, AppError> {
    const NOT_SAVED: &str = "Background sync stopped, but the pause couldn't be saved to disk.";
    if let Err(e) = w.delegation.pause() {
        tracing::error!("{e}");
        return Ok(if wants_json(&headers) {
            (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(serde_json::json!({ "error": NOT_SAVED })),
            )
                .into_response()
        } else {
            (StatusCode::INTERNAL_SERVER_ERROR, format!("{NOT_SAVED}\n")).into_response()
        });
    }
    s.ui_events.bump();
    tracing::warn!("background sync paused");
    if wants_json(&headers) {
        Ok(Json(w.delegation.status(crate::clients::now())).into_response())
    } else {
        // A Pause form names the page it sits on; anything else goes to Settings.
        let next = form_urlencoded::parse(&body)
            .find(|(k, _)| k == "next")
            .map_or_else(|| "/settings#sync".to_owned(), |(_, v)| auth::safe_next(&v));
        Ok(Redirect::to(&next).into_response())
    }
}

/// `GET /delegation/status`: requires an authenticated passkey session and returns
/// `{ active, expires_at, never_expires, paused, post_quantum }` (never secret key
/// material).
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
    fn the_sync_key_reads_synced_syncing_or_paused() {
        let words: Vec<_> = [
            SyncState::Synced,
            SyncState::Syncing,
            SyncState::Held,
            SyncState::Paused,
            SyncState::Off,
        ]
        .iter()
        .map(|s| (s.word(), s.led(), s.key(), s.on()))
        .collect();
        assert_eq!(
            words,
            vec![
                ("Synced", "live", "synced", true),
                ("Syncing…", "syncing", "syncing", true),
                ("Not synced", "locked", "held", true),
                ("Paused", "locked", "paused", false),
                ("Paused", "locked", "off", false),
            ]
        );
        // Send is offered only while sync is off or a boundary waits for the owner.
        let view = |state, needs_tap: Option<&str>| SyncView {
            state,
            problem: None,
            needs_tap: needs_tap.map(str::to_owned),
            routine_only: false,
        };
        assert!(!view(SyncState::Synced, None).offers_send());
        assert!(!view(SyncState::Held, None).offers_send());
        assert!(view(SyncState::Paused, None).offers_send());
        assert!(view(SyncState::Off, None).offers_send());
        assert!(view(SyncState::Synced, Some("A new passkey")).offers_send());
        // A push that failed reads calmly and never asks for a passkey.
        let failed = calm(&AutoReleaseOutcome::Failed(
            "Update 3 couldn't be pushed: timeout".into(),
        ))
        .unwrap();
        assert!(failed.contains("retries on its own"), "{failed}");
        assert!(!failed.to_lowercase().contains("passkey"), "{failed}");
    }

    /// Turns background sync on (Resume / Turn on), as the page script does.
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

    /// The `/delegation/finish` body for a fresh ceremony, signed with signature counter
    /// `count` (as `assertion` signs, but with the counter chosen).
    async fn finish_with_counter(hub: &SendHub, count: u32) -> (StatusCode, String) {
        use p256::ecdsa::signature::Signer as _;
        let (status, body) = call(&hub.app, hub.post("/delegation/start", "{}", true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let start: Value = serde_json::from_str(&body).unwrap();
        let pending = start["pending"].as_str().unwrap();
        let challenge =
            crate::distribute::decode_b64(start["challenge"].as_str().unwrap()).unwrap();
        // Take the shape (credential id, client data) from the usual assertion, then sign
        // authenticator data carrying `count`.
        let usual: Value = serde_json::from_str(&assertion(&challenge, pending)).unwrap();
        let client = crate::distribute::decode_b64(
            usual["credential"]["client_data_json"].as_str().unwrap(),
        )
        .unwrap();
        let mut auth_data = sha2::Sha256::digest(b"hub.test").to_vec();
        auth_data.push(0x05);
        auth_data.extend_from_slice(&count.to_be_bytes());
        let mut message = auth_data.clone();
        message.extend_from_slice(&sha2::Sha256::digest(&client));
        let sig: p256::ecdsa::Signature = crate::distribute::tests::owner_key().sign(&message);
        let mut body = usual;
        body["credential"]["authenticator_data"] = json!(mixtape_signer::b64url(&auth_data));
        body["credential"]["signature"] = json!(mixtape_signer::b64url(&sig.to_der().to_bytes()));
        call(
            &hub.app,
            hub.post("/delegation/finish", &body.to_string(), true),
        )
        .await
    }

    /// A passkey whose signature counter goes backwards (or stands still) above zero is
    /// what a cloned authenticator shows: background sync isn't turned on with it. A
    /// counter of 0, as synced passkeys send, always passes.
    #[tokio::test]
    async fn a_regressed_signature_counter_is_refused_as_a_cloned_passkey() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let (status, body) = finish_with_counter(&hub, 1_000_000).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        hub.writer().delegation.pause().unwrap();
        for stale in [999_999, 1_000_000] {
            let (status, body) = finish_with_counter(&hub, stale).await;
            assert_eq!(status, StatusCode::FORBIDDEN, "{stale}: {body}");
            assert!(!hub.writer().delegation.is_active(crate::clients::now()));
        }
        let (status, body) = finish_with_counter(&hub, 0).await;
        assert_eq!(
            status,
            StatusCode::OK,
            "a synced passkey's 0 passes: {body}"
        );
        hub.writer().delegation.pause().unwrap();
        let (status, body) = finish_with_counter(&hub, 1_000_001).await;
        assert_eq!(status, StatusCode::OK, "{body}");
    }

    /// The delegation the hub holds, as stored, and its signed bytes.
    fn on_disk(hub: &SendHub) -> (Delegation, Vec<u8>) {
        let raw = std::fs::read(hub.writer().state_dir.join("delegation.json")).unwrap();
        let stored: StoredDelegation = serde_json::from_slice(&raw).unwrap();
        let bytes = stored.delegation.bytes.clone();
        (serde_json::from_slice(&bytes).unwrap(), bytes)
    }

    /// Installs a delegation of `scope` signed by the owner's passkey, as one signed before
    /// decision 0108 (routine-only) or a timed one would be.
    fn install(hub: &SendHub, scope: DelegationScope, expires_at: Option<u64>) {
        let now = crate::clients::now();
        let seed = fresh_secret_seed().unwrap();
        let signing = SigningKey::from_bytes(&seed);
        let del = Delegation {
            format: FORMAT,
            hub: ORIGIN.to_owned(),
            delegate_public_key: mixtape_verify::encode(signing.verifying_key().as_bytes()),
            delegate_alg: None,
            issued_at: now,
            expires_at,
            scope,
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
                expires_at,
            )
            .unwrap();
        assert!(hub.writer().delegation.is_active(now));
    }

    /// An agent's write answer says how it reaches machines: a full delegation sends it, a
    /// routine-only one from before leaves it for the owner's Send update, none means paused.
    #[test]
    fn an_agent_hears_whether_its_commit_waits_for_a_tap() {
        use crate::core_mcp::Reach;
        let hub = SendHub::new();
        assert_eq!(Reach::of(&hub.state), Reach::Paused);
        assert!(
            Reach::of(&hub.state)
                .waiting(ORIGIN)
                .unwrap()
                .contains("resumes sync")
        );
        install(&hub, DelegationScope::RoutineOnly, None);
        assert_eq!(Reach::of(&hub.state), Reach::NeedsTap);
        let why = Reach::of(&hub.state).waiting(ORIGIN).unwrap();
        assert!(
            why.contains("Send update") && why.contains(&format!("{ORIGIN}/send/review")),
            "{why}"
        );
        install(&hub, DelegationScope::Full, None);
        assert_eq!(Reach::of(&hub.state), Reach::Sends);
        assert_eq!(Reach::of(&hub.state).waiting(ORIGIN), None);
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)] // full delegation lifecycle: auth, hybrid PQ, persistence, pause, resume
    async fn delegation_lifecycle_security_persistence_and_pause() {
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

        // Initially inactive and not paused (authenticated).
        let (st, body) = call(&hub.app, hub.get("/delegation/status")).await;
        assert_eq!(st, StatusCode::OK);
        let status_json: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(status_json["active"], false);
        assert_eq!(status_json["paused"], false);
        assert_eq!(status_json["post_quantum"], false);
        assert!(status_json.get("secret_key").is_none());
        assert!(status_json.get("pq_secret_key").is_none());

        // One check turns it on with the full scope, hybrid Ed25519+ML-DSA-87, and no expiry.
        let done = unlock(&hub).await;
        assert_eq!(done["active"], true);
        assert!(done["expires_at"].is_null(), "{done}");
        assert_eq!(done["never_expires"], true);
        // No prior update and nothing new in Knowledge's empty repo: Update 1 carries it.
        let (signed, bytes) = on_disk(&hub);
        assert_eq!(signed.scope, DelegationScope::Full);
        assert_eq!(signed.expires_at, None);
        assert_eq!(signed.delegate_key_alg(), Some(KeyAlg::Ed25519MlDsa87));
        assert!(String::from_utf8_lossy(&bytes).contains(r#""scope":"full""#));
        assert!(String::from_utf8_lossy(&bytes).contains(r#""delegate_alg":"ed25519+ml-dsa-87""#));

        // Disk file exists with mode 0600.
        let file = hub.writer().state_dir.join("delegation.json");
        assert!(file.exists());
        let mode = std::fs::metadata(&file).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);

        // Neither secret seed ever appears in status HTTP response or Debug output.
        let raw_disk = std::fs::read_to_string(&file).unwrap();
        let stored: Value = serde_json::from_str(&raw_disk).unwrap();
        let secret = stored["secret_key"].as_str().unwrap();
        let pq_secret = stored["pq_secret_key"].as_str().unwrap();
        let (_, status_body) = call(&hub.app, hub.get("/delegation/status")).await;
        assert!(!status_body.contains(secret));
        assert!(!status_body.contains(pq_secret));
        let active_status: Value = serde_json::from_str(&status_body).unwrap();
        assert_eq!(active_status["post_quantum"], true);
        let debug_str = format!("{:?}", hub.writer().delegation);
        assert!(!debug_str.contains(secret));
        assert!(!debug_str.contains(pq_secret));

        // Persists across restart, without expiry: years later it is still on and PQ.
        let ten_years = crate::clients::now() + 10 * 365 * 86_400;
        let reopened = DelegationStore::open(&hub.writer().state_dir);
        assert!(reopened.is_active(ten_years));
        assert!(reopened.status(ten_years).post_quantum);
        assert_eq!(reopened.scope(ten_years), Some(DelegationScope::Full));

        // A timed delegation a script asks for still ends, and its file goes.
        let timed = unlock_with(&hub, r#"{"ttl":"24h"}"#).await;
        let expires_at = timed["expires_at"].as_u64().unwrap();
        let reopened = DelegationStore::open(&hub.writer().state_dir);
        assert!(!reopened.is_active(expires_at));
        assert!(!file.exists(), "expired delegation file should be deleted");

        // Pause sync (JSON) ends it, remembers the pause and records the epoch.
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
        let paused: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(paused["active"], false);
        assert_eq!(paused["paused"], true);
        assert!(!file.exists(), "paused delegation file should be deleted");
        assert!(!hub.writer().delegation.is_active(crate::clients::now()));

        // M4: the pause and a monotonic `revoked_before` cutoff persist across restarts.
        let cutoff = hub
            .writer()
            .delegation
            .revoked_before()
            .expect("pause must record revoked_before");
        let reopened_after_pause = DelegationStore::open(&hub.writer().state_dir);
        assert_eq!(reopened_after_pause.revoked_before(), Some(cutoff));
        assert!(reopened_after_pause.is_paused());
        assert!(!reopened_after_pause.wants_activation(crate::clients::now()));

        // Resume is one tap: it clears the pause and turns sync on again.
        let resumed = unlock(&hub).await;
        assert_eq!(resumed["active"], true);
        assert!(!hub.writer().delegation.is_paused());
        let reopened = DelegationStore::open(&hub.writer().state_dir);
        assert!(!reopened.is_paused() && reopened.is_active(crate::clients::now()));
        let (signed, _) = on_disk(&hub);
        assert!(signed.issued_at >= cutoff, "the new key isn't revoked");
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

    /// Update 1 needs no owner-signed update before it: the one check signs it.
    #[tokio::test]
    async fn turning_sync_on_signs_update_one_under_the_full_scope() {
        let hub = SendHub::new();
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# First rules\n").unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "first"]);
        let done = unlock(&hub).await;
        assert_eq!(done["released"], 1, "{done}");
        let r1 = hub.writer().releases.get(1).unwrap();
        assert!(r1.delegated.is_some() && r1.signature.is_none());
        let keys = hub.writer().signer.owner_keys();
        let verified = mixtape_verify::verify_release_at(
            &r1,
            ORIGIN,
            &keys,
            None,
            crate::clients::now() + 365 * 86_400,
            None,
        )
        .unwrap();
        assert_eq!(
            verified.trust_level(),
            mixtape_core::release::TrustLevel::Delegated {
                expires_at: None,
                scope: DelegationScope::Full
            }
        );
        assert_eq!(verified.manifest().owner_keys, keys);
        assert!(
            verified.manifest().client_builds.is_empty(),
            "Update 1 names no builds: a new build waits for the owner"
        );
        assert!(
            crate::distribute::builds_waiting(&hub.state)
                .await
                .is_some()
        );
    }

    /// Home and Settings show background sync only to the signed-in owner: the sync key,
    /// Pause and Resume. Pause goes back to the page it was pressed on.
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

        seed_owner_v1(&hub).await;
        let (_, home) = page("/").await;
        assert!(home.contains(r#"data-sync="off""#), "{home}");
        assert!(home.contains("data-delegation-unlock"), "{home}");
        let (_, settings) = page("/settings").await;
        assert!(settings.contains(r#"id="sync""#), "{settings}");
        assert!(
            settings.contains("Turn on background sync</button>"),
            "{settings}"
        );
        assert!(
            settings.contains("Auto-update tracked skills"),
            "{settings}"
        );
        for gone in [
            "Send on save",
            "Go live",
            "sync-lifetime",
            "data-delegation-ttl",
        ] {
            assert!(!settings.contains(gone), "{gone}: {settings}");
            assert!(!home.contains(gone), "{gone}: {home}");
        }
        assert!(!home.contains("Lock now"), "Lock now: {home}");
        // Background sync (#sync) uses Pause sync, never Lock now (Lock now lives under #passkeys).
        let sync_section = settings
            .split(r#"id="passkeys""#)
            .next()
            .unwrap_or(&settings);
        assert!(
            !sync_section.contains("Lock now"),
            "Lock now in #sync: {sync_section}"
        );

        let _ = unlock(&hub).await;
        crate::distribute::settle(&hub.state).await;
        let (_, home) = page("/").await;
        assert!(home.contains(r#"data-sync="synced""#), "{home}");
        assert!(home.contains(">Synced<"), "{home}");
        assert!(
            !home.contains("data-sync-notice"),
            "nothing to review: {home}"
        );
        assert!(
            !home.contains("data-action=\"send\""),
            "no Send row: {home}"
        );
        let (_, settings) = page("/settings").await;
        assert!(settings.contains("Syncing automatically"), "{settings}");
        assert!(settings.contains(">Pause sync</button>"), "{settings}");
        assert!(
            !settings.contains("data-send-update"),
            "no Send while sync is on: {settings}"
        );

        // L5: a visitor who isn't signed in learns nothing about it.
        let (st, anon) = call(&hub.app, signed_out()).await;
        assert_eq!(st, StatusCode::OK);
        assert!(!anon.contains("data-sync"), "{anon}");
        assert!(!anon.contains("live-pill"), "{anon}");

        // Pause from Home returns to Home; an off-site next falls back to the hub's root.
        let pause = |next: &str| {
            form(
                &hub,
                "/settings/sync/pause",
                format!("csrf={}&next={next}", hub.csrf),
            )
        };
        let res = hub.app.clone().oneshot(pause("%2F")).await.unwrap();
        assert_eq!(res.status(), StatusCode::SEE_OTHER);
        assert_eq!(res.headers()[header::LOCATION], "/");
        assert!(!hub.writer().delegation.is_active(crate::clients::now()));
        assert!(hub.writer().delegation.is_paused());
        let (_, home) = page("/").await;
        assert!(home.contains(r#"data-sync="paused""#), "{home}");
        assert!(home.contains(r#"data-sync-notice="paused""#), "{home}");
        assert!(home.contains(">Resume</button>"), "{home}");
        let (_, settings) = page("/settings").await;
        assert!(settings.contains(">Resume sync</button>"), "{settings}");
        assert!(
            settings.contains("data-send-update"),
            "paused: an owner-signed Send stays: {settings}"
        );
        let res = hub
            .app
            .clone()
            .oneshot(pause("https%3A%2F%2Fevil.test%2F"))
            .await
            .unwrap();
        assert_eq!(res.headers()[header::LOCATION], "/");

        // Pause needs the session's CSRF token.
        let res = hub
            .app
            .clone()
            .oneshot(form(&hub, "/settings/sync/pause", "csrf=nope".into()))
            .await
            .unwrap();
        assert_eq!(res.status(), StatusCode::FORBIDDEN);
    }

    /// A machine that missed an owner-signed update (or was paired since) may refuse the
    /// delegated one after it, so Send (offered while sync is paused) signs the same
    /// content again with the passkey instead of answering that the machines already have
    /// everything.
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

    /// A signed-in JSON save, as the page script posts it.
    fn json_form(hub: &SendHub, path: &str, body: String) -> Request<Body> {
        let mut req = form(hub, path, body);
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        req
    }

    #[tokio::test]
    async fn every_page_save_syncs_with_no_tap() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        // A change saved before sync was on goes out with the check that turns it on.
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
        assert!(hub.writer().releases.get(2).unwrap().delegated.is_some());

        // An instructions edit: sent at once, the page never asks for a tap.
        let base = mixtape_fs::edit::content_hash("# Updated before unlock\n");
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("base", &base)
            .append_pair("text", "# Updated via UI edit\n")
            .finish();
        let (st, body) = call(
            &hub.app,
            json_form(&hub, "/instructions/global/AGENTS.md/edit", body),
        )
        .await;
        assert_eq!(st, StatusCode::OK, "{body}");
        let saved: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(saved["send"], false, "{saved}");
        assert_eq!(saved["needs_passkey"], false, "{saved}");
        assert_eq!(saved["sent"], true, "{saved}");
        assert_eq!(saved["update"], 3, "{saved}");
        assert_eq!(saved["message"], "Syncing to your machines", "{saved}");
        crate::distribute::settle(&hub.state).await;
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);

        // A skill with a script, turned on for an agent: it syncs too.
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
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("agent", "claude-code")
            .append_pair("on", "1")
            .finish();
        let (st, body) = call(
            &hub.app,
            json_form(&hub, "/skills/private/tooling/agents", body),
        )
        .await;
        assert_eq!(st, StatusCode::OK, "{body}");
        let done: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(done["needs_passkey"], false, "{done}");
        assert_eq!(done["sent"], true, "{done}");
        crate::distribute::settle(&hub.state).await;
        let latest = hub.latest_manifest();
        assert_eq!(latest.number, 4);
        assert!(hub.writer().releases.get(4).unwrap().delegated.is_some());

        // Settings answer the page script in JSON, with no tap; an old field is ignored.
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("send_on_save", "1")
            .finish();
        let (st, body) = call(&hub.app, json_form(&hub, "/settings", body)).await;
        assert_eq!(st, StatusCode::OK, "{body}");
        let saved: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(saved["ok"], true, "{saved}");
        assert_eq!(saved["needs_passkey"], false, "{saved}");
        // The lifetime picker is gone.
        let (st, _) = call(
            &hub.app,
            json_form(
                &hub,
                "/settings/sync-lifetime",
                format!("csrf={}&ttl=1w", hub.csrf),
            ),
        )
        .await;
        assert!(
            st == StatusCode::NOT_FOUND || st == StatusCode::METHOD_NOT_ALLOWED,
            "{st}"
        );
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

    fn mcp_writes() -> Vec<(&'static str, Value)> {
        vec![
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
                json!({ "scope": "global", "content": "# MCP edited instructions\n" }),
            ),
            (
                "upsert_memory",
                json!({
                    "name": "mcp-note",
                    "content": "---\nname: mcp-note\ndescription: Agent note\n---\nHello.\n"
                }),
            ),
        ]
    }

    /// An agent's writes through `/gateway/mixtape` sync on their own under background
    /// sync, and its answer says so. (It can write no hooks: decision 0109.)
    #[tokio::test]
    async fn core_mcp_writes_sync_in_the_background() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let _ = unlock(&hub).await;
        let (_client_token, gw_token) = mint_mcp_tokens(&hub).await;
        for (tool, args) in mcp_writes() {
            let before = hub.writer().releases.numbers().len();
            let inner = call_mcp_tool(&hub, &gw_token, tool, args).await;
            assert_eq!(inner["committed"], true, "{tool}: {inner}");
            assert_eq!(inner["syncing"], true, "{tool}: {inner}");
            assert!(
                !inner["next_step"].as_str().unwrap().contains("passkey"),
                "{tool}: {inner}"
            );
            crate::distribute::settle(&hub.state).await;
            assert_eq!(
                hub.writer().releases.numbers().len(),
                before + 1,
                "{tool} syncs as its own update"
            );
            assert!(hub.writer().releases.latest().unwrap().delegated.is_some());
        }
        let latest = hub.latest_manifest();
        let k = latest
            .source(&mixtape_core::release::SourceId::Knowledge)
            .unwrap();
        let tree = git(&hub.knowledge, &["rev-parse", "HEAD^{tree}"]);
        assert_eq!(
            k.tree.as_str(),
            tree,
            "every agent commit is in the latest update"
        );
    }

    /// Paused, an agent's write waits, and its answer says how it gets out.
    #[tokio::test]
    async fn a_paused_hub_holds_agent_writes_until_resume() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let _ = unlock(&hub).await;
        hub.writer().delegation.pause().unwrap();
        let (_client_token, gw_token) = mint_mcp_tokens(&hub).await;
        let (tool, args) = mcp_writes().remove(2);
        let inner = call_mcp_tool(&hub, &gw_token, tool, args).await;
        assert_eq!(inner["committed"], true, "{inner}");
        assert_eq!(inner["syncing"], false, "{inner}");
        assert!(
            inner["next_step"]
                .as_str()
                .unwrap()
                .contains("resumes sync"),
            "{inner}"
        );
        crate::distribute::settle(&hub.state).await;
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
        // Resume sends it.
        assert_eq!(unlock(&hub).await["released"], 2);
    }

    /// A new or edited MCP server, committed from a terminal with no trailer, syncs and
    /// goes live on the hub's gateway with no tap.
    #[tokio::test]
    async fn outside_commits_and_mcp_servers_sync_and_reload_the_gateway() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        hub.state.load_gateway().await;
        let gw = hub.state.gateway.clone().unwrap();
        assert!(gw.servers().is_empty(), "a local server runs on machines");
        let _ = unlock(&hub).await;

        std::fs::write(
            hub.knowledge.join("mcp.toml"),
            "version = 1\n[servers.docs]\nkind = \"local\"\ncommand = \"docs-mcp\"\ndescription = \"Docs\"\n\
             [servers.search]\nkind = \"remote\"\nurl = \"https://127.0.0.1:9/mcp\"\nkey = \"search\"\ntools = [\"search\"]\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "mcp.toml"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "add search"]);
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert_eq!(outcome, AutoReleaseOutcome::Released(2), "{outcome:?}");
        assert!(hub.writer().releases.get(2).unwrap().delegated.is_some());
        assert!(
            gw.servers().contains_key("search"),
            "live on the gateway at once: {:?}",
            gw.servers().keys().collect::<Vec<_>>()
        );
        let w = Arc::clone(hub.state.writer.as_ref().unwrap());
        let k = hub.knowledge.clone();
        let (servers, problems) =
            tokio::task::spawn_blocking(move || crate::gateway::signed_servers(&w, &k))
                .await
                .unwrap();
        assert!(problems.is_empty(), "{problems:?}");
        assert!(
            servers.iter().any(|sv| sv.name.as_str() == "search"),
            "{servers:?}"
        );
    }

    /// A new mxtp build is never sent by background sync: the builds the last update
    /// named are carried forward, and new ones from `dist` wait for a tap.
    #[tokio::test]
    async fn background_sync_never_sends_a_new_mxtp_build() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let signed = hub.latest_manifest().client_builds;
        assert!(signed.contains_key("linux-x86_64"), "{signed:?}");
        let _ = unlock(&hub).await;

        let dist = hub.home.join("state/dist");
        std::fs::write(dist.join("mxtp-linux-x86_64"), b"a newer build").unwrap();
        std::fs::write(dist.join("mxtp-macos-aarch64"), b"a mac build").unwrap();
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
        let (_, settings) = call(&hub.app, hub.get("/settings")).await;
        assert!(
            settings.contains("data-send-update"),
            "a new build is a boundary: {settings}"
        );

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

    /// A new passkey list is a boundary: background sync holds, Home and Settings offer the
    /// owner's own Send, and after it background sync carries on.
    #[tokio::test]
    async fn a_changed_passkey_list_waits_for_the_owners_tap() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        // A second passkey is enrolled (the hub restarts with it).
        crate::distribute::tests::write_keys(
            &hub.home.join("state"),
            &[
                ("Laptop", 7, crate::distribute::tests::CRED_ID),
                ("Phone", 8, &[9, 9, 9, 9]),
            ],
        );
        let hub = hub.reopen();
        let _ = unlock(&hub).await;
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# After key change\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "edit"]);
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert!(
            matches!(&outcome, AutoReleaseOutcome::NeedsPasskey(r) if r.iter().any(|r| r.contains("owner passkeys"))),
            "{outcome:?}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
        let (_, home) = call(&hub.app, hub.get("/")).await;
        assert!(home.contains(r#"data-sync-notice="needs-tap""#), "{home}");
        assert!(home.contains("Your passkeys changed"), "{home}");
        let (_, settings) = call(&hub.app, hub.get("/settings")).await;
        assert!(settings.contains("data-send-update"), "{settings}");

        // The owner's Send carries the new list; then sync carries on with no tap.
        hub.send_all().await;
        assert_eq!(hub.latest_manifest().owner_keys.len(), 2);
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Then routine\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "edit"]);
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert_eq!(outcome, AutoReleaseOutcome::Released(3), "{outcome:?}");
        let (_, home) = call(&hub.app, hub.get("/")).await;
        assert!(!home.contains("data-sync-notice"), "{home}");
    }

    /// Delegations signed before decision 0108 keep their routine-only scope: an agent's
    /// write or an outside commit can't ride along, and a script waits for a tap.
    #[tokio::test]
    async fn a_routine_only_delegation_stays_strict() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        install(&hub, DelegationScope::RoutineOnly, None);
        let (_client_token, gw_token) = mint_mcp_tokens(&hub).await;
        let inner = call_mcp_tool(
            &hub,
            &gw_token,
            "upsert_memory",
            json!({
                "name": "ride-along",
                "content": "---\nname: ride-along\ndescription: From agent\n---\nAgent note.\n",
            }),
        )
        .await;
        assert_eq!(inner["committed"], true);
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert!(
            matches!(outcome, AutoReleaseOutcome::NeedsPasskey(_)),
            "an agent commit can't ride along: {outcome:?}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
        // What background sync held, Home and Settings offer to send with one tap, in a
        // few words rather than the checker's reasons.
        let held = crate::distribute::worker::flush(&hub.state).await;
        assert!(
            matches!(held, AutoReleaseOutcome::NeedsPasskey(_)),
            "{held:?}"
        );
        let (_, home) = call(&hub.app, hub.get("/")).await;
        assert!(home.contains(r#"data-sync-notice="needs-tap""#), "{home}");
        assert!(!home.contains("requires a passkey tap"), "{home}");
        let (_, settings) = call(&hub.app, hub.get("/settings")).await;
        assert!(settings.contains("data-send-update"), "{settings}");
        assert!(settings.contains("data-sync-needs-tap"), "{settings}");
        assert!(settings.contains("data-delegation-unlock"), "{settings}");
        assert!(
            hub.writer()
                .delegation
                .wants_activation(crate::clients::now())
        );
        assert!(!settings.contains("requires a passkey tap"), "{settings}");

        // After an owner tap, an outside commit can't ride along either.
        hub.send_all().await;
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Outside commit\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "manual git edit"]);
        let outcome = crate::distribute::try_auto_release(&hub.state).await;
        assert!(
            matches!(outcome, AutoReleaseOutcome::NeedsPasskey(_)),
            "outside git commit must not ride along: {outcome:?}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);

        // A hub save is still routine.
        hub.send_all().await;
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Hub save\n").unwrap();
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
        assert_eq!(outcome, AutoReleaseOutcome::Released(4), "{outcome:?}");
        // With no owner-signed update yet, it signs nothing (no Update 1).
        let fresh = SendHub::new();
        install(&fresh, DelegationScope::RoutineOnly, None);
        std::fs::write(fresh.knowledge.join("AGENTS.md"), "# First\n").unwrap();
        git(&fresh.knowledge, &["add", "AGENTS.md"]);
        git(
            &fresh.knowledge,
            &["commit", "-q", "-m", "first\n\nMixtape-Change: hub"],
        );
        let outcome = crate::distribute::try_auto_release(&fresh.state).await;
        assert!(
            !matches!(outcome, AutoReleaseOutcome::Released(_)),
            "{outcome:?}"
        );
        assert_eq!(fresh.writer().releases.numbers(), Vec::<u64>::new());
    }

    /// Background sync takes its time after the git lock: a delegation that expires while
    /// a round waits for the lock can't sign, and nothing is stored.
    #[tokio::test]
    async fn a_delegation_that_expires_while_a_round_waits_for_the_lock_cannot_sign() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let now = crate::clients::now();
        install(&hub, DelegationScope::RoutineOnly, Some(now + 1));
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
            delegate_alg: None,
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

    /// Settings written before decision 0108 keep their other choices; Send on save and
    /// the lifetime they held are gone.
    #[test]
    fn older_settings_files_keep_their_other_choices() {
        let old: crate::edit::Settings = serde_json::from_str(
            r#"{"push_after_save":true,"send_on_save":false,"delegation_ttl":"1w"}"#,
        )
        .unwrap();
        assert!(old.push_after_save);
        let saved = serde_json::to_string(&old).unwrap();
        assert!(!saved.contains("send_on_save"), "{saved}");
        assert!(!saved.contains("delegation_ttl"), "{saved}");
    }

    /// Flooding unauthenticated sign-in delegation ceremonies can never evict an active
    /// authenticated owner ceremony.
    #[test]
    fn signin_ceremony_flood_cannot_evict_owner_delegation_ceremony() {
        let tmp = tempfile::tempdir().unwrap();
        let store = DelegationStore::open(tmp.path());
        let (owner_id, _, _) = store
            .start_ceremony(ORIGIN, "owner-session".into(), 1_700_000_000, None)
            .unwrap();
        for i in 0..(MAX_PENDING_CEREMONIES * 2) {
            store
                .start_signin_ceremony(ORIGIN, format!("anon-{i}"), 1_700_000_000, None)
                .unwrap();
        }
        assert!(
            store.take_ceremony(&owner_id, "owner-session").is_some(),
            "unauthenticated signin_ceremony flood must not evict an owner ceremony"
        );
    }

    /// Newly minted delegations sign hybrid `Ed25519 + ML-DSA-87` updates that persist
    /// across restart and are accepted end-to-end by both `mixtape-verify` and
    /// `mixtape-client::pass::run`.
    #[tokio::test]
    async fn hybrid_delegation_persists_signs_and_applies_in_mixtape_client() {
        let hub = SendHub::new();
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# PQ signed rules\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "pq seed"]);

        let done = unlock(&hub).await;
        assert_eq!(done["released"], 1, "{done}");
        let now = crate::clients::now();
        assert!(hub.writer().delegation.status(now).post_quantum);

        // Reload from disk and verify it still signs hybrid updates.
        let reopened = DelegationStore::open(&hub.writer().state_dir);
        assert!(reopened.status(now).active);
        assert!(reopened.status(now).post_quantum);

        let r1 = hub.writer().releases.get(1).unwrap();
        let del_sig = r1.delegated.as_ref().unwrap();
        let parsed_del: Delegation = serde_json::from_slice(&del_sig.delegation.bytes).unwrap();
        assert_eq!(parsed_del.delegate_key_alg(), Some(KeyAlg::Ed25519MlDsa87));
        let raw_sig = crate::distribute::decode_b64(&del_sig.signature).unwrap();
        assert_eq!(raw_sig.len(), HYBRID_ML_DSA_87_SIGNATURE_LEN);

        // End-to-end verification + apply through mixtape-client.
        let client_tmp = tempfile::tempdir().unwrap();
        let home = client_tmp.path().join("home");
        std::fs::create_dir_all(&home).unwrap();
        let paths = mixtape_client::config::Paths::new(&home);
        let config = mixtape_client::config::Config {
            hub: ORIGIN.to_owned(),
            token: "tok".to_owned(),
            client_id: "c1".to_owned(),
            machine: "pq-box".to_owned(),
            adopt: Vec::new(),
            memory_store: None,
            project_roots: Vec::new(),
            cookies: mixtape_client::config::CookiesConfig::default(),
            artifacts: mixtape_client::config::ArtifactsConfig::default(),
        };
        let state = mixtape_client::config::State {
            owner_keys: hub.writer().signer.owner_keys(),
            ..Default::default()
        };
        // Rewrite the Knowledge source remote in a freshly signed hybrid release from
        // `reopened` so `mixtape-client` can fetch the local repo without needing HTTP.
        let mut manifest = crate::distribute::decode_manifest(&r1).unwrap();
        manifest.sources[0].remote = Some(hub.knowledge.to_string_lossy().into_owned());
        let manifest_bytes = serde_json::to_vec(&manifest).unwrap();
        let digest: [u8; 32] = sha2::Sha256::digest(&manifest_bytes).into();
        let signed_again = reopened.sign_manifest(&digest, now).unwrap();
        let release = mixtape_core::release::SignedRelease::delegated(
            1,
            mixtape_verify::encode(&manifest_bytes),
            signed_again,
        );

        let pass = tokio::task::spawn_blocking(move || {
            mixtape_client::pass::run(
                &paths,
                &config,
                &state,
                mixtape_client::pass::Fetched::Release(Box::new(release)),
                &mixtape_client::sources::NoHub,
                false,
                now,
            )
        })
        .await
        .unwrap();
        assert!(
            !pass.failed,
            "mixtape-client must accept hybrid PQ delegated release: {:?}",
            pass.problems
        );
        assert_eq!(pass.state.last_applied, Some(1));
    }

    /// Legacy classical `delegation.json` files (without `pq_secret_key` or `delegate_alg`)
    /// continue loading, report `post_quantum: false`, and sign valid classical releases.
    #[test]
    fn legacy_classical_delegation_on_disk_still_loads_and_signs() {
        let hub = SendHub::new();
        install(&hub, DelegationScope::Full, None);
        let now = crate::clients::now();

        let file = hub.writer().state_dir.join("delegation.json");
        let raw_text = std::fs::read_to_string(&file).unwrap();
        assert!(!raw_text.contains("pq_secret_key"), "{raw_text}");
        assert!(!raw_text.contains("delegate_alg"), "{raw_text}");

        let reopened = DelegationStore::open(&hub.writer().state_dir);
        let st = reopened.status(now);
        assert!(st.active);
        assert!(!st.post_quantum);

        let manifest = mixtape_core::release::Manifest {
            format: FORMAT,
            number: 1,
            created: now,
            hub: ORIGIN.to_owned(),
            sources: Vec::new(),
            owner_keys: hub.writer().signer.owner_keys(),
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: std::collections::BTreeMap::new(),
        };
        let manifest_bytes = serde_json::to_vec(&manifest).unwrap();
        let digest: [u8; 32] = sha2::Sha256::digest(&manifest_bytes).into();
        let del_sig = reopened.sign_manifest(&digest, now).unwrap();
        assert_eq!(
            crate::distribute::decode_b64(&del_sig.signature)
                .unwrap()
                .len(),
            64
        );
        let rel = mixtape_core::release::SignedRelease::delegated(
            1,
            mixtape_verify::encode(&manifest_bytes),
            del_sig,
        );
        let verified = mixtape_verify::verify_release_at(
            &rel,
            ORIGIN,
            &hub.writer().signer.owner_keys(),
            None,
            now,
            None,
        )
        .unwrap();
        assert_eq!(verified.number(), 1);
    }

    /// A hybrid `delegation.json` missing `pq_secret_key`, with a truncated seed, or with a
    /// mismatched PQ seed fails closed on load and deletes the unusable file.
    #[tokio::test]
    async fn corrupt_or_mismatched_hybrid_delegation_on_disk_fails_closed() {
        for case in ["missing_pq", "short_pq", "mismatched_pq"] {
            let hub = SendHub::new();
            let _ = unlock(&hub).await;
            let file = hub.writer().state_dir.join("delegation.json");
            let mut stored: Value =
                serde_json::from_str(&std::fs::read_to_string(&file).unwrap()).unwrap();
            match case {
                "missing_pq" => {
                    stored.as_object_mut().unwrap().remove("pq_secret_key");
                }
                "short_pq" => {
                    stored["pq_secret_key"] = json!(mixtape_verify::encode(&[7u8; 16]));
                }
                "mismatched_pq" => {
                    stored["pq_secret_key"] = json!(mixtape_verify::encode(&[0xABu8; 32]));
                }
                _ => unreachable!(),
            }
            std::fs::write(&file, serde_json::to_vec(&stored).unwrap()).unwrap();

            let reopened = DelegationStore::open(&hub.writer().state_dir);
            let now = crate::clients::now();
            assert!(
                !reopened.is_active(now),
                "case {case}: corrupt hybrid delegation must fail closed"
            );
            assert!(
                !file.exists(),
                "case {case}: corrupt hybrid delegation file must be removed"
            );
        }
    }

    /// `SigningKey<MlDsa87>` keeps the ~105 KiB expanded key heap-boxed (via `ml-dsa`'s
    /// `alloc` feature) and produces byte-identical deterministic signatures to
    /// `ExpandedSigningKey::from_seed`.
    #[test]
    fn heap_boxed_mldsa87_signing_key_is_small_and_byte_identical() {
        assert!(
            std::mem::size_of::<MlDsaSigningKey<MlDsa87>>() < 1024,
            "SigningKey<MlDsa87> must keep its expanded key heap-boxed"
        );
        let seed = MlDsaSeed::from([0x42u8; 32]);
        let digest = [0x99u8; 32];
        let boxed_sig = MlDsaSigningKey::<MlDsa87>::from_seed(&seed)
            .expanded_key()
            .sign_deterministic(&digest, ML_DSA_RELEASE_CONTEXT)
            .unwrap()
            .encode();
        let expanded_sig = ml_dsa::ExpandedSigningKey::<MlDsa87>::from_seed(&seed)
            .sign_deterministic(&digest, ML_DSA_RELEASE_CONTEXT)
            .unwrap()
            .encode();
        assert_eq!(boxed_sig.as_slice(), expanded_sig.as_slice());
    }

    #[tokio::test]
    async fn delegation_finish_passkey_tap_unlocks_sensitive_actions_across_sessions() {
        let hub = SendHub::new();
        seed_owner_v1(&hub).await;
        let desktop_cookie = hub.writer().auth.sign_in("test-key", None);
        let mut h = HeaderMap::new();
        h.insert(
            header::COOKIE,
            format!("{}={desktop_cookie}", crate::auth::COOKIE)
                .parse()
                .unwrap(),
        );
        let desktop_key = hub.writer().auth.session_key(&h).unwrap();

        hub.writer().auth.lock_verification();
        assert!(!hub.writer().auth.is_verified(&desktop_key));

        let res = unlock(&hub).await;
        assert_eq!(res["active"], true);
        assert!(
            hub.writer().auth.is_verified(&desktop_key),
            "delegation::finish must refresh the shared owner verification window"
        );
    }
}
