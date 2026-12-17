//! Purity and boundary checks on workspace dependency graphs:
//! - `mixtape-core`, `mixtape-harness`, and `mixtape-verify` must stay pure: no I/O,
//!   async runtime, HTTP client, web framework, or filesystem/git adapters.
//! - `mixtape-client` must never pull in hub-only encryption or zip crates (`age`,
//!   `flate2`, etc.), keeping `mxtp` lean (`documents/architecture.md`).
//!
//! Each check runs `cargo tree --locked -p <crate> -e no-dev --prefix none` so cargo
//! resolves that crate's own feature set rather than unioning features across the whole
//! workspace (for example, `mixtape-web` enables `mixtape-keystore/store` and
//! `mixtape-fs/zip`, which `mixtape-client` disables).

use std::collections::BTreeSet;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

/// serde and thiserror, plus what they pull in. Add a hashing crate here when one is
/// needed. Anything else needs a decision in `documents/decisions.md` first.
const CORE_ALLOWED: &[&str] = &[
    "mixtape-core",
    "proc-macro2",
    "quote",
    "serde",
    "serde_core",
    "serde_derive",
    "syn",
    "thiserror",
    "thiserror-impl",
    "unicode-ident",
    "zeroize",
];

/// Pure harness config formats (`serde_json`, `serde_yaml_ng`, `toml_edit`, `mixtape-core`).
/// Never `tokio`, `reqwest`, `axum`, `mixtape-fs`, `mixtape-git`, or any I/O adapter.
const HARNESS_ALLOWED: &[&str] = &[
    "equivalent",
    "foldhash",
    "hashbrown",
    "indexmap",
    "itoa",
    "memchr",
    "mixtape-core",
    "mixtape-harness",
    "proc-macro2",
    "quote",
    "ryu",
    "serde",
    "serde_core",
    "serde_derive",
    "serde_json",
    "serde_yaml_ng",
    "syn",
    "thiserror",
    "thiserror-impl",
    "toml_datetime",
    "toml_edit",
    "toml_parser",
    "toml_writer",
    "unicode-ident",
    "unsafe-libyaml",
    "winnow",
    "zeroize",
    "zmij",
];

/// Pure offline release verification (`ed25519-dalek`, `ml-dsa`, `p256`, `ciborium`,
/// `serde_json`, `sha2`, `mixtape-core`). Never `tokio`, `reqwest`, `axum`, `mixtape-fs`,
/// `mixtape-git`, or any I/O adapter.
const VERIFY_ALLOWED: &[&str] = &[
    "autocfg",
    "base16ct",
    "base64",
    "block-buffer",
    "cfg-if",
    "ciborium",
    "ciborium-io",
    "ciborium-ll",
    "cmov",
    "const-oid",
    "cpubits",
    "cpufeatures",
    "crypto-bigint",
    "crypto-common",
    "ctutils",
    "curve25519-dalek",
    "curve25519-dalek-derive",
    "der",
    "digest",
    "ecdsa",
    "ed25519",
    "ed25519-dalek",
    "elliptic-curve",
    "ff",
    "getrandom",
    "group",
    "half",
    "hmac",
    "hybrid-array",
    "itoa",
    "keccak",
    "libc",
    "memchr",
    "mixtape-core",
    "mixtape-verify",
    "ml-dsa",
    "module-lattice",
    "num-traits",
    "p256",
    "primefield",
    "primeorder",
    "proc-macro2",
    "quote",
    "rand_core",
    "rfc6979",
    "rustc_version",
    "sec1",
    "semver",
    "serde",
    "serde_core",
    "serde_derive",
    "serde_json",
    "sha2",
    "shake",
    "signature",
    "spki",
    "sponge-cursor",
    "subtle",
    "syn",
    "thiserror",
    "thiserror-impl",
    "typenum",
    "unicode-ident",
    "wnaf",
    "zerocopy",
    "zerocopy-derive",
    "zeroize",
    "zmij",
];

/// Hub-only encryption and archive crates that `mixtape-client` (`mxtp`) must never pull in.
const CLIENT_FORBIDDEN: &[&str] = &["age", "age-core", "flate2", "ml-kem", "scrypt"];

fn shipped_deps(crate_name: &str) -> BTreeSet<String> {
    let output = Command::new(env!("CARGO"))
        .args([
            "tree", "--locked", "-p", crate_name, "-e", "no-dev", "--prefix", "none",
        ])
        .current_dir(env!("CARGO_MANIFEST_DIR"))
        .output()
        .unwrap_or_else(|e| panic!("run cargo tree for {crate_name}: {e}"));
    assert!(
        output.status.success(),
        "cargo tree for {crate_name} failed: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let stdout = String::from_utf8(output.stdout).expect("cargo tree output is UTF-8");
    let deps: BTreeSet<String> = stdout
        .lines()
        .map(str::trim)
        .filter(|line| !line.is_empty() && !line.starts_with('['))
        .filter_map(|line| line.split_whitespace().next())
        .map(str::to_owned)
        .collect();
    assert!(
        deps.contains(crate_name),
        "cargo tree output for {crate_name} didn't include itself: {deps:?}"
    );
    deps
}

fn assert_allowlist(crate_name: &str, allowed: &[&str]) {
    let deps = shipped_deps(crate_name);
    let unexpected: Vec<&String> = deps
        .iter()
        .filter(|name| !allowed.contains(&name.as_str()))
        .collect();
    assert!(
        unexpected.is_empty(),
        "{crate_name} gained dependencies outside its allowlist: {unexpected:?}"
    );
}

#[test]
fn core_depends_only_on_allowlisted_crates() {
    assert_allowlist("mixtape-core", CORE_ALLOWED);
}

#[test]
fn harness_depends_only_on_allowlisted_crates() {
    assert_allowlist("mixtape-harness", HARNESS_ALLOWED);
}

#[test]
fn verify_depends_only_on_allowlisted_crates() {
    assert_allowlist("mixtape-verify", VERIFY_ALLOWED);
}

#[test]
fn client_never_pulls_in_hub_only_crates() {
    let deps = shipped_deps("mixtape-client");
    let forbidden: Vec<&&str> = CLIENT_FORBIDDEN
        .iter()
        .filter(|name| deps.contains(**name))
        .collect();
    assert!(
        forbidden.is_empty(),
        "mixtape-client pulled in forbidden hub-only crates: {forbidden:?}"
    );
}

#[test]
fn fs_does_not_depend_on_keystore() {
    let deps = shipped_deps("mixtape-fs");
    assert!(
        !deps.contains("mixtape-keystore"),
        "mixtape-fs must not depend on mixtape-keystore (Secret<T> lives in mixtape-core)"
    );
}

fn workspace_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../..")
        .canonicalize()
        .expect("workspace root")
}

/// Strip a trailing `#` comment outside single- or double-quoted strings.
fn strip_toml_comment(line: &str) -> &str {
    let mut in_double = false;
    let mut in_single = false;
    let mut escaped = false;
    for (idx, ch) in line.char_indices() {
        if escaped {
            escaped = false;
            continue;
        }
        match ch {
            '\\' if in_double => escaped = true,
            '"' if !in_single => in_double = !in_double,
            '\'' if !in_double => in_single = !in_single,
            '#' if !in_double && !in_single => return &line[..idx],
            _ => {}
        }
    }
    line
}

fn normalize_dotted(path: &str) -> String {
    path.split('.').map(str::trim).collect::<Vec<_>>().join(".")
}

/// Look up a simple `key = "value"` entry by exact `[section]` header or dotted key path.
/// Resets table scope on `[[...]]` array-of-tables headers so subsequent array entries are
/// never attributed to the preceding `[section]`.
fn toml_section_value(text: &str, section: &str, key: &str) -> Option<String> {
    enum Scope {
        Root,
        Table(String),
        ArrayOfTables,
    }

    let target = format!("{}.{key}", normalize_dotted(section));
    let mut scope = Scope::Root;
    for raw in text.lines() {
        let line = strip_toml_comment(raw).trim();
        if line.is_empty() {
            continue;
        }
        if line.starts_with("[[") && line.ends_with("]]") {
            scope = Scope::ArrayOfTables;
            continue;
        }
        if line.starts_with('[') && line.ends_with(']') {
            scope = Scope::Table(normalize_dotted(&line[1..line.len() - 1]));
            continue;
        }
        let Some((lhs, rhs)) = line.split_once('=') else {
            continue;
        };
        let lhs_path = normalize_dotted(lhs);
        let full_path = match &scope {
            Scope::Root => lhs_path,
            Scope::Table(sec) => format!("{sec}.{lhs_path}"),
            Scope::ArrayOfTables => continue,
        };
        if full_path == target {
            let val = rhs.trim();
            let unquoted = val
                .strip_prefix('"')
                .and_then(|s| s.strip_suffix('"'))
                .or_else(|| val.strip_prefix('\'').and_then(|s| s.strip_suffix('\'')))
                .unwrap_or(val);
            return Some(unquoted.to_owned());
        }
    }
    None
}

#[test]
fn toml_section_value_handles_array_tables_and_dotted_keys() {
    let after_array = "\
[profile.release]
opt-level = \"s\"

[[bin]]
name = \"mxtp\"
panic = \"abort\"
";
    assert_eq!(
        toml_section_value(after_array, "profile.release", "panic"),
        None
    );

    let top_level_dotted = "profile.release.panic = \"abort\"\n";
    assert_eq!(
        toml_section_value(top_level_dotted, "profile.release", "panic").as_deref(),
        Some("abort")
    );

    let nested_dotted = "\
[profile]
release.panic = \"abort\"
";
    assert_eq!(
        toml_section_value(nested_dotted, "profile.release", "panic").as_deref(),
        Some("abort")
    );

    let explicit_section = "\
[profile.release]
panic = \"unwind\"
";
    assert_eq!(
        toml_section_value(explicit_section, "profile.release", "panic").as_deref(),
        Some("unwind")
    );
}

#[test]
fn root_release_profile_unwinds_and_forbids_unsafe() {
    let root = workspace_root();
    let manifest = fs::read_to_string(root.join("Cargo.toml")).expect("read root Cargo.toml");

    // `mixtape_fs::change` rolls back via `catch_unwind`, `distribute/worker.rs` survives
    // panicking `spawn_blocking` jobs, and axum isolates request tasks.
    let panic_mode = toml_section_value(&manifest, "profile.release", "panic");
    assert!(
        panic_mode.as_deref().is_none_or(|v| v == "unwind"),
        "root Cargo.toml [profile.release] must leave panic unset or set to \"unwind\" (got {panic_mode:?})"
    );

    let unsafe_code = toml_section_value(&manifest, "workspace.lints.rust", "unsafe_code");
    assert_eq!(
        unsafe_code.as_deref(),
        Some("forbid"),
        "root Cargo.toml [workspace.lints.rust] must keep unsafe_code = \"forbid\""
    );

    // `desktop/Cargo.toml` is a separate workspace (Tauri v2 template keeps `panic = "abort"`
    // there because `desktop/` has no runtime `mixtape-fs` or `catch_unwind` use), but it must
    // still forbid unsafe code.
    let desktop =
        fs::read_to_string(root.join("desktop/Cargo.toml")).expect("read desktop/Cargo.toml");
    let desktop_unsafe = toml_section_value(&desktop, "lints.rust", "unsafe_code");
    assert_eq!(
        desktop_unsafe.as_deref(),
        Some("forbid"),
        "desktop/Cargo.toml [lints.rust] must keep unsafe_code = \"forbid\""
    );
}
