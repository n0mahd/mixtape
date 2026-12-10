//! Deciding whether a release from the hub may be applied.

use std::time::{SystemTime, UNIX_EPOCH};

use mixtape_core::release::{ReleaseRejected, SignedRelease};
use mixtape_verify::{ApplicableRelease, ReleaseRefused};

use crate::config::State;

/// A release that passed every check.
#[derive(Clone, Debug)]
pub struct Checked {
    /// The release, with its signature checked now or when it was first applied: the
    /// only thing the apply path takes.
    pub release: ApplicableRelease,
    /// False when this is the release already applied, being applied again.
    pub newer: bool,
}

/// The hub's origin (`scheme://host[:port]`) and its passkey relying-party id (the
/// host).
///
/// Accepts `https://...` for any host and `http://` only for loopback (`localhost`,
/// `127.0.0.1`, `[::1]`) so local hubs work cleanly while non-localhost plaintext HTTP
/// stays rejected.
///
/// # Errors
/// Unless `hub` is an `https://` URL (or loopback `http://` URL) with a host.
pub fn origin_and_rp(hub: &str) -> Result<(String, String), String> {
    let bad = || format!("{hub:?} isn't a hub address like https://mixtape.example.ts.net");
    let (scheme, rest) = hub.split_once("://").ok_or_else(bad)?;
    let scheme = scheme.to_ascii_lowercase();
    if scheme != "https" && scheme != "http" {
        return Err(bad());
    }
    let authority = rest.split(['/', '?', '#']).next().unwrap_or_default();
    if authority.is_empty() || authority.contains('@') {
        return Err(bad());
    }
    let authority = authority.to_ascii_lowercase();
    let host = if let Some(v6) = authority.strip_prefix('[') {
        v6.split(']').next().unwrap_or_default().to_owned()
    } else {
        authority.split(':').next().unwrap_or_default().to_owned()
    };
    if host.is_empty() {
        return Err(bad());
    }
    if scheme == "http" && !matches!(host.as_str(), "localhost" | "127.0.0.1" | "::1") {
        return Err(format!(
            "{hub:?} uses plaintext http:// for a non-localhost host; use https:// (or http://localhost:<port> for a local hub)"
        ));
    }
    Ok((format!("{scheme}://{authority}"), host))
}

/// The wall clock in Unix seconds (0 before 1970).
#[must_use]
pub fn now_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

/// Checks a release against what this login trusts, using the current wall-clock time.
///
/// See [`check_at`] for details.
///
/// # Errors
/// Why the release is refused, in words.
pub fn check(signed: &SignedRelease, state: &State, hub: &str) -> Result<Checked, String> {
    check_at(signed, state, hub, now_secs())
}

/// Checks a release against what this login trusts at Unix time `now`.
///
/// The manifest's exact bytes must carry either an owner passkey signature or a valid
/// unexpired timed delegation by a trusted key for this hub, and its number must not go
/// below the last applied one. The release already applied (same number, same bytes) passes
/// without a signature check, so it can be applied again even if it rotated away the key
/// that signed it or its delegation has since expired.
///
/// # Errors
/// Why the release is refused, in words.
pub fn check_at(
    signed: &SignedRelease,
    state: &State,
    hub: &str,
    now: u64,
) -> Result<Checked, String> {
    let _ = origin_and_rp(hub)?;
    let reapplied = state
        .last_applied
        .zip(state.last_digest.as_deref())
        .and_then(|(number, digest)| {
            mixtape_verify::already_applied(signed.clone(), number, digest).ok()
        });
    if let Some(release) = reapplied {
        release
            .manifest()
            .check(hub, None)
            .map_err(|e| e.to_string())?;
        return Ok(Checked {
            release,
            newer: false,
        });
    }

    let verified = mixtape_verify::verify_release_at(
        signed,
        hub,
        &state.owner_keys,
        state.last_applied,
        now,
        state.delegations_not_before,
    )
    .map_err(|e| match e {
        ReleaseRefused::Rejected(ReleaseRejected::NotNewer { applied, got }) => {
            if got < applied {
                format!(
                    "it is older than update {applied}, which is already applied (no rollbacks)"
                )
            } else {
                format!("it reuses the number {applied} with different contents")
            }
        }
        other => other.to_string(),
    })?;
    Ok(Checked {
        release: verified.into(),
        newer: true,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The update applied before, offered again with a hub address that isn't one: refused
    /// before anything else, even though its bytes match what was applied.
    #[test]
    fn a_malformed_hub_address_is_refused_at_once() {
        use mixtape_core::release::{FORMAT, Manifest, Signature};
        use sha2::{Digest as _, Sha256};
        let hub = "mixtape.example";
        let manifest = Manifest {
            format: FORMAT,
            number: 3,
            created: 0,
            hub: hub.to_owned(),
            sources: Vec::new(),
            owner_keys: Vec::new(),
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: std::collections::BTreeMap::new(),
        };
        let bytes = serde_json::to_vec(&manifest).unwrap();
        let digest = Sha256::digest(&bytes);
        let signed = SignedRelease::owner(
            3,
            mixtape_verify::encode(&bytes),
            Signature {
                credential_id: String::new(),
                authenticator_data: String::new(),
                client_data_json: String::new(),
                signature: String::new(),
            },
        );
        let state = State {
            owner_keys: Vec::new(),
            last_applied: Some(3),
            last_digest: Some(digest.iter().fold(String::new(), |mut s, b| {
                use std::fmt::Write as _;
                let _ = write!(s, "{b:02x}");
                s
            })),
            ..State::default()
        };
        let err = check(&signed, &state, hub).unwrap_err();
        assert!(err.contains("isn't a hub address"), "{err}");
        assert!(check(&signed, &state, "https://mixtape.example").is_err());
    }

    #[test]
    fn origins() {
        assert_eq!(
            origin_and_rp("https://Mixtape.example.ts.net/").unwrap(),
            (
                "https://mixtape.example.ts.net".to_owned(),
                "mixtape.example.ts.net".to_owned()
            )
        );
        assert_eq!(
            origin_and_rp("https://h.example:8443").unwrap(),
            ("https://h.example:8443".to_owned(), "h.example".to_owned())
        );
        assert_eq!(
            origin_and_rp("http://localhost:7443/").unwrap(),
            ("http://localhost:7443".to_owned(), "localhost".to_owned())
        );
        assert_eq!(
            origin_and_rp("http://127.0.0.1:7443").unwrap(),
            ("http://127.0.0.1:7443".to_owned(), "127.0.0.1".to_owned())
        );
        assert_eq!(
            origin_and_rp("http://[::1]:7443").unwrap(),
            ("http://[::1]:7443".to_owned(), "::1".to_owned())
        );
        for bad in [
            "mixtape.example",
            "ftp://x",
            "https://",
            "https://u@h",
            "http://example.com",
            "http://hub.example.ts.net:7443",
        ] {
            assert!(origin_and_rp(bad).is_err(), "{bad}");
        }
    }
}
