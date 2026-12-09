//! Root-isolated Linux Polkit passkey helper (`mixtape-passkey-helper`).
//!
//! Invoked via `pkexec /usr/local/libexec/mixtape-passkey-helper` under the dedicated
//! Polkit action `dev.mxtp.passkey.sign` (`auth_self`). Reads one bounded JSON request
//! from stdin, scopes storage strictly to `/var/lib/mixtape-passkey/<PKEXEC_UID>/passkeys.json`
//! (`root:root 0600`), and writes only non-secret WebAuthn public key / signature JSON to stdout.

use std::io::{Read as _, Write as _};
use std::path::Path;
use std::process::ExitCode;

use mixtape_desktop::linux_helper::{
    HELPER_VAULT_ROOT, HelperRequest, HelperResponse, MAX_HELPER_REQUEST_BYTES, helper_vault_path,
    parse_pkexec_uid, process_request,
};

fn main() -> ExitCode {
    match run() {
        Ok(resp) => {
            if let Ok(bytes) = serde_json::to_vec(&resp) {
                let _ = std::io::stdout().write_all(&bytes);
                let _ = std::io::stdout().flush();
            }
            ExitCode::SUCCESS
        }
        Err(msg) => {
            let err = HelperResponse::Error {
                error: msg,
                code: "not_allowed".to_owned(),
                dom_name: "NotAllowedError".to_owned(),
            };
            if let Ok(bytes) = serde_json::to_vec(&err) {
                let _ = std::io::stdout().write_all(&bytes);
                let _ = std::io::stdout().flush();
            }
            ExitCode::FAILURE
        }
    }
}

fn run() -> Result<HelperResponse, String> {
    let raw_uid = std::env::var("PKEXEC_UID")
        .map_err(|_| "mixtape-passkey-helper must be invoked via pkexec.".to_owned())?;
    let uid = parse_pkexec_uid(&raw_uid)?;
    let vault_path = helper_vault_path(Path::new(HELPER_VAULT_ROOT), uid)?;

    let mut input = Vec::new();
    let limit = (MAX_HELPER_REQUEST_BYTES + 1) as u64;
    std::io::stdin()
        .take(limit)
        .read_to_end(&mut input)
        .map_err(|e| format!("couldn't read helper request: {e}"))?;
    if input.len() > MAX_HELPER_REQUEST_BYTES {
        return Err("Helper request exceeds 64 KiB limit.".to_owned());
    }

    let req: HelperRequest =
        serde_json::from_slice(&input).map_err(|_| "Malformed helper JSON request.".to_owned())?;
    Ok(process_request(&vault_path, &req))
}
