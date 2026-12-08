//! The keystore's files: each key an age file in `<state>/keystore/`, and the backup
//! bundle (behind the crate's `store` feature, which pulls in `age`, ML-KEM and scrypt).

use std::io::{Read as _, Write as _};
use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};

use age::secrecy::{ExposeSecret as _, SecretString};
use zeroize::Zeroizing;

use crate::Secret;
use crate::vault::{OVERHEAD as VAULT_OVERHEAD, Vault, list_entry_names};

/// The longest key the keystore takes, in bytes.
pub const MAX_VALUE: usize = 16 * 1024;
/// The longest name, in bytes.
pub const MAX_NAME: usize = 64;

const IDENTITY: &str = "identity.txt";
const LOCK: &str = ".lock";
/// The most of the identity file read: a PQ public key comment plus secret key lines is
/// a few kilobytes.
const IDENTITY_CAP: usize = 4 * MAX_VALUE;
const SUFFIX: &str = ".age";
/// The first line of a backup bundle's plaintext.
const BUNDLE_MAGIC: &[u8] = b"mixtape-keystore-bundle 1\n";
/// Ciphertext read cap when auto-upgrading `<state>/cookies/vault` without a `Vault` handle.
const DEFAULT_VAULT_UPGRADE_CAP: usize = (16 * 1024 * 1024) + VAULT_OVERHEAD;

/// Holds an advisory shared or exclusive lock on `<state>/keystore/.lock`.
/// Dropping the guard closes the file handle and releases the lock.
pub(crate) struct LockGuard {
    _file: std::fs::File,
}

/// One hub identity key: hybrid post-quantum (`ML-KEM-768 + X25519`) or legacy X25519.
pub(crate) enum HubIdentity {
    /// Hybrid post-quantum (`AGE-SECRET-KEY-PQ-1…`, recipient `age1pq1…`), default for
    /// all newly created keystores.
    Pq(age::pq::Identity),
    /// Legacy classical X25519 (`AGE-SECRET-KEY-1…`, recipient `age1…`), transparently
    /// loaded and decrypted for existing hubs.
    LegacyX25519(age::x25519::Identity),
}

impl HubIdentity {
    fn as_identity(&self) -> &dyn age::Identity {
        match self {
            Self::Pq(id) => id,
            Self::LegacyX25519(id) => id,
        }
    }

    fn to_recipient(&self) -> Box<dyn age::Recipient> {
        match self {
            Self::Pq(id) => Box::new(id.to_public()),
            #[allow(
                deprecated,
                reason = "encrypting for un-upgraded legacy X25519 hub keystores"
            )]
            Self::LegacyX25519(id) => Box::new(id.to_public()),
        }
    }

    fn is_pq(&self) -> bool {
        matches!(self, Self::Pq(_))
    }

    fn parse_line(line: &str) -> Option<Self> {
        let trimmed = line.trim();
        if let Ok(pq) = trimmed.parse::<age::pq::Identity>() {
            Some(Self::Pq(pq))
        } else if let Ok(legacy) = trimmed.parse::<age::x25519::Identity>() {
            Some(Self::LegacyX25519(legacy))
        } else {
            None
        }
    }
}

/// One or more identities loaded from `identity.txt` (or a backup restore identity file).
///
/// New keystores hold a single [`HubIdentity::Pq`]. Existing hubs hold a single
/// [`HubIdentity::LegacyX25519`]. During a post-quantum upgrade (or after a crash
/// mid-upgrade), `identity.txt` holds both the new PQ identity and the legacy X25519
/// fallback so every file stays decryptable while all new writes encrypt strictly to the
/// PQ identity.
pub(crate) struct HubIdentities {
    identities: Vec<HubIdentity>,
}

impl HubIdentities {
    fn single_pq(pq: age::pq::Identity) -> Self {
        Self {
            identities: vec![HubIdentity::Pq(pq)],
        }
    }

    /// The recipient used for new writes: prefers hybrid PQ whenever one is present.
    pub(crate) fn primary_recipient(&self) -> Box<dyn age::Recipient> {
        let primary = self
            .identities
            .iter()
            .find(|id| id.is_pq())
            .unwrap_or(&self.identities[0]);
        primary.to_recipient()
    }

    /// Decrypts `ciphertext` using any identity in this set.
    pub(crate) fn decrypt(&self, ciphertext: &[u8]) -> Option<Zeroizing<Vec<u8>>> {
        decrypt_with(
            ciphertext,
            self.identities.iter().map(HubIdentity::as_identity),
        )
    }

    /// True only when at least one PQ identity is present and no legacy X25519 identity
    /// remains.
    fn is_pure_pq(&self) -> bool {
        !self.identities.is_empty() && self.identities.iter().all(HubIdentity::is_pq)
    }

    fn first_pq(&self) -> Option<&age::pq::Identity> {
        self.identities.iter().find_map(|id| match id {
            HubIdentity::Pq(pq) => Some(pq),
            HubIdentity::LegacyX25519(_) => None,
        })
    }

    fn legacy_identities(&self) -> Vec<&age::x25519::Identity> {
        self.identities
            .iter()
            .filter_map(|id| match id {
                HubIdentity::Pq(_) => None,
                HubIdentity::LegacyX25519(legacy) => Some(legacy),
            })
            .collect()
    }
}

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
    #[error("that isn't a valid age recipient (age1… or age1pq1…)")]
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
    /// An age recipient (`age1pq1…` or `age1…`) whose identity the owner keeps elsewhere.
    Recipient(String),
}

/// What opens a backup.
#[allow(
    missing_debug_implementations,
    reason = "holds a passphrase or identity"
)]
pub enum RestoreWith {
    Passphrase(Secret<String>),
    /// The text of an age identity file (`AGE-SECRET-KEY-PQ-1…` and/or `AGE-SECRET-KEY-1…`
    /// lines).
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

/// Decrypts an age file with one or more identities into memory that is zeroed when
/// dropped. The plaintext is never longer than the ciphertext, so the buffer is sized
/// once.
pub(crate) fn decrypt_with<'a>(
    ciphertext: &[u8],
    identities: impl Iterator<Item = &'a dyn age::Identity>,
) -> Option<Zeroizing<Vec<u8>>> {
    let decryptor = age::Decryptor::new_buffered(ciphertext).ok()?;
    let mut reader = decryptor.decrypt(identities).ok()?;
    let mut out = Zeroizing::new(Vec::with_capacity(ciphertext.len()));
    reader.read_to_end(&mut out).ok()?;
    Some(out)
}

fn decrypt(ciphertext: &[u8], identity: &dyn age::Identity) -> Option<Zeroizing<Vec<u8>>> {
    decrypt_with(ciphertext, std::iter::once(identity))
}

pub(crate) fn encrypt(
    plaintext: &[u8],
    recipient: &dyn age::Recipient,
) -> Result<Vec<u8>, KeystoreError> {
    let encryptor = age::Encryptor::with_recipients(std::iter::once(recipient))
        .map_err(|_| KeystoreError::BadRecipient)?;
    // Hybrid PQ headers carry a 1,120-byte encapsulated key (~1.7 KiB header); size up
    // front to avoid reallocating on typical keys.
    let mut out = Vec::with_capacity(plaintext.len() + 2048);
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

fn format_pq_identity(pq: &age::pq::Identity) -> Zeroizing<String> {
    let header = "# Mixtape hub keystore identity. Back it up with `mixtape-hub keystore export`.\n# public key: ";
    let pubkey = pq.to_public().to_string();
    let secret = pq.to_string();
    let mut out = Zeroizing::new(String::with_capacity(
        header.len() + pubkey.len() + 1 + secret.expose_secret().len() + 1,
    ));
    out.push_str(header);
    out.push_str(&pubkey);
    out.push('\n');
    out.push_str(secret.expose_secret());
    out.push('\n');
    out
}

fn format_transitional_identity(
    pq: &age::pq::Identity,
    legacy: &[&age::x25519::Identity],
) -> Zeroizing<String> {
    let header = "# Mixtape hub keystore identity. Back it up with `mixtape-hub keystore export`.\n# public key: ";
    let fallback_comment = "# legacy fallback retained during post-quantum upgrade\n";
    let pubkey = pq.to_public().to_string();
    let pq_sec = pq.to_string();
    let legacy_secs: Vec<SecretString> = legacy.iter().map(|id| id.to_string()).collect();
    let cap = header.len()
        + pubkey.len()
        + 1
        + pq_sec.expose_secret().len()
        + 1
        + fallback_comment.len()
        + legacy_secs
            .iter()
            .map(|s| s.expose_secret().len() + 1)
            .sum::<usize>();
    let mut out = Zeroizing::new(String::with_capacity(cap));
    out.push_str(header);
    out.push_str(&pubkey);
    out.push('\n');
    out.push_str(pq_sec.expose_secret());
    out.push('\n');
    out.push_str(fallback_comment);
    for s in &legacy_secs {
        out.push_str(s.expose_secret());
        out.push('\n');
    }
    out
}

fn same_dir(a: &Path, b: &Path) -> bool {
    match (std::fs::canonicalize(a), std::fs::canonicalize(b)) {
        (Ok(ca), Ok(cb)) => ca == cb,
        _ => a == b,
    }
}

/// Returns `Ok(true)` only when `path` is an actual directory (never a symlink),
/// `Ok(false)` when it is missing or a symlink/non-directory, and propagates other I/O
/// errors (such as permission errors) so callers fail closed.
fn real_dir_if_present(path: &Path) -> Result<bool, KeystoreError> {
    match std::fs::symlink_metadata(path) {
        Ok(m) => Ok(m.is_dir()),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(false),
        Err(e) => Err(e.into()),
    }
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
        for private_file in [IDENTITY, LOCK] {
            let p = dir.join(private_file);
            if std::fs::symlink_metadata(&p).is_ok_and(|m| m.is_file()) {
                std::fs::set_permissions(&p, std::fs::Permissions::from_mode(0o600))?;
            }
        }
        Ok(Self { dir })
    }

    fn open_lock_file(&self) -> Result<std::fs::File, KeystoreError> {
        let path = self.dir.join(LOCK);
        if let Ok(meta) = std::fs::symlink_metadata(&path)
            && !meta.is_file()
        {
            return Err(KeystoreError::Io(std::io::Error::new(
                std::io::ErrorKind::InvalidInput,
                "keystore lock path is not a regular file",
            )));
        }
        let f = std::fs::OpenOptions::new()
            .read(true)
            .write(true)
            .create(true)
            .truncate(false)
            .mode(0o600)
            .open(&path)?;
        f.set_permissions(std::fs::Permissions::from_mode(0o600))?;
        Ok(f)
    }

    /// Acquires a shared lock on `<state>/keystore/.lock` so normal reads and writes can
    /// proceed concurrently with each other while serializing against an exclusive
    /// post-quantum upgrade.
    pub(crate) fn lock_shared(&self) -> Result<LockGuard, KeystoreError> {
        let f = self.open_lock_file()?;
        f.lock_shared()?;
        Ok(LockGuard { _file: f })
    }

    /// Acquires an exclusive lock on `<state>/keystore/.lock` for the full duration of a
    /// post-quantum upgrade (Phases 1–3).
    fn lock_exclusive(&self) -> Result<LockGuard, KeystoreError> {
        let f = self.open_lock_file()?;
        f.lock()?;
        Ok(LockGuard { _file: f })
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

    /// The hub's identity, made on first use as a hybrid post-quantum (`ML-KEM-768 +
    /// X25519`) identity. Made with `create_new`, so two processes (the hub and
    /// `mixtape-hub keystore`) starting at once agree on one. Existing legacy X25519
    /// identities (and transitional multi-identity files during upgrade) are loaded
    /// transparently.
    pub(crate) fn identity(&self) -> Result<HubIdentities, KeystoreError> {
        let path = self.dir.join(IDENTITY);
        match read_private(&path, IDENTITY_CAP) {
            Ok(bytes) => parse_identities(&bytes).ok_or(KeystoreError::BadIdentity),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                let pq = age::pq::Identity::generate();
                let text = format_pq_identity(&pq);
                let made = std::fs::OpenOptions::new()
                    .write(true)
                    .create_new(true)
                    .mode(0o600)
                    .open(&path);
                match made {
                    Ok(mut f) => {
                        f.set_permissions(std::fs::Permissions::from_mode(0o600))?;
                        f.write_all(text.as_bytes())?;
                        f.sync_all()?;
                        if let Ok(d) = std::fs::File::open(&self.dir) {
                            let _ = d.sync_all();
                        }
                        Ok(HubIdentities::single_pq(pq))
                    }
                    // Another process made it first: use theirs.
                    Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => {
                        parse_identities(&read_private(&path, IDENTITY_CAP)?)
                            .ok_or(KeystoreError::BadIdentity)
                    }
                    Err(e) => Err(e.into()),
                }
            }
            Err(e) => Err(e.into()),
        }
    }

    /// Whether this keystore is already using a pure hybrid post-quantum
    /// (`ML-KEM-768 + X25519`) identity with no legacy X25519 fallback remaining.
    ///
    /// Returns `Ok(true)` if `identity.txt` does not exist yet (first use creates a hybrid
    /// PQ identity) or contains only post-quantum identity key(s). Returns `Ok(false)` if a
    /// legacy X25519 identity is still present (including an interrupted upgrade waiting
    /// for [`Keystore::upgrade_to_post_quantum`] to finish).
    ///
    /// # Errors
    /// If `identity.txt` can't be read or isn't valid.
    pub fn is_post_quantum(&self) -> Result<bool, KeystoreError> {
        let _lock = self.lock_shared()?;
        let path = self.dir.join(IDENTITY);
        match read_private(&path, IDENTITY_CAP) {
            Ok(bytes) => Ok(parse_identities(&bytes)
                .ok_or(KeystoreError::BadIdentity)?
                .is_pure_pq()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(true),
            Err(e) => Err(e.into()),
        }
    }

    /// Upgrades a legacy X25519 keystore (and the hub's cookie vault at
    /// `<state>/cookies/vault`, if present) to a hybrid post-quantum (`ML-KEM-768 + X25519`)
    /// identity, re-encrypting every `.age` file atomically.
    ///
    /// Returns `Ok(false)` if the keystore is already pure post-quantum (or has no identity
    /// file yet), and `Ok(true)` if an upgrade (or resume of an interrupted upgrade)
    /// completed.
    ///
    /// Crash & concurrency safety: holds an exclusive lock on `<state>/keystore/.lock`
    /// across all three phases so concurrent reads/writes and concurrent upgrades serialize
    /// cleanly. Phase 1 atomically writes the new PQ identity together with the legacy
    /// X25519 fallback to `identity.txt` (`write_private`, mode 0600, synced). Phase 2
    /// atomically re-encrypts every regular `.age` key and vault entry to the PQ recipient
    /// (failing closed on directory errors and never following symlinks). Phase 3 drops the
    /// legacy fallback from `identity.txt` only after every file succeeds. A crash at any
    /// point leaves every secret readable, and calling this method again resumes with the
    /// same PQ identity.
    ///
    /// # Errors
    /// If `identity.txt` is invalid, a key or vault entry can't be decrypted, or a file
    /// can't be read or written.
    pub fn upgrade_to_post_quantum(&self) -> Result<bool, KeystoreError> {
        self.upgrade_to_post_quantum_with_vaults(&[])
    }

    /// Same as [`Keystore::upgrade_to_post_quantum`], also re-encrypting every entry in the
    /// given [`Vault`] handles (in addition to `<state>/cookies/vault` if it exists) before
    /// dropping the legacy X25519 fallback identity.
    ///
    /// # Errors
    /// If `identity.txt` is invalid, a key or vault entry can't be decrypted, or a file
    /// can't be read or written.
    pub fn upgrade_to_post_quantum_with_vaults(
        &self,
        vaults: &[&Vault],
    ) -> Result<bool, KeystoreError> {
        let _lock = self.lock_exclusive()?;
        let identity_path = self.dir.join(IDENTITY);
        let current = match read_private(&identity_path, IDENTITY_CAP) {
            Ok(bytes) => parse_identities(&bytes).ok_or(KeystoreError::BadIdentity)?,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(false),
            Err(e) => return Err(e.into()),
        };
        if current.is_pure_pq() {
            return Ok(false);
        }

        // Phase 1: persist the target PQ identity alongside all legacy X25519 fallback
        // identities before touching any `.age` file. If resuming an interrupted upgrade,
        // reuse the existing PQ identity so already-reencrypted files remain decryptable.
        let legacy = current.legacy_identities();
        let (pq, needs_phase1_write) = match current.first_pq() {
            Some(existing) => (existing.clone(), false),
            None => (age::pq::Identity::generate(), true),
        };
        if needs_phase1_write {
            let transitional = format_transitional_identity(&pq, &legacy);
            write_private(&identity_path, transitional.as_bytes())?;
        }

        let mut decrypt_identities = Vec::with_capacity(1 + legacy.len());
        decrypt_identities.push(HubIdentity::Pq(pq.clone()));
        for id in legacy {
            decrypt_identities.push(HubIdentity::LegacyX25519(id.clone()));
        }
        let decrypt_set = HubIdentities {
            identities: decrypt_identities,
        };
        let pq_recipient = pq.to_public();

        // Phase 2a: atomically re-encrypt every regular keystore `.age` file to the PQ
        // recipient, failing closed on any directory enumeration error.
        for name in self.names_unlocked()? {
            let file_path = self.path(&name)?;
            let ciphertext = match std::fs::read(&file_path) {
                Ok(b) => b,
                Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
                Err(e) => return Err(e.into()),
            };
            let plain = decrypt_set
                .decrypt(&ciphertext)
                .ok_or_else(|| KeystoreError::Undecryptable(name.clone()))?;
            let new_ct = encrypt(&plain, &pq_recipient)?;
            write_private(&file_path, &new_ct)?;
        }

        // Phase 2b: atomically re-encrypt every regular entry in caller-supplied vaults
        // plus the standard hub cookie vault `<state>/cookies/vault` (when present as real
        // non-symlink directories).
        let mut vault_specs: Vec<(PathBuf, usize)> = Vec::new();
        for vault in vaults {
            let (dir, cap) = vault.upgrade_spec();
            if real_dir_if_present(&dir)? && !vault_specs.iter().any(|(d, _)| same_dir(d, &dir)) {
                vault_specs.push((dir, cap));
            }
        }
        if let Some(state_dir) = self.dir.parent() {
            let cookies_dir = state_dir.join("cookies");
            if real_dir_if_present(&cookies_dir)? {
                let cookies_vault = cookies_dir.join("vault");
                if real_dir_if_present(&cookies_vault)?
                    && !vault_specs.iter().any(|(d, _)| same_dir(d, &cookies_vault))
                {
                    vault_specs.push((cookies_vault, DEFAULT_VAULT_UPGRADE_CAP));
                }
            }
        }

        for (vault_dir, cap) in vault_specs {
            let entries = match list_entry_names(&vault_dir) {
                Ok(names) => names,
                Err(KeystoreError::Io(e)) if e.kind() == std::io::ErrorKind::NotFound => continue,
                Err(e) => return Err(e),
            };
            for entry in entries {
                let entry_path = vault_dir.join(format!("{entry}{SUFFIX}"));
                let ciphertext = match read_private(&entry_path, cap) {
                    Ok(b) => b,
                    Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
                    Err(e) => return Err(e.into()),
                };
                let plain = decrypt_set
                    .decrypt(&ciphertext)
                    .ok_or_else(|| KeystoreError::Undecryptable(entry.clone()))?;
                let new_ct = encrypt(&plain, &pq_recipient)?;
                write_private(&entry_path, &new_ct)?;
            }
        }

        // Phase 3: all files are now synced as pure PQ; atomically finalize identity.txt
        // to hold only the hybrid PQ identity.
        let final_text = format_pq_identity(&pq);
        write_private(&identity_path, final_text.as_bytes())?;
        Ok(true)
    }

    fn set_unlocked(&self, name: &str, value: &Secret<String>) -> Result<(), KeystoreError> {
        let path = self.path(name)?;
        if mixtape_core::catalog::secret::looks_secret(name) {
            return Err(KeystoreError::NameLooksLikeKey);
        }
        if !valid_value(value.expose()) {
            return Err(KeystoreError::BadValue);
        }
        let recipient = self.identity()?.primary_recipient();
        let ciphertext = encrypt(value.expose().as_bytes(), recipient.as_ref())?;
        write_private(&path, &ciphertext)?;
        Ok(())
    }

    /// Sets or replaces the key `name`.
    ///
    /// # Errors
    /// A bad name or value, or the file can't be written.
    pub fn set(&self, name: &str, value: &Secret<String>) -> Result<(), KeystoreError> {
        let _lock = self.lock_shared()?;
        self.set_unlocked(name, value)
    }

    fn get_unlocked(&self, name: &str) -> Result<Option<Secret<String>>, KeystoreError> {
        let path = self.path(name)?;
        let ciphertext = match std::fs::read(&path) {
            Ok(b) => b,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(e.into()),
        };
        let identities = self.identity()?;
        let plain = identities
            .decrypt(&ciphertext)
            .ok_or_else(|| KeystoreError::Undecryptable(name.to_owned()))?;
        secret_from(&plain)
            .map(Some)
            .ok_or_else(|| KeystoreError::Undecryptable(name.to_owned()))
    }

    /// The key `name`, or None if there is none.
    ///
    /// # Errors
    /// A bad name, an unreadable file, or one this hub's identity can't open.
    pub fn get(&self, name: &str) -> Result<Option<Secret<String>>, KeystoreError> {
        let _lock = self.lock_shared()?;
        self.get_unlocked(name)
    }

    /// Whether a key named `name` is stored, without decrypting it.
    #[must_use]
    pub fn has(&self, name: &str) -> bool {
        self.path(name).is_ok_and(|p| p.is_file())
    }

    /// Lists sorted valid keystore key names (regular files only, never following
    /// symlinks). Propagates directory entry errors so callers fail closed.
    fn names_unlocked(&self) -> Result<Vec<String>, KeystoreError> {
        let mut names = Vec::new();
        for entry in std::fs::read_dir(&self.dir)? {
            let entry = entry?;
            let file = entry.file_name();
            let Some(file) = file.to_str() else {
                continue;
            };
            let Some(name) = file.strip_suffix(SUFFIX) else {
                continue;
            };
            if valid_name(name) && entry.file_type()?.is_file() {
                names.push(name.to_owned());
            }
        }
        names.sort();
        Ok(names)
    }

    /// The names of the stored keys, sorted. Nothing is decrypted.
    ///
    /// # Errors
    /// If the folder can't be read.
    pub fn names(&self) -> Result<Vec<String>, KeystoreError> {
        let _lock = self.lock_shared()?;
        self.names_unlocked()
    }

    /// Removes the key `name`. Returns whether there was one.
    ///
    /// # Errors
    /// A bad name or the file can't be removed.
    pub fn remove(&self, name: &str) -> Result<bool, KeystoreError> {
        let path = self.path(name)?;
        let _lock = self.lock_shared()?;
        match std::fs::remove_file(path) {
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
            BackupTo::Recipient(r) => parse_recipient(r)?,
        };
        let _lock = self.lock_shared()?;
        let names = self.names_unlocked()?;
        let mut keys = Vec::with_capacity(names.len());
        for name in &names {
            if let Some(value) = self.get_unlocked(name)? {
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
                let identities = parse_restore_identities(text.expose().as_bytes())
                    .ok_or(KeystoreError::WrongBackupKey)?;
                identities.decrypt(bundle)
            }
        }
        .ok_or(KeystoreError::WrongBackupKey)?;
        let entries = parse_bundle(&plain).ok_or(KeystoreError::NotABundle)?;
        let _lock = self.lock_shared()?;
        let mut restored = Vec::with_capacity(entries.len());
        for (name, value) in entries {
            self.set_unlocked(&name, &value)?;
            restored.push(name);
        }
        Ok(restored)
    }
}

/// Parses a hybrid post-quantum (`age1pq1…`) or classical X25519 (`age1…`) recipient.
fn parse_recipient(s: &str) -> Result<Box<dyn age::Recipient>, KeystoreError> {
    let trimmed = s.trim();
    if let Ok(pq) = trimmed.parse::<age::pq::Recipient>() {
        return Ok(Box::new(pq));
    }
    #[allow(
        deprecated,
        reason = "backups accept classical age1… recipients alongside post-quantum age1pq1… recipients"
    )]
    if let Ok(x25519) = trimmed.parse::<age::x25519::Recipient>() {
        return Ok(Box::new(x25519));
    }
    Err(KeystoreError::BadRecipient)
}

/// Strictly parses `identity.txt`: blank lines and `#` comments are ignored, and every
/// other line must be a valid `AGE-SECRET-KEY-PQ-1…` or `AGE-SECRET-KEY-1…` identity.
fn parse_identities(bytes: &[u8]) -> Option<HubIdentities> {
    let text = std::str::from_utf8(bytes).ok()?;
    let mut identities = Vec::new();
    for line in text.lines().map(str::trim) {
        if line.is_empty() || line.starts_with('#') {
            continue;
        }
        identities.push(HubIdentity::parse_line(line)?);
    }
    (!identities.is_empty()).then_some(HubIdentities { identities })
}

/// Leniently parses an owner's backup identity file for [`RestoreWith::Identity`]:
/// extracts all valid `AGE-SECRET-KEY-PQ-1…` and `AGE-SECRET-KEY-1…` lines while ignoring
/// comments, blank lines, and unrelated entries such as `AGE-PLUGIN-…` lines.
fn parse_restore_identities(bytes: &[u8]) -> Option<HubIdentities> {
    let text = std::str::from_utf8(bytes).ok()?;
    let identities: Vec<HubIdentity> = text
        .lines()
        .map(str::trim)
        .filter(|l| !l.is_empty() && !l.starts_with('#'))
        .filter_map(HubIdentity::parse_line)
        .collect();
    (!identities.is_empty()).then_some(HubIdentities { identities })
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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn generated_identity_is_standard_age_pq_identity_file() {
        let tmp = tempfile::tempdir().unwrap();
        let ks = Keystore::open(tmp.path()).unwrap();
        ks.set("search", &Secret::new("test-key-not-real-0001".to_owned()))
            .unwrap();

        let id_bytes = std::fs::read(ks.dir().join(IDENTITY)).unwrap();
        let id_text = std::str::from_utf8(&id_bytes).unwrap();
        assert!(id_text.contains("# public key: age1pq1"));
        assert!(id_text.contains("AGE-SECRET-KEY-PQ-1"));

        // Standard `age::IdentityFile` (the same parser `rage`/`age` uses) opens it and
        // decrypts the `.age` file directly.
        let file = age::IdentityFile::from_buffer(id_bytes.as_slice()).unwrap();
        let ids = file.into_identities().unwrap();
        let ct = std::fs::read(ks.dir().join("search.age")).unwrap();
        let plain = decrypt_with(&ct, ids.iter().map(|i| i.as_ref() as &dyn age::Identity))
            .expect("standard age::IdentityFile decrypts PQ keystore entry");
        assert_eq!(plain.as_slice(), b"test-key-not-real-0001");
    }

    #[test]
    fn transitional_dual_identity_is_standard_age_identity_file() {
        #[allow(deprecated)]
        let legacy = age::x25519::Identity::generate();
        let pq = age::pq::Identity::generate();
        let text = format_transitional_identity(&pq, &[&legacy]);

        let file = age::IdentityFile::from_buffer(text.as_bytes()).unwrap();
        let ids = file.into_identities().unwrap();
        assert_eq!(ids.len(), 2);

        #[allow(deprecated)]
        let legacy_ct = encrypt(b"legacy-secret", &legacy.to_public()).unwrap();
        let pq_ct = encrypt(b"pq-secret", &pq.to_public()).unwrap();

        let p1 = decrypt_with(
            &legacy_ct,
            ids.iter().map(|i| i.as_ref() as &dyn age::Identity),
        )
        .unwrap();
        let p2 =
            decrypt_with(&pq_ct, ids.iter().map(|i| i.as_ref() as &dyn age::Identity)).unwrap();
        assert_eq!(p1.as_slice(), b"legacy-secret");
        assert_eq!(p2.as_slice(), b"pq-secret");
    }

    #[test]
    fn legacy_x25519_cannot_decrypt_upgraded_pq_ciphertext() {
        let tmp = tempfile::tempdir().unwrap();
        let ks = Keystore::open(tmp.path()).unwrap();

        #[allow(deprecated)]
        let legacy = age::x25519::Identity::generate();
        let legacy_text = format!(
            "# public key: {}\n{}\n",
            legacy.to_public(),
            legacy.to_string().expose_secret()
        );
        write_private(&ks.dir().join(IDENTITY), legacy_text.as_bytes()).unwrap();

        ks.set("search", &Secret::new("test-key-not-real-0001".to_owned()))
            .unwrap();
        let before_ct = std::fs::read(ks.dir().join("search.age")).unwrap();
        assert_eq!(
            decrypt(&before_ct, &legacy).unwrap().as_slice(),
            b"test-key-not-real-0001"
        );

        assert!(ks.upgrade_to_post_quantum().unwrap());
        let after_ct = std::fs::read(ks.dir().join("search.age")).unwrap();
        assert!(
            decrypt(&after_ct, &legacy).is_none(),
            "old X25519 identity must not decrypt upgraded PQ ciphertext"
        );
    }
}
