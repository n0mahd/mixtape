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
use std::io::{self, Write as _};
use std::path::{Component, Path, PathBuf};

use mixtape_core::catalog::placement::{InstructionBridgeKind, bridge_for_project_instruction};
use mixtape_core::kernel::HarnessKind;

use crate::atomic::{temp_beside, write_atomic};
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
        && !name.chars().any(char::is_control)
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
#[must_use]
pub fn is_known_bridge_symlink(link_name: &str, target: &Path) -> bool {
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

fn ensure_real_file_no_symlink(path: &Path, label: &str) -> Result<(), InstructionBridgeError> {
    match fs::symlink_metadata(path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Err(InstructionBridgeError::NotGitRepo),
        Err(e) => Err(InstructionBridgeError::Io(format!(
            "Can't inspect {label}: {e}."
        ))),
        Ok(m) if m.file_type().is_symlink() => Err(InstructionBridgeError::Symlink(format!(
            "{label} is a symlink; refusing to follow it."
        ))),
        Ok(m) if !m.is_file() => Err(InstructionBridgeError::NotGitRepo),
        Ok(_) => Ok(()),
    }
}

fn clean_absolute_base(base: &Path) -> Result<PathBuf, InstructionBridgeError> {
    let raw_abs = if base.is_absolute() {
        base.to_path_buf()
    } else {
        std::env::current_dir()
            .map_err(|e| {
                InstructionBridgeError::Io(format!("Can't determine current directory: {e}."))
            })?
            .join(base)
    };
    let mut out = PathBuf::new();
    for comp in raw_abs.components() {
        match comp {
            Component::CurDir => {}
            Component::ParentDir => {
                if !out.pop() {
                    return Err(InstructionBridgeError::Io(
                        "Base path escaped the filesystem root.".to_owned(),
                    ));
                }
            }
            Component::RootDir | Component::Prefix(_) | Component::Normal(_) => {
                out.push(comp);
            }
        }
    }
    Ok(out)
}

fn resolve_dir_no_symlinks(
    base: &Path,
    raw: &Path,
    label: &str,
) -> Result<PathBuf, InstructionBridgeError> {
    ensure_real_dir_no_symlink(base, label)?;
    let base_abs = clean_absolute_base(base)?;
    ensure_real_dir_no_symlink(&base_abs, label)?;
    if raw.is_absolute() {
        let mut raw_comps = Vec::new();
        for comp in raw.components() {
            match comp {
                Component::CurDir => {}
                Component::ParentDir => {
                    return Err(InstructionBridgeError::Symlink(format!(
                        "{label} contains parent traversal in an absolute path; refusing to follow it."
                    )));
                }
                Component::RootDir | Component::Prefix(_) | Component::Normal(_) => {
                    raw_comps.push(comp);
                }
            }
        }
        // Walk every component below the longest common prefix with `base_abs` so
        // intermediate symlinks in `raw` are always rejected while preserving OS-level
        // ancestor symlinks shared with `base_abs` (such as macOS `/var -> /private/var`).
        let base_comps: Vec<Component<'_>> = base_abs.components().collect();
        let common_len = base_comps
            .iter()
            .zip(raw_comps.iter())
            .take_while(|(a, b)| a == b)
            .count();

        let mut cur = PathBuf::new();
        for comp in &raw_comps[..common_len] {
            cur.push(comp);
        }
        for comp in &raw_comps[common_len..] {
            cur.push(comp);
            if matches!(comp, Component::Normal(_)) {
                ensure_real_dir_no_symlink(&cur, label)?;
            }
        }
        ensure_real_dir_no_symlink(&cur, label)?;
        return Ok(cur);
    }
    let mut cur = base_abs;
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

fn has_linked_worktrees(git_dirs: &GitDirs) -> bool {
    if git_dirs.git_dir != git_dirs.common_dir {
        return true;
    }
    let worktrees_dir = git_dirs.common_dir.join("worktrees");
    match fs::symlink_metadata(&worktrees_dir) {
        Ok(m) if !m.file_type().is_symlink() && m.is_dir() => {
            fs::read_dir(&worktrees_dir).map_or(true, |mut it| it.next().is_some())
        }
        Err(e) if e.kind() == io::ErrorKind::NotFound => false,
        Ok(_) | Err(_) => true,
    }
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

    // Verify both `git_dir` and `common_dir` are real git directories (valid for normal
    // repos, unborn repos, linked worktrees, and submodules) before touching `info/exclude`.
    ensure_real_file_no_symlink(&git_dir.join("HEAD"), "git HEAD")?;
    if common_dir != git_dir {
        ensure_real_file_no_symlink(&common_dir.join("HEAD"), "git common HEAD")?;
    }
    ensure_real_dir_no_symlink(&common_dir.join("objects"), "git objects")?;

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
    check_no_symlinks_along(common_dir, &info_dir, true).map_err(|e| {
        if e.kind() == io::ErrorKind::InvalidInput {
            InstructionBridgeError::Symlink(format!("Refusing unsafe .git/info: {e}."))
        } else {
            InstructionBridgeError::Io(format!("Can't inspect .git/info: {e}."))
        }
    })?;
    fs::create_dir_all(&info_dir)
        .map_err(|e| InstructionBridgeError::Io(format!("Can't create .git/info: {e}.")))?;
    check_no_symlinks_along(common_dir, exclude_path, false).map_err(|e| {
        if e.kind() == io::ErrorKind::InvalidInput {
            InstructionBridgeError::Symlink(format!("Refusing unsafe .git/info/exclude: {e}."))
        } else {
            InstructionBridgeError::Io(format!("Can't inspect .git/info/exclude: {e}."))
        }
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

/// Reads the plain root filenames currently listed in `project_root`'s
/// `# mixtape:instruction-bridges:start` .. `# mixtape:instruction-bridges:end` block of
/// `<git_common_dir>/info/exclude` without spawning `git`.
///
/// Returns an empty set if `project_root` is not a git repo, has no exclude block, or
/// cannot be inspected safely.
#[must_use]
pub fn read_managed_bridge_names(project_root: &Path) -> BTreeSet<String> {
    let Ok(git_dirs) = resolve_git_dirs(project_root) else {
        return BTreeSet::new();
    };
    let exclude_path = git_dirs.common_dir.join("info/exclude");
    match read_exclude_file(&git_dirs.common_dir, &exclude_path) {
        Ok(Some(text)) => listed_in_bridge_exclude(&text),
        Ok(None) | Err(_) => BTreeSet::new(),
    }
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
    let path = project_root.join(source_file);
    fs::symlink_metadata(&path).is_ok_and(|m| !m.file_type().is_symlink() && m.is_file())
        && read_mixtape_bridge_import_file(&path).is_none()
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

fn create_file_no_clobber(out_path: &Path, bytes: &[u8]) -> io::Result<bool> {
    let tmp = temp_beside(out_path)?;
    let write_res = (|| {
        let mut file = fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&tmp)?;
        file.write_all(bytes)?;
        file.sync_all()?;
        Ok(())
    })();
    if let Err(e) = write_res {
        let _ = fs::remove_file(&tmp);
        return Err(e);
    }
    let link_res = fs::hard_link(&tmp, out_path);
    let _ = fs::remove_file(&tmp);
    match link_res {
        Ok(()) => Ok(true),
        Err(e) if e.kind() == io::ErrorKind::AlreadyExists => Ok(false),
        Err(e) => Err(e),
    }
}

fn verify_mixtape_owned_for_replace(
    out_path: &Path,
    output_name: &str,
    was_symlink: bool,
    currently_excluded: &BTreeSet<String>,
) -> Result<bool, InstructionBridgeError> {
    match fs::symlink_metadata(out_path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(false),
        Err(e) => Err(InstructionBridgeError::Io(format!(
            "Can't inspect {output_name} before replacing: {e}."
        ))),
        Ok(meta) if was_symlink && meta.file_type().is_symlink() => {
            let link_target = fs::read_link(out_path).map_err(|e| {
                InstructionBridgeError::Io(format!("Can't read symlink {output_name}: {e}."))
            })?;
            Ok(currently_excluded.contains(output_name)
                && is_known_bridge_symlink(output_name, &link_target))
        }
        Ok(meta) if !was_symlink && meta.is_file() => {
            Ok(read_mixtape_bridge_import_file(out_path).is_some())
        }
        Ok(_) => Ok(false),
    }
}

fn replace_bridge_atomic(
    out_path: &Path,
    output_name: &str,
    bridge: &InstructionBridgeKind,
) -> Result<(), InstructionBridgeError> {
    match bridge {
        InstructionBridgeKind::Symlink { target, .. } => {
            #[cfg(unix)]
            {
                let tmp = temp_beside(out_path).map_err(|e| {
                    InstructionBridgeError::Io(format!(
                        "Can't allocate temp symlink for {output_name}: {e}."
                    ))
                })?;
                std::os::unix::fs::symlink(target, &tmp).map_err(|e| {
                    InstructionBridgeError::Io(format!(
                        "Can't create temp symlink {output_name} -> {target}: {e}."
                    ))
                })?;
                if let Err(e) = fs::rename(&tmp, out_path) {
                    let _ = fs::remove_file(&tmp);
                    return Err(InstructionBridgeError::Io(format!(
                        "Can't replace bridge {output_name}: {e}."
                    )));
                }
                Ok(())
            }
            #[cfg(not(unix))]
            Err(InstructionBridgeError::Io(
                "Instruction bridge symlinks require Unix symlink support.".to_owned(),
            ))
        }
        InstructionBridgeKind::ClaudeImport { import_target, .. } => {
            let content = render_claude_import_bridge(import_target);
            write_atomic(out_path, content.as_bytes(), None).map_err(|e| {
                InstructionBridgeError::Io(format!("Can't write bridge file {output_name}: {e}."))
            })
        }
    }
}

fn apply_planned_writes(
    project_root: &Path,
    writes: BTreeMap<String, PlannedWrite>,
    currently_excluded: &BTreeSet<String>,
    active_names: &mut BTreeSet<String>,
    outcome: &mut InstructionBridgeOutcome,
) -> Result<(), InstructionBridgeError> {
    if !writes.is_empty() {
        ensure_real_dir_no_symlink(project_root, "project_root")?;
    }
    let mut added_skipped = false;
    for (output_name, plan) in writes {
        let out_path = project_root.join(&output_name);
        match plan {
            PlannedWrite::Create(InstructionBridgeKind::Symlink { target, .. }) => {
                #[cfg(unix)]
                match std::os::unix::fs::symlink(&target, &out_path) {
                    Ok(()) => outcome.created.push(output_name),
                    Err(e) if e.kind() == io::ErrorKind::AlreadyExists => {
                        active_names.remove(&output_name);
                        outcome.skipped_existing.push(output_name);
                        added_skipped = true;
                    }
                    Err(e) => {
                        return Err(InstructionBridgeError::Io(format!(
                            "Can't create symlink {output_name} -> {target}: {e}."
                        )));
                    }
                }
                #[cfg(not(unix))]
                return Err(InstructionBridgeError::Io(
                    "Instruction bridge symlinks require Unix symlink support.".to_owned(),
                ));
            }
            PlannedWrite::Create(InstructionBridgeKind::ClaudeImport { import_target, .. }) => {
                let content = render_claude_import_bridge(&import_target);
                let created =
                    create_file_no_clobber(&out_path, content.as_bytes()).map_err(|e| {
                        InstructionBridgeError::Io(format!(
                            "Can't write bridge file {output_name}: {e}."
                        ))
                    })?;
                if created {
                    outcome.created.push(output_name);
                } else {
                    active_names.remove(&output_name);
                    outcome.skipped_existing.push(output_name);
                    added_skipped = true;
                }
            }
            PlannedWrite::Replace {
                was_symlink,
                bridge,
            } => {
                if !verify_mixtape_owned_for_replace(
                    &out_path,
                    &output_name,
                    was_symlink,
                    currently_excluded,
                )? {
                    active_names.remove(&output_name);
                    outcome.skipped_existing.push(output_name);
                    added_skipped = true;
                    continue;
                }
                replace_bridge_atomic(&out_path, &output_name, &bridge)?;
                outcome.created.push(output_name);
            }
        }
    }
    if added_skipped {
        outcome.skipped_existing.sort();
    }
    Ok(())
}

fn remove_stale_bridges(
    project_root: &Path,
    tracked: &crate::project_links::Tracked,
    currently_excluded: &BTreeSet<String>,
    active_names: &BTreeSet<String>,
    preserve_shared_exclude: bool,
    final_excluded: &mut BTreeSet<String>,
    removed: &mut Vec<String>,
) -> Result<(), InstructionBridgeError> {
    ensure_real_dir_no_symlink(project_root, "project_root")?;
    for stale_name in currently_excluded.difference(active_names) {
        if tracked.covers(stale_name) {
            if !preserve_shared_exclude {
                final_excluded.remove(stale_name);
            }
            continue;
        }
        let stale_path = project_root.join(stale_name);
        match fs::symlink_metadata(&stale_path) {
            Err(e) if e.kind() == io::ErrorKind::NotFound => {
                if !preserve_shared_exclude {
                    final_excluded.remove(stale_name);
                }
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
                if !preserve_shared_exclude {
                    final_excluded.remove(stale_name);
                }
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
                if !preserve_shared_exclude {
                    final_excluded.remove(stale_name);
                }
            }
            Ok(_) => {
                if !preserve_shared_exclude {
                    final_excluded.remove(stale_name);
                }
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
        mut active_names,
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
    apply_planned_writes(
        project_root,
        writes,
        &currently_excluded,
        &mut active_names,
        &mut outcome,
    )?;

    // Phase 6 (Invariant 5): Remove stale Mixtape-managed bridges listed in our exclude
    // block that are no longer active, re-verifying ownership on disk before deletion.
    // When linked worktrees share `<common_dir>/info/exclude`, keep existing shared
    // exclude entries so sibling worktrees are never exposed in `git status` or orphaned.
    let preserve_shared_exclude = has_linked_worktrees(&git_dirs);
    let mut final_excluded: BTreeSet<String> =
        currently_excluded.union(&active_names).cloned().collect();
    remove_stale_bridges(
        project_root,
        &tracked,
        &currently_excluded,
        &active_names,
        preserve_shared_exclude,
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
                let skips_ignored = mixtape_harness::readers::readers_of(harness)
                    .and_then(|r| r.project)
                    .is_some_and(|p| p.skips_ignored);
                if before == Access::Direct {
                    assert_eq!(
                        bridge, None,
                        "{harness} already reads {source} directly and must not bridge"
                    );
                } else if skips_ignored {
                    assert_eq!(
                        bridge, None,
                        "{harness} skips git-ignored files and must not use a local git-excluded bridge for {source}"
                    );
                } else {
                    let b = bridge.unwrap_or_else(|| {
                        panic!(
                            "{harness} does not directly read {source} ({before:?}), expected bridge"
                        )
                    });
                    let mut after = present.clone();
                    match &b {
                        InstructionBridgeKind::Symlink { link_name, target } => {
                            after.insert(
                                (*link_name).to_owned(),
                                FileFacts {
                                    links_to: Some(target.clone()),
                                    ignored: true,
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
                                    ignored: true,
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

    #[test]
    fn newly_git_added_bridges_are_preserved_while_exclude_is_cleaned() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("repo");
        init_repo(&proj, &[("AGENTS.md", "# Shared rules\n")]);

        // Create both a symlink bridge (GEMINI.md -> AGENTS.md) and a ClaudeImport bridge (CLAUDE.md).
        let desired = vec![
            symlink_bridge("GEMINI.md", "AGENTS.md"),
            import_bridge("CLAUDE.md", "AGENTS.md"),
        ];
        let out = sync_project_instruction_bridges(&proj, &desired).unwrap();
        assert_eq!(out.created, vec!["CLAUDE.md", "GEMINI.md"]);

        // User explicitly force-adds both Mixtape-created bridges into git.
        git(&proj, &["add", "-f", "GEMINI.md", "CLAUDE.md"]);

        // Toggling off must refuse to delete the now-tracked bridges while cleaning up exclude.
        let out_off = sync_project_instruction_bridges(&proj, &[]).unwrap();
        assert_eq!(out_off, InstructionBridgeOutcome::default());
        assert_eq!(
            fs::read_link(proj.join("GEMINI.md")).unwrap(),
            PathBuf::from("AGENTS.md")
        );
        assert_eq!(
            fs::read_to_string(proj.join("CLAUDE.md")).unwrap(),
            format!("{BRIDGE_MARKER}\n@AGENTS.md\n")
        );
        let exclude = fs::read_to_string(proj.join(".git/info/exclude")).unwrap();
        assert!(!exclude.contains(BRIDGE_EXCLUDE_START), "{exclude}");
        assert!(!exclude.contains("/GEMINI.md"), "{exclude}");
        assert!(!exclude.contains("/CLAUDE.md"), "{exclude}");
    }

    #[test]
    fn unborn_repo_works_and_symlinked_or_unreadable_git_index_fails_closed() {
        let tmp = tempfile::tempdir().unwrap();

        // 1. Unborn git repo (no commits yet, `.git/index` missing) works cleanly.
        let unborn = tmp.path().join("unborn");
        fs::create_dir_all(&unborn).unwrap();
        git(&unborn, &["init", "-q", "-b", "main"]);
        fs::write(unborn.join("CLAUDE.md"), "# Unborn rules\n").unwrap();
        assert!(fs::symlink_metadata(unborn.join(".git/index")).is_err());

        let out =
            sync_project_instruction_bridges(&unborn, &[symlink_bridge("AGENTS.md", "CLAUDE.md")])
                .unwrap();
        assert_eq!(out.created, vec!["AGENTS.md"]);
        assert_eq!(
            fs::read_link(unborn.join("AGENTS.md")).unwrap(),
            PathBuf::from("CLAUDE.md")
        );
        let out_off = sync_project_instruction_bridges(&unborn, &[]).unwrap();
        assert_eq!(out_off.removed, vec!["AGENTS.md"]);

        // 2. Symlinked `.git/index` fails closed (Err) without creating bridges.
        let sym_idx_repo = tmp.path().join("sym_idx");
        init_repo(&sym_idx_repo, &[("CLAUDE.md", "# Rules\n")]);
        let outside_idx = tmp.path().join("outside_index");
        fs::copy(sym_idx_repo.join(".git/index"), &outside_idx).unwrap();
        fs::remove_file(sym_idx_repo.join(".git/index")).unwrap();
        std::os::unix::fs::symlink(&outside_idx, sym_idx_repo.join(".git/index")).unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(
                &sym_idx_repo,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::Io(_))
        ));
        assert!(fs::symlink_metadata(sym_idx_repo.join("AGENTS.md")).is_err());

        // 3. Directory at `.git/index` fails closed.
        let dir_idx_repo = tmp.path().join("dir_idx");
        init_repo(&dir_idx_repo, &[("CLAUDE.md", "# Rules\n")]);
        fs::remove_file(dir_idx_repo.join(".git/index")).unwrap();
        fs::create_dir(dir_idx_repo.join(".git/index")).unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(
                &dir_idx_repo,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::Io(_))
        ));
        assert!(fs::symlink_metadata(dir_idx_repo.join("AGENTS.md")).is_err());

        // 4. Unreadable `.git/index` (`0o000`) fails closed (skip permission assertion under root).
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;

            let unreadable_repo = tmp.path().join("unreadable_idx");
            init_repo(&unreadable_repo, &[("CLAUDE.md", "# Rules\n")]);
            let idx_path = unreadable_repo.join(".git/index");
            fs::set_permissions(&idx_path, fs::Permissions::from_mode(0o000)).unwrap();
            let actually_unreadable = fs::File::open(&idx_path).is_err();
            if actually_unreadable {
                assert!(matches!(
                    sync_project_instruction_bridges(
                        &unreadable_repo,
                        &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
                    ),
                    Err(InstructionBridgeError::Io(_))
                ));
                assert!(fs::symlink_metadata(unreadable_repo.join("AGENTS.md")).is_err());
            }
            let _ = fs::set_permissions(&idx_path, fs::Permissions::from_mode(0o600));
        }
    }

    #[test]
    fn rejects_intermediate_symlinks_in_gitdir_and_commondir() {
        let tmp = tempfile::tempdir().unwrap();
        let main = tmp.path().join("main");
        init_repo(&main, &[("CLAUDE.md", "# Rules\n")]);

        // 1. Intermediate symlink in absolute `gitdir:`.
        let real_parent = tmp.path().join("real_parent");
        fs::create_dir_all(&real_parent).unwrap();
        let real_repo = real_parent.join("inner");
        init_repo(&real_repo, &[("CLAUDE.md", "# Rules\n")]);
        let link_parent = tmp.path().join("link_parent");
        std::os::unix::fs::symlink(&real_parent, &link_parent).unwrap();

        let wt_inter = tmp.path().join("wt_inter");
        fs::create_dir_all(&wt_inter).unwrap();
        fs::write(wt_inter.join("CLAUDE.md"), "# Rules\n").unwrap();
        fs::write(
            wt_inter.join(".git"),
            format!("gitdir: {}\n", link_parent.join("inner/.git").display()),
        )
        .unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(
                &wt_inter,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::Symlink(_))
        ));

        // 2. Symlink `commondir` file.
        let wt_sym_common = tmp.path().join("wt_sym_common");
        let fake_gitdir = tmp.path().join("fake_gitdir_sym_file");
        fs::create_dir_all(&wt_sym_common).unwrap();
        fs::create_dir_all(&fake_gitdir).unwrap();
        fs::write(wt_sym_common.join("CLAUDE.md"), "# Rules\n").unwrap();
        fs::write(fake_gitdir.join("HEAD"), "ref: refs/heads/main\n").unwrap();
        let real_commondir_file = tmp.path().join("real_commondir_file");
        fs::write(
            &real_commondir_file,
            format!("{}\n", main.join(".git").display()),
        )
        .unwrap();
        std::os::unix::fs::symlink(&real_commondir_file, fake_gitdir.join("commondir")).unwrap();
        fs::write(
            wt_sym_common.join(".git"),
            format!("gitdir: {}\n", fake_gitdir.display()),
        )
        .unwrap();
        assert!(matches!(
            sync_project_instruction_bridges(
                &wt_sym_common,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::Symlink(_))
        ));

        // 3. Intermediate symlink in `commondir` (both absolute and relative).
        for (name, common_target) in [
            (
                "abs_commondir_inter",
                link_parent.join("inner/.git").display().to_string(),
            ),
            (
                "rel_commondir_inter",
                "../link_parent/inner/.git".to_owned(),
            ),
        ] {
            let wt = tmp.path().join(format!("wt_{name}"));
            let gd = tmp.path().join(format!("gd_{name}"));
            fs::create_dir_all(&wt).unwrap();
            fs::create_dir_all(&gd).unwrap();
            fs::write(wt.join("CLAUDE.md"), "# Rules\n").unwrap();
            fs::write(gd.join("HEAD"), "ref: refs/heads/main\n").unwrap();
            fs::write(gd.join("commondir"), format!("{common_target}\n")).unwrap();
            fs::write(wt.join(".git"), format!("gitdir: {}\n", gd.display())).unwrap();
            assert!(
                matches!(
                    sync_project_instruction_bridges(
                        &wt,
                        &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
                    ),
                    Err(InstructionBridgeError::Symlink(_))
                ),
                "case {name}"
            );
        }
    }

    #[test]
    fn rejects_non_git_gitdir_targets_and_resolves_relative_base() {
        let tmp = tempfile::tempdir().unwrap();

        // `gitdir:` pointing to a non-git directory (missing HEAD/objects) refused.
        let not_git_target = tmp.path().join("not_a_git_dir");
        fs::create_dir_all(&not_git_target).unwrap();
        let wt_non_git = tmp.path().join("wt_non_git");
        fs::create_dir_all(&wt_non_git).unwrap();
        fs::write(wt_non_git.join("CLAUDE.md"), "# Rules\n").unwrap();
        fs::write(
            wt_non_git.join(".git"),
            format!("gitdir: {}\n", not_git_target.display()),
        )
        .unwrap();
        assert_eq!(
            sync_project_instruction_bridges(
                &wt_non_git,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::NotGitRepo)
        );
        assert!(fs::symlink_metadata(not_git_target.join("info/exclude")).is_err());

        // Also refuse a directory that has `HEAD` but no `objects` directory.
        fs::write(not_git_target.join("HEAD"), "ref: refs/heads/main\n").unwrap();
        assert_eq!(
            sync_project_instruction_bridges(
                &wt_non_git,
                &[symlink_bridge("AGENTS.md", "CLAUDE.md")]
            ),
            Err(InstructionBridgeError::NotGitRepo)
        );
        assert!(fs::symlink_metadata(not_git_target.join("info/exclude")).is_err());

        // Relative `base` with relative `../` traversal works without popping to `""`.
        let cwd = std::env::current_dir().unwrap();
        if cwd.join("src").is_dir() {
            let resolved =
                resolve_dir_no_symlinks(Path::new("src"), Path::new("../src"), "gitdir").unwrap();
            assert_eq!(resolved, cwd.join("src"));
        }
    }

    #[test]
    fn replaces_mixtape_owned_bridges_in_place_and_never_chains_from_bridge_file() {
        let tmp = tempfile::tempdir().unwrap();

        // 1. Symlink -> symlink in-place target switch: AGENTS.md -> CLAUDE.md to AGENTS.md -> GEMINI.md.
        let repo1 = tmp.path().join("repo1");
        init_repo(
            &repo1,
            &[("CLAUDE.md", "# Claude\n"), ("GEMINI.md", "# Gemini\n")],
        );
        let out1 =
            sync_project_instruction_bridges(&repo1, &[symlink_bridge("AGENTS.md", "CLAUDE.md")])
                .unwrap();
        assert_eq!(out1.created, vec!["AGENTS.md"]);
        assert_eq!(
            fs::read_link(repo1.join("AGENTS.md")).unwrap(),
            PathBuf::from("CLAUDE.md")
        );

        let out2 =
            sync_project_instruction_bridges(&repo1, &[symlink_bridge("AGENTS.md", "GEMINI.md")])
                .unwrap();
        assert_eq!(
            out2,
            InstructionBridgeOutcome {
                created: vec!["AGENTS.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );
        assert_eq!(
            fs::read_link(repo1.join("AGENTS.md")).unwrap(),
            PathBuf::from("GEMINI.md")
        );
        assert_eq!(git(&repo1, &["status", "--porcelain"]), "");

        // 2. ClaudeImport -> ClaudeImport in-place target switch: @AGENTS.md to @GEMINI.md.
        let repo2 = tmp.path().join("repo2");
        init_repo(
            &repo2,
            &[("AGENTS.md", "# Agents\n"), ("GEMINI.md", "# Gemini\n")],
        );
        let imp1 =
            sync_project_instruction_bridges(&repo2, &[import_bridge("CLAUDE.md", "AGENTS.md")])
                .unwrap();
        assert_eq!(imp1.created, vec!["CLAUDE.md"]);
        assert_eq!(
            fs::read_to_string(repo2.join("CLAUDE.md")).unwrap(),
            format!("{BRIDGE_MARKER}\n@AGENTS.md\n")
        );

        let imp2 =
            sync_project_instruction_bridges(&repo2, &[import_bridge("CLAUDE.md", "GEMINI.md")])
                .unwrap();
        assert_eq!(
            imp2,
            InstructionBridgeOutcome {
                created: vec!["CLAUDE.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );
        assert_eq!(
            fs::read_to_string(repo2.join("CLAUDE.md")).unwrap(),
            format!("{BRIDGE_MARKER}\n@GEMINI.md\n")
        );
        assert_eq!(git(&repo2, &["status", "--porcelain"]), "");

        // 3. Never bridge *from* a Mixtape-generated ClaudeImport bridge file.
        let repo3 = tmp.path().join("repo3");
        init_repo(&repo3, &[("AGENTS.md", "# Agents\n")]);
        sync_project_instruction_bridges(&repo3, &[import_bridge("CLAUDE.md", "AGENTS.md")])
            .unwrap();
        let chain = sync_project_instruction_bridges(
            &repo3,
            &[
                import_bridge("CLAUDE.md", "AGENTS.md"),
                symlink_bridge("GEMINI.md", "CLAUDE.md"),
            ],
        )
        .unwrap();
        assert_eq!(
            chain,
            InstructionBridgeOutcome {
                unchanged: vec!["CLAUDE.md".into()],
                ..InstructionBridgeOutcome::default()
            }
        );
        assert!(fs::symlink_metadata(repo3.join("GEMINI.md")).is_err());

        // 4. `create_file_no_clobber` never overwrites an existing file and leaves no temp file.
        let race_target = repo3.join("EXISTING.md");
        fs::write(&race_target, "# User won race\n").unwrap();
        assert!(!create_file_no_clobber(&race_target, b"overwrite").unwrap());
        assert_eq!(
            fs::read_to_string(&race_target).unwrap(),
            "# User won race\n"
        );
        let leftovers: Vec<_> = fs::read_dir(&repo3)
            .unwrap()
            .filter_map(Result::ok)
            .filter(|e| e.file_name().to_string_lossy().contains(".mixtape-"))
            .collect();
        assert!(leftovers.is_empty(), "leftover temp files: {leftovers:?}");
    }

    #[test]
    fn legacy_placements_toml_deserializes_cleanly() {
        let legacy_toml = "[instructions]\nclaude-reads-agents-md = \"alongside\"\n";
        let parsed: Placements = toml::from_str(legacy_toml).unwrap();
        assert_eq!(
            parsed.instructions.claude_reads_agents_md,
            Some(ClaudeAgentsMd::Alongside)
        );
        assert!(parsed.instructions.global_off.is_empty());
        assert!(parsed.instructions.project.is_empty());
        assert_eq!(toml::to_string_pretty(&parsed).unwrap(), legacy_toml);
    }

    #[test]
    fn multi_worktree_coexistence_preserves_shared_exclude() {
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

        let agents_bridge = vec![symlink_bridge("AGENTS.md", "CLAUDE.md")];
        let gemini_bridge = vec![symlink_bridge("GEMINI.md", "CLAUDE.md")];

        // 1. Create AGENTS.md bridge in `wt` only.
        let out_wt = sync_project_instruction_bridges(&wt, &agents_bridge).unwrap();
        assert_eq!(out_wt.created, vec!["AGENTS.md"]);
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");

        // 2. Sync `main` with empty desired (AGENTS.md is NotFound in `main`) -> must NOT prune
        //    `/AGENTS.md` from shared `main/.git/info/exclude`, keeping `wt` clean!
        let out_main_empty = sync_project_instruction_bridges(&main, &[]).unwrap();
        assert_eq!(out_main_empty, InstructionBridgeOutcome::default());
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");
        let shared = fs::read_to_string(main.join(".git/info/exclude")).unwrap();
        assert!(shared.contains("/AGENTS.md"), "{shared}");

        // 3. Sync `main` with a different bridge (`GEMINI.md`) -> both checkouts stay clean.
        let out_main_gem = sync_project_instruction_bridges(&main, &gemini_bridge).unwrap();
        assert_eq!(out_main_gem.created, vec!["GEMINI.md"]);
        assert_eq!(git(&main, &["status", "--porcelain"]), "");
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");

        // 4. Add `AGENTS.md` in `main` too, then toggle off `main` -> `main`'s bridges are
        //    removed, while `wt`'s `AGENTS.md` stays excluded and clean in `git status`.
        sync_project_instruction_bridges(&main, &agents_bridge).unwrap();
        assert_eq!(git(&main, &["status", "--porcelain"]), "");
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");

        let out_main_off = sync_project_instruction_bridges(&main, &[]).unwrap();
        assert_eq!(out_main_off.removed, vec!["AGENTS.md"]);
        assert!(fs::symlink_metadata(main.join("AGENTS.md")).is_err());
        assert_eq!(git(&main, &["status", "--porcelain"]), "");
        assert_eq!(
            fs::read_link(wt.join("AGENTS.md")).unwrap(),
            PathBuf::from("CLAUDE.md")
        );
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");

        // 5. Toggling off `wt` still recognizes and removes `wt/AGENTS.md` (not orphaned!).
        let out_wt_off = sync_project_instruction_bridges(&wt, &[]).unwrap();
        assert_eq!(out_wt_off.removed, vec!["AGENTS.md"]);
        assert!(fs::symlink_metadata(wt.join("AGENTS.md")).is_err());
        assert_eq!(git(&wt, &["status", "--porcelain"]), "");

        // 6. Control characters in filenames are rejected before touching disk.
        assert!(matches!(
            sync_project_instruction_bridges(&main, &[symlink_bridge("AGENTS.md", "CLAUDE.md\n")]),
            Err(InstructionBridgeError::InvalidBridge(_))
        ));
    }
}
