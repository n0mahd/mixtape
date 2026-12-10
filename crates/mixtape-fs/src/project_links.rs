//! Local Claude Code skill symlinks inside a registered project checkout on the hub
//! (decisions 0027, 0029, 0044).
//!
//! A project's own skills live once in `<root>/.agents/skills/<name>/SKILL.md`. Claude Code
//! reads `<root>/.claude/skills/<name>`, so Mixtape links it there with a relative symlink
//! (`../../.agents/skills/<name>`) and records `/.claude/skills/<name>` in Mixtape's block
//! of `<root>/.git/info/exclude` first, keeping `git status` clean.
//!
//! Safety rules (matching `mixtape-client`'s `project.rs` / `checkout.rs`):
//! - Never run a `git` subprocess: read `.git/config` and `.git/index` directly (bounded).
//! - Never touch any path tracked by git (`.git/index`, versions 2–4; refuses split indexes).
//! - Never overwrite a real folder, file, or foreign symlink at `.claude/skills/<name>`.
//! - Never follow symlinks for `.git`, `.git/info`, `.git/info/exclude`, `.claude`, or
//!   `.claude/skills`.
//! - Only unlink a symlink that points to `../../.agents/skills/<name>` AND is listed in
//!   Mixtape's `# mixtape:begin`..`# mixtape:end` block (and not git-tracked).
//! - Idempotent: when already in the requested state, write nothing.

use std::collections::BTreeSet;
use std::fmt;
use std::fs;
use std::io::{self, Read as _};
use std::path::{Path, PathBuf};

use mixtape_core::kernel::Slug;
use mixtape_harness::instructions::{EXCLUDE_BEGIN, EXCLUDE_END, exclude_with};

use crate::atomic::write_atomic;
use crate::gitconfig::{MAX_CONFIG, parse_config};

const MAX_INDEX: u64 = 64 * 1024 * 1024;
const MAX_EXCLUDE: u64 = 1024 * 1024;

/// Why `<root>/.claude/skills/<name>` cannot be linked by Mixtape.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ClaudeLinkBlock {
    /// Git tracks `.claude/skills/<name>` (or something inside it).
    Tracked,
    /// A real folder, file, or foreign symlink already sits at `.claude/skills/<name>`.
    Exists,
    /// The checkout, skill folder, git index, or exclude file couldn't be safely verified.
    Unavailable(String),
}

/// Current local Claude link state for one project skill.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ClaudeLinkState {
    /// `<root>/.claude/skills/<name>` is already a relative symlink to `../../.agents/skills/<name>`.
    Linked,
    /// `<root>/.claude/skills/<name>` is absent, untracked, and safe to exclude and link.
    Linkable,
    /// Linking is blocked without overwriting something Mixtape doesn't manage.
    Blocked(ClaudeLinkBlock),
}

/// Result of [`link_project_skill_for_claude`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LinkOutcome {
    /// Added the exclude entry (if needed) and created the relative symlink.
    Linked,
    /// Already linked to `../../.agents/skills/<name>`; nothing written.
    AlreadyLinked,
}

/// Result of [`unlink_project_skill_for_claude`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum UnlinkOutcome {
    /// Removed the Mixtape-managed symlink and its `.git/info/exclude` entry.
    Unlinked,
    /// Nothing Mixtape manages was present to remove; nothing written.
    NotLinked,
}

/// Failure when linking or unlinking `<root>/.claude/skills/<name>`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum LinkError {
    /// Skill name failed strict slug validation.
    InvalidName(String),
    /// `<root>/.agents/skills/<name>/SKILL.md` is missing.
    MissingSkill,
    /// `<root>/.git` is not a real directory.
    NotGitRepo,
    /// Git tracks `.claude/skills/<name>` (or something inside it).
    Tracked,
    /// A real folder, file, or foreign symlink already sits in the way.
    Conflict(String),
    /// An I/O, git-index, or exclude-file error prevented safely proceeding.
    Io(String),
}

impl fmt::Display for LinkError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidName(msg) | Self::Conflict(msg) | Self::Io(msg) => f.write_str(msg),
            Self::MissingSkill => {
                f.write_str("The skill isn't in .agents/skills in this project checkout.")
            }
            Self::NotGitRepo => f.write_str(
                "This project checkout doesn't have a .git directory Mixtape can exclude in.",
            ),
            Self::Tracked => f.write_str(
                "That path in .claude/skills is tracked by git, so Mixtape left it alone.",
            ),
        }
    }
}

impl std::error::Error for LinkError {}

/// Paths git tracks in a checkout, relative to its root, with `/` separators.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
struct Tracked(BTreeSet<String>);

impl Tracked {
    fn covers(&self, rel: &str) -> bool {
        let rel = rel.trim_end_matches('/');
        self.0
            .range(rel.to_owned()..)
            .next()
            .is_some_and(|p| p == rel || p.strip_prefix(rel).is_some_and(|r| r.starts_with('/')))
    }
}

fn validate_name(name: &str) -> Result<(), LinkError> {
    Slug::new(name)
        .map(|_| ())
        .map_err(|e| LinkError::InvalidName(format!("Invalid skill name: {e}.")))
}

fn read_small_regular(path: &Path, max: u64) -> Option<Vec<u8>> {
    let meta = fs::symlink_metadata(path).ok()?;
    if !meta.is_file() || meta.len() > max {
        return None;
    }
    let mut bytes = Vec::new();
    fs::File::open(path)
        .ok()?
        .take(max)
        .read_to_end(&mut bytes)
        .ok()?;
    Some(bytes)
}

fn ensure_real_git_dir(root: &Path) -> Result<PathBuf, LinkError> {
    let git = root.join(".git");
    if fs::symlink_metadata(&git).is_ok_and(|m| m.is_dir()) {
        Ok(git)
    } else {
        Err(LinkError::NotGitRepo)
    }
}

/// Whether the checkout's `.git/config` defines an `origin` remote URL.
#[must_use]
pub fn has_origin_remote(root: &Path) -> bool {
    let Ok(git) = ensure_real_git_dir(root) else {
        return false;
    };
    let Some(bytes) = read_small_regular(&git.join("config"), MAX_CONFIG) else {
        return false;
    };
    parse_config(&String::from_utf8_lossy(&bytes))
        .get("remote.origin.url")
        .is_some_and(|u| !u.trim().is_empty())
}

fn hash_len_for(git: &Path) -> usize {
    let sha256 = read_small_regular(&git.join("config"), MAX_CONFIG).is_some_and(|bytes| {
        parse_config(&String::from_utf8_lossy(&bytes))
            .get("extensions.objectformat")
            .is_some_and(|f| f.eq_ignore_ascii_case("sha256"))
    });
    if sha256 { 32 } else { 20 }
}

fn read_tracked(git: &Path) -> Result<Tracked, LinkError> {
    let index = git.join("index");
    if fs::symlink_metadata(&index).is_err() {
        return Ok(Tracked::default());
    }
    let bytes = read_small_regular(&index, MAX_INDEX)
        .ok_or_else(|| LinkError::Io("Its git index can't be read.".to_owned()))?;
    parse_index(&bytes, hash_len_for(git))
        .map(Tracked)
        .map_err(LinkError::Io)
}

fn parse_index(b: &[u8], hash_len: usize) -> Result<BTreeSet<String>, String> {
    let bad = || "Its git index isn't one Mixtape can read.".to_owned();
    let u32_at = |at: usize| -> Result<usize, String> {
        let s = b.get(at..at + 4).ok_or_else(bad)?;
        Ok(u32::from_be_bytes([s[0], s[1], s[2], s[3]]) as usize)
    };
    if b.get(..4) != Some(b"DIRC") {
        return Err(bad());
    }
    let version = u32_at(4)?;
    if !(2..=4).contains(&version) {
        return Err(bad());
    }
    let count = u32_at(8)?;
    let mut at = 12;
    let mut out = BTreeSet::new();
    let mut prev: Vec<u8> = Vec::new();
    for _ in 0..count {
        let start = at;
        at += 40 + hash_len;
        let flags = b.get(at..at + 2).ok_or_else(bad)?;
        let flags = u16::from_be_bytes([flags[0], flags[1]]);
        at += 2;
        if version >= 3 && flags & 0x4000 != 0 {
            at += 2;
        }
        let fixed = at - start;
        let name = if version == 4 {
            let mut c = *b.get(at).ok_or_else(bad)?;
            at += 1;
            let mut drop = usize::from(c & 0x7f);
            while c & 0x80 != 0 {
                c = *b.get(at).ok_or_else(bad)?;
                at += 1;
                drop = drop
                    .checked_add(1)
                    .and_then(|d| d.checked_mul(128))
                    .ok_or_else(bad)?
                    | usize::from(c & 0x7f);
            }
            let keep = prev.len().checked_sub(drop).ok_or_else(bad)?;
            let end = b[at..].iter().position(|&x| x == 0).ok_or_else(bad)? + at;
            let mut name = prev[..keep].to_vec();
            name.extend_from_slice(&b[at..end]);
            at = end + 1;
            name
        } else {
            let end = b
                .get(at..)
                .and_then(|r| r.iter().position(|&x| x == 0))
                .ok_or_else(bad)?
                + at;
            let name = b[at..end].to_vec();
            at = start + ((fixed + name.len() + 8) & !7);
            name
        };
        out.insert(String::from_utf8_lossy(&name).into_owned());
        prev = name;
    }
    let end = b.len().saturating_sub(hash_len);
    while at + 8 <= end {
        if &b[at..at + 4] == b"link" {
            return Err("It uses a split git index, which Mixtape can't read.".to_owned());
        }
        at += 8 + u32_at(at + 4)?;
    }
    Ok(out)
}

fn read_exclude(git: &Path) -> Result<Option<String>, LinkError> {
    let info = git.join("info");
    if let Ok(meta) = fs::symlink_metadata(&info)
        && !meta.is_dir()
    {
        return Err(LinkError::Io(
            "Its .git/info isn't a real directory, so Mixtape won't edit exclude.".to_owned(),
        ));
    }
    let path = info.join("exclude");
    match fs::symlink_metadata(&path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(LinkError::Io(format!("Can't read .git/info/exclude: {e}."))),
        Ok(m) if m.is_file() => {
            let bytes = read_small_regular(&path, MAX_EXCLUDE).ok_or_else(|| {
                LinkError::Io("Its .git/info/exclude is too big to edit.".to_owned())
            })?;
            String::from_utf8(bytes).map(Some).map_err(|_| {
                LinkError::Io(
                    "Its .git/info/exclude isn't UTF-8 text, so Mixtape won't edit it.".to_owned(),
                )
            })
        }
        Ok(_) => Err(LinkError::Io(
            "Its .git/info/exclude isn't a regular file, so Mixtape won't edit it.".to_owned(),
        )),
    }
}

fn listed_in_exclude(exclude: &str) -> BTreeSet<String> {
    let mut out = BTreeSet::new();
    let mut inside = false;
    for line in exclude.lines() {
        match line.trim_end() {
            EXCLUDE_BEGIN => inside = true,
            EXCLUDE_END => inside = false,
            l if inside => {
                if let Some(p) = l.strip_prefix('/') {
                    out.insert(p.to_owned());
                }
            }
            _ => {}
        }
    }
    out
}

/// Removes `entry` (such as `"/.claude/skills/foo"`) from Mixtape's block in `current`.
/// Returns `None` if `entry` was not inside the block. Drops the block markers if no
/// entries remain in the block; preserves all other lines verbatim.
fn exclude_without(current: &str, entry: &str) -> Option<String> {
    let lines: Vec<&str> = current.lines().collect();
    let begin = lines.iter().position(|l| l.trim_end() == EXCLUDE_BEGIN)?;
    let end = lines[begin..]
        .iter()
        .position(|l| l.trim_end() == EXCLUDE_END)
        .map_or(lines.len(), |e| begin + e);
    let block = &lines[begin + 1..end];
    if !block.iter().any(|l| l.trim_end() == entry) {
        return None;
    }
    let kept: Vec<&str> = block
        .iter()
        .copied()
        .filter(|l| l.trim_end() != entry)
        .collect();
    let after = lines.get(end + 1..).unwrap_or_default();
    let mut out: Vec<&str> = lines[..begin].to_vec();
    if !kept.is_empty() {
        out.push(EXCLUDE_BEGIN);
        out.extend(kept);
        out.push(EXCLUDE_END);
    }
    out.extend(after);
    if out.is_empty() {
        return Some(String::new());
    }
    let mut text = out.join("\n");
    text.push('\n');
    Some(text)
}

fn expected_target(name: &str) -> PathBuf {
    PathBuf::from(format!("../../.agents/skills/{name}"))
}

fn skill_exists(root: &Path, name: &str) -> bool {
    let skill_dir = root.join(".agents/skills").join(name);
    fs::symlink_metadata(&skill_dir).is_ok_and(|m| m.is_dir())
        && skill_dir.join("SKILL.md").is_file()
}

fn check_claude_parents(root: &Path) -> Result<(), LinkError> {
    let claude = root.join(".claude");
    if let Ok(m) = fs::symlink_metadata(&claude)
        && !m.is_dir()
    {
        return Err(LinkError::Conflict(
            ".claude already exists and isn't a directory, so Mixtape left it alone.".to_owned(),
        ));
    }
    let skills = claude.join("skills");
    if let Ok(m) = fs::symlink_metadata(&skills)
        && !m.is_dir()
    {
        return Err(LinkError::Conflict(
            ".claude/skills already exists and isn't a directory, so Mixtape left it alone."
                .to_owned(),
        ));
    }
    Ok(())
}

/// Inspects whether `<root>/.claude/skills/<name>` is already linked, safe to link, or
/// blocked by a tracked path / existing folder / foreign symlink / checkout issue.
#[must_use]
pub fn project_claude_link_state(root: &Path, name: &str) -> ClaudeLinkState {
    if let Err(e) = validate_name(name) {
        return ClaudeLinkState::Blocked(ClaudeLinkBlock::Unavailable(e.to_string()));
    }
    if !skill_exists(root, name) {
        return ClaudeLinkState::Blocked(ClaudeLinkBlock::Unavailable(
            LinkError::MissingSkill.to_string(),
        ));
    }
    let git = match ensure_real_git_dir(root) {
        Ok(g) => g,
        Err(e) => return ClaudeLinkState::Blocked(ClaudeLinkBlock::Unavailable(e.to_string())),
    };
    let tracked = match read_tracked(&git) {
        Ok(t) => t,
        Err(e) => return ClaudeLinkState::Blocked(ClaudeLinkBlock::Unavailable(e.to_string())),
    };
    let rel = format!(".claude/skills/{name}");
    if tracked.covers(&rel) {
        return ClaudeLinkState::Blocked(ClaudeLinkBlock::Tracked);
    }
    if check_claude_parents(root).is_err() {
        return ClaudeLinkState::Blocked(ClaudeLinkBlock::Exists);
    }
    let link_path = root.join(&rel);
    match fs::symlink_metadata(&link_path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => ClaudeLinkState::Linkable,
        Err(e) => ClaudeLinkState::Blocked(ClaudeLinkBlock::Unavailable(format!(
            "Can't inspect {rel}: {e}."
        ))),
        Ok(m) if m.file_type().is_symlink() => {
            if fs::read_link(&link_path).ok().as_deref() == Some(expected_target(name).as_path()) {
                ClaudeLinkState::Linked
            } else {
                ClaudeLinkState::Blocked(ClaudeLinkBlock::Exists)
            }
        }
        Ok(_) => ClaudeLinkState::Blocked(ClaudeLinkBlock::Exists),
    }
}

/// Links `<root>/.claude/skills/<name> -> ../../.agents/skills/<name>` after adding
/// `/.claude/skills/<name>` to Mixtape's block in `<root>/.git/info/exclude`.
///
/// Idempotent: if the symlink already points to `../../.agents/skills/<name>` (and isn't
/// tracked by git), returns `Ok(LinkOutcome::AlreadyLinked)` without writing anything.
///
/// # Errors
/// Returns [`LinkError`] if `name` is invalid, the skill or `.git` dir is missing, git
/// tracks `.claude/skills/<name>`, a real folder/file/foreign symlink is in the way, or
/// `.git/info/exclude` / the symlink cannot be written.
pub fn link_project_skill_for_claude(root: &Path, name: &str) -> Result<LinkOutcome, LinkError> {
    validate_name(name)?;
    if !skill_exists(root, name) {
        return Err(LinkError::MissingSkill);
    }
    let git = ensure_real_git_dir(root)?;
    let tracked = read_tracked(&git)?;
    let rel = format!(".claude/skills/{name}");
    if tracked.covers(&rel) {
        return Err(LinkError::Tracked);
    }
    check_claude_parents(root)?;

    let expected = expected_target(name);
    let link_path = root.join(&rel);
    match fs::symlink_metadata(&link_path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => {}
        Err(e) => {
            return Err(LinkError::Io(format!("Can't inspect {rel}: {e}.")));
        }
        Ok(m) if m.file_type().is_symlink() => {
            if fs::read_link(&link_path).ok().as_deref() == Some(expected.as_path()) {
                return Ok(LinkOutcome::AlreadyLinked);
            }
            return Err(LinkError::Conflict(format!(
                "{rel} already exists as a symlink Mixtape doesn't manage, so it was left alone."
            )));
        }
        Ok(_) => {
            return Err(LinkError::Conflict(format!(
                "{rel} already exists, so Mixtape left it alone."
            )));
        }
    }

    // Write `.git/info/exclude` FIRST so the new symlink never shows up in `git status`.
    let current = read_exclude(&git)?.unwrap_or_default();
    let listed = listed_in_exclude(&current);
    if !listed.contains(&rel) {
        let entry = format!("/{rel}");
        let next = exclude_with(&current, &[entry.as_str()]);
        let info = git.join("info");
        fs::create_dir_all(&info)
            .map_err(|e| LinkError::Io(format!("Can't create .git/info: {e}.")))?;
        write_atomic(&info.join("exclude"), next.as_bytes(), None)
            .map_err(|e| LinkError::Io(format!("Can't update .git/info/exclude: {e}.")))?;
    }

    let skills_dir = root.join(".claude/skills");
    fs::create_dir_all(&skills_dir)
        .map_err(|e| LinkError::Io(format!("Can't create .claude/skills: {e}.")))?;
    #[cfg(unix)]
    std::os::unix::fs::symlink(&expected, &link_path)
        .map_err(|e| LinkError::Io(format!("Can't link {rel}: {e}.")))?;
    #[cfg(not(unix))]
    return Err(LinkError::Io(
        "Project skill symlinks require Unix symlink support.".to_owned(),
    ));

    Ok(LinkOutcome::Linked)
}

/// Removes `<root>/.claude/skills/<name>` ONLY if it is a symlink pointing to
/// `../../.agents/skills/<name>`, listed in Mixtape's `.git/info/exclude` block, and not
/// tracked by git; then removes its line from Mixtape's `.git/info/exclude` block.
///
/// # Errors
/// Returns [`LinkError`] if `name` is invalid, `.git` isn't a real directory, or reading
/// `.git/index` / `.git/info/exclude` / removing the link fails.
pub fn unlink_project_skill_for_claude(
    root: &Path,
    name: &str,
) -> Result<UnlinkOutcome, LinkError> {
    validate_name(name)?;
    let rel = format!(".claude/skills/{name}");
    let link_path = root.join(&rel);
    let meta = match fs::symlink_metadata(&link_path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(UnlinkOutcome::NotLinked),
        Err(e) => return Err(LinkError::Io(format!("Can't inspect {rel}: {e}."))),
        Ok(m) => m,
    };
    if !meta.file_type().is_symlink() {
        return Ok(UnlinkOutcome::NotLinked);
    }
    let expected = expected_target(name);
    if fs::read_link(&link_path).ok().as_deref() != Some(expected.as_path()) {
        return Ok(UnlinkOutcome::NotLinked);
    }

    let git = ensure_real_git_dir(root)?;
    let tracked = read_tracked(&git)?;
    if tracked.covers(&rel) {
        return Ok(UnlinkOutcome::NotLinked);
    }
    let Some(current) = read_exclude(&git)? else {
        return Ok(UnlinkOutcome::NotLinked);
    };
    if !listed_in_exclude(&current).contains(&rel) {
        return Ok(UnlinkOutcome::NotLinked);
    }

    fs::remove_file(&link_path).map_err(|e| LinkError::Io(format!("Can't remove {rel}: {e}.")))?;

    let entry = format!("/{rel}");
    if let Some(next) = exclude_without(&current, &entry) {
        write_atomic(&git.join("info/exclude"), next.as_bytes(), None)
            .map_err(|e| LinkError::Io(format!("Can't update .git/info/exclude: {e}.")))?;
    }

    Ok(UnlinkOutcome::Unlinked)
}

#[cfg(test)]
mod tests {
    use std::process::Command;

    use super::*;

    fn git(dir: &Path, args: &[&str]) -> String {
        let out = Command::new("git")
            .current_dir(dir)
            .args(["-c", "user.name=t", "-c", "user.email=t@example.invalid"])
            .args(args)
            .output()
            .unwrap();
        assert!(out.status.success(), "git {args:?}: {out:?}");
        String::from_utf8(out.stdout).unwrap()
    }

    fn init_project(dir: &Path, skills: &[&str]) {
        fs::create_dir_all(dir).unwrap();
        git(dir, &["init", "-q", "-b", "main"]);
        for name in skills {
            let p = dir.join(".agents/skills").join(name).join("SKILL.md");
            fs::create_dir_all(p.parent().unwrap()).unwrap();
            fs::write(p, format!("---\nname: {name}\ndescription: Test\n---\n")).unwrap();
        }
        git(dir, &["add", "-A"]);
        git(dir, &["commit", "-q", "-m", "init"]);
    }

    #[test]
    fn links_excludes_is_idempotent_and_unlinks_cleanly() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("shop");
        init_project(&proj, &["labels"]);
        let exclude = proj.join(".git/info/exclude");
        fs::create_dir_all(exclude.parent().unwrap()).unwrap();
        fs::write(&exclude, "# local ignores\n*.tmp\n").unwrap();

        assert_eq!(
            project_claude_link_state(&proj, "labels"),
            ClaudeLinkState::Linkable
        );
        assert!(!has_origin_remote(&proj));

        // Link creates exclude entry and relative symlink; git status stays clean.
        assert_eq!(
            link_project_skill_for_claude(&proj, "labels").unwrap(),
            LinkOutcome::Linked
        );
        let link = proj.join(".claude/skills/labels");
        assert_eq!(
            fs::read_link(&link).unwrap(),
            PathBuf::from("../../.agents/skills/labels")
        );
        assert!(link.join("SKILL.md").is_file());
        let exclude_text = fs::read_to_string(&exclude).unwrap();
        assert!(exclude_text.contains("# local ignores\n*.tmp\n"));
        assert!(exclude_text.contains(&format!(
            "{EXCLUDE_BEGIN}\n/.claude/skills/labels\n{EXCLUDE_END}"
        )));
        assert_eq!(git(&proj, &["status", "--porcelain"]), "");
        assert_eq!(
            project_claude_link_state(&proj, "labels"),
            ClaudeLinkState::Linked
        );

        // Idempotent: second link writes nothing (mtime unchanged).
        let mtime = fs::metadata(&exclude).unwrap().modified().unwrap();
        assert_eq!(
            link_project_skill_for_claude(&proj, "labels").unwrap(),
            LinkOutcome::AlreadyLinked
        );
        assert_eq!(fs::metadata(&exclude).unwrap().modified().unwrap(), mtime);

        // Unlink removes symlink and exclude line while preserving user's own ignores.
        assert_eq!(
            unlink_project_skill_for_claude(&proj, "labels").unwrap(),
            UnlinkOutcome::Unlinked
        );
        assert!(fs::symlink_metadata(&link).is_err());
        let after = fs::read_to_string(&exclude).unwrap();
        assert_eq!(after, "# local ignores\n*.tmp\n");
        assert_eq!(
            project_claude_link_state(&proj, "labels"),
            ClaudeLinkState::Linkable
        );

        // Unlink again is a no-op.
        assert_eq!(
            unlink_project_skill_for_claude(&proj, "labels").unwrap(),
            UnlinkOutcome::NotLinked
        );
    }

    #[test]
    fn refuses_git_tracked_paths_and_leaves_them_untouched() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("shop");
        init_project(&proj, &["team"]);

        // Commit a tracked symlink at .claude/skills/team.
        fs::create_dir_all(proj.join(".claude/skills")).unwrap();
        std::os::unix::fs::symlink(
            "../../.agents/skills/team",
            proj.join(".claude/skills/team"),
        )
        .unwrap();
        git(&proj, &["add", ".claude/skills/team"]);
        git(&proj, &["commit", "-q", "-m", "track link"]);

        assert_eq!(
            project_claude_link_state(&proj, "team"),
            ClaudeLinkState::Blocked(ClaudeLinkBlock::Tracked)
        );
        assert_eq!(
            link_project_skill_for_claude(&proj, "team"),
            Err(LinkError::Tracked)
        );

        // Even if someone manually listed it in exclude, unlink refuses to delete a tracked link.
        let exclude = proj.join(".git/info/exclude");
        fs::create_dir_all(exclude.parent().unwrap()).unwrap();
        fs::write(
            &exclude,
            format!("{EXCLUDE_BEGIN}\n/.claude/skills/team\n{EXCLUDE_END}\n"),
        )
        .unwrap();
        assert_eq!(
            unlink_project_skill_for_claude(&proj, "team").unwrap(),
            UnlinkOutcome::NotLinked
        );
        assert!(fs::symlink_metadata(proj.join(".claude/skills/team")).is_ok());

        // Also refuses when a file inside .claude/skills/<name>/ is tracked across index versions 2, 3, 4.
        init_project(&tmp.path().join("shop2"), &["nested"]);
        let proj2 = tmp.path().join("shop2");
        let nested = proj2.join(".claude/skills/nested/SKILL.md");
        fs::create_dir_all(nested.parent().unwrap()).unwrap();
        fs::write(&nested, "tracked").unwrap();
        git(&proj2, &["add", "-A"]);
        for v in ["2", "3", "4"] {
            git(&proj2, &["update-index", "--index-version", v]);
            assert_eq!(
                link_project_skill_for_claude(&proj2, "nested"),
                Err(LinkError::Tracked),
                "index version {v}"
            );
        }
    }

    #[test]
    fn refuses_foreign_folders_files_and_symlinks_without_modifying_them() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("shop");
        init_project(&proj, &["real-dir", "foreign-link"]);

        // Real folder in the way.
        let real = proj.join(".claude/skills/real-dir");
        fs::create_dir_all(&real).unwrap();
        fs::write(real.join("notes.txt"), "mine").unwrap();
        assert_eq!(
            project_claude_link_state(&proj, "real-dir"),
            ClaudeLinkState::Blocked(ClaudeLinkBlock::Exists)
        );
        assert!(matches!(
            link_project_skill_for_claude(&proj, "real-dir"),
            Err(LinkError::Conflict(_))
        ));
        assert_eq!(fs::read_to_string(real.join("notes.txt")).unwrap(), "mine");

        // Foreign symlink in the way.
        let foreign = proj.join(".claude/skills/foreign-link");
        std::os::unix::fs::symlink("/somewhere/else", &foreign).unwrap();
        assert_eq!(
            project_claude_link_state(&proj, "foreign-link"),
            ClaudeLinkState::Blocked(ClaudeLinkBlock::Exists)
        );
        assert!(matches!(
            link_project_skill_for_claude(&proj, "foreign-link"),
            Err(LinkError::Conflict(_))
        ));
        assert_eq!(
            fs::read_link(&foreign).unwrap(),
            PathBuf::from("/somewhere/else")
        );
        // Unlink also refuses foreign symlink.
        assert_eq!(
            unlink_project_skill_for_claude(&proj, "foreign-link").unwrap(),
            UnlinkOutcome::NotLinked
        );
        assert_eq!(
            fs::read_link(&foreign).unwrap(),
            PathBuf::from("/somewhere/else")
        );
    }

    #[test]
    fn unlink_refuses_unlisted_symlink_and_preserves_other_exclude_entries() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("shop");
        init_project(&proj, &["a", "b"]);

        // Symlink created outside Mixtape (not in exclude block) is never removed by unlink.
        fs::create_dir_all(proj.join(".claude/skills")).unwrap();
        std::os::unix::fs::symlink("../../.agents/skills/a", proj.join(".claude/skills/a"))
            .unwrap();
        assert_eq!(
            unlink_project_skill_for_claude(&proj, "a").unwrap(),
            UnlinkOutcome::NotLinked
        );
        assert!(fs::symlink_metadata(proj.join(".claude/skills/a")).is_ok());

        // Preserves /CLAUDE.local.md in the shared Mixtape block when unlinking skill b.
        let exclude = proj.join(".git/info/exclude");
        fs::create_dir_all(exclude.parent().unwrap()).unwrap();
        fs::write(
            &exclude,
            format!("{EXCLUDE_BEGIN}\n/CLAUDE.local.md\n{EXCLUDE_END}\n"),
        )
        .unwrap();
        assert_eq!(
            link_project_skill_for_claude(&proj, "b").unwrap(),
            LinkOutcome::Linked
        );
        assert_eq!(
            unlink_project_skill_for_claude(&proj, "b").unwrap(),
            UnlinkOutcome::Unlinked
        );
        assert_eq!(
            fs::read_to_string(&exclude).unwrap(),
            format!("{EXCLUDE_BEGIN}\n/CLAUDE.local.md\n{EXCLUDE_END}\n")
        );
    }

    #[test]
    fn rejects_invalid_names_missing_skills_and_non_git_dirs() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("shop");
        init_project(&proj, &["good"]);

        for bad in ["", "../escape", "a/b", ".hidden", "BadName"] {
            assert!(matches!(
                link_project_skill_for_claude(&proj, bad),
                Err(LinkError::InvalidName(_))
            ));
            assert!(matches!(
                unlink_project_skill_for_claude(&proj, bad),
                Err(LinkError::InvalidName(_))
            ));
        }
        assert_eq!(
            link_project_skill_for_claude(&proj, "missing"),
            Err(LinkError::MissingSkill)
        );

        let not_git = tmp.path().join("plain");
        fs::create_dir_all(not_git.join(".agents/skills/good")).unwrap();
        fs::write(not_git.join(".agents/skills/good/SKILL.md"), "x").unwrap();
        assert_eq!(
            link_project_skill_for_claude(&not_git, "good"),
            Err(LinkError::NotGitRepo)
        );

        // Origin remote detection.
        git(
            &proj,
            &[
                "remote",
                "add",
                "origin",
                "https://example.test/me/shop.git",
            ],
        );
        assert!(has_origin_remote(&proj));
    }
}
