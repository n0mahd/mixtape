//! Cryptographic interoperability and security integration tests for Mixtape Desktop's
//! native WebAuthn passkey authenticator, Argon2id+AEAD encrypted vault, Linux Polkit
//! helper protocol, and scoped Tauri v2 IPC boundary.
//!
//! Uses the real `mixtape-signer` (`webauthn-rs 0.6`) and `mixtape-verify` crates as
//! `[dev-dependencies]` ONLY — zero bytes added to the release binaries.

use std::collections::BTreeMap;
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::Mutex;
use std::sync::atomic::{AtomicUsize, Ordering};

use mixtape_core::release::{FORMAT, Manifest, Signature, SignedRelease};
use mixtape_desktop::hub_window;
#[cfg(not(unix))]
use mixtape_desktop::linux_helper::process_request;
#[cfg(unix)]
use mixtape_desktop::linux_helper::process_request_owned;
use mixtape_desktop::linux_helper::{
    HelperRequest, HelperResponse, helper_vault_path, parse_pkexec_uid,
};
use mixtape_desktop::passkey::{
    CreateOptions, CredentialDescriptor, GetOptions, KdfParams, PasskeyError, PasskeyStore,
    PinPromptKind, PinPromptRequest, PinProvider, PubKeyCredParam, RpEntity, b64url_decode,
    b64url_encode,
};
use mixtape_signer::{PublicKeyCredential, RegisterPublicKeyCredential, Signer, Url};
use mixtape_verify::{Expected, TrustLevel, verify, verify_release_at};
use sha2::{Digest as _, Sha256};
use zeroize::Zeroizing;

const HUB_ORIGIN: &str = "https://hub.example.ts.net:7443";
const HUB_RP_ID: &str = "hub.example.ts.net";

#[derive(Debug)]
struct FakePinProvider {
    response: Mutex<Result<String, PasskeyError>>,
    calls: AtomicUsize,
    last_kind: Mutex<Option<PinPromptKind>>,
}

impl FakePinProvider {
    fn new(pin: &str) -> Self {
        Self {
            response: Mutex::new(Ok(pin.to_owned())),
            calls: AtomicUsize::new(0),
            last_kind: Mutex::new(None),
        }
    }

    fn set_pin(&self, pin: &str) {
        *self.response.lock().unwrap() = Ok(pin.to_owned());
    }

    fn set_cancel(&self) {
        *self.response.lock().unwrap() = Err(PasskeyError::NotAllowed("cancelled".to_owned()));
    }

    fn calls(&self) -> usize {
        self.calls.load(Ordering::SeqCst)
    }

    fn last_kind(&self) -> Option<PinPromptKind> {
        *self.last_kind.lock().unwrap()
    }
}

impl PinProvider for FakePinProvider {
    fn request_pin(&self, req: &PinPromptRequest) -> Result<Zeroizing<String>, PasskeyError> {
        self.calls.fetch_add(1, Ordering::SeqCst);
        *self.last_kind.lock().unwrap() = Some(req.kind);
        self.response.lock().unwrap().clone().map(Zeroizing::new)
    }
}

#[test]
#[allow(clippy::too_many_lines)]
fn full_webauthn_rs_enrol_signin_and_mixtape_verify_via_encrypted_vault() {
    let tmp = tempfile::tempdir().unwrap();
    let hub_state = tmp.path().join("hub-state");
    let desktop_vault = tmp.path().join("desktop-state/passkeys.json");

    let signer = Signer::open(&Url::parse(HUB_ORIGIN).unwrap(), &hub_state).unwrap();
    let store = PasskeyStore::open_vault_only(desktop_vault.clone(), KdfParams::TESTING).unwrap();
    let pin = FakePinProvider::new("owner-vault-pin-42");

    // 1. Enrolment (`mixtape-signer` / `webauthn-rs 0.6` -> `PasskeyStore::create` -> `finish_enrol`)
    let (creation_challenge, reg_state) = signer.start_enrol().unwrap();
    let create_opts: CreateOptions =
        serde_json::from_value(serde_json::to_value(&creation_challenge.public_key).unwrap())
            .unwrap();

    let created = store.create(HUB_ORIGIN, &create_opts, &pin).unwrap();
    assert_eq!(pin.calls(), 1);
    assert_eq!(pin.last_kind(), Some(PinPromptKind::CreateFirstPin));
    assert!(store.has_credential_for(HUB_RP_ID, &[]));
    assert!(store.has_credential_for(HUB_RP_ID, std::slice::from_ref(&created.id)));

    // Verify on-disk passkeys.json contains ZERO plaintext PKCS#8 private key material.
    let raw_disk = std::fs::read_to_string(&desktop_vault).unwrap();
    assert!(!raw_disk.contains("pkcs8"), "found plaintext pkcs8 field!");
    assert!(!raw_disk.contains("PRIVATE KEY"), "found PEM private key!");
    assert!(raw_disk.contains("\"storage\": \"encrypted\""));
    assert!(raw_disk.contains("\"pin_check\""));
    let parsed_disk: serde_json::Value = serde_json::from_str(&raw_disk).unwrap();
    let cred_obj = &parsed_disk["credentials"][0];
    assert!(cred_obj["salt"].is_string());
    assert!(cred_obj["nonce"].is_string());
    assert!(cred_obj["ciphertext"].is_string());
    assert!(cred_obj["public_key_cose"].is_string());

    // Verify with real `webauthn-rs 0.6` `finish_enrol`.
    let reg_cred: RegisterPublicKeyCredential =
        serde_json::from_value(serde_json::to_value(&created).unwrap()).unwrap();
    let key_info = signer
        .finish_enrol(&reg_cred, &reg_state, "Encrypted desktop", "first-run")
        .unwrap();
    assert_eq!(key_info.id, created.id);

    // Verify COSE_Key inside attestationObject decodes cleanly via `mixtape-verify`.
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
        mixtape_verify::owner_key_from_cose(&created.id, cose_bytes, "Encrypted desktop").unwrap();
    let owner_keys = signer.owner_keys();
    assert_eq!(owner_keys.len(), 1);
    assert_eq!(owner_keys[0].public_key, direct_owner.public_key);
    assert_eq!(owner_keys[0].alg, "es256");

    // 2. Wrong PIN fails closed without signing or advancing sign_count!
    let (auth_challenge, auth_state) = signer.start_sign_in().unwrap().unwrap();
    let get_opts: GetOptions =
        serde_json::from_value(serde_json::to_value(&auth_challenge.public_key).unwrap()).unwrap();
    pin.set_pin("wrong-pin-999");
    let err = store.get(HUB_ORIGIN, &get_opts, &pin).unwrap_err();
    assert!(matches!(err, PasskeyError::NotAllowed(_)), "{err:?}");
    assert_eq!(pin.calls(), 2);
    assert_eq!(pin.last_kind(), Some(PinPromptKind::UnlockForGet));

    // 3. Correct PIN succeeds and verifies with real `webauthn-rs 0.6` `finish_sign_in`.
    pin.set_pin("owner-vault-pin-42");
    let assertion = store.get(HUB_ORIGIN, &get_opts, &pin).unwrap();
    assert_eq!(pin.calls(), 3);
    let auth_data_1 = b64url_decode(&assertion.response.authenticator_data, "authData").unwrap();
    assert_eq!(
        u32::from_be_bytes(auth_data_1[33..37].try_into().unwrap()),
        1,
        "wrong PIN must not advance sign_count"
    );

    let pub_cred: PublicKeyCredential =
        serde_json::from_value(serde_json::to_value(&assertion).unwrap()).unwrap();
    let signed_in = signer.finish_sign_in(&pub_cred, &auth_state).unwrap();
    assert_eq!(signed_in.id, created.id);

    // 4. Reload vault from disk and verify full `mixtape_verify::verify_release_at`.
    let reloaded = PasskeyStore::open_vault_only(desktop_vault, KdfParams::TESTING).unwrap();
    let manifest = Manifest {
        format: FORMAT,
        number: 1,
        created: 1_765_000_000,
        hub: HUB_ORIGIN.to_owned(),
        sources: Vec::new(),
        projects: Vec::new(),
        owner_keys: owner_keys.clone(),
        delegations_not_before: None,
        client_builds: BTreeMap::new(),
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
    let send_assertion = reloaded.get(HUB_ORIGIN, &send_opts, &pin).unwrap();
    let auth_data_2 =
        b64url_decode(&send_assertion.response.authenticator_data, "authData").unwrap();
    let sign_count_2 = u32::from_be_bytes(auth_data_2[33..37].try_into().unwrap());
    assert_eq!(sign_count_2, 2);
    signer
        .record_assertion_use(&send_assertion.id, sign_count_2)
        .unwrap();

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

    // 5. `excludeCredentials` fails with `InvalidStateError` WITHOUT prompting PIN.
    let calls_before = pin.calls();
    let (second_enrol, _) = signer.start_enrol().unwrap();
    let second_opts: CreateOptions =
        serde_json::from_value(serde_json::to_value(&second_enrol.public_key).unwrap()).unwrap();
    let err = reloaded.create(HUB_ORIGIN, &second_opts, &pin).unwrap_err();
    assert!(matches!(err, PasskeyError::InvalidState(_)), "{err:?}");
    assert_eq!(err.dom_name(), "InvalidStateError");
    assert_eq!(pin.calls(), calls_before);

    // 6. Unknown `allowCredentials` returns `NoLocalCredential` WITHOUT prompting PIN.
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
            &pin,
        )
        .unwrap_err();
    assert_eq!(err, PasskeyError::NoLocalCredential);
    assert_eq!(pin.calls(), calls_before);

    // 7. Cancelled PIN fails closed without advancing sign_count.
    pin.set_cancel();
    let err = reloaded.get(HUB_ORIGIN, &send_opts, &pin).unwrap_err();
    assert!(matches!(err, PasskeyError::NotAllowed(_)), "{err:?}");
    pin.set_pin("owner-vault-pin-42");
    let after_cancel = reloaded.get(HUB_ORIGIN, &send_opts, &pin).unwrap();
    let auth_data_3 = b64url_decode(&after_cancel.response.authenticator_data, "authData").unwrap();
    assert_eq!(
        u32::from_be_bytes(auth_data_3[33..37].try_into().unwrap()),
        3
    );
}

#[cfg(unix)]
#[test]
fn failed_save_rolls_back_in_memory_state_cleanly() {
    use std::os::unix::fs::PermissionsExt as _;

    let tmp = tempfile::tempdir().unwrap();
    let state_dir = tmp.path().join("state");
    let vault_path = state_dir.join("passkeys.json");
    let store = PasskeyStore::open_vault_only(vault_path.clone(), KdfParams::TESTING).unwrap();
    let pin = FakePinProvider::new("rollback-pin-123");

    let create_opts = CreateOptions {
        challenge: b64url_encode(b"challenge-1"),
        rp: RpEntity {
            id: Some(HUB_RP_ID.to_owned()),
            name: Some("Mixtape".to_owned()),
        },
        user: None,
        pub_key_cred_params: vec![PubKeyCredParam {
            kind: "public-key".to_owned(),
            alg: -7,
        }],
        exclude_credentials: Vec::new(),
        timeout: None,
    };
    let created = store.create(HUB_ORIGIN, &create_opts, &pin).unwrap();

    // Replace passkeys.json with a non-empty directory so atomic rename fails cleanly.
    let saved_backup = std::fs::read(&vault_path).unwrap();
    std::fs::remove_file(&vault_path).unwrap();
    std::fs::create_dir(&vault_path).unwrap();
    std::fs::write(vault_path.join("blocker"), b"x").unwrap();

    let get_opts = GetOptions {
        challenge: b64url_encode(b"challenge-get"),
        rp_id: Some(HUB_RP_ID.to_owned()),
        allow_credentials: vec![CredentialDescriptor {
            id: created.id,
            kind: Some("public-key".to_owned()),
        }],
        user_verification: Some("required".to_owned()),
        timeout: None,
    };
    let err = store.get(HUB_ORIGIN, &get_opts, &pin).unwrap_err();
    assert!(matches!(err, PasskeyError::Store(_)), "{err:?}");

    // Also attempt a second create for another RP while writes fail: must roll back.
    let other_opts = CreateOptions {
        challenge: b64url_encode(b"challenge-2"),
        rp: RpEntity {
            id: Some("other.example".to_owned()),
            name: Some("Other".to_owned()),
        },
        user: None,
        pub_key_cred_params: vec![PubKeyCredParam {
            kind: "public-key".to_owned(),
            alg: -7,
        }],
        exclude_credentials: Vec::new(),
        timeout: None,
    };
    let err = store
        .create("https://other.example", &other_opts, &pin)
        .unwrap_err();
    assert!(matches!(err, PasskeyError::Store(_)), "{err:?}");
    assert!(
        !store.has_credential_for("other.example", &[]),
        "failed create must not leave credential in memory"
    );

    // Restore vault file and confirm sign_count was NOT incremented by the failed get().
    std::fs::remove_dir_all(&vault_path).unwrap();
    std::fs::write(&vault_path, saved_backup).unwrap();
    std::fs::set_permissions(&vault_path, std::fs::Permissions::from_mode(0o600)).unwrap();

    let assertion = store.get(HUB_ORIGIN, &get_opts, &pin).unwrap();
    let auth_data = b64url_decode(&assertion.response.authenticator_data, "authData").unwrap();
    assert_eq!(
        u32::from_be_bytes(auth_data[33..37].try_into().unwrap()),
        1,
        "failed save must roll back in-memory sign_count"
    );
}

#[test]
fn rejects_non_es256_create_params_without_prompting() {
    let tmp = tempfile::tempdir().unwrap();
    let store = PasskeyStore::open_vault_only(tmp.path().join("passkeys.json"), KdfParams::TESTING)
        .unwrap();
    let pin = FakePinProvider::new("unused-pin-123");

    let opts = CreateOptions {
        challenge: b64url_encode(b"challenge-rsa-only"),
        rp: RpEntity {
            id: Some(HUB_RP_ID.to_owned()),
            name: Some("Mixtape".to_owned()),
        },
        user: None,
        pub_key_cred_params: vec![PubKeyCredParam {
            kind: "public-key".to_owned(),
            alg: -257,
        }],
        exclude_credentials: Vec::new(),
        timeout: None,
    };
    let err = store.create(HUB_ORIGIN, &opts, &pin).unwrap_err();
    assert!(matches!(err, PasskeyError::NotSupported(_)), "{err:?}");
    assert_eq!(pin.calls(), 0);
}

#[test]
fn linux_helper_protocol_roundtrip_uid_validation_and_zero_secret_leakage() {
    let tmp = tempfile::tempdir().unwrap();
    let vault_root = tmp.path().join("vault-root");
    std::fs::create_dir(&vault_root).unwrap();
    #[cfg(unix)]
    let owner = {
        use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
        std::fs::set_permissions(&vault_root, std::fs::Permissions::from_mode(0o700)).unwrap();
        let meta = std::fs::metadata(&vault_root).unwrap();
        (meta.uid(), meta.gid())
    };
    let uid = parse_pkexec_uid("1000").unwrap();
    let vault_path = helper_vault_path(&vault_root, uid).unwrap();
    assert!(vault_path.ends_with("1000/passkeys.json"));

    let run_helper = |req: &HelperRequest| -> HelperResponse {
        #[cfg(unix)]
        {
            process_request_owned(&vault_root, uid, owner, req)
        }
        #[cfg(not(unix))]
        {
            std::fs::create_dir_all(vault_path.parent().unwrap()).unwrap();
            process_request(&vault_path, req)
        }
    };

    let signer = Signer::open(&Url::parse(HUB_ORIGIN).unwrap(), &tmp.path().join("hub")).unwrap();
    let (creation, reg_state) = signer.start_enrol().unwrap();
    let create_opts: CreateOptions =
        serde_json::from_value(serde_json::to_value(&creation.public_key).unwrap()).unwrap();

    // 1. RP-ID mismatch rejected inside helper boundary.
    let mut bad_opts = create_opts.clone();
    bad_opts.rp.id = Some("phishing.example".to_owned());
    let resp = run_helper(&HelperRequest::Create {
        origin: HUB_ORIGIN.to_owned(),
        options: bad_opts,
    });
    assert!(matches!(
        resp,
        HelperResponse::Error { ref code, .. } if code == "security_error"
    ));

    // 2. Valid create via helper verifies with real `mixtape-signer` and leaks zero secrets.
    let resp = run_helper(&HelperRequest::Create {
        origin: HUB_ORIGIN.to_owned(),
        options: create_opts,
    });
    let resp_json = serde_json::to_string(&resp).unwrap();
    assert!(!resp_json.contains("pkcs8"));
    let HelperResponse::Created { credential } = resp else {
        panic!("expected Created response, got {resp:?}");
    };
    let reg_cred: RegisterPublicKeyCredential =
        serde_json::from_value(serde_json::to_value(&credential).unwrap()).unwrap();
    signer
        .finish_enrol(&reg_cred, &reg_state, "Linux Polkit helper", "first-run")
        .unwrap();

    // 3. Valid get via helper verifies with real `mixtape-signer` and leaks zero secrets.
    let (signin, auth_state) = signer.start_sign_in().unwrap().unwrap();
    let get_opts: GetOptions =
        serde_json::from_value(serde_json::to_value(&signin.public_key).unwrap()).unwrap();
    let resp = run_helper(&HelperRequest::Get {
        origin: HUB_ORIGIN.to_owned(),
        options: get_opts,
    });
    let resp_json = serde_json::to_string(&resp).unwrap();
    assert!(!resp_json.contains("pkcs8"));
    let HelperResponse::Assertion { credential } = resp else {
        panic!("expected Assertion response, got {resp:?}");
    };
    let pub_cred: PublicKeyCredential =
        serde_json::from_value(serde_json::to_value(&credential).unwrap()).unwrap();
    signer.finish_sign_in(&pub_cred, &auth_state).unwrap();

    // 4. Compiled `mixtape-passkey-helper` binary rejects missing or root PKEXEC_UID.
    let helper_bin = env!("CARGO_BIN_EXE_mixtape-passkey-helper");
    for env_val in [None, Some("0"), Some("../root")] {
        let mut cmd = Command::new(helper_bin);
        cmd.env_remove("PKEXEC_UID")
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());
        if let Some(v) = env_val {
            cmd.env("PKEXEC_UID", v);
        }
        let out = cmd.output().unwrap();
        assert!(
            !out.status.success(),
            "helper accepted PKEXEC_UID={env_val:?}"
        );
        let parsed: HelperResponse = serde_json::from_slice(&out.stdout).unwrap();
        assert!(matches!(
            parsed,
            HelperResponse::Error { ref code, .. } if code == "not_allowed"
        ));
    }
}

#[test]
#[allow(clippy::too_many_lines)]
fn scoped_tauri_capabilities_and_hub_origin_gate_are_strictly_isolated() {
    let root = Path::new(env!("CARGO_MANIFEST_DIR"));

    let default_cap: serde_json::Value = serde_json::from_str(
        &std::fs::read_to_string(root.join("capabilities/default.json")).unwrap(),
    )
    .unwrap();
    assert!(default_cap.get("windows").is_none());
    assert_eq!(default_cap["webviews"], serde_json::json!(["main"]));

    let hub_cap: serde_json::Value = serde_json::from_str(
        &std::fs::read_to_string(root.join("capabilities/hub-passkey.json")).unwrap(),
    )
    .unwrap();
    assert!(hub_cap.get("windows").is_none());
    assert_eq!(hub_cap["webviews"], serde_json::json!(["hub"]));
    assert_eq!(hub_cap["local"], serde_json::json!(false));
    assert_eq!(
        hub_cap["permissions"],
        serde_json::json!([
            "allow-passkey-status",
            "allow-passkey-create",
            "allow-passkey-get",
            "allow-install-linux-passkey-helper",
            "allow-get-status",
            "allow-sync-now",
            "allow-cli-status",
            "allow-set-cookie-consent",
            "allow-sync-cookies-now",
            "allow-launch-cookie-browser",
            "allow-set-t3-overlay",
            "allow-set-herdr-overlay",
            "allow-set-board-remote-actions",
            "allow-apply-app-theme",
            "allow-remove-app-theme",
            "allow-connect-local-hub",
            "allow-get-update-status",
            "allow-check-for-updates",
            "allow-install-app-update",
            "allow-restart-to-update"
        ])
    );
    let remote_urls = hub_cap["remote"]["urls"].as_array().unwrap();
    assert!(remote_urls.iter().any(|u| u == "https://*"));
    assert!(remote_urls.iter().any(|u| u == "http://localhost:*"));

    let prompt_cap: serde_json::Value = serde_json::from_str(
        &std::fs::read_to_string(root.join("capabilities/passkey-prompt.json")).unwrap(),
    )
    .unwrap();
    assert_eq!(prompt_cap["windows"], serde_json::json!(["passkey-prompt"]));

    // Pure IPC origin check accepts only ("hub", exact paired origin).
    let ok = hub_window::verify_ipc_origin(
        "hub",
        &Url::parse("https://hub.example.ts.net:7443/send").unwrap(),
        Some(HUB_ORIGIN),
    );
    assert_eq!(ok, Ok(HUB_ORIGIN.to_owned()));
    assert!(
        hub_window::verify_ipc_origin(
            "main",
            &Url::parse("https://hub.example.ts.net:7443/send").unwrap(),
            Some(HUB_ORIGIN),
        )
        .is_err()
    );
    // Read-only `get_update_status` is allowed on paired hub pages (e.g. `/` for the rail dot)
    // and on `main`, while write/update IPCs stay strictly gated to `/_desktop/this-machine`.
    assert_eq!(
        hub_window::verify_update_status_origin(
            "hub",
            &Url::parse("https://hub.example.ts.net:7443/").unwrap(),
            Some(HUB_ORIGIN),
        ),
        Ok(())
    );
    assert!(
        hub_window::verify_update_status_origin(
            "hub",
            &Url::parse("https://hub.example.ts.net:7443/a/demo/index.html").unwrap(),
            Some(HUB_ORIGIN),
        )
        .is_err()
    );
    assert!(
        hub_window::verify_this_machine_origin(
            "hub",
            &Url::parse("https://hub.example.ts.net:7443/").unwrap(),
            Some(HUB_ORIGIN),
        )
        .is_err()
    );
    assert!(
        hub_window::verify_ipc_origin(
            "hub",
            &Url::parse("https://evil.example/send").unwrap(),
            Some(HUB_ORIGIN),
        )
        .is_err()
    );
    for artifact in [
        "https://hub.example.ts.net:7443/a",
        "https://hub.example.ts.net:7443/a/demo/index.html",
        "https://hub.example.ts.net:7443/s",
        "https://hub.example.ts.net:7443/s/share-token/index.html",
    ] {
        assert!(
            hub_window::verify_ipc_origin("hub", &Url::parse(artifact).unwrap(), Some(HUB_ORIGIN))
                .is_err(),
            "artifact path must not pass passkey IPC origin check: {artifact}"
        );
    }

    // Strictly path-gated `/_desktop/this-machine` IPC rejects other hub paths & foreign origins.
    assert!(
        hub_window::verify_this_machine_origin(
            "hub",
            &Url::parse("https://hub.example.ts.net:7443/_desktop/this-machine").unwrap(),
            Some(HUB_ORIGIN),
        )
        .is_ok()
    );
    assert!(
        hub_window::verify_this_machine_origin(
            "hub",
            &Url::parse("https://hub.example.ts.net:7443/skills").unwrap(),
            Some(HUB_ORIGIN),
        )
        .is_err()
    );
    assert!(
        hub_window::verify_this_machine_origin(
            "hub",
            &Url::parse("https://evil.example/_desktop/this-machine").unwrap(),
            Some(HUB_ORIGIN),
        )
        .is_err()
    );
}
