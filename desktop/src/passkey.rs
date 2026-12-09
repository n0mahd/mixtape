//! Native pure-Rust WebAuthn Level 2 ES256 (`P-256`, COSE alg `-7`) passkey authenticator
//! and private credential store for Mixtape Desktop.
//!
//! Credentials are device-bound (non-exportable, non-synced) P-256 keys stored atomically
//! with `0600` permissions inside a `0700` state directory, with `symlink_metadata` guards
//! refusing symlinks on both directory and file. Every creation or assertion is gated by
//! [`UserVerifier::verify_user`] and fails closed if verification is cancelled, denied, or
//! unavailable.

use std::fmt;
use std::fs;
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::sync::atomic::{AtomicU32, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

use base64::Engine as _;
use base64::engine::{DecodePaddingMode, GeneralPurpose, GeneralPurposeConfig};
use ciborium::Value as CborValue;
use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{Signature, SigningKey};
use p256::pkcs8::{DecodePrivateKey as _, EncodePrivateKey as _};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};
use tauri::Url;
use zeroize::{Zeroize, ZeroizeOnDrop, Zeroizing};

use crate::biometric::{UserVerifier, VerifyError};

/// COSE algorithm identifier for ES256 (ECDSA w/ SHA-256 on P-256).
const COSE_ALG_ES256: i64 = -7;
/// WebAuthn authenticator data flags for registration: UP (0x01) | UV (0x04) | AT (0x40).
const FLAGS_CREATE: u8 = 0x45;
/// WebAuthn authenticator data flags for assertion: UP (0x01) | UV (0x04).
const FLAGS_GET: u8 = 0x05;
/// Credential ID length in bytes.
const CREDENTIAL_ID_LEN: usize = 32;
/// Maximum accepted challenge length in bytes.
const MAX_CHALLENGE_LEN: usize = 4096;
/// On-disk store format version.
const STORE_VERSION: u32 = 1;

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

/// Structured authenticator error mapped to WebAuthn `DOMException` names by the bridge.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PasskeyError {
    /// Origin/RP-ID mismatch, non-HTTPS origin (except localhost), IP origin, or phishing.
    Security(String),
    /// Malformed request options or empty/invalid challenge.
    InvalidInput(String),
    /// Requested credential parameters do not allow ES256 (`-7`).
    NotSupported(String),
    /// An `excludeCredentials` entry matches an already-enrolled local passkey.
    InvalidState(String),
    /// No local credential exists for this RP / `allowCredentials` (returned without prompting).
    NoLocalCredential,
    /// User verification was cancelled, denied, or unavailable (fail closed).
    NotAllowed(String),
    /// Local credential store I/O or integrity error.
    Store(String),
}

impl PasskeyError {
    /// Machine-readable error code returned over the loopback bridge.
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

impl From<VerifyError> for PasskeyError {
    fn from(err: VerifyError) -> Self {
        Self::NotAllowed(err.to_string())
    }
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

/// Secret PKCS#8 DER bytes wrapped so they are always zeroized on drop and redacted from `Debug`.
#[derive(Clone, Zeroize, ZeroizeOnDrop)]
struct SecretPkcs8 {
    der_b64: String,
}

impl fmt::Debug for SecretPkcs8 {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("<redacted-pkcs8>")
    }
}

impl Serialize for SecretPkcs8 {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(&self.der_b64)
    }
}

impl<'de> Deserialize<'de> for SecretPkcs8 {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let der_b64 = String::deserialize(deserializer)?;
        Ok(Self { der_b64 })
    }
}

#[derive(Clone, Serialize, Deserialize)]
struct StoredCredential {
    rp_id: String,
    credential_id: String,
    pkcs8_der: SecretPkcs8,
    sign_count: u32,
    created_at: u64,
}

impl fmt::Debug for StoredCredential {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("StoredCredential")
            .field("rp_id", &self.rp_id)
            .field("credential_id", &self.credential_id)
            .field("sign_count", &self.sign_count)
            .field("created_at", &self.created_at)
            .finish_non_exhaustive()
    }
}

#[derive(Default, Serialize, Deserialize)]
struct StoreFile {
    #[serde(default = "default_store_version")]
    version: u32,
    #[serde(default)]
    credentials: Vec<StoredCredential>,
}

const fn default_store_version() -> u32 {
    STORE_VERSION
}

/// Device-bound ES256 WebAuthn authenticator backed by a private JSON file.
pub struct PasskeyStore {
    path: PathBuf,
    state: Mutex<StoreFile>,
}

impl fmt::Debug for PasskeyStore {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let count = self.state.lock().map_or_default(|s| s.credentials.len());
        f.debug_struct("PasskeyStore")
            .field("path", &self.path)
            .field("credential_count", &count)
            .finish()
    }
}

/// Default per-user path for Mixtape Desktop's private passkey store:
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
    /// Opens (or initializes empty in memory) the passkey store at `path`.
    /// Refuses symlinks on both the store file and its parent directory.
    ///
    /// # Errors
    /// Returns [`PasskeyError::Store`] if `path` is a symlink or unreadable/corrupt.
    pub fn open(path: PathBuf) -> Result<Self, PasskeyError> {
        let dir = path
            .parent()
            .ok_or_else(|| PasskeyError::Store("passkey store path has no parent".to_owned()))?;
        ensure_not_symlink(dir, "state directory")?;
        ensure_not_symlink(&path, "passkey store file")?;

        let file = match fs::read(&path) {
            Ok(bytes) => {
                let zeroized = Zeroizing::new(bytes);
                serde_json::from_slice::<StoreFile>(&zeroized)
                    .map_err(|e| PasskeyError::Store(format!("corrupt passkey store: {e}")))?
            }
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => StoreFile {
                version: STORE_VERSION,
                credentials: Vec::new(),
            },
            Err(e) => {
                return Err(PasskeyError::Store(format!(
                    "couldn't read passkey store: {e}"
                )));
            }
        };
        Ok(Self {
            path,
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

    /// Returns whether this store holds a local credential for `rp_id` (and matching at
    /// least one entry in `allow_ids` when `allow_ids` is non-empty).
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

    /// Creates a new device-bound ES256 passkey (`webauthn.create`), persisting it
    /// atomically before returning the WebAuthn attestation response.
    ///
    /// # Errors
    /// Rejects invalid origins, RP-ID mismatches, non-ES256 params, excluded credentials
    /// (`InvalidStateError`), cancelled/failed OS verification, and storage errors.
    pub fn create(
        &self,
        origin: &str,
        options: &CreateOptions,
        verifier: &dyn UserVerifier,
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

        // Check excludeCredentials BEFORE prompting for OS user verification.
        let excluded: Vec<Vec<u8>> = options
            .exclude_credentials
            .iter()
            .map(|c| b64url_decode(&c.id, "excludeCredentials.id"))
            .collect::<Result<_, _>>()?;
        if !excluded.is_empty() {
            let guard = self.lock();
            let already_exists = guard.credentials.iter().any(|c| {
                c.rp_id == rp_id
                    && b64url_decode(&c.credential_id, "credential_id")
                        .is_ok_and(|id| excluded.contains(&id))
            });
            if already_exists {
                return Err(PasskeyError::InvalidState(
                    "A desktop passkey for this hub is already enrolled.".to_owned(),
                ));
            }
        }

        // Gate key generation and persistence behind OS biometric / local user verification.
        verifier.verify_user(&format!("Create a Mixtape passkey for {rp_id}"))?;

        // Generate fresh P-256 signing key and 32-byte credential ID.
        let signing_key = generate_p256_signing_key()?;
        let pkcs8_doc = signing_key
            .to_pkcs8_der()
            .map_err(|e| PasskeyError::Store(format!("failed to encode P-256 key: {e}")))?;
        let pkcs8_b64 = b64url_encode(pkcs8_doc.as_bytes());
        drop(pkcs8_doc);

        let mut cred_id = [0u8; CREDENTIAL_ID_LEN];
        getrandom::fill(&mut cred_id)
            .map_err(|e| PasskeyError::Store(format!("OS randomness failed: {e}")))?;
        let cred_id_b64 = b64url_encode(&cred_id);

        // Extract uncompressed SEC1 (0x04 || X(32) || Y(32)) coordinates for COSE_Key.
        let verifying_key = signing_key.verifying_key();
        let point = verifying_key.to_sec1_point(false);
        let x = point
            .x()
            .ok_or_else(|| PasskeyError::Store("missing P-256 x coordinate".to_owned()))?;
        let y = point
            .y()
            .ok_or_else(|| PasskeyError::Store("missing P-256 y coordinate".to_owned()))?;
        let cose_key = encode_es256_cose_key(x.as_slice(), y.as_slice())?;

        // authData = SHA256(rp_id) || 0x45 (UP|UV|AT) || 0u32 || [0;16] (AAGUID) || 32u16 || cred_id || cose_key
        let rp_hash = Sha256::digest(rp_id.as_bytes());
        let mut auth_data =
            Vec::with_capacity(32 + 1 + 4 + 16 + 2 + CREDENTIAL_ID_LEN + cose_key.len());
        auth_data.extend_from_slice(&rp_hash);
        auth_data.push(FLAGS_CREATE);
        auth_data.extend_from_slice(&0u32.to_be_bytes());
        auth_data.extend_from_slice(&[0u8; 16]);
        let cred_len = u16::try_from(cred_id.len())
            .map_err(|_| PasskeyError::Store("credential id length overflow".to_owned()))?;
        auth_data.extend_from_slice(&cred_len.to_be_bytes());
        auth_data.extend_from_slice(&cred_id);
        auth_data.extend_from_slice(&cose_key);

        let attestation_object = encode_none_attestation(&auth_data)?;
        let client_data_json =
            serialize_client_data("webauthn.create", &challenge_b64, &canonical_origin)?;

        // Persist atomically BEFORE returning the attestation response.
        {
            let mut guard = self.lock();
            // Re-check excludeCredentials under the lock before persisting.
            if !excluded.is_empty()
                && guard.credentials.iter().any(|c| {
                    c.rp_id == rp_id
                        && b64url_decode(&c.credential_id, "credential_id")
                            .is_ok_and(|id| excluded.contains(&id))
                })
            {
                return Err(PasskeyError::InvalidState(
                    "A desktop passkey for this hub is already enrolled.".to_owned(),
                ));
            }
            guard.credentials.push(StoredCredential {
                rp_id,
                credential_id: cred_id_b64.clone(),
                pkcs8_der: SecretPkcs8 { der_b64: pkcs8_b64 },
                sign_count: 0,
                created_at: now_unix(),
            });
            self.save_locked(&guard)?;
        }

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

    /// Signs a WebAuthn assertion (`webauthn.get`) using an enrolled local ES256 passkey.
    ///
    /// If no matching local credential exists for `rp_id` / `allowCredentials`, immediately
    /// returns [`PasskeyError::NoLocalCredential`] **without** invoking `verifier`.
    ///
    /// # Errors
    /// Rejects invalid origins, RP-ID mismatches, empty challenges, missing local
    /// credentials, cancelled/failed OS verification, and storage errors.
    pub fn get(
        &self,
        origin: &str,
        options: &GetOptions,
        verifier: &dyn UserVerifier,
    ) -> Result<GetResponse, PasskeyError> {
        let (canonical_origin, rp_id) = validate_origin_and_rp(origin, options.rp_id.as_deref())?;
        let challenge_bytes = validate_challenge(&options.challenge)?;
        let challenge_b64 = b64url_encode(&challenge_bytes);

        let allowed: Vec<Vec<u8>> = options
            .allow_credentials
            .iter()
            .map(|c| b64url_decode(&c.id, "allowCredentials.id"))
            .collect::<Result<_, _>>()?;

        // Locate a matching local credential BEFORE prompting for OS user verification.
        let target_cred_id = {
            let guard = self.lock();
            find_matching_credential(&guard.credentials, &rp_id, &allowed)
                .map(|c| c.credential_id.clone())
        };
        let Some(target_cred_id) = target_cred_id else {
            return Err(PasskeyError::NoLocalCredential);
        };

        // Gate signing behind OS biometric / local user verification (fail closed).
        verifier.verify_user(&format!("Verify your identity for {rp_id}"))?;

        let mut guard = self.lock();
        let idx = guard
            .credentials
            .iter()
            .position(|c| c.rp_id == rp_id && c.credential_id == target_cred_id)
            .ok_or(PasskeyError::NoLocalCredential)?;

        let next_count = guard.credentials[idx]
            .sign_count
            .checked_add(1)
            .ok_or_else(|| PasskeyError::Store("passkey sign counter overflow".to_owned()))?;

        let pkcs8_bytes = Zeroizing::new(b64url_decode(
            &guard.credentials[idx].pkcs8_der.der_b64,
            "pkcs8_der",
        )?);
        let signing_key = SigningKey::from_pkcs8_der(&pkcs8_bytes)
            .map_err(|e| PasskeyError::Store(format!("corrupt stored P-256 key: {e}")))?;

        // authData = SHA256(rp_id) || 0x05 (UP|UV) || sign_count.to_be_bytes()
        let rp_hash = Sha256::digest(rp_id.as_bytes());
        let mut auth_data = Vec::with_capacity(37);
        auth_data.extend_from_slice(&rp_hash);
        auth_data.push(FLAGS_GET);
        auth_data.extend_from_slice(&next_count.to_be_bytes());

        let client_data_json =
            serialize_client_data("webauthn.get", &challenge_b64, &canonical_origin)?;
        let client_data_hash = Sha256::digest(&client_data_json);

        let mut signed_payload = Vec::with_capacity(auth_data.len() + 32);
        signed_payload.extend_from_slice(&auth_data);
        signed_payload.extend_from_slice(&client_data_hash);

        let sig: Signature = signing_key.sign(&signed_payload);
        let der_sig = sig.to_der();

        // Advance and persist monotonic sign_count atomically BEFORE returning.
        guard.credentials[idx].sign_count = next_count;
        self.save_locked(&guard)?;

        Ok(GetResponse {
            id: target_cred_id.clone(),
            raw_id: target_cred_id,
            kind: "public-key".to_owned(),
            response: AssertionResponse {
                authenticator_data: b64url_encode(&auth_data),
                client_data_json: b64url_encode(&client_data_json),
                signature: b64url_encode(der_sig.as_bytes()),
                user_handle: None,
            },
        })
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, StoreFile> {
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn save_locked(&self, file: &StoreFile) -> Result<(), PasskeyError> {
        let dir = self
            .path
            .parent()
            .ok_or_else(|| PasskeyError::Store("passkey store path has no parent".to_owned()))?;
        ensure_private_dir(dir)?;
        ensure_not_symlink(&self.path, "passkey store file")?;

        let bytes = Zeroizing::new(
            serde_json::to_vec_pretty(file)
                .map_err(|e| PasskeyError::Store(format!("couldn't serialize store: {e}")))?,
        );
        write_private_atomic(&self.path, &bytes)
            .map_err(|e| PasskeyError::Store(format!("couldn't write passkey store: {e}")))
    }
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
fn validate_origin_and_rp(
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

fn validate_challenge(challenge: &str) -> Result<Vec<u8>, PasskeyError> {
    let bytes = b64url_decode(challenge, "challenge")?;
    if bytes.is_empty() || bytes.len() > MAX_CHALLENGE_LEN {
        return Err(PasskeyError::InvalidInput(
            "Challenge must be non-empty and at most 4096 bytes.".to_owned(),
        ));
    }
    Ok(bytes)
}

fn generate_p256_signing_key() -> Result<SigningKey, PasskeyError> {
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

/// Encodes a P-256 public key as a canonical CBOR `COSE_Key` map:
/// `{ 1: 2 (EC2), 3: -7 (ES256), -1: 1 (P-256), -2: x(32), -3: y(32) }`.
fn encode_es256_cose_key(x: &[u8], y: &[u8]) -> Result<Vec<u8>, PasskeyError> {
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
fn encode_none_attestation(auth_data: &[u8]) -> Result<Vec<u8>, PasskeyError> {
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

fn serialize_client_data(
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

fn now_unix() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn ensure_not_symlink(path: &Path, label: &str) -> Result<(), PasskeyError> {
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

fn ensure_private_dir(dir: &Path) -> Result<(), PasskeyError> {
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

/// Atomically writes `bytes` to `path` with mode `0600` (on Unix) using a fresh
/// `create_new` temp file beside `path`, `sync_all`, rename, and parent dir sync.
fn write_private_atomic(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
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
    struct CountingVerifier {
        calls: AtomicUsize,
        result: Result<(), VerifyError>,
    }

    impl CountingVerifier {
        fn allow() -> Self {
            Self {
                calls: AtomicUsize::new(0),
                result: Ok(()),
            }
        }

        fn cancel() -> Self {
            Self {
                calls: AtomicUsize::new(0),
                result: Err(VerifyError::Cancelled),
            }
        }

        fn count(&self) -> usize {
            self.calls.load(Ordering::SeqCst)
        }
    }

    impl UserVerifier for CountingVerifier {
        fn verify_user(&self, _reason: &str) -> Result<(), VerifyError> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            self.result.clone()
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
        let store = PasskeyStore::open(tmp.path().join("passkeys.json")).unwrap();
        let verifier = CountingVerifier::allow();

        // RP mismatch (phishing)
        let err = store
            .create(
                "https://hub.example.ts.net:7443",
                &sample_create_opts("evil.example"),
                &verifier,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::Security(_)), "{err:?}");

        // IP origin
        let err = store
            .create(
                "https://127.0.0.1:7443",
                &sample_create_opts("127.0.0.1"),
                &verifier,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::Security(_)), "{err:?}");

        // Plain HTTP non-localhost
        let err = store
            .create(
                "http://hub.example.ts.net:7443",
                &sample_create_opts("hub.example.ts.net"),
                &verifier,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::Security(_)), "{err:?}");

        // Empty challenge
        let mut empty = sample_create_opts("hub.example.ts.net");
        empty.challenge = String::new();
        let err = store
            .create("https://hub.example.ts.net:7443", &empty, &verifier)
            .unwrap_err();
        assert!(matches!(err, PasskeyError::InvalidInput(_)), "{err:?}");

        // None of the invalid requests should ever prompt the OS biometric dialog.
        assert_eq!(verifier.count(), 0);

        // http://localhost is permitted for local dev/testing.
        let ok = store.create(
            "http://localhost:8080",
            &sample_create_opts("localhost"),
            &verifier,
        );
        assert!(ok.is_ok(), "{ok:?}");
        assert_eq!(verifier.count(), 1);
    }

    #[test]
    fn no_local_credential_returns_immediately_without_prompting() {
        let tmp = tempfile::tempdir().unwrap();
        let store = PasskeyStore::open(tmp.path().join("passkeys.json")).unwrap();
        let verifier = CountingVerifier::allow();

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
            .get("https://hub.example.ts.net:7443", &opts, &verifier)
            .unwrap_err();
        assert_eq!(err, PasskeyError::NoLocalCredential);
        assert_eq!(verifier.count(), 0);
    }

    #[test]
    fn denied_verifier_fails_closed_without_persisting_or_signing() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("state/passkeys.json");
        let store = PasskeyStore::open(path.clone()).unwrap();
        let cancel = CountingVerifier::cancel();

        let err = store
            .create(
                "https://hub.example.ts.net:7443",
                &sample_create_opts("hub.example.ts.net"),
                &cancel,
            )
            .unwrap_err();
        assert!(matches!(err, PasskeyError::NotAllowed(_)));
        assert!(!path.exists(), "must not persist key when verifier cancels");
        assert!(!store.has_credential_for("hub.example.ts.net", &[]));
    }

    #[cfg(unix)]
    #[test]
    fn refuses_symlink_store_and_enforces_0600_0700_permissions() {
        use std::os::unix::fs::{PermissionsExt as _, symlink};

        let tmp = tempfile::tempdir().unwrap();
        let state_dir = tmp.path().join("state");
        let path = state_dir.join("passkeys.json");
        let store = PasskeyStore::open(path.clone()).unwrap();
        let verifier = CountingVerifier::allow();

        store
            .create(
                "https://hub.example.ts.net:7443",
                &sample_create_opts("hub.example.ts.net"),
                &verifier,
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

        // Symlinked file is refused on open.
        let link = tmp.path().join("link-passkeys.json");
        symlink(&path, &link).unwrap();
        let err = PasskeyStore::open(link).unwrap_err();
        assert!(matches!(err, PasskeyError::Store(_)), "{err:?}");
    }
}
