//! Cryptographic interoperability and security integration tests for Mixtape Desktop's
//! native WebAuthn passkey authenticator and origin-bound loopback bridge.
//!
//! Uses the real `mixtape-signer` (`webauthn-rs 0.6`) and `mixtape-verify` crates as
//! dev-dependencies to prove 100% wire and cryptographic compatibility with `mixtape-hub`
//! and `mxtp` without adding a single byte to the release `mixtape-desktop` binary.

use std::io::{Read as _, Write as _};
use std::net::TcpStream;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::time::Duration;

use mixtape_core::release::{FORMAT, Manifest, Signature, SignedRelease};
use mixtape_desktop::biometric::{UserVerifier, VerifyError};
use mixtape_desktop::passkey::{
    CreateOptions, CreateResponse, CredentialDescriptor, GetOptions, GetResponse, PasskeyError,
    PasskeyStore, PubKeyCredParam, RpEntity, b64url_decode, b64url_encode,
};
use mixtape_desktop::passkey_bridge::PasskeyBridge;
use mixtape_signer::{PublicKeyCredential, RegisterPublicKeyCredential, Signer, Url};
use mixtape_verify::{Expected, TrustLevel, verify, verify_release_at};
use sha2::{Digest as _, Sha256};

const HUB_ORIGIN: &str = "https://hub.example.ts.net:7443";
const HUB_RP_ID: &str = "hub.example.ts.net";

#[derive(Debug)]
struct FakeVerifier {
    allow: AtomicBool,
    calls: AtomicUsize,
}

impl FakeVerifier {
    fn new(allow: bool) -> Self {
        Self {
            allow: AtomicBool::new(allow),
            calls: AtomicUsize::new(0),
        }
    }

    fn set_allow(&self, allow: bool) {
        self.allow.store(allow, Ordering::SeqCst);
    }

    fn calls(&self) -> usize {
        self.calls.load(Ordering::SeqCst)
    }
}

impl UserVerifier for FakeVerifier {
    fn verify_user(&self, _reason: &str) -> Result<(), VerifyError> {
        self.calls.fetch_add(1, Ordering::SeqCst);
        if self.allow.load(Ordering::SeqCst) {
            Ok(())
        } else {
            Err(VerifyError::Cancelled)
        }
    }
}

fn send_raw_http(addr: std::net::SocketAddr, raw: &[u8]) -> (u16, String, String) {
    let mut stream = TcpStream::connect_timeout(&addr, Duration::from_secs(2)).unwrap();
    stream
        .set_read_timeout(Some(Duration::from_secs(5)))
        .unwrap();
    stream
        .set_write_timeout(Some(Duration::from_secs(5)))
        .unwrap();
    stream.write_all(raw).unwrap();
    stream.flush().unwrap();

    let mut resp = Vec::new();
    let _ = stream.read_to_end(&mut resp);
    let text = String::from_utf8(resp).unwrap();
    let (head, body) = text.split_once("\r\n\r\n").unwrap_or((&text, ""));
    let status: u16 = head
        .lines()
        .next()
        .unwrap()
        .split_whitespace()
        .nth(1)
        .unwrap()
        .parse()
        .unwrap();
    (status, head.to_owned(), body.to_owned())
}

#[test]
#[allow(clippy::too_many_lines)]
fn full_webauthn_rs_enrol_signin_and_mixtape_verify_release_roundtrip() {
    let tmp = tempfile::tempdir().unwrap();
    let hub_state = tmp.path().join("hub-state");
    let desktop_store_path = tmp.path().join("desktop-state/passkeys.json");

    let signer = Signer::open(&Url::parse(HUB_ORIGIN).unwrap(), &hub_state).unwrap();
    let store = PasskeyStore::open(desktop_store_path.clone()).unwrap();
    let verifier = FakeVerifier::new(true);

    // 1. Enrolment (`mixtape-signer` / `webauthn-rs 0.6` -> `PasskeyStore::create` -> `finish_enrol`)
    let (creation_challenge, reg_state) = signer.start_enrol().unwrap();
    let pk_json = serde_json::to_value(&creation_challenge.public_key).unwrap();
    let create_opts: CreateOptions = serde_json::from_value(pk_json).unwrap();

    let created = store.create(HUB_ORIGIN, &create_opts, &verifier).unwrap();
    assert_eq!(verifier.calls(), 1);
    assert!(store.has_credential_for(HUB_RP_ID, &[]));
    assert!(store.has_credential_for(HUB_RP_ID, std::slice::from_ref(&created.id)));

    // Convert CreateResponse into webauthn-rs RegisterPublicKeyCredential and verify on hub.
    let reg_cred: RegisterPublicKeyCredential =
        serde_json::from_value(serde_json::to_value(&created).unwrap()).unwrap();
    let key_info = signer
        .finish_enrol(&reg_cred, &reg_state, "Linux desktop", "first-run")
        .unwrap();
    assert_eq!(key_info.id, created.id);

    // Verify COSE_Key inside attestationObject also decodes directly via mixtape-verify.
    let att_bytes = b64url_decode(&created.response.attestation_object, "att").unwrap();
    let att_cbor: ciborium::Value = ciborium::from_reader(att_bytes.as_slice()).unwrap();
    let auth_data = match att_cbor {
        ciborium::Value::Map(entries) => entries
            .into_iter()
            .find_map(|(k, v)| match (k, v) {
                (ciborium::Value::Text(s), ciborium::Value::Bytes(b)) if s == "authData" => Some(b),
                _ => None,
            })
            .unwrap(),
        _ => panic!("expected CBOR map"),
    };
    let cred_len = u16::from_be_bytes([auth_data[53], auth_data[54]]) as usize;
    let cose_bytes = &auth_data[55 + cred_len..];
    let direct_owner =
        mixtape_verify::owner_key_from_cose(&created.id, cose_bytes, "Linux desktop").unwrap();
    let owner_keys = signer.owner_keys();
    assert_eq!(owner_keys.len(), 1);
    assert_eq!(owner_keys[0].public_key, direct_owner.public_key);
    assert_eq!(owner_keys[0].alg, "es256");

    // 2. Sign-in (`webauthn-rs 0.6` `start_sign_in` -> `PasskeyStore::get` -> `finish_sign_in`)
    let (auth_challenge, auth_state) = signer.start_sign_in().unwrap().unwrap();
    let get_opts: GetOptions =
        serde_json::from_value(serde_json::to_value(&auth_challenge.public_key).unwrap()).unwrap();
    let assertion = store.get(HUB_ORIGIN, &get_opts, &verifier).unwrap();
    assert_eq!(verifier.calls(), 2);

    let auth_data_1 = b64url_decode(&assertion.response.authenticator_data, "authData").unwrap();
    let sign_count_1 = u32::from_be_bytes(auth_data_1[33..37].try_into().unwrap());
    assert_eq!(sign_count_1, 1);

    let pub_cred: PublicKeyCredential =
        serde_json::from_value(serde_json::to_value(&assertion).unwrap()).unwrap();
    let signed_in = signer.finish_sign_in(&pub_cred, &auth_state).unwrap();
    assert_eq!(signed_in.id, created.id);

    // 3. Reopen store from disk and sign a real Mixtape release manifest (`Send update`).
    let reloaded = PasskeyStore::open(desktop_store_path).unwrap();
    let manifest = Manifest {
        format: FORMAT,
        number: 1,
        created: 1_765_000_000,
        hub: HUB_ORIGIN.to_owned(),
        sources: Vec::new(),
        projects: Vec::new(),
        owner_keys: owner_keys.clone(),
        delegations_not_before: None,
        client_builds: std::collections::BTreeMap::new(),
    };
    let manifest_bytes = serde_json::to_vec(&manifest).unwrap();
    let digest: [u8; 32] = Sha256::digest(&manifest_bytes).into();

    let send_opts = GetOptions {
        challenge: b64url_encode(&digest),
        rp_id: Some(HUB_RP_ID.to_owned()),
        allow_credentials: vec![CredentialDescriptor {
            id: created.id.clone(),
            kind: Some("public-key".to_owned()),
        }],
        user_verification: Some("required".to_owned()),
        timeout: Some(60_000),
    };
    let send_assertion = reloaded.get(HUB_ORIGIN, &send_opts, &verifier).unwrap();
    assert_eq!(verifier.calls(), 3);

    // Monotonic sign_count persisted across reload: 1 -> 2.
    let auth_data_2 =
        b64url_decode(&send_assertion.response.authenticator_data, "authData").unwrap();
    let sign_count_2 = u32::from_be_bytes(auth_data_2[33..37].try_into().unwrap());
    assert_eq!(sign_count_2, 2);
    signer
        .record_assertion_use(&send_assertion.id, sign_count_2)
        .unwrap();

    // Verify both via raw `mixtape_verify::verify` and full `mixtape_verify::verify_release_at`.
    let sig = Signature {
        credential_id: send_assertion.raw_id.clone(),
        authenticator_data: send_assertion.response.authenticator_data.clone(),
        client_data_json: send_assertion.response.client_data_json.clone(),
        signature: send_assertion.response.signature.clone(),
    };
    verify(
        &sig,
        &owner_keys,
        &Expected {
            rp_id: HUB_RP_ID,
            origin: HUB_ORIGIN,
            challenge: &digest,
        },
    )
    .unwrap();

    let signed_release = SignedRelease {
        number: 1,
        manifest: b64url_encode(&manifest_bytes),
        signature: Some(sig),
        delegated: None,
    };
    let checked_release = verify_release_at(
        &signed_release,
        HUB_ORIGIN,
        &owner_keys,
        None,
        1_765_000_010,
        None,
    )
    .unwrap();
    assert_eq!(checked_release.number(), 1);
    assert_eq!(checked_release.trust_level(), TrustLevel::Owner);

    // 4. Re-enrolling while already in `excludeCredentials` fails with InvalidStateError
    //    WITHOUT triggering OS user verification.
    let (second_enrol, _) = signer.start_enrol().unwrap();
    let second_opts: CreateOptions =
        serde_json::from_value(serde_json::to_value(&second_enrol.public_key).unwrap()).unwrap();
    let err = reloaded
        .create(HUB_ORIGIN, &second_opts, &verifier)
        .unwrap_err();
    assert!(matches!(err, PasskeyError::InvalidState(_)), "{err:?}");
    assert_eq!(err.dom_name(), "InvalidStateError");
    assert_eq!(
        verifier.calls(),
        3,
        "excludeCredentials must not prompt OS UV"
    );

    // 5. allowCredentials referencing another (e.g., 1Password) credential returns
    //    NoLocalCredential WITHOUT prompting OS user verification.
    let other_id = b64url_encode(b"1password-synced-passkey-id-0000");
    assert!(!reloaded.has_credential_for(HUB_RP_ID, std::slice::from_ref(&other_id)));
    let err = reloaded
        .get(
            HUB_ORIGIN,
            &GetOptions {
                challenge: b64url_encode(b"another-challenge"),
                rp_id: Some(HUB_RP_ID.to_owned()),
                allow_credentials: vec![CredentialDescriptor {
                    id: other_id,
                    kind: Some("public-key".to_owned()),
                }],
                user_verification: Some("required".to_owned()),
                timeout: Some(60_000),
            },
            &verifier,
        )
        .unwrap_err();
    assert_eq!(err, PasskeyError::NoLocalCredential);
    assert_eq!(
        verifier.calls(),
        3,
        "NoLocalCredential must never prompt OS UV"
    );

    // 6. Denied/cancelled OS verification fails closed without advancing sign_count.
    verifier.set_allow(false);
    let err = reloaded.get(HUB_ORIGIN, &send_opts, &verifier).unwrap_err();
    assert!(matches!(err, PasskeyError::NotAllowed(_)), "{err:?}");
    assert_eq!(verifier.calls(), 4);

    // Re-allowing confirms sign_count stayed at 2 and advances cleanly to 3.
    verifier.set_allow(true);
    let after_cancel = reloaded.get(HUB_ORIGIN, &send_opts, &verifier).unwrap();
    let auth_data_3 = b64url_decode(&after_cancel.response.authenticator_data, "authData").unwrap();
    let sign_count_3 = u32::from_be_bytes(auth_data_3[33..37].try_into().unwrap());
    assert_eq!(sign_count_3, 3);
}

#[test]
fn rejects_non_es256_create_params_without_prompting() {
    let tmp = tempfile::tempdir().unwrap();
    let store = PasskeyStore::open(tmp.path().join("passkeys.json")).unwrap();
    let verifier = FakeVerifier::new(true);

    let opts = CreateOptions {
        challenge: b64url_encode(b"challenge-rsa-only"),
        rp: RpEntity {
            id: Some(HUB_RP_ID.to_owned()),
            name: Some("Mixtape".to_owned()),
        },
        user: None,
        pub_key_cred_params: vec![PubKeyCredParam {
            kind: "public-key".to_owned(),
            alg: -257, // RS256 only
        }],
        exclude_credentials: Vec::new(),
        timeout: None,
    };
    let err = store.create(HUB_ORIGIN, &opts, &verifier).unwrap_err();
    assert!(matches!(err, PasskeyError::NotSupported(_)), "{err:?}");
    assert_eq!(verifier.calls(), 0);
}

#[test]
#[allow(clippy::too_many_lines)]
fn loopback_bridge_enforces_host_origin_bearer_pna_and_body_limits() {
    let tmp = tempfile::tempdir().unwrap();
    let store = Arc::new(PasskeyStore::open(tmp.path().join("passkeys.json")).unwrap());
    let verifier = Arc::new(FakeVerifier::new(true));
    let bridge = PasskeyBridge::start(HUB_ORIGIN, store, verifier.clone()).unwrap();
    let addr = bridge.addr();
    let host = format!("127.0.0.1:{}", bridge.port());
    let token = bridge.token().to_owned();

    // 1. Wrong Host rejected (403, no CORS header).
    let (status, head, _) = send_raw_http(
        addr,
        format!(
            "GET /status HTTP/1.1\r\nHost: localhost:{}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer {token}\r\n\r\n",
            bridge.port()
        )
        .as_bytes(),
    );
    assert_eq!(status, 403);
    assert!(!head.contains("Access-Control-Allow-Origin"));

    // 2. Wrong Origin rejected (403, no CORS header).
    let (status, head, _) = send_raw_http(
        addr,
        format!(
            "GET /status HTTP/1.1\r\nHost: {host}\r\nOrigin: https://evil.example\r\nAuthorization: Bearer {token}\r\n\r\n"
        )
        .as_bytes(),
    );
    assert_eq!(status, 403);
    assert!(!head.contains("Access-Control-Allow-Origin"));

    // 3. OPTIONS preflight returns 204 with exact Origin + Private Network Access header.
    let (status, head, body) = send_raw_http(
        addr,
        format!(
            "OPTIONS /create HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAccess-Control-Request-Method: POST\r\nAccess-Control-Request-Private-Network: true\r\n\r\n"
        )
        .as_bytes(),
    );
    assert_eq!(status, 204);
    assert_eq!(body, "");
    assert!(head.contains(&format!("Access-Control-Allow-Origin: {HUB_ORIGIN}")));
    assert!(head.contains("Access-Control-Allow-Private-Network: true"));

    // 4. Missing or wrong Bearer token returns 401.
    let (status, _, _) = send_raw_http(
        addr,
        format!("GET /status HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\n\r\n").as_bytes(),
    );
    assert_eq!(status, 401);

    let (status, _, _) = send_raw_http(
        addr,
        format!(
            "GET /status HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer wrong-token\r\n\r\n"
        )
        .as_bytes(),
    );
    assert_eq!(status, 401);

    // 5. Oversized Content-Length (> 64 KiB) returns 413.
    let (status, _, _) = send_raw_http(
        addr,
        format!(
            "POST /create HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer {token}\r\nContent-Length: 70000\r\n\r\n"
        )
        .as_bytes(),
    );
    assert_eq!(status, 413);

    // 6. Valid GET /status before enrolment -> has_credential: false.
    let (status, head, body) = send_raw_http(
        addr,
        format!(
            "GET /status HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer {token}\r\n\r\n"
        )
        .as_bytes(),
    );
    assert_eq!(status, 200);
    assert!(head.contains(&format!("Access-Control-Allow-Origin: {HUB_ORIGIN}")));
    let st: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(st["available"], true);
    assert_eq!(st["has_credential"], false);

    // 7. POST /get before enrolment returns 404 with code=no_local_credential, ZERO verifier calls.
    let get_req_body = serde_json::to_string(&GetOptions {
        challenge: b64url_encode(b"challenge-before-enrol"),
        rp_id: Some(HUB_RP_ID.to_owned()),
        allow_credentials: Vec::new(),
        user_verification: Some("required".to_owned()),
        timeout: Some(60_000),
    })
    .unwrap();
    let (status, _, body) = send_raw_http(
        addr,
        format!(
            "POST /get HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer {token}\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{get_req_body}",
            get_req_body.len()
        )
        .as_bytes(),
    );
    assert_eq!(status, 404);
    let err_json: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(err_json["code"], "no_local_credential");
    assert_eq!(err_json["domName"], "NotAllowedError");
    assert_eq!(verifier.calls(), 0);

    // 8. Full HTTP POST /create -> POST /get round-trip verified by real `mixtape-signer`.
    let signer = Signer::open(&Url::parse(HUB_ORIGIN).unwrap(), &tmp.path().join("hub")).unwrap();
    let (creation, reg_state) = signer.start_enrol().unwrap();
    let create_body = serde_json::to_string(&creation.public_key).unwrap();
    let (status, _, body) = send_raw_http(
        addr,
        format!(
            "POST /create HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer {token}\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{create_body}",
            create_body.len()
        )
        .as_bytes(),
    );
    assert_eq!(status, 200, "body={body}");
    let created: CreateResponse = serde_json::from_str(&body).unwrap();
    let reg_cred: RegisterPublicKeyCredential = serde_json::from_str(&body).unwrap();
    signer
        .finish_enrol(&reg_cred, &reg_state, "Desktop HTTP", "first-run")
        .unwrap();

    // Status now reports has_credential: true.
    let (status, _, body) = send_raw_http(
        addr,
        format!(
            "GET /status HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer {token}\r\n\r\n"
        )
        .as_bytes(),
    );
    assert_eq!(status, 200);
    let st: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(st["has_credential"], true);

    // POST /get completes real webauthn-rs sign-in.
    let (signin_challenge, auth_state) = signer.start_sign_in().unwrap().unwrap();
    let get_body = serde_json::to_string(&signin_challenge.public_key).unwrap();
    let (status, _, body) = send_raw_http(
        addr,
        format!(
            "POST /get HTTP/1.1\r\nHost: {host}\r\nOrigin: {HUB_ORIGIN}\r\nAuthorization: Bearer {token}\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{get_body}",
            get_body.len()
        )
        .as_bytes(),
    );
    assert_eq!(status, 200, "body={body}");
    let got: GetResponse = serde_json::from_str(&body).unwrap();
    assert_eq!(got.id, created.id);
    let pub_cred: PublicKeyCredential = serde_json::from_str(&body).unwrap();
    signer.finish_sign_in(&pub_cred, &auth_state).unwrap();
    assert_eq!(verifier.calls(), 2);
}

#[test]
fn hub_webview_still_has_zero_tauri_capabilities() {
    let cap_path =
        std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("capabilities/default.json");
    let cap: serde_json::Value =
        serde_json::from_str(&std::fs::read_to_string(cap_path).unwrap()).unwrap();
    assert_eq!(cap["windows"], serde_json::json!(["main"]));
}
