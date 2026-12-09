//! Persistent ML-DSA-44 identity and canonical T3 Code desktop-frontend signing.
//!
//! Matches T3 Code's custom frontend verifier (`apps/desktop/src/electron/FrontendServer.ts`
//! and `packages/shared/src/devProxy.ts` in `pingdotgg/t3code`):
//! - Key algorithm: FIPS 204 `ML-DSA-44` (`id-ml-dsa-44`, OID `2.16.840.1.101.3.4.3.17`).
//! - Public key wire format: base64url (no padding) of DER `SubjectPublicKeyInfo` (1334 bytes).
//! - Fingerprint: first 24 lowercase hex chars of `SHA-256(public_key_b64url)` grouped in 4s.
//! - Proof payload: UTF-8 JSON array
//!   `["t3code-frontend-v1", challenge, instance, url, status, type, digest]`,
//!   with `null` for the four trailing fields on the `/@t3code/desktop-frontend` handshake.
//! - Signature: pure ML-DSA-44 with empty context (`b""`), base64url (no padding).

use std::fmt;
use std::path::Path;

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ml_dsa::{
    EncodedVerifyingKey, Keypair as _, MlDsa44, Seed, Signature, SigningKey, VerifyingKey,
};
use sha2::{Digest as _, Sha256};
use zeroize::Zeroizing;

use crate::fsx;

/// Raw ML-DSA-44 seed length in bytes.
pub const SEED_LEN: usize = 32;
/// Raw ML-DSA-44 public verifying key length in bytes (FIPS 204).
pub const VERIFYING_KEY_LEN: usize = 1312;
/// DER `SubjectPublicKeyInfo` (RFC 9881) prefix for `id-ml-dsa-44` (`2.16.840.1.101.3.4.3.17`).
///
/// ```text
/// 30 82 05 32                             SEQUENCE (1330 bytes)
///   30 0b                                 SEQUENCE (11 bytes) AlgorithmIdentifier (no params)
///     06 09 60 86 48 01 65 03 04 03 11    OID 2.16.840.1.101.3.4.3.17 (id-ml-dsa-44)
///   03 82 05 21 00                        BIT STRING (1313 bytes: 0 unused bits + 1312-byte key)
/// ```
pub const ML_DSA_44_SPKI_PREFIX: [u8; 22] = [
    0x30, 0x82, 0x05, 0x32, 0x30, 0x0b, 0x06, 0x09, 0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x03,
    0x11, 0x03, 0x82, 0x05, 0x21, 0x00,
];
/// Total DER `SubjectPublicKeyInfo` length for ML-DSA-44 (`22 + 1312`).
pub const SPKI_DER_LEN: usize = ML_DSA_44_SPKI_PREFIX.len() + VERIFYING_KEY_LEN;

/// Persistent ML-DSA-44 identity + per-process instance UUID and ephemeral API bearer token.
///
/// Deliberately redacts all secret key material and the API token in [`fmt::Debug`].
pub struct OverlayIdentity {
    /// FIPS 204 ML-DSA-44 signing key (expanded key is heap-boxed and zeroized on drop).
    signing: SigningKey<MlDsa44>,
    /// Base64url-encoded (no padding) DER SPKI of the ML-DSA-44 public key.
    public_key_b64url: String,
    /// Human-readable fingerprint shown by T3 Desktop during **Trust and Use**.
    fingerprint: String,
    /// Fresh per-process UUID echoed in `x-t3code-desktop-frontend`.
    instance: String,
    /// Ephemeral per-process 32-byte CSPRNG bearer token (base64url) for `/__mixtape__/api/*`.
    api_token: Zeroizing<String>,
}

impl fmt::Debug for OverlayIdentity {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("OverlayIdentity")
            .field("fingerprint", &self.fingerprint)
            .field("instance", &self.instance)
            .field("api_token", &"<redacted>")
            .finish_non_exhaustive()
    }
}

impl OverlayIdentity {
    /// Loads the persistent 32-byte ML-DSA-44 seed from `key_path`, or generates and persists
    /// a fresh one atomically with mode `0600` if missing.
    ///
    /// # Errors
    /// If OS randomness fails, the key file exists with an unexpected length, or the file
    /// cannot be read or written privately.
    pub fn load_or_create(key_path: &Path) -> Result<Self, String> {
        let seed = load_or_create_seed(key_path)?;
        Self::from_seed(&seed)
    }

    /// Reads an existing ML-DSA-44 key file without creating one or modifying disk state,
    /// returning `(public_key_b64url, fingerprint)` if present.
    ///
    /// # Errors
    /// If `key_path` is a symlink, non-regular file, unreadable, or has an unexpected length.
    pub fn load_existing_public(key_path: &Path) -> Result<Option<(String, String)>, String> {
        let Some(seed_bytes) = read_existing_seed(key_path)? else {
            return Ok(None);
        };
        let seed = Zeroizing::new(Seed::from(*seed_bytes));
        let signing = SigningKey::<MlDsa44>::from_seed(&seed);
        let vk_raw = signing.verifying_key().encode();
        let spki = encode_spki_der(vk_raw.as_slice());
        let public_key_b64url = URL_SAFE_NO_PAD.encode(&spki);
        let fingerprint = compute_fingerprint(&public_key_b64url);
        Ok(Some((public_key_b64url, fingerprint)))
    }

    /// Builds an [`OverlayIdentity`] from an explicit 32-byte seed with a fresh instance ID
    /// and ephemeral API token.
    ///
    /// # Errors
    /// If OS randomness is unavailable for the ephemeral API token.
    pub fn from_seed(seed_bytes: &Zeroizing<[u8; SEED_LEN]>) -> Result<Self, String> {
        let seed = Zeroizing::new(Seed::from(**seed_bytes));
        let signing = SigningKey::<MlDsa44>::from_seed(&seed);
        let vk_raw = signing.verifying_key().encode();
        let spki = encode_spki_der(vk_raw.as_slice());
        let public_key_b64url = URL_SAFE_NO_PAD.encode(&spki);
        let fingerprint = compute_fingerprint(&public_key_b64url);
        let instance = uuid::Uuid::new_v4().to_string();
        let api_token = fresh_api_token()?;
        Ok(Self {
            signing,
            public_key_b64url,
            fingerprint,
            instance,
            api_token,
        })
    }

    /// Base64url-encoded DER SPKI (`x-t3code-frontend-key`).
    #[must_use]
    pub fn public_key_b64url(&self) -> &str {
        &self.public_key_b64url
    }

    /// Exact fingerprint T3 Desktop displays during **Trust and Use** (`xxxx xxxx ...`).
    #[must_use]
    pub fn fingerprint(&self) -> &str {
        &self.fingerprint
    }

    /// Per-process instance UUID (`x-t3code-desktop-frontend`).
    #[must_use]
    pub fn instance(&self) -> &str {
        &self.instance
    }

    /// Ephemeral per-process bearer token embedded in `/__mixtape__/overlay.js`.
    #[must_use]
    pub fn api_token(&self) -> &str {
        &self.api_token
    }

    /// Constant-time check for `Authorization: Bearer <token>` on `/__mixtape__/api/*`.
    #[must_use]
    pub fn verify_api_token(&self, candidate: &str) -> bool {
        same_secret(candidate.as_bytes(), self.api_token.as_bytes())
    }

    /// Signs the `/@t3code/desktop-frontend` handshake proof and returns base64url (no padding).
    ///
    /// # Errors
    /// If ML-DSA signing fails (should never happen with empty context).
    pub fn sign_handshake(&self, challenge: &str) -> Result<String, String> {
        let payload = handshake_proof_payload(challenge, &self.instance);
        self.sign_raw(&payload)
    }

    /// Signs a proxied response proof and returns base64url (no padding).
    ///
    /// # Errors
    /// If ML-DSA signing fails.
    pub fn sign_response(
        &self,
        challenge: &str,
        url: &str,
        status: u16,
        content_type: &str,
        body: &[u8],
    ) -> Result<String, String> {
        let digest = sha256_hex(body);
        let payload = response_proof_payload(
            challenge,
            &self.instance,
            url,
            status,
            content_type,
            &digest,
        );
        self.sign_raw(&payload)
    }

    fn sign_raw(&self, payload: &[u8]) -> Result<String, String> {
        // Pure ML-DSA-44 with empty context (matches NodeCrypto.sign(null, payload, key)).
        let sig = self
            .signing
            .expanded_key()
            .sign_deterministic(payload, b"")
            .map_err(|e| format!("ML-DSA-44 signing failed: {e}"))?;
        Ok(URL_SAFE_NO_PAD.encode(sig.encode().as_slice()))
    }
}

/// Reads an existing 32-byte ML-DSA-44 seed from `path` without mutating the filesystem.
/// Returns `Ok(None)` if the file does not exist.
fn read_existing_seed(path: &Path) -> Result<Option<Zeroizing<[u8; SEED_LEN]>>, String> {
    match std::fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.file_type().is_symlink() {
                return Err(format!(
                    "{} is a symlink; refusing to load overlay signing key",
                    path.display()
                ));
            }
            if !meta.file_type().is_file() {
                return Err(format!(
                    "{} is not a regular file; refusing to load overlay signing key",
                    path.display()
                ));
            }
            let bytes = Zeroizing::new(
                std::fs::read(path)
                    .map_err(|e| format!("couldn't read {}: {e}", path.display()))?,
            );
            if bytes.len() != SEED_LEN {
                return Err(format!(
                    "{} has {} bytes, expected {SEED_LEN}-byte ML-DSA-44 seed",
                    path.display(),
                    bytes.len()
                ));
            }
            let mut arr = Zeroizing::new([0u8; SEED_LEN]);
            arr.copy_from_slice(&bytes);
            Ok(Some(arr))
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(format!("couldn't inspect {}: {e}", path.display())),
    }
}

/// Loads the persistent 32-byte ML-DSA-44 seed from `path` or generates and stores one
/// atomically with mode `0600` in a `0700` parent directory. Refuses symlinks and
/// non-regular files, and enforces mode `0600` on existing seed files.
fn load_or_create_seed(path: &Path) -> Result<Zeroizing<[u8; SEED_LEN]>, String> {
    match std::fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.file_type().is_symlink() {
                return Err(format!(
                    "{} is a symlink; refusing to load overlay signing key",
                    path.display()
                ));
            }
            if !meta.file_type().is_file() {
                return Err(format!(
                    "{} is not a regular file; refusing to load overlay signing key",
                    path.display()
                ));
            }
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt as _;
                if meta.permissions().mode() & 0o077 != 0 {
                    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))
                        .map_err(|e| {
                            format!(
                                "couldn't tighten permissions on {} to 0600: {e}",
                                path.display()
                            )
                        })?;
                }
            }
            let bytes = Zeroizing::new(
                std::fs::read(path)
                    .map_err(|e| format!("couldn't read {}: {e}", path.display()))?,
            );
            if bytes.len() != SEED_LEN {
                return Err(format!(
                    "{} has {} bytes, expected {SEED_LEN}-byte ML-DSA-44 seed",
                    path.display(),
                    bytes.len()
                ));
            }
            let mut arr = Zeroizing::new([0u8; SEED_LEN]);
            arr.copy_from_slice(&bytes);
            Ok(arr)
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            let mut arr = Zeroizing::new([0u8; SEED_LEN]);
            getrandom::fill(&mut *arr).map_err(|e| format!("OS randomness unavailable: {e}"))?;
            fsx::write_private(path, &*arr)
                .map_err(|e| format!("couldn't write {}: {e}", path.display()))?;
            Ok(arr)
        }
        Err(e) => Err(format!("couldn't inspect {}: {e}", path.display())),
    }
}

/// Generates a fresh 32-byte OS-CSPRNG bearer token, encoded as base64url without padding.
fn fresh_api_token() -> Result<Zeroizing<String>, String> {
    let mut raw = Zeroizing::new([0u8; 32]);
    getrandom::fill(&mut *raw).map_err(|e| format!("OS randomness unavailable: {e}"))?;
    Ok(Zeroizing::new(URL_SAFE_NO_PAD.encode(*raw)))
}

/// Encodes a 1312-byte raw ML-DSA-44 verifying key into DER `SubjectPublicKeyInfo` (1334 bytes).
#[must_use]
pub fn encode_spki_der(raw_verifying_key: &[u8]) -> Vec<u8> {
    debug_assert_eq!(raw_verifying_key.len(), VERIFYING_KEY_LEN);
    let mut out = Vec::with_capacity(SPKI_DER_LEN);
    out.extend_from_slice(&ML_DSA_44_SPKI_PREFIX);
    out.extend_from_slice(raw_verifying_key);
    out
}

/// Decodes a DER `SubjectPublicKeyInfo` (base64url) back into an `MlDsa44` verifying key.
///
/// # Errors
/// If the input isn't valid base64url or doesn't carry the exact ML-DSA-44 SPKI prefix and length.
pub fn decode_spki_b64url(public_key_b64url: &str) -> Result<Box<VerifyingKey<MlDsa44>>, String> {
    let der = URL_SAFE_NO_PAD
        .decode(public_key_b64url)
        .map_err(|_| "invalid base64url public key".to_owned())?;
    if der.len() != SPKI_DER_LEN || !der.starts_with(&ML_DSA_44_SPKI_PREFIX) {
        return Err("not a valid ML-DSA-44 SPKI public key".to_owned());
    }
    let raw = &der[ML_DSA_44_SPKI_PREFIX.len()..];
    let enc = EncodedVerifyingKey::<MlDsa44>::try_from(raw)
        .map_err(|_| "invalid ML-DSA-44 public key length".to_owned())?;
    Ok(Box::new(VerifyingKey::<MlDsa44>::decode(&enc)))
}

/// Verifies a base64url ML-DSA-44 signature against a base64url SPKI public key and payload
/// (empty FIPS 204 context, matching `NodeCrypto.verify(null, proof, key, sig)`).
#[must_use]
pub fn verify_proof(public_key_b64url: &str, payload: &[u8], signature_b64url: &str) -> bool {
    let Ok(vk) = decode_spki_b64url(public_key_b64url) else {
        return false;
    };
    let Ok(sig_bytes) = URL_SAFE_NO_PAD.decode(signature_b64url) else {
        return false;
    };
    let Ok(sig) = Signature::<MlDsa44>::try_from(sig_bytes.as_slice()) else {
        return false;
    };
    vk.verify_with_context(payload, b"", &sig)
}

/// Exact fingerprint T3 Desktop computes in `FrontendServer.ts`:
/// `frontendFingerprint(sha256(publicKey_b64url).hex())` -> first 24 hex chars in 4-char groups.
#[must_use]
pub fn compute_fingerprint(public_key_b64url: &str) -> String {
    let hex = sha256_hex(public_key_b64url.as_bytes());
    let prefix = &hex[..24];
    let mut out = String::with_capacity(29);
    for (i, ch) in prefix.chars().enumerate() {
        if i > 0 && i % 4 == 0 {
            out.push(' ');
        }
        out.push(ch);
    }
    out
}

/// Exact canonical payload for `/@t3code/desktop-frontend` handshake (`devProxy.ts:frontendProof`).
///
/// In JavaScript, `JSON.stringify(["t3code-frontend-v1", challenge, instance, undefined, undefined, undefined, undefined])`
/// serializes `undefined` array elements as `null`.
#[must_use]
pub fn handshake_proof_payload(challenge: &str, instance: &str) -> Vec<u8> {
    serde_json::to_vec(&serde_json::json!([
        "t3code-frontend-v1",
        challenge,
        instance,
        serde_json::Value::Null,
        serde_json::Value::Null,
        serde_json::Value::Null,
        serde_json::Value::Null,
    ]))
    .unwrap_or_default()
}

/// Exact canonical payload for a signed proxied response (`devProxy.ts:frontendProof`).
#[must_use]
pub fn response_proof_payload(
    challenge: &str,
    instance: &str,
    url: &str,
    status: u16,
    content_type: &str,
    digest_hex: &str,
) -> Vec<u8> {
    serde_json::to_vec(&serde_json::json!([
        "t3code-frontend-v1",
        challenge,
        instance,
        url,
        status,
        content_type,
        digest_hex,
    ]))
    .unwrap_or_default()
}

/// Lowercase hex SHA-256 of `bytes`.
#[must_use]
pub fn sha256_hex(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    let digest = Sha256::digest(bytes);
    let mut out = String::with_capacity(64);
    for b in digest {
        let _ = write!(out, "{b:02x}");
    }
    out
}

/// Whether `challenge` matches T3 Code's 32 lowercase hex character challenge format.
#[must_use]
pub fn valid_challenge(challenge: &str) -> bool {
    challenge.len() == 32
        && challenge
            .bytes()
            .all(|b| b.is_ascii_digit() || matches!(b, b'a'..=b'f'))
}

/// Constant-time byte slice comparison for bearer tokens.
#[must_use]
pub fn same_secret(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::PermissionsExt as _;

    use super::*;

    #[test]
    fn keypair_persists_with_0600_and_stable_fingerprint() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("state").join("t3-overlay-key.bin");

        let first = OverlayIdentity::load_or_create(&path).unwrap();
        let mode = std::fs::metadata(&path).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);
        let dir_mode = std::fs::metadata(path.parent().unwrap())
            .unwrap()
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(dir_mode, 0o700);
        assert_eq!(std::fs::read(&path).unwrap().len(), SEED_LEN);

        // Reloading returns the exact same public key & fingerprint, but fresh instance & token.
        let second = OverlayIdentity::load_or_create(&path).unwrap();
        assert_eq!(first.public_key_b64url(), second.public_key_b64url());
        assert_eq!(first.fingerprint(), second.fingerprint());
        assert_ne!(first.instance(), second.instance());
        assert_ne!(first.api_token(), second.api_token());
        assert_eq!(first.fingerprint().len(), 29); // 24 hex + 5 spaces
        assert_eq!(first.fingerprint().split(' ').count(), 6);
    }

    #[test]
    fn spki_and_proof_signatures_verify_for_handshake_and_response() {
        let seed = Zeroizing::new([0x42u8; SEED_LEN]);
        let id = OverlayIdentity::from_seed(&seed).unwrap();

        let spki = URL_SAFE_NO_PAD.decode(id.public_key_b64url()).unwrap();
        assert_eq!(spki.len(), SPKI_DER_LEN);
        assert_eq!(&spki[..22], &ML_DSA_44_SPKI_PREFIX);

        let challenge = "0123456789abcdef0123456789abcdef";
        assert!(valid_challenge(challenge));
        assert!(!valid_challenge("0123456789ABCDEF0123456789ABCDEF"));
        assert!(!valid_challenge("short"));

        let hs_sig = id.sign_handshake(challenge).unwrap();
        let hs_payload = handshake_proof_payload(challenge, id.instance());
        assert_eq!(
            String::from_utf8(hs_payload.clone()).unwrap(),
            format!(
                "[\"t3code-frontend-v1\",\"{challenge}\",\"{}\",null,null,null,null]",
                id.instance()
            )
        );
        assert!(verify_proof(id.public_key_b64url(), &hs_payload, &hs_sig));
        assert!(!verify_proof(id.public_key_b64url(), b"tampered", &hs_sig));

        let body = b"<html><body>ok</body></html>";
        let resp_sig = id
            .sign_response(challenge, "/?a=1", 200, "text/html; charset=utf-8", body)
            .unwrap();
        let resp_payload = response_proof_payload(
            challenge,
            id.instance(),
            "/?a=1",
            200,
            "text/html; charset=utf-8",
            &sha256_hex(body),
        );
        assert!(verify_proof(
            id.public_key_b64url(),
            &resp_payload,
            &resp_sig
        ));
    }

    #[test]
    fn debug_redacts_secrets_and_token_comparison_is_exact() {
        let seed = Zeroizing::new([0x7fu8; SEED_LEN]);
        let id = OverlayIdentity::from_seed(&seed).unwrap();
        let dbg = format!("{id:?}");
        assert!(!dbg.contains(id.api_token()), "{dbg}");
        assert!(dbg.contains("<redacted>"), "{dbg}");
        assert!(id.verify_api_token(id.api_token()));
        assert!(!id.verify_api_token("wrong"));
    }

    #[test]
    fn signing_key_stays_heap_boxed_and_symlink_seed_is_refused() {
        assert!(
            std::mem::size_of::<SigningKey<MlDsa44>>() < 1024,
            "SigningKey<MlDsa44> grew on stack: {} bytes",
            std::mem::size_of::<SigningKey<MlDsa44>>()
        );

        let tmp = tempfile::tempdir().unwrap();
        let target = tmp.path().join("real-seed.bin");
        std::fs::write(&target, [0x11u8; SEED_LEN]).unwrap();
        let link = tmp.path().join("t3-overlay-key.bin");
        std::os::unix::fs::symlink(&target, &link).unwrap();

        let err = OverlayIdentity::load_or_create(&link).unwrap_err();
        assert!(err.contains("symlink"), "{err}");

        // Existing overly permissive regular file is tightened back to 0600 on load.
        let loose = tmp.path().join("loose-seed.bin");
        std::fs::write(&loose, [0x22u8; SEED_LEN]).unwrap();
        std::fs::set_permissions(&loose, std::fs::Permissions::from_mode(0o644)).unwrap();
        let _ = OverlayIdentity::load_or_create(&loose).unwrap();
        let mode = std::fs::metadata(&loose).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);
    }
}
