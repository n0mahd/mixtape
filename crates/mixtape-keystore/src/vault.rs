//! A vault: opaque blobs encrypted to the keystore's identity, one age file each, in a
//! folder of their own. Cookie sync keeps its sealed per-domain bundles here (decision
//! 0110). The vault knows nothing of cookies and has no serde: it takes and gives bytes in
//! a [`Secret`], under names that are 32 lowercase hex characters (a hash the caller makes,
//! so a file name never says what is inside). `keystore export` leaves vaults out.

use std::os::unix::fs::{DirBuilderExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};

use crate::Secret;
use crate::store::{Keystore, KeystoreError, encrypt, read_private, write_private};

const SUFFIX: &str = ".age";
/// age's header and stream overhead on top of the plaintext, generously.
pub(crate) const OVERHEAD: usize = 64 * 1024;

/// One folder of encrypted blobs, sharing the keystore's identity.
#[derive(Debug, Clone)]
pub struct Vault {
    keystore: Keystore,
    dir: PathBuf,
    max: usize,
}

/// A vault entry's name: 32 lowercase hex characters, nothing else (no dots, no slashes).
fn valid(name: &str) -> bool {
    name.len() == 32
        && name
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

/// Lists sorted valid vault entry names (32 lowercase hex characters, regular files only,
/// never following symlinks) in `dir`. Propagates directory entry errors so callers fail
/// closed.
pub(crate) fn list_entry_names(dir: &Path) -> Result<Vec<String>, KeystoreError> {
    let mut names = Vec::new();
    for entry in std::fs::read_dir(dir)? {
        let entry = entry?;
        let file = entry.file_name();
        let Some(file) = file.to_str() else {
            continue;
        };
        let Some(name) = file.strip_suffix(SUFFIX) else {
            continue;
        };
        if valid(name) && entry.file_type()?.is_file() {
            names.push(name.to_owned());
        }
    }
    names.sort();
    Ok(names)
}

impl Keystore {
    /// A vault in `dir` (made, mode 0700, if missing) whose entries are at most `max` bytes
    /// of plaintext, encrypted to this keystore's identity.
    ///
    /// # Errors
    /// If the folder can't be made or closed to others.
    pub fn vault(&self, dir: &Path, max: usize) -> Result<Vault, KeystoreError> {
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(dir)?;
        std::fs::set_permissions(dir, std::fs::Permissions::from_mode(0o700))?;
        Ok(Vault {
            keystore: self.clone(),
            dir: dir.to_path_buf(),
            max,
        })
    }
}

impl Vault {
    fn path(&self, name: &str) -> Result<PathBuf, KeystoreError> {
        if !valid(name) {
            return Err(KeystoreError::BadEntryName);
        }
        Ok(self.dir.join(format!("{name}{SUFFIX}")))
    }

    /// The folder the vault lives in.
    #[must_use]
    pub fn dir(&self) -> &Path {
        &self.dir
    }

    /// Directory and ciphertext read cap for post-quantum upgrade re-encryption.
    pub(crate) fn upgrade_spec(&self) -> (PathBuf, usize) {
        (self.dir.clone(), self.max.saturating_add(OVERHEAD))
    }

    /// The names of the stored entries, sorted. Nothing is decrypted.
    ///
    /// # Errors
    /// If the folder can't be read.
    pub fn names(&self) -> Result<Vec<String>, KeystoreError> {
        let _lock = self.keystore.lock_shared()?;
        list_entry_names(&self.dir)
    }

    /// Sets or replaces the entry `name` (mode 0600, written atomically).
    ///
    /// # Errors
    /// A bad name, an entry over the vault's size, or the file can't be written.
    pub fn put(&self, name: &str, plain: &Secret<Vec<u8>>) -> Result<(), KeystoreError> {
        let path = self.path(name)?;
        let bytes = plain.expose();
        if bytes.len() > self.max {
            return Err(KeystoreError::TooLarge(self.max));
        }
        let _lock = self.keystore.lock_shared()?;
        let recipient = self.keystore.identity()?.primary_recipient();
        let ciphertext = encrypt(bytes, recipient.as_ref())?;
        write_private(&path, &ciphertext)?;
        Ok(())
    }

    /// The entry `name`, or None if there is none.
    ///
    /// # Errors
    /// A bad name, an unreadable file, or one this hub's identity can't open.
    pub fn get(&self, name: &str) -> Result<Option<Secret<Vec<u8>>>, KeystoreError> {
        let path = self.path(name)?;
        let _lock = self.keystore.lock_shared()?;
        let ciphertext = match read_private(&path, self.max.saturating_add(OVERHEAD)) {
            Ok(b) => b,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(e.into()),
        };
        let identities = self.keystore.identity()?;
        let mut plain = identities
            .decrypt(&ciphertext)
            .ok_or_else(|| KeystoreError::Undecryptable(name.to_owned()))?;
        // Moved out of the zeroing buffer, not copied: the Secret owns the only plaintext.
        Ok(Some(Secret::new(std::mem::take(&mut *plain))))
    }

    /// Removes the entry `name`. Returns whether there was one.
    ///
    /// # Errors
    /// A bad name or the file can't be removed.
    pub fn remove(&self, name: &str) -> Result<bool, KeystoreError> {
        let path = self.path(name)?;
        let _lock = self.keystore.lock_shared()?;
        match std::fs::remove_file(path) {
            Ok(()) => Ok(true),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(false),
            Err(e) => Err(e.into()),
        }
    }

    /// Removes every entry (and any temp file a crashed write left). Returns how many
    /// entries there were.
    ///
    /// # Errors
    /// If the folder can't be read or a file can't be removed.
    pub fn clear(&self) -> Result<usize, KeystoreError> {
        let _lock = self.keystore.lock_shared()?;
        let mut n = 0;
        for e in std::fs::read_dir(&self.dir)? {
            let e = e?;
            let file = e.file_name();
            let Some(file) = file.to_str() else { continue };
            let entry = file.strip_suffix(SUFFIX).is_some_and(valid);
            let temp = file.starts_with('.') && file.contains(".mixtape-");
            if (entry || temp) && e.file_type()?.is_file() {
                std::fs::remove_file(e.path())?;
                n += usize::from(entry);
            }
        }
        Ok(n)
    }
}
