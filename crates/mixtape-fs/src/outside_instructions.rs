//! Outside home instruction files (`~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`,
//! `~/.gemini/GEMINI.md`, etc.) that aren't managed links or pure `@` imports of Global
//! `AGENTS.md`.
//!
//! All outside reads go through [`crate::safe_path::check_no_symlinks_along`] and
//! [`crate::safe_path::read_bounded_regular`] so symlinks, ancestor symlinks, and files
//! over [`MAX_BYTES`] are unconditionally refused.

use std::fs;
use std::path::{Path, PathBuf};

use mixtape_core::catalog::secret::secret_line;
use mixtape_core::catalog::{Keep, KeepKind};
use mixtape_core::kernel::HarnessKind;
use mixtape_harness::instructions::{contained, imports_path};
use mixtape_harness::readers::readers_of;

use crate::safe_path::{check_no_symlinks_along, read_bounded_regular};

/// The biggest instruction file Mixtape reads or writes (1 MB).
pub const MAX_BYTES: u64 = 1024 * 1024;

/// mxtp's own copy of the knowledge repo on a machine (`mixtape-client` `Paths`).
const MXTP_GLOBAL: &str = ".local/share/mixtape/sources/knowledge/AGENTS.md";

const SECRET_BLOCKED: &str =
    "Holds what looks like a secret; secrets never go in git. Remove the secret first";

/// One agent's home instruction file outside Mixtape on this machine.
#[derive(Clone, Debug)]
#[allow(clippy::struct_excessive_bools)]
pub struct OutsideInstruction {
    /// Canonical keep key (`instruction:<shown>`).
    pub key: String,
    pub kind: HarnessKind,
    /// Home-relative display path (`~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, ...).
    pub shown: String,
    /// Home directory anchor under which `path` lives (for ancestor symlink checks).
    pub home: PathBuf,
    /// Absolute path on this machine.
    pub path: PathBuf,
    /// Plain file name (`CLAUDE.md`, `AGENTS.md`, `GEMINI.md`, ...).
    pub file_name: String,
    /// True when the file already imports Global and also has text of its own.
    pub imports_global: bool,
    /// Agent's own text (with Global `@` import lines stripped); `None` when blocked.
    pub own_text: Option<String>,
    pub lines: usize,
    pub bytes: usize,
    /// True when every non-empty line of the own text is already contained in Global `AGENTS.md`.
    pub already_in_global: bool,
    /// True when the owner chose to leave it outside in `[keep]`.
    pub kept: bool,
    /// True when a secret-shaped line was detected locally.
    pub has_secret: bool,
    /// Reason it cannot be brought in (secret, oversized, non-UTF8, symlink), if any.
    pub blocked: Option<String>,
}

fn global_targets(home: &Path, knowledge: &Path) -> Vec<PathBuf> {
    [knowledge.join("AGENTS.md"), home.join(MXTP_GLOBAL)]
        .iter()
        .filter_map(|p| fs::canonicalize(p).ok())
        .collect()
}

fn is_global(path: &Path, globals: &[PathBuf]) -> bool {
    fs::canonicalize(path).is_ok_and(|c| globals.contains(&c))
}

fn without_global_imports(text: &str, dir: &Path, home: &Path, globals: &[PathBuf]) -> String {
    let kept: Vec<&str> = text
        .lines()
        .filter(|l| !imports_path(l, dir, home).is_some_and(|p| is_global(&p, globals)))
        .collect();
    let mut out = kept.join("\n");
    if !out.is_empty() && text.ends_with('\n') {
        out.push('\n');
    }
    out
}

fn read_global_text(knowledge: &Path) -> String {
    let global = knowledge.join("AGENTS.md");
    if !check_no_symlinks_along(knowledge, &global, false).is_ok_and(|ok| ok) {
        return String::new();
    }
    read_bounded_regular(&global, MAX_BYTES)
        .ok()
        .and_then(|b| String::from_utf8(b).ok())
        .unwrap_or_default()
}

fn display_home(home: &Path, rel: &str) -> String {
    let _ = home;
    format!("~/{rel}")
}

/// Scans every installed agent's home instruction file on this machine for separate/own
/// instructions outside Mixtape.
///
/// When `machine` is `None` (hub-local scan), checks unqualified `[keep]` entries
/// (`instruction:<shown>`). When `machine` is `Some(m)` (remote client scan), checks ONLY
/// machine-qualified `[keep]` entries (`instruction:<m_lower>:<shown>`) so hub-local keeps
/// never cross-hide remote machines' files.
#[must_use]
#[allow(clippy::too_many_lines)]
pub fn scan_for_machine(
    home: &Path,
    knowledge: &Path,
    keep: &Keep,
    machine: Option<&str>,
) -> Vec<OutsideInstruction> {
    let globals = global_targets(home, knowledge);
    let global_text = read_global_text(knowledge);
    let mut out = Vec::new();

    for layout in mixtape_harness::layouts() {
        let Some(home_spec) = readers_of(layout.kind).and_then(|r| r.home) else {
            continue;
        };
        if !crate::harness::is_present(home, layout) {
            continue;
        }
        let mut candidates = vec![(
            home.join(home_spec.shared),
            display_home(home, home_spec.shared),
        )];
        if layout.kind == HarnessKind::Antigravity {
            for config_dir in crate::harness::t3_antigravity_config_dirs(home) {
                let profile_agents = config_dir.join("AGENTS.md");
                if crate::harness::symlink_points_to_global(
                    home,
                    &profile_agents,
                    ".gemini/config/AGENTS.md",
                ) {
                    continue;
                }
                let shown = profile_agents.strip_prefix(home).map_or_else(
                    |_| profile_agents.display().to_string(),
                    |rel| format!("~/{}", rel.display()),
                );
                candidates.push((profile_agents, shown));
            }
        }

        for (target, shown) in candidates {
            let Ok(meta) = fs::symlink_metadata(&target) else {
                continue;
            };
            let key = Keep::key(KeepKind::Instruction, &shown);
            let kept = match machine {
                Some(m) => keep.keeps_remote(KeepKind::Instruction, m, &shown),
                None => keep.keeps(KeepKind::Instruction, &shown),
            };
            let file_name = target
                .file_name()
                .and_then(|n| n.to_str())
                .unwrap_or("AGENTS.md")
                .to_owned();

            // A symlink pointing at Global is already managed by Mixtape. Any other symlink is
            // skipped rather than followed.
            if meta.file_type().is_symlink() {
                if is_global(&target, &globals) {
                    continue;
                }
                continue;
            }
            if !meta.is_file() {
                continue;
            }

            // Unconditionally refuse ancestor symlinks before reading.
            let read_res = match check_no_symlinks_along(home, &target, false) {
                Ok(true) => read_bounded_regular(&target, MAX_BYTES),
                Ok(false) => continue,
                Err(e) => Err(e),
            };
            let raw_bytes = match read_res {
                Ok(b) => b,
                Err(e) => {
                    let reason = if e.kind() == std::io::ErrorKind::FileTooLarge {
                        "It is larger than 1 MB".to_owned()
                    } else if e.to_string().contains("symlink") {
                        "It sits behind a symlink; Mixtape only reads regular files".to_owned()
                    } else {
                        "It couldn't be read safely".to_owned()
                    };
                    out.push(OutsideInstruction {
                        key,
                        kind: layout.kind,
                        shown,
                        home: home.to_path_buf(),
                        path: target,
                        file_name,
                        imports_global: false,
                        own_text: None,
                        lines: 0,
                        bytes: usize::try_from(meta.len()).unwrap_or(usize::MAX),
                        already_in_global: false,
                        kept,
                        has_secret: false,
                        blocked: Some(reason),
                    });
                    continue;
                }
            };

            let Ok(text) = String::from_utf8(raw_bytes) else {
                out.push(OutsideInstruction {
                    key,
                    kind: layout.kind,
                    shown,
                    home: home.to_path_buf(),
                    path: target,
                    file_name,
                    imports_global: false,
                    own_text: None,
                    lines: 0,
                    bytes: usize::try_from(meta.len()).unwrap_or(usize::MAX),
                    already_in_global: false,
                    kept,
                    has_secret: false,
                    blocked: Some("It isn't valid UTF-8 text".to_owned()),
                });
                continue;
            };

            let dir = target.parent().unwrap_or(home);
            let import_of_global =
                |l: &str| imports_path(l, dir, home).is_some_and(|p| is_global(&p, &globals));
            let imports_global = text.lines().any(import_of_global);
            let own = if imports_global {
                without_global_imports(&text, dir, home, &globals)
            } else {
                text
            };
            if own.trim().is_empty() {
                // Pure import of Global (or empty file): nothing outside Mixtape.
                continue;
            }
            let lines = own.lines().count();
            let bytes = own.len();
            let already_in_global =
                !global_text.is_empty() && contained(&own, &global_text, |_| false);
            let has_secret = secret_line(&own).is_some();
            let (own_text, blocked) = if has_secret {
                (None, Some(SECRET_BLOCKED.to_owned()))
            } else {
                (Some(own), None)
            };
            out.push(OutsideInstruction {
                key,
                kind: layout.kind,
                shown,
                home: home.to_path_buf(),
                path: target,
                file_name,
                imports_global,
                own_text,
                lines,
                bytes,
                already_in_global,
                kept,
                has_secret,
                blocked,
            });
        }
    }

    out
}

/// Scans outside home instruction files on the hub's own machine.
#[must_use]
pub fn scan(home: &Path, knowledge: &Path, keep: &Keep) -> Vec<OutsideInstruction> {
    scan_for_machine(home, knowledge, keep, None)
}

/// Re-reads an outside instruction's own text safely (unconditional ancestor symlink check +
/// bounded regular read + secret check), stripping any Global `@` imports.
///
/// # Errors
/// Returns a plain-English reason if the file is missing, behind a symlink, oversized,
/// non-UTF8, empty, or contains a secret.
pub fn read_own_text(item: &OutsideInstruction, knowledge: &Path) -> Result<String, String> {
    match check_no_symlinks_along(&item.home, &item.path, false) {
        Ok(true) => {}
        Ok(false) => return Err(format!("{} is gone", item.shown)),
        Err(e) => {
            if e.to_string().contains("symlink") {
                return Err(format!(
                    "{} is a link; Mixtape only reads regular files",
                    item.shown
                ));
            }
            return Err(format!("{} isn't a regular file", item.shown));
        }
    }
    let raw = read_bounded_regular(&item.path, MAX_BYTES).map_err(|e| {
        if e.kind() == std::io::ErrorKind::FileTooLarge {
            format!("{} is larger than 1 MB", item.shown)
        } else if e.kind() == std::io::ErrorKind::NotFound {
            format!("{} is gone", item.shown)
        } else {
            format!("{} couldn't be read safely", item.shown)
        }
    })?;
    let text =
        String::from_utf8(raw).map_err(|_| format!("{} isn't valid UTF-8 text", item.shown))?;
    let globals = global_targets(&item.home, knowledge);
    let dir = item.path.parent().unwrap_or(&item.home);
    let own = without_global_imports(&text, dir, &item.home, &globals);
    if own.trim().is_empty() {
        return Err(format!("{} has no text of its own", item.shown));
    }
    if secret_line(&own).is_some() {
        return Err(SECRET_BLOCKED.to_owned());
    }
    Ok(own)
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::symlink;

    use super::*;

    #[test]
    fn scans_separate_and_importing_files_refuses_symlinks_and_secrets_and_scopes_keep() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let knowledge = tmp.path().join("knowledge");
        fs::create_dir_all(&knowledge).unwrap();
        fs::write(knowledge.join("AGENTS.md"), "# Global\n\nExisting rule.\n").unwrap();

        // Codex has its own separate file.
        fs::create_dir_all(home.join(".codex")).unwrap();
        fs::write(
            home.join(".codex/AGENTS.md"),
            "# Codex\n\nPrefer rg over grep.\n",
        )
        .unwrap();

        // Claude imports Global AND has its own lines.
        fs::create_dir_all(home.join(".claude")).unwrap();
        fs::write(
            home.join(".claude/CLAUDE.md"),
            format!(
                "@{}\n\nAlways run fmt.\n",
                knowledge.join("AGENTS.md").display()
            ),
        )
        .unwrap();

        // Gemini has a secret line -> blocked, own_text is None.
        fs::create_dir_all(home.join(".gemini/tmp")).unwrap();
        let fake_key = ["sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h"].join("");
        fs::write(
            home.join(".gemini/GEMINI.md"),
            format!("Use OPENAI_API_KEY={fake_key}\n"),
        )
        .unwrap();

        // OpenCode sits behind an ancestor symlink -> refused.
        let escaped = tmp.path().join("escaped");
        fs::create_dir_all(&escaped).unwrap();
        fs::write(escaped.join("AGENTS.md"), "Escaped.\n").unwrap();
        fs::create_dir_all(home.join(".config")).unwrap();
        symlink(&escaped, home.join(".config/opencode")).unwrap();

        // Hub-local keep hides codex locally, NOT on remote machine "laptop".
        let mut keep = Keep::default();
        keep.items
            .insert(Keep::key(KeepKind::Instruction, "~/.codex/AGENTS.md"));

        let local = scan(&home, &knowledge, &keep);
        let codex_local = local.iter().find(|o| o.kind == HarnessKind::Codex).unwrap();
        assert!(codex_local.kept);
        let claude_local = local
            .iter()
            .find(|o| o.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert!(claude_local.imports_global);
        assert_eq!(
            claude_local.own_text.as_deref(),
            Some("\nAlways run fmt.\n")
        );
        let gemini_local = local
            .iter()
            .find(|o| o.kind == HarnessKind::Gemini)
            .unwrap();
        assert!(gemini_local.has_secret);
        assert!(gemini_local.own_text.is_none());
        assert!(gemini_local.blocked.is_some());
        assert!(!gemini_local.blocked.as_deref().unwrap().contains(&fake_key));
        let opencode = local
            .iter()
            .find(|o| o.kind == HarnessKind::OpenCode)
            .unwrap();
        assert!(opencode.own_text.is_none());
        assert!(opencode.blocked.as_deref().unwrap().contains("symlink"));

        // Remote machine "laptop" is NOT hidden by hub-local unqualified keep!
        let remote = scan_for_machine(&home, &knowledge, &keep, Some("laptop"));
        let codex_remote = remote
            .iter()
            .find(|o| o.kind == HarnessKind::Codex)
            .unwrap();
        assert!(!codex_remote.kept);

        // Machine-qualified keep hides ONLY laptop.
        keep.items.insert(Keep::remote_key(
            KeepKind::Instruction,
            "laptop",
            "~/.codex/AGENTS.md",
        ));
        let remote_kept = scan_for_machine(&home, &knowledge, &keep, Some("laptop"));
        assert!(
            remote_kept
                .iter()
                .find(|o| o.kind == HarnessKind::Codex)
                .unwrap()
                .kept
        );
        let other_remote = scan_for_machine(&home, &knowledge, &keep, Some("workstation"));
        assert!(
            !other_remote
                .iter()
                .find(|o| o.kind == HarnessKind::Codex)
                .unwrap()
                .kept
        );
    }

    #[test]
    fn scans_t3_antigravity_profile_instructions_and_skips_global_symlinks() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let knowledge = tmp.path().join("knowledge");
        fs::create_dir_all(&knowledge).unwrap();
        fs::write(knowledge.join("AGENTS.md"), "# Global\n").unwrap();

        // T3-only Antigravity install (NO `~/.gemini/config` initially).
        let hash_a = "a".repeat(64);
        let hash_b = "b".repeat(64);
        let cfg_a = home
            .join(crate::harness::T3_ANTIGRAVITY_PROVIDERS_REL)
            .join(&hash_a)
            .join("config");
        let cfg_b = home
            .join(crate::harness::T3_ANTIGRAVITY_PROVIDERS_REL)
            .join(&hash_b)
            .join("config");
        fs::create_dir_all(&cfg_a).unwrap();
        fs::create_dir_all(&cfg_b).unwrap();

        // Profile A has its own user-authored AGENTS.md; profile B links to Global.
        fs::write(cfg_a.join("AGENTS.md"), "# Profile A rules\n").unwrap();
        symlink(knowledge.join("AGENTS.md"), cfg_b.join("AGENTS.md")).unwrap();

        let found = scan(&home, &knowledge, &Keep::default());
        assert_eq!(found.len(), 1, "{found:?}");
        assert_eq!(found[0].kind, HarnessKind::Antigravity);
        assert!(
            found[0]
                .shown
                .ends_with(&format!("{hash_a}/config/AGENTS.md")),
            "{}",
            found[0].shown
        );
        assert_eq!(found[0].own_text.as_deref(), Some("# Profile A rules\n"));

        // If profile B instead symlinks to `~/.gemini/config/AGENTS.md`, no duplicate entry.
        fs::create_dir_all(home.join(".gemini/config")).unwrap();
        fs::write(home.join(".gemini/config/AGENTS.md"), "# Standalone AG\n").unwrap();
        fs::remove_file(cfg_b.join("AGENTS.md")).unwrap();
        symlink(
            home.join(".gemini/config/AGENTS.md"),
            cfg_b.join("AGENTS.md"),
        )
        .unwrap();

        let found2 = scan(&home, &knowledge, &Keep::default());
        let ag_shown: Vec<&str> = found2
            .iter()
            .filter(|o| o.kind == HarnessKind::Antigravity)
            .map(|o| o.shown.as_str())
            .collect();
        assert_eq!(
            ag_shown,
            vec![
                "~/.gemini/config/AGENTS.md".to_owned(),
                format!("~/.t3/userdata/providers/antigravity/{hash_a}/config/AGENTS.md"),
            ]
        );
    }
}
