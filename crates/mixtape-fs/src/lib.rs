//! Reads the store (knowledge repo, public skills repo, project repos) and the harness
//! folders of the login it runs as.
//!
//! Store reads go through cap-std, so a symlink inside a repo can't make the hub read
//! files outside that repo. Writes happen only in `edit` (one file) and `library`
//! (folders and the placements file), atomically and inside the repo.

pub mod artifact_mirror;
pub mod artifacts;
pub mod atomic;
pub mod bring_key;
mod catalog;
pub mod change;
pub mod edit;
pub mod gitconfig;
mod harness;
pub mod hook_carry;
pub mod hook_files;
pub mod library;
pub mod lock;
pub mod mcp;
pub mod outside;
mod paths;
pub mod project_links;
pub mod read_cache;
pub mod review;
pub mod safe_path;
pub mod skill_files;
pub mod skill_folder;
pub mod subagents;
#[cfg(test)]
pub(crate) mod test_util;

pub use catalog::{load_catalog, load_catalog_with, parse_skill_frontmatter};
pub use harness::{scan_harnesses, scan_projects};
pub use paths::{Project, Sources, discover_projects};

/// Computes the lowercase 64-character hexadecimal SHA-256 digest of `bytes`.
#[must_use]
pub fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::{Digest as _, Sha256};
    mixtape_core::hex::hex_encode(&Sha256::digest(bytes))
}
