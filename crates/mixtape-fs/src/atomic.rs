//! The one way Mixtape writes a whole file outside a store repo (the hub's state files,
//! the gateway's, the client's config and state): a fresh temp file beside it
//! (`create_new`, so never through a link or into another writer's temp), the bytes,
//! the mode, `sync_all`, then a rename, so a reader sees the old file or the new one and
//! never half. A failed write removes its temp file. Store repos are written through
//! `library` instead (cap-std, inside the repo).

use std::fs;
use std::io::{self, Write as _};
use std::os::unix::fs::{OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU32, Ordering};

static COUNTER: AtomicU32 = AtomicU32::new(0);

/// A fresh hidden name next to `path`, for a temp file, link or folder.
///
/// # Errors
/// `path` has no folder or no name.
pub fn temp_beside(path: &Path) -> io::Result<PathBuf> {
    let parent = path
        .parent()
        .ok_or_else(|| io::Error::other("path has no folder"))?;
    let name = path
        .file_name()
        .ok_or_else(|| io::Error::other("path has no name"))?
        .to_string_lossy();
    let n = COUNTER.fetch_add(1, Ordering::Relaxed);
    Ok(parent.join(format!(".{name}.mixtape-{}-{n}", std::process::id())))
}

/// The name a [`temp_beside`] name was made beside, when `name` is one: what a run that
/// stopped part-way leaves (a temp file, or a folder moved aside before its swap).
#[must_use]
pub fn temp_of(name: &str) -> Option<&str> {
    let (base, tail) = name.strip_prefix('.')?.rsplit_once(".mixtape-")?;
    let (pid, n) = tail.split_once('-')?;
    let digits = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
    (!base.is_empty() && digits(pid) && digits(n)).then_some(base)
}

/// Writes `bytes` to `path` through a temp file in the same folder and a rename.
/// `mode` sets the permissions; None keeps an existing file's mode, or the umask's
/// default for a new file. Never writes through a link: the rename replaces the entry.
///
/// # Errors
/// The temp file can't be made, written or synced, or the rename fails; the temp file is
/// gone either way.
pub fn write_atomic(path: &Path, bytes: &[u8], mode: Option<u32>) -> io::Result<()> {
    let keep = fs::symlink_metadata(path)
        .ok()
        .filter(fs::Metadata::is_file)
        .map(|m| m.permissions().mode() & 0o7777);
    let tmp = temp_beside(path)?;
    let result = (|| {
        let mut file = fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(mode.unwrap_or(0o666))
            .open(&tmp)?;
        file.write_all(bytes)?;
        if let Some(m) = mode.or(keep) {
            file.set_permissions(fs::Permissions::from_mode(m))?;
        }
        file.sync_all()?;
        fs::rename(&tmp, path)?;
        sync_parent(path);
        Ok(())
    })();
    if result.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    result
}

/// Syncs `path`'s parent directory so a rename or removal survives a power cut.
fn sync_parent(path: &Path) {
    if let Some(dir) = path.parent()
        && let Ok(d) = fs::File::open(dir)
    {
        let _ = d.sync_all();
    }
}

/// Removes `path` if present and syncs its parent directory so the removal survives a
/// power cut.
pub fn remove_synced(path: &Path) {
    if fs::symlink_metadata(path).is_ok() && fs::remove_file(path).is_ok() {
        sync_parent(path);
    }
}

/// A file only this login can read (0600), its folder made if needed.
///
/// # Errors
/// The folder can't be made, or [`write_atomic`] fails.
pub fn write_private(path: &Path, bytes: &[u8]) -> io::Result<()> {
    if let Some(dir) = path.parent() {
        fs::create_dir_all(dir)?;
    }
    write_atomic(path, bytes, Some(0o600))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn temp_names_are_told_apart() {
        let made = temp_beside(Path::new("/h/.claude/skills/alpha")).unwrap();
        let name = made.file_name().unwrap().to_str().unwrap();
        assert_eq!(temp_of(name), Some("alpha"));
        assert_eq!(temp_of(".memory.mixtape-12-0"), Some("memory"));
        for not in [
            "alpha",
            ".alpha",
            ".alpha.mixtape-",
            ".alpha.mixtape-x-1",
            "..mixtape-1-2",
        ] {
            assert_eq!(temp_of(not), None, "{not}");
        }
    }
}
