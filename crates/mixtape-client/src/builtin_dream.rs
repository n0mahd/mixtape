//! Built-in `dream` skill carried by `mixtaped` while Memory Dreaming is enabled in the
//! signed update (`mixtape/dream.toml`).
//!
//! When `enabled = true` in a valid `mixtape/dream.toml`, `mixtaped` materializes
//! `~/.local/share/mixtape/builtin-skills/dream/SKILL.md` (mode `0444`, rewritten only when
//! bytes differ so idle passes write nothing) and registers it in `desired.skills` unless
//! the owner already has their own `skills/dream` in Knowledge (owner's skill always wins).
//!
//! When `enabled = false`, invalid, or absent, the built-in `dream` skill is not added to
//! `desired.skills` and any previously materialized `~/.local/share/mixtape/builtin-skills/dream`
//! folder is removed cleanly on a real pass.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};

use mixtape_core::dream::{DREAM_FILE, DreamConfig};

use crate::config::Paths;
use crate::desired::Desired;

/// The built-in dreaming skill's name and folder name.
pub const NAME: &str = "dream";

/// This build's generalized `SKILL.md`.
pub const SKILL_MD: &str = include_str!("../assets/dream-skill/SKILL.md");

/// Parses and validates `mixtape/dream.toml` from the signed Knowledge copy.
/// Returns `None` when absent, unreadable, malformed, or invalid.
#[must_use]
pub fn config(knowledge: Option<&Path>) -> Option<DreamConfig> {
    knowledge
        .and_then(|k| fs::read_to_string(k.join(DREAM_FILE)).ok())
        .and_then(|text| toml::from_str::<DreamConfig>(&text).ok())
        .filter(|cfg| cfg.validate().is_ok())
}

/// Whether Memory Dreaming is enabled in the signed Knowledge copy (`mixtape/dream.toml`).
#[must_use]
pub fn enabled(knowledge: Option<&Path>) -> bool {
    config(knowledge).is_some_and(|cfg| cfg.enabled)
}

/// The skill's folder under `Paths::builtin_skills`.
#[must_use]
pub fn skill_folder(builtin_skills: &Path) -> PathBuf {
    builtin_skills.join(NAME)
}

/// Writes `bytes` to `file` (mode `mode`) unless it already holds them. True when it wrote.
fn ensure(file: &Path, bytes: &[u8], mode: u32) -> io::Result<bool> {
    if fs::read(file).is_ok_and(|b| b == bytes) {
        return Ok(false);
    }
    if let Some(dir) = file.parent() {
        fs::create_dir_all(dir)?;
    }
    crate::fsx::write_atomic(file, bytes, Some(mode))?;
    Ok(true)
}

/// Removes the materialized built-in `dream` skill folder if it exists.
/// Does nothing (writes nothing) when already absent.
fn remove_folder(folder: &Path) -> io::Result<()> {
    match fs::symlink_metadata(folder) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(e),
        Ok(meta) if meta.is_dir() && !meta.file_type().is_symlink() => fs::remove_dir_all(folder),
        Ok(_) => fs::remove_file(folder),
    }
}

/// Adds the built-in `dream` skill to `desired` while Memory Dreaming is enabled in
/// `knowledge`, unless the owner already has their own `skills/dream`.
///
/// With `write = true`, materializes `builtin_skills/dream/SKILL.md` (mode `0444`) when
/// enabled and removes it cleanly when disabled or shadowed by the owner's own skill.
/// With `write = false` (dry run or preview), nothing is written or deleted.
pub fn add(
    paths: &Paths,
    knowledge: Option<&Path>,
    desired: &mut Desired,
    write: bool,
    problems: &mut Vec<String>,
) {
    let folder = skill_folder(&paths.builtin_skills);
    if !enabled(knowledge) {
        if write && let Err(e) = remove_folder(&folder) {
            problems.push(format!(
                "couldn't remove the built-in {NAME} skill in {}: {e}",
                folder.display()
            ));
        }
        return;
    }
    if desired.skills.contains_key(NAME) {
        if write && let Err(e) = remove_folder(&folder) {
            problems.push(format!(
                "couldn't remove the unused built-in {NAME} skill in {}: {e}",
                folder.display()
            ));
        }
        return;
    }
    match write.then(|| ensure(&folder.join("SKILL.md"), SKILL_MD.as_bytes(), 0o444)) {
        Some(Err(e)) => problems.push(format!(
            "couldn't write the built-in {NAME} skill in {}: {e}",
            folder.display()
        )),
        _ => {
            desired.skills.insert(NAME.to_owned(), folder);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt as _;

    fn write_dream_toml(dir: &Path, body: &str) {
        fs::create_dir_all(dir.join("mixtape")).unwrap();
        fs::write(dir.join(DREAM_FILE), body).unwrap();
    }

    #[test]
    fn skill_has_valid_frontmatter_key_sections_and_zero_scanner_flags() {
        let front = SKILL_MD.split("---").nth(1).unwrap();
        assert!(front.contains("\nname: dream\n"), "{front}");
        assert!(front.contains("description:"), "{front}");

        for needle in [
            "Light",
            "Deep",
            "mixtape_status",
            "list_review_items",
            "list_proposals",
            "list_memory",
            "upsert_memory",
            "memory/hosts/",
            "memory/projects/",
            "YYYY-MM-DD",
            "AGENTS.md",
            "SKILL.md",
        ] {
            assert!(SKILL_MD.contains(needle), "missing {needle}");
        }

        let flags = mixtape_core::scan::scan(SKILL_MD, mixtape_core::scan::Format::Markdown);
        assert!(
            flags.is_empty(),
            "built-in dream SKILL.md must pass Mixtape's own content scanner with zero flags: {flags:?}"
        );
    }

    #[test]
    fn enabled_installs_disabled_removes_and_owner_skill_wins() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let knowledge = tmp.path().join("k");
        let mut problems = Vec::new();

        // Missing dream.toml -> disabled, writes nothing.
        let mut d = Desired::default();
        add(&paths, Some(&knowledge), &mut d, true, &mut problems);
        assert!(d.skills.is_empty());
        assert!(!paths.builtin_skills.exists());

        // Disabled dream.toml -> adds nothing, writes nothing.
        write_dream_toml(&knowledge, "enabled = false\n");
        let mut d = Desired::default();
        add(&paths, Some(&knowledge), &mut d, true, &mut problems);
        assert!(d.skills.is_empty());
        assert!(!paths.builtin_skills.exists());

        // Enabled + dry run -> plans skill, writes nothing.
        write_dream_toml(&knowledge, "enabled = true\n");
        let mut dry = Desired::default();
        add(&paths, Some(&knowledge), &mut dry, false, &mut problems);
        assert_eq!(dry.skills[NAME], skill_folder(&paths.builtin_skills));
        assert!(!paths.builtin_skills.exists(), "dry run writes nothing");

        // Enabled + real write -> creates read-only 0444 SKILL.md.
        let mut d = Desired::default();
        add(&paths, Some(&knowledge), &mut d, true, &mut problems);
        assert!(problems.is_empty(), "{problems:?}");
        let folder = skill_folder(&paths.builtin_skills);
        assert_eq!(d.skills[NAME], folder);
        let file = folder.join("SKILL.md");
        let meta = fs::metadata(&file).unwrap();
        assert_eq!(meta.permissions().mode() & 0o777, 0o444);
        assert_eq!(fs::read_to_string(&file).unwrap(), SKILL_MD);

        // Second pass with same bytes writes nothing (mtime unchanged).
        let mtime = meta.modified().unwrap();
        let mut d2 = Desired::default();
        add(&paths, Some(&knowledge), &mut d2, true, &mut problems);
        assert_eq!(fs::metadata(&file).unwrap().modified().unwrap(), mtime);

        // Disabled -> removes builtin_skills/dream cleanly.
        write_dream_toml(&knowledge, "enabled = false\n");
        let mut d3 = Desired::default();
        add(&paths, Some(&knowledge), &mut d3, true, &mut problems);
        assert!(problems.is_empty(), "{problems:?}");
        assert!(d3.skills.is_empty());
        assert!(!folder.exists(), "built-in dream folder removed when off");

        // Owner's own skills/dream always wins.
        write_dream_toml(&knowledge, "enabled = true\n");
        let mut own = Desired::default();
        own.skills.insert(NAME.to_owned(), tmp.path().join("mine"));
        add(&paths, Some(&knowledge), &mut own, true, &mut problems);
        assert!(problems.is_empty(), "{problems:?}");
        assert_eq!(own.skills[NAME], tmp.path().join("mine"));
        assert!(!folder.exists(), "owner skill suppresses built-in write");

        // Invalid dream.toml is treated as off.
        assert!(!enabled(None));
        write_dream_toml(&knowledge, "enabled = true\nsession_threshold = 0\n");
        assert!(!enabled(Some(&knowledge)));
        write_dream_toml(&knowledge, "enabled = \"yes\"\n");
        assert!(!enabled(Some(&knowledge)));
    }
}
