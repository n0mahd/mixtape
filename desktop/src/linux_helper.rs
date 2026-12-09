//! Tier C: Optional Linux Polkit + `pam_fprintd` root-isolated Touch ID helper protocol.
//!
//! When installed via `desktop/linux/install-passkey-helper.sh`, private keys live under
//! `/var/lib/mixtape-passkey/<uid>/passkeys.json` (`root:root 0600` in `0700` dir) —
//! completely unreadable by same-UID local coding agents. Every create or sign runs
//! `pkexec /usr/local/libexec/mixtape-passkey-helper` under the dedicated Polkit action
//! `dev.mxtp.passkey.sign` (`auth_self`, never cached), triggering native desktop Touch ID
//! (`pam_fprintd`) with password fallback.

use std::fmt;
use std::path::{Path, PathBuf};

use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{Signature, SigningKey};
use p256::pkcs8::{DecodePrivateKey as _, EncodePrivateKey as _};
use serde::{Deserialize, Serialize};
use zeroize::{Zeroize, ZeroizeOnDrop, Zeroizing};

use crate::passkey::{
    AssertionResponse, COSE_ALG_ES256, CreateOptions, CreateResponse, GetOptions, GetResponse,
    PasskeyError, b64url_decode, b64url_encode, build_assertion_payload, build_create_response,
    cose_key_from_signing_key, ensure_not_symlink, ensure_private_dir, generate_p256_signing_key,
    now_unix, open_private_file_read, random_credential_id, validate_challenge,
    validate_origin_and_rp, write_private_atomic,
};

/// Installed path of the privileged Linux helper binary (`root:root 0755`).
pub const HELPER_BIN_PATH: &str = "/usr/local/libexec/mixtape-passkey-helper";
/// Installed path of the dedicated Polkit policy (`dev.mxtp.passkey.sign`).
pub const HELPER_POLICY_PATH: &str = "/usr/share/polkit-1/actions/dev.mxtp.passkey.policy";
/// Root-only base directory for per-UID isolated vaults (`root:root 0700`).
pub const HELPER_VAULT_ROOT: &str = "/var/lib/mixtape-passkey";
/// Maximum JSON request bytes read from stdin by the helper.
pub const MAX_HELPER_REQUEST_BYTES: usize = 64 * 1024;

/// JSON request written to `mixtape-passkey-helper`'s stdin (never in argv).
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(tag = "op", rename_all = "kebab-case")]
pub enum HelperRequest {
    Create {
        origin: String,
        options: CreateOptions,
    },
    Get {
        origin: String,
        options: GetOptions,
    },
}

/// JSON response written to `mixtape-passkey-helper`'s stdout (NEVER holds private keys).
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(tag = "status", rename_all = "kebab-case")]
pub enum HelperResponse {
    Created {
        credential: CreateResponse,
    },
    Assertion {
        credential: GetResponse,
    },
    Error {
        error: String,
        code: String,
        #[serde(rename = "domName")]
        dom_name: String,
    },
}

/// Validates `PKEXEC_UID` strictly: must be a positive non-zero decimal `u32`.
///
/// # Errors
/// Returns an error if the value is missing, zero (root), non-numeric, or overflows `u32`.
pub fn parse_pkexec_uid(raw: &str) -> Result<u32, String> {
    if raw.is_empty() || !raw.bytes().all(|b| b.is_ascii_digit()) {
        return Err("PKEXEC_UID must be a decimal numeric UID.".to_owned());
    }
    let uid = raw
        .parse::<u32>()
        .map_err(|_| "PKEXEC_UID is out of range.".to_owned())?;
    if uid == 0 {
        return Err("Refusing to run passkey helper for UID 0.".to_owned());
    }
    Ok(uid)
}

/// Computes `<vault_root>/<uid>/passkeys.json` after validating `uid > 0`.
///
/// # Errors
/// Returns an error if `uid == 0`.
pub fn helper_vault_path(vault_root: &Path, uid: u32) -> Result<PathBuf, String> {
    if uid == 0 {
        return Err("Refusing to resolve vault path for UID 0.".to_owned());
    }
    Ok(vault_root.join(uid.to_string()).join("passkeys.json"))
}

#[derive(Clone, Zeroize, ZeroizeOnDrop)]
struct HelperSecretPkcs8 {
    der_b64: String,
}

impl fmt::Debug for HelperSecretPkcs8 {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("<redacted-helper-pkcs8>")
    }
}

impl Serialize for HelperSecretPkcs8 {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(&self.der_b64)
    }
}

impl<'de> Deserialize<'de> for HelperSecretPkcs8 {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let der_b64 = String::deserialize(deserializer)?;
        Ok(Self { der_b64 })
    }
}

#[derive(Clone, Serialize, Deserialize)]
struct HelperCredential {
    rp_id: String,
    credential_id: String,
    pkcs8_der: HelperSecretPkcs8,
    sign_count: u32,
    created_at: u64,
}

#[derive(Clone, Default, Serialize, Deserialize)]
struct HelperVaultFile {
    #[serde(default = "helper_vault_version")]
    version: u32,
    #[serde(default)]
    credentials: Vec<HelperCredential>,
}

const fn helper_vault_version() -> u32 {
    1
}

/// Executes one helper request against `vault_path` (`0600` file in `0700` dir, `O_NOFOLLOW`),
/// re-validating origin & RP-ID inside the helper boundary.
#[must_use]
pub fn process_request(vault_path: &Path, req: &HelperRequest) -> HelperResponse {
    match process_request_inner(vault_path, req) {
        Ok(resp) => resp,
        Err(err) => HelperResponse::Error {
            error: err.to_string(),
            code: err.code().to_owned(),
            dom_name: err.dom_name().to_owned(),
        },
    }
}

fn process_request_inner(
    vault_path: &Path,
    req: &HelperRequest,
) -> Result<HelperResponse, PasskeyError> {
    let dir = vault_path
        .parent()
        .ok_or_else(|| PasskeyError::Store("helper vault path has no parent".to_owned()))?;
    ensure_not_symlink(dir, "helper vault dir")?;

    let mut vault = match open_private_file_read(vault_path)? {
        Some(bytes) => serde_json::from_slice::<HelperVaultFile>(&bytes)
            .map_err(|e| PasskeyError::Store(format!("corrupt helper vault: {e}")))?,
        None => HelperVaultFile {
            version: helper_vault_version(),
            credentials: Vec::new(),
        },
    };

    match req {
        HelperRequest::Create { origin, options } => {
            handle_helper_create(vault_path, &mut vault, origin, options)
        }
        HelperRequest::Get { origin, options } => {
            handle_helper_get(vault_path, &mut vault, origin, options)
        }
    }
}

fn handle_helper_create(
    vault_path: &Path,
    vault: &mut HelperVaultFile,
    origin: &str,
    options: &CreateOptions,
) -> Result<HelperResponse, PasskeyError> {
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

    let excluded: Vec<Vec<u8>> = options
        .exclude_credentials
        .iter()
        .map(|c| b64url_decode(&c.id, "excludeCredentials.id"))
        .collect::<Result<_, _>>()?;
    if !excluded.is_empty()
        && vault.credentials.iter().any(|c| {
            c.rp_id == rp_id
                && b64url_decode(&c.credential_id, "credential_id")
                    .is_ok_and(|id| excluded.contains(&id))
        })
    {
        return Err(PasskeyError::InvalidState(
            "A desktop passkey for this hub is already enrolled.".to_owned(),
        ));
    }

    let signing_key = generate_p256_signing_key()?;
    let pkcs8_doc = signing_key
        .to_pkcs8_der()
        .map_err(|e| PasskeyError::Store(format!("failed to encode P-256 key: {e}")))?;
    let pkcs8_b64 = Zeroizing::new(b64url_encode(pkcs8_doc.as_bytes()));
    drop(pkcs8_doc);

    let cred_id = random_credential_id()?;
    let cred_id_b64 = b64url_encode(&cred_id);
    let cose_key = cose_key_from_signing_key(&signing_key)?;
    drop(signing_key);

    let response = build_create_response(
        &canonical_origin,
        &rp_id,
        &challenge_b64,
        &cred_id,
        &cose_key,
    )?;

    let mut next = vault.clone();
    next.credentials.push(HelperCredential {
        rp_id,
        credential_id: cred_id_b64,
        pkcs8_der: HelperSecretPkcs8 {
            der_b64: pkcs8_b64.to_string(),
        },
        sign_count: 0,
        created_at: now_unix(),
    });
    save_helper_vault(vault_path, &next)?;
    *vault = next;
    Ok(HelperResponse::Created {
        credential: response,
    })
}

fn handle_helper_get(
    vault_path: &Path,
    vault: &mut HelperVaultFile,
    origin: &str,
    options: &GetOptions,
) -> Result<HelperResponse, PasskeyError> {
    let (canonical_origin, rp_id) = validate_origin_and_rp(origin, options.rp_id.as_deref())?;
    let challenge_bytes = validate_challenge(&options.challenge)?;
    let challenge_b64 = b64url_encode(&challenge_bytes);

    let allowed: Vec<Vec<u8>> = options
        .allow_credentials
        .iter()
        .map(|c| b64url_decode(&c.id, "allowCredentials.id"))
        .collect::<Result<_, _>>()?;

    let idx = if allowed.is_empty() {
        vault.credentials.iter().rposition(|c| c.rp_id == rp_id)
    } else {
        vault.credentials.iter().position(|c| {
            c.rp_id == rp_id
                && b64url_decode(&c.credential_id, "credential_id")
                    .is_ok_and(|stored| allowed.contains(&stored))
        })
    }
    .ok_or(PasskeyError::NoLocalCredential)?;

    let next_count = vault.credentials[idx]
        .sign_count
        .checked_add(1)
        .ok_or_else(|| PasskeyError::Store("passkey sign counter overflow".to_owned()))?;

    let pkcs8_bytes = Zeroizing::new(b64url_decode(
        &vault.credentials[idx].pkcs8_der.der_b64,
        "pkcs8_der",
    )?);
    let signing_key = SigningKey::from_pkcs8_der(&pkcs8_bytes)
        .map_err(|e| PasskeyError::Store(format!("corrupt stored P-256 key: {e}")))?;
    drop(pkcs8_bytes);

    let parts = build_assertion_payload(&canonical_origin, &rp_id, &challenge_b64, next_count)?;
    let sig: Signature = signing_key.sign(&parts.signed_payload);
    let der_sig = sig.to_der();
    drop(signing_key);

    let target_cred_id = vault.credentials[idx].credential_id.clone();
    let mut next = vault.clone();
    next.credentials[idx].sign_count = next_count;
    save_helper_vault(vault_path, &next)?;
    *vault = next;

    Ok(HelperResponse::Assertion {
        credential: GetResponse {
            id: target_cred_id.clone(),
            raw_id: target_cred_id,
            kind: "public-key".to_owned(),
            response: AssertionResponse {
                authenticator_data: b64url_encode(&parts.auth_data),
                client_data_json: b64url_encode(&parts.client_data_json),
                signature: b64url_encode(der_sig.as_bytes()),
                user_handle: None,
            },
        },
    })
}

fn save_helper_vault(path: &Path, vault: &HelperVaultFile) -> Result<(), PasskeyError> {
    let dir = path
        .parent()
        .ok_or_else(|| PasskeyError::Store("helper vault path has no parent".to_owned()))?;
    ensure_private_dir(dir)?;
    ensure_not_symlink(path, "helper vault file")?;
    let bytes = Zeroizing::new(
        serde_json::to_vec_pretty(vault)
            .map_err(|e| PasskeyError::Store(format!("couldn't serialize helper vault: {e}")))?,
    );
    write_private_atomic(path, &bytes)
        .map_err(|e| PasskeyError::Store(format!("couldn't write helper vault: {e}")))
}

/// Checks whether the root-owned Linux Polkit passkey helper and its dedicated policy
/// are safely installed (root-owned, not symlinks, not group/world writable).
#[cfg(target_os = "linux")]
#[must_use]
pub fn is_helper_installed() -> bool {
    is_root_owned_file(Path::new(HELPER_BIN_PATH), true)
        && is_root_owned_file(Path::new(HELPER_POLICY_PATH), false)
        && find_pkexec().is_some()
}

#[cfg(target_os = "linux")]
fn is_root_owned_file(path: &Path, require_exec: bool) -> bool {
    use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
    let Ok(meta) = std::fs::symlink_metadata(path) else {
        return false;
    };
    if meta.file_type().is_symlink() || !meta.is_file() {
        return false;
    }
    if meta.uid() != 0 {
        return false;
    }
    let mode = meta.permissions().mode() & 0o777;
    if mode & 0o022 != 0 {
        return false;
    }
    !require_exec || (mode & 0o111 != 0)
}

#[cfg(target_os = "linux")]
fn find_pkexec() -> Option<PathBuf> {
    let usr = PathBuf::from("/usr/bin/pkexec");
    if usr.is_file() {
        return Some(usr);
    }
    crate::process::find_on_path("pkexec")
}

/// Invokes `pkexec /usr/local/libexec/mixtape-passkey-helper` for `create`.
///
/// # Errors
/// Fails closed if `pkexec` is dismissed, times out (60s), or the helper reports an error.
#[cfg(target_os = "linux")]
pub(crate) fn invoke_create(
    origin: &str,
    options: &CreateOptions,
) -> Result<CreateResponse, PasskeyError> {
    match invoke_pkexec(&HelperRequest::Create {
        origin: origin.to_owned(),
        options: options.clone(),
    })? {
        HelperResponse::Created { credential } => Ok(credential),
        HelperResponse::Error { error, code, .. } => Err(map_helper_error(&code, error)),
        HelperResponse::Assertion { .. } => Err(PasskeyError::Store(
            "unexpected helper response for create".to_owned(),
        )),
    }
}

/// Invokes `pkexec /usr/local/libexec/mixtape-passkey-helper` for `get`.
///
/// # Errors
/// Fails closed if `pkexec` is dismissed, times out (60s), or the helper reports an error.
#[cfg(target_os = "linux")]
pub(crate) fn invoke_get(origin: &str, options: &GetOptions) -> Result<GetResponse, PasskeyError> {
    match invoke_pkexec(&HelperRequest::Get {
        origin: origin.to_owned(),
        options: options.clone(),
    })? {
        HelperResponse::Assertion { credential } => Ok(credential),
        HelperResponse::Error { error, code, .. } => Err(map_helper_error(&code, error)),
        HelperResponse::Created { .. } => Err(PasskeyError::Store(
            "unexpected helper response for get".to_owned(),
        )),
    }
}

#[cfg(target_os = "linux")]
fn invoke_pkexec(req: &HelperRequest) -> Result<HelperResponse, PasskeyError> {
    use std::io::{Read as _, Write as _};
    use std::process::{Command, Stdio};
    use std::time::{Duration, Instant};

    const HELPER_TIMEOUT: Duration = Duration::from_secs(60);
    const MAX_OUT: u64 = 128 * 1024;

    if !is_helper_installed() {
        return Err(PasskeyError::NotAllowed(
            "Linux Polkit passkey helper is not safely installed.".to_owned(),
        ));
    }
    let pkexec = find_pkexec().ok_or_else(|| {
        PasskeyError::NotAllowed("pkexec is not available on this system.".to_owned())
    })?;
    let payload = serde_json::to_vec(req)
        .map_err(|e| PasskeyError::Store(format!("couldn't encode helper request: {e}")))?;

    let mut child = Command::new(&pkexec)
        .arg(HELPER_BIN_PATH)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| PasskeyError::NotAllowed(format!("Couldn't start pkexec: {e}")))?;

    if let Some(mut stdin) = child.stdin.take() {
        let _ = stdin.write_all(&payload);
    }

    let mut stdout = child.stdout.take();
    let mut stderr = child.stderr.take();
    let out_handle = std::thread::spawn(move || {
        let mut buf = Vec::new();
        if let Some(ref mut pipe) = stdout {
            let _ = pipe.take(MAX_OUT).read_to_end(&mut buf);
        }
        buf
    });
    let err_handle = std::thread::spawn(move || {
        let mut buf = Vec::new();
        if let Some(ref mut pipe) = stderr {
            let _ = pipe.take(MAX_OUT).read_to_end(&mut buf);
        }
        buf
    });

    let started = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(s)) => break Some(s),
            Ok(None) if started.elapsed() > HELPER_TIMEOUT => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(50)),
            Err(_) => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
        }
    };

    let out_bytes = out_handle.join().unwrap_or_default();
    let _err_bytes = err_handle.join().unwrap_or_default();

    let Some(status) = status else {
        return Err(PasskeyError::NotAllowed(
            "Passkey verification timed out.".to_owned(),
        ));
    };
    if !status.success() {
        return Err(PasskeyError::NotAllowed(
            "Passkey verification was cancelled or denied.".to_owned(),
        ));
    }

    serde_json::from_slice::<HelperResponse>(&out_bytes)
        .map_err(|e| PasskeyError::Store(format!("invalid helper response: {e}")))
}

#[cfg(target_os = "linux")]
fn map_helper_error(code: &str, error: String) -> PasskeyError {
    match code {
        "security_error" => PasskeyError::Security(error),
        "invalid_input" => PasskeyError::InvalidInput(error),
        "not_supported" => PasskeyError::NotSupported(error),
        "invalid_state" => PasskeyError::InvalidState(error),
        "no_local_credential" => PasskeyError::NoLocalCredential,
        "not_allowed" => PasskeyError::NotAllowed(error),
        _ => PasskeyError::Store(error),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_pkexec_uid_rejects_zero_non_numeric_and_traversal() {
        assert_eq!(parse_pkexec_uid("1000"), Ok(1000));
        assert_eq!(parse_pkexec_uid("65534"), Ok(65534));
        for bad in ["", "0", "-1", "1000/..", " 1000", "root", "99999999999999"] {
            assert!(parse_pkexec_uid(bad).is_err(), "accepted {bad:?}");
        }
    }
}
