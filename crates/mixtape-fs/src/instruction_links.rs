//! Non-destructive local instruction bridge engine inside a project checkout.
//!
//! When a project keeps its instructions in one root filename (such as `CLAUDE.md`,
//! `CLAUDE.local.md`, `AGENTS.md`, or `GEMINI.md`) and the owner explicitly opts another
//! agent into reading it, Mixtape places a local git-excluded bridge in the project root:
//! - A relative symlink (`AGENTS.md -> CLAUDE.md`, `GEMINI.md -> AGENTS.md`, …), or
//! - A tiny Claude Code import file (`CLAUDE.md` with [`BRIDGE_MARKER`] + `@AGENTS.md`).
//!
//! Safety invariants:
//! 1. Refuse symlinks at `project_root`, `.git`, worktree `gitdir`/`commondir`, and
//!    `<git_common_dir>/info/exclude` (never run a `git` subprocess).
//! 2. Skip creating any bridge whose source file does not exist as a regular file in
//!    `project_root` (no dangling or chained symlinks).
//! 3. Never overwrite, modify, or delete any existing regular file that does not carry
//!    [`BRIDGE_MARKER`] with only a single `@<filename>` import line, any existing symlink
//!    that is not a Mixtape-managed bridge, or any git-tracked path.
//! 4. Record entries in a dedicated `# mixtape:instruction-bridges:start` ..
//!    `# mixtape:instruction-bridges:end` block of `<git_common_dir>/info/exclude` BEFORE
//!    creating any bridge, and remove stale entries ONLY AFTER removing the stale
//!    Mixtape-managed bridge files/symlinks. Never interfere with `project_links.rs`'s
//!    `# mixtape:begin` .. `# mixtape:end` block.
//! 5. Idempotent: when already in the requested state, write nothing.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io;
use std::path::{Component, Path, PathBuf};

use mixtape_core::catalog::placement::{InstructionBridgeKind, bridge_for_project_instruction};
use mixtape_core::kernel::HarnessKind;

use crate::atomic::write_atomic;
use crate::project_links::read_tracked_from;
use crate::safe_path::{check_no_symlinks_along, read_bounded_regular};

/// First-line marker comment identifying a Mixtape-managed Claude import bridge file.
pub const BRIDGE_MARKER: &str = "<!-- mixtape-instruction-bridge -->";

/// Dedicated opening line for Mixtape's instruction-bridge block in `<git_dir>/info/exclude`.
pub const BRIDGE_EXCLUDE_START: &str = "# mixtape:instruction-bridges:start";

/// Dedicated closing line for Mixtape's instruction-bridge block in `<git_dir>/info/exclude`.
pub const BRIDGE_EXCLUDE_END: &str = "# mixtape:instruction-bridges:end";

const MAX_GITDIR_FILE: u64 = 4096;
const MAX_EXCLUDE: u64 = 1024 * 1024;
const MAX_BRIDGE_FILE: u64 = 4096;

/// Outcome of [`sync_project_instruction_bridges`].
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct InstructionBridgeOutcome {
    /// Bridge filenames created (or updated in place when Mixtape-owned) in `project_root`.
    pub created: Vec<String>,
    /// Previously managed bridge filenames removed from `project_root`.
    pub removed: Vec<String>,
    /// Desired bridge filenames skipped because a non-Mixtape file/symlink or git-tracked
    /// path already occupies that filename.
    pub skipped_existing: Vec<String>,
    /// Desired bridge filenames already present and matching the requested bridge.
    pub unchanged: Vec<String>,
}

/// Failure when syncing local instruction bridges in a project checkout.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum InstructionBridgeError {
    /// Two desired bridges requested the same output filename with conflicting targets or kinds.
    #[error("Conflicting instruction bridges for {output_file}: {first} vs {second}.")]
    ConflictingDesired {
        output_file: String,
        first: String,
        second: String,
    },
    /// A desired bridge contained an invalid filename or self-referential target.
    #[error("{0}")]
    InvalidBridge(String),
    /// `project_root` is not a git repository or linked worktree.
    #[error("This project checkout doesn't have a git directory Mixtape can exclude in.")]
    NotGitRepo,
    /// A symlink was found along `project_root` or `.git/info/exclude`.
    #[error("{0}")]
    Symlink(String),
    /// An I/O, git-index, or exclude-file error prevented safely proceeding.
    #[error("{0}")]
    Io(String),
}

fn is_plain_root_filename(name: &str) -> bool {
    !name.is_empty()
        && name != "."
        && name != ".."
        && !name.contains(['/', '\\', '\0'])
        && !name.contains("..")
}

/// Renders the exact contents of a Mixtape-managed Claude import bridge file.
#[must_use]
pub fn render_claude_import_bridge(import_target: &str) -> String {
    format!("{BRIDGE_MARKER}\n@{import_target}\n")
}

/// Parses a Mixtape-managed Claude import bridge file and returns the imported root
/// filename if and only if `content` starts with [`BRIDGE_MARKER`] and has only a single
/// `@<filename>` import line (no user text, no extra imports, plain root filename).
#[must_use]
fn parse_mixtape_instruction_bridge_import(content: &str) -> Option<&str> {
    let mut lines = content.lines();
    let first = lines.next()?.trim_end_matches('\r');
    if first != BRIDGE_MARKER {
        return None;
    }
    let mut found: Option<&str> = None;
    for raw in lines {
        let line = raw.trim_end_matches('\r');
        if line.trim().is_empty() {
            continue;
        }
        if found.is_some() {
            return None;
        }
        let target = line.strip_prefix('@')?;
        if target.chars().any(char::is_whitespace) || !is_plain_root_filename(target) {
            return None;
        }
        found = Some(target);
    }
    found
}

/// Returns `true` if `content` is strictly a Mixtape-managed instruction bridge file:
/// starts with [`BRIDGE_MARKER`] on the first line and contains only a single `@<filename>`
/// import line pointing at a plain root filename.
#[must_use]
pub fn is_mixtape_instruction_bridge_content(content: &str) -> bool {
    parse_mixtape_instruction_bridge_import(content).is_some()
}

/// Returns whether `(link_name, target)` matches a bridge symlink that Mixtape could create
/// via [`bridge_for_project_instruction`].
fn is_known_bridge_symlink(link_name: &str, target: &Path) -> bool {
    let Some(target_str) = target.to_str() else {
        return false;
    };
    if target_str == link_name || !is_plain_root_filename(target_str) {
        return false;
    }
    HarnessKind::ALL.into_iter().any(|h| {
        matches!(
            bridge_for_project_instruction(target_str, h),
            Some(InstructionBridgeKind::Symlink {
                link_name: expected_link,
                ..
            }) if expected_link == link_name
        )
    })
}

fn describe_bridge(kind: &InstructionBridgeKind) -> String {
    match kind {
        InstructionBridgeKind::Symlink { link_name, target } => {
            format!("symlink {link_name} -> {target}")
        }
        InstructionBridgeKind::ClaudeImport {
            file_name,
            import_target,
        } => format!("import {file_name} -> @{import_target}"),
    }
}

fn validate_and_dedup_desired(
    desired: &[InstructionBridgeKind],
) -> Result<BTreeMap<String, InstructionBridgeKind>, InstructionBridgeError> {
    let mut map: BTreeMap<String, InstructionBridgeKind> = BTreeMap::new();
    for bridge in desired {
        let output = bridge.output_file();
        let source = bridge.source_file();
        if !is_plain_root_filename(output) {
            return Err(InstructionBridgeError::InvalidBridge(format!(
                "Invalid bridge output filename {output:?}."
            )));
        }
        if !is_plain_root_filename(source) {
            return Err(InstructionBridgeError::InvalidBridge(format!(
                "Invalid bridge source filename {source:?}."
            )));
        }
        if output == source {
            return Err(InstructionBridgeError::InvalidBridge(format!(
                "Bridge output {output:?} cannot point to itself."
            )));
        }
        if matches!(bridge, InstructionBridgeKind::ClaudeImport { .. })
            && source.chars().any(char::is_whitespace)
        {
            return Err(InstructionBridgeError::InvalidBridge(format!(
                "Claude import target {source:?} cannot contain whitespace."
            )));
        }
        if let Some(existing) = map.get(output) {
            if existing != bridge {
                return Err(InstructionBridgeError::ConflictingDesired {
                    output_file: output.to_owned(),
                    first: describe_bridge(existing),
                    second: describe_bridge(bridge),
                });
            }
        } else {
            map.insert(output.to_owned(), bridge.clone());
        }
    }
    Ok(map)
}

struct GitDirs {
    /// Per-worktree git directory (holds `index`). Equals `common_dir` in a normal repo.
    git_dir: PathBuf,
    /// Shared git common directory (holds `config` and `info/exclude`).
    common_dir: PathBuf,
}

fn ensure_real_dir_no_symlink(path: &Path, label: &str) -> Result<(), InstructionBridgeError> {
    match fs::symlink_metadata(path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Err(InstructionBridgeError::NotGitRepo),
        Err(e) => Err(InstructionBridgeError::Io(format!(
            "Can't inspect {label}: {e}."
        ))),
        Ok(m) if m.file_type().is_symlink() => Err(InstructionBridgeError::Symlink(format!(
            "{label} is a symlink; refusing to modify it."
        ))),
        Ok(m) if !m.is_dir() => Err(InstructionBridgeError::NotGitRepo),
        Ok(_) => Ok(()),
    }
}

fn resolve_dir_no_symlinks(
    base: &Path,
    raw: &Path,
    label: &str,
) -> Result<PathBuf, InstructionBridgeError> {
    ensure_real_dir_no_symlink(base, label)?;
    if raw.is_absolute() {
        if raw.components().any(|c| matches!(c, Component::ParentDir)) {
            return Err(InstructionBridgeError::Symlink(format!(
                "{label} contains parent traversal in an absolute path; refusing to follow it."
            )));
        }
        ensure_real_dir_no_symlink(raw, label)?;
        return Ok(raw.to_path_buf());
    }
    let mut cur = base.to_path_buf();
    for comp in raw.components() {
        match comp {
            Component::CurDir => {}
            Component::Normal(part) => {
                cur.push(part);
                ensure_real_dir_no_symlink(&cur, label)?;
            }
            Component::ParentDir => {
                ensure_real_dir_no_symlink(&cur, label)?;
                if !cur.pop() {
                    return Err(InstructionBridgeError::Io(format!(
                        "{label} escaped the filesystem root."
                    )));
                }
                ensure_real_dir_no_symlink(&cur, label)?;
            }
            Component::RootDir | Component::Prefix(_) => {
                return Err(InstructionBridgeError::Io(format!(
                    "{label} contains an unexpected path prefix."
                )));
            }
        }
    }
    ensure_real_dir_no_symlink(&cur, label)?;
    Ok(cur)
}

fn resolve_git_dirs(project_root: &Path) -> Result<GitDirs, InstructionBridgeError> {
    ensure_real_dir_no_symlink(project_root, "project_root")?;

    let dot_git = project_root.join(".git");
    let meta = match fs::symlink_metadata(&dot_git) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => {
            return Err(InstructionBridgeError::NotGitRepo);
        }
        Err(e) => {
            return Err(InstructionBridgeError::Io(format!(
                "Can't inspect .git: {e}."
            )));
        }
        Ok(m) => m,
    };

    if meta.file_type().is_symlink() {
        return Err(InstructionBridgeError::Symlink(
            ".git is a symlink; refusing to modify it.".to_owned(),
        ));
    }

    let (git_dir, common_dir) = if meta.is_dir() {
        (dot_git.clone(), dot_git)
    } else if meta.is_file() {
        let bytes = read_bounded_regular(&dot_git, MAX_GITDIR_FILE).map_err(|e| {
            if e.kind() == io::ErrorKind::InvalidInput {
                InstructionBridgeError::Symlink(format!("Can't safely read .git file: {e}."))
            } else {
                InstructionBridgeError::Io(format!("Can't read .git file: {e}."))
            }
        })?;
        let text = String::from_utf8(bytes).map_err(|_| InstructionBridgeError::NotGitRepo)?;
        let raw_gitdir = text
            .trim()
            .strip_prefix("gitdir:")
            .map(str::trim)
            .filter(|s| !s.is_empty() && !s.contains(['\n', '\r', '\0']))
            .ok_or(InstructionBridgeError::NotGitRepo)?;
        let git_dir = resolve_dir_no_symlinks(project_root, Path::new(raw_gitdir), "gitdir")?;

        let commondir_path = git_dir.join("commondir");
        let common_dir = match fs::symlink_metadata(&commondir_path) {
            Err(e) if e.kind() == io::ErrorKind::NotFound => git_dir.clone(),
            Err(e) => {
                return Err(InstructionBridgeError::Io(format!(
                    "Can't inspect git commondir: {e}."
                )));
            }
            Ok(cm) if cm.file_type().is_symlink() => {
                return Err(InstructionBridgeError::Symlink(
                    "git commondir is a symlink; refusing to follow it.".to_owned(),
                ));
            }
            Ok(cm) if !cm.is_file() => return Err(InstructionBridgeError::NotGitRepo),
            Ok(_) => {
                let cbytes =
                    read_bounded_regular(&commondir_path, MAX_GITDIR_FILE).map_err(|e| {
                        if e.kind() == io::ErrorKind::InvalidInput {
                            InstructionBridgeError::Symlink(format!(
                                "Can't safely read git commondir: {e}."
                            ))
                        } else {
                            InstructionBridgeError::Io(format!("Can't read git commondir: {e}."))
                        }
                    })?;
                let ctext =
                    String::from_utf8(cbytes).map_err(|_| InstructionBridgeError::NotGitRepo)?;
                let raw_common = ctext.trim();
                if raw_common.is_empty() || raw_common.contains(['\n', '\r', '\0']) {
                    return Err(InstructionBridgeError::NotGitRepo);
                }
                resolve_dir_no_symlinks(&git_dir, Path::new(raw_common), "commondir")?
            }
        };
        (git_dir, common_dir)
    } else {
        return Err(InstructionBridgeError::NotGitRepo);
    };

    let exclude_path = common_dir.join("info/exclude");
    check_no_symlinks_along(&common_dir, &exclude_path, false).map_err(|e| {
        if e.kind() == io::ErrorKind::InvalidInput {
            InstructionBridgeError::Symlink(format!("Refusing unsafe .git/info/exclude: {e}."))
        } else {
            InstructionBridgeError::Io(format!("Can't verify .git/info/exclude: {e}."))
        }
    })?;

    Ok(GitDirs {
        git_dir,
        common_dir,
    })
}

fn read_exclude_file(
    common_dir: &Path,
    exclude_path: &Path,
) -> Result<Option<String>, InstructionBridgeError> {
    let exists = check_no_symlinks_along(common_dir, exclude_path, false).map_err(|e| {
        if e.kind() == io::ErrorKind::InvalidInput {
            InstructionBridgeError::Symlink(format!("Refusing unsafe .git/info/exclude: {e}."))
        } else {
            InstructionBridgeError::Io(format!("Can't inspect .git/info/exclude: {e}."))
        }
    })?;
    if !exists {
        return Ok(None);
    }
    let bytes = read_bounded_regular(exclude_path, MAX_EXCLUDE).map_err(|e| {
        if e.kind() == io::ErrorKind::InvalidInput {
            InstructionBridgeError::Symlink(format!("Refusing unsafe .git/info/exclude: {e}."))
        } else {
            InstructionBridgeError::Io(format!("Can't read .git/info/exclude: {e}."))
        }
    })?;
    String::from_utf8(bytes).map(Some).map_err(|_| {
        InstructionBridgeError::Io(
            "Its .git/info/exclude isn't UTF-8 text, so Mixtape won't edit it.".to_owned(),
        )
    })
}

fn write_exclude_file(
    common_dir: &Path,
    exclude_path: &Path,
    content: &str,
) -> Result<(), InstructionBridgeError> {
    let info_dir = common_dir.join("info");
    check_no_symlinks_along(common_dir, &info_dir, true)
        .map_err(|e| InstructionBridgeError::Symlink(format!("Refusing unsafe .git/info: {e}.")))?;
    fs::create_dir_all(&info_dir)
        .map_err(|e| InstructionBridgeError::Io(format!("Can't create .git/info: {e}.")))?;
    check_no_symlinks_along(common_dir, exclude_path, false).map_err(|e| {
        InstructionBridgeError::Symlink(format!("Refusing unsafe .git/info/exclude: {e}."))
    })?;
    write_atomic(exclude_path, content.as_bytes(), None)
        .map_err(|e| InstructionBridgeError::Io(format!("Can't update .git/info/exclude: {e}.")))
}

/// Extracts plain root filenames listed inside Mixtape's dedicated instruction-bridge block
/// (`# mixtape:instruction-bridges:start` .. `# mixtape:instruction-bridges:end`).
fn listed_in_bridge_exclude(exclude: &str) -> BTreeSet<String> {
    let mut out = BTreeSet::new();
    let mut inside = false;
    for raw in exclude.lines() {
        let line = raw.trim_end();
        match line {
            BRIDGE_EXCLUDE_START => inside = true,
            BRIDGE_EXCLUDE_END => inside = false,
            l if inside => {
                if let Some(name) = l.strip_prefix('/')
                    && is_plain_root_filename(name)
                {
                    out.insert(name.to_owned());
                }
            }
            _ => {}
        }
    }
    out
}

/// Replaces (or inserts/removes) Mixtape's dedicated `# mixtape:instruction-bridges:start`
/// .. `# mixtape:instruction-bridges:end` block while preserving every other line verbatim
/// (including user rules and `project_links.rs`'s `# mixtape:begin` .. `# mixtape:end`).
fn render_bridge_exclude(current: &str, entries: &BTreeSet<String>) -> String {
    let lines: Vec<&str> = current.lines().collect();
    let owned_entries: Vec<String> = entries.iter().map(|name| format!("/{name}")).collect();
    let Some(begin) = lines
        .iter()
        .position(|l| l.trim_end() == BRIDGE_EXCLUDE_START)
    else {
        if owned_entries.is_empty() {
            return current.to_owned();
        }
        let mut out: Vec<&str> = lines;
        out.push(BRIDGE_EXCLUDE_START);
        out.extend(owned_entries.iter().map(String::as_str));
        out.push(BRIDGE_EXCLUDE_END);
        let mut text = out.join("\n");
        text.push('\n');
        return text;
    };

    let end = lines[begin..]
        .iter()
        .position(|l| l.trim_end() == BRIDGE_EXCLUDE_END)
        .map_or(lines.len(), |offset| begin + offset);
    let after = lines.get(end + 1..).unwrap_or_default();

    let mut out: Vec<&str> = lines[..begin].to_vec();
    if !owned_entries.is_empty() {
        out.push(BRIDGE_EXCLUDE_START);
        out.extend(owned_entries.iter().map(String::as_str));
        out.push(BRIDGE_EXCLUDE_END);
    }
    out.extend(after);
    if out.is_empty() {
        return String::new();
    }
    let mut text = out.join("\n");
    text.push('\n');
    text
}

fn source_is_regular_file(project_root: &Path, source_file: &str) -> bool {
    fs::symlink_metadata(project_root.join(source_file))
        .is_ok_and(|m| !m.file_type().is_symlink() && m.is_file())
}

fn read_mixtape_bridge_import_file(path: &Path) -> Option<String> {
    let bytes = read_bounded_regular(path, MAX_BRIDGE_FILE).ok()?;
    let text = String::from_utf8(bytes).ok()?;
    parse_mixtape_instruction_bridge_import(&text).map(str::to_owned)
}

enum PlannedWrite {
    Create(InstructionBridgeKind),
    Replace {
        was_symlink: bool,
        bridge: InstructionBridgeKind,
    },
}

struct BridgePlan {
    writes: BTreeMap<String, PlannedWrite>,
    active_names: BTreeSet<String>,
    outcome: InstructionBridgeOutcome,
}

fn plan_desired_bridges(
    project_root: &Path,
    deduped: &BTreeMap<String, InstructionBridgeKind>,
    tracked: &crate::project_links::Tracked,
    currently_excluded: &BTreeSet<String>,
) -> Result<BridgePlan, InstructionBridgeError> {
    let mut plan = BridgePlan {
        writes: BTreeMap::new(),
        active_names: BTreeSet::new(),
        outcome: InstructionBridgeOutcome::default(),
    };

    for (output_name, bridge) in deduped {
        // Invariant 2: skip creating a bridge unless its source exists as a regular file.
        if !source_is_regular_file(project_root, bridge.source_file()) {
            continue;
        }
        // Never touch a git-tracked path.
        if tracked.covers(output_name) {
            plan.outcome.skipped_existing.push(output_name.clone());
            continue;
        }

        let out_path = project_root.join(output_name);
        match fs::symlink_metadata(&out_path) {
            Err(e) if e.kind() == io::ErrorKind::NotFound => {
                plan.writes
                    .insert(output_name.clone(), PlannedWrite::Create(bridge.clone()));
                plan.active_names.insert(output_name.clone());
            }
            Err(e) => {
                return Err(InstructionBridgeError::Io(format!(
                    "Can't inspect {output_name}: {e}."
                )));
            }
            Ok(meta) if meta.file_type().is_symlink() => {
                let link_target = fs::read_link(&out_path).map_err(|e| {
                    InstructionBridgeError::Io(format!("Can't read symlink {output_name}: {e}."))
                })?;
                let mixtape_owned = currently_excluded.contains(output_name)
                    && is_known_bridge_symlink(output_name, &link_target);
                if !mixtape_owned {
                    plan.outcome.skipped_existing.push(output_name.clone());
                    continue;
                }
                match bridge {
                    InstructionBridgeKind::Symlink { target, .. }
                        if link_target == Path::new(target) =>
                    {
                        plan.outcome.unchanged.push(output_name.clone());
                        plan.active_names.insert(output_name.clone());
                    }
                    _ => {
                        plan.writes.insert(
                            output_name.clone(),
                            PlannedWrite::Replace {
                                was_symlink: true,
                                bridge: bridge.clone(),
                            },
                        );
                        plan.active_names.insert(output_name.clone());
                    }
                }
            }
            Ok(meta) if meta.is_file() => {
                let Some(existing_import) = read_mixtape_bridge_import_file(&out_path) else {
                    // User-owned regular file without BRIDGE_MARKER -> never touch!
                    plan.outcome.skipped_existing.push(output_name.clone());
                    continue;
                };
                match bridge {
                    InstructionBridgeKind::ClaudeImport { import_target, .. }
                        if existing_import == *import_target =>
                    {
                        plan.outcome.unchanged.push(output_name.clone());
                        plan.active_names.insert(output_name.clone());
                    }
                    _ => {
                        plan.writes.insert(
                            output_name.clone(),
                            PlannedWrite::Replace {
                                was_symlink: false,
                                bridge: bridge.clone(),
                            },
                        );
                        plan.active_names.insert(output_name.clone());
                    }
                }
            }
            Ok(_) => {
                // Directory or special file -> never touch!
                plan.outcome.skipped_existing.push(output_name.clone());
            }
        }
    }

    Ok(plan)
}

fn apply_planned_writes(
    project_root: &Path,
    writes: BTreeMap<String, PlannedWrite>,
    created: &mut Vec<String>,
) -> Result<(), InstructionBridgeError> {
    if !writes.is_empty() {
        ensure_real_dir_no_symlink(project_root, "project_root")?;
    }
    for (output_name, plan) in writes {
        let out_path = project_root.join(&output_name);
        let (replace_symlink, replace_file, bridge) = match plan {
            PlannedWrite::Create(b) => (false, false, b),
            PlannedWrite::Replace {
                was_symlink,
                bridge: b,
            } => (was_symlink, !was_symlink, b),
        };
        match bridge {
            InstructionBridgeKind::Symlink { target, .. } => {
                if replace_symlink || replace_file {
                    fs::remove_file(&out_path).map_err(|e| {
                        InstructionBridgeError::Io(format!(
                            "Can't replace bridge {output_name}: {e}."
                        ))
                    })?;
                }
                #[cfg(unix)]
                std::os::unix::fs::symlink(&target, &out_path).map_err(|e| {
                    InstructionBridgeError::Io(format!(
                        "Can't create symlink {output_name} -> {target}: {e}."
                    ))
                })?;
                #[cfg(not(unix))]
                return Err(InstructionBridgeError::Io(
                    "Instruction bridge symlinks require Unix symlink support.".to_owned(),
                ));
                created.push(output_name);
            }
            InstructionBridgeKind::ClaudeImport { import_target, .. } => {
                if replace_symlink {
                    fs::remove_file(&out_path).map_err(|e| {
                        InstructionBridgeError::Io(format!(
                            "Can't replace bridge symlink {output_name}: {e}."
                        ))
                    })?;
                }
                let content = render_claude_import_bridge(&import_target);
                write_atomic(&out_path, content.as_bytes(), None).map_err(|e| {
                    InstructionBridgeError::Io(format!(
                        "Can't write bridge file {output_name}: {e}."
                    ))
                })?;
                created.push(output_name);
            }
        }
    }
    Ok(())
}

fn remove_stale_bridges(
    project_root: &Path,
    tracked: &crate::project_links::Tracked,
    currently_excluded: &BTreeSet<String>,
    active_names: &BTreeSet<String>,
    final_excluded: &mut BTreeSet<String>,
    removed: &mut Vec<String>,
) -> Result<(), InstructionBridgeError> {
    for stale_name in currently_excluded.difference(active_names) {
        if tracked.covers(stale_name) {
            final_excluded.remove(stale_name);
            continue;
        }
        let stale_path = project_root.join(stale_name);
        match fs::symlink_metadata(&stale_path) {
            Err(e) if e.kind() == io::ErrorKind::NotFound => {
                final_excluded.remove(stale_name);
            }
            Err(e) => {
                return Err(InstructionBridgeError::Io(format!(
                    "Can't inspect stale bridge {stale_name}: {e}."
                )));
            }
            Ok(meta) if meta.file_type().is_symlink() => {
                let target = fs::read_link(&stale_path).map_err(|e| {
                    InstructionBridgeError::Io(format!(
                        "Can't read stale bridge symlink {stale_name}: {e}."
                    ))
                })?;
                if is_known_bridge_symlink(stale_name, &target) {
                    fs::remove_file(&stale_path).map_err(|e| {
                        InstructionBridgeError::Io(format!(
                            "Can't remove stale bridge symlink {stale_name}: {e}."
                        ))
                    })?;
                    removed.push(stale_name.clone());
                }
                final_excluded.remove(stale_name);
            }
            Ok(meta) if meta.is_file() => {
                if read_mixtape_bridge_import_file(&stale_path).is_some() {
                    fs::remove_file(&stale_path).map_err(|e| {
                        InstructionBridgeError::Io(format!(
                            "Can't remove stale bridge file {stale_name}: {e}."
                        ))
                    })?;
                    removed.push(stale_name.clone());
                }
                final_excluded.remove(stale_name);
            }
            Ok(_) => {
                final_excluded.remove(stale_name);
            }
        }
    }
    Ok(())
}

/// Synchronizes Mixtape-managed local instruction bridges in `project_root` to match
/// `desired`, keeping every bridge hidden from `git status` via a dedicated block in
/// `<git_common_dir>/info/exclude` without ever overwriting or deleting user-owned files.
///
/// # Errors
/// Returns [`InstructionBridgeError`] if `desired` has invalid filenames or conflicting
/// entries for the same output filename, `project_root` is not a git repo/worktree, a
/// symlink is encountered along `project_root` or `.git/info/exclude`, or a required I/O
/// operation fails.
pub fn sync_project_instruction_bridges(
    project_root: &Path,
    desired: &[InstructionBridgeKind],
) -> Result<InstructionBridgeOutcome, InstructionBridgeError> {
    // Phase 1: Pure validation & deduplication before touching the filesystem.
    let deduped = validate_and_dedup_desired(desired)?;

    // Phase 2: Resolve git dirs safely and inspect git index + exclude file.
    let git_dirs = resolve_git_dirs(project_root)?;
    let tracked = read_tracked_from(&git_dirs.git_dir, &git_dirs.common_dir)
        .map_err(InstructionBridgeError::Io)?;
    let exclude_path = git_dirs.common_dir.join("info/exclude");
    let current_exclude = read_exclude_file(&git_dirs.common_dir, &exclude_path)?;
    let mut latest_exclude_text = current_exclude.clone().unwrap_or_default();
    let currently_excluded = listed_in_bridge_exclude(&latest_exclude_text);

    // Phase 3: Plan desired bridges without modifying anything yet.
    let BridgePlan {
        writes,
        active_names,
        mut outcome,
    } = plan_desired_bridges(project_root, &deduped, &tracked, &currently_excluded)?;

    // Phase 4 (Invariant 4): Add new exclude entries BEFORE creating any bridge.
    let pre_exclude: BTreeSet<String> = currently_excluded.union(&active_names).cloned().collect();
    if !pre_exclude.is_empty() {
        let next_pre = render_bridge_exclude(&latest_exclude_text, &pre_exclude);
        if current_exclude.is_none() || next_pre != latest_exclude_text {
            write_exclude_file(&git_dirs.common_dir, &exclude_path, &next_pre)?;
            latest_exclude_text = next_pre;
        }
    }

    // Phase 5: Create or replace desired Mixtape-owned bridges.
    apply_planned_writes(project_root, writes, &mut outcome.created)?;

    // Phase 6 (Invariant 5): Remove stale Mixtape-managed bridges listed in our exclude
    // block that are no longer active, re-verifying ownership on disk before deletion.
    let mut final_excluded = pre_exclude;
    remove_stale_bridges(
        project_root,
        &tracked,
        &currently_excluded,
        &active_names,
        &mut final_excluded,
        &mut outcome.removed,
    )?;

    // Phase 7 (Invariant 4): Remove stale exclude entries ONLY AFTER removing stale files.
    let next_final = render_bridge_exclude(&latest_exclude_text, &final_excluded);
    if next_final != latest_exclude_text {
        write_exclude_file(&git_dirs.common_dir, &exclude_path, &next_final)?;
    }

    Ok(outcome)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::project_links::{
        LinkOutcome, UnlinkOutcome, link_project_skill_for_claude, unlink_project_skill_for_claude,
    };
    use crate::test_util::git;
    use mixtape_core::catalog::placement::{
        ClaudeAgentsMd, Placements, bridge_for_project_instruction,
    };
    use mixtape_harness::instructions::{EXCLUDE_BEGIN, EXCLUDE_END};
    use mixtape_harness::readers::{Access, FileFacts, Present, project_access};

    fn init_repo(dir: &Path, files: &[(&str, &str)]) {
        fs::create_dir_all(dir).unwrap();
        git(dir, &["init", "-q", "-b", "main"]);
        for (rel, body) in files {
            let p = dir.join(rel);
            if let Some(parent) = p.parent() {
                fs::create_dir_all(parent).unwrap();
            }
            fs::write(p, body).unwrap();
        }
        git(dir, &["add", "-A"]);
        git(dir, &["commit", "-q", "-m", "init"]);
    }

    fn symlink_bridge(link_name: &'static str, target: &str) -> InstructionBridgeKind {
        InstructionBridgeKind::Symlink {
            link_name,
            target: target.to_owned(),
        }
    }

    fn import_bridge(file_name: &'static str, import_target: &str) -> InstructionBridgeKind {
        InstructionBridgeKind::ClaudeImport {
            file_name,
            import_target: import_target.to_owned(),
        }
    }

    #[test]
    fn placements_instruction_settings_toml_roundtrip_and_empty_omission() {
        let mut p = Placements::default();
        assert_eq!(toml::to_string_pretty(&p).unwrap(), "");

        p.instructions.claude_reads_agents_md = Some(ClaudeAgentsMd::Alongside);
        assert!(p.set_instruction_global_off(HarnessKind::Codex, true));
        assert!(p.set_project_instruction_bridge("mixtape", "CLAUDE.md", HarnessKind::Codex, true));
        assert!(p.set_project_instruction_off("mixtape", "CLAUDE.md", HarnessKind::OpenCode, true));

        let rendered = toml::to_string_pretty(&p).unwrap();
        assert!(rendered.contains("[instructions]"), "{rendered}");
        assert!(
            rendered.contains("claude-reads-agents-md = \"alongside\""),
            "{rendered}"
        );
        assert!(rendered.contains("global-off = [\"codex\"]"), "{rendered}");
        assert!(
            rendered.contains("[instructions.project.mixtape.\"CLAUDE.md\"]"),
            "{rendered}"
        );
        let parsed: Placements = toml::from_str(&rendered).unwrap();
        assert_eq!(parsed, p);

        // Clearing all instruction overrides omits [instructions] completely.
        p.instructions.claude_reads_agents_md = None;
        assert!(p.set_instruction_global_off(HarnessKind::Codex, false));
        assert!(p.set_project_instruction_bridge(
            "mixtape",
            "CLAUDE.md",
            HarnessKind::Codex,
            false
        ));
        assert!(p.set_project_instruction_off(
            "mixtape",
            "CLAUDE.md",
            HarnessKind::OpenCode,
            false
        ));
        assert_eq!(toml::to_string_pretty(&p).unwrap(), "");
    }

    #[test]
    fn bridge_for_project_instruction_matches_harness_readers_truth_table() {
        for source in ["CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "GEMINI.md"] {
            for harness in HarnessKind::agents() {
                let mut present = Present::new();
                present.insert(source.to_owned(), FileFacts::default());
                let before = project_access(harness, source, &present, ClaudeAgentsMd::Never);
                let bridge = bridge_for_project_instruction(source, harness);
                if before == Access::Direct {
                    assert_eq!(
                        bridge, None,
                        "{harness} already reads {source} directly and must not bridge"
                    );
                } else {
                    let b = bridge.unwrap_or_else(|| {
                        panic!("{harness} does not directly read {source} ({before:?}), expected bridge")
                    });
                    let mut after = present.clone();
                    match &b {
                        InstructionBridgeKind::Symlink { link_name, target } => {
                            after.insert(
                                (*link_name).to_owned(),
                                FileFacts {
                                    links_to: Some(target.clone()),
                                    ..FileFacts::default()
                                },
                            );
                        }
                        InstructionBridgeKind::ClaudeImport {
                            file_name,
                            import_target,
                        } => {
                            after.insert(
                                (*file_name).to_owned(),
                                FileFacts {
                                    imports: BTreeSet::from([import_target.clone()]),
                                    ..FileFacts::default()
                                },
                            );
                        }
                    }
                    let access = project_access(harness, source, &after, ClaudeAgentsMd::Never);
                    assert!(
                        access.reads(),
                        "bridge {b:?} did not give {harness} access to {source}: {access:?}"
                    );
                }
            }
        }
    }

    #[test]
    fn recognizes_strict_bridge_content_and_rejects_user_edits() {
        assert!(is_mixtape_instruction_bridge_content(
            "<!-- mixtape-instruction-bridge -->\n@AGENTS.md\n"
        ));
        assert!(is_mixtape_instruction_bridge_content(
            "<!-- mixtape-instruction-bridge -->\r\n@GEMINI.md\r\n"
        ));
        assert!(is_mixtape_instruction_bridge_content(
            "<!-- mixtape-instruction-bridge -->\n@CLAUDE.local.md"
        ));
        for non_bridge in [
            "",
            "<!-- mixtape-instruction-bridge -->\n",
            "@AGENTS.md\n",
            "# User header\n<!-- mixtape-instruction-bridge -->\n@AGENTS.md\n",
            "<!-- mixtape-instruction-bridge -->\n@AGENTS.md\nExtra user rule\n",
            "<!-- mixtape-instruction-bridge -->\n@AGENTS.md\n@GEMINI.md\n",
            "<!-- mixtape-instruction-bridge -->\n@../escape.md\n",
            "<!-- mixtape-instruction-bridge -->\n@sub/AGENTS.md\n",
            "<!-- mixtape-instruction-bridge -->\n@AGENTS.md extra\n",
            "<!-- mixtape-instruction-bridge -->\nAGENTS.md\n",
        ] {
            assert!(
                !is_mixtape_instruction_bridge_content(non_bridge),
                "unexpectedly accepted {non_bridge:?}"
            );
        }
    }

    #[test]
    fn claude_md_to_agents_and_gemini_symlinks_create_dedup_idempotent_and_remove() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("repo");
        init_repo(&proj, &[("CLAUDE.md", "# Project rules\n")]);

        // Two agents (Codex + Antigravity) both request AGENTS.md -> CLAUDE.md, plus Gemini -> GEMINI.md.
        let desired = vec![
            bridge_for_project_instruction("CLAUDE.md", HarnessKind::Codex).unwrap(),
            bridge_for_project_instruction("CLAUDE.md", HarnessKind::Antigravity).unwrap(),
            bridge_for_project_instruction("CLAUDE.md", HarnessKind::Gemini).unwrap(),
        ];

        let out = sync_project_instruction_bridges(&proj, &desired).unwrap();
        assert_eq!(
            out,
            InstructionBridgeOutcome {
                created: vec!["AGENTS.md".into(), "GEMINI.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );

        assert_eq!(
            fs::read_link(proj.join("AGENTS.md")).unwrap(),
            PathBuf::from("CLAUDE.md")
        );
        assert_eq!(
            fs::read_link(proj.join("GEMINI.md")).unwrap(),
            PathBuf::from("CLAUDE.md")
        );
        let exclude = fs::read_to_string(proj.join(".git/info/exclude")).unwrap();
        assert!(
            exclude.contains(&format!(
                "{BRIDGE_EXCLUDE_START}\n/AGENTS.md\n/GEMINI.md\n{BRIDGE_EXCLUDE_END}"
            )),
            "{exclude}"
        );
        assert_eq!(git(&proj, &["status", "--porcelain"]), "");

        // Re-running with the same desired set is idempotent and writes nothing.
        let mtime = fs::metadata(proj.join(".git/info/exclude"))
            .unwrap()
            .modified()
            .unwrap();
        let out2 = sync_project_instruction_bridges(&proj, &desired).unwrap();
        assert_eq!(
            out2,
            InstructionBridgeOutcome {
                unchanged: vec!["AGENTS.md".into(), "GEMINI.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );
        assert_eq!(
            fs::metadata(proj.join(".git/info/exclude"))
                .unwrap()
                .modified()
                .unwrap(),
            mtime
        );

        // Toggle off GEMINI.md only; AGENTS.md stays.
        let only_agents = vec![symlink_bridge("AGENTS.md", "CLAUDE.md")];
        let out3 = sync_project_instruction_bridges(&proj, &only_agents).unwrap();
        assert_eq!(
            out3,
            InstructionBridgeOutcome {
                removed: vec!["GEMINI.md".into()],
                unchanged: vec!["AGENTS.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );
        assert!(fs::symlink_metadata(proj.join("GEMINI.md")).is_err());
        assert!(fs::symlink_metadata(proj.join("AGENTS.md")).is_ok());

        // Toggle off all bridges; symlink and exclude block are cleanly removed.
        let out4 = sync_project_instruction_bridges(&proj, &[]).unwrap();
        assert_eq!(out4.removed, vec!["AGENTS.md"]);
        assert!(fs::symlink_metadata(proj.join("AGENTS.md")).is_err());
        let exclude_after = fs::read_to_string(proj.join(".git/info/exclude")).unwrap();
        assert!(!exclude_after.contains(BRIDGE_EXCLUDE_START));
        assert!(!exclude_after.contains("/AGENTS.md"));
        assert_eq!(git(&proj, &["status", "--porcelain"]), "");
    }

    #[test]
    fn agents_md_to_claude_import_creates_and_removes_cleanly() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("repo");
        init_repo(&proj, &[("AGENTS.md", "# Shared rules\n")]);

        let desired =
            vec![bridge_for_project_instruction("AGENTS.md", HarnessKind::ClaudeCode).unwrap()];
        let out = sync_project_instruction_bridges(&proj, &desired).unwrap();
        assert_eq!(out.created, vec!["CLAUDE.md"]);
        let claude = fs::read_to_string(proj.join("CLAUDE.md")).unwrap();
        assert_eq!(claude, format!("{BRIDGE_MARKER}\n@AGENTS.md\n"));
        assert!(is_mixtape_instruction_bridge_content(&claude));
        assert_eq!(git(&proj, &["status", "--porcelain"]), "");

        // Idempotent second pass.
        let out2 = sync_project_instruction_bridges(&proj, &desired).unwrap();
        assert_eq!(
            out2,
            InstructionBridgeOutcome {
                unchanged: vec!["CLAUDE.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );

        // Toggle off removes CLAUDE.md and cleans exclude block.
        let out3 = sync_project_instruction_bridges(&proj, &[]).unwrap();
        assert_eq!(out3.removed, vec!["CLAUDE.md"]);
        assert!(fs::symlink_metadata(proj.join("CLAUDE.md")).is_err());
        assert_eq!(git(&proj, &["status", "--porcelain"]), "");
    }

    #[test]
    fn never_overwrites_or_deletes_preexisting_user_files_or_foreign_symlinks() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("repo");
        init_repo(
            &proj,
            &[
                ("CLAUDE.md", "# User Claude\n"),
                ("AGENTS.md", "# User Agents\n"),
            ],
        );

        // Create a foreign untracked symlink at GEMINI.md.
        std::os::unix::fs::symlink("/somewhere/custom-gemini.md", proj.join("GEMINI.md")).unwrap();

        let desired = vec![
            symlink_bridge("AGENTS.md", "CLAUDE.md"),
            import_bridge("CLAUDE.md", "AGENTS.md"),
            symlink_bridge("GEMINI.md", "CLAUDE.md"),
        ];
        let out = sync_project_instruction_bridges(&proj, &desired).unwrap();
        assert_eq!(
            out,
            InstructionBridgeOutcome {
                skipped_existing: vec!["AGENTS.md".into(), "CLAUDE.md".into(), "GEMINI.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );

        // Original files and foreign symlink are untouched.
        assert_eq!(
            fs::read_to_string(proj.join("CLAUDE.md")).unwrap(),
            "# User Claude\n"
        );
        assert_eq!(
            fs::read_to_string(proj.join("AGENTS.md")).unwrap(),
            "# User Agents\n"
        );
        assert_eq!(
            fs::read_link(proj.join("GEMINI.md")).unwrap(),
            PathBuf::from("/somewhere/custom-gemini.md")
        );

        // Even if an exclude block already listed them, toggling off NEVER deletes user files
        // or foreign symlinks.
        let exclude_path = proj.join(".git/info/exclude");
        fs::create_dir_all(exclude_path.parent().unwrap()).unwrap();
        fs::write(
            &exclude_path,
            format!(
                "{BRIDGE_EXCLUDE_START}\n/AGENTS.md\n/CLAUDE.md\n/GEMINI.md\n{BRIDGE_EXCLUDE_END}\n"
            ),
        )
        .unwrap();

        let out_off = sync_project_instruction_bridges(&proj, &[]).unwrap();
        assert_eq!(out_off, InstructionBridgeOutcome::default());
        assert_eq!(
            fs::read_to_string(proj.join("CLAUDE.md")).unwrap(),
            "# User Claude\n"
        );
        assert_eq!(
            fs::read_to_string(proj.join("AGENTS.md")).unwrap(),
            "# User Agents\n"
        );
        assert_eq!(
            fs::read_link(proj.join("GEMINI.md")).unwrap(),
            PathBuf::from("/somewhere/custom-gemini.md")
        );

        // Also test an untracked user file (not git-tracked) and a user-edited bridge file.
        let proj2 = tmp.path().join("repo2");
        init_repo(&proj2, &[("AGENTS.md", "# Shared\n")]);
        fs::write(proj2.join("CLAUDE.md"), "# Untracked personal notes\n").unwrap();
        let out_u =
            sync_project_instruction_bridges(&proj2, &[import_bridge("CLAUDE.md", "AGENTS.md")])
                .unwrap();
        assert_eq!(out_u.skipped_existing, vec!["CLAUDE.md"]);
        assert_eq!(
            fs::read_to_string(proj2.join("CLAUDE.md")).unwrap(),
            "# Untracked personal notes\n"
        );

        // If user edits a Mixtape-created bridge to add their own rules, toggling off keeps it!
        let proj3 = tmp.path().join("repo3");
        init_repo(&proj3, &[("AGENTS.md", "# Shared\n")]);
        sync_project_instruction_bridges(&proj3, &[import_bridge("CLAUDE.md", "AGENTS.md")])
            .unwrap();
        fs::write(
            proj3.join("CLAUDE.md"),
            format!("{BRIDGE_MARKER}\n@AGENTS.md\n# My extra rule\n"),
        )
        .unwrap();
        let out_edited = sync_project_instruction_bridges(&proj3, &[]).unwrap();
        assert_eq!(out_edited, InstructionBridgeOutcome::default());
        assert_eq!(
            fs::read_to_string(proj3.join("CLAUDE.md")).unwrap(),
            format!("{BRIDGE_MARKER}\n@AGENTS.md\n# My extra rule\n")
        );
    }

    #[test]
    fn coexists_with_project_links_skill_exclude_block() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("repo");
        init_repo(
            &proj,
            &[
                ("CLAUDE.md", "# Rules\n"),
                (
                    ".agents/skills/labels/SKILL.md",
                    "---\nname: labels\ndescription: Test\n---\n",
                ),
            ],
        );
        let exclude = proj.join(".git/info/exclude");
        fs::create_dir_all(exclude.parent().unwrap()).unwrap();
        fs::write(&exclude, "# user comment\n*.local\n").unwrap();

        // Add skill symlink (project_links) AND instruction bridge (instruction_links).
        assert_eq!(
            link_project_skill_for_claude(&proj, "labels").unwrap(),
            LinkOutcome::Linked
        );
        let out =
            sync_project_instruction_bridges(&proj, &[symlink_bridge("AGENTS.md", "CLAUDE.md")])
                .unwrap();
        assert_eq!(out.created, vec!["AGENTS.md"]);

        let text = fs::read_to_string(&exclude).unwrap();
        assert!(text.contains("# user comment\n*.local\n"), "{text}");
        assert!(
            text.contains(&format!(
                "{EXCLUDE_BEGIN}\n/.claude/skills/labels\n{EXCLUDE_END}"
            )),
            "{text}"
        );
        assert!(
            text.contains(&format!(
                "{BRIDGE_EXCLUDE_START}\n/AGENTS.md\n{BRIDGE_EXCLUDE_END}"
            )),
            "{text}"
        );
        assert_eq!(git(&proj, &["status", "--porcelain"]), "");

        // Removing the instruction bridge preserves project_links' skill exclude block.
        let out2 = sync_project_instruction_bridges(&proj, &[]).unwrap();
        assert_eq!(out2.removed, vec!["AGENTS.md"]);
        let text2 = fs::read_to_string(&exclude).unwrap();
        assert!(text2.contains("# user comment\n*.local\n"), "{text2}");
        assert!(
            text2.contains(&format!(
                "{EXCLUDE_BEGIN}\n/.claude/skills/labels\n{EXCLUDE_END}"
            )),
            "{text2}"
        );
        assert!(!text2.contains(BRIDGE_EXCLUDE_START), "{text2}");

        // Re-add instruction bridge, then unlink skill -> instruction bridge block stays intact!
        sync_project_instruction_bridges(&proj, &[symlink_bridge("AGENTS.md", "CLAUDE.md")])
            .unwrap();
        assert_eq!(
            unlink_project_skill_for_claude(&proj, "labels").unwrap(),
            UnlinkOutcome::Unlinked
        );
        let text3 = fs::read_to_string(&exclude).unwrap();
        assert!(text3.contains("# user comment\n*.local\n"), "{text3}");
        assert!(!text3.contains(EXCLUDE_BEGIN), "{text3}");
        assert!(
            text3.contains(&format!(
                "{BRIDGE_EXCLUDE_START}\n/AGENTS.md\n{BRIDGE_EXCLUDE_END}"
            )),
            "{text3}"
        );
        assert_eq!(git(&proj, &["status", "--porcelain"]), "");
    }

    #[test]
    fn works_in_linked_git_worktree() {
        let tmp = tempfile::tempdir().unwrap();
        let main = tmp.path().join("main");
        let wt = tmp.path().join("wt");
        init_repo(&main, &[("CLAUDE.md", "# Rules\n")]);
        git(
            &main,
            &[
                "worktree",
                "add",
                "-q",
                "-b",
                "wt-branch",
                wt.to_str().unwrap(),
            ],
        );
        assert!(fs::symlink_metadata(wt.join(".git")).unwrap().is_file());

        let desired = vec![symlink_bridge("AGENTS.md", "CLAUDE.md")];
        let out = sync_project_instruction_bridges(&wt, &desired).unwrap();
        assert_eq!(out.created, vec!["AGENTS.md"]);
        assert_eq!(
            fs::read_link(wt.join("AGENTS.md")).unwrap(),
            PathBuf::from("CLAUDE.md")
        );
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");

        let common_exclude = fs::read_to_string(main.join(".git/info/exclude")).unwrap();
        assert!(common_exclude.contains("/AGENTS.md"), "{common_exclude}");

        let out_off = sync_project_instruction_bridges(&wt, &[]).unwrap();
        assert_eq!(out_off.removed, vec!["AGENTS.md"]);
        assert!(fs::symlink_metadata(wt.join("AGENTS.md")).is_err());
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");
    }

    #[test]
    fn handles_non_git_missing_target_conflicts_and_symlink_escapes() {
        let tmp = tempfile::tempdir().unwrap();

        // 1. Non-git directory.
        let plain = tmp.path().join("plain");
        fs::create_dir_all(&plain).unwrap();
        fs::write(plain.join("CLAUDE.md"), "# Hi\n").unwrap();
        assert_eq!(
            sync_project_instruction_bridges(&plain, &[symlink_bridge("AGENTS.md", "CLAUDE.md")]),
            Err(InstructionBridgeError::NotGitRepo)
        );

        // 2. Missing target source file (and symlink source file): skipped cleanly, no dangling symlink.
        let repo = tmp.path().join("repo");
        init_repo(&repo, &[("README.md", "# Readme\n")]);
        let out_missing =
            sync_project_instruction_bridges(&repo, &[symlink_bridge("AGENTS.md", "CLAUDE.md")])
                .unwrap();
        assert_eq!(out_missing, InstructionBridgeOutcome::default());
        assert!(fs::symlink_metadata(repo.join("AGENTS.md")).is_err());

        std::os::unix::fs::symlink("README.md", repo.join("CLAUDE.md")).unwrap();
        let out_sym_src =
            sync_project_instruction_bridges(&repo, &[symlink_bridge("AGENTS.md", "CLAUDE.md")])
                .unwrap();
        assert_eq!(out_sym_src, InstructionBridgeOutcome::default());
        assert!(fs::symlink_metadata(repo.join("AGENTS.md")).is_err());
        fs::remove_file(repo.join("CLAUDE.md")).unwrap();

        // 3. Conflicting desired targets for the same output filename fail before touching disk.
        fs::write(repo.join("CLAUDE.md"), "# Claude\n").unwrap();
        fs::write(repo.join("GEMINI.md"), "# Gemini\n").unwrap();
        let conflict = sync_project_instruction_bridges(
            &repo,
            &[
                symlink_bridge("AGENTS.md", "CLAUDE.md"),
                symlink_bridge("AGENTS.md", "GEMINI.md"),
            ],
        );
        assert!(matches!(
            conflict,
            Err(InstructionBridgeError::ConflictingDesired { .. })
        ));
        assert!(fs::symlink_metadata(repo.join("AGENTS.md")).is_err());

        // 4. Invalid / traversal filenames rejected before touching disk.
        assert!(matches!(
            sync_project_instruction_bridges(&repo, &[symlink_bridge("AGENTS.md", "../escape.md")]),
            Err(InstructionBridgeError::InvalidBridge(_))
        ));
        assert!(matches!(
            sync_project_instruction_bridges(&repo, &[symlink_bridge("AGENTS.md", "AGENTS.md")]),
            Err(InstructionBridgeError::InvalidBridge(_))
        ));

        // 5. Symlink at project_root refused.
        let link_root = tmp.path().join("link_repo");
        std::os::unix::fs::symlink(&repo, &link_root).unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(
                &link_root,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::Symlink(_))
        ));

        // 6. Symlink at .git refused.
        let sym_git_repo = tmp.path().join("sym_git_repo");
        fs::create_dir_all(&sym_git_repo).unwrap();
        fs::write(sym_git_repo.join("CLAUDE.md"), "# Hi\n").unwrap();
        std::os::unix::fs::symlink(repo.join(".git"), sym_git_repo.join(".git")).unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(
                &sym_git_repo,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::Symlink(_))
        ));

        // 7. Symlink at .git/info/exclude refused.
        let sym_excl_repo = tmp.path().join("sym_excl_repo");
        init_repo(&sym_excl_repo, &[("CLAUDE.md", "# Hi\n")]);
        let outside = tmp.path().join("outside_exclude");
        fs::write(&outside, "# secret\n").unwrap();
        let excl = sym_excl_repo.join(".git/info/exclude");
        let _ = fs::remove_file(&excl);
        fs::create_dir_all(excl.parent().unwrap()).unwrap();
        std::os::unix::fs::symlink(&outside, &excl).unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(
                &sym_excl_repo,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::Symlink(_))
        ));
        assert_eq!(fs::read_to_string(&outside).unwrap(), "# secret\n");

        // 8. Worktree .git pointing to a symlink dir refused.
        let sym_wt = tmp.path().join("sym_wt");
        fs::create_dir_all(&sym_wt).unwrap();
        fs::write(sym_wt.join("CLAUDE.md"), "# Hi\n").unwrap();
        let link_gitdir = tmp.path().join("link_gitdir");
        std::os::unix::fs::symlink(repo.join(".git"), &link_gitdir).unwrap();
        fs::write(
            sym_wt.join(".git"),
            format!("gitdir: {}\n", link_gitdir.display()),
        )
        .unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(&sym_wt, &[symlink_bridge("AGENTS.md", "CLAUDE.md")]),
            Err(InstructionBridgeError::Symlink(_))
        ));
    }
}
