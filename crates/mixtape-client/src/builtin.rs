//! Skills mxtp carries itself: the `mixtape` skill, which tells any agent to change the
//! owner's setup on the hub (MCP server or `mxtp` CLI) rather than in local copies.
//!
//! It lives read-only (0444) in `~/.local/share/mixtape/builtin-skills/mixtape/SKILL.md`,
//! written only when it is missing or this build carries different bytes (an idle pass
//! writes nothing, decision 0042), and is linked into agents like any skill of the
//! owner's. The owner's own skill named `mixtape` wins; `placements.toml` and this
//! machine's switches turn it off like any other.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};

use crate::desired::Desired;

/// The skill's name, which is also its folder's.
pub const NAME: &str = "mixtape";

/// This build's `SKILL.md`.
pub const SKILL_MD: &str = include_str!("../assets/mixtape-skill/SKILL.md");

/// The skill's folder under `root` (`Paths::builtin_skills`).
#[must_use]
pub fn folder(root: &Path) -> PathBuf {
    root.join(NAME)
}

/// Writes the skill under `root` unless it is already there with these bytes. True when
/// it wrote.
///
/// # Errors
/// The folder or file couldn't be written.
pub fn ensure(root: &Path) -> io::Result<bool> {
    let dir = folder(root);
    let file = dir.join("SKILL.md");
    if fs::read(&file).is_ok_and(|b| b == SKILL_MD.as_bytes()) {
        return Ok(false);
    }
    fs::create_dir_all(&dir)?;
    crate::fsx::write_atomic(&file, SKILL_MD.as_bytes(), Some(0o444))?;
    Ok(true)
}

/// Adds the built-in skill to `desired` unless the owner has their own of that name.
/// With `write`, its file is put in place first; without (a dry run, a preview), nothing
/// is written and the plan shows the link the next run makes. A write that fails is said
/// and the skill left out, so a pass never links to a missing folder.
pub fn add(root: &Path, desired: &mut Desired, write: bool, problems: &mut Vec<String>) {
    if desired.skills.contains_key(NAME) {
        return;
    }
    if write && let Err(e) = ensure(root) {
        problems.push(format!(
            "couldn't write the built-in {NAME} skill in {}: {e}",
            root.display()
        ));
        return;
    }
    desired.skills.insert(NAME.to_owned(), folder(root));
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt as _;

    #[test]
    fn the_skill_names_itself_and_says_where_changes_go() {
        let front = SKILL_MD.split("---").nth(1).unwrap();
        assert!(front.contains("\nname: mixtape\n"), "{front}");
        assert!(front.contains("description: Manage the user's shared Mixtape setup"));
        for needle in [
            "upsert_skill",
            "add_skill_from_github",
            "request_secret_link",
            "mxtp skills add",
            "mxtp mcp secrets set",
            "{secret:",
        ] {
            assert!(SKILL_MD.contains(needle), "missing {needle}");
        }
        assert!(SKILL_MD.lines().count() <= 90);
    }

    #[test]
    fn written_once_read_only_and_rewritten_only_when_changed() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().join("builtin-skills");
        assert!(ensure(&root).unwrap());
        let file = folder(&root).join("SKILL.md");
        let meta = fs::metadata(&file).unwrap();
        assert_eq!(meta.permissions().mode() & 0o777, 0o444);
        let mtime = meta.modified().unwrap();
        assert!(!ensure(&root).unwrap(), "same bytes: nothing written");
        assert_eq!(fs::metadata(&file).unwrap().modified().unwrap(), mtime);
        // Older bytes (an earlier build's) are replaced.
        crate::fsx::write_atomic(&file, b"old", Some(0o444)).unwrap();
        assert!(ensure(&root).unwrap());
        assert_eq!(fs::read_to_string(&file).unwrap(), SKILL_MD);
    }

    #[test]
    fn the_owners_own_mixtape_skill_wins_and_a_dry_run_writes_nothing() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().join("builtin-skills");
        let mut problems = Vec::new();

        let mut own = Desired::default();
        own.skills.insert(NAME.to_owned(), tmp.path().join("mine"));
        add(&root, &mut own, true, &mut problems);
        assert_eq!(own.skills[NAME], tmp.path().join("mine"));
        assert!(
            !root.exists(),
            "nothing written when the owner has their own"
        );

        let mut dry = Desired::default();
        add(&root, &mut dry, false, &mut problems);
        assert_eq!(dry.skills[NAME], folder(&root), "planned");
        assert!(!root.exists(), "but not written");

        let mut d = Desired::default();
        add(&root, &mut d, true, &mut problems);
        assert_eq!(d.skills[NAME], folder(&root));
        assert!(problems.is_empty(), "{problems:?}");
    }
}
