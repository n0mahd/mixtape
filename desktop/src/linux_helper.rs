//! Tier C: Optional Linux Polkit + `pam_fprintd` root-isolated Touch ID helper protocol.
//!
//! When installed via `desktop/linux/install-passkey-helper.sh`, private keys live under
//! `/var/lib/mixtape-passkey/<uid>/passkeys.json` (`root:root 0600` in `0700` dir) —
//! completely unreadable by same-UID local coding agents. Every create or sign runs
//! `pkexec /usr/local/libexec/mixtape-passkey-helper` under the dedicated Polkit action
//! `dev.mxtp.passkey.sign` (`auth_self`, never cached), triggering native desktop Touch ID
//! (`pam_fprintd`) with password fallback.

use std::fmt;
use std::fs;
use std::path::{Path, PathBuf};

use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{Signature, SigningKey};
use p256::pkcs8::{DecodePrivateKey as _, EncodePrivateKey as _};
use serde::{Deserialize, Serialize};
use zeroize::{Zeroize, ZeroizeOnDrop, Zeroizing};

use crate::passkey::{
    AssertionResponse, COSE_ALG_ES256, CreateOptions, CreateResponse, GetOptions, GetResponse,
    PasskeyError, b64url_decode, b64url_encode, build_assertion_payload, build_create_response,
    cose_key_from_signing_key, ensure_not_symlink, generate_p256_signing_key, now_unix,
    open_private_file_read_checked, random_credential_id, validate_challenge,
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
/// Fixed absolute-path allowlist for `pkexec` (never searched via `$PATH`).
#[cfg(target_os = "linux")]
const PKEXEC_ALLOWLIST: &[&str] = &["/usr/bin/pkexec", "/bin/pkexec", "/run/wrappers/bin/pkexec"];
/// Hardcoded atomic root installer run via `pkexec /bin/sh -c <script> _ <bin> <policy>`.
/// Never executes any user-writable `.sh` file from disk as root.
#[cfg(target_os = "linux")]
const INSTALL_HELPER_SH: &str = r#"set -eu
BIN_SRC="$1"
POLICY_SRC="$2"
BIN_DIR="/usr/local/libexec"
POLICY_DIR="/usr/share/polkit-1/actions"
BIN_DST="$BIN_DIR/mixtape-passkey-helper"
POLICY_DST="$POLICY_DIR/dev.mxtp.passkey.policy"
VAULT_ROOT="/var/lib/mixtape-passkey"
[ -f "$BIN_SRC" ] && [ ! -L "$BIN_SRC" ]
[ -f "$POLICY_SRC" ] && [ ! -L "$POLICY_SRC" ]
for p in "$BIN_DIR" "$POLICY_DIR" "$VAULT_ROOT" "$BIN_DST" "$POLICY_DST"; do
  [ ! -L "$p" ]
done
install -d -o root -g root -m 0755 "$BIN_DIR"
install -d -o root -g root -m 0755 "$POLICY_DIR"
if [ -e "$VAULT_ROOT" ] && [ ! -d "$VAULT_ROOT" ]; then
  exit 1
fi
install -d -o root -g root -m 0700 "$VAULT_ROOT"
chown root:root "$VAULT_ROOT"
chmod 0700 "$VAULT_ROOT"
BIN_TMP="$(mktemp "$BIN_DIR/.mixtape-passkey-helper.tmp.XXXXXX")"
POLICY_TMP="$(mktemp "$POLICY_DIR/.dev.mxtp.passkey.policy.tmp.XXXXXX")"
cleanup() { rm -f "$BIN_TMP" "$POLICY_TMP"; }
trap cleanup EXIT INT TERM
cp -- "$BIN_SRC" "$BIN_TMP"
chown root:root "$BIN_TMP"
chmod 0755 "$BIN_TMP"
cp -- "$POLICY_SRC" "$POLICY_TMP"
chown root:root "$POLICY_TMP"
chmod 0644 "$POLICY_TMP"
mv -f "$BIN_TMP" "$BIN_DST"
mv -f "$POLICY_TMP" "$POLICY_DST"
trap - EXIT INT TERM
"#;

/// Validated staged Linux Polkit helper assets ready for 1-click GUI installation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct StagedHelperAssets {
    pub helper_bin: PathBuf,
    pub policy_file: PathBuf,
}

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

/// Serializes `req` to JSON and enforces `<= MAX_HELPER_REQUEST_BYTES` BEFORE spawning
/// `pkexec` so oversized requests fail closed without popping a Polkit dialog.
///
/// # Errors
/// Returns [`PasskeyError::InvalidInput`] if the encoded request exceeds 64 KiB.
pub fn encode_helper_request(req: &HelperRequest) -> Result<Vec<u8>, PasskeyError> {
    let payload = serde_json::to_vec(req)
        .map_err(|e| PasskeyError::Store(format!("couldn't encode helper request: {e}")))?;
    if payload.len() > MAX_HELPER_REQUEST_BYTES {
        return Err(PasskeyError::InvalidInput(
            "Passkey request exceeds 64 KiB limit.".to_owned(),
        ));
    }
    Ok(payload)
}

/// Validates the pre-existing `vault_root` directory and prepares `<vault_root>/<uid>`
/// without ever calling recursive directory creation on `vault_root`:
///
/// - `vault_root` must already exist, not be a symlink, be a directory, have owner
///   `(expected_uid, expected_gid)`, and have exact mode `0700`.
/// - `<vault_root>/<uid>`, if present, must not be a symlink, be a directory, have owner
///   `(expected_uid, expected_gid)`, and have `(mode & 0o077) == 0`; if absent, ONLY that
///   single directory is created with mode `0700` (non-recursive).
///
/// # Errors
/// Returns [`PasskeyError::Store`] if any ownership, mode, or symlink invariant fails.
#[cfg(unix)]
pub fn validate_and_prepare_helper_vault(
    vault_root: &Path,
    uid: u32,
    expected_owner: (u32, u32),
) -> Result<PathBuf, PasskeyError> {
    use std::os::unix::fs::{DirBuilderExt as _, MetadataExt as _, PermissionsExt as _};

    if uid == 0 {
        return Err(PasskeyError::Store(
            "Refusing to prepare helper vault for UID 0.".to_owned(),
        ));
    }
    let (owner_user, owner_group) = expected_owner;

    // 1. vault_root must ALREADY exist with exact mode 0700 and expected owner (never mkdir -p).
    let root_meta = fs::symlink_metadata(vault_root).map_err(|e| {
        PasskeyError::Store(format!(
            "helper vault root {} is missing or unreadable: {e}",
            vault_root.display()
        ))
    })?;
    if root_meta.file_type().is_symlink() || !root_meta.is_dir() {
        return Err(PasskeyError::Store(format!(
            "refusing non-directory or symlink helper vault root: {}",
            vault_root.display()
        )));
    }
    if root_meta.uid() != owner_user || root_meta.gid() != owner_group {
        return Err(PasskeyError::Store(format!(
            "refusing helper vault root with unexpected owner {}:{} (expected {owner_user}:{owner_group})",
            root_meta.uid(),
            root_meta.gid()
        )));
    }
    let root_mode = root_meta.permissions().mode() & 0o777;
    if root_mode != 0o700 {
        return Err(PasskeyError::Store(format!(
            "refusing helper vault root with mode {root_mode:04o} (expected 0700)"
        )));
    }

    // 2. <vault_root>/<uid>: verify if present, or create ONLY this single directory (non-recursive).
    let user_dir = vault_root.join(uid.to_string());
    match fs::symlink_metadata(&user_dir) {
        Ok(meta) => {
            if meta.file_type().is_symlink() || !meta.is_dir() {
                return Err(PasskeyError::Store(format!(
                    "refusing non-directory or symlink helper user dir: {}",
                    user_dir.display()
                )));
            }
            if meta.uid() != owner_user || meta.gid() != owner_group {
                return Err(PasskeyError::Store(format!(
                    "refusing helper user dir with unexpected owner {}:{} (expected {owner_user}:{owner_group})",
                    meta.uid(),
                    meta.gid()
                )));
            }
            let mode = meta.permissions().mode() & 0o777;
            if mode & 0o077 != 0 {
                return Err(PasskeyError::Store(format!(
                    "refusing helper user dir with overly permissive mode {mode:04o}"
                )));
            }
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            fs::DirBuilder::new()
                .mode(0o700)
                .create(&user_dir)
                .map_err(|err| {
                    PasskeyError::Store(format!("couldn't create helper user dir: {err}"))
                })?;
            let meta = fs::symlink_metadata(&user_dir).map_err(|err| {
                PasskeyError::Store(format!("couldn't verify created helper user dir: {err}"))
            })?;
            if meta.file_type().is_symlink()
                || !meta.is_dir()
                || meta.uid() != owner_user
                || meta.gid() != owner_group
            {
                return Err(PasskeyError::Store(
                    "created helper user dir failed ownership verification".to_owned(),
                ));
            }
            fs::set_permissions(&user_dir, fs::Permissions::from_mode(0o700)).map_err(|err| {
                PasskeyError::Store(format!("couldn't chmod helper user dir: {err}"))
            })?;
        }
        Err(e) => {
            return Err(PasskeyError::Store(format!(
                "couldn't inspect helper user dir: {e}"
            )));
        }
    }

    Ok(user_dir.join("passkeys.json"))
}

/// Verifies `path` and EVERY ancestor directory up to `/` are owned by `expected_uid`,
/// not group- or world-writable (`mode & 0o022 == 0`), with no non-`expected_uid` symlinks.
///
/// When `allow_owned_symlink_leaf` is `false`, `path` itself must be a regular file (never
/// a symlink). When `true` (e.g. `/bin/pkexec`), a symlink owned by `expected_uid` is
/// allowed only if its canonical target and all of that target's ancestors also pass.
#[cfg(unix)]
#[must_use]
pub fn verify_owned_path_and_ancestors(
    path: &Path,
    expected_uid: u32,
    require_exec: bool,
    allow_owned_symlink_leaf: bool,
) -> bool {
    verify_owned_path_depth(
        path,
        expected_uid,
        require_exec,
        allow_owned_symlink_leaf,
        0,
    )
}

#[cfg(unix)]
fn verify_owned_path_depth(
    path: &Path,
    expected_uid: u32,
    require_exec: bool,
    allow_owned_symlink_leaf: bool,
    depth: u8,
) -> bool {
    use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};

    if depth > 4 || !path.is_absolute() {
        return false;
    }

    // Check every ancestor directory up to `/`.
    for ancestor in path.ancestors().skip(1) {
        let Ok(sym_meta) = fs::symlink_metadata(ancestor) else {
            return false;
        };
        if sym_meta.uid() != expected_uid {
            return false;
        }
        if sym_meta.file_type().is_symlink() {
            // Only allow a symlink owned by `expected_uid` (e.g. root-owned `/bin -> usr/bin`)
            // and verify its resolved target is a safe directory owned by `expected_uid`.
            let Ok(target_meta) = fs::metadata(ancestor) else {
                return false;
            };
            if !target_meta.is_dir()
                || target_meta.uid() != expected_uid
                || (target_meta.permissions().mode() & 0o022 != 0)
            {
                return false;
            }
        } else if !sym_meta.is_dir() || (sym_meta.permissions().mode() & 0o022 != 0) {
            return false;
        }
    }

    let Ok(leaf_meta) = fs::symlink_metadata(path) else {
        return false;
    };
    if leaf_meta.uid() != expected_uid {
        return false;
    }
    if leaf_meta.file_type().is_symlink() {
        if !allow_owned_symlink_leaf {
            return false;
        }
        let Ok(canonical) = fs::canonicalize(path) else {
            return false;
        };
        return verify_owned_path_depth(&canonical, expected_uid, require_exec, false, depth + 1);
    }
    if !leaf_meta.is_file() {
        return false;
    }
    let mode = leaf_meta.permissions().mode() & 0o777;
    if mode & 0o022 != 0 {
        return false;
    }
    !require_exec || (mode & 0o111 != 0)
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

/// Privileged helper entry point: validates `vault_root` ownership/mode (`0700`), prepares
/// `<vault_root>/<uid>` non-recursively, validates `passkeys.json` ownership/mode/size,
/// and executes `req`.
#[cfg(unix)]
#[must_use]
pub fn process_request_owned(
    vault_root: &Path,
    uid: u32,
    expected_owner: (u32, u32),
    req: &HelperRequest,
) -> HelperResponse {
    match (|| {
        let vault_path = validate_and_prepare_helper_vault(vault_root, uid, expected_owner)?;
        process_request_inner(&vault_path, Some(expected_owner), req)
    })() {
        Ok(resp) => resp,
        Err(err) => HelperResponse::Error {
            error: err.to_string(),
            code: err.code().to_owned(),
            dom_name: err.dom_name().to_owned(),
        },
    }
}

/// Executes one helper request against an explicit `vault_path` (`0600` file in existing
/// `0700` dir, `O_NOFOLLOW`), re-validating origin & RP-ID inside the helper boundary.
#[must_use]
pub fn process_request(vault_path: &Path, req: &HelperRequest) -> HelperResponse {
    match process_request_inner(vault_path, None, req) {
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
    expected_owner: Option<(u32, u32)>,
    req: &HelperRequest,
) -> Result<HelperResponse, PasskeyError> {
    let dir = vault_path
        .parent()
        .ok_or_else(|| PasskeyError::Store("helper vault path has no parent".to_owned()))?;
    ensure_not_symlink(dir, "helper vault dir")?;

    let mut vault = match open_private_file_read_checked(vault_path, expected_owner)? {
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
    ensure_not_symlink(dir, "helper vault dir")?;
    if !fs::symlink_metadata(dir).is_ok_and(|m| m.is_dir()) {
        return Err(PasskeyError::Store(format!(
            "helper vault dir does not exist: {}",
            dir.display()
        )));
    }
    ensure_not_symlink(path, "helper vault file")?;
    let bytes = Zeroizing::new(
        serde_json::to_vec_pretty(vault)
            .map_err(|e| PasskeyError::Store(format!("couldn't serialize helper vault: {e}")))?,
    );
    write_private_atomic(path, &bytes)
        .map_err(|e| PasskeyError::Store(format!("couldn't write helper vault: {e}")))
}

/// Checks whether the root-owned Linux Polkit passkey helper, its dedicated policy, and
/// an allowlisted `pkexec` binary are safely installed (root-owned, safe ancestors up to
/// `/`, not group/world writable). Always `false` on non-Linux targets.
#[must_use]
pub fn is_helper_installed() -> bool {
    #[cfg(target_os = "linux")]
    {
        verify_owned_path_and_ancestors(Path::new(HELPER_BIN_PATH), 0, true, false)
            && verify_owned_path_and_ancestors(Path::new(HELPER_POLICY_PATH), 0, false, false)
            && find_pkexec().is_some()
    }
    #[cfg(not(target_os = "linux"))]
    {
        false
    }
}

/// Validates a staged installer asset (helper binary or Polkit policy):
/// - must be an absolute path
/// - immediate parent must be a non-symlink directory owned by `current_uid` or root (`0`),
///   not group- or world-writable (`mode & 0o022 == 0`)
/// - file itself must be a regular non-symlink file (re-checked via `O_NOFOLLOW` open) owned
///   by `current_uid` or root (`0`), non-empty, not group/world writable, and executable when
///   `require_exec` is `true`.
#[cfg(unix)]
#[must_use]
pub fn validate_staged_file(path: &Path, current_uid: u32, require_exec: bool) -> bool {
    use std::os::unix::fs::{MetadataExt as _, OpenOptionsExt as _, PermissionsExt as _};

    if !path.is_absolute() {
        return false;
    }
    let Some(parent) = path.parent() else {
        return false;
    };
    let Ok(parent_meta) = fs::symlink_metadata(parent) else {
        return false;
    };
    if parent_meta.file_type().is_symlink()
        || !parent_meta.is_dir()
        || (parent_meta.uid() != current_uid && parent_meta.uid() != 0)
        || (parent_meta.permissions().mode() & 0o022 != 0)
    {
        return false;
    }

    let Ok(sym_meta) = fs::symlink_metadata(path) else {
        return false;
    };
    if sym_meta.file_type().is_symlink() || !sym_meta.is_file() {
        return false;
    }

    let Ok(file) = fs::OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW)
        .open(path)
    else {
        return false;
    };
    let Ok(meta) = file.metadata() else {
        return false;
    };
    if !meta.is_file() || meta.len() == 0 {
        return false;
    }
    if meta.uid() != current_uid && meta.uid() != 0 {
        return false;
    }
    let mode = meta.permissions().mode() & 0o777;
    if mode & 0o022 != 0 {
        return false;
    }
    !require_exec || (mode & 0o111 != 0)
}

/// Locates staged `mixtape-passkey-helper` and `dev.mxtp.passkey.policy` files under
/// `exe_dir` first, then `<home>/.local/lib/mixtape/passkey-helper/`, enforcing strict
/// `O_NOFOLLOW` / ownership / non-writable checks on both files.
#[cfg(unix)]
#[must_use]
pub fn find_staged_helper_assets_in(
    exe_dir: Option<&Path>,
    home: Option<&Path>,
    current_uid: u32,
) -> Option<StagedHelperAssets> {
    let user_stage = home.map(|h| h.join(".local/lib/mixtape/passkey-helper"));

    let mut bin_candidates = Vec::new();
    if let Some(dir) = exe_dir {
        bin_candidates.push(dir.join("mixtape-passkey-helper"));
    }
    if let Some(ref dir) = user_stage {
        bin_candidates.push(dir.join("mixtape-passkey-helper"));
    }
    let helper_bin = bin_candidates
        .into_iter()
        .find(|p| validate_staged_file(p, current_uid, true))?;

    let mut policy_candidates = Vec::new();
    if let Some(dir) = exe_dir {
        policy_candidates.push(dir.join("dev.mxtp.passkey.policy"));
        policy_candidates.push(dir.join("linux/dev.mxtp.passkey.policy"));
    }
    if let Some(ref dir) = user_stage {
        policy_candidates.push(dir.join("dev.mxtp.passkey.policy"));
    }
    let policy_file = policy_candidates
        .into_iter()
        .find(|p| validate_staged_file(p, current_uid, false))?;

    Some(StagedHelperAssets {
        helper_bin,
        policy_file,
    })
}

/// Returns the current process's effective UID on Linux without `unsafe`.
#[cfg(target_os = "linux")]
fn current_process_uid() -> Option<u32> {
    use std::os::unix::fs::MetadataExt as _;
    fs::metadata("/proc/self").ok().map(|m| m.uid())
}

/// Locates validated staged helper assets for the running `mixtape-desktop` process.
#[cfg(target_os = "linux")]
#[must_use]
pub fn find_staged_helper_assets() -> Option<StagedHelperAssets> {
    let uid = current_process_uid()?;
    let exe_dir = std::env::current_exe()
        .ok()
        .and_then(|p| p.parent().map(Path::to_path_buf));
    let home = std::env::var_os("HOME")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute());
    find_staged_helper_assets_in(exe_dir.as_deref(), home.as_deref(), uid)
}

/// Whether 1-click GUI installation of the Linux Polkit passkey helper is available right
/// now (Linux only, not yet installed, allowlisted `pkexec` present, and staged helper +
/// policy files validated).
#[must_use]
pub fn can_install_linux_helper() -> bool {
    #[cfg(target_os = "linux")]
    {
        !is_helper_installed()
            && find_pkexec().is_some()
            && verify_owned_path_and_ancestors(Path::new("/bin/sh"), 0, true, true)
            && find_staged_helper_assets().is_some()
    }
    #[cfg(not(target_os = "linux"))]
    {
        false
    }
}

/// Installs the Linux Polkit passkey helper via the native desktop `pkexec` prompt using a
/// hardcoded literal atomic shell recipe (never executing a user-writable `.sh` file as
/// root). Takes zero untrusted path or command inputs from callers.
///
/// # Errors
/// Fails closed if `pkexec`, `/bin/sh`, or validated staged assets are missing, if the user
/// cancels the Polkit prompt, if installation times out, or if post-install verification
/// fails.
#[cfg(target_os = "linux")]
pub fn install_helper_via_pkexec() -> Result<(), PasskeyError> {
    use std::io::Read as _;
    use std::process::{Command, Stdio};
    use std::time::{Duration, Instant};

    const INSTALL_TIMEOUT: Duration = Duration::from_secs(120);
    const MAX_OUT: u64 = 64 * 1024;

    if is_helper_installed() {
        return Ok(());
    }
    let pkexec = find_pkexec().ok_or_else(|| {
        PasskeyError::NotAllowed("Polkit (pkexec) is not available on this machine.".to_owned())
    })?;
    if !verify_owned_path_and_ancestors(Path::new("/bin/sh"), 0, true, true) {
        return Err(PasskeyError::Store(
            "System /bin/sh failed ownership verification.".to_owned(),
        ));
    }
    let assets = find_staged_helper_assets().ok_or_else(|| {
        PasskeyError::Store(
            "Staged Linux Fingerprint helper files were not found next to Mixtape Desktop or in ~/.local/lib/mixtape/passkey-helper/."
                .to_owned(),
        )
    })?;

    let mut child = Command::new(&pkexec)
        .arg("/bin/sh")
        .arg("-c")
        .arg(INSTALL_HELPER_SH)
        .arg("_")
        .arg(&assets.helper_bin)
        .arg(&assets.policy_file)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| PasskeyError::NotAllowed(format!("Couldn't start Polkit prompt: {e}")))?;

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
            Ok(None) if started.elapsed() > INSTALL_TIMEOUT => {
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

    let _ = out_handle.join();
    let _ = err_handle.join();

    let Some(status) = status else {
        return Err(PasskeyError::NotAllowed(
            "Fingerprint setup timed out.".to_owned(),
        ));
    };
    if !status.success() {
        return match status.code() {
            Some(126 | 127) => Err(PasskeyError::NotAllowed(
                "Fingerprint setup was cancelled.".to_owned(),
            )),
            _ => Err(PasskeyError::NotAllowed(
                "Couldn't enable Fingerprint unlock.".to_owned(),
            )),
        };
    }
    if !is_helper_installed() {
        return Err(PasskeyError::Store(
            "Fingerprint helper installed, but verification failed.".to_owned(),
        ));
    }
    Ok(())
}

/// Non-Linux stub returning [`PasskeyError::NotSupported`].
///
/// # Errors
/// Always returns [`PasskeyError::NotSupported`] on non-Linux targets.
#[cfg(not(target_os = "linux"))]
pub fn install_helper_via_pkexec() -> Result<(), PasskeyError> {
    Err(PasskeyError::NotSupported(
        "The Linux Polkit helper is only available on Linux.".to_owned(),
    ))
}

/// Resolves `pkexec` strictly from the fixed absolute allowlist (never `$PATH`).
#[cfg(target_os = "linux")]
fn find_pkexec() -> Option<PathBuf> {
    PKEXEC_ALLOWLIST
        .iter()
        .map(PathBuf::from)
        .find(|p| verify_owned_path_and_ancestors(p, 0, true, true))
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

    // Validate request size BEFORE spawning pkexec so oversized payloads never pop Polkit UI.
    let payload = encode_helper_request(req)?;

    if !is_helper_installed() {
        return Err(PasskeyError::NotAllowed(
            "Linux Polkit passkey helper is not safely installed.".to_owned(),
        ));
    }
    let pkexec = find_pkexec().ok_or_else(|| {
        PasskeyError::NotAllowed("pkexec is not available on this system.".to_owned())
    })?;

    let mut child = Command::new(&pkexec)
        .arg(HELPER_BIN_PATH)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| PasskeyError::NotAllowed(format!("Couldn't start pkexec: {e}")))?;

    // Write stdin on a background thread and drop immediately so we always enter the
    // 60s timeout/kill/reap loop regardless of pipe buffer size or Polkit dialog pause.
    let mut stdin_pipe = child.stdin.take();
    let in_handle = std::thread::spawn(move || {
        if let Some(ref mut pipe) = stdin_pipe {
            let _ = pipe.write_all(&payload);
            let _ = pipe.flush();
        }
        drop(stdin_pipe);
    });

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

    let _ = in_handle.join();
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

    #[test]
    fn encode_helper_request_rejects_oversized_payload_before_pkexec() {
        let oversized = HelperRequest::Get {
            origin: "https://hub.example.ts.net:7443".to_owned(),
            options: GetOptions {
                challenge: "a".repeat(MAX_HELPER_REQUEST_BYTES + 128),
                rp_id: Some("hub.example.ts.net".to_owned()),
                allow_credentials: Vec::new(),
                user_verification: Some("required".to_owned()),
                timeout: None,
            },
        };
        let err = encode_helper_request(&oversized).unwrap_err();
        assert!(matches!(err, PasskeyError::InvalidInput(_)), "{err:?}");
    }

    #[cfg(unix)]
    #[test]
    fn validate_and_prepare_helper_vault_enforces_root_dir_mode_owner_and_no_symlink() {
        use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _, symlink};

        let tmp = tempfile::tempdir().unwrap();
        let meta = fs::metadata(tmp.path()).unwrap();
        let owner = (meta.uid(), meta.gid());

        // Missing vault_root is refused (never created recursively at runtime).
        let missing = tmp.path().join("does-not-exist");
        assert!(validate_and_prepare_helper_vault(&missing, 1000, owner).is_err());
        assert!(!missing.exists());

        // Existing vault_root with mode 0755 is refused (must be exact 0700).
        let root = tmp.path().join("vault-root");
        fs::create_dir(&root).unwrap();
        fs::set_permissions(&root, fs::Permissions::from_mode(0o755)).unwrap();
        assert!(validate_and_prepare_helper_vault(&root, 1000, owner).is_err());

        // Symlink vault_root is refused.
        let link_root = tmp.path().join("vault-root-link");
        symlink(&root, &link_root).unwrap();
        assert!(validate_and_prepare_helper_vault(&link_root, 1000, owner).is_err());

        // Exact 0700 + matching owner creates ONLY `<root>/1000` with mode 0700.
        fs::set_permissions(&root, fs::Permissions::from_mode(0o700)).unwrap();
        let vault_path = validate_and_prepare_helper_vault(&root, 1000, owner).unwrap();
        assert_eq!(vault_path, root.join("1000/passkeys.json"));
        assert_eq!(
            fs::metadata(root.join("1000"))
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o700
        );

        // Wrong expected owner is refused.
        let wrong_owner = (owner.0.wrapping_add(1), owner.1);
        assert!(validate_and_prepare_helper_vault(&root, 1000, wrong_owner).is_err());

        // Overly permissive `<root>/1000` (0755) is refused.
        fs::set_permissions(root.join("1000"), fs::Permissions::from_mode(0o755)).unwrap();
        assert!(validate_and_prepare_helper_vault(&root, 1000, owner).is_err());

        // Symlink `<root>/1001` is refused.
        symlink(root.join("1000"), root.join("1001")).unwrap();
        assert!(validate_and_prepare_helper_vault(&root, 1001, owner).is_err());
    }

    #[cfg(unix)]
    #[test]
    fn verify_owned_path_and_ancestors_rejects_writable_ancestor_and_untrusted_symlinks() {
        use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _, symlink};

        // Real root-owned system binary `/bin/sh` or `/usr/bin/env` should pass when present,
        // while a file inside a temp dir (not owned by root) MUST fail uid=0 check.
        let tmp = tempfile::tempdir().unwrap();
        let sub = tmp.path().join("sub");
        fs::create_dir(&sub).unwrap();
        let file = sub.join("helper");
        fs::write(&file, b"x").unwrap();
        fs::set_permissions(&file, fs::Permissions::from_mode(0o755)).unwrap();

        let my_uid = fs::metadata(&file).unwrap().uid();
        if my_uid != 0 {
            assert!(!verify_owned_path_and_ancestors(&file, 0, true, false));
        }

        // Group-writable leaf is always rejected even for its own owner.
        fs::set_permissions(&file, fs::Permissions::from_mode(0o775)).unwrap();
        assert!(!verify_owned_path_and_ancestors(&file, my_uid, true, false));

        // Symlink leaf refused when allow_owned_symlink_leaf=false.
        fs::set_permissions(&file, fs::Permissions::from_mode(0o755)).unwrap();
        let link = sub.join("helper-link");
        symlink(&file, &link).unwrap();
        assert!(!verify_owned_path_and_ancestors(&link, my_uid, true, false));

        // World-writable ancestor directory rejected.
        fs::set_permissions(&sub, fs::Permissions::from_mode(0o777)).unwrap();
        assert!(!verify_owned_path_and_ancestors(&file, my_uid, true, false));
    }

    #[cfg(unix)]
    #[test]
    fn find_staged_helper_assets_prefers_exe_dir_then_user_dir_and_rejects_symlinks() {
        use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _, symlink};

        let tmp = tempfile::tempdir().unwrap();
        let exe_dir = tmp.path().join("bin");
        let home_dir = tmp.path().join("home");
        let user_stage = home_dir.join(".local/lib/mixtape/passkey-helper");
        fs::create_dir_all(&exe_dir).unwrap();
        fs::create_dir_all(&user_stage).unwrap();
        fs::set_permissions(&exe_dir, fs::Permissions::from_mode(0o755)).unwrap();
        fs::set_permissions(&user_stage, fs::Permissions::from_mode(0o755)).unwrap();
        let my_uid = fs::metadata(&exe_dir).unwrap().uid();

        // Empty dirs -> None.
        assert!(find_staged_helper_assets_in(Some(&exe_dir), Some(&home_dir), my_uid).is_none());

        // Populate ~/.local/lib/mixtape/passkey-helper/.
        let user_bin = user_stage.join("mixtape-passkey-helper");
        let user_pol = user_stage.join("dev.mxtp.passkey.policy");
        fs::write(&user_bin, b"elf-user").unwrap();
        fs::set_permissions(&user_bin, fs::Permissions::from_mode(0o755)).unwrap();
        fs::write(&user_pol, b"<policyconfig/>").unwrap();
        fs::set_permissions(&user_pol, fs::Permissions::from_mode(0o644)).unwrap();

        let found = find_staged_helper_assets_in(Some(&exe_dir), Some(&home_dir), my_uid).unwrap();
        assert_eq!(found.helper_bin, user_bin);
        assert_eq!(found.policy_file, user_pol);

        // Wrong owner UID rejected (unless running as root).
        let fake_uid = my_uid.wrapping_add(1).max(1);
        if my_uid != 0 {
            assert!(
                find_staged_helper_assets_in(Some(&exe_dir), Some(&home_dir), fake_uid).is_none()
            );
        }

        // Populate sibling exe_dir -> preferred over user_stage.
        let exe_bin = exe_dir.join("mixtape-passkey-helper");
        let exe_pol = exe_dir.join("dev.mxtp.passkey.policy");
        fs::write(&exe_bin, b"elf-exe").unwrap();
        fs::set_permissions(&exe_bin, fs::Permissions::from_mode(0o755)).unwrap();
        fs::write(&exe_pol, b"<policyconfig/>").unwrap();
        fs::set_permissions(&exe_pol, fs::Permissions::from_mode(0o644)).unwrap();

        let found = find_staged_helper_assets_in(Some(&exe_dir), Some(&home_dir), my_uid).unwrap();
        assert_eq!(found.helper_bin, exe_bin);
        assert_eq!(found.policy_file, exe_pol);

        // Symlink helper binary in exe_dir is refused (falls back to valid user_bin).
        fs::remove_file(&exe_bin).unwrap();
        symlink(&user_bin, &exe_bin).unwrap();
        let found = find_staged_helper_assets_in(Some(&exe_dir), Some(&home_dir), my_uid).unwrap();
        assert_eq!(found.helper_bin, user_bin);
        assert_eq!(found.policy_file, exe_pol);

        // Group-writable policy is rejected.
        fs::set_permissions(&exe_pol, fs::Permissions::from_mode(0o664)).unwrap();
        let found = find_staged_helper_assets_in(Some(&exe_dir), Some(&home_dir), my_uid).unwrap();
        assert_eq!(found.policy_file, user_pol);

        // Non-executable helper binary is rejected.
        fs::set_permissions(&user_bin, fs::Permissions::from_mode(0o644)).unwrap();
        assert!(find_staged_helper_assets_in(Some(&exe_dir), Some(&home_dir), my_uid).is_none());
    }
}
