//! Phase 3 on the hub: updates for the machines (signed releases underneath) sent with
//! the owner's passkey, pairing machines, and the small API their clients use
//! (decisions 0019, 0022).

mod api;
mod check;
mod pair;
mod send;
mod status;
mod trust;
pub(crate) mod worker;

#[cfg(test)]
pub(crate) mod tests;

use mixtape_core::release::{Manifest, OwnerKey, SignedRelease};

use crate::AppState;
use crate::edit::Writer;

pub(crate) use api::{
    api_admin_add_machine, api_admin_machines, api_admin_pair_code, api_admin_remove_machine,
    api_pair, api_release, api_report,
};
pub(crate) use check::{api_pending, check_page, releases_moved, review_build, review_page};
pub(crate) use pair::{forget_machine_ui, pair_code, unpair};
pub use send::Pending;
pub(crate) use send::{NOTHING_NEW, send_finish, send_start};
pub(crate) use status::{
    UpdateRow, Waiting, builds_waiting, delivered, history, sent_others, waiting,
};
pub(crate) use trust::needs_trusted_key_recovery;

use send::check_knowledge_keys;

/// Verifies an already-stored delegated release against the hub's currently enrolled
/// `current_keys` (never trusting any removed or external key).
///
/// If a passkey was added after the release was signed, `verify_stored_release` returns
/// `DelegatedKeyChange` because `manifest.owner_keys` holds the earlier key list. When
/// every key in that list is still among `current_keys` (a non-empty subset), we re-verify
/// against that subset so adding a backup passkey never breaks tree serving or the MCP
/// gateway, while removing any key still fails closed.
pub(crate) fn verify_stored_delegated(
    signed: &SignedRelease,
    origin: &str,
    current_keys: &[OwnerKey],
    prior: Option<u64>,
) -> Result<mixtape_verify::VerifiedRelease, mixtape_verify::ReleaseRefused> {
    match mixtape_verify::verify_stored_release(signed, origin, current_keys, prior) {
        Err(mixtape_verify::ReleaseRefused::DelegatedKeyChange) => {
            let manifest = decode_manifest(signed)
                .ok_or(mixtape_verify::ReleaseRefused::DelegatedKeyChange)?;
            let subset: Vec<OwnerKey> = manifest
                .owner_keys
                .into_iter()
                .filter(|k| current_keys.contains(k))
                .collect();
            if subset.is_empty() {
                return Err(mixtape_verify::ReleaseRefused::DelegatedKeyChange);
            }
            mixtape_verify::verify_stored_release(signed, origin, &subset, prior)
        }
        other => other,
    }
}

pub(crate) fn decode_manifest(release: &SignedRelease) -> Option<Manifest> {
    serde_json::from_slice(&decode_b64(&release.manifest)?).ok()
}

pub(crate) fn decode_b64(text: &str) -> Option<Vec<u8>> {
    let mut out = Vec::with_capacity(text.len() * 3 / 4);
    let mut acc = 0u32;
    let mut bits = 0u32;
    for b in text.bytes().filter(|b| *b != b'=') {
        let v = match b {
            b'A'..=b'Z' => b - b'A',
            b'a'..=b'z' => b - b'a' + 26,
            b'0'..=b'9' => b - b'0' + 52,
            b'-' | b'+' => 62,
            b'_' | b'/' => 63,
            _ => return None,
        };
        acc = (acc << 6) | u32::from(v);
        bits += 6;
        if bits >= 8 {
            bits -= 8;
            out.push(u8::try_from((acc >> bits) & 0xff).ok()?);
        }
    }
    Some(out)
}

pub(crate) fn rp_id(w: &Writer) -> String {
    mixtape_signer::Url::parse(w.origin())
        .ok()
        .and_then(|u| u.host_str().map(str::to_owned))
        .unwrap_or_default()
}

/// Outcome of attempting to auto-release changes under an active passkey delegation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum AutoReleaseOutcome {
    /// No active unexpired delegation.
    NotDelegated,
    /// Everything in the store is already pinned in the latest release.
    UpToDate,
    /// Changes cross a passkey boundary (trusted passkeys changed) and wait for an owner
    /// passkey tap.
    NeedsPasskey(Vec<String>),
    /// Changes were signed, verified, pushed (if configured), and stored as update `u64`.
    Released(u64),
    /// An operational error prevented auto-release (e.g. push failure).
    Failed(String),
}

/// Sends saved changes with the active passkey delegation and waits until the update is
/// stored (or settles without one). Leaves passkey-boundary changes queued for a passkey
/// tap. A save's own answer uses [`worker::after_save`] instead, which doesn't wait for
/// the push.
pub(crate) async fn try_auto_release(s: &AppState) -> AutoReleaseOutcome {
    worker::flush(s).await
}

/// Waits until background sync has nothing left to do.
#[cfg(test)]
pub(crate) async fn settle(s: &AppState) {
    worker::settle(s).await;
}
