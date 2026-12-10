//! Hardened JSON state file and in-memory store adapter for the hub.
//!
//! Every persisted hub state file shares the same invariants:
//! - Refuses symlinks and non-regular files on both read and write (checking parent directory
//!   and target via `symlink_metadata`, and verifying `(dev, ino)` on the opened read handle
//!   to close the TOCTOU window without OS-specific `O_NOFOLLOW` constants).
//! - Bounds every read to a configured byte limit (`take(max + 1)`).
//! - Writes atomically with mode `0600` via [`mixtape_fs::atomic::write_private`] (and
//!   optional `0700` parent directory creation).
//! - Supports both fail-closed (`load_strict`) and default-empty (`load_optional` /
//!   `load_or_default`) loading policies per store.

use std::fs;
use std::io::{self, Read as _};
use std::os::unix::fs::{DirBuilderExt as _, MetadataExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, MutexGuard};

use serde::Serialize;
use serde::de::DeserializeOwned;

/// Default maximum JSON state file size accepted on load (`4 MiB`).
pub(crate) const DEFAULT_MAX_BYTES: u64 = 4 * 1024 * 1024;

/// Failure reason from [`JsonFile::load_strict`].
#[derive(Debug)]
pub(crate) enum LoadError {
    /// Parent directory or target path is a symlink or wrong file type.
    UnsafePath(String),
    /// File exceeded the configured byte cap.
    TooLarge,
    /// Underlying filesystem error.
    Io(io::Error),
    /// JSON decoding failed.
    Json(serde_json::Error),
}

impl std::fmt::Display for LoadError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::UnsafePath(msg) => f.write_str(msg),
            Self::TooLarge => f.write_str("file exceeded size limit"),
            Self::Io(e) => write!(f, "{e}"),
            Self::Json(e) => write!(f, "{e}"),
        }
    }
}

/// Configuration and hardened I/O operations for one private JSON state file (`0600`).
#[derive(Clone, Debug)]
pub(crate) struct JsonFile {
    path: PathBuf,
    max_bytes: u64,
    cap_writes: bool,
    pretty: bool,
    private_dir: bool,
}

impl JsonFile {
    #[must_use]
    pub(crate) fn new(path: PathBuf) -> Self {
        Self {
            path,
            max_bytes: DEFAULT_MAX_BYTES,
            cap_writes: false,
            pretty: true,
            private_dir: false,
        }
    }

    #[must_use]
    pub(crate) const fn max_bytes(mut self, max: u64) -> Self {
        self.max_bytes = max;
        self
    }

    /// Also refuse to write serialized payloads larger than `max_bytes`.
    #[must_use]
    pub(crate) const fn cap_writes(mut self) -> Self {
        self.cap_writes = true;
        self
    }

    /// Serialize compact JSON (`serde_json::to_vec`) instead of pretty JSON.
    #[must_use]
    pub(crate) const fn compact(mut self) -> Self {
        self.pretty = false;
        self
    }

    /// Ensure missing parent directory is created with mode `0700`.
    #[must_use]
    pub(crate) const fn private_dir(mut self) -> Self {
        self.private_dir = true;
        self
    }

    #[must_use]
    pub(crate) fn path(&self) -> &Path {
        &self.path
    }

    /// Reads and parses the file, returning `Ok(None)` when absent and `Err(_)` on symlinks,
    /// oversized files, I/O errors, or corrupt JSON.
    pub(crate) fn load_strict<T: DeserializeOwned>(&self) -> Result<Option<T>, LoadError> {
        let Some(dir) = self.path.parent() else {
            return Err(LoadError::UnsafePath("state path has no parent".to_owned()));
        };
        match fs::symlink_metadata(dir) {
            Ok(m) if m.file_type().is_symlink() || !m.is_dir() => {
                return Err(LoadError::UnsafePath(
                    "state directory is a symlink or not a directory".to_owned(),
                ));
            }
            Ok(_) => {}
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(LoadError::Io(e)),
        }
        let lmeta = match fs::symlink_metadata(&self.path) {
            Ok(m) => m,
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(LoadError::Io(e)),
        };
        if lmeta.file_type().is_symlink() || !lmeta.is_file() {
            return Err(LoadError::UnsafePath(
                "must be a regular file, not a symlink".to_owned(),
            ));
        }
        if lmeta.len() > self.max_bytes {
            return Err(LoadError::TooLarge);
        }
        let file = fs::File::open(&self.path).map_err(LoadError::Io)?;
        let fmeta = file.metadata().map_err(LoadError::Io)?;
        if !fmeta.is_file() || fmeta.dev() != lmeta.dev() || fmeta.ino() != lmeta.ino() {
            return Err(LoadError::UnsafePath(
                "file changed or became a symlink while opening".to_owned(),
            ));
        }
        if fmeta.len() > self.max_bytes {
            return Err(LoadError::TooLarge);
        }
        let mut bytes = Vec::new();
        let n = file
            .take(self.max_bytes.saturating_add(1))
            .read_to_end(&mut bytes)
            .map_err(LoadError::Io)?;
        if n as u64 > self.max_bytes {
            return Err(LoadError::TooLarge);
        }
        serde_json::from_slice(&bytes)
            .map(Some)
            .map_err(LoadError::Json)
    }

    /// Reads and parses the file; logs a warning and returns `None` on symlink, oversized,
    /// unreadable, or corrupt files. Returns `None` silently when absent.
    #[must_use]
    pub(crate) fn load_optional<T: DeserializeOwned>(&self) -> Option<T> {
        match self.load_strict() {
            Ok(v) => v,
            Err(e) => {
                tracing::warn!("ignoring {}: {e}", self.path.display());
                None
            }
        }
    }

    /// Like [`Self::load_optional`], returning `T::default()` when absent or unreadable.
    #[must_use]
    pub(crate) fn load_or_default<T: DeserializeOwned + Default>(&self) -> T {
        self.load_optional().unwrap_or_default()
    }

    /// Writes `value` atomically (`0600`), refusing symlinks at both parent dir and target.
    pub(crate) fn save<T: Serialize + ?Sized>(&self, value: &T) -> Result<(), String> {
        let dir = self
            .path
            .parent()
            .ok_or_else(|| "Invalid state path.".to_owned())?;
        match fs::symlink_metadata(dir) {
            Ok(m) if m.file_type().is_symlink() || !m.is_dir() => {
                return Err("State folder is a symlink or not a directory.".to_owned());
            }
            Ok(_) => {}
            Err(e) if e.kind() == io::ErrorKind::NotFound => {
                if self.private_dir {
                    fs::DirBuilder::new()
                        .recursive(true)
                        .mode(0o700)
                        .create(dir)
                        .map_err(|e| format!("Could not create state folder: {e}"))?;
                    fs::set_permissions(dir, fs::Permissions::from_mode(0o700))
                        .map_err(|e| format!("Could not secure state folder: {e}"))?;
                }
            }
            Err(e) => return Err(format!("Could not check state folder: {e}")),
        }
        match fs::symlink_metadata(&self.path) {
            Ok(m) if m.file_type().is_symlink() || !m.is_file() => {
                return Err(format!(
                    "{} is a symlink or not a regular file.",
                    self.path
                        .file_name()
                        .map_or("state file", |n| n.to_str().unwrap_or("state file"))
                ));
            }
            Ok(_) => {}
            Err(e) if e.kind() == io::ErrorKind::NotFound => {}
            Err(e) => return Err(format!("Could not check state file: {e}")),
        }
        let bytes = if self.pretty {
            serde_json::to_vec_pretty(value)
        } else {
            serde_json::to_vec(value)
        }
        .map_err(|e| e.to_string())?;
        if self.cap_writes && bytes.len() as u64 > self.max_bytes {
            return Err("State store exceeds maximum file size.".to_owned());
        }
        mixtape_fs::atomic::write_private(&self.path, &bytes).map_err(|e| e.to_string())
    }

    /// Removes the file if present, ignoring `NotFound`.
    pub(crate) fn remove(&self) -> Result<(), String> {
        match fs::remove_file(&self.path) {
            Err(e) if e.kind() != io::ErrorKind::NotFound => Err(e.to_string()),
            _ => Ok(()),
        }
    }
}

/// Mutex-guarded in-memory value backed by a [`JsonFile`].
#[derive(Debug)]
pub(crate) struct JsonStore<T> {
    file: JsonFile,
    data: Mutex<T>,
}

impl<T> JsonStore<T> {
    #[must_use]
    pub(crate) fn open(file: JsonFile) -> Self
    where
        T: DeserializeOwned + Default,
    {
        let value = file.load_or_default();
        Self::with_value(file, value)
    }

    #[must_use]
    pub(crate) fn with_value(file: JsonFile, value: T) -> Self {
        Self {
            file,
            data: Mutex::new(value),
        }
    }

    pub(crate) fn lock(&self) -> MutexGuard<'_, T> {
        self.data
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    pub(crate) fn get(&self) -> T
    where
        T: Clone,
    {
        self.lock().clone()
    }

    /// Writes `value` to disk first and updates in-memory state only if the write succeeds.
    pub(crate) fn write(&self, value: T) -> Result<(), String>
    where
        T: Serialize,
    {
        let mut guard = self.lock();
        self.file.save(&value)?;
        *guard = value;
        Ok(())
    }

    /// Runs `mutate` on a clone of the state; if `persist` is true, writes the candidate to
    /// disk before updating in-memory state so a failed write leaves memory unchanged.
    pub(crate) fn update<R>(
        &self,
        mutate: impl FnOnce(&mut T) -> Result<(R, bool), String>,
    ) -> Result<R, String>
    where
        T: Clone + Serialize,
    {
        let mut guard = self.lock();
        let mut candidate = guard.clone();
        let (out, persist) = mutate(&mut candidate)?;
        if persist {
            self.file.save(&candidate)?;
        }
        *guard = candidate;
        Ok(out)
    }
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::symlink;

    use super::*;

    #[test]
    fn roundtrip_0600_private_dir_and_symlink_refusal() {
        let tmp = tempfile::tempdir().unwrap();
        let nested = tmp.path().join("sub").join("state.json");
        let file = JsonFile::new(nested.clone())
            .max_bytes(128)
            .cap_writes()
            .private_dir();

        assert_eq!(file.load_strict::<Vec<String>>().unwrap(), None);
        file.save(&vec!["ok".to_owned()]).unwrap();
        assert_eq!(
            fs::metadata(tmp.path().join("sub"))
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o700
        );
        assert_eq!(
            fs::metadata(&nested).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert_eq!(
            file.load_strict::<Vec<String>>().unwrap(),
            Some(vec!["ok".to_owned()])
        );

        // Oversized write refused.
        assert!(file.save(&vec!["x".repeat(200)]).is_err());

        // Oversized read refused.
        fs::write(&nested, vec![b' '; 200]).unwrap();
        assert!(matches!(
            file.load_strict::<Vec<String>>(),
            Err(LoadError::TooLarge)
        ));
        assert_eq!(file.load_optional::<Vec<String>>(), None);

        // Symlinked target refused on both read and write.
        let outside = tmp.path().join("outside.json");
        fs::write(&outside, br#"["escaped"]"#).unwrap();
        fs::remove_file(&nested).unwrap();
        symlink(&outside, &nested).unwrap();
        assert!(matches!(
            file.load_strict::<Vec<String>>(),
            Err(LoadError::UnsafePath(_))
        ));
        assert!(file.save(&vec!["nope".to_owned()]).is_err());

        // Symlinked parent directory refused on both read and write.
        let link_dir = tmp.path().join("linkdir");
        symlink(tmp.path().join("sub"), &link_dir).unwrap();
        let via_link = JsonFile::new(link_dir.join("other.json"));
        assert!(matches!(
            via_link.load_strict::<Vec<String>>(),
            Err(LoadError::UnsafePath(_))
        ));
        assert!(via_link.save(&vec!["nope".to_owned()]).is_err());
    }

    #[test]
    fn json_store_update_rolls_back_on_write_failure() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("store.json");
        let outside = tmp.path().join("outside.json");
        fs::write(&outside, "[]").unwrap();
        symlink(&outside, &path).unwrap();

        let store = JsonStore::<Vec<String>>::open(JsonFile::new(path));
        assert_eq!(store.get(), Vec::<String>::new());
        let err = store.update(|v| {
            v.push("x".into());
            Ok(((), true))
        });
        assert!(err.is_err());
        assert_eq!(
            store.get(),
            Vec::<String>::new(),
            "memory unchanged on failed save"
        );
    }
}
