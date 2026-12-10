//! Client-side cryptographic scope enforcement for delegated releases.
//!
//! `mxtp` never trusts the hub's word about what a delegated update may change. Before
//! checking out any copy or touching any harness for a [`TrustLevel::Delegated`] release,
//! this module independently verifies the invariants no delegation may cross (decision 0108):
//!
//! - Trusted owner keys are unchanged (`manifest.owner_keys == state.owner_keys`): adding or
//!   removing a passkey always needs the owner's own signature over the update.
//! - The mxtp builds it names are unchanged (`manifest.client_builds ==
//!   state.last_client_builds`): swapping the client binary runs new code on every machine,
//!   so it always needs the owner's passkey (decision "Signed self-updating mxtp"). A
//!   machine's very first update under a full delegation may name no builds at all.
//!
//! Everything else (skills, instructions, memory, hooks, MCP servers, carried scripts,
//! links, scanner-flagged text, projects and sources) is allowed under full delegation.
//! Tree hashes, tree limits, read-only copies and the revocation epoch are enforced as for
//! every update, elsewhere. If any check fails, the entire release is refused without
//! modifying any harness, copy, or client state.
//!
//! [`TrustLevel::Delegated`]: mixtape_verify::TrustLevel::Delegated

use mixtape_core::release::Manifest;

use crate::config::State;

/// Checks manifest-level invariants for a delegated release before fetching or applying
/// anything: a delegation may never change the trusted owner passkeys or the mxtp builds
/// machines run. A machine's first update may name no builds, or the ones it already knows.
///
/// # Errors
/// Plain-English explanation of why the update requires an owner passkey tap.
pub fn check_manifest(manifest: &Manifest, state: &State) -> Result<(), String> {
    if manifest.owner_keys != state.owner_keys {
        return Err(
            "delegated updates cannot add, remove, or modify trusted owner passkeys; tap your passkey on the hub to send this update"
                .to_owned(),
        );
    }
    let builds_unchanged = manifest.client_builds == state.last_client_builds
        || (state.last_applied.is_none() && manifest.client_builds.is_empty());
    if !builds_unchanged {
        return Err(
            "this delegated update changes mxtp client builds; tap your passkey on the hub to send this update"
                .to_owned(),
        );
    }
    Ok(())
}
