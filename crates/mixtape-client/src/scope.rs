//! Client-side cryptographic scope enforcement for delegated releases.
//!
//! `mixtaped` never trusts the hub's word about what a delegated update may change. Before
//! checking out any copy or touching any harness for a [`TrustLevel::Delegated`] release,
//! this module independently verifies what the delegation's owner-signed scope allows.
//!
//! Under every scope, routine-only and full (decision 0108):
//!
//! - Trusted owner keys are unchanged (`manifest.owner_keys == state.owner_keys`): adding or
//!   removing a passkey always needs the owner's own signature over the update.
//! - The mixtaped builds it names are unchanged (`manifest.client_builds ==
//!   state.last_client_builds`): swapping the client binary runs new code on every machine,
//!   so it always needs the owner's passkey (decision "Signed self-updating mixtaped"). A
//!   machine's very first update under a full delegation may name no builds at all.
//!
//! A [`DelegationScope::Full`] delegation (seamless background sync) then allows every
//! content and config change: skills, instructions, memory, hooks, MCP servers, carried
//! scripts, links, scanner-flagged text, projects and sources. The tree hashes, tree limits,
//! read-only copies and the revocation epoch are enforced as for every update, elsewhere.
//!
//! A [`DelegationScope::RoutineOnly`] delegation (signed before decision 0108) also needs:
//!
//! 1. A machine that has applied an update before.
//! 2. Registered project remotes unchanged (`manifest.projects == state.last_projects`).
//! 3. Source repositories and their remotes/metadata unchanged (every source matches
//!    `state.last_sources` in every field other than `commit` and `tree`, and upgraded
//!    clients without `last_sources` fail closed until an owner-signed update is applied).
//! 4. Every added, modified, deleted, or mode-changed path between the previously applied
//!    tree and the newly fetched verified tree passes [`mixtape_fs::review::routine_diff_reasons`]
//!    (strict path allow-list, no case collisions, mode `100644` only, NUL-free UTF-8 `<= 1 MiB`,
//!    no shebangs or executable/code extensions, strict frontmatter key allow-lists and YAML
//!    differential protection, strict `mixtape/placements.toml` policy, no files referenced by
//!    existing hooks, and zero content-scanner flags). `placements.toml` may turn a global
//!    skill on for an agent, or change its projects, only when the skill was already in the
//!    applied tree and is plain text in Knowledge and in the public skills repo alike, which
//!    is why the public repo's trees are passed along ([`public_trees`]).
//!
//! If any check fails, the entire release is refused without modifying any harness, copy,
//! or client state.
//!
//! [`TrustLevel::Delegated`]: mixtape_verify::TrustLevel::Delegated

use mixtape_core::release::{DelegationScope, Manifest, Source, SourceId};
use mixtape_fs::review::PublicSkillsTrees;
use mixtape_git::Repo;

use crate::config::State;

fn source_label(id: &SourceId) -> String {
    match id {
        SourceId::Knowledge => "the knowledge repo".to_owned(),
        SourceId::PublicSkills => "the public skills repo".to_owned(),
        SourceId::Project(slug) => format!("project {slug}"),
    }
}

/// Checks manifest-level invariants for a release delegated with `scope` before fetching
/// or applying anything.
///
/// # Errors
/// Plain-English explanation of why the update requires an owner passkey tap.
pub fn check_manifest(
    manifest: &Manifest,
    state: &State,
    scope: DelegationScope,
) -> Result<(), String> {
    if scope == DelegationScope::Full {
        return check_full(manifest, state);
    }
    if state.last_applied.is_none() {
        return Err(
            "the first update on this machine must be signed with an owner passkey, not a delegation"
                .to_owned(),
        );
    }
    if manifest.owner_keys != state.owner_keys {
        return Err(
            "delegated updates cannot add, remove, or modify trusted owner passkeys; tap your passkey on the hub to send this update"
                .to_owned(),
        );
    }
    if manifest.projects != state.last_projects {
        return Err(
            "delegated updates cannot add, remove, or repoint project remotes; tap your passkey on the hub to send this update"
                .to_owned(),
        );
    }
    if manifest.client_builds != state.last_client_builds {
        return Err(
            "this delegated update changes mixtaped client builds (requires a passkey tap); tap your passkey on the hub to send this update"
                .to_owned(),
        );
    }
    if state.last_sources.is_empty() {
        return Err(
            "this machine needs an owner-signed update after upgrading before accepting delegated updates; tap your passkey on the hub to send an update"
                .to_owned(),
        );
    }
    for source in &manifest.sources {
        let Some(prev) = state.last_sources.iter().find(|s| s.id == source.id) else {
            return Err(format!(
                "delegated updates cannot introduce a new source repo ({}); tap your passkey on the hub to send this update",
                source_label(&source.id)
            ));
        };
        if !source.same_identity(prev) {
            return Err(format!(
                "delegated updates cannot change the remote or metadata of {}; tap your passkey on the hub to send this update",
                source_label(&source.id)
            ));
        }
    }
    if manifest.sources.len() != state.last_sources.len() {
        return Err(
            "delegated updates cannot add or remove source repos; tap your passkey on the hub to send this update"
                .to_owned(),
        );
    }
    Ok(())
}

/// What a full-scope delegation may never change: the trusted owner passkeys and the
/// mixtaped builds machines run. A machine's first update may name no builds, or the ones
/// it already knows.
fn check_full(manifest: &Manifest, state: &State) -> Result<(), String> {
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
            "this delegated update changes mixtaped client builds (requires a passkey tap); tap your passkey on the hub to send this update"
                .to_owned(),
        );
    }
    Ok(())
}

/// Whether a delegated update of `scope` has each changed path checked for routine scope
/// ([`check_source_tree`]): only a routine-only delegation's.
#[must_use]
pub fn checks_trees(scope: DelegationScope) -> bool {
    scope == DelegationScope::RoutineOnly
}

/// The public skills repo's trees for [`check_source_tree`]: `copy` is its fetched copy
/// with the tree last applied there. With the repo in the update but no copy to read, no
/// global skill may be turned on.
#[must_use]
pub fn public_trees<'a>(
    manifest: &'a Manifest,
    copy: Option<(&'a Repo, &'a str)>,
) -> PublicSkillsTrees<'a> {
    match (manifest.source(&SourceId::PublicSkills), copy) {
        (None, _) => PublicSkillsTrees::NotInUpdate,
        (Some(source), Some((repo, old_tree))) => PublicSkillsTrees::Trees {
            repo,
            old_tree,
            new_tree: source.tree.as_str(),
        },
        (Some(_), None) => PublicSkillsTrees::Unknown,
    }
}

/// Compares a newly fetched, tree-hash-verified source tree against its previously applied
/// tree (`refs/mixtape/applied^{tree}`) and refuses any change outside routine scope.
/// `public` is the public skills repo's trees, for a `placements.toml` change that turns a
/// global skill on (see [`public_trees`]).
///
/// # Errors
/// Plain-English explanation listing every non-routine change that requires an owner
/// passkey tap.
pub fn check_source_tree(
    repo: &Repo,
    source: &Source,
    public: PublicSkillsTrees<'_>,
) -> Result<(), String> {
    let old_tree = repo
        .applied_tree()
        .map_err(|e| {
            format!(
                "couldn't read previously applied tree for {}: {e}",
                source_label(&source.id)
            )
        })?
        .ok_or_else(|| {
            format!(
                "delegated updates cannot introduce a new source repo ({}) without a previously applied tree; tap your passkey on the hub to send this update",
                source_label(&source.id)
            )
        })?;

    let reasons = mixtape_fs::review::routine_diff_reasons(
        repo,
        &source.id,
        &old_tree,
        source.tree.as_str(),
        public,
    )
    .map_err(|e| {
        format!(
            "couldn't verify routine scope for {}: {e}",
            source_label(&source.id)
        )
    })?;

    if !reasons.is_empty() {
        return Err(format!(
            "this delegated update goes outside routine sync scope and needs an owner passkey tap: {}",
            reasons.join("; ")
        ));
    }
    Ok(())
}
