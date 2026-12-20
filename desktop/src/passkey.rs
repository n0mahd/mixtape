//! Native pure-Rust WebAuthn Level 2 ES256 (`P-256`, COSE alg `-7`) passkey authenticator
//! and agent-resistant credential store for Mixtape Desktop.
//!
//! Private keys are **never** written in plaintext to any user-readable file on disk.
//! Key-custodian tiers:
//!
//! - **Tier A1 (macOS Secure Enclave)**: P-256 keys live inside hardware
//!   (`kSecAttrTokenIDSecureEnclave` + Data Protection Keychain) gated by `SecAccessControl`
//!   Touch ID / device presence when the app is signed with Apple Developer entitlements.
//! - **Tier A2 (macOS Touch ID + Login Keychain)**: when Data Protection Keychain / Secure
//!   Enclave entitlements are unavailable (for example, ad-hoc signed / self-built Mac apps),
//!   private keys live in the macOS Login Keychain (`service = "dev.mxtp.passkey"`) and every
//!   create and sign is gated by native `LAContext` (`DeviceOwnerAuthentication`: Touch ID
//!   with automatic Apple Watch / Mac password fallback). Only non-secret metadata
//!   (`{ "storage": "macos-touch-id", "account": "..." }`) is written to `passkeys.json`.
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
//!   ever popping a Polkit Fingerprint prompt when no local credential matches.

use std::fmt;
use std::fs;
use std::io::Read as _;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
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
    /// Tier A1: macOS Secure Enclave + Touch ID (Data Protection Keychain).
    SecureEnclave,
    /// Tier A2: macOS Touch ID (`LocalAuthentication`) + Login Keychain (ad-hoc/self-built).
    MacosTouchId,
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
            Self::MacosTouchId => "macos-touch-id",
            Self::EncryptedVault => "encrypted-vault",
            Self::LinuxPolkitHelper => "linux-polkit-helper",
        }
    }

    /// Whether this backend uses OS biometric/hardware verification rather than a local PIN.
    #[must_use]
    pub const fn is_biometric(self) -> bool {
        matches!(
            self,
            Self::SecureEnclave | Self::MacosTouchId | Self::LinuxPolkitHelper
        )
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
    /// Storage backend of the enrolled local credential for this hub, if any.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credential_backend: Option<BackendKind>,
    /// Whether the 1-click GUI Linux Polkit helper installer is ready to run on this machine.
    #[serde(default)]
    pub can_install_linux_helper: bool,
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
    /// Tier A1 (macOS): private key lives in Secure Enclave hardware under `label`.
    SecureEnclave { label: String },
    /// Tier A2 (macOS): private key lives in macOS Login Keychain under `account`, gated by
    /// `LAContext` (`DeviceOwnerAuthentication`).
    MacosTouchId { account: String },
    /// Tier C (Linux): private key lives in root-owned `/var/lib/mixtape-passkey/<uid>/`.
    LinuxHelper,
}

impl StoredKeyMaterial {
    const fn backend_kind(&self) -> BackendKind {
        match self {
            Self::Encrypted(_) => BackendKind::EncryptedVault,
            Self::SecureEnclave { .. } => BackendKind::SecureEnclave,
            Self::MacosTouchId { .. } => BackendKind::MacosTouchId,
            Self::LinuxHelper => BackendKind::LinuxPolkitHelper,
        }
    }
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
                if data_protection_keychain_available() {
                    return BackendKind::SecureEnclave;
                }
                if macos_touch_id_keychain_available() {
                    return BackendKind::MacosTouchId;
                }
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

    /// Returns the storage backend of the best matching local credential for `rp_id` (and
    /// `allow_ids` when non-empty), preferring OS biometric credentials over legacy PIN-vault
    /// credentials when both exist. Never prompts.
    #[must_use]
    pub fn credential_backend_for(&self, rp_id: &str, allow_ids: &[String]) -> Option<BackendKind> {
        let rp = rp_id.trim().to_ascii_lowercase();
        if rp.is_empty() {
            return None;
        }
        let decoded_allowed: Vec<Vec<u8>> = allow_ids
            .iter()
            .filter_map(|id| b64url_decode(id, "allowCredentials").ok())
            .collect();
        if !allow_ids.is_empty() && decoded_allowed.is_empty() {
            return None;
        }
        let guard = self.lock();
        find_matching_credential(&guard.credentials, &rp, &decoded_allowed)
            .map(|c| c.key.backend_kind())
    }

    /// Returns whether this store holds a local credential for `rp_id` (and matching at
    /// least one entry in `allow_ids` when `allow_ids` is non-empty). Never prompts.
    #[must_use]
    pub fn has_credential_for(&self, rp_id: &str, allow_ids: &[String]) -> bool {
        self.credential_backend_for(rp_id, allow_ids).is_some()
    }

    /// Returns status metadata for `rp_id` without prompting the user.
    #[must_use]
    pub fn status_for(&self, rp_id: &str, allow_ids: &[String]) -> PasskeyStatus {
        let credential_backend = self.credential_backend_for(rp_id, allow_ids);
        PasskeyStatus {
            available: true,
            has_credential: credential_backend.is_some(),
            backend: self.active_backend(),
            credential_backend,
            can_install_linux_helper: self.enable_os_backends
                && crate::linux_helper::can_install_linux_helper(),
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
        let req = validate_create_options(origin, options)?;
        let target_backend = self.active_backend();

        // Check excludeCredentials BEFORE triggering any PIN modal or OS Touch ID prompt.
        // Upgrading from a local Tier B PIN credential to a stronger OS biometric backend
        // is allowed so the user can switch seamlessly before removing the old PIN key.
        self.check_not_excluded(&req.rp_id, &req.excluded, target_backend)?;

        // Tier C: Linux Polkit isolated helper (when installed).
        #[cfg(target_os = "linux")]
        if self.enable_os_backends && crate::linux_helper::is_helper_installed() {
            return self.create_via_linux_helper(&req, options);
        }

        // Tier A1: macOS Secure Enclave (when Apple Developer Data Protection Keychain works).
        // Tier A2: macOS Touch ID (LocalAuthentication) + Login Keychain (ad-hoc/self-built).
        #[cfg(target_os = "macos")]
        if self.enable_os_backends {
            if data_protection_keychain_available() {
                match self.try_create_secure_enclave(&req) {
                    Ok(resp) => return Ok(resp),
                    Err(OsCreateErr::Unavailable) => {}
                    Err(OsCreateErr::Fatal(e)) => return Err(e),
                }
            }
            match self.try_create_macos_touch_id(&req) {
                Ok(resp) => return Ok(resp),
                Err(OsCreateErr::Unavailable) => {}
                Err(OsCreateErr::Fatal(e)) => return Err(e),
            }
        }

        // Tier B: Zero-root Argon2id + AES-256-GCM PIN-encrypted vault.
        // If we fell through from a biometric target_backend (Unavailable), re-check
        // excludeCredentials for Tier B BEFORE prompting the user for a PIN.
        if target_backend != BackendKind::EncryptedVault {
            self.check_not_excluded(&req.rp_id, &req.excluded, BackendKind::EncryptedVault)?;
        }
        self.create_encrypted_vault(&req, pin_provider)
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
        let req = validate_get_options(origin, options)?;

        // Locate a matching local credential BEFORE triggering any prompt.
        let matched = {
            let guard = self.lock();
            find_matching_credential(&guard.credentials, &req.rp_id, &req.allowed).cloned()
        };
        let Some(cred) = matched else {
            return Err(PasskeyError::NoLocalCredential);
        };

        match &cred.key {
            StoredKeyMaterial::Encrypted(blob) => {
                self.get_encrypted_vault(&req, &cred.credential_id, blob, pin_provider)
            }
            StoredKeyMaterial::SecureEnclave { label } => {
                #[cfg(target_os = "macos")]
                {
                    self.get_secure_enclave(&req, &cred.credential_id, label)
                }
                #[cfg(not(target_os = "macos"))]
                {
                    let _ = label;
                    Err(PasskeyError::NotAllowed(
                        "Secure Enclave credential is only usable on macOS.".to_owned(),
                    ))
                }
            }
            StoredKeyMaterial::MacosTouchId { account } => {
                #[cfg(target_os = "macos")]
                {
                    self.get_macos_touch_id(&req, &cred.credential_id, account)
                }
                #[cfg(not(target_os = "macos"))]
                {
                    let _ = account;
                    Err(PasskeyError::NotAllowed(
                        "macOS Touch ID credential is only usable on macOS.".to_owned(),
                    ))
                }
            }
            StoredKeyMaterial::LinuxHelper => {
                #[cfg(target_os = "linux")]
                {
                    crate::linux_helper::invoke_get(&req.origin, options)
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

    fn check_not_excluded(
        &self,
        rp_id: &str,
        excluded: &[Vec<u8>],
        target_backend: BackendKind,
    ) -> Result<(), PasskeyError> {
        if !excluded.is_empty()
            && has_excluded_for_target(&self.lock().credentials, rp_id, excluded, target_backend)
        {
            return Err(PasskeyError::InvalidState(
                "A desktop passkey for this hub is already enrolled.".to_owned(),
            ));
        }
        Ok(())
    }

    /// Atomically persists a newly created credential (and optional first-PIN check) with
    /// clone-then-save rollback so in-memory state is never mutated on save failure.
    fn commit_created_credential(
        &self,
        cred: StoredCredential,
        excluded: &[Vec<u8>],
        new_pin_check: Option<EncryptedBlob>,
    ) -> Result<(), PasskeyError> {
        let mut guard = self.lock();
        if !excluded.is_empty()
            && has_excluded_for_target(
                &guard.credentials,
                &cred.rp_id,
                excluded,
                cred.key.backend_kind(),
            )
        {
            return Err(PasskeyError::InvalidState(
                "A desktop passkey for this hub is already enrolled.".to_owned(),
            ));
        }
        // Prevent first-PIN split-brain if another concurrent create initialized the vault.
        if new_pin_check.is_some() && guard.pin_check.is_some() {
            return Err(PasskeyError::NotAllowed(
                "Passkey vault was initialized concurrently; please retry.".to_owned(),
            ));
        }
        let mut next = guard.clone();
        if let Some(check) = new_pin_check {
            next.pin_check = Some(check);
        }
        next.credentials.push(cred);
        save_store_file(&self.path, &next)?;
        let old = std::mem::replace(&mut *guard, next);
        drop(guard);
        drop(old);
        Ok(())
    }

    /// Shared WebAuthn create tail: builds the attestation response and atomically commits
    /// the credential metadata to `passkeys.json`.
    fn finalize_local_create(
        &self,
        req: &ValidatedCreate,
        cred_id: &[u8],
        cose_key: &[u8],
        key: StoredKeyMaterial,
        new_pin_check: Option<EncryptedBlob>,
    ) -> Result<CreateResponse, PasskeyError> {
        let response = build_create_response(
            &req.origin,
            &req.rp_id,
            &req.challenge_b64,
            cred_id,
            cose_key,
        )?;
        let cred = StoredCredential {
            rp_id: req.rp_id.clone(),
            credential_id: response.id.clone(),
            user_id: req.user_id.clone(),
            public_key_cose: b64url_encode(cose_key),
            sign_count: 0,
            created_at: now_unix(),
            key,
        };
        self.commit_created_credential(cred, &req.excluded, new_pin_check)?;
        Ok(response)
    }

    /// Shared WebAuthn assertion tail: reserves the next `sign_count`, invokes `sign` without
    /// holding the store mutex (so Touch ID / hardware prompts never block reads), commits
    /// the incremented `sign_count` atomically with rollback, and builds [`GetResponse`].
    fn sign_and_commit_assertion<F>(
        &self,
        req: &ValidatedGet,
        target_cred_id: &str,
        sign: F,
    ) -> Result<GetResponse, PasskeyError>
    where
        F: FnOnce(&[u8]) -> Result<Vec<u8>, PasskeyError>,
    {
        let next_count = {
            let guard = self.lock();
            let cred = guard
                .credentials
                .iter()
                .find(|c| c.rp_id == req.rp_id && c.credential_id == target_cred_id)
                .ok_or(PasskeyError::NoLocalCredential)?;
            cred.sign_count
                .checked_add(1)
                .ok_or_else(|| PasskeyError::Store("passkey sign counter overflow".to_owned()))?
        };

        let parts =
            build_assertion_payload(&req.origin, &req.rp_id, &req.challenge_b64, next_count)?;
        let der_sig = sign(&parts.signed_payload)?;

        let mut guard = self.lock();
        let idx = guard
            .credentials
            .iter()
            .position(|c| c.rp_id == req.rp_id && c.credential_id == target_cred_id)
            .ok_or(PasskeyError::NoLocalCredential)?;
        let mut next = guard.clone();
        next.credentials[idx].sign_count = next_count;
        save_store_file(&self.path, &next)?;
        let old = std::mem::replace(&mut *guard, next);
        drop(guard);
        drop(old);

        Ok(build_get_response(target_cred_id, &parts, &der_sig))
    }

    fn create_encrypted_vault(
        &self,
        req: &ValidatedCreate,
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
            origin: req.origin.clone(),
            rp_id: req.rp_id.clone(),
            linux_helper_hint: cfg!(target_os = "linux") && self.enable_os_backends,
        })?;
        validate_pin(&pin)?;

        // If the vault already has a PIN check, verify the user entered the matching PIN.
        if let Some(ref check) = existing_pin_check {
            verify_pin_check(check, &pin)?;
        }

        let GeneratedEs256Key {
            pkcs8_der,
            cred_id,
            cred_id_b64,
            cose_key,
        } = generate_es256_key()?;
        let aad = credential_aad(&req.rp_id, &cred_id_b64);
        let encrypted_key = encrypt_blob(&pkcs8_der, &pin, &aad, self.kdf)?;
        drop(pkcs8_der);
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

        self.finalize_local_create(
            req,
            &cred_id,
            &cose_key,
            StoredKeyMaterial::Encrypted(encrypted_key),
            new_pin_check,
        )
    }

    fn get_encrypted_vault(
        &self,
        req: &ValidatedGet,
        target_cred_id: &str,
        blob: &EncryptedBlob,
        pin_provider: &dyn PinProvider,
    ) -> Result<GetResponse, PasskeyError> {
        let pin = pin_provider.request_pin(&PinPromptRequest {
            kind: PinPromptKind::UnlockForGet,
            origin: req.origin.clone(),
            rp_id: req.rp_id.clone(),
            linux_helper_hint: cfg!(target_os = "linux") && self.enable_os_backends,
        })?;
        validate_pin(&pin)?;

        let aad = credential_aad(&req.rp_id, target_cred_id);
        let pkcs8_bytes = decrypt_blob(blob, &pin, &aad)
            .map_err(|_| PasskeyError::NotAllowed("Incorrect passkey PIN.".to_owned()))?;
        drop(pin);

        self.sign_and_commit_assertion(req, target_cred_id, |payload| {
            sign_with_pkcs8(pkcs8_bytes, payload)
        })
    }

    #[cfg(target_os = "linux")]
    fn create_via_linux_helper(
        &self,
        req: &ValidatedCreate,
        options: &CreateOptions,
    ) -> Result<CreateResponse, PasskeyError> {
        let resp = crate::linux_helper::invoke_create(&req.origin, options)?;
        let cose_b64 = extract_cose_from_attestation(&resp.response.attestation_object)?;

        // Persist non-secret index marker so status/NoLocalCredential never triggers pkexec.
        let cred = StoredCredential {
            rp_id: req.rp_id.clone(),
            credential_id: resp.id.clone(),
            user_id: req.user_id.clone(),
            public_key_cose: cose_b64,
            sign_count: 0,
            created_at: now_unix(),
            key: StoredKeyMaterial::LinuxHelper,
        };
        self.commit_created_credential(cred, &req.excluded, None)?;
        Ok(resp)
    }

    #[cfg(target_os = "macos")]
    fn try_create_secure_enclave(
        &self,
        req: &ValidatedCreate,
    ) -> Result<CreateResponse, OsCreateErr> {
        use security_framework::access_control::{ProtectionMode, SecAccessControl};
        use security_framework::item::Location;
        use security_framework::key::{GenerateKeyOptions, KeyType, SecKey, Token};
        use security_framework_sys::access_control::{
            kSecAccessControlPrivateKeyUsage, kSecAccessControlUserPresence,
        };

        let cred_id = random_credential_id().map_err(OsCreateErr::Fatal)?;
        let cred_id_b64 = b64url_encode(&cred_id);
        let key_label = format!("dev.mxtp.passkey.{cred_id_b64}");

        let access = SecAccessControl::create_with_protection(
            Some(ProtectionMode::AccessibleWhenUnlockedThisDeviceOnly),
            kSecAccessControlUserPresence | kSecAccessControlPrivateKeyUsage,
        )
        .map_err(|_| OsCreateErr::Unavailable)?;

        let mut opts = GenerateKeyOptions::default();
        opts.set_key_type(KeyType::ec_sec_prime_random())
            .set_size_in_bits(256)
            .set_token(Token::SecureEnclave)
            .set_location(Location::DataProtectionKeychain)
            .set_label(&key_label)
            .set_access_control(access);

        let priv_key = SecKey::new(&opts).map_err(|_| OsCreateErr::Unavailable)?;

        let finish = || -> Result<CreateResponse, PasskeyError> {
            let pub_key = priv_key.public_key().ok_or_else(|| {
                PasskeyError::Store("Secure Enclave key missing public key".to_owned())
            })?;
            let raw_pub = pub_key.external_representation().ok_or_else(|| {
                PasskeyError::Store("Secure Enclave public key export failed".to_owned())
            })?;
            let pub_bytes = raw_pub.bytes();
            if pub_bytes.len() != 65 || pub_bytes[0] != 0x04 {
                return Err(PasskeyError::Store(
                    "unexpected Secure Enclave P-256 public key format".to_owned(),
                ));
            }
            let cose_key = encode_es256_cose_key(&pub_bytes[1..33], &pub_bytes[33..65])?;
            self.finalize_local_create(
                req,
                &cred_id,
                &cose_key,
                StoredKeyMaterial::SecureEnclave {
                    label: key_label.clone(),
                },
                None,
            )
        };
        finish().map_err(|e| {
            delete_dpk_private_key(&key_label);
            OsCreateErr::Fatal(e)
        })
    }

    #[cfg(target_os = "macos")]
    fn try_create_macos_touch_id(
        &self,
        req: &ValidatedCreate,
    ) -> Result<CreateResponse, OsCreateErr> {
        use security_framework::passwords::set_generic_password;

        if !macos_touch_id_keychain_available() {
            return Err(OsCreateErr::Unavailable);
        }

        // Gate key creation with native macOS Touch ID / DeviceOwnerAuthentication BEFORE
        // generating or storing any private key. Fails closed on cancel; falls back to
        // Tier B only when LocalAuthentication itself is unavailable on this session.
        evaluate_macos_touch_id(&format!("create a Mixtape passkey for {}", req.rp_id))?;

        let GeneratedEs256Key {
            pkcs8_der,
            cred_id,
            cred_id_b64,
            cose_key,
        } = generate_es256_key().map_err(OsCreateErr::Fatal)?;
        set_generic_password(MACOS_TOUCH_ID_SERVICE, &cred_id_b64, pkcs8_der.as_slice()).map_err(
            |e| {
                OsCreateErr::Fatal(PasskeyError::Store(format!(
                    "couldn't store passkey in macOS Login Keychain: {e}"
                )))
            },
        )?;
        drop(pkcs8_der);

        self.finalize_local_create(
            req,
            &cred_id,
            &cose_key,
            StoredKeyMaterial::MacosTouchId {
                account: cred_id_b64.clone(),
            },
            None,
        )
        .map_err(|e| {
            delete_macos_touch_id_key(&cred_id_b64);
            OsCreateErr::Fatal(e)
        })
    }

    #[cfg(target_os = "macos")]
    fn get_macos_touch_id(
        &self,
        req: &ValidatedGet,
        target_cred_id: &str,
        account: &str,
    ) -> Result<GetResponse, PasskeyError> {
        use security_framework::passwords::get_generic_password;

        // Gate every assertion with native macOS Touch ID / DeviceOwnerAuthentication.
        // Never silently succeeds on cancel or failure.
        evaluate_macos_touch_id(&format!(
            "approve a Mixtape passkey request for {}",
            req.rp_id
        ))
        .map_err(|err| match err {
            OsCreateErr::Fatal(e) => e,
            OsCreateErr::Unavailable => PasskeyError::NotAllowed(
                "macOS Touch ID / device authentication is not available.".to_owned(),
            ),
        })?;

        let pkcs8_bytes = Zeroizing::new(
            get_generic_password(MACOS_TOUCH_ID_SERVICE, account).map_err(|_| {
                PasskeyError::NotAllowed(
                    "Passkey could not be loaded from macOS Login Keychain.".to_owned(),
                )
            })?,
        );
        self.sign_and_commit_assertion(req, target_cred_id, |payload| {
            sign_with_pkcs8(pkcs8_bytes, payload)
        })
    }

    #[cfg(target_os = "macos")]
    fn get_secure_enclave(
        &self,
        req: &ValidatedGet,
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

        // SecKeyCreateSignature triggers native macOS Touch ID / user presence automatically.
        self.sign_and_commit_assertion(req, target_cred_id, |payload| {
            sec_key
                .create_signature(Algorithm::ECDSASignatureMessageX962SHA256, payload)
                .map_err(|_| {
                    PasskeyError::NotAllowed(
                        "Touch ID verification was cancelled or failed.".to_owned(),
                    )
                })
        })
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, StoreFile> {
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}

#[cfg(target_os = "macos")]
const MACOS_TOUCH_ID_SERVICE: &str = "dev.mxtp.passkey";

#[cfg(target_os = "macos")]
enum OsCreateErr {
    Unavailable,
    Fatal(PasskeyError),
}

#[cfg(target_os = "macos")]
fn data_protection_keychain_available() -> bool {
    use std::sync::OnceLock;

    use security_framework::item::Location;
    use security_framework::key::{GenerateKeyOptions, KeyType, SecKey, Token};

    static AVAILABLE: OnceLock<bool> = OnceLock::new();
    *AVAILABLE.get_or_init(|| {
        // Probe actual Secure Enclave + Data Protection Keychain write capability once per
        // process (no SecAccessControl user-presence flag, so it never prompts the user).
        // Ad-hoc / self-built Mac apps without Apple Developer keychain entitlements fail
        // immediately with `errSecMissingEntitlement` (-34018), and Macs without a Secure
        // Enclave fail as unsupported. If creation succeeds on an entitled Apple Developer
        // build, immediately remove the temporary probe key.
        let probe_label = format!("dev.mxtp.passkey.se-probe.{}", std::process::id());
        let mut opts = GenerateKeyOptions::default();
        opts.set_key_type(KeyType::ec_sec_prime_random())
            .set_size_in_bits(256)
            .set_token(Token::SecureEnclave)
            .set_location(Location::DataProtectionKeychain)
            .set_label(&probe_label);
        if SecKey::new(&opts).is_ok() {
            delete_dpk_private_key(&probe_label);
            true
        } else {
            false
        }
    })
}

#[cfg(target_os = "macos")]
fn macos_touch_id_keychain_available() -> bool {
    use security_framework::passwords::get_generic_password;
    use security_framework_sys::base::errSecItemNotFound;

    // Non-prompting probe against the standard Login Keychain.
    match get_generic_password(MACOS_TOUCH_ID_SERVICE, "dev.mxtp.passkey.probe") {
        Ok(_) => true,
        Err(e) => e.code() == errSecItemNotFound,
    }
}

#[cfg(target_os = "macos")]
fn evaluate_macos_touch_id(reason: &str) -> Result<(), OsCreateErr> {
    use std::sync::mpsc;
    use std::time::Duration;

    use robius_authentication::{
        AndroidText, BiometricStrength, Context, Error as AuthError, PolicyBuilder, Text,
        WindowsText,
    };

    const AUTH_TIMEOUT: Duration = Duration::from_secs(120);

    let policy = PolicyBuilder::new()
        .biometrics(Some(BiometricStrength::Strong))
        .password(true)
        .companion(true)
        .build()
        .ok_or(OsCreateErr::Unavailable)?;

    let text = Text {
        android: AndroidText {
            title: "Mixtape passkey",
            subtitle: None,
            description: None,
        },
        apple: reason,
        windows: WindowsText::new_truncated("Mixtape passkey", reason),
    };

    let (tx, rx) = mpsc::channel();
    // Bind `ctx` across the evaluation lifetime; `robius-authentication` also retains the
    // underlying `LAContext` inside its ObjC reply block until the prompt finishes.
    let ctx = Context::new(());
    if let Err(err) = ctx.authenticate(text, &policy, move |res| {
        let _ = tx.send(res);
    }) {
        return match err {
            AuthError::Unavailable
            | AuthError::PasscodeNotSet
            | AuthError::NotInteractive
            | AuthError::BiometryDisconnected
            | AuthError::NotEnrolled
            | AuthError::NotPaired => Err(OsCreateErr::Unavailable),
            _ => Err(OsCreateErr::Fatal(PasskeyError::NotAllowed(
                "Touch ID verification failed.".to_owned(),
            ))),
        };
    }

    let outcome = rx.recv_timeout(AUTH_TIMEOUT);
    let _ = &ctx;
    match outcome {
        Ok(Ok(())) => Ok(()),
        Ok(Err(AuthError::UserCanceled | AuthError::AppCanceled | AuthError::SystemCanceled)) => {
            Err(OsCreateErr::Fatal(PasskeyError::NotAllowed(
                "Touch ID verification was cancelled.".to_owned(),
            )))
        }
        Ok(Err(_)) => Err(OsCreateErr::Fatal(PasskeyError::NotAllowed(
            "Touch ID verification failed.".to_owned(),
        ))),
        Err(_) => Err(OsCreateErr::Fatal(PasskeyError::NotAllowed(
            "Touch ID verification timed out or was cancelled.".to_owned(),
        ))),
    }
}

#[cfg(target_os = "macos")]
fn delete_macos_touch_id_key(account: &str) {
    use security_framework::passwords::delete_generic_password;
    let _ = delete_generic_password(MACOS_TOUCH_ID_SERVICE, account);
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

fn vault_cipher(pin: &str, salt: &[u8], kdf: KdfParams) -> Result<Aes256Gcm, PasskeyError> {
    let key_bytes = derive_vault_key(pin, salt, kdf)?;
    let cipher = Aes256Gcm::new_from_slice(key_bytes.as_ref())
        .map_err(|_| PasskeyError::Store("invalid AES-256-GCM key length".to_owned()))?;
    drop(key_bytes);
    Ok(cipher)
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

    let cipher = vault_cipher(pin, &salt, kdf)?;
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
    let nonce_arr: [u8; 12] = nonce_bytes
        .try_into()
        .map_err(|_| PasskeyError::Store("corrupt encrypted vault entry".to_owned()))?;
    if salt.len() != 16 {
        return Err(PasskeyError::Store(
            "corrupt encrypted vault entry".to_owned(),
        ));
    }
    let kdf = KdfParams {
        m_cost_kib: blob.m_cost_kib,
        t_cost: blob.t_cost,
        p_cost: blob.p_cost,
    };
    let cipher = vault_cipher(pin, &salt, kdf)?;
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

fn has_excluded_for_target(
    creds: &[StoredCredential],
    rp_id: &str,
    excluded: &[Vec<u8>],
    target_backend: BackendKind,
) -> bool {
    creds.iter().any(|c| {
        if c.rp_id != rp_id {
            return false;
        }
        // Allow upgrading from a legacy Tier B PIN-vault credential to a stronger OS
        // biometric backend without forcing the owner to remove their old passkey first.
        if target_backend.is_biometric() && !c.key.backend_kind().is_biometric() {
            return false;
        }
        b64url_decode(&c.credential_id, "credential_id").is_ok_and(|id| excluded.contains(&id))
    })
}

fn find_matching_credential<'a>(
    creds: &'a [StoredCredential],
    rp_id: &str,
    allowed: &[Vec<u8>],
) -> Option<&'a StoredCredential> {
    let matches = |c: &&StoredCredential| {
        c.rp_id == rp_id
            && (allowed.is_empty()
                || b64url_decode(&c.credential_id, "credential_id")
                    .is_ok_and(|stored| allowed.contains(&stored)))
    };
    // Prefer an OS biometric credential over a legacy PIN-vault credential when both match,
    // and pick the most recently enrolled matching credential.
    creds
        .iter()
        .rev()
        .find(|c| matches(c) && c.key.backend_kind().is_biometric())
        .or_else(|| creds.iter().rev().find(matches))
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

pub(crate) struct ValidatedCreate {
    pub origin: String,
    pub rp_id: String,
    pub challenge_b64: String,
    pub excluded: Vec<Vec<u8>>,
    pub user_id: Option<String>,
}

pub(crate) struct ValidatedGet {
    pub origin: String,
    pub rp_id: String,
    pub challenge_b64: String,
    pub allowed: Vec<Vec<u8>>,
}

pub(crate) fn validate_create_options(
    origin: &str,
    options: &CreateOptions,
) -> Result<ValidatedCreate, PasskeyError> {
    let (origin, rp_id) = validate_origin_and_rp(origin, options.rp.id.as_deref())?;
    let challenge_b64 = b64url_encode(&validate_challenge(&options.challenge)?);
    if !options
        .pub_key_cred_params
        .iter()
        .any(|p| p.kind == "public-key" && p.alg == COSE_ALG_ES256)
    {
        return Err(PasskeyError::NotSupported(
            "Only ES256 (alg -7) passkeys are supported.".to_owned(),
        ));
    }
    let excluded = options
        .exclude_credentials
        .iter()
        .map(|c| b64url_decode(&c.id, "excludeCredentials.id"))
        .collect::<Result<_, _>>()?;
    let user_id = options
        .user
        .as_ref()
        .map(|u| u.id.trim())
        .filter(|s| !s.is_empty())
        .map(str::to_owned);
    Ok(ValidatedCreate {
        origin,
        rp_id,
        challenge_b64,
        excluded,
        user_id,
    })
}

pub(crate) fn validate_get_options(
    origin: &str,
    options: &GetOptions,
) -> Result<ValidatedGet, PasskeyError> {
    let (origin, rp_id) = validate_origin_and_rp(origin, options.rp_id.as_deref())?;
    let challenge_b64 = b64url_encode(&validate_challenge(&options.challenge)?);
    let allowed = options
        .allow_credentials
        .iter()
        .map(|c| b64url_decode(&c.id, "allowCredentials.id"))
        .collect::<Result<_, _>>()?;
    Ok(ValidatedGet {
        origin,
        rp_id,
        challenge_b64,
        allowed,
    })
}

pub(crate) struct GeneratedEs256Key {
    pub pkcs8_der: Zeroizing<Vec<u8>>,
    pub cred_id: [u8; CREDENTIAL_ID_LEN],
    pub cred_id_b64: String,
    pub cose_key: Vec<u8>,
}

pub(crate) fn generate_es256_key() -> Result<GeneratedEs256Key, PasskeyError> {
    let signing_key = generate_p256_signing_key()?;
    let pkcs8_doc = signing_key
        .to_pkcs8_der()
        .map_err(|e| PasskeyError::Store(format!("failed to encode P-256 key: {e}")))?;
    let pkcs8_der = Zeroizing::new(pkcs8_doc.as_bytes().to_vec());
    drop(pkcs8_doc);
    let cred_id = random_credential_id()?;
    let cred_id_b64 = b64url_encode(&cred_id);
    let cose_key = cose_key_from_signing_key(&signing_key)?;
    drop(signing_key);
    Ok(GeneratedEs256Key {
        pkcs8_der,
        cred_id,
        cred_id_b64,
        cose_key,
    })
}

pub(crate) fn sign_with_pkcs8(
    pkcs8_bytes: Zeroizing<Vec<u8>>,
    payload: &[u8],
) -> Result<Vec<u8>, PasskeyError> {
    let signing_key = SigningKey::from_pkcs8_der(&pkcs8_bytes)
        .map_err(|e| PasskeyError::Store(format!("corrupt stored P-256 key: {e}")))?;
    drop(pkcs8_bytes);
    let sig: Signature = signing_key.sign(payload);
    let der = sig.to_der().as_bytes().to_vec();
    drop(signing_key);
    Ok(der)
}

pub(crate) fn build_get_response(
    cred_id: &str,
    parts: &AssertionParts,
    der_sig: &[u8],
) -> GetResponse {
    GetResponse {
        id: cred_id.to_owned(),
        raw_id: cred_id.to_owned(),
        kind: "public-key".to_owned(),
        response: AssertionResponse {
            authenticator_data: b64url_encode(&parts.auth_data),
            client_data_json: b64url_encode(&parts.client_data_json),
            signature: b64url_encode(der_sig),
            user_handle: None,
        },
    }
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

fn save_store_file(path: &Path, file: &StoreFile) -> Result<(), PasskeyError> {
    let bytes = Zeroizing::new(
        serde_json::to_vec_pretty(file)
            .map_err(|e| PasskeyError::Store(format!("couldn't serialize store: {e}")))?,
    );
    crate::fs_util::write_atomic_file(path, &bytes, 0o600, Some((0o700, true)))
        .map_err(PasskeyError::Store)
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicUsize, Ordering};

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

    #[test]
    fn backend_kind_and_macos_touch_id_metadata_serialize_as_kebab_case() {
        assert_eq!(BackendKind::MacosTouchId.as_str(), "macos-touch-id");
        assert_eq!(
            serde_json::to_string(&BackendKind::MacosTouchId).unwrap(),
            "\"macos-touch-id\""
        );
        assert!(BackendKind::SecureEnclave.is_biometric());
        assert!(BackendKind::MacosTouchId.is_biometric());
        assert!(BackendKind::LinuxPolkitHelper.is_biometric());
        assert!(!BackendKind::EncryptedVault.is_biometric());

        let mat = StoredKeyMaterial::MacosTouchId {
            account: "cred-abc".to_owned(),
        };
        let json = serde_json::to_value(&mat).unwrap();
        assert_eq!(json["storage"], "macos-touch-id");
        assert_eq!(json["account"], "cred-abc");
        assert_eq!(mat.backend_kind(), BackendKind::MacosTouchId);

        let status = PasskeyStatus {
            available: true,
            has_credential: true,
            backend: BackendKind::MacosTouchId,
            credential_backend: Some(BackendKind::EncryptedVault),
            can_install_linux_helper: false,
        };
        let st_json = serde_json::to_value(&status).unwrap();
        assert_eq!(st_json["backend"], "macos-touch-id");
        assert_eq!(st_json["credentialBackend"], "encrypted-vault");
        assert_eq!(st_json["canInstallLinuxHelper"], false);
    }

    #[test]
    fn upgrade_exclusion_and_biometric_preference_work_without_lockout() {
        let pin_id = b64url_encode(b"pin-cred-00000000000000000000000");
        let bio_id = b64url_encode(b"bio-cred-00000000000000000000000");
        let pin_bytes = b64url_decode(&pin_id, "pin").unwrap();
        let bio_bytes = b64url_decode(&bio_id, "bio").unwrap();

        let pin_cred = StoredCredential {
            rp_id: "hub.example.ts.net".to_owned(),
            credential_id: pin_id.clone(),
            user_id: None,
            public_key_cose: "cose-pin".to_owned(),
            sign_count: 1,
            created_at: 100,
            key: StoredKeyMaterial::Encrypted(EncryptedBlob {
                salt: "s".to_owned(),
                nonce: "n".to_owned(),
                ciphertext: "c".to_owned(),
                m_cost_kib: 4096,
                t_cost: 1,
                p_cost: 1,
            }),
        };
        let bio_cred = StoredCredential {
            rp_id: "hub.example.ts.net".to_owned(),
            credential_id: bio_id.clone(),
            user_id: None,
            public_key_cose: "cose-bio".to_owned(),
            sign_count: 0,
            created_at: 200,
            key: StoredKeyMaterial::MacosTouchId {
                account: bio_id.clone(),
            },
        };

        // 1. With only a PIN credential locally:
        //    - Re-enrolling another PIN credential is blocked.
        //    - Upgrading to any biometric backend is ALLOWED.
        let only_pin = [pin_cred.clone()];
        assert!(has_excluded_for_target(
            &only_pin,
            "hub.example.ts.net",
            std::slice::from_ref(&pin_bytes),
            BackendKind::EncryptedVault
        ));
        assert!(!has_excluded_for_target(
            &only_pin,
            "hub.example.ts.net",
            std::slice::from_ref(&pin_bytes),
            BackendKind::LinuxPolkitHelper
        ));
        assert!(!has_excluded_for_target(
            &only_pin,
            "hub.example.ts.net",
            std::slice::from_ref(&pin_bytes),
            BackendKind::MacosTouchId
        ));

        // 2. Once a biometric credential is also enrolled:
        //    - Enrolling a duplicate biometric credential IS blocked.
        let both = [pin_cred, bio_cred];
        assert!(has_excluded_for_target(
            &both,
            "hub.example.ts.net",
            &[pin_bytes.clone(), bio_bytes.clone()],
            BackendKind::MacosTouchId
        ));

        // 3. Matching prefers biometric over legacy PIN when both are allowed (or empty list),
        //    while still matching the legacy PIN key if allowCredentials asks for it alone.
        let picked_any = find_matching_credential(&both, "hub.example.ts.net", &[]).unwrap();
        assert_eq!(picked_any.credential_id, bio_id);
        let picked_both =
            find_matching_credential(&both, "hub.example.ts.net", &[pin_bytes.clone(), bio_bytes])
                .unwrap();
        assert_eq!(picked_both.credential_id, bio_id);
        let picked_pin_only =
            find_matching_credential(&both, "hub.example.ts.net", &[pin_bytes]).unwrap();
        assert_eq!(picked_pin_only.credential_id, pin_id);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn adhoc_macos_test_binary_does_not_falsely_report_secure_enclave() {
        // Unsigned / ad-hoc cargo test binaries lack Apple Developer Data Protection Keychain
        // entitlements, so `active_backend()` must never falsely report `SecureEnclave`.
        let tmp = tempfile::tempdir().unwrap();
        let store = PasskeyStore::open(tmp.path().join("passkeys.json")).unwrap();
        assert!(!data_protection_keychain_available());
        assert_ne!(store.active_backend(), BackendKind::SecureEnclave);
        assert!(matches!(
            store.active_backend(),
            BackendKind::MacosTouchId | BackendKind::EncryptedVault
        ));
    }

    #[derive(Serialize, Deserialize)]
    struct DesktopVaultFixture {
        schema_version: u32,
        synthetic_only: bool,
        pin: String,
        wrong_pin: String,
        kdf: KdfParams,
        pin_check_canary_utf8: String,
        pin_check_aad_utf8: String,
        credential_aad_hex: String,
        vault_file: StoreFile,
        expected: DesktopVaultExpected,
        sample_assertion: DesktopVaultAssertion,
    }

    #[derive(Serialize, Deserialize)]
    struct DesktopVaultExpected {
        rp_id: String,
        credential_id: String,
        user_id: String,
        sign_count: u32,
        created_at: u64,
        public_key_cose_b64url: String,
        public_key_sec1_b64url: String,
        public_key_sec1_hex: String,
        p256_scalar_hex: String,
        pkcs8_der_b64url: String,
    }

    #[derive(Serialize, Deserialize)]
    struct DesktopVaultAssertion {
        origin: String,
        challenge_hex: String,
        assertion: mixtape_core::release::Signature,
    }

    fn desktop_vault_fixture_path() -> PathBuf {
        Path::new(env!("CARGO_MANIFEST_DIR")).join("../testdata/go-parity/desktop_vault.json")
    }

    fn to_hex(bytes: &[u8]) -> String {
        use std::fmt::Write as _;
        let mut out = String::with_capacity(bytes.len() * 2);
        for b in bytes {
            let _ = write!(out, "{b:02x}");
        }
        out
    }

    #[test]
    #[ignore = "run explicitly to regenerate testdata/go-parity/desktop_vault.json"]
    fn generate_desktop_vault_golden_vector() {
        let pin = "mixtape-test-pin-2026";
        let wrong_pin = "mixtape-wrong-pin-9999";
        let origin = "https://hub.example.ts.net:7443";
        let rp_id = "hub.example.ts.net";
        let user_id = b64url_encode(b"synthetic-owner-user-01");
        let cred_id_raw: [u8; CREDENTIAL_ID_LEN] =
            Sha256::digest(b"mixtape-go-parity-desktop-cred-id-v1").into();
        let cred_id = b64url_encode(&cred_id_raw);
        let scalar: [u8; 32] = Sha256::digest(b"mixtape-go-parity-desktop-vault-p256-v1").into();
        let signing_key = SigningKey::from_bytes((&scalar).into()).expect("valid P-256 scalar");
        let pkcs8_doc = signing_key.to_pkcs8_der().expect("encode pkcs8");
        let pkcs8_der = Zeroizing::new(pkcs8_doc.as_bytes().to_vec());
        drop(pkcs8_doc);
        let sec1 = signing_key
            .verifying_key()
            .to_sec1_point(false)
            .as_bytes()
            .to_vec();
        let cose_key = cose_key_from_signing_key(&signing_key).expect("COSE key");
        let cose_b64 = b64url_encode(&cose_key);
        let created_at = 1_700_000_000u64;

        let aad = credential_aad(rp_id, &cred_id);
        let kdf = KdfParams::PRODUCTION;
        let encrypted_key = encrypt_blob(&pkcs8_der, pin, &aad, kdf).expect("encrypt key");
        let pin_check =
            encrypt_blob(PIN_CHECK_CANARY, pin, PIN_CHECK_AAD, kdf).expect("encrypt pin_check");

        let vault_file = StoreFile {
            version: STORE_VERSION,
            pin_check: Some(pin_check),
            credentials: vec![StoredCredential {
                rp_id: rp_id.to_owned(),
                credential_id: cred_id.clone(),
                user_id: Some(user_id.clone()),
                public_key_cose: cose_b64.clone(),
                sign_count: 3,
                created_at,
                key: StoredKeyMaterial::Encrypted(encrypted_key),
            }],
        };

        // Sign a sample WebAuthn assertion via the real PasskeyStore::get flow.
        let tmp = tempfile::tempdir().unwrap();
        let store_path = tmp.path().join("passkeys.json");
        save_store_file(&store_path, &vault_file).unwrap();
        let store = PasskeyStore::open_vault_only(store_path, kdf).unwrap();
        let challenge = b"mixtape-desktop-vault-chal-00001".to_vec();
        let pin_provider = StaticPinProvider::pin(pin);
        let resp = store
            .get(
                origin,
                &GetOptions {
                    challenge: b64url_encode(&challenge),
                    rp_id: Some(rp_id.to_owned()),
                    allow_credentials: vec![CredentialDescriptor {
                        id: cred_id.clone(),
                        kind: Some("public-key".to_owned()),
                    }],
                    user_verification: Some("required".to_owned()),
                    timeout: Some(60_000),
                },
                &pin_provider,
            )
            .expect("sign assertion from Tier B vault");

        let assertion = mixtape_core::release::Signature {
            credential_id: resp.id,
            authenticator_data: resp.response.authenticator_data,
            client_data_json: resp.response.client_data_json,
            signature: resp.response.signature,
        };

        let fixture = DesktopVaultFixture {
            schema_version: 1,
            synthetic_only: true,
            pin: pin.to_owned(),
            wrong_pin: wrong_pin.to_owned(),
            kdf,
            pin_check_canary_utf8: String::from_utf8(PIN_CHECK_CANARY.to_vec()).unwrap(),
            pin_check_aad_utf8: String::from_utf8(PIN_CHECK_AAD.to_vec()).unwrap(),
            credential_aad_hex: to_hex(&aad),
            vault_file,
            expected: DesktopVaultExpected {
                rp_id: rp_id.to_owned(),
                credential_id: cred_id,
                user_id,
                sign_count: 3,
                created_at,
                public_key_cose_b64url: cose_b64,
                public_key_sec1_b64url: b64url_encode(&sec1),
                public_key_sec1_hex: to_hex(&sec1),
                p256_scalar_hex: to_hex(&scalar),
                pkcs8_der_b64url: b64url_encode(&pkcs8_der),
            },
            sample_assertion: DesktopVaultAssertion {
                origin: origin.to_owned(),
                challenge_hex: to_hex(&challenge),
                assertion,
            },
        };

        let path = desktop_vault_fixture_path();
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        let mut json = serde_json::to_string_pretty(&fixture).unwrap();
        json.push('\n');
        fs::write(&path, json).unwrap();
    }

    #[test]
    fn committed_desktop_vault_golden_vector_decrypts_and_signs() {
        let raw = fs::read_to_string(desktop_vault_fixture_path())
            .expect("read testdata/go-parity/desktop_vault.json");
        let f: DesktopVaultFixture = serde_json::from_str(&raw).expect("parse desktop_vault.json");
        assert_eq!(f.schema_version, 1);
        assert!(f.synthetic_only);
        assert_eq!(f.kdf, KdfParams::PRODUCTION);
        assert_eq!(f.vault_file.version, STORE_VERSION);
        assert_eq!(f.vault_file.credentials.len(), 1);

        // 1. Verify pin_check canary with right PIN and reject wrong PIN.
        let pin_check = f.vault_file.pin_check.as_ref().expect("pin_check present");
        verify_pin_check(pin_check, &f.pin).expect("right PIN must pass pin_check");
        assert!(verify_pin_check(pin_check, &f.wrong_pin).is_err());

        // 2. Decrypt Tier B encrypted credential blob and verify exact PKCS#8 DER & P-256 scalar.
        let cred = &f.vault_file.credentials[0];
        assert_eq!(cred.rp_id, f.expected.rp_id);
        assert_eq!(cred.credential_id, f.expected.credential_id);
        assert_eq!(cred.sign_count, f.expected.sign_count);
        let StoredKeyMaterial::Encrypted(ref blob) = cred.key else {
            panic!("expected Tier B encrypted credential");
        };
        let aad = credential_aad(&cred.rp_id, &cred.credential_id);
        assert_eq!(to_hex(&aad), f.credential_aad_hex);
        assert!(decrypt_blob(blob, &f.wrong_pin, &aad).is_err());

        let pkcs8 = decrypt_blob(blob, &f.pin, &aad).expect("decrypt PKCS#8 DER");
        assert_eq!(b64url_encode(&pkcs8), f.expected.pkcs8_der_b64url);
        let sk = SigningKey::from_pkcs8_der(&pkcs8).expect("parse PKCS#8 DER");
        assert_eq!(to_hex(sk.to_bytes().as_slice()), f.expected.p256_scalar_hex);
        let sec1 = sk.verifying_key().to_sec1_point(false).as_bytes().to_vec();
        assert_eq!(to_hex(&sec1), f.expected.public_key_sec1_hex);
        assert_eq!(b64url_encode(&sec1), f.expected.public_key_sec1_b64url);

        // 3. Load vault_file through PasskeyStore::open_vault_only and verify signing works.
        let tmp = tempfile::tempdir().unwrap();
        let store_path = tmp.path().join("passkeys.json");
        save_store_file(&store_path, &f.vault_file).unwrap();
        let store = PasskeyStore::open_vault_only(store_path, KdfParams::PRODUCTION).unwrap();
        let challenge = b"live-verify-chal-0123456789abcde";
        let resp = store
            .get(
                &f.sample_assertion.origin,
                &GetOptions {
                    challenge: b64url_encode(challenge),
                    rp_id: Some(f.expected.rp_id.clone()),
                    allow_credentials: Vec::new(),
                    user_verification: Some("required".to_owned()),
                    timeout: Some(60_000),
                },
                &StaticPinProvider::pin(&f.pin),
            )
            .expect("live get must succeed");
        let cose_bytes = b64url_decode(&f.expected.public_key_cose_b64url, "cose").unwrap();
        let owner_key =
            mixtape_verify::owner_key_from_cose(&f.expected.credential_id, &cose_bytes, "Desktop")
                .unwrap();
        mixtape_verify::verify(
            &mixtape_core::release::Signature {
                credential_id: resp.id,
                authenticator_data: resp.response.authenticator_data,
                client_data_json: resp.response.client_data_json,
                signature: resp.response.signature,
            },
            &[owner_key],
            &mixtape_verify::Expected {
                rp_id: &f.expected.rp_id,
                origin: &f.sample_assertion.origin,
                challenge,
            },
        )
        .expect("live Tier B assertion must verify with mixtape-verify");
    }
}
