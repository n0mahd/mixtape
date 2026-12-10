//! The one way Mixtape writes a whole file outside a store repo (the hub's state files,
//! the gateway's, the client's config and state): a fresh temp file beside it
//! (`create_new`, so never through a link or into another writer's temp), the bytes,
//! the mode, `sync_all`, then a rename, so a reader sees the old file or the new one and
//! never half. A failed write removes its temp file. Store repos are written through
//! `library` instead (cap-std, inside the repo).

use std::fs;
use std::io::{self, Read as _, Write as _};
use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU32, Ordering};

#[cfg(unix)]
use cap_std::fs::OpenOptionsExt as _;
use cap_std::fs::PermissionsExt as _;
use cap_std::fs::{Dir, OpenOptions as CapOpenOptions, Permissions as CapPermissions};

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

/// Makes `dir` if needed (recursively, mode `0700`) and narrows an existing directory to
/// `0700` so only this login can read or traverse it.
///
/// # Errors
/// The folder can't be made or its permissions can't be set.
pub fn private_dir(dir: &Path) -> io::Result<()> {
    fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(dir)?;
    fs::set_permissions(dir, fs::Permissions::from_mode(0o700))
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

/// Writes `bytes` to `rel` inside a `cap_std::fs::Dir` via a fresh temp file
/// (`create_new`, never through a symlink) in the same parent folder, sets `mode` if
/// given, `sync_all`s it, and renames it into place. A failed write removes its temp file.
///
/// # Errors
/// `rel` has no file name, or creating, writing, syncing, or renaming the temp file fails.
pub fn write_in_dir(
    dir: &Dir,
    rel: impl AsRef<Path>,
    bytes: &[u8],
    mode: Option<u32>,
) -> io::Result<()> {
    let path = rel.as_ref();
    let parent = path.parent().unwrap_or_else(|| Path::new(""));
    let name = path
        .file_name()
        .ok_or_else(|| io::Error::other("path has no name"))?;
    let n = COUNTER.fetch_add(1, Ordering::Relaxed);
    let tmp = parent.join(format!(
        ".{}.mixtape-{}-{n}",
        name.to_string_lossy(),
        std::process::id()
    ));
    let mut opts = CapOpenOptions::new();
    opts.write(true).create_new(true);
    #[cfg(unix)]
    #[allow(
        clippy::verbose_bit_mask,
        reason = "octal permission mask 0o077 is clearer than trailing_zeros"
    )]
    if mode.is_some_and(|m| m & 0o077 == 0) {
        // Create owner-only at open() time so private content never has a world-readable
        // creation window; apply final mode (e.g. 0400 or 0444) after writing so write_all
        // always succeeds.
        opts.mode(0o600);
    }
    let result = (|| {
        let mut f = dir.open_with(&tmp, &opts)?;
        f.write_all(bytes)?;
        if let Some(m) = mode {
            f.set_permissions(CapPermissions::from_mode(m))?;
        }
        f.sync_all()?;
        drop(f);
        dir.rename(&tmp, dir, path)
    })();
    if result.is_err() {
        let _ = dir.remove_file(&tmp);
    }
    result
}

/// Reads `path` up to `max_bytes`, failing with [`io::ErrorKind::FileTooLarge`] if the
/// file exceeds `max_bytes` (checked on the bytes actually read, not metadata alone).
///
/// # Errors
/// Opening or reading fails, or the file is larger than `max_bytes`.
pub fn read_capped(path: &Path, max_bytes: u64) -> io::Result<Vec<u8>> {
    let file = fs::File::open(path)?;
    read_capped_from(file, max_bytes)
}

pub(crate) fn read_capped_from(reader: impl io::Read, max_bytes: u64) -> io::Result<Vec<u8>> {
    let cap = max_bytes.saturating_add(1);
    let mut buf = Vec::new();
    reader.take(cap).read_to_end(&mut buf)?;
    if buf.len() as u64 > max_bytes {
        return Err(io::Error::new(
            io::ErrorKind::FileTooLarge,
            format!("file exceeds {max_bytes} bytes"),
        ));
    }
    Ok(buf)
}

/// A file [`persist_stream`] wrote: its SHA-256 and size.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Persisted {
    pub sha256: [u8; 32],
    pub size: u64,
}

/// Streams `reader` into a fresh temp file in `tmp_dir`, hashing it (SHA-256) as it goes
/// and refusing more than `max` bytes (`ErrorKind::FileTooLarge`), then sets `mode`,
/// syncs it and renames it to the path `dest` names for its hash. `dest` returning None
/// means the file is already there: the temp file is dropped and the hash still returned.
/// A failure removes the temp file.
///
/// # Errors
/// Reading or writing fails, the stream is too long, or `dest` fails.
pub fn persist_stream(
    tmp_dir: &Path,
    reader: &mut dyn io::Read,
    max: u64,
    mode: u32,
    dest: impl FnOnce(&[u8; 32]) -> io::Result<Option<PathBuf>>,
) -> io::Result<Persisted> {
    use sha2::{Digest as _, Sha256};
    let n = COUNTER.fetch_add(1, Ordering::Relaxed);
    let tmp = tmp_dir.join(format!(".stream.mixtape-{}-{n}", std::process::id()));
    let result = (|| {
        let mut file = fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&tmp)?;
        let mut hasher = Sha256::new();
        let mut size: u64 = 0;
        let mut buf = vec![0u8; 64 * 1024];
        loop {
            let got = match reader.read(&mut buf) {
                Ok(0) => break,
                Ok(n) => n,
                Err(e) if e.kind() == io::ErrorKind::Interrupted => continue,
                Err(e) => return Err(e),
            };
            size += got as u64;
            if size > max {
                return Err(io::Error::new(
                    io::ErrorKind::FileTooLarge,
                    format!("more than {max} bytes"),
                ));
            }
            hasher.update(&buf[..got]);
            file.write_all(&buf[..got])?;
        }
        let sha256: [u8; 32] = hasher.finalize().into();
        file.set_permissions(fs::Permissions::from_mode(mode))?;
        file.sync_all()?;
        drop(file);
        match dest(&sha256)? {
            Some(path) => {
                if let Some(dir) = path.parent() {
                    fs::create_dir_all(dir)?;
                }
                fs::rename(&tmp, &path)?;
                sync_parent(&path);
            }
            None => {
                let _ = fs::remove_file(&tmp);
            }
        }
        Ok(Persisted { sha256, size })
    })();
    if result.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    result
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

    #[test]
    fn streams_hash_cap_and_rename() {
        let dir = tempfile::tempdir().unwrap();
        let mut data: &[u8] = b"hello";
        let p = persist_stream(dir.path(), &mut data, 5, 0o444, |h| {
            Ok(Some(dir.path().join(format!("{:02x}", h[0]))))
        })
        .unwrap();
        assert_eq!(p.size, 5);
        let dest = dir.path().join(format!("{:02x}", p.sha256[0]));
        assert_eq!(fs::read(&dest).unwrap(), b"hello");
        assert_eq!(
            fs::metadata(&dest).unwrap().permissions().mode() & 0o777,
            0o444
        );
        let mut big: &[u8] = b"toolong";
        let e = persist_stream(dir.path(), &mut big, 5, 0o444, |_| Ok(None)).unwrap_err();
        assert_eq!(e.kind(), io::ErrorKind::FileTooLarge);
        // Nothing but the one file is left behind.
        assert_eq!(fs::read_dir(dir.path()).unwrap().count(), 1);
    }

    #[test]
    fn write_in_dir_and_read_capped_enforce_modes_and_bounds() {
        let tmp = tempfile::tempdir().unwrap();
        let sub = tmp.path().join("priv");
        private_dir(&sub).unwrap();
        assert_eq!(
            fs::metadata(&sub).unwrap().permissions().mode() & 0o777,
            0o700
        );

        let dir = Dir::open_ambient_dir(&sub, cap_std::ambient_authority()).unwrap();
        write_in_dir(&dir, "secret.bin", b"top-secret", Some(0o600)).unwrap();
        let path = sub.join("secret.bin");
        assert_eq!(
            fs::metadata(&path).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert_eq!(read_capped(&path, 10).unwrap(), b"top-secret");
        assert_eq!(
            read_capped(&path, 9).unwrap_err().kind(),
            io::ErrorKind::FileTooLarge
        );

        write_in_dir(&dir, "blob.bin", b"readonly", Some(0o444)).unwrap();
        let blob = sub.join("blob.bin");
        assert_eq!(
            fs::metadata(&blob).unwrap().permissions().mode() & 0o777,
            0o444
        );
        assert_eq!(read_capped(&blob, 8).unwrap(), b"readonly");

        write_in_dir(&dir, "owner-ro.bin", b"private-ro", Some(0o400)).unwrap();
        let owner_ro = sub.join("owner-ro.bin");
        assert_eq!(
            fs::metadata(&owner_ro).unwrap().permissions().mode() & 0o777,
            0o400
        );
        assert_eq!(read_capped(&owner_ro, 10).unwrap(), b"private-ro");
    }
}
