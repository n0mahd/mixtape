//! Carries out a plan. Each step re-checks what it is about to touch, so a folder or
//! file that appeared since planning is never replaced. A step that keeps a copy of what
//! it replaces ([`crate::keep`]) writes the copy first and, if it can't, changes nothing.

use std::fs;
use std::io;
use std::os::unix::fs::symlink;
use std::path::{Path, PathBuf};

use mixtape_harness::instructions::contained;

use crate::fsx;
use crate::keep::Keeper;
use crate::plan::{Action, Plan};
use crate::tree::Held;

/// What applying a plan did.
#[derive(Clone, Debug, Default)]
pub struct Applied<'a> {
    /// The actions carried out.
    pub done: Vec<&'a crate::plan::Action>,
    /// What failed, in words; nothing of it was changed.
    pub failed: Vec<String>,
    /// Each original kept, and where its copy is.
    pub kept: Vec<(PathBuf, PathBuf)>,
}

/// Keeps a copy of the file at `path` as it is now, execute bit and all, before it is
/// re-checked and changed.
fn keep_file(keeper: &Keeper, path: &Path, kept: &mut Vec<(PathBuf, PathBuf)>) -> io::Result<()> {
    use std::os::unix::fs::PermissionsExt as _;
    let bytes = read_small_bytes(path)?;
    let executable = fs::symlink_metadata(path)?.permissions().mode() & 0o111 != 0;
    let copy = keeper
        .file(path, &bytes, executable)
        .map_err(|e| not_kept(&e))?;
    kept.push((path.to_path_buf(), copy));
    Ok(())
}

/// Why a config file planned from other bytes was left as it is.
const NEXT_RUN: &str =
    "it changed since the plan was made, so it was left as it is; the next run plans again";

fn not_kept(e: &str) -> io::Error {
    io::Error::other(format!(
        "no copy of it could be kept ({e}), so it was left as it is"
    ))
}

fn is_link(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|m| m.file_type().is_symlink())
}

/// Only an empty real folder: `remove_dir` refuses one with anything in it.
fn remove_empty_dir(path: &Path) -> io::Result<()> {
    if !fs::symlink_metadata(path).is_ok_and(|m| m.is_dir()) {
        return Err(io::Error::other("it changed since the plan was made"));
    }
    fs::remove_dir(path)
}

/// Defense-in-depth guard for T3 Code isolated Antigravity profile paths: refuses any
/// write, link, or removal inside `.t3/userdata/providers/antigravity` if any ancestor is
/// a symlink or if the target is outside `<64-hex>/config/{hooks.json,AGENTS.md,mcp_config.json}`.
fn verify_t3_antigravity_target(home: &Path, action: &Action) -> io::Result<()> {
    let (Action::CreateLink { path, .. }
    | Action::ReplaceLink { path, .. }
    | Action::RemoveLink { path, .. }
    | Action::WriteFile { path, .. }
    | Action::RemoveFile { path, .. }
    | Action::WriteInstruction { path, .. }
    | Action::FileToLink { path, .. }
    | Action::LinkToFile { path, .. }) = action
    else {
        return Ok(());
    };
    let providers_rel = mixtape_fs::T3_ANTIGRAVITY_PROVIDERS_REL;
    let in_providers = path.starts_with(home.join(providers_rel))
        || fs::canonicalize(home).is_ok_and(|ch| path.starts_with(ch.join(providers_rel)));
    if !in_providers {
        return Ok(());
    }
    let parent = path.parent().unwrap_or(home);
    if !mixtape_fs::verify_t3_antigravity_config_dir(home, parent) {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "refusing to modify T3 Antigravity profile path behind a symlink or outside config/",
        ));
    }
    let allowed = matches!(
        path.file_name().and_then(|n| n.to_str()),
        Some("hooks.json" | "AGENTS.md" | "mcp_config.json")
    );
    if !allowed {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "refusing to modify private T3 Antigravity profile file",
        ));
    }
    Ok(())
}

fn step(
    action: &Action,
    home: &Path,
    keeper: &Keeper,
    kept: &mut Vec<(PathBuf, PathBuf)>,
) -> io::Result<()> {
    verify_t3_antigravity_target(home, action)?;
    let changed = || io::Error::other("it changed since the plan was made");
    match action {
        Action::CreateDir(dir) => fs::create_dir_all(dir),
        Action::CreateLink { path, target } => symlink(target, path),
        Action::ReplaceLink { path, to, .. } => {
            if !is_link(path) {
                return Err(changed());
            }
            fsx::replace_link(path, to)
        }
        Action::RemoveLink { path, .. } => {
            if !is_link(path) {
                return Err(changed());
            }
            fs::remove_file(path)
        }
        // The copy first, then the check, then the write, so the write follows the
        // check as closely as it can. Planned from other bytes (the agent saved a
        // setting meanwhile): left as it is now, and the next run plans from that.
        Action::WriteFile {
            path,
            was,
            bytes,
            keep,
            mode,
            ..
        } => write_planned(path, (was.as_deref(), bytes), *keep, *mode, (keeper, kept)),
        // Mixtape's own rendered copies: read-only, so an agent that saves through the link
        // fails rather than editing what the next run would replace.
        Action::Render {
            path,
            was,
            bytes,
            keep,
            ..
        } => write_planned(
            path,
            (was.as_deref(), bytes),
            *keep,
            Some(0o444),
            (keeper, kept),
        ),
        Action::RemoveFile { path, was, keep } | Action::RemoveRendered { path, was, keep } => {
            remove_planned(path, was, *keep, (keeper, kept))
        }
        Action::RemoveDir { path, .. } => remove_empty_dir(path),
        Action::AdoptDir {
            path,
            target,
            digest,
            keep,
        } => adopt_dir(path, target, digest, *keep, keeper, kept),
        Action::WriteInstruction {
            path,
            was,
            bytes,
            kept_in,
            imports,
            keep,
            ..
        } => {
            if *keep && was.is_some() {
                keep_file(keeper, path, kept)?;
            }
            if !still(path, was.as_deref())? {
                return Err(changed());
            }
            if let (Some(store), Some(was)) = (kept_in, was) {
                let mut holds = read_small(store)?;
                holds.push('\n');
                holds.push_str(&String::from_utf8_lossy(bytes));
                let mixtape_import = |l: &str| imports.iter().any(|i| i == l);
                if !contained(&String::from_utf8_lossy(was), &holds, mixtape_import) {
                    return Err(io::Error::other(
                        "the global instructions no longer hold all its text, so it was kept",
                    ));
                }
            }
            fsx::write_atomic(path, bytes, None)
        }
        Action::FileToLink {
            path,
            was,
            target,
            keep,
        } => file_to_link(path, was, target, *keep, (keeper, kept)),
        Action::LinkToFile {
            path,
            target,
            bytes,
        } => link_to_file(path, target, bytes),
        Action::SyncInstructionBridges {
            project_root,
            desired,
            ..
        } => mixtape_fs::instruction_links::sync_project_instruction_bridges(project_root, desired)
            .map(|_| ())
            .map_err(|e| io::Error::other(e.to_string())),
    }
}

/// Replaces a regular file at `path` (holding `was`, whose text is all in `target`) with
/// a symlink to `target`, keeping a copy first when `keep`.
fn file_to_link(
    path: &Path,
    was: &[u8],
    target: &Path,
    keep: bool,
    (keeper, kept): (&Keeper, &mut Vec<(PathBuf, PathBuf)>),
) -> io::Result<()> {
    let changed = || io::Error::other("it changed since the plan was made");
    if keep {
        keep_file(keeper, path, kept)?;
    }
    if !still(path, Some(was))? {
        return Err(changed());
    }
    // Planned without a copy only because the target held these very bytes, so it
    // still must (a subagent definition identical to Mixtape's).
    if !keep && read_small_bytes(target)? != was {
        return Err(changed());
    }
    if !contained(&String::from_utf8_lossy(was), &read_small(target)?, |_| {
        false
    }) {
        return Err(io::Error::other(
            "the global instructions no longer hold all its text, so it was kept",
        ));
    }
    // A temp link renamed over the file: never a moment without either.
    fsx::replace_link(path, target)
}

/// Replaces a Mixtape-managed symlink at `path` (still pointing to `target`) with a
/// regular file holding `bytes`, atomically via rename.
fn link_to_file(path: &Path, target: &Path, bytes: &[u8]) -> io::Result<()> {
    let changed = || io::Error::other("it changed since the plan was made");
    if !is_link(path) {
        return Err(changed());
    }
    let parent = path.parent().unwrap_or_else(|| Path::new("/"));
    let cur = fs::read_link(path)?;
    if crate::plan::normalize(&parent.join(&cur)) != *target {
        return Err(changed());
    }
    fsx::write_atomic(path, bytes, None)
}

/// Writes `bytes` (`mode`, or the file's own) over a file planned from `was`, keeping a
/// copy of the current file first when `keep`.
fn write_planned(
    path: &Path,
    (was, bytes): (Option<&[u8]>, &[u8]),
    keep: bool,
    mode: Option<u32>,
    (keeper, kept): (&Keeper, &mut Vec<(PathBuf, PathBuf)>),
) -> io::Result<()> {
    if keep && was.is_some() {
        keep_file(keeper, path, kept)?;
    }
    if !still(path, was)? {
        return Err(io::Error::other(NEXT_RUN));
    }
    fsx::write_atomic(path, bytes, mode)
}

/// Removes a file planned from `was`, keeping a copy of the current file first when `keep`.
fn remove_planned(
    path: &Path,
    was: &[u8],
    keep: bool,
    (keeper, kept): (&Keeper, &mut Vec<(PathBuf, PathBuf)>),
) -> io::Result<()> {
    if keep {
        keep_file(keeper, path, kept)?;
    }
    if !still(path, Some(was))? {
        return Err(io::Error::other(NEXT_RUN));
    }
    fs::remove_file(path)
}

/// Swaps the folder at `path` for a link to `target`, only if it still holds exactly what
/// was planned and all of it is in `target` as planned: byte for byte, or (`keep`) with
/// only an execute bit differing, and then a copy is kept first. The folder is first moved
/// aside in one rename, so nothing can change it between the check and the removal; on any
/// doubt it goes back where it was, or, when something else is at its path by then, it is
/// kept through `keeper` rather than left aside.
fn adopt_dir(
    path: &Path,
    target: &Path,
    digest: &str,
    keep: bool,
    keeper: &Keeper,
    kept: &mut Vec<(PathBuf, PathBuf)>,
) -> io::Result<()> {
    if !fs::symlink_metadata(path).is_ok_and(|m| m.is_dir()) {
        return Err(io::Error::other("it changed since the plan was made"));
    }
    let aside = fsx::temp_beside(path)?;
    fs::rename(path, &aside)?;
    let checked = crate::tree::exact(&aside)
        .filter(|(_, now)| now == digest)
        .map(|(tree, _)| {
            let held = crate::tree::held_by(&tree, target);
            (tree, held)
        });
    let as_planned = |held: Held| held == Held::Exactly || (keep && held == Held::Bytes);
    let Some((tree, _)) = checked.filter(|(_, held)| as_planned(*held)) else {
        return Err(put_back(
            path,
            &aside,
            keeper,
            kept,
            io::Error::other("it changed since the plan was made"),
        ));
    };
    if keep {
        match keeper.folder(path, &tree) {
            Ok(copy) => kept.push((path.to_path_buf(), copy)),
            Err(e) => return Err(put_back(path, &aside, keeper, kept, not_kept(&e))),
        }
    }
    if let Err(e) = symlink(target, path) {
        return Err(put_back(path, &aside, keeper, kept, e));
    }
    // Removes the folder's own entries; links inside would not be followed, and there
    // are none (`exact` refused those).
    fs::remove_dir_all(&aside)
}

/// Puts a folder moved aside back at `path`. When something else is there now, the folder
/// is kept through `keeper` and then removed, so no original is ever left aside; if even
/// that fails, `e` says where it is.
fn put_back(
    path: &Path,
    aside: &Path,
    keeper: &Keeper,
    kept: &mut Vec<(PathBuf, PathBuf)>,
    e: io::Error,
) -> io::Error {
    if fs::symlink_metadata(path).is_err() && fs::rename(aside, path).is_ok() {
        return e;
    }
    let copy = mixtape_fs::library::read_tree(aside)
        .map_err(|e| e.to_string())
        .and_then(|tree| keeper.folder(path, &tree));
    let shown = |p: &Path| crate::display(keeper.home(), p);
    match copy {
        Ok(copy) => {
            let at = shown(&copy);
            kept.push((path.to_path_buf(), copy));
            let still_aside = fs::remove_dir_all(aside)
                .err()
                .map_or_else(String::new, |_| {
                    format!(" (and is still at {})", shown(aside))
                });
            io::Error::other(format!(
                "{e}; something else is at its path now, so the folder was kept as {at}{still_aside}"
            ))
        }
        Err(_) => io::Error::other(format!(
            "{e}; something else is at its path now, so the folder is at {}",
            shown(aside)
        )),
    }
}

const MAX_INSTRUCTION: u64 = 1024 * 1024;

/// Whether `path` still is what the plan saw: these bytes in a regular file, or (`None`)
/// nothing at all.
fn still(path: &Path, was: Option<&[u8]>) -> io::Result<bool> {
    match (fs::symlink_metadata(path), was) {
        (Err(e), None) if e.kind() == io::ErrorKind::NotFound => Ok(true),
        (Err(e), _) if e.kind() != io::ErrorKind::NotFound => Err(e),
        (Ok(m), Some(was)) if m.is_file() && m.len() == was.len() as u64 => {
            Ok(fs::read(path)? == was)
        }
        _ => Ok(false),
    }
}

/// A small regular file's bytes, read without following a link at its own path.
fn read_small_bytes(path: &Path) -> io::Result<Vec<u8>> {
    let m = fs::symlink_metadata(path)?;
    if !m.is_file() || m.len() > MAX_INSTRUCTION {
        return Err(io::Error::other(format!(
            "{} isn't a small regular file",
            path.display()
        )));
    }
    fs::read(path)
}

/// A small regular file's text, read without following a link at its own path.
fn read_small(path: &Path) -> io::Result<String> {
    String::from_utf8(read_small_bytes(path)?).map_err(io::Error::other)
}

/// Applies every action in order, keeping copies through `keeper`.
#[must_use]
pub fn apply<'a>(plan: &'a Plan, home: &Path, keeper: &Keeper) -> Applied<'a> {
    let mut applied = Applied::default();
    for action in &plan.actions {
        match step(action, home, keeper, &mut applied.kept) {
            Ok(()) => applied.done.push(action),
            Err(e) => applied.failed.push(format!(
                "couldn't {}: {e}",
                action.describe(home, keeper.root())
            )),
        }
    }
    applied
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_folder_that_cant_go_back_is_kept_not_left_aside() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let path = home.join(".claude/projects/x/memory");
        let aside = fsx::temp_beside(&path).unwrap();
        fs::create_dir_all(&aside).unwrap();
        fs::write(aside.join("note.md"), "mine\n").unwrap();
        // Something made a new folder at the path in the middle of the swap.
        fs::create_dir_all(&path).unwrap();
        let keeper = Keeper::new(&home.join("replaced"), home, 0);
        let mut kept = Vec::new();
        let e = put_back(
            &path,
            &aside,
            &keeper,
            &mut kept,
            io::Error::other("changed"),
        );
        assert!(
            e.to_string().starts_with("changed; something else is at its path now, so the folder was kept as ~/replaced/1970-01-01/.claude/projects/x/memory"),
            "{e}"
        );
        assert!(fs::symlink_metadata(&aside).is_err(), "not left aside");
        let [(original, copy)] = &kept[..] else {
            panic!("{kept:?}")
        };
        assert_eq!(original, &path);
        assert_eq!(fs::read_to_string(copy.join("note.md")).unwrap(), "mine\n");

        // With nothing there, it simply goes back.
        let aside = fsx::temp_beside(&path).unwrap();
        fs::remove_dir(&path).unwrap();
        fs::create_dir_all(&aside).unwrap();
        let e = put_back(
            &path,
            &aside,
            &keeper,
            &mut kept,
            io::Error::other("changed"),
        );
        assert_eq!(e.to_string(), "changed");
        assert!(path.is_dir() && fs::symlink_metadata(&aside).is_err());
    }
}
