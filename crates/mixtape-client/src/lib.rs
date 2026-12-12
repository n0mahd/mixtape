//! mxtp's logic, kept apart from HTTP so tests can drive it with a temp home.
//!
//! One pass: check a signed release against the keys this login trusts ([`release`]),
//! bring the local copies of its sources to the pinned trees ([`sources`]), read what
//! should be installed from those copies ([`desired`]), plan the links and files each
//! present harness needs ([`plan`]), apply the plan ([`apply`], keeping a copy of anything
//! it replaces that the new content doesn't hold byte for byte: [`keep`]) and describe the result
//! for the hub ([`report`]). [`pass`] strings them together. After a run that reached the
//! hub, Claude Code's notes Mixtape lacks go back to it as proposals ([`memory_return`],
//! [`outbox`]). [`wake`] listens to the hub and starts a pass as soon as a newer update is
//! stored. Nothing here runs content it receives; the one binary it ever runs is a
//! mxtp build whose digest the owner's passkey signed ([`self_update`]).

pub mod apply;
pub mod artifacts;
pub mod board;
pub mod bring;
pub mod builtin;
pub mod builtin_artifacts;
pub mod builtin_dream;
pub mod builtin_t3;
pub mod checkout;
pub mod cli;
pub mod clock;
pub mod config;
pub mod cookies;
pub mod daemon;
pub mod defs;
pub mod desired;
pub mod dream;
pub mod entry;
mod fsx;
pub mod gateway;
pub mod herdr_overlay;
pub mod hook_return;
pub mod http;
pub mod instruction_return;
pub mod keep;
pub mod last;
pub mod mcp_proxy;
pub mod memory_return;
pub mod outbox;
pub mod overrides;
pub mod pass;
mod place;
pub mod plan;
pub mod preview;
pub mod project;
pub mod projects;
pub mod release;
pub mod report;
pub mod scope;
pub mod self_update;
pub mod skill_return;
pub mod sources;
pub mod ssh;
pub mod status;
pub mod subagent_return;
pub mod t3_overlay;
pub mod themes;
pub mod tree;
pub mod ui;
pub mod wake;
pub mod warm;

use std::path::Path;

/// Shows a path with the home folder as `~`.
#[must_use]
pub fn display(home: &Path, path: &Path) -> String {
    match path.strip_prefix(home) {
        Ok(rest) if rest.as_os_str().is_empty() => "~".to_owned(),
        Ok(rest) => format!("~/{}", rest.display()),
        Err(_) => path.display().to_string(),
    }
}
