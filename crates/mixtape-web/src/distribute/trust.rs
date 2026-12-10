//! Trusted passkey history fold and signing-key eligibility for owner-signed updates.

use mixtape_core::release::OwnerKey;

use super::{decode_b64, decode_manifest};
use crate::edit::Writer;
use crate::release;

/// Matches two owner keys by their cryptographic identity (algorithm, decoded credential
/// id, and decoded public key bytes), ignoring display name changes.
pub(super) fn same_key_identity(a: &OwnerKey, b: &OwnerKey) -> bool {
    a.alg == b.alg
        && decode_b64(&a.credential_id)
            .zip(decode_b64(&b.credential_id))
            .is_some_and(|(x, y)| x == y)
        && decode_b64(&a.public_key)
            .zip(decode_b64(&b.public_key))
            .is_some_and(|(x, y)| x == y)
}

/// Whether an assertion's base64url `credential_id` matches any key in `keys`.
pub(super) fn credential_in(credential_id: &str, keys: &[OwnerKey]) -> bool {
    let Some(sig_id) = decode_b64(credential_id) else {
        return false;
    };
    keys.iter()
        .any(|k| decode_b64(&k.credential_id).is_some_and(|id| id == sig_id))
}

/// What paired machines currently trust from the hub's stored release history.
#[derive(Clone, Debug)]
pub(super) struct TrustedHistory {
    /// The `owner_keys` set paired machines actually trust, computed by folding the
    /// release chain from oldest to newest. `None` when no readable release exists yet.
    pub(super) owner_keys: Option<Vec<OwnerKey>>,
    /// Whether the newest readable release was owner-signed by a key machines already
    /// trusted (or established a fresh trust anchor after a full key-replacement recovery).
    pub(super) latest_owner_trusted: bool,
    /// Whether the newest readable release was owner-signed (vs delegated).
    pub(super) latest_is_owner: bool,
}

/// Folds the stored release history from oldest to newest to compute the exact
/// `owner_keys` set that paired machines trust today. Starting from the first readable
/// release's `manifest.owner_keys`, `trusted` advances when a later owner-signed release
/// (with no `delegated` field and matching `manifest.number`) is signed by a key already
/// in `trusted`, or when it performs a full key-replacement recovery (zero overlap with
/// `trusted`, e.g. after losing every previously trusted passkey and falling back to a
/// newly enrolled key). Delegated updates after the first release cannot change
/// `owner_keys` and skip manifest decoding; broken self-signed introduction updates
/// (where `manifest.owner_keys` still overlaps `trusted`) are ignored so recovery still
/// requires an already-trusted key.
pub(super) fn trusted_history(releases: &release::Store) -> TrustedHistory {
    let mut trusted: Option<Vec<OwnerKey>> = None;
    let mut latest_owner_trusted = false;
    let mut latest_is_owner = false;
    for n in releases.numbers() {
        let Some(r) = releases.get(n) else {
            continue;
        };
        if r.number != n {
            continue;
        }
        // Once we have an initial trusted key set, delegated releases cannot change
        // `owner_keys` on paired machines, so skip base64 + JSON manifest decoding.
        if trusted.is_some() && r.signature.is_none() {
            latest_owner_trusted = false;
            latest_is_owner = false;
            continue;
        }
        let Some(manifest) = decode_manifest(&r).filter(|m| m.number == r.number) else {
            continue;
        };
        match (&trusted, &r.signature, r.delegated.is_none()) {
            (None, Some(sig), true) => {
                latest_is_owner = true;
                latest_owner_trusted = credential_in(&sig.credential_id, &manifest.owner_keys);
                if !manifest.owner_keys.is_empty() {
                    trusted = Some(manifest.owner_keys);
                }
            }
            (None, None, false) => {
                latest_is_owner = false;
                latest_owner_trusted = false;
                if !manifest.owner_keys.is_empty() {
                    trusted = Some(manifest.owner_keys);
                }
            }
            (Some(current), Some(sig), true) => {
                latest_is_owner = true;
                if credential_in(&sig.credential_id, current) {
                    latest_owner_trusted = true;
                    if !manifest.owner_keys.is_empty() {
                        trusted = Some(manifest.owner_keys);
                    }
                } else {
                    // Distinguish a broken self-signed introduction (an already-trusted
                    // key is still in `manifest.owner_keys` and should have signed) from
                    // a full key-replacement recovery (zero overlap with `current`).
                    let overlaps_current = manifest
                        .owner_keys
                        .iter()
                        .any(|k| current.iter().any(|c| same_key_identity(k, c)));
                    if !overlaps_current
                        && !manifest.owner_keys.is_empty()
                        && credential_in(&sig.credential_id, &manifest.owner_keys)
                    {
                        latest_owner_trusted = true;
                        trusted = Some(manifest.owner_keys);
                    } else {
                        latest_owner_trusted = false;
                    }
                }
            }
            _ => {
                // Malformed release (both `signature` and `delegated` set, or neither).
                latest_is_owner = false;
                latest_owner_trusted = false;
            }
        }
    }
    TrustedHistory {
        owner_keys: trusted,
        latest_owner_trusted,
        latest_is_owner,
    }
}

/// Page-only memo of [`trusted_history`], keyed by the releases folder's stat key
/// (`Store::stat_key`). Never feeds signing or release building; `/send/*` always reads
/// fresh from disk inside `tokio::task::spawn_blocking`.
fn trusted_history_shown(w: &Writer) -> TrustedHistory {
    type Seen = std::collections::HashMap<
        std::path::PathBuf,
        (mixtape_fs::read_cache::PathKey, TrustedHistory),
    >;
    static SEEN: std::sync::OnceLock<std::sync::Mutex<Seen>> = std::sync::OnceLock::new();
    let Some(key) = w.releases.stat_key() else {
        return trusted_history(&w.releases);
    };
    let seen = SEEN.get_or_init(std::sync::Mutex::default);
    if let Ok(map) = seen.lock()
        && let Some((k, cached)) = map.get(&w.state_dir)
        && k == &key
    {
        return cached.clone();
    }
    let fresh = trusted_history(&w.releases);
    if let Ok(mut map) = seen.lock() {
        if map.len() > 64 {
            map.clear();
        }
        map.insert(w.state_dir.clone(), (key, fresh.clone()));
    }
    fresh
}

/// Whether the hub needs a one-time owner-signed recovery update because a historical
/// update was signed by a key paired machines did not trust yet, while at least one
/// already-trusted passkey is still enrolled. Used by `SyncView::of` so Settings and
/// Home surface the "Send update" button immediately even while background sync is on.
pub(crate) fn needs_trusted_key_recovery(w: &Writer, current_keys: &[OwnerKey]) -> bool {
    let history = trusted_history_shown(w);
    let Some(trusted) = history.owner_keys.as_ref() else {
        return false;
    };
    let has_trusted = current_keys
        .iter()
        .any(|k| trusted.iter().any(|t| same_key_identity(k, t)));
    if !has_trusted {
        return false;
    }
    let has_untrusted = current_keys
        .iter()
        .any(|k| !trusted.iter().any(|t| same_key_identity(k, t)));
    has_untrusted || (history.latest_is_owner && !history.latest_owner_trusted)
}

/// Passkeys eligible to sign the next owner-signed update, alongside any newly enrolled
/// passkeys excluded until paired machines learn to trust them.
pub(super) struct SigningKeys {
    pub(super) eligible: Vec<OwnerKey>,
    pub(super) excluded: Vec<OwnerKey>,
}

fn format_key_names(keys: &[OwnerKey]) -> String {
    keys.iter()
        .map(|k| {
            let trimmed = k.name.trim();
            if trimmed.is_empty() {
                "unnamed passkey"
            } else {
                trimmed
            }
        })
        .collect::<Vec<_>>()
        .join(", ")
}

impl SigningKeys {
    pub(super) fn exclusion_note(&self) -> Option<String> {
        if self.excluded.is_empty() {
            return None;
        }
        let existing = format_key_names(&self.eligible);
        let added = format_key_names(&self.excluded);
        Some(format!(
            "Use an existing passkey ({existing}) once so your machines learn to trust {added}."
        ))
    }
}

/// Intersects `current` enrolled keys with `history.owner_keys`, falling back to all
/// enrolled keys when there are no prior releases or when every previously trusted key
/// has been removed so the owner is never permanently locked out.
pub(super) fn signing_keys_from(current: Vec<OwnerKey>, history: &TrustedHistory) -> SigningKeys {
    let Some(trusted) = history.owner_keys.as_ref() else {
        return SigningKeys {
            eligible: current,
            excluded: Vec::new(),
        };
    };
    let mut eligible = Vec::new();
    let mut excluded = Vec::new();
    for key in current {
        if trusted.iter().any(|t| same_key_identity(&key, t)) {
            eligible.push(key);
        } else {
            excluded.push(key);
        }
    }
    if eligible.is_empty() {
        return SigningKeys {
            eligible: excluded,
            excluded: Vec::new(),
        };
    }
    SigningKeys { eligible, excluded }
}

/// Computes the passkeys eligible to sign the next owner-signed update by reading the
/// release history afresh from disk. Call inside `tokio::task::spawn_blocking`.
pub(super) fn trusted_signing_keys(w: &Writer) -> SigningKeys {
    let current = w.signer.owner_keys();
    let history = trusted_history(&w.releases);
    signing_keys_from(current, &history)
}
