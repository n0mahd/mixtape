//! Reads the store (knowledge repo, public skills repo, project repos) and the harness
//! folders of the login it runs as.
//!
//! Store reads go through cap-std, so a symlink inside a repo can't make the hub read
//! files outside that repo. Writes happen only in `edit` (one file) and `library`
//! (folders and the placements file), atomically and inside the repo.

pub mod artifact_mirror;
pub mod artifacts;
pub mod atomic;
pub mod board;
pub mod bring_key;
mod catalog;
pub mod change;
pub mod edit;
pub mod gitconfig;
pub mod harness;
pub mod hook_carry;
pub mod hook_files;
pub mod instruction_links;
pub mod library;
pub mod lock;
pub mod mcp;
pub mod outside;
pub mod outside_instructions;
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
pub use harness::{
    MAX_T3_ANTIGRAVITY_PROFILES, T3_ANTIGRAVITY_PROVIDERS_REL, is_present, scan_harnesses,
    scan_projects, symlink_points_to_global, t3_antigravity_config_dirs,
    verify_t3_antigravity_config_dir,
};
pub use paths::{Project, Sources, discover_projects};

/// Computes the lowercase 64-character hexadecimal SHA-256 digest of `bytes`.
#[must_use]
pub fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::{Digest as _, Sha256};
    mixtape_core::hex::hex_encode(&Sha256::digest(bytes))
}

/// Normalizes a raw hostname string so Hub and Client compute the exact same machine name
/// on macOS and Linux: trims whitespace, lowercases, strips any trailing `.` and `.local`
/// suffix, and returns `None` when empty.
#[must_use]
pub fn normalize_machine_hostname(raw: &str) -> Option<String> {
    let trimmed = raw.trim().to_lowercase();
    let no_dot = trimmed.trim_end_matches('.');
    let stripped = no_dot.strip_suffix(".local").unwrap_or(no_dot).trim();
    (!stripped.is_empty()).then(|| stripped.to_owned())
}

/// Resolves this machine's normalized short hostname across Linux and macOS using the
/// shared fallback chain:
/// 1. `/proc/sys/kernel/hostname` (Linux)
/// 2. `/etc/hostname`
/// 3. `hostname -s` (with `/bin/hostname -s` fallback for minimal `PATH` environments)
/// 4. `fallback`
#[must_use]
pub fn machine_hostname_or(fallback: &str) -> String {
    for path in ["/proc/sys/kernel/hostname", "/etc/hostname"] {
        if let Ok(raw) = std::fs::read_to_string(path)
            && let Some(name) = normalize_machine_hostname(&raw)
        {
            return name;
        }
    }
    for bin in ["hostname", "/bin/hostname"] {
        if let Ok(out) = std::process::Command::new(bin).arg("-s").output()
            && out.status.success()
            && let Ok(raw) = String::from_utf8(out.stdout)
            && let Some(name) = normalize_machine_hostname(&raw)
        {
            return name;
        }
    }
    fallback.to_owned()
}

/// Resolves this machine's normalized short hostname, falling back to `"hub"`.
#[must_use]
pub fn machine_hostname() -> String {
    machine_hostname_or("hub")
}

#[cfg(test)]
mod hostname_tests {
    use super::*;

    #[test]
    fn normalizes_macos_and_linux_hostnames_consistently() {
        const CASES: &[(&str, Option<&str>)] = &[
            ("MacBook-Pro.local\n", Some("macbook-pro")),
            ("  MacBook-Air.LOCAL.  ", Some("macbook-air")),
            ("WORKSTATION\n", Some("workstation")),
            ("studio.example", Some("studio.example")),
            ("   \n\t ", None),
            (".local", None),
            (".", None),
        ];
        for &(raw, want) in CASES {
            assert_eq!(
                normalize_machine_hostname(raw).as_deref(),
                want,
                "case {raw:?}"
            );
        }
    }

    #[test]
    fn machine_hostname_returns_non_empty_normalized_name() {
        let name = machine_hostname();
        assert_ne!(name, "");
        assert_eq!(name, name.to_lowercase());
        assert!(
            !std::path::Path::new(&name)
                .extension()
                .is_some_and(|ext| ext.eq_ignore_ascii_case("local"))
        );
    }
}
