//! The keystore's files: each key an age file in `<state>/keystore/`, and the backup
//! bundle (behind the crate's `store` feature, which pulls in `age` and scrypt).

use std::io::{Read as _, Write as _};
use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};

use age::secrecy::{ExposeSecret as _, SecretString};
use zeroize::Zeroizing;

use crate::Secret;

/// The longest key the keystore takes, in bytes.
pub const MAX_VALUE: usize = 16 * 1024;
/// The longest name, in bytes.
pub const MAX_NAME: usize = 64;

const IDENTITY: &str = "identity.txt";
/// The most of the identity file read: it is a few hundred bytes.
const IDENTITY_CAP: usize = 4 * MAX_VALUE;
const SUFFIX: &str = ".age";
/// The first line of a backup bundle's plaintext.
const BUNDLE_MAGIC: &[u8] = b"mixtape-keystore-bundle 1\n";

/// What went wrong. No variant carries a key's value.
#[derive(Debug, thiserror::Error)]
pub enum KeystoreError {
    #[error(
        "key names are 1 to {MAX_NAME} lowercase letters, digits, dots, hyphens or underscores, starting with a letter or digit"
    )]
    BadName,
    #[error("a key's name can't look like a key itself; name it after what it is for")]
    NameLooksLikeKey,
    #[error("a key must be 1 to {MAX_VALUE} bytes of text on one line")]
    BadValue,
    #[error("the keystore couldn't be read or written: {0}")]
    Io(#[from] std::io::Error),
    #[error("the hub's keystore identity isn't valid")]
    BadIdentity,
    #[error("that isn't a valid age recipient (age1…)")]
    BadRecipient,
    #[error("that backup couldn't be decrypted with what was given")]
    WrongBackupKey,
    #[error("key {0} couldn't be decrypted with this hub's identity")]
    Undecryptable(String),
    #[error("that file isn't a Mixtape keystore backup")]
    NotABundle,
    #[error("a passphrase can't be empty")]
    EmptyPassphrase,
    #[error("a vault entry's name is 32 lowercase hexadecimal characters")]
    BadEntryName,
    #[error("a vault entry is at most {0} bytes")]
    TooLarge(usize),
}

/// Who a backup is encrypted to.
#[allow(missing_debug_implementations, reason = "holds a passphrase")]
pub enum BackupTo {
    /// A passphrase the owner types (age's scrypt recipient).
    Passphrase(Secret<String>),
    /// An age recipient (`age1…`) whose identity the owner keeps elsewhere.
    Recipient(String),
}

/// What opens a backup.
#[allow(
    missing_debug_implementations,
    reason = "holds a passphrase or identity"
)]
pub enum RestoreWith {
    Passphrase(Secret<String>),
    /// The text of an age identity file (`AGE-SECRET-KEY-1…` lines).
    Identity(Secret<String>),
}

/// The keystore in one state folder.
#[derive(Debug, Clone)]
pub struct Keystore {
    dir: PathBuf,
}

/// A name the keystore accepts: it is also a file name, so no slashes, no leading dot.
/// The same rule `mcp.toml`'s `{secret:<name>}` references follow.
#[must_use]
pub fn valid_name(name: &str) -> bool {
    mixtape_core::catalog::mcp_gateway::valid_key_name(name)
}

fn valid_value(value: &str) -> bool {
    !value.is_empty() && value.len() <= MAX_VALUE && !value.contains(['\n', '\r', '\0'])
}

/// Tells one writer's temp file from another's within this process.
static TEMP_COUNTER: std::sync::atomic::AtomicU32 = std::sync::atomic::AtomicU32::new(0);

/// Writes `bytes` to `path` (mode 0600) through a fresh temp file beside it and a rename,
/// as `mixtape_fs::atomic` does (this crate sits below it): the temp is new
/// (`create_new`, so never through a link or into another writer's temp), synced, renamed
/// over `path`, and the folder is synced so the rename survives a power cut. A failed
/// write removes its temp file.
pub(crate) fn write_private(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    let name = path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("keystore");
    let n = TEMP_COUNTER.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    let tmp = path.with_file_name(format!(".{name}.mixtape-{}-{n}", std::process::id()));
    let result = (|| {
        let mut f = std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&tmp)?;
        f.set_permissions(std::fs::Permissions::from_mode(0o600))?;
        f.write_all(bytes)?;
        f.sync_all()?;
        std::fs::rename(&tmp, path)?;
        // Best effort: the key is written either way, so a folder that can't be synced
        // doesn't turn a done write into an error.
        if let Some(dir) = path.parent()
            && let Ok(d) = std::fs::File::open(dir)
        {
            let _ = d.sync_all();
        }
        Ok(())
    })();
    if result.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    result
}

/// Reads a whole file, at most `cap` bytes of it, into memory that is zeroed when dropped,
/// without reallocating (which would leave a copy behind).
pub(crate) fn read_private(path: &Path, cap: usize) -> std::io::Result<Zeroizing<Vec<u8>>> {
    let f = std::fs::File::open(path)?;
    let len = usize::try_from(f.metadata()?.len()).unwrap_or(usize::MAX);
    let mut buf = Zeroizing::new(Vec::with_capacity(len.min(cap) + 1));
    f.take(u64::try_from(buf.capacity()).unwrap_or(u64::MAX))
        .read_to_end(&mut buf)?;
    Ok(buf)
}

/// Decrypts an age file into memory that is zeroed when dropped. The plaintext is never
/// longer than the ciphertext, so the buffer is sized once.
pub(crate) fn decrypt(
    ciphertext: &[u8],
    identity: &dyn age::Identity,
) -> Option<Zeroizing<Vec<u8>>> {
    let decryptor = age::Decryptor::new_buffered(ciphertext).ok()?;
    let mut reader = decryptor.decrypt(std::iter::once(identity)).ok()?;
    let mut out = Zeroizing::new(Vec::with_capacity(ciphertext.len()));
    reader.read_to_end(&mut out).ok()?;
    Some(out)
}

pub(crate) fn encrypt(
    plaintext: &[u8],
    recipient: &dyn age::Recipient,
) -> Result<Vec<u8>, KeystoreError> {
    let encryptor = age::Encryptor::with_recipients(std::iter::once(recipient))
        .map_err(|_| KeystoreError::BadRecipient)?;
    let mut out = Vec::with_capacity(plaintext.len() + 256);
    let mut writer = encryptor.wrap_output(&mut out)?;
    writer.write_all(plaintext)?;
    writer.finish()?;
    Ok(out)
}

/// Copies text out of a zeroed buffer into a `Secret<String>` sized exactly, so the only
/// plain copy is the one the `Secret` owns.
fn secret_from(bytes: &[u8]) -> Option<Secret<String>> {
    let text = std::str::from_utf8(bytes).ok()?;
    let mut owned = String::with_capacity(text.len());
    owned.push_str(text);
    Some(Secret::new(owned))
}

impl Keystore {
    /// The keystore under `state_dir/keystore`, made (mode 0700) if it's missing. The
    /// folder, and the identity when there is one, are closed to others here, once, rather
    /// than on every read of a key.
    ///
    /// # Errors
    /// If the folder or the identity can't be closed to others.
    pub fn open(state_dir: &Path) -> Result<Self, KeystoreError> {
        let dir = state_dir.join("keystore");
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(&dir)?;
        std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700))?;
        let identity = dir.join(IDENTITY);
        if std::fs::symlink_metadata(&identity).is_ok_and(|m| m.is_file()) {
            std::fs::set_permissions(&identity, std::fs::Permissions::from_mode(0o600))?;
        }
        Ok(Self { dir })
    }

    /// The folder the keystore lives in.
    #[must_use]
    pub fn dir(&self) -> &Path {
        &self.dir
    }

    fn path(&self, name: &str) -> Result<PathBuf, KeystoreError> {
        if !valid_name(name) {
            return Err(KeystoreError::BadName);
        }
        Ok(self.dir.join(format!("{name}{SUFFIX}")))
    }

    /// The hub's identity, made on first use. Made with `create_new`, so two processes
    /// (the hub and `mixtape-hub keystore`) starting at once agree on one.
    pub(crate) fn identity(&self) -> Result<age::x25519::Identity, KeystoreError> {
        let path = self.dir.join(IDENTITY);
        match read_private(&path, IDENTITY_CAP) {
            Ok(bytes) => parse_identity(&bytes).ok_or(KeystoreError::BadIdentity),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                let identity = age::x25519::Identity::generate();
                let text = Zeroizing::new(format!(
                    "# Mixtape hub keystore identity. Back it up with `mixtape-hub keystore export`.\n# public key: {}\n{}\n",
                    identity.to_public(),
                    identity.to_string().expose_secret()
                ));
                let made = std::fs::OpenOptions::new()
                    .write(true)
                    .create_new(true)
                    .mode(0o600)
                    .open(&path);
                match made {
                    Ok(mut f) => {
                        f.write_all(text.as_bytes())?;
                        f.sync_all()?;
                        Ok(identity)
                    }
                    // Another process made it first: use theirs.
                    Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => {
                        parse_identity(&read_private(&path, IDENTITY_CAP)?)
                            .ok_or(KeystoreError::BadIdentity)
                    }
                    Err(e) => Err(e.into()),
                }
            }
            Err(e) => Err(e.into()),
        }
    }

    /// Sets or replaces the key `name`.
    ///
    /// # Errors
    /// A bad name or value, or the file can't be written.
    pub fn set(&self, name: &str, value: &Secret<String>) -> Result<(), KeystoreError> {
        let path = self.path(name)?;
        if mixtape_core::catalog::secret::looks_secret(name) {
            return Err(KeystoreError::NameLooksLikeKey);
        }
        if !valid_value(value.expose()) {
            return Err(KeystoreError::BadValue);
        }
        let recipient = self.identity()?.to_public();
        let ciphertext = encrypt(value.expose().as_bytes(), &recipient)?;
        write_private(&path, &ciphertext)?;
        Ok(())
    }

    /// The key `name`, or None if there is none.
    ///
    /// # Errors
    /// A bad name, an unreadable file, or one this hub's identity can't open.
    pub fn get(&self, name: &str) -> Result<Option<Secret<String>>, KeystoreError> {
        let path = self.path(name)?;
        let ciphertext = match std::fs::read(&path) {
            Ok(b) => b,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(e.into()),
        };
        let identity = self.identity()?;
        let plain = decrypt(&ciphertext, &identity)
            .ok_or_else(|| KeystoreError::Undecryptable(name.to_owned()))?;
        secret_from(&plain)
            .map(Some)
            .ok_or_else(|| KeystoreError::Undecryptable(name.to_owned()))
    }

    /// Whether a key named `name` is stored, without decrypting it.
    #[must_use]
    pub fn has(&self, name: &str) -> bool {
        self.path(name).is_ok_and(|p| p.is_file())
    }

    /// The names of the stored keys, sorted. Nothing is decrypted.
    ///
    /// # Errors
    /// If the folder can't be read.
    pub fn names(&self) -> Result<Vec<String>, KeystoreError> {
        let mut names: Vec<String> = std::fs::read_dir(&self.dir)?
            .filter_map(Result::ok)
            .filter_map(|e| {
                let file = e.file_name().into_string().ok()?;
                let name = file.strip_suffix(SUFFIX)?;
                valid_name(name).then(|| name.to_owned())
            })
            .collect();
        names.sort();
        Ok(names)
    }

    /// Removes the key `name`. Returns whether there was one.
    ///
    /// # Errors
    /// A bad name or the file can't be removed.
    pub fn remove(&self, name: &str) -> Result<bool, KeystoreError> {
        match std::fs::remove_file(self.path(name)?) {
            Ok(()) => Ok(true),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(false),
            Err(e) => Err(e.into()),
        }
    }

    /// Every key, encrypted to `to` as one age file, for an offline backup. Returns the
    /// bundle's bytes and how many keys it holds.
    ///
    /// # Errors
    /// An empty passphrase, a bad recipient, or a key that can't be read.
    pub fn export(&self, to: &BackupTo) -> Result<(Vec<u8>, usize), KeystoreError> {
        let recipient: Box<dyn age::Recipient> = match to {
            BackupTo::Passphrase(p) => {
                if p.expose().is_empty() {
                    return Err(KeystoreError::EmptyPassphrase);
                }
                Box::new(age::scrypt::Recipient::new(SecretString::from(
                    p.expose().clone(),
                )))
            }
            BackupTo::Recipient(r) => Box::new(
                r.trim()
                    .parse::<age::x25519::Recipient>()
                    .map_err(|_| KeystoreError::BadRecipient)?,
            ),
        };
        let names = self.names()?;
        let mut keys = Vec::with_capacity(names.len());
        for name in &names {
            if let Some(value) = self.get(name)? {
                keys.push((name.as_str(), value));
            }
        }
        // Sized up front so the plaintext is never reallocated (and copied) while built.
        let size = BUNDLE_MAGIC.len()
            + keys
                .iter()
                .map(|(n, v)| 2 + n.len() + 4 + v.expose().len())
                .sum::<usize>();
        let mut plain = Zeroizing::new(Vec::with_capacity(size));
        plain.extend_from_slice(BUNDLE_MAGIC);
        for (name, value) in &keys {
            let v = value.expose().as_bytes();
            plain.extend_from_slice(&u16::try_from(name.len()).unwrap_or(0).to_be_bytes());
            plain.extend_from_slice(name.as_bytes());
            plain.extend_from_slice(&u32::try_from(v.len()).unwrap_or(0).to_be_bytes());
            plain.extend_from_slice(v);
        }
        Ok((encrypt(&plain, recipient.as_ref())?, keys.len()))
    }

    /// Puts every key in a backup made by [`Keystore::export`] into this keystore,
    /// replacing keys of the same name. Returns the names restored.
    ///
    /// # Errors
    /// The passphrase or identity doesn't open it, it isn't a bundle, or a key can't be
    /// written.
    pub fn restore(&self, bundle: &[u8], with: &RestoreWith) -> Result<Vec<String>, KeystoreError> {
        let plain = match with {
            RestoreWith::Passphrase(p) => {
                let identity = age::scrypt::Identity::new(SecretString::from(p.expose().clone()));
                decrypt(bundle, &identity)
            }
            RestoreWith::Identity(text) => {
                let identity = parse_identity(text.expose().as_bytes())
                    .ok_or(KeystoreError::WrongBackupKey)?;
                decrypt(bundle, &identity)
            }
        }
        .ok_or(KeystoreError::WrongBackupKey)?;
        let entries = parse_bundle(&plain).ok_or(KeystoreError::NotABundle)?;
        let mut restored = Vec::with_capacity(entries.len());
        for (name, value) in entries {
            self.set(&name, &value)?;
            restored.push(name);
        }
        Ok(restored)
    }
}

/// The first `AGE-SECRET-KEY-1…` line in an identity file.
fn parse_identity(bytes: &[u8]) -> Option<age::x25519::Identity> {
    let text = std::str::from_utf8(bytes).ok()?;
    text.lines()
        .map(str::trim)
        .find(|l| l.starts_with("AGE-SECRET-KEY-"))?
        .parse()
        .ok()
}

/// The keys in a decrypted bundle, each straight into a `Secret`.
fn parse_bundle(plain: &[u8]) -> Option<Vec<(String, Secret<String>)>> {
    let mut rest = plain.strip_prefix(BUNDLE_MAGIC)?;
    let mut out = Vec::new();
    while !rest.is_empty() {
        let (len, tail) = rest.split_at_checked(2)?;
        let name_len = usize::from(u16::from_be_bytes([len[0], len[1]]));
        let (name, tail) = tail.split_at_checked(name_len)?;
        let (len, tail) = tail.split_at_checked(4)?;
        let value_len =
            usize::try_from(u32::from_be_bytes([len[0], len[1], len[2], len[3]])).ok()?;
        let (value, tail) = tail.split_at_checked(value_len)?;
        let name = std::str::from_utf8(name).ok()?;
        if !valid_name(name) {
            return None;
        }
        out.push((name.to_owned(), secret_from(value)?));
        rest = tail;
    }
    Some(out)
}
