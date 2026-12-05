//! Small filesystem moves that never leave a half-written file or a missing link. The
//! atomic writer and its temp names are `mixtape_fs::atomic`'s, shared with the hub.

use std::fs;
use std::io;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::Path;

pub use mixtape_fs::atomic::{temp_beside, temp_of, write_atomic};

/// A private file (0600) in a private folder (0700), for the client's config and state.
pub fn write_private(path: &Path, bytes: &[u8]) -> io::Result<()> {
    let parent = path
        .parent()
        .ok_or_else(|| io::Error::other("path has no folder"))?;
    private_dir(parent)?;
    mixtape_fs::atomic::write_private(path, bytes)
}

/// Makes `dir` if needed and leaves it open to this login only (0700).
pub fn private_dir(dir: &Path) -> io::Result<()> {
    fs::create_dir_all(dir)?;
    fs::set_permissions(dir, fs::Permissions::from_mode(0o700))
}

/// Points the link at `path` to `target` in one step: a temp link, then a rename over
/// the old one. The caller has checked that `path` is a link, or a file it means to
/// replace with one.
pub fn replace_link(path: &Path, target: &Path) -> io::Result<()> {
    let tmp = temp_beside(path)?;
    symlink(target, &tmp)?;
    fs::rename(&tmp, path).inspect_err(|_| {
        let _ = fs::remove_file(&tmp);
    })
}

/// What a path something needs must be on this machine.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Need {
    /// Anything there (an MCP server's `requires`).
    Exists,
    /// A file an interpreter reads (`python3 x.py`).
    File,
    /// A file that runs by itself.
    Runnable,
}

/// Why `path` can't serve here, in words that follow the path ("is not on this machine"),
/// or None when it can. Links are followed. The one check for hooks' wrapped scripts and
/// MCP servers' `requires`.
#[must_use]
pub fn missing_here(path: &Path, need: Need) -> Option<&'static str> {
    let Ok(meta) = fs::metadata(path) else {
        return Some("is not on this machine");
    };
    if need != Need::Exists && !meta.is_file() {
        return Some("is not a file on this machine");
    }
    (need == Need::Runnable && meta.permissions().mode() & 0o111 == 0)
        .then_some("is not runnable on this machine")
}
