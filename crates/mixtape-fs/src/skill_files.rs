//! One file of a skill's folder: reading it for the editor, saving it, adding, renaming
//! and deleting it. The hub's change flow (`mixtape-web::change`) runs these inside its git
//! lock; nothing here knows about HTTP or git.
//!
//! The rules, checked by every function before it writes:
//! - a file path is plain and relative to the skill's folder: no `..`, no absolute path,
//!   no NUL, no `\`, no hidden name (so never `.git`), at most [`MAX_PATH_BYTES`];
//! - no folder on the way, and not the file itself, is a link (each one is looked at);
//! - text only: valid UTF-8 with no NUL byte, at most [`MAX_FILE_BYTES`];
//! - `SKILL.md` is never deleted or renamed, and nothing is renamed onto a file that exists;
//! - a save keeps the file's execute bit, a rename keeps it (it moves the same file), and
//!   a new file is never executable;
//! - a skill machines would install before the change still passes
//!   [`library::installable_folder`] after it.

use std::io::{self, Read as _};
use std::path::{Component, Path, PathBuf};

use cap_std::fs::PermissionsExt as _;

use crate::edit::content_hash;
use crate::library::{self, LibraryError};

/// The biggest skill file Mixtape opens in its editor or saves.
pub const MAX_FILE_BYTES: u64 = 256 * 1024;
/// The longest file path, relative to the skill's folder, Mixtape accepts.
pub const MAX_PATH_BYTES: usize = 512;
/// The file every skill keeps; only its own editor changes it.
pub const SKILL_MD: &str = "SKILL.md";

#[derive(Debug, PartialEq, Eq, thiserror::Error)]
pub enum FileError {
    #[error(
        "{0} isn't an allowed path. Use a plain path inside the skill, such as scripts/run.sh (no .., no leading /, no name starting with a dot)"
    )]
    BadPath(String),
    #[error("{0} is a link. Only real files can be changed")]
    Link(String),
    #[error("{0} isn't in this skill any more")]
    Missing(String),
    #[error("{0} already exists in this skill")]
    Exists(String),
    #[error("{0} isn't text (UTF-8 without NUL bytes), so it can't be edited here")]
    NotText(String),
    #[error("{0} would be over 256 KiB, the most the editor takes")]
    TooBig(String),
    #[error("SKILL.md can't be renamed or deleted: every skill needs one")]
    SkillMd,
    #[error("{0} changed since you opened it. Your text is below; copy what you need and reload")]
    Changed(String),
    #[error("Machines would stop installing this skill: {0}")]
    NotInstallable(String),
    #[error("{0}")]
    Io(String),
}

impl From<io::Error> for FileError {
    fn from(e: io::Error) -> Self {
        Self::Io(e.to_string())
    }
}

fn from_library(rel: &str, e: LibraryError) -> FileError {
    match e {
        LibraryError::Symlink(at) => FileError::Link(at),
        LibraryError::BadPath(_) => FileError::BadPath(rel.to_owned()),
        LibraryError::Missing(_) => FileError::Missing(rel.to_owned()),
        LibraryError::Exists(_) => FileError::Exists(rel.to_owned()),
        other => FileError::Io(other.to_string()),
    }
}

/// Checks a path the owner typed, relative to the skill's folder, and returns it plain
/// (`./a//b` is refused, not tidied, so what is shown is what is written).
///
/// # Errors
/// `BadPath` for anything but plain names separated by `/`.
pub fn check_path(rel: &str) -> Result<&Path, FileError> {
    let bad = || FileError::BadPath(rel.to_owned());
    if rel.is_empty()
        || rel.len() > MAX_PATH_BYTES
        || rel.contains(['\0', '\\', '\r', '\n'])
        || rel.starts_with('/')
        || rel.ends_with('/')
        || rel.contains("//")
    {
        return Err(bad());
    }
    let p = Path::new(rel);
    let plain = p.components().all(|c| match c {
        // Hidden names (`.git`, `.env`, Mixtape's own `.x.mixtape-tmp`) are never listed for a
        // skill, so Mixtape neither makes nor changes them.
        Component::Normal(n) => !n.to_string_lossy().starts_with('.'),
        _ => false,
    });
    // `a/./b` parses to plain components; refuse it by comparing the parts.
    let parts = rel.split('/').count() == p.components().count();
    if plain && parts { Ok(p) } else { Err(bad()) }
}

/// Checks text the owner wants saved.
///
/// # Errors
/// `NotText` with a NUL byte, `TooBig` over [`MAX_FILE_BYTES`].
pub fn check_text(rel: &str, text: &str) -> Result<(), FileError> {
    if text.contains('\0') {
        return Err(FileError::NotText(rel.to_owned()));
    }
    if text.len() as u64 > MAX_FILE_BYTES {
        return Err(FileError::TooBig(rel.to_owned()));
    }
    Ok(())
}

/// A file opened for the editor.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Opened {
    pub text: String,
    pub executable: bool,
    /// [`content_hash`] of `text`, so a save can refuse a file changed meanwhile.
    pub hash: String,
}

/// `folder/file` as one repo-relative path, both checked.
fn full(folder: &str, file: &str) -> Result<String, FileError> {
    let folder_ok = !folder.is_empty()
        && Path::new(folder)
            .components()
            .all(|c| matches!(c, Component::Normal(_)));
    if !folder_ok {
        return Err(FileError::BadPath(folder.to_owned()));
    }
    check_path(file)?;
    Ok(format!("{folder}/{file}"))
}

/// What is at `rel` inside `root`, with every component checked for links first.
fn look(root: &Path, rel: &str, file: &str) -> Result<Option<cap_std::fs::Metadata>, FileError> {
    let dir = library::open(root).map_err(|e| from_library(file, e))?;
    let rel_p = library::check_rel(rel).map_err(|_| FileError::BadPath(file.to_owned()))?;
    library::refuse_links_on_the_way(&dir, rel_p).map_err(|e| match e {
        LibraryError::Symlink(at) => FileError::Link(file_part(&at, rel, file)),
        other => from_library(file, other),
    })?;
    match dir.symlink_metadata(rel_p) {
        Ok(m) => Ok(Some(m)),
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(e.into()),
    }
}

/// The link's path as the owner knows it: relative to the skill's folder when inside it.
fn file_part(at: &str, rel: &str, file: &str) -> String {
    let folder = rel.strip_suffix(file).unwrap_or("");
    at.strip_prefix(folder).unwrap_or(at).to_owned()
}

/// The skill's folder itself must be a real folder (not a link) that exists.
fn check_folder(root: &Path, folder: &str) -> Result<(), FileError> {
    let dir = library::open(root).map_err(|e| from_library(folder, e))?;
    let rel = library::check_rel(folder).map_err(|_| FileError::BadPath(folder.to_owned()))?;
    library::refuse_links_on_the_way(&dir, rel).map_err(|e| from_library(folder, e))?;
    match dir.symlink_metadata(rel) {
        Ok(m) if m.is_dir() => Ok(()),
        _ => Err(FileError::Missing(folder.to_owned())),
    }
}

/// An existing regular file of the skill, not a link.
fn existing(root: &Path, folder: &str, file: &str) -> Result<(String, bool), FileError> {
    check_folder(root, folder)?;
    let rel = full(folder, file)?;
    match look(root, &rel, file)? {
        Some(m) if m.file_type().is_symlink() => Err(FileError::Link(file.to_owned())),
        Some(m) if m.is_file() => {
            if m.len() > MAX_FILE_BYTES {
                return Err(FileError::TooBig(file.to_owned()));
            }
            Ok((rel, m.permissions().mode() & 0o111 != 0))
        }
        _ => Err(FileError::Missing(file.to_owned())),
    }
}

/// A path that doesn't exist yet, with no link on the way to it.
fn vacant(root: &Path, folder: &str, file: &str) -> Result<String, FileError> {
    check_folder(root, folder)?;
    let rel = full(folder, file)?;
    // Folders on the way must be folders, so `a.md/b` under a file `a.md` is refused here.
    let mut at = String::from(folder);
    let parts: Vec<&str> = file.split('/').collect();
    for part in &parts[..parts.len() - 1] {
        at = format!("{at}/{part}");
        if let Some(m) = look(root, &at, file)?
            && !m.is_dir()
        {
            return Err(FileError::BadPath(file.to_owned()));
        }
    }
    match look(root, &rel, file)? {
        Some(m) if m.file_type().is_symlink() => Err(FileError::Link(file.to_owned())),
        Some(_) => Err(FileError::Exists(file.to_owned())),
        None => Ok(rel),
    }
}

/// Reads `file` of the skill folder `folder` (both relative to the repo `root`).
///
/// # Errors
/// See [`FileError`].
pub fn read_text(root: &Path, folder: &str, file: &str) -> Result<Opened, FileError> {
    let (rel, executable) = existing(root, folder, file)?;
    let dir = library::open(root).map_err(|e| from_library(file, e))?;
    let mut bytes = Vec::new();
    dir.open(&rel)?
        .take(MAX_FILE_BYTES + 1)
        .read_to_end(&mut bytes)?;
    if bytes.len() as u64 > MAX_FILE_BYTES {
        return Err(FileError::TooBig(file.to_owned()));
    }
    let text = String::from_utf8(bytes).map_err(|_| FileError::NotText(file.to_owned()))?;
    if text.contains('\0') {
        return Err(FileError::NotText(file.to_owned()));
    }
    Ok(Opened {
        hash: content_hash(&text),
        text,
        executable,
    })
}

/// Whether machines would install the skill now; `Ok(())` before a change means it must
/// still be `Ok(())` after.
fn installable(root: &Path, folder: &str) -> Result<(), String> {
    library::installable_folder(&root.join(folder), SKILL_MD, Some(root))
}

fn keep_installable(root: &Path, folder: &str, before: bool) -> Result<(), FileError> {
    match installable(root, folder) {
        Err(why) if before => Err(FileError::NotInstallable(why)),
        _ => Ok(()),
    }
}

/// Removes now-empty folders between `rel`'s folder and the skill's folder (never the
/// skill's folder itself). A folder that isn't empty stays.
fn prune(root: &Path, folder: &str, rel: &str) {
    let Ok(dir) = library::open(root) else { return };
    let mut at = Path::new(rel).parent();
    while let Some(p) = at {
        if p == Path::new(folder) || !p.starts_with(folder) {
            break;
        }
        if dir.remove_dir(p).is_err() {
            break;
        }
        at = p.parent();
    }
}

/// Saves `text` over `file` if it still has the [`content_hash`] `expected`. Writing the
/// same text writes nothing. The execute bit is kept.
///
/// # Errors
/// See [`FileError`]; `Changed` when the file differs from what was opened.
pub fn save(
    root: &Path,
    folder: &str,
    file: &str,
    text: &str,
    expected: &str,
) -> Result<(), FileError> {
    check_text(file, text)?;
    let before = installable(root, folder).is_ok();
    let opened = read_text(root, folder, file)?;
    if opened.hash != expected {
        return Err(FileError::Changed(file.to_owned()));
    }
    if opened.text == text {
        return Ok(());
    }
    let rel = full(folder, file)?;
    library::write_file_mode(root, &rel, text.as_bytes(), opened.executable)
        .map_err(|e| from_library(file, e))?;
    keep_installable(root, folder, before)
}

/// Checks an add without writing.
///
/// # Errors
/// See [`FileError`].
pub fn check_add(root: &Path, folder: &str, file: &str, text: &str) -> Result<(), FileError> {
    check_text(file, text)?;
    vacant(root, folder, file).map(drop)
}

/// Adds `file` (folders on the way are made) holding `text`. It is not executable.
///
/// # Errors
/// See [`FileError`]; `Exists` when something is at that path already.
pub fn add(root: &Path, folder: &str, file: &str, text: &str) -> Result<(), FileError> {
    check_text(file, text)?;
    let before = installable(root, folder).is_ok();
    let rel = vacant(root, folder, file)?;
    library::write_file_mode(root, &rel, text.as_bytes(), false)
        .map_err(|e| from_library(file, e))?;
    keep_installable(root, folder, before)
}

/// Checks a rename without writing. Returns whether the file is executable (it stays so).
///
/// # Errors
/// See [`FileError`].
pub fn check_rename(root: &Path, folder: &str, from: &str, to: &str) -> Result<bool, FileError> {
    if from == SKILL_MD || to == SKILL_MD {
        return Err(FileError::SkillMd);
    }
    let (_, executable) = existing(root, folder, from)?;
    if from == to {
        return Err(FileError::Exists(to.to_owned()));
    }
    vacant(root, folder, to)?;
    Ok(executable)
}

/// Renames `from` to `to` inside the skill (folders on the way are made, emptied ones
/// removed). The file moves as it is, execute bit included.
///
/// # Errors
/// See [`FileError`]; `Exists` when `to` is taken, `SkillMd` for `SKILL.md`.
pub fn rename(root: &Path, folder: &str, from: &str, to: &str) -> Result<(), FileError> {
    check_rename(root, folder, from, to)?;
    let before = installable(root, folder).is_ok();
    let (from_rel, to_rel) = (full(folder, from)?, full(folder, to)?);
    let dir = library::open(root).map_err(|e| from_library(from, e))?;
    if let Some(parent) = Path::new(&to_rel).parent() {
        dir.create_dir_all(parent)?;
    }
    // Checked again after making the folders, right before the rename.
    vacant(root, folder, to)?;
    dir.rename(&from_rel, &dir, &to_rel)?;
    prune(root, folder, &from_rel);
    keep_installable(root, folder, before)
}

/// Checks a delete without writing.
///
/// # Errors
/// See [`FileError`].
pub fn check_delete(root: &Path, folder: &str, file: &str) -> Result<(), FileError> {
    if file == SKILL_MD {
        return Err(FileError::SkillMd);
    }
    existing(root, folder, file).map(drop)
}

/// Deletes `file` from the skill, and any folder it leaves empty.
///
/// # Errors
/// See [`FileError`]; `SkillMd` for `SKILL.md`.
pub fn delete(root: &Path, folder: &str, file: &str) -> Result<(), FileError> {
    check_delete(root, folder, file)?;
    let before = installable(root, folder).is_ok();
    let rel = full(folder, file)?;
    let dir = library::open(root).map_err(|e| from_library(file, e))?;
    dir.remove_file(&rel)?;
    prune(root, folder, &rel);
    keep_installable(root, folder, before)
}

/// The repo-relative paths a change to `files` of the skill touches, for the commit.
#[must_use]
pub fn touched(folder: &str, files: &[&str]) -> Vec<PathBuf> {
    files
        .iter()
        .map(|f| PathBuf::from(format!("{folder}/{f}")))
        .collect()
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::os::unix::fs::PermissionsExt as _;

    use super::*;

    fn skill() -> tempfile::TempDir {
        let t = tempfile::tempdir().unwrap();
        let s = t.path().join("skills/x");
        fs::create_dir_all(s.join("scripts")).unwrap();
        fs::write(s.join("SKILL.md"), "---\ndescription: x\n---\n").unwrap();
        fs::write(s.join("scripts/run.sh"), "echo hi\n").unwrap();
        fs::set_permissions(s.join("scripts/run.sh"), fs::Permissions::from_mode(0o755)).unwrap();
        fs::write(s.join("notes.md"), "notes\n").unwrap();
        t
    }

    fn mode(p: &Path) -> u32 {
        fs::metadata(p).unwrap().permissions().mode() & 0o777
    }

    #[test]
    fn paths_must_be_plain_and_inside() {
        for ok in ["notes.md", "scripts/run.sh", "a/b/c.txt", "a.b/c"] {
            assert!(check_path(ok).is_ok(), "{ok}");
        }
        for bad in [
            "",
            "../x",
            "a/../b",
            "/etc/passwd",
            "a//b",
            "./a",
            "a/./b",
            "a/",
            ".git/config",
            "a/.GIT/x",
            "a\0b",
            "a\\b",
            ".env",
            "a/.hidden",
            ".x.mixtape-tmp",
        ] {
            assert!(
                matches!(check_path(bad), Err(FileError::BadPath(_))),
                "{bad:?}"
            );
        }
        assert!(check_path(&"a".repeat(MAX_PATH_BYTES + 1)).is_err());
    }

    #[test]
    fn a_save_keeps_the_execute_bit_and_refuses_a_changed_file() {
        let t = skill();
        let r = t.path();
        let opened = read_text(r, "skills/x", "scripts/run.sh").unwrap();
        assert!(opened.executable);
        save(r, "skills/x", "scripts/run.sh", "echo bye\n", &opened.hash).unwrap();
        let p = r.join("skills/x/scripts/run.sh");
        assert_eq!(fs::read_to_string(&p).unwrap(), "echo bye\n");
        assert_eq!(mode(&p), 0o755);
        assert_eq!(
            save(r, "skills/x", "scripts/run.sh", "again\n", &opened.hash),
            Err(FileError::Changed("scripts/run.sh".to_owned()))
        );
    }

    #[test]
    fn new_files_are_not_executable_and_renames_keep_the_bit() {
        let t = skill();
        let r = t.path();
        add(r, "skills/x", "bin/tool.py", "print(1)\n").unwrap();
        assert_eq!(mode(&r.join("skills/x/bin/tool.py")) & 0o111, 0);
        assert_eq!(
            add(r, "skills/x", "notes.md", ""),
            Err(FileError::Exists("notes.md".to_owned()))
        );
        rename(r, "skills/x", "scripts/run.sh", "tools/run.sh").unwrap();
        assert_eq!(mode(&r.join("skills/x/tools/run.sh")), 0o755);
        assert!(
            !r.join("skills/x/scripts").exists(),
            "the emptied folder goes"
        );
        assert_eq!(
            rename(r, "skills/x", "tools/run.sh", "notes.md"),
            Err(FileError::Exists("notes.md".to_owned()))
        );
        assert_eq!(
            rename(r, "skills/x", "SKILL.md", "README.md"),
            Err(FileError::SkillMd)
        );
        assert_eq!(delete(r, "skills/x", "SKILL.md"), Err(FileError::SkillMd));
        delete(r, "skills/x", "tools/run.sh").unwrap();
        assert!(!r.join("skills/x/tools").exists());
        assert!(r.join("skills/x/SKILL.md").exists());
    }

    #[test]
    fn links_are_never_written_through() {
        let t = skill();
        let r = t.path();
        let outside = tempfile::tempdir().unwrap();
        fs::write(outside.path().join("secret"), "s\n").unwrap();
        std::os::unix::fs::symlink(outside.path().join("secret"), r.join("skills/x/leak")).unwrap();
        std::os::unix::fs::symlink(outside.path(), r.join("skills/x/out")).unwrap();
        let ops: &[(&str, Result<(), FileError>)] = &[
            ("read_leak", read_text(r, "skills/x", "leak").map(|_| ())),
            ("delete_leak", delete(r, "skills/x", "leak")),
            ("add_via_link_dir", add(r, "skills/x", "out/new", "x")),
            (
                "rename_into_link_dir",
                rename(r, "skills/x", "notes.md", "out/notes.md"),
            ),
        ];
        for (name, res) in ops {
            assert!(
                matches!(res, Err(FileError::Link(_))),
                "case {name}: {res:?}"
            );
        }
        assert!(!outside.path().join("new").exists());
        assert!(!outside.path().join("notes.md").exists());
        assert_eq!(
            fs::read_to_string(outside.path().join("secret")).unwrap(),
            "s\n"
        );
        // The skill's own folder reached through a link.
        std::os::unix::fs::symlink(r.join("skills/x"), r.join("skills/y")).unwrap();
        assert!(matches!(
            add(r, "skills/y", "z", ""),
            Err(FileError::Link(_))
        ));
    }

    #[test]
    fn only_text_within_the_limit() {
        let t = skill();
        let r = t.path();
        fs::write(r.join("skills/x/blob"), [0xff, 0xfe, 0]).unwrap();
        assert!(matches!(
            read_text(r, "skills/x", "blob"),
            Err(FileError::NotText(_))
        ));
        assert!(matches!(
            add(r, "skills/x", "n", "a\0b"),
            Err(FileError::NotText(_))
        ));
        let big = "x".repeat(usize::try_from(MAX_FILE_BYTES).unwrap() + 1);
        assert!(matches!(
            add(r, "skills/x", "big", &big),
            Err(FileError::TooBig(_))
        ));
        assert!(!r.join("skills/x/big").exists());
    }
}
