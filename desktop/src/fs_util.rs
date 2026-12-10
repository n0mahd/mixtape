//! Shared symlink-safe directory checks and atomic `create_new` + `sync_all` + `rename`
//! file writers for Mixtape Desktop.

use std::fs::{self, File, OpenOptions};
use std::io::{ErrorKind, Read as _, Write as _};
#[cfg(unix)]
use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};

/// Generates an unguessable temp path beside files in `dir`.
#[must_use]
pub(crate) fn random_tmp_path(dir: &Path, prefix: &str) -> PathBuf {
    let mut rnd = [0_u8; 8];
    let _ = getrandom::fill(&mut rnd);
    let suffix = u64::from_ne_bytes(rnd);
    dir.join(format!(
        ".{prefix}.tmp-{}-{suffix:016x}",
        std::process::id()
    ))
}

/// Creates a brand-new temp file (`O_CREAT | O_EXCL`) with the given Unix `mode`.
pub(crate) fn open_new_temp(path: &Path, mode: u32) -> std::io::Result<File> {
    let mut opts = OpenOptions::new();
    opts.create_new(true).write(true);
    #[cfg(unix)]
    opts.mode(mode);
    #[cfg(not(unix))]
    let _ = mode;
    opts.open(path)
}

/// Ensures `path` is either absent or a regular non-symlink file.
pub(crate) fn ensure_regular_or_absent(path: &Path, label: &str) -> Result<(), String> {
    match fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.file_type().is_symlink() || !meta.file_type().is_file() {
                return Err(format!(
                    "Refusing to use symlink or non-regular file for {label} {}.",
                    path.display()
                ));
            }
            Ok(())
        }
        Err(e) if e.kind() == ErrorKind::NotFound => Ok(()),
        Err(e) => Err(format!("Couldn't inspect {}: {e}", path.display())),
    }
}

/// Ensures a single directory `path` exists (non-recursive) as a real non-symlink directory,
/// creating it with `mode` on Unix if missing.
pub(crate) fn ensure_real_dir(path: &Path, mode: u32) -> Result<(), String> {
    match fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.file_type().is_symlink() || !meta.is_dir() {
                return Err(format!(
                    "Refusing to use non-directory or symlink {}.",
                    path.display()
                ));
            }
            Ok(())
        }
        Err(e) if e.kind() == ErrorKind::NotFound => {
            let mut builder = fs::DirBuilder::new();
            #[cfg(unix)]
            builder.mode(mode);
            #[cfg(not(unix))]
            let _ = mode;
            builder
                .create(path)
                .map_err(|err| format!("Couldn't create {}: {err}", path.display()))?;
            let meta = fs::symlink_metadata(path)
                .map_err(|err| format!("Couldn't verify {}: {err}", path.display()))?;
            if meta.file_type().is_symlink() || !meta.is_dir() {
                return Err(format!("Refusing symlinked directory {}.", path.display()));
            }
            Ok(())
        }
        Err(e) => Err(format!("Couldn't inspect {}: {e}", path.display())),
    }
}

/// Ensures `dir` exists as a real non-symlink directory.
///
/// When `create_mode` is `Some((mode, enforce))`, creates missing directories recursively
/// with `mode` on Unix (and `chmod`s `dir` to `mode` when `enforce` is `true`). When
/// `create_mode` is `None`, `dir` must already exist.
fn ensure_parent_dir(dir: &Path, create_mode: Option<(u32, bool)>) -> Result<(), String> {
    match fs::symlink_metadata(dir) {
        Ok(meta) => {
            if meta.file_type().is_symlink() || !meta.is_dir() {
                return Err(format!(
                    "Refusing to write inside symlink or non-directory {}.",
                    dir.display()
                ));
            }
        }
        Err(e) if e.kind() == ErrorKind::NotFound => {
            let Some((mode, _)) = create_mode else {
                return Err(format!("Directory does not exist: {}", dir.display()));
            };
            let mut builder = fs::DirBuilder::new();
            builder.recursive(true);
            #[cfg(unix)]
            builder.mode(mode);
            #[cfg(not(unix))]
            let _ = mode;
            builder
                .create(dir)
                .map_err(|err| format!("Couldn't create {}: {err}", dir.display()))?;
            let meta = fs::symlink_metadata(dir)
                .map_err(|err| format!("Couldn't inspect {}: {err}", dir.display()))?;
            if meta.file_type().is_symlink() || !meta.is_dir() {
                return Err(format!(
                    "Refusing to write inside symlink or non-directory {}.",
                    dir.display()
                ));
            }
        }
        Err(e) => return Err(format!("Couldn't inspect {}: {e}", dir.display())),
    }
    #[cfg(unix)]
    if let Some((mode, true)) = create_mode {
        fs::set_permissions(dir, fs::Permissions::from_mode(mode))
            .map_err(|e| format!("Couldn't secure permissions on {}: {e}", dir.display()))?;
    }
    Ok(())
}

/// Atomically writes `bytes` to `path` with `file_mode` (on Unix) using a fresh
/// `create_new` temp file beside `path`, explicit `set_permissions`, `sync_all`, `rename`,
/// and best-effort parent directory sync. Refuses symlinks and non-regular targets.
///
/// When `create_parent` is `Some((dir_mode, enforce_dir_mode))`, ensures the parent
/// directory exists recursively; when `None`, requires the parent directory to already exist.
pub(crate) fn write_atomic_file(
    path: &Path,
    bytes: &[u8],
    file_mode: u32,
    create_parent: Option<(u32, bool)>,
) -> Result<(), String> {
    let parent = path
        .parent()
        .ok_or_else(|| format!("Path has no parent: {}", path.display()))?;
    ensure_parent_dir(parent, create_parent)?;
    ensure_regular_or_absent(path, "file")?;

    let prefix = path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("mixtape");
    let tmp = random_tmp_path(parent, prefix);

    let result = (|| -> std::io::Result<()> {
        let mut file = open_new_temp(&tmp, file_mode)?;
        #[cfg(unix)]
        file.set_permissions(fs::Permissions::from_mode(file_mode))?;
        file.write_all(bytes)?;
        file.sync_all()?;
        drop(file);
        fs::rename(&tmp, path)?;
        if let Ok(dir) = File::open(parent) {
            let _ = dir.sync_all();
        }
        Ok(())
    })();

    if let Err(e) = result {
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't write {}: {e}", path.display()));
    }
    Ok(())
}

/// Reads a regular, non-symlink file up to `max_bytes` bytes (using `O_NOFOLLOW` on Unix
/// to prevent symlink races). Returns `None` if the file is missing, a symlink,
/// non-regular, larger than `max_bytes`, or unreadable.
#[must_use]
pub(crate) fn read_bounded_regular_file(path: &Path, max_bytes: u64) -> Option<Vec<u8>> {
    let lmeta = fs::symlink_metadata(path).ok()?;
    if lmeta.file_type().is_symlink() || !lmeta.file_type().is_file() || lmeta.len() > max_bytes {
        return None;
    }
    let mut opts = OpenOptions::new();
    opts.read(true);
    #[cfg(unix)]
    opts.custom_flags(libc::O_NOFOLLOW);
    let file = opts.open(path).ok()?;
    let meta = file.metadata().ok()?;
    if !meta.file_type().is_file() || meta.len() > max_bytes {
        return None;
    }
    let mut buf = Vec::new();
    file.take(max_bytes.saturating_add(1))
        .read_to_end(&mut buf)
        .ok()?;
    if (buf.len() as u64) > max_bytes {
        return None;
    }
    Some(buf)
}

/// Returns `true` iff `path` is an existing, regular, non-symlink, non-empty file.
#[must_use]
pub(crate) fn is_non_empty_regular_file(path: &Path) -> bool {
    let Ok(lmeta) = fs::symlink_metadata(path) else {
        return false;
    };
    if lmeta.file_type().is_symlink() || !lmeta.file_type().is_file() || lmeta.len() == 0 {
        return false;
    }
    let mut opts = OpenOptions::new();
    opts.read(true);
    #[cfg(unix)]
    opts.custom_flags(libc::O_NOFOLLOW);
    let Ok(file) = opts.open(path) else {
        return false;
    };
    file.metadata()
        .is_ok_and(|m| m.file_type().is_file() && m.len() > 0)
}
