//! Native pure-Rust WebAuthn Level 2 ES256 (`P-256`, COSE alg `-7`) passkey authenticator
//! and agent-resistant credential store for Mixtape Desktop.
//!
//! Private keys are **never** written in plaintext to any user-readable file on disk.
//! Three key-custodian tiers are supported:
//!
//! - **Tier A (macOS Secure Enclave)**: P-256 keys live inside hardware
//!   (`kSecAttrTokenIDSecureEnclave`) gated by `SecAccessControl` Touch ID / device
//!   presence, falling back seamlessly to Tier B if the Secure Enclave or keychain
//!   entitlement is unavailable.
//! - **Tier B (Zero-root Argon2id + AES-256-GCM encrypted vault, default on Linux &
//!   Windows and fallback on macOS)**: every P-256 private key is encrypted at rest under
//!   a user-chosen Mixtape unlock PIN/passphrase (`>= 6` chars) with random 16-byte salt,
//!   random 12-byte nonce, and AAD binding `(rp_id, credential_id)`. Only non-secret
//!   metadata (`rp_id`, `credential_id`, `user_id`, `public_key_cose`, `sign_count`) is
//!   readable without unlocking, so `status()`, `excludeCredentials`, and
//!   `NoLocalCredential` pre-checks never prompt the user.
//! - **Tier C (Optional Linux Polkit + `pam_fprintd` isolated helper)**: when the
//!   root-owned `/usr/local/libexec/mixtape-passkey-helper` and its dedicated Polkit
//!   policy (`dev.mxtp.passkey.sign`) are installed, private keys live in root-only
//!   `/var/lib/mixtape-passkey/<uid>/passkeys.json` (`0600`) completely unreadable by
//!   same-UID local coding agents, while a non-secret index in `passkeys.json` avoids
//!   ever popping a Polkit Touch ID prompt when no local credential matches.

use std::fmt;
use std::fs;
use std::io::{Read as _, Write as _};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::sync::atomic::{AtomicU32, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

use aes_gcm::aead::{Aead as _, Payload};
use aes_gcm::{Aes256Gcm, KeyInit as _, Nonce};
use argon2::{Algorithm as ArgonAlg, Argon2, Params as ArgonParams, Version as ArgonVersion};
use base64::Engine as _;
use base64::engine::{DecodePaddingMode, GeneralPurpose, GeneralPurposeConfig};
use ciborium::Value as CborValue;
use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{Signature, SigningKey};
use p256::pkcs8::{DecodePrivateKey as _, EncodePrivateKey as _};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};
use tauri::Url;
use zeroize::Zeroizing;

/// COSE algorithm identifier for ES256 (ECDSA w/ SHA-256 on P-256).
pub(crate) const COSE_ALG_ES256: i64 = -7;
/// WebAuthn authenticator data flags for registration: UP (0x01) | UV (0x04) | AT (0x40).
pub(crate) const FLAGS_CREATE: u8 = 0x45;
/// WebAuthn authenticator data flags for assertion: UP (0x01) | UV (0x04).
pub(crate) const FLAGS_GET: u8 = 0x05;
/// Credential ID length in bytes.
pub(crate) const CREDENTIAL_ID_LEN: usize = 32;
/// Maximum accepted challenge length in bytes.
const MAX_CHALLENGE_LEN: usize = 4096;
/// On-disk vault format version (v2: encrypted keys / hardware refs / helper refs only).
const STORE_VERSION: u32 = 2;
/// Minimum unlock PIN/passphrase length in Unicode scalar values.
pub const MIN_PIN_LEN: usize = 6;
/// Domain-separated canary plaintext encrypted under the user's PIN to verify PIN consistency.
const PIN_CHECK_CANARY: &[u8; 32] = b"mixtape-desktop-passkey-pin-v2!!";
const PIN_CHECK_AAD: &[u8] = b"mixtape-passkey-v2-pin-check";

/// Base64url without padding on encode; indifferent to padding on decode.
const B64: GeneralPurpose = GeneralPurpose::new(
    &base64::alphabet::URL_SAFE,
    GeneralPurposeConfig::new()
        .with_encode_padding(false)
        .with_decode_padding_mode(DecodePaddingMode::Indifferent),
);

/// Counter distinguishing concurrent temp files within one process.
static TEMP_COUNTER: AtomicU32 = AtomicU32::new(0);

/// Encodes bytes as unpadded base64url (standard WebAuthn wire format).
#[must_use]
pub fn b64url_encode(bytes: &[u8]) -> String {
    B64.encode(bytes)
}

/// Decodes base64url (padded or unpadded).
///
/// # Errors
/// Returns [`PasskeyError::InvalidInput`] if `input` is not valid base64url.
pub fn b64url_decode(input: &str, field: &'static str) -> Result<Vec<u8>, PasskeyError> {
    B64.decode(input.trim())
        .map_err(|_| PasskeyError::InvalidInput(format!("invalid base64url in {field}")))
}

/// Active key-custodian backend reported to the UI.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum BackendKind {
    /// Tier A: macOS Secure Enclave + Touch ID.
    SecureEnclave,
    /// Tier B: Zero-root Argon2id + AES-256-GCM PIN-encrypted vault.
    EncryptedVault,
    /// Tier C: Linux root-isolated Polkit + `pam_fprintd` helper.
    LinuxPolkitHelper,
}

impl BackendKind {
    /// Short stable identifier exposed on `window.__MIXTAPE_NATIVE_PASSKEY__.backend`.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::SecureEnclave => "secure-enclave",
            Self::EncryptedVault => "encrypted-vault",
            Self::LinuxPolkitHelper => "linux-polkit-helper",
        }
    }
}

/// Argon2id parameters for Tier B key derivation.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct KdfParams {
    pub m_cost_kib: u32,
    pub t_cost: u32,
    pub p_cost: u32,
}

impl KdfParams {
    /// Production parameters: 64 MiB RAM, 3 iterations, 1 lane.
    pub const PRODUCTION: Self = Self {
        m_cost_kib: 65_536,
        t_cost: 3,
        p_cost: 1,
    };

    /// Fast parameters for unit and integration tests (4 MiB, 1 iter, 1 lane).
    pub const TESTING: Self = Self {
        m_cost_kib: 4_096,
        t_cost: 1,
        p_cost: 1,
    };
}

impl Default for KdfParams {
    fn default() -> Self {
        Self::PRODUCTION
    }
}

/// Structured authenticator error mapped to WebAuthn `DOMException` names over IPC.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PasskeyError {
    /// Origin/RP-ID mismatch, non-HTTPS origin (except localhost), IP origin, or phishing.
    Security(String),
    /// Malformed request options, short PIN, or empty/invalid challenge.
    InvalidInput(String),
    /// Requested credential parameters do not allow ES256 (`-7`).
    NotSupported(String),
    /// An `excludeCredentials` entry matches an already-enrolled local passkey.
    InvalidState(String),
    /// No local credential exists for this RP / `allowCredentials` (returned without prompting).
    NoLocalCredential,
    /// User cancelled, entered wrong PIN, or OS verification failed (fail closed).
    NotAllowed(String),
    /// Local credential store I/O, permission, symlink, or integrity error.
    Store(String),
}

impl PasskeyError {
    /// Machine-readable error code returned to the hub init script.
    #[must_use]
    pub const fn code(&self) -> &'static str {
        match self {
            Self::Security(_) => "security_error",
            Self::InvalidInput(_) => "invalid_input",
            Self::NotSupported(_) => "not_supported",
            Self::InvalidState(_) => "invalid_state",
            Self::NoLocalCredential => "no_local_credential",
            Self::NotAllowed(_) => "not_allowed",
            Self::Store(_) => "store_error",
        }
    }

    /// Standard WebAuthn `DOMException` name.
    #[must_use]
    pub const fn dom_name(&self) -> &'static str {
        match self {
            Self::Security(_) => "SecurityError",
            Self::InvalidInput(_) => "TypeError",
            Self::NotSupported(_) => "NotSupportedError",
            Self::InvalidState(_) => "InvalidStateError",
            Self::NoLocalCredential | Self::NotAllowed(_) => "NotAllowedError",
            Self::Store(_) => "UnknownError",
        }
    }

    /// Wire JSON error payload returned by Tauri IPC commands.
    #[must_use]
    pub fn to_ipc_payload(&self) -> IpcErrorPayload {
        IpcErrorPayload {
            error: self.to_string(),
            code: self.code().to_owned(),
            dom_name: self.dom_name().to_owned(),
        }
    }
}

/// Structured IPC error serialized back to the `hub` webview init script.
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct IpcErrorPayload {
    pub error: String,
    pub code: String,
    pub dom_name: String,
}

impl fmt::Display for PasskeyError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Security(m)
            | Self::InvalidInput(m)
            | Self::NotSupported(m)
            | Self::InvalidState(m)
            | Self::NotAllowed(m)
            | Self::Store(m) => f.write_str(m),
            Self::NoLocalCredential => f.write_str("No local desktop passkey enrolled."),
        }
    }
}

impl std::error::Error for PasskeyError {}

/// Prompt mode for the local Tier B unlock PIN modal window.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum PinPromptKind {
    /// First-ever Tier B enrolment: user chooses and confirms a new unlock PIN/passphrase.
    CreateFirstPin,
    /// Subsequent Tier B enrolment: user unlocks the existing vault PIN.
    UnlockForCreate,
    /// Signing an assertion (`webauthn.get`): user enters the unlock PIN.
    UnlockForGet,
}

/// Context shown in the native local Tauri unlock modal (never in the remote hub webview).
#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct PinPromptRequest {
    pub kind: PinPromptKind,
    pub origin: String,
    pub rp_id: String,
    pub linux_helper_hint: bool,
}

/// Injectable unlock PIN/passphrase provider for Tier B encrypted vaults.
/// Production uses the native local Tauri `passkey-prompt` modal window; tests inject a fake.
pub trait PinProvider: fmt::Debug + Send + Sync {
    /// Requests the user's unlock PIN/passphrase. Must fail closed on cancel or timeout.
    ///
    /// # Errors
    /// Returns [`PasskeyError::NotAllowed`] on cancellation or denial.
    fn request_pin(&self, req: &PinPromptRequest) -> Result<Zeroizing<String>, PasskeyError>;
}

/// WebAuthn `PublicKeyCredentialRpEntity`.
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct RpEntity {
    #[serde(default)]
    pub id: Option<String>,
    #[serde(default)]
    pub name: Option<String>,
}

/// WebAuthn `PublicKeyCredentialUserEntity`.
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct UserEntity {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub display_name: Option<String>,
}

/// WebAuthn `PublicKeyCredentialParameters`.
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct PubKeyCredParam {
    #[serde(rename = "type")]
    pub kind: String,
    pub alg: i64,
}

/// WebAuthn `PublicKeyCredentialDescriptor`.
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CredentialDescriptor {
    pub id: String,
    #[serde(rename = "type", default)]
    pub kind: Option<String>,
}

/// `PublicKeyCredentialCreationOptions` accepted by [`PasskeyStore::create`].
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CreateOptions {
    pub challenge: String,
    #[serde(default)]
    pub rp: RpEntity,
    #[serde(default)]
    pub user: Option<UserEntity>,
    #[serde(default)]
    pub pub_key_cred_params: Vec<PubKeyCredParam>,
    #[serde(default)]
    pub exclude_credentials: Vec<CredentialDescriptor>,
    #[serde(default)]
    pub timeout: Option<u64>,
}

/// `PublicKeyCredentialRequestOptions` accepted by [`PasskeyStore::get`].
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct GetOptions {
    pub challenge: String,
    #[serde(default)]
    pub rp_id: Option<String>,
    #[serde(default)]
    pub allow_credentials: Vec<CredentialDescriptor>,
    #[serde(default)]
    pub user_verification: Option<String>,
    #[serde(default)]
    pub timeout: Option<u64>,
}

/// Status response returned by `passkey_status`.
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PasskeyStatus {
    pub available: bool,
    pub has_credential: bool,
    pub backend: BackendKind,
}

/// Attestation payload inside [`CreateResponse`].
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AttestationResponse {
    pub attestation_object: String,
    #[serde(rename = "clientDataJSON")]
    pub client_data_json: String,
    pub transports: Vec<String>,
}

/// Wire JSON returned by [`PasskeyStore::create`], matching `RegisterPublicKeyCredential`.
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CreateResponse {
    pub id: String,
    pub raw_id: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub response: AttestationResponse,
}

/// Assertion payload inside [`GetResponse`].
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AssertionResponse {
    pub authenticator_data: String,
    #[serde(rename = "clientDataJSON")]
    pub client_data_json: String,
    pub signature: String,
    pub user_handle: Option<String>,
}

/// Wire JSON returned by [`PasskeyStore::get`], matching `PublicKeyCredential`.
#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct GetResponse {
    pub id: String,
    pub raw_id: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub response: AssertionResponse,
}

#[derive(Serialize)]
struct CollectedClientData<'a> {
    #[serde(rename = "type")]
    kind: &'a str,
    challenge: &'a str,
    origin: &'a str,
    #[serde(rename = "crossOrigin")]
    cross_origin: bool,
}

/// Argon2id + AES-256-GCM encrypted blob stored in `passkeys.json` (Tier B).
#[derive(Clone, Serialize, Deserialize)]
struct EncryptedBlob {
    salt: String,
    nonce: String,
    ciphertext: String,
    m_cost_kib: u32,
    t_cost: u32,
    p_cost: u32,
}

impl fmt::Debug for EncryptedBlob {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("EncryptedBlob")
            .field("m_cost_kib", &self.m_cost_kib)
            .field("t_cost", &self.t_cost)
            .field("p_cost", &self.p_cost)
            .finish_non_exhaustive()
    }
}

/// Where a credential's private signing key lives — NEVER raw plaintext in `passkeys.json`.
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(tag = "storage", rename_all = "kebab-case")]
enum StoredKeyMaterial {
    /// Tier B: PKCS#8 DER encrypted under the user's PIN with Argon2id + AES-256-GCM.
    Encrypted(EncryptedBlob),
    /// Tier A (macOS): private key lives in Secure Enclave hardware under `label`.
    SecureEnclave { label: String },
    /// Tier C (Linux): private key lives in root-owned `/var/lib/mixtape-passkey/<uid>/`.
    LinuxHelper,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
struct StoredCredential {
    rp_id: String,
    credential_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    user_id: Option<String>,
    public_key_cose: String,
    sign_count: u32,
    created_at: u64,
    #[serde(flatten)]
    key: StoredKeyMaterial,
}

#[derive(Clone, Default, Serialize, Deserialize)]
struct StoreFile {
    #[serde(default = "default_store_version")]
    version: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pin_check: Option<EncryptedBlob>,
    #[serde(default)]
    credentials: Vec<StoredCredential>,
}

const fn default_store_version() -> u32 {
    STORE_VERSION
}

/// Device-bound ES256 WebAuthn authenticator backed by an agent-resistant store.
pub struct PasskeyStore {
    path: PathBuf,
    kdf: KdfParams,
    enable_os_backends: bool,
    state: Mutex<StoreFile>,
}

impl fmt::Debug for PasskeyStore {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let count = self.state.lock().map_or_default(|s| s.credentials.len());
        f.debug_struct("PasskeyStore")
            .field("path", &self.path)
            .field("kdf", &self.kdf)
            .field("enable_os_backends", &self.enable_os_backends)
            .field("credential_count", &count)
            .finish()
    }
}

/// Default per-user path for Mixtape Desktop's passkey store:
/// - macOS: `~/Library/Application Support/mixtape-desktop/passkeys.json`
/// - Linux / Unix: `$XDG_STATE_HOME/mixtape-desktop/passkeys.json` or
///   `~/.local/state/mixtape-desktop/passkeys.json`
/// - Windows: `%LOCALAPPDATA%\mixtape-desktop\passkeys.json`
///
/// # Errors
/// When no home / user state directory can be resolved.
pub fn default_store_path() -> Result<PathBuf, PasskeyError> {
    #[cfg(target_os = "macos")]
    {
        let home = home_dir()?;
        Ok(home.join("Library/Application Support/mixtape-desktop/passkeys.json"))
    }
    #[cfg(all(unix, not(target_os = "macos")))]
    {
        if let Some(xdg) = std::env::var_os("XDG_STATE_HOME") {
            let p = PathBuf::from(xdg);
            if p.is_absolute() {
                return Ok(p.join("mixtape-desktop/passkeys.json"));
            }
        }
        let home = home_dir()?;
        Ok(home.join(".local/state/mixtape-desktop/passkeys.json"))
    }
    #[cfg(target_os = "windows")]
    {
        if let Some(local) = std::env::var_os("LOCALAPPDATA") {
            let p = PathBuf::from(local);
            if p.is_absolute() {
                return Ok(p.join("mixtape-desktop").join("passkeys.json"));
            }
        }
        let home = std::env::var_os("USERPROFILE")
            .map(PathBuf::from)
            .filter(|p| p.is_absolute())
            .ok_or_else(|| PasskeyError::Store("USERPROFILE is not set.".to_owned()))?;
        Ok(home
            .join("AppData")
            .join("Local")
            .join("mixtape-desktop")
            .join("passkeys.json"))
    }
}

#[cfg(unix)]
fn home_dir() -> Result<PathBuf, PasskeyError> {
    std::env::var_os("HOME")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
        .ok_or_else(|| PasskeyError::Store("HOME is not set.".to_owned()))
}

impl PasskeyStore {
    /// Opens (or initializes empty in memory) the passkey store at `path` with
    /// production Argon2id parameters and OS hardware/Polkit tier auto-detection.
    ///
    /// Refuses symlinks (`O_NOFOLLOW`) and overly permissive files (`mode & 0o077 != 0`).
    ///
    /// # Errors
    /// Returns [`PasskeyError::Store`] on symlink, bad permissions, or corrupt JSON.
    pub fn open(path: PathBuf) -> Result<Self, PasskeyError> {
        Self::open_with_options(path, KdfParams::PRODUCTION, true)
    }

    /// Opens an isolated Tier B encrypted vault with custom [`KdfParams`] and OS
    /// hardware/helper backends disabled (used by deterministic tests).
    ///
    /// # Errors
    /// Returns [`PasskeyError::Store`] on symlink, bad permissions, or corrupt JSON.
    pub fn open_vault_only(path: PathBuf, kdf: KdfParams) -> Result<Self, PasskeyError> {
        Self::open_with_options(path, kdf, false)
    }

    fn open_with_options(
        path: PathBuf,
        kdf: KdfParams,
        enable_os_backends: bool,
    ) -> Result<Self, PasskeyError> {
        let dir = path
            .parent()
            .ok_or_else(|| PasskeyError::Store("passkey store path has no parent".to_owned()))?;
        ensure_not_symlink(dir, "state directory")?;

        let file = match open_private_file_read(&path)? {
            Some(bytes) => {
                let parsed = serde_json::from_slice::<StoreFile>(&bytes)
                    .map_err(|e| PasskeyError::Store(format!("corrupt passkey store: {e}")))?;
                if parsed.version != STORE_VERSION {
                    return Err(PasskeyError::Store(format!(
                        "unsupported passkey store version {}; refusing legacy unencrypted store",
                        parsed.version
                    )));
                }
                parsed
            }
            None => StoreFile {
                version: STORE_VERSION,
                pin_check: None,
                credentials: Vec::new(),
            },
        };
        Ok(Self {
            path,
            kdf,
            enable_os_backends,
            state: Mutex::new(file),
        })
    }

    /// Opens the passkey store at [`default_store_path`].
    ///
    /// # Errors
    /// Returns [`PasskeyError::Store`] if the path cannot be resolved or opened.
    pub fn open_default() -> Result<Self, PasskeyError> {
        Self::open(default_store_path()?)
    }

    /// Reports the active key-custodian backend that will be used for new passkeys.
    #[must_use]
    pub fn active_backend(&self) -> BackendKind {
        if self.enable_os_backends {
            #[cfg(target_os = "macos")]
            {
                return BackendKind::SecureEnclave;
            }
            #[cfg(target_os = "linux")]
            {
                if crate::linux_helper::is_helper_installed() {
                    return BackendKind::LinuxPolkitHelper;
                }
            }
        }
        BackendKind::EncryptedVault
    }

    /// Returns whether this store holds a local credential for `rp_id` (and matching at
    /// least one entry in `allow_ids` when `allow_ids` is non-empty). Never prompts.
    #[must_use]
    pub fn has_credential_for(&self, rp_id: &str, allow_ids: &[String]) -> bool {
        let rp = rp_id.trim().to_ascii_lowercase();
        if rp.is_empty() {
            return false;
        }
        let guard = self.lock();
        if allow_ids.is_empty() {
            return guard.credentials.iter().any(|c| c.rp_id == rp);
        }
        let decoded_allowed: Vec<Vec<u8>> = allow_ids
            .iter()
            .filter_map(|id| b64url_decode(id, "allowCredentials").ok())
            .collect();
        guard.credentials.iter().any(|c| {
            c.rp_id == rp
                && b64url_decode(&c.credential_id, "credential_id")
                    .is_ok_and(|stored| decoded_allowed.contains(&stored))
        })
    }

    /// Returns status metadata for `rp_id` without prompting the user.
    #[must_use]
    pub fn status_for(&self, rp_id: &str, allow_ids: &[String]) -> PasskeyStatus {
        PasskeyStatus {
            available: true,
            has_credential: self.has_credential_for(rp_id, allow_ids),
            backend: self.active_backend(),
        }
    }

    /// Creates a new device-bound ES256 passkey (`webauthn.create`), persisting it
    /// atomically before returning the WebAuthn attestation response.
    ///
    /// On failure while saving, in-memory state is never mutated (clean rollback).
    ///
    /// # Errors
    /// Rejects invalid origins, RP-ID mismatches, non-ES256 params, excluded credentials
    /// (`InvalidStateError`), cancelled/wrong PIN or biometric auth, and storage errors.
    pub fn create(
        &self,
        origin: &str,
        options: &CreateOptions,
        pin_provider: &dyn PinProvider,
    ) -> Result<CreateResponse, PasskeyError> {
        let (canonical_origin, rp_id) = validate_origin_and_rp(origin, options.rp.id.as_deref())?;
        let challenge_bytes = validate_challenge(&options.challenge)?;
        let challenge_b64 = b64url_encode(&challenge_bytes);

        let allows_es256 = options
            .pub_key_cred_params
            .iter()
            .any(|p| p.kind == "public-key" && p.alg == COSE_ALG_ES256);
        if !allows_es256 {
            return Err(PasskeyError::NotSupported(
                "Only ES256 (alg -7) passkeys are supported.".to_owned(),
            ));
        }

        // Check excludeCredentials BEFORE triggering any PIN modal or OS Touch ID prompt.
        let excluded: Vec<Vec<u8>> = options
            .exclude_credentials
            .iter()
            .map(|c| b64url_decode(&c.id, "excludeCredentials.id"))
            .collect::<Result<_, _>>()?;
        if !excluded.is_empty() {
            let guard = self.lock();
            if has_excluded(&guard.credentials, &rp_id, &excluded) {
                return Err(PasskeyError::InvalidState(
                    "A desktop passkey for this hub is already enrolled.".to_owned(),
                ));
            }
        }

        let user_id = options
            .user
            .as_ref()
            .map(|u| u.id.trim())
            .filter(|s| !s.is_empty())
            .map(str::to_owned);

        // Tier C: Linux Polkit isolated helper (when installed).
        #[cfg(target_os = "linux")]
        if self.enable_os_backends && crate::linux_helper::is_helper_installed() {
            return self.create_via_linux_helper(
                &canonical_origin,
                &rp_id,
                user_id,
                options,
                &excluded,
            );
        }

        // Tier A: macOS Secure Enclave (falls back to Tier B if unavailable).
        #[cfg(target_os = "macos")]
        if self.enable_os_backends {
            match self.try_create_secure_enclave(
                &canonical_origin,
                &rp_id,
                &challenge_b64,
                user_id.clone(),
                &excluded,
            ) {
                Ok(resp) => return Ok(resp),
                Err(SeCreateErr::Unavailable) => {}
                Err(SeCreateErr::Fatal(e)) => return Err(e),
            }
        }

        // Tier B: Zero-root Argon2id + AES-256-GCM PIN-encrypted vault.
        self.create_encrypted_vault(
            &canonical_origin,
            &rp_id,
            &challenge_b64,
            user_id,
            &excluded,
            pin_provider,
        )
    }

    /// Signs a WebAuthn assertion (`webauthn.get`) using an enrolled local ES256 passkey.
    ///
    /// If no matching local credential exists for `rp_id` / `allowCredentials`, immediately
    /// returns [`PasskeyError::NoLocalCredential`] **without** prompting the user.
    ///
    /// # Errors
    /// Rejects invalid origins, RP-ID mismatches, empty challenges, missing local
    /// credentials, cancelled/wrong PIN or biometric auth, and storage errors.
    pub fn get(
        &self,
        origin: &str,
        options: &GetOptions,
        pin_provider: &dyn PinProvider,
    ) -> Result<GetResponse, PasskeyError> {
        let (canonical_origin, rp_id) = validate_origin_and_rp(origin, options.rp_id.as_deref())?;
        let challenge_bytes = validate_challenge(&options.challenge)?;
        let challenge_b64 = b64url_encode(&challenge_bytes);

        let allowed: Vec<Vec<u8>> = options
            .allow_credentials
            .iter()
            .map(|c| b64url_decode(&c.id, "allowCredentials.id"))
            .collect::<Result<_, _>>()?;

        // Locate a matching local credential BEFORE triggering any prompt.
        let matched = {
            let guard = self.lock();
            find_matching_credential(&guard.credentials, &rp_id, &allowed).cloned()
        };
        let Some(cred) = matched else {
            return Err(PasskeyError::NoLocalCredential);
        };

        match &cred.key {
            StoredKeyMaterial::Encrypted(_) => self.get_encrypted_vault(
                &canonical_origin,
                &rp_id,
                &challenge_b64,
                &cred.credential_id,
                pin_provider,
            ),
            StoredKeyMaterial::SecureEnclave { label } => {
                #[cfg(target_os = "macos")]
                {
                    self.get_secure_enclave(
                        &canonical_origin,
                        &rp_id,
                        &challenge_b64,
                        &cred.credential_id,
                        label,
                    )
                }
                #[cfg(not(target_os = "macos"))]
                {
                    let _ = label;
                    Err(PasskeyError::NotAllowed(
                        "Secure Enclave credential is only usable on macOS.".to_owned(),
                    ))
                }
            }
            StoredKeyMaterial::LinuxHelper => {
                #[cfg(target_os = "linux")]
                {
                    crate::linux_helper::invoke_get(&canonical_origin, options)
                }
                #[cfg(not(target_os = "linux"))]
                {
                    Err(PasskeyError::NotAllowed(
                        "Linux Polkit helper credential is only usable on Linux.".to_owned(),
                    ))
                }
            }
        }
    }

    fn create_encrypted_vault(
        &self,
        canonical_origin: &str,
        rp_id: &str,
        challenge_b64: &str,
        user_id: Option<String>,
        excluded: &[Vec<u8>],
        pin_provider: &dyn PinProvider,
    ) -> Result<CreateResponse, PasskeyError> {
        let existing_pin_check = { self.lock().pin_check.clone() };
        let prompt_kind = if existing_pin_check.is_some() {
            PinPromptKind::UnlockForCreate
        } else {
            PinPromptKind::CreateFirstPin
        };
        let pin = pin_provider.request_pin(&PinPromptRequest {
            kind: prompt_kind,
            origin: canonical_origin.to_owned(),
            rp_id: rp_id.to_owned(),
            linux_helper_hint: cfg!(target_os = "linux") && self.enable_os_backends,
        })?;
        validate_pin(&pin)?;

        // If the vault already has a PIN check, verify the user entered the matching PIN.
        if let Some(ref check) = existing_pin_check {
            verify_pin_check(check, &pin)?;
        }

        // Generate fresh P-256 signing key and immediately wrap PKCS#8 DER in Zeroizing.
        let signing_key = generate_p256_signing_key()?;
        let pkcs8_doc = signing_key
            .to_pkcs8_der()
            .map_err(|e| PasskeyError::Store(format!("failed to encode P-256 key: {e}")))?;
        let pkcs8_raw = Zeroizing::new(pkcs8_doc.as_bytes().to_vec());
        drop(pkcs8_doc);

        let cred_id = random_credential_id()?;
        let cred_id_b64 = b64url_encode(&cred_id);

        let cose_key = cose_key_from_signing_key(&signing_key)?;
        let aad = credential_aad(rp_id, &cred_id_b64);
        let encrypted_key = encrypt_blob(&pkcs8_raw, &pin, &aad, self.kdf)?;
        drop(pkcs8_raw);
        drop(signing_key);

        let new_pin_check = if existing_pin_check.is_none() {
            Some(encrypt_blob(
                PIN_CHECK_CANARY,
                &pin,
                PIN_CHECK_AAD,
                self.kdf,
            )?)
        } else {
            None
        };
        drop(pin);

        let response =
            build_create_response(canonical_origin, rp_id, challenge_b64, &cred_id, &cose_key)?;

        // Clone-then-save rollback: only swap in-memory state AFTER atomic persistence succeeds.
        let mut guard = self.lock();
        if !excluded.is_empty() && has_excluded(&guard.credentials, rp_id, excluded) {
            return Err(PasskeyError::InvalidState(
                "A desktop passkey for this hub is already enrolled.".to_owned(),
            ));
        }
        // Prevent first-PIN split-brain if another concurrent create initialized the vault.
        if existing_pin_check.is_none() && guard.pin_check.is_some() {
            return Err(PasskeyError::NotAllowed(
                "Passkey vault was initialized concurrently; please retry.".to_owned(),
            ));
        }
        let mut next = guard.clone();
        if next.pin_check.is_none() {
            next.pin_check = new_pin_check;
        }
        next.credentials.push(StoredCredential {
            rp_id: rp_id.to_owned(),
            credential_id: cred_id_b64,
            user_id,
            public_key_cose: b64url_encode(&cose_key),
            sign_count: 0,
            created_at: now_unix(),
            key: StoredKeyMaterial::Encrypted(encrypted_key),
        });
        save_store_file(&self.path, &next)?;
        let old = std::mem::replace(&mut *guard, next);
        drop(guard);
        drop(old);

        Ok(response)
    }

    fn get_encrypted_vault(
        &self,
        canonical_origin: &str,
        rp_id: &str,
        challenge_b64: &str,
        target_cred_id: &str,
        pin_provider: &dyn PinProvider,
    ) -> Result<GetResponse, PasskeyError> {
        let pin = pin_provider.request_pin(&PinPromptRequest {
            kind: PinPromptKind::UnlockForGet,
            origin: canonical_origin.to_owned(),
            rp_id: rp_id.to_owned(),
            linux_helper_hint: cfg!(target_os = "linux") && self.enable_os_backends,
        })?;
        validate_pin(&pin)?;

        let mut guard = self.lock();
        let idx = guard
            .credentials
            .iter()
            .position(|c| c.rp_id == rp_id && c.credential_id == target_cred_id)
            .ok_or(PasskeyError::NoLocalCredential)?;

        let StoredKeyMaterial::Encrypted(ref blob) = guard.credentials[idx].key else {
            return Err(PasskeyError::Store(
                "unexpected credential storage tier".to_owned(),
            ));
        };

        let next_count = guard.credentials[idx]
            .sign_count
            .checked_add(1)
            .ok_or_else(|| PasskeyError::Store("passkey sign counter overflow".to_owned()))?;

        let aad = credential_aad(rp_id, target_cred_id);
        let pkcs8_bytes = decrypt_blob(blob, &pin, &aad)
            .map_err(|_| PasskeyError::NotAllowed("Incorrect passkey PIN.".to_owned()))?;
        drop(pin);

        let signing_key = SigningKey::from_pkcs8_der(&pkcs8_bytes)
            .map_err(|e| PasskeyError::Store(format!("corrupt stored P-256 key: {e}")))?;
        drop(pkcs8_bytes);

        let parts = build_assertion_payload(canonical_origin, rp_id, challenge_b64, next_count)?;
        let sig: Signature = signing_key.sign(&parts.signed_payload);
        let der_sig = sig.to_der();
        drop(signing_key);

        // Clone-then-save rollback: only commit incremented sign_count after atomic write succeeds.
        let mut next = guard.clone();
        next.credentials[idx].sign_count = next_count;
        save_store_file(&self.path, &next)?;
        let old = std::mem::replace(&mut *guard, next);
        drop(guard);
        drop(old);

        Ok(GetResponse {
            id: target_cred_id.to_owned(),
            raw_id: target_cred_id.to_owned(),
            kind: "public-key".to_owned(),
            response: AssertionResponse {
                authenticator_data: b64url_encode(&parts.auth_data),
                client_data_json: b64url_encode(&parts.client_data_json),
                signature: b64url_encode(der_sig.as_bytes()),
                user_handle: None,
            },
        })
    }

    #[cfg(target_os = "linux")]
    fn create_via_linux_helper(
        &self,
        canonical_origin: &str,
        rp_id: &str,
        user_id: Option<String>,
        options: &CreateOptions,
        excluded: &[Vec<u8>],
    ) -> Result<CreateResponse, PasskeyError> {
        let resp = crate::linux_helper::invoke_create(canonical_origin, options)?;
        let cose_b64 = extract_cose_from_attestation(&resp.response.attestation_object)?;

        // Persist non-secret index marker so status/NoLocalCredential never triggers pkexec.
        let mut guard = self.lock();
        if !excluded.is_empty() && has_excluded(&guard.credentials, rp_id, excluded) {
            return Err(PasskeyError::InvalidState(
                "A desktop passkey for this hub is already enrolled.".to_owned(),
            ));
        }
        let mut next = guard.clone();
        next.credentials.push(StoredCredential {
            rp_id: rp_id.to_owned(),
            credential_id: resp.id.clone(),
            user_id,
            public_key_cose: cose_b64,
            sign_count: 0,
            created_at: now_unix(),
            key: StoredKeyMaterial::LinuxHelper,
        });
        save_store_file(&self.path, &next)?;
        let old = std::mem::replace(&mut *guard, next);
        drop(guard);
        drop(old);
        Ok(resp)
    }

    #[cfg(target_os = "macos")]
    fn try_create_secure_enclave(
        &self,
        canonical_origin: &str,
        rp_id: &str,
        challenge_b64: &str,
        user_id: Option<String>,
        excluded: &[Vec<u8>],
    ) -> Result<CreateResponse, SeCreateErr> {
        use security_framework::access_control::{ProtectionMode, SecAccessControl};
        use security_framework::item::Location;
        use security_framework::key::{GenerateKeyOptions, KeyType, SecKey, Token};
        use security_framework_sys::access_control::{
            kSecAccessControlPrivateKeyUsage, kSecAccessControlUserPresence,
        };

        let cred_id = random_credential_id().map_err(SeCreateErr::Fatal)?;
        let cred_id_b64 = b64url_encode(&cred_id);
        let key_label = format!("dev.mxtp.passkey.{cred_id_b64}");

        let access = SecAccessControl::create_with_protection(
            Some(ProtectionMode::AccessibleWhenUnlockedThisDeviceOnly),
            kSecAccessControlUserPresence | kSecAccessControlPrivateKeyUsage,
        )
        .map_err(|_| SeCreateErr::Unavailable)?;

        let mut opts = GenerateKeyOptions::default();
        opts.set_key_type(KeyType::ec_sec_prime_random())
            .set_size_in_bits(256)
            .set_token(Token::SecureEnclave)
            .set_location(Location::DataProtectionKeychain)
            .set_label(&key_label)
            .set_access_control(access);

        let priv_key = SecKey::new(&opts).map_err(|_| SeCreateErr::Unavailable)?;

        let pub_key = priv_key.public_key().ok_or_else(|| {
            delete_dpk_private_key(&key_label);
            SeCreateErr::Fatal(PasskeyError::Store(
                "Secure Enclave key missing public key".to_owned(),
            ))
        })?;
        let raw_pub = pub_key.external_representation().ok_or_else(|| {
            delete_dpk_private_key(&key_label);
            SeCreateErr::Fatal(PasskeyError::Store(
                "Secure Enclave public key export failed".to_owned(),
            ))
        })?;
        let pub_bytes = raw_pub.bytes();
        if pub_bytes.len() != 65 || pub_bytes[0] != 0x04 {
            delete_dpk_private_key(&key_label);
            return Err(SeCreateErr::Fatal(PasskeyError::Store(
                "unexpected Secure Enclave P-256 public key format".to_owned(),
            )));
        }
        let cose_key =
            encode_es256_cose_key(&pub_bytes[1..33], &pub_bytes[33..65]).map_err(|e| {
                delete_dpk_private_key(&key_label);
                SeCreateErr::Fatal(e)
            })?;

        let response =
            build_create_response(canonical_origin, rp_id, challenge_b64, &cred_id, &cose_key)
                .map_err(|e| {
                    delete_dpk_private_key(&key_label);
                    SeCreateErr::Fatal(e)
                })?;

        let mut guard = self.lock();
        if !excluded.is_empty() && has_excluded(&guard.credentials, rp_id, excluded) {
            delete_dpk_private_key(&key_label);
            return Err(SeCreateErr::Fatal(PasskeyError::InvalidState(
                "A desktop passkey for this hub is already enrolled.".to_owned(),
            )));
        }
        let mut next = guard.clone();
        next.credentials.push(StoredCredential {
            rp_id: rp_id.to_owned(),
            credential_id: cred_id_b64,
            user_id,
            public_key_cose: b64url_encode(&cose_key),
            sign_count: 0,
            created_at: now_unix(),
            key: StoredKeyMaterial::SecureEnclave {
                label: key_label.clone(),
            },
        });
        if let Err(e) = save_store_file(&self.path, &next) {
            delete_dpk_private_key(&key_label);
            return Err(SeCreateErr::Fatal(e));
        }
        let old = std::mem::replace(&mut *guard, next);
        drop(guard);
        drop(old);
        Ok(response)
    }

    #[cfg(target_os = "macos")]
    fn get_secure_enclave(
        &self,
        canonical_origin: &str,
        rp_id: &str,
        challenge_b64: &str,
        target_cred_id: &str,
        label: &str,
    ) -> Result<GetResponse, PasskeyError> {
        use security_framework::item::{ItemSearchOptions, KeyClass, Reference, SearchResult};
        use security_framework::key::Algorithm;

        let results = ItemSearchOptions::new()
            .key_class(KeyClass::private())
            .label(label)
            .ignore_legacy_keychains()
            .load_refs(true)
            .search()
            .map_err(|_| {
                PasskeyError::NotAllowed("Secure Enclave passkey could not be loaded.".to_owned())
            })?;
        let sec_key = results
            .into_iter()
            .find_map(|r| match r {
                SearchResult::Ref(Reference::Key(k)) => Some(k),
                _ => None,
            })
            .ok_or(PasskeyError::NoLocalCredential)?;

        let next_count = {
            let guard = self.lock();
            let cred = guard
                .credentials
                .iter()
                .find(|c| c.rp_id == rp_id && c.credential_id == target_cred_id)
                .ok_or(PasskeyError::NoLocalCredential)?;
            cred.sign_count
                .checked_add(1)
                .ok_or_else(|| PasskeyError::Store("passkey sign counter overflow".to_owned()))?
        };

        let parts = build_assertion_payload(canonical_origin, rp_id, challenge_b64, next_count)?;

        // SecKeyCreateSignature triggers native macOS Touch ID / user presence automatically.
        let der_sig = sec_key
            .create_signature(
                Algorithm::ECDSASignatureMessageX962SHA256,
                &parts.signed_payload,
            )
            .map_err(|_| {
                PasskeyError::NotAllowed(
                    "Touch ID verification was cancelled or failed.".to_owned(),
                )
            })?;

        let mut guard = self.lock();
        let idx = guard
            .credentials
            .iter()
            .position(|c| c.rp_id == rp_id && c.credential_id == target_cred_id)
            .ok_or(PasskeyError::NoLocalCredential)?;
        let mut next = guard.clone();
        next.credentials[idx].sign_count = next_count;
        save_store_file(&self.path, &next)?;
        let old = std::mem::replace(&mut *guard, next);
        drop(guard);
        drop(old);

        Ok(GetResponse {
            id: target_cred_id.to_owned(),
            raw_id: target_cred_id.to_owned(),
            kind: "public-key".to_owned(),
            response: AssertionResponse {
                authenticator_data: b64url_encode(&parts.auth_data),
                client_data_json: b64url_encode(&parts.client_data_json),
                signature: b64url_encode(&der_sig),
                user_handle: None,
            },
        })
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, StoreFile> {
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}

#[cfg(target_os = "macos")]
enum SeCreateErr {
    Unavailable,
    Fatal(PasskeyError),
}

fn validate_pin(pin: &str) -> Result<(), PasskeyError> {
    if pin.chars().count() < MIN_PIN_LEN {
        return Err(PasskeyError::InvalidInput(format!(
            "Passkey PIN/passphrase must be at least {MIN_PIN_LEN} characters."
        )));
    }
    Ok(())
}

fn credential_aad(rp_id: &str, credential_id: &str) -> Vec<u8> {
    let mut aad = Vec::with_capacity(20 + rp_id.len() + credential_id.len());
    aad.extend_from_slice(b"mixtape-passkey-v2\0");
    aad.extend_from_slice(rp_id.as_bytes());
    aad.push(0);
    aad.extend_from_slice(credential_id.as_bytes());
    aad
}

#[cfg(target_os = "macos")]
fn delete_dpk_private_key(label: &str) {
    use security_framework::item::{ItemSearchOptions, KeyClass};
    let _ = ItemSearchOptions::new()
        .key_class(KeyClass::private())
        .label(label)
        .ignore_legacy_keychains()
        .delete();
}

/// Validates Argon2id parameters against strict `DoS` bounds (`1 MiB..=256 MiB`, `1..=16`
/// iterations, `1..=8` lanes) before allocating memory or running the KDF.
///
/// # Errors
/// Returns [`PasskeyError::Store`] if any parameter is outside the permitted range.
pub fn validate_kdf_params(kdf: KdfParams) -> Result<(), PasskeyError> {
    const MIN_MEM_KIB: u32 = 1_024;
    const MAX_MEM_KIB: u32 = 256 * 1_024;
    const MIN_ITERS: u32 = 1;
    const MAX_ITERS: u32 = 16;
    const MIN_LANES: u32 = 1;
    const MAX_LANES: u32 = 8;

    if !(MIN_MEM_KIB..=MAX_MEM_KIB).contains(&kdf.m_cost_kib)
        || !(MIN_ITERS..=MAX_ITERS).contains(&kdf.t_cost)
        || !(MIN_LANES..=MAX_LANES).contains(&kdf.p_cost)
    {
        return Err(PasskeyError::Store(format!(
            "Argon2id parameters out of safe bounds (m={} KiB, t={}, p={})",
            kdf.m_cost_kib, kdf.t_cost, kdf.p_cost
        )));
    }
    Ok(())
}

fn derive_vault_key(
    pin: &str,
    salt: &[u8],
    kdf: KdfParams,
) -> Result<Zeroizing<[u8; 32]>, PasskeyError> {
    validate_kdf_params(kdf)?;
    let params = ArgonParams::new(kdf.m_cost_kib, kdf.t_cost, kdf.p_cost, Some(32))
        .map_err(|e| PasskeyError::Store(format!("invalid Argon2id parameters: {e}")))?;
    let argon2 = Argon2::new(ArgonAlg::Argon2id, ArgonVersion::V0x13, params);
    let mut key = Zeroizing::new([0u8; 32]);
    argon2
        .hash_password_into(pin.as_bytes(), salt, key.as_mut())
        .map_err(|e| PasskeyError::Store(format!("Argon2id key derivation failed: {e}")))?;
    Ok(key)
}

fn encrypt_blob(
    plaintext: &[u8],
    pin: &str,
    aad: &[u8],
    kdf: KdfParams,
) -> Result<EncryptedBlob, PasskeyError> {
    let mut salt = [0u8; 16];
    let mut nonce_bytes = [0u8; 12];
    getrandom::fill(&mut salt)
        .map_err(|e| PasskeyError::Store(format!("OS randomness failed: {e}")))?;
    getrandom::fill(&mut nonce_bytes)
        .map_err(|e| PasskeyError::Store(format!("OS randomness failed: {e}")))?;

    let key_bytes = derive_vault_key(pin, &salt, kdf)?;
    let cipher = Aes256Gcm::new_from_slice(key_bytes.as_ref())
        .map_err(|_| PasskeyError::Store("invalid AES-256-GCM key length".to_owned()))?;
    drop(key_bytes);

    let nonce = Nonce::from(nonce_bytes);
    let ciphertext = cipher
        .encrypt(
            &nonce,
            Payload {
                msg: plaintext,
                aad,
            },
        )
        .map_err(|_| PasskeyError::Store("AEAD encryption failed".to_owned()))?;

    Ok(EncryptedBlob {
        salt: b64url_encode(&salt),
        nonce: b64url_encode(&nonce_bytes),
        ciphertext: b64url_encode(&ciphertext),
        m_cost_kib: kdf.m_cost_kib,
        t_cost: kdf.t_cost,
        p_cost: kdf.p_cost,
    })
}

fn decrypt_blob(
    blob: &EncryptedBlob,
    pin: &str,
    aad: &[u8],
) -> Result<Zeroizing<Vec<u8>>, PasskeyError> {
    let salt = b64url_decode(&blob.salt, "salt")?;
    let nonce_bytes = b64url_decode(&blob.nonce, "nonce")?;
    let ciphertext = b64url_decode(&blob.ciphertext, "ciphertext")?;
    if salt.len() != 16 || nonce_bytes.len() != 12 {
        return Err(PasskeyError::Store(
            "corrupt encrypted vault entry".to_owned(),
        ));
    }
    let kdf = KdfParams {
        m_cost_kib: blob.m_cost_kib,
        t_cost: blob.t_cost,
        p_cost: blob.p_cost,
    };
    let key_bytes = derive_vault_key(pin, &salt, kdf)?;
    let cipher = Aes256Gcm::new_from_slice(key_bytes.as_ref())
        .map_err(|_| PasskeyError::Store("invalid AES-256-GCM key length".to_owned()))?;
    drop(key_bytes);

    let nonce_arr: [u8; 12] = nonce_bytes
        .try_into()
        .map_err(|_| PasskeyError::Store("corrupt nonce length".to_owned()))?;
    let nonce = Nonce::from(nonce_arr);
    let plaintext = cipher
        .decrypt(
            &nonce,
            Payload {
                msg: &ciphertext,
                aad,
            },
        )
        .map_err(|_| PasskeyError::NotAllowed("Incorrect passkey PIN.".to_owned()))?;
    Ok(Zeroizing::new(plaintext))
}

fn verify_pin_check(check: &EncryptedBlob, pin: &str) -> Result<(), PasskeyError> {
    let decrypted = decrypt_blob(check, pin, PIN_CHECK_AAD)?;
    if decrypted.as_slice() != PIN_CHECK_CANARY {
        return Err(PasskeyError::NotAllowed(
            "Incorrect passkey PIN.".to_owned(),
        ));
    }
    Ok(())
}

fn has_excluded(creds: &[StoredCredential], rp_id: &str, excluded: &[Vec<u8>]) -> bool {
    creds.iter().any(|c| {
        c.rp_id == rp_id
            && b64url_decode(&c.credential_id, "credential_id")
                .is_ok_and(|id| excluded.contains(&id))
    })
}

fn find_matching_credential<'a>(
    creds: &'a [StoredCredential],
    rp_id: &str,
    allowed: &[Vec<u8>],
) -> Option<&'a StoredCredential> {
    if allowed.is_empty() {
        return creds.iter().rev().find(|c| c.rp_id == rp_id);
    }
    creds.iter().find(|c| {
        c.rp_id == rp_id
            && b64url_decode(&c.credential_id, "credential_id")
                .is_ok_and(|stored| allowed.contains(&stored))
    })
}

/// Validates `origin` and `rp_id`:
/// - `origin` must be exact canonical `scheme://host[:port]` (no path/query/fragment/userinfo)
/// - Host must be a domain name (never an IP literal)
/// - Scheme must be `https`, or `http` ONLY for `localhost`
/// - When `requested_rp_id` is supplied, it must strictly equal `origin`'s hostname.
pub(crate) fn validate_origin_and_rp(
    origin: &str,
    requested_rp_id: Option<&str>,
) -> Result<(String, String), PasskeyError> {
    let trimmed = origin.trim();
    if trimmed.is_empty() {
        return Err(PasskeyError::Security("Missing origin.".to_owned()));
    }
    let parsed = Url::parse(trimmed)
        .map_err(|_| PasskeyError::Security("Invalid origin URL.".to_owned()))?;
    let canonical = parsed.origin().ascii_serialization();
    if canonical == "null" || canonical != trimmed {
        return Err(PasskeyError::Security(
            "Origin must be an exact canonical origin without path, query, or userinfo.".to_owned(),
        ));
    }
    let Some(host) = parsed.host_str() else {
        return Err(PasskeyError::Security("Origin has no host.".to_owned()));
    };
    let domain = host.to_ascii_lowercase();
    if domain.is_empty() || domain.starts_with('[') || domain.parse::<std::net::IpAddr>().is_ok() {
        return Err(PasskeyError::Security(
            "Passkeys require a domain name, not an IP address.".to_owned(),
        ));
    }
    match parsed.scheme() {
        "https" => {}
        "http" if domain == "localhost" => {}
        _ => {
            return Err(PasskeyError::Security(
                "Passkeys require an HTTPS origin (or http://localhost).".to_owned(),
            ));
        }
    }
    let rp_id = match requested_rp_id {
        Some(raw) => {
            let candidate = raw.trim();
            if candidate.is_empty() || candidate != domain {
                return Err(PasskeyError::Security(format!(
                    "RP ID {candidate:?} does not match origin host {domain:?}."
                )));
            }
            candidate.to_owned()
        }
        None => domain,
    };
    Ok((canonical, rp_id))
}

pub(crate) fn validate_challenge(challenge: &str) -> Result<Vec<u8>, PasskeyError> {
    let bytes = b64url_decode(challenge, "challenge")?;
    if bytes.is_empty() || bytes.len() > MAX_CHALLENGE_LEN {
        return Err(PasskeyError::InvalidInput(
            "Challenge must be non-empty and at most 4096 bytes.".to_owned(),
        ));
    }
    Ok(bytes)
}

pub(crate) fn random_credential_id() -> Result<[u8; CREDENTIAL_ID_LEN], PasskeyError> {
    let mut cred_id = [0u8; CREDENTIAL_ID_LEN];
    getrandom::fill(&mut cred_id)
        .map_err(|e| PasskeyError::Store(format!("OS randomness failed: {e}")))?;
    Ok(cred_id)
}

pub(crate) fn generate_p256_signing_key() -> Result<SigningKey, PasskeyError> {
    let mut raw = Zeroizing::new([0u8; 32]);
    for _ in 0..16 {
        getrandom::fill(raw.as_mut())
            .map_err(|e| PasskeyError::Store(format!("OS randomness failed: {e}")))?;
        if let Ok(key) = SigningKey::from_bytes((&*raw).into()) {
            return Ok(key);
        }
    }
    Err(PasskeyError::Store(
        "failed to generate a valid P-256 private scalar".to_owned(),
    ))
}

pub(crate) fn cose_key_from_signing_key(signing_key: &SigningKey) -> Result<Vec<u8>, PasskeyError> {
    let verifying_key = signing_key.verifying_key();
    let point = verifying_key.to_sec1_point(false);
    let x = point
        .x()
        .ok_or_else(|| PasskeyError::Store("missing P-256 x coordinate".to_owned()))?;
    let y = point
        .y()
        .ok_or_else(|| PasskeyError::Store("missing P-256 y coordinate".to_owned()))?;
    encode_es256_cose_key(x.as_slice(), y.as_slice())
}

/// Encodes a P-256 public key as a canonical CBOR `COSE_Key` map:
/// `{ 1: 2 (EC2), 3: -7 (ES256), -1: 1 (P-256), -2: x(32), -3: y(32) }`.
pub(crate) fn encode_es256_cose_key(x: &[u8], y: &[u8]) -> Result<Vec<u8>, PasskeyError> {
    if x.len() != 32 || y.len() != 32 {
        return Err(PasskeyError::Store(
            "unexpected P-256 coordinate length".to_owned(),
        ));
    }
    let map = CborValue::Map(vec![
        (CborValue::Integer(1.into()), CborValue::Integer(2.into())),
        (
            CborValue::Integer(3.into()),
            CborValue::Integer(COSE_ALG_ES256.into()),
        ),
        (
            CborValue::Integer((-1).into()),
            CborValue::Integer(1.into()),
        ),
        (
            CborValue::Integer((-2).into()),
            CborValue::Bytes(x.to_vec()),
        ),
        (
            CborValue::Integer((-3).into()),
            CborValue::Bytes(y.to_vec()),
        ),
    ]);
    let mut out = Vec::with_capacity(80);
    ciborium::into_writer(&map, &mut out)
        .map_err(|e| PasskeyError::Store(format!("CBOR encode COSE_Key failed: {e}")))?;
    Ok(out)
}

/// Encodes `attestationObject = CBOR({ "fmt": "none", "attStmt": {}, "authData": auth_data })`.
pub(crate) fn encode_none_attestation(auth_data: &[u8]) -> Result<Vec<u8>, PasskeyError> {
    let map = CborValue::Map(vec![
        (
            CborValue::Text("fmt".to_owned()),
            CborValue::Text("none".to_owned()),
        ),
        (
            CborValue::Text("attStmt".to_owned()),
            CborValue::Map(Vec::new()),
        ),
        (
            CborValue::Text("authData".to_owned()),
            CborValue::Bytes(auth_data.to_vec()),
        ),
    ]);
    let mut out = Vec::with_capacity(auth_data.len() + 32);
    ciborium::into_writer(&map, &mut out)
        .map_err(|e| PasskeyError::Store(format!("CBOR encode attestationObject failed: {e}")))?;
    Ok(out)
}

pub(crate) fn build_create_response(
    canonical_origin: &str,
    rp_id: &str,
    challenge_b64: &str,
    cred_id: &[u8],
    cose_key: &[u8],
) -> Result<CreateResponse, PasskeyError> {
    let rp_hash = Sha256::digest(rp_id.as_bytes());
    let mut auth_data = Vec::with_capacity(32 + 1 + 4 + 16 + 2 + cred_id.len() + cose_key.len());
    auth_data.extend_from_slice(&rp_hash);
    auth_data.push(FLAGS_CREATE);
    auth_data.extend_from_slice(&0u32.to_be_bytes());
    auth_data.extend_from_slice(&[0u8; 16]);
    let cred_len = u16::try_from(cred_id.len())
        .map_err(|_| PasskeyError::Store("credential id length overflow".to_owned()))?;
    auth_data.extend_from_slice(&cred_len.to_be_bytes());
    auth_data.extend_from_slice(cred_id);
    auth_data.extend_from_slice(cose_key);

    let attestation_object = encode_none_attestation(&auth_data)?;
    let client_data_json =
        serialize_client_data("webauthn.create", challenge_b64, canonical_origin)?;
    let cred_id_b64 = b64url_encode(cred_id);

    Ok(CreateResponse {
        id: cred_id_b64.clone(),
        raw_id: cred_id_b64,
        kind: "public-key".to_owned(),
        response: AttestationResponse {
            attestation_object: b64url_encode(&attestation_object),
            client_data_json: b64url_encode(&client_data_json),
            transports: vec!["internal".to_owned()],
        },
    })
}

pub(crate) struct AssertionParts {
    pub auth_data: Vec<u8>,
    pub client_data_json: Vec<u8>,
    pub signed_payload: Vec<u8>,
}

pub(crate) fn build_assertion_payload(
    canonical_origin: &str,
    rp_id: &str,
    challenge_b64: &str,
    sign_count: u32,
) -> Result<AssertionParts, PasskeyError> {
    let rp_hash = Sha256::digest(rp_id.as_bytes());
    let mut auth_data = Vec::with_capacity(37);
    auth_data.extend_from_slice(&rp_hash);
    auth_data.push(FLAGS_GET);
    auth_data.extend_from_slice(&sign_count.to_be_bytes());

    let client_data_json = serialize_client_data("webauthn.get", challenge_b64, canonical_origin)?;
    let client_data_hash = Sha256::digest(&client_data_json);

    let mut signed_payload = Vec::with_capacity(auth_data.len() + 32);
    signed_payload.extend_from_slice(&auth_data);
    signed_payload.extend_from_slice(&client_data_hash);

    Ok(AssertionParts {
        auth_data,
        client_data_json,
        signed_payload,
    })
}

#[cfg(target_os = "linux")]
fn extract_cose_from_attestation(att_b64: &str) -> Result<String, PasskeyError> {
    let bytes = b64url_decode(att_b64, "attestationObject")?;
    let val: CborValue = ciborium::from_reader(bytes.as_slice())
        .map_err(|_| PasskeyError::Store("helper returned invalid attestation CBOR".to_owned()))?;
    let CborValue::Map(entries) = val else {
        return Err(PasskeyError::Store(
            "helper attestation is not a CBOR map".to_owned(),
        ));
    };
    let auth_data = entries
        .into_iter()
        .find_map(|(k, v)| match (k, v) {
            (CborValue::Text(s), CborValue::Bytes(b)) if s == "authData" => Some(b),
            _ => None,
        })
        .ok_or_else(|| PasskeyError::Store("helper attestation missing authData".to_owned()))?;
    if auth_data.len() < 55 {
        return Err(PasskeyError::Store("helper authData too short".to_owned()));
    }
    let cred_len = usize::from(u16::from_be_bytes([auth_data[53], auth_data[54]]));
    if auth_data.len() <= 55 + cred_len {
        return Err(PasskeyError::Store(
            "helper authData missing COSE key".to_owned(),
        ));
    }
    Ok(b64url_encode(&auth_data[55 + cred_len..]))
}

pub(crate) fn serialize_client_data(
    kind: &str,
    challenge_b64: &str,
    origin: &str,
) -> Result<Vec<u8>, PasskeyError> {
    let data = CollectedClientData {
        kind,
        challenge: challenge_b64,
        origin,
        cross_origin: false,
    };
    serde_json::to_vec(&data)
        .map_err(|e| PasskeyError::Store(format!("couldn't encode clientDataJSON: {e}")))
}

pub(crate) fn now_unix() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

pub(crate) fn ensure_not_symlink(path: &Path, label: &str) -> Result<(), PasskeyError> {
    match fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.file_type().is_symlink() {
                return Err(PasskeyError::Store(format!(
                    "refusing symlink for {label}: {}",
                    path.display()
                )));
            }
            Ok(())
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(PasskeyError::Store(format!(
            "couldn't inspect {label}: {e}"
        ))),
    }
}

/// Maximum size of a passkey vault JSON file read from disk (4 MiB).
const MAX_VAULT_FILE_BYTES: usize = 4 * 1024 * 1024;

/// Opens an existing private file with `O_NOFOLLOW` on Unix (eliminating symlink TOCTOU)
/// and verifies it is a regular file with no group/other permission bits (`mode & 0o077 == 0`)
/// and size `<= 4 MiB`.
pub(crate) fn open_private_file_read(
    path: &Path,
) -> Result<Option<Zeroizing<Vec<u8>>>, PasskeyError> {
    open_private_file_read_checked(path, None)
}

/// Like [`open_private_file_read`], additionally verifying `uid == expected_uid && gid == expected_gid`
/// on Unix when `expected_owner` is `Some((uid, gid))`.
pub(crate) fn open_private_file_read_checked(
    path: &Path,
    expected_owner: Option<(u32, u32)>,
) -> Result<Option<Zeroizing<Vec<u8>>>, PasskeyError> {
    let mut opts = fs::OpenOptions::new();
    opts.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt as _;
        opts.custom_flags(libc::O_NOFOLLOW);
    }
    let file = match opts.open(path) {
        Ok(f) => f,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        #[cfg(unix)]
        Err(e) if e.raw_os_error() == Some(libc::ELOOP) => {
            return Err(PasskeyError::Store(format!(
                "refusing symlink for passkey store file: {}",
                path.display()
            )));
        }
        Err(e) => {
            return Err(PasskeyError::Store(format!(
                "couldn't open passkey store: {e}"
            )));
        }
    };
    let meta = file
        .metadata()
        .map_err(|e| PasskeyError::Store(format!("couldn't stat passkey store: {e}")))?;
    if !meta.is_file() {
        return Err(PasskeyError::Store(
            "passkey store path is not a regular file".to_owned(),
        ));
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
        let mode = meta.permissions().mode() & 0o777;
        if mode & 0o077 != 0 {
            return Err(PasskeyError::Store(format!(
                "refusing passkey store with overly permissive mode {mode:04o} (expected 0600)"
            )));
        }
        if let Some((uid, gid)) = expected_owner
            && (meta.uid() != uid || meta.gid() != gid)
        {
            return Err(PasskeyError::Store(format!(
                "refusing passkey store with unexpected owner {}:{} (expected {uid}:{gid})",
                meta.uid(),
                meta.gid()
            )));
        }
    }
    #[cfg(not(unix))]
    let _ = expected_owner;

    let mut buf = Zeroizing::new(Vec::new());
    let limit = (MAX_VAULT_FILE_BYTES + 1) as u64;
    file.take(limit)
        .read_to_end(&mut buf)
        .map_err(|e| PasskeyError::Store(format!("couldn't read passkey store: {e}")))?;
    if buf.len() > MAX_VAULT_FILE_BYTES {
        return Err(PasskeyError::Store(
            "passkey store exceeds 4 MiB safety limit".to_owned(),
        ));
    }
    Ok(Some(buf))
}

pub(crate) fn ensure_private_dir(dir: &Path) -> Result<(), PasskeyError> {
    ensure_not_symlink(dir, "state directory")?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::{DirBuilderExt as _, PermissionsExt as _};
        fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(dir)
            .map_err(|e| PasskeyError::Store(format!("couldn't create state dir: {e}")))?;
        ensure_not_symlink(dir, "state directory")?;
        fs::set_permissions(dir, fs::Permissions::from_mode(0o700))
            .map_err(|e| PasskeyError::Store(format!("couldn't chmod state dir: {e}")))?;
    }
    #[cfg(not(unix))]
    {
        fs::create_dir_all(dir)
            .map_err(|e| PasskeyError::Store(format!("couldn't create state dir: {e}")))?;
        ensure_not_symlink(dir, "state directory")?;
    }
    Ok(())
}

fn save_store_file(path: &Path, file: &StoreFile) -> Result<(), PasskeyError> {
    let dir = path
        .parent()
        .ok_or_else(|| PasskeyError::Store("passkey store path has no parent".to_owned()))?;
    ensure_private_dir(dir)?;
    ensure_not_symlink(path, "passkey store file")?;

    let bytes = Zeroizing::new(
        serde_json::to_vec_pretty(file)
            .map_err(|e| PasskeyError::Store(format!("couldn't serialize store: {e}")))?,
    );
    write_private_atomic(path, &bytes)
        .map_err(|e| PasskeyError::Store(format!("couldn't write passkey store: {e}")))
}

/// Atomically writes `bytes` to `path` with mode `0600` (on Unix) using a fresh
/// `create_new` temp file beside `path`, `sync_all`, rename, and parent dir sync.
pub(crate) fn write_private_atomic(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    let name = path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("passkeys.json");
    let n = TEMP_COUNTER.fetch_add(1, Ordering::Relaxed);
    let tmp = path.with_file_name(format!(".{name}.mixtape-{}-{n}", std::process::id()));
    let result = (|| {
        let mut opts = fs::OpenOptions::new();
        opts.write(true).create_new(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt as _;
            opts.mode(0o600);
        }
        let mut f = opts.open(&tmp)?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;
            f.set_permissions(fs::Permissions::from_mode(0o600))?;
        }
        f.write_all(bytes)?;
        f.sync_all()?;
        fs::rename(&tmp, path)?;
        if let Some(dir) = path.parent()
            && let Ok(d) = fs::File::open(dir)
        {
            let _ = d.sync_all();
        }
        Ok(())
    })();
    if result.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    result
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::AtomicUsize;

    use super::*;

    #[derive(Debug)]
    struct StaticPinProvider {
        calls: AtomicUsize,
        result: Result<String, PasskeyError>,
    }

    impl StaticPinProvider {
        fn pin(pin: &str) -> Self {
            Self {
                calls: AtomicUsize::new(0),
                result: Ok(pin.to_owned()),
            }
        }

        fn cancel() -> Self {
            Self {
                calls: AtomicUsize::new(0),
                result: Err(PasskeyError::NotAllowed("cancelled".to_owned())),
            }
        }

        fn count(&self) -> usize {
            self.calls.load(Ordering::SeqCst)
        }
    }

    impl PinProvider for StaticPinProvider {
        fn request_pin(&self, _req: &PinPromptRequest) -> Result<Zeroizing<String>, PasskeyError> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            self.result.clone().map(Zeroizing::new)
        }
    }

    fn sample_create_opts(rp_id: &str) -> CreateOptions {
        CreateOptions {
            challenge: b64url_encode(b"0123456789abcdef0123456789abcdef"),
            rp: RpEntity {
                id: Some(rp_id.to_owned()),
                name: Some("Mixtape".to_owned()),
            },
            user: Some(UserEntity {
                id: b64url_encode(b"owner-id"),
                name: Some("owner".to_owned()),
                display_name: Some("Mixtape owner".to_owned()),
            }),
            pub_key_cred_params: vec![PubKeyCredParam {
                kind: "public-key".to_owned(),
                alg: -7,
            }],
            exclude_credentials: Vec::new(),
            timeout: Some(60_000),
        }
    }

    #[test]
    fn rejects_mismatched_rp_id_ip_non_https_and_empty_challenge() {
        let tmp = tempfile::tempdir().unwrap();
        let store =
            PasskeyStore::open_vault_only(tmp.path().join("passkeys.json"), KdfParams::TESTING)
                .unwrap();
        let pin = StaticPinProvider::pin("123456");

        let err = store
            .create(
                "https://hub.example.ts.net:7443",
                &sample_create_opts("evil.example"),
                &pin,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::Security(_)), "{err:?}");

        let err = store
            .create(
                "https://127.0.0.1:7443",
                &sample_create_opts("127.0.0.1"),
                &pin,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::Security(_)), "{err:?}");

        let err = store
            .create(
                "http://hub.example.ts.net:7443",
                &sample_create_opts("hub.example.ts.net"),
                &pin,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::Security(_)), "{err:?}");

        let mut empty = sample_create_opts("hub.example.ts.net");
        empty.challenge = String::new();
        let err = store
            .create("https://hub.example.ts.net:7443", &empty, &pin)
            .unwrap_err();
        assert!(matches!(err, PasskeyError::InvalidInput(_)), "{err:?}");
        assert_eq!(pin.count(), 0);

        let ok = store.create(
            "http://localhost:8080",
            &sample_create_opts("localhost"),
            &pin,
        );
        assert!(ok.is_ok(), "{ok:?}");
        assert_eq!(pin.count(), 1);
    }

    #[test]
    fn no_local_credential_returns_immediately_without_prompting() {
        let tmp = tempfile::tempdir().unwrap();
        let store =
            PasskeyStore::open_vault_only(tmp.path().join("passkeys.json"), KdfParams::TESTING)
                .unwrap();
        let pin = StaticPinProvider::pin("123456");

        let opts = GetOptions {
            challenge: b64url_encode(b"challenge-bytes-1234567890"),
            rp_id: Some("hub.example.ts.net".to_owned()),
            allow_credentials: vec![CredentialDescriptor {
                id: b64url_encode(b"unknown-cred-id"),
                kind: Some("public-key".to_owned()),
            }],
            user_verification: Some("required".to_owned()),
            timeout: Some(60_000),
        };
        let err = store
            .get("https://hub.example.ts.net:7443", &opts, &pin)
            .unwrap_err();
        assert_eq!(err, PasskeyError::NoLocalCredential);
        assert_eq!(pin.count(), 0);
    }

    #[test]
    fn cancelled_pin_fails_closed_without_persisting() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("state/passkeys.json");
        let store = PasskeyStore::open_vault_only(path.clone(), KdfParams::TESTING).unwrap();
        let cancel = StaticPinProvider::cancel();

        let err = store
            .create(
                "https://hub.example.ts.net:7443",
                &sample_create_opts("hub.example.ts.net"),
                &cancel,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::NotAllowed(_)));
        assert!(!path.exists());
        assert!(!store.has_credential_for("hub.example.ts.net", &[]));
    }

    #[cfg(unix)]
    #[test]
    fn enforces_o_nofollow_and_rejects_0644_vault_file() {
        use std::os::unix::fs::{PermissionsExt as _, symlink};

        let tmp = tempfile::tempdir().unwrap();
        let state_dir = tmp.path().join("state");
        let path = state_dir.join("passkeys.json");
        let store = PasskeyStore::open_vault_only(path.clone(), KdfParams::TESTING).unwrap();
        let pin = StaticPinProvider::pin("correct-horse-pin");

        store
            .create(
                "https://hub.example.ts.net:7443",
                &sample_create_opts("hub.example.ts.net"),
                &pin,
            )
            .unwrap();

        assert_eq!(
            fs::metadata(&state_dir).unwrap().permissions().mode() & 0o777,
            0o700
        );
        assert_eq!(
            fs::metadata(&path).unwrap().permissions().mode() & 0o777,
            0o600
        );

        // Symlink refused via O_NOFOLLOW.
        let link = tmp.path().join("link-passkeys.json");
        symlink(&path, &link).unwrap();
        let err = PasskeyStore::open_vault_only(link, KdfParams::TESTING).unwrap_err();
        assert!(matches!(err, PasskeyError::Store(_)), "{err:?}");

        // Overly permissive mode (0644) refused on open.
        fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();
        let err = PasskeyStore::open_vault_only(path, KdfParams::TESTING).unwrap_err();
        assert!(
            matches!(&err, PasskeyError::Store(m) if m.contains("0644")),
            "{err:?}"
        );
    }

    #[test]
    fn argon2_kdf_param_bounds_reject_excessive_or_weak_values() {
        assert!(validate_kdf_params(KdfParams::PRODUCTION).is_ok());
        assert!(validate_kdf_params(KdfParams::TESTING).is_ok());
        for bad in [
            KdfParams {
                m_cost_kib: 512,
                t_cost: 3,
                p_cost: 1,
            },
            KdfParams {
                m_cost_kib: 512 * 1024,
                t_cost: 3,
                p_cost: 1,
            },
            KdfParams {
                m_cost_kib: 4096,
                t_cost: 0,
                p_cost: 1,
            },
            KdfParams {
                m_cost_kib: 4096,
                t_cost: 17,
                p_cost: 1,
            },
            KdfParams {
                m_cost_kib: 4096,
                t_cost: 3,
                p_cost: 0,
            },
            KdfParams {
                m_cost_kib: 4096,
                t_cost: 3,
                p_cost: 9,
            },
        ] {
            assert!(
                matches!(validate_kdf_params(bad), Err(PasskeyError::Store(_))),
                "accepted {bad:?}"
            );
        }
    }
}
