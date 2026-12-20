//! Verifies `testdata/go-parity/passkeys_store.json` + `passkeys_expected.json` directly
//! against `mixtape-signer` (`webauthn-rs 0.6` `StoreFile` format).
//!
//! Ensures Go's zero-reenrollment `passkeys.json` shim can read and validate the exact
//! on-disk format written by `mixtape-signer`.

use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use mixtape_signer::{Signer, Url, store_has_keys};
use serde::Deserialize;

#[derive(Debug, Deserialize)]
struct PasskeysExpected {
    schema_version: u32,
    synthetic_only: bool,
    origin: String,
    rp_id: String,
    user_id: String,
    keys: Vec<ExpectedPasskey>,
}

#[derive(Debug, Deserialize)]
struct ExpectedPasskey {
    cred_id_b64url: String,
    name: String,
    alg: String,
    public_key_sec1_b64url: String,
    public_key_sec1_hex: String,
    sign_count: u32,
    added: u64,
    last_used: Option<u64>,
    added_by: Option<String>,
    announced: bool,
}

fn fixture_path(name: &str) -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../testdata/go-parity")
        .join(name)
}

#[test]
fn committed_passkeys_store_golden_vector_loads_and_matches_expected() {
    let store_bytes = std::fs::read(fixture_path("passkeys_store.json"))
        .expect("read testdata/go-parity/passkeys_store.json");
    let expected_raw = std::fs::read_to_string(fixture_path("passkeys_expected.json"))
        .expect("read testdata/go-parity/passkeys_expected.json");
    let expected: PasskeysExpected =
        serde_json::from_str(&expected_raw).expect("parse passkeys_expected.json");

    assert_eq!(expected.schema_version, 1);
    assert!(expected.synthetic_only);
    assert_eq!(expected.keys.len(), 1);
    let exp = &expected.keys[0];
    assert_eq!(exp.public_key_sec1_hex.len(), 130); // 65 bytes uncompressed SEC1 P-256

    // 1. store_has_keys parses raw passkeys.json bytes directly.
    assert!(store_has_keys(&store_bytes).expect("store_has_keys"));

    // Confirm user_id & announced match the raw StoreFile JSON.
    let raw_json: serde_json::Value =
        serde_json::from_slice(&store_bytes).expect("parse StoreFile JSON");
    assert_eq!(
        raw_json["user_id"].as_str(),
        Some(expected.user_id.as_str())
    );
    assert_eq!(
        raw_json["keys"][0]["sign_count"].as_u64(),
        Some(u64::from(exp.sign_count))
    );
    assert_eq!(
        raw_json["keys"][0]["announced"].as_bool(),
        Some(exp.announced)
    );

    // 2. Open with real `Signer::open` and verify extracted `owner_keys()` + `keys()`.
    let tmp = tempfile::tempdir().expect("tempdir");
    let path = tmp.path().join("passkeys.json");
    std::fs::write(&path, &store_bytes).expect("write passkeys.json");
    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).expect("chmod 0600");

    let origin = Url::parse(&expected.origin).expect("origin url");
    assert_eq!(origin.host_str(), Some(expected.rp_id.as_str()));
    let signer = Signer::open(&origin, tmp.path()).expect("Signer::open");
    assert!(signer.has_keys());

    let owner_keys = signer.owner_keys();
    assert_eq!(owner_keys.len(), 1);
    assert_eq!(owner_keys[0].credential_id, exp.cred_id_b64url);
    assert_eq!(owner_keys[0].alg, exp.alg);
    assert_eq!(owner_keys[0].public_key, exp.public_key_sec1_b64url);
    assert_eq!(owner_keys[0].name, exp.name);

    let key_infos = signer.keys();
    assert_eq!(key_infos.len(), 1);
    assert_eq!(key_infos[0].id, exp.cred_id_b64url);
    assert_eq!(key_infos[0].name, exp.name);
    assert_eq!(key_infos[0].added, exp.added);
    assert_eq!(key_infos[0].last_used, exp.last_used);
    assert_eq!(key_infos[0].added_by, exp.added_by);

    // 3. Monotonic sign_count enforcement against the loaded store.
    assert!(
        signer
            .record_assertion_use(&exp.cred_id_b64url, exp.sign_count)
            .is_err(),
        "replayed sign_count must be refused"
    );
    signer
        .record_assertion_use(&exp.cred_id_b64url, exp.sign_count + 1)
        .expect("higher sign_count must succeed");
}
