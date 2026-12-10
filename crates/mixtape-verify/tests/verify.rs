//! Real cryptography end to end: keys are generated, assertions built and
//! signed here exactly as an authenticator and browser would.

use ciborium::Value;
use mixtape_core::release::{
    DelegatedSignature, Delegation, DelegationScope, FORMAT, KeyAlg, MAX_DELEGATION_TTL, Manifest,
    OwnerKey, Signature as Assertion, SignedDelegation, SignedRelease, TrustLevel,
};
use mixtape_verify::{
    Expected, ReleaseRefused, VerifyError, already_applied, encode, owner_key, owner_key_from_cose,
    verify, verify_delegation, verify_release, verify_release_at,
};
use sha2::{Digest, Sha256};

const RP: &str = "mixtape.example.com";
const ORIGIN: &str = "https://mixtape.example.com";
const CHALLENGE: &[u8] = b"release 42 digest: 0123456789abcdef0123456789abcdef";
const EXPECTED: Expected<'static> = Expected {
    rp_id: RP,
    origin: ORIGIN,
    challenge: CHALLENGE,
};
const UP_UV: u8 = 0x05;

enum Signer {
    Es256(p256::ecdsa::SigningKey),
    EdDsa(ed25519_dalek::SigningKey),
}

struct Owner {
    id: Vec<u8>,
    signer: Signer,
}

impl Owner {
    fn es256(seed: u8) -> Self {
        let secret = Sha256::digest([b'p', seed]);
        Owner {
            id: vec![seed; 16],
            signer: Signer::Es256(p256::ecdsa::SigningKey::from_slice(&secret).unwrap()),
        }
    }

    fn eddsa(seed: u8) -> Self {
        let secret: [u8; 32] = Sha256::digest([b'e', seed]).into();
        Owner {
            id: vec![seed; 32],
            signer: Signer::EdDsa(ed25519_dalek::SigningKey::from_bytes(&secret)),
        }
    }

    fn key(&self) -> OwnerKey {
        let (alg, raw) = match &self.signer {
            Signer::Es256(k) => (
                KeyAlg::Es256,
                k.verifying_key().to_sec1_point(false).as_bytes().to_vec(),
            ),
            Signer::EdDsa(k) => (KeyAlg::EdDsa, k.verifying_key().to_bytes().to_vec()),
        };
        owner_key(&self.id, alg, &raw, "").unwrap()
    }

    fn sign(&self, message: &[u8]) -> Vec<u8> {
        match &self.signer {
            Signer::Es256(k) => {
                use p256::ecdsa::signature::Signer as _;
                let sig: p256::ecdsa::Signature = k.sign(message);
                sig.to_der().as_bytes().to_vec()
            }
            Signer::EdDsa(k) => {
                use ed25519_dalek::Signer as _;
                k.sign(message).to_bytes().to_vec()
            }
        }
    }

    /// Signs `auth_data || SHA-256(client_data)` and packages the assertion.
    fn assert_raw(&self, auth_data: &[u8], client_data: &[u8]) -> Assertion {
        let mut message = auth_data.to_vec();
        message.extend_from_slice(&Sha256::digest(client_data));
        Assertion {
            credential_id: encode(&self.id),
            authenticator_data: encode(auth_data),
            client_data_json: encode(client_data),
            signature: encode(&self.sign(&message)),
        }
    }

    fn assert_with(&self, rp: &str, flags: u8, client_data: &str) -> Assertion {
        self.assert_raw(&auth_data(rp, flags), client_data.as_bytes())
    }

    fn assertion(&self) -> Assertion {
        self.assert_with(
            RP,
            UP_UV,
            &client_data("webauthn.get", CHALLENGE, ORIGIN, ""),
        )
    }
}

fn auth_data(rp: &str, flags: u8) -> Vec<u8> {
    let mut data = Sha256::digest(rp.as_bytes()).to_vec();
    data.push(flags);
    data.extend_from_slice(&7u32.to_be_bytes());
    data
}

fn client_data(type_: &str, challenge: &[u8], origin: &str, extra: &str) -> String {
    format!(
        r#"{{"type":"{type_}","challenge":"{}","origin":"{origin}"{extra}}}"#,
        encode(challenge)
    )
}

fn owners() -> Vec<Owner> {
    vec![Owner::es256(1), Owner::eddsa(2)]
}

fn check(owner: &Owner, assertion: &Assertion) -> Result<(), VerifyError> {
    verify(assertion, &[owner.key()], &EXPECTED)
}

#[test]
fn valid_assertions_pass() {
    let all = owners();
    let keys: Vec<OwnerKey> = all.iter().map(Owner::key).collect();
    for owner in &all {
        assert_eq!(verify(&owner.assertion(), &keys, &EXPECTED), Ok(()));
        let extra = r#","crossOrigin":false,"tokenBinding":{"status":"supported"}"#;
        let a = owner.assert_with(
            RP,
            UP_UV,
            &client_data("webauthn.get", CHALLENGE, ORIGIN, extra),
        );
        assert_eq!(verify(&a, &keys, &EXPECTED), Ok(()));
        // Extra flags (backup eligible/state, extensions) and trailing extension bytes are fine.
        let mut data = auth_data(RP, UP_UV | 0x18 | 0x80);
        data.extend_from_slice(&[0xa0]);
        let cd = client_data("webauthn.get", CHALLENGE, ORIGIN, "");
        assert_eq!(
            check(owner, &owner.assert_raw(&data, cd.as_bytes())),
            Ok(())
        );
    }
}

#[test]
fn padded_base64_is_tolerated() {
    for owner in &owners() {
        let mut a = owner.assertion();
        for field in [
            &mut a.credential_id,
            &mut a.authenticator_data,
            &mut a.client_data_json,
            &mut a.signature,
        ] {
            while field.len() % 4 != 0 {
                field.push('=');
            }
        }
        assert_eq!(check(owner, &a), Ok(()));
    }
}

#[test]
fn high_s_es256_signature_passes() {
    // Authenticators don't normalise s; WebAuthn accepts both forms.
    let owner = Owner::es256(3);
    let mut a = owner.assertion();
    let der = b64(&a.signature);
    let sig = p256::ecdsa::Signature::from_der(&der).unwrap();
    let (r, s) = sig.split_scalars();
    let flipped = p256::ecdsa::Signature::from_scalars(r.to_bytes(), (-*s).to_bytes()).unwrap();
    a.signature = encode(flipped.to_der().as_bytes());
    assert_ne!(a.signature, encode(&der));
    assert_eq!(check(&owner, &a), Ok(()));
}

fn b64(s: &str) -> Vec<u8> {
    use base64::Engine as _;
    base64::engine::general_purpose::URL_SAFE_NO_PAD
        .decode(s)
        .unwrap()
}

#[test]
fn wrong_type_is_rejected() {
    for owner in &owners() {
        let a = owner.assert_with(
            RP,
            UP_UV,
            &client_data("webauthn.create", CHALLENGE, ORIGIN, ""),
        );
        assert_eq!(check(owner, &a), Err(VerifyError::WrongType));
    }
}

#[test]
fn wrong_challenge_is_rejected() {
    for owner in &owners() {
        let a = owner.assert_with(
            RP,
            UP_UV,
            &client_data("webauthn.get", b"release 41", ORIGIN, ""),
        );
        assert_eq!(check(owner, &a), Err(VerifyError::WrongChallenge));
        // A padded challenge string is not the exact encoding.
        let cd = format!(
            r#"{{"type":"webauthn.get","challenge":"{}=","origin":"{ORIGIN}"}}"#,
            encode(CHALLENGE)
        );
        assert_eq!(
            check(owner, &owner.assert_with(RP, UP_UV, &cd)),
            Err(VerifyError::WrongChallenge)
        );
    }
}

#[test]
fn wrong_origin_is_rejected() {
    for owner in &owners() {
        for origin in [
            "https://evil.example.com",
            "https://mixtape.example.com:8443",
            "http://mixtape.example.com",
            "https://mixtape.example.com/",
        ] {
            let a = owner.assert_with(
                RP,
                UP_UV,
                &client_data("webauthn.get", CHALLENGE, origin, ""),
            );
            assert_eq!(check(owner, &a), Err(VerifyError::WrongOrigin), "{origin}");
        }
    }
}

#[test]
fn cross_origin_is_rejected() {
    for owner in &owners() {
        let cd = client_data("webauthn.get", CHALLENGE, ORIGIN, r#","crossOrigin":true"#);
        assert_eq!(
            check(owner, &owner.assert_with(RP, UP_UV, &cd)),
            Err(VerifyError::WrongOrigin)
        );
    }
}

#[test]
fn wrong_rp_is_rejected() {
    for owner in &owners() {
        let cd = client_data("webauthn.get", CHALLENGE, ORIGIN, "");
        let a = owner.assert_with("example.com", UP_UV, &cd);
        assert_eq!(check(owner, &a), Err(VerifyError::WrongRp));
    }
}

#[test]
fn missing_user_presence_or_verification_is_rejected() {
    for owner in &owners() {
        let cd = client_data("webauthn.get", CHALLENGE, ORIGIN, "");
        assert_eq!(
            check(owner, &owner.assert_with(RP, 0x04, &cd)),
            Err(VerifyError::NotPresent)
        );
        assert_eq!(
            check(owner, &owner.assert_with(RP, 0x00, &cd)),
            Err(VerifyError::NotPresent)
        );
        assert_eq!(
            check(owner, &owner.assert_with(RP, 0x01, &cd)),
            Err(VerifyError::NotVerified)
        );
    }
}

#[test]
fn tampered_authenticator_data_is_rejected() {
    for owner in &owners() {
        let cd = client_data("webauthn.get", CHALLENGE, ORIGIN, "");
        // Signed with UP only, then the UV flag is switched on.
        let mut a = owner.assert_with(RP, 0x01, &cd);
        let mut data = auth_data(RP, 0x01);
        data[32] |= 0x04;
        a.authenticator_data = encode(&data);
        assert_eq!(check(owner, &a), Err(VerifyError::BadSignature));
        // Counter changed.
        let mut a = owner.assertion();
        let mut data = auth_data(RP, UP_UV);
        data[36] ^= 1;
        a.authenticator_data = encode(&data);
        assert_eq!(check(owner, &a), Err(VerifyError::BadSignature));
    }
}

#[test]
fn tampered_client_data_is_rejected() {
    for owner in &owners() {
        let mut a = owner.assertion();
        a.client_data_json =
            encode(client_data("webauthn.get", b"release 43", ORIGIN, "").as_bytes());
        assert_eq!(check(owner, &a), Err(VerifyError::BadSignature));
    }
}

#[test]
fn signature_from_another_key_is_rejected() {
    let pairs = [
        (Owner::es256(1), Owner::es256(9)),
        (Owner::eddsa(2), Owner::eddsa(9)),
    ];
    for (owner, impostor) in &pairs {
        let mut a = impostor.assertion();
        a.credential_id = encode(&owner.id);
        assert_eq!(check(owner, &a), Err(VerifyError::BadSignature));
    }
}

#[test]
fn signature_of_the_wrong_algorithm_is_malformed() {
    let (es, ed) = (Owner::es256(1), Owner::eddsa(2));
    let mut a = ed.assertion();
    a.credential_id = encode(&es.id);
    assert_eq!(check(&es, &a), Err(VerifyError::Malformed("signature")));
    let mut a = es.assertion();
    a.credential_id = encode(&ed.id);
    assert!(matches!(
        check(&ed, &a),
        Err(VerifyError::Malformed("signature") | VerifyError::BadSignature)
    ));
}

#[test]
fn unknown_credential_is_rejected() {
    let owner = Owner::es256(1);
    let stranger = Owner::es256(5);
    assert_eq!(
        check(&owner, &stranger.assertion()),
        Err(VerifyError::UnknownKey)
    );
    assert_eq!(
        verify(&owner.assertion(), &[], &EXPECTED),
        Err(VerifyError::UnknownKey)
    );
}

#[test]
fn malformed_input_never_panics() {
    let garbage = [
        "",
        "!!!",
        "====",
        "a",
        "ab=c",
        "\u{0}",
        "AAAA",
        "_-_-",
        "eyJ0eXBlIjo",
        "e30",        // "{}"
        "bnVsbA",     // "null"
        "WzEsMiwzXQ", // "[1,2,3]"
    ];
    for owner in &owners() {
        let good = owner.assertion();
        let key = owner.key();
        for g in garbage {
            for field in 0..4 {
                let mut a = good.clone();
                *[
                    &mut a.credential_id,
                    &mut a.authenticator_data,
                    &mut a.client_data_json,
                    &mut a.signature,
                ][field] = g.to_string();
                assert!(verify(&a, std::slice::from_ref(&key), &EXPECTED).is_err());
            }
            let mut bad_key = key.clone();
            bad_key.public_key = g.to_string();
            assert!(verify(&good, &[bad_key], &EXPECTED).is_err());
        }
        // Every truncation of every decoded field.
        for field in 0..4 {
            let raw = {
                let a = &good;
                b64([
                    &a.credential_id,
                    &a.authenticator_data,
                    &a.client_data_json,
                    &a.signature,
                ][field])
            };
            for len in 0..raw.len() {
                let mut a = good.clone();
                *[
                    &mut a.credential_id,
                    &mut a.authenticator_data,
                    &mut a.client_data_json,
                    &mut a.signature,
                ][field] = encode(&raw[..len]);
                assert!(verify(&a, std::slice::from_ref(&key), &EXPECTED).is_err());
            }
        }
        // Validly signed but non-JSON, wrong-shape or duplicate-field client data.
        for cd in [
            &b"\xff\xfe not json"[..],
            b"{}",
            b"[]",
            br#"{"type":1,"challenge":"x","origin":"y"}"#,
            br#"{"type":"webauthn.get","type":"webauthn.get","challenge":"x","origin":"y"}"#,
        ] {
            let a = owner.assert_raw(&auth_data(RP, UP_UV), cd);
            assert_eq!(check(owner, &a), Err(VerifyError::Malformed("client data")));
        }
    }
    // A DER signature that's garbage, and a public key that's not on the curve.
    let es = Owner::es256(1);
    let mut a = es.assertion();
    a.signature = encode(&[0x30, 0x06, 0x02, 0x01, 0x00, 0x02, 0x01, 0x00]);
    assert_eq!(check(&es, &a), Err(VerifyError::Malformed("signature")));
    let mut off_curve = vec![0x04];
    off_curve.extend_from_slice(&[1u8; 64]);
    assert_eq!(
        owner_key(&es.id, KeyAlg::Es256, &off_curve, ""),
        Err(VerifyError::Malformed("public key"))
    );
    assert!(owner_key(&es.id, KeyAlg::EdDsa, &[0u8; 31], "").is_err());
}

fn cose_map(entries: Vec<(i64, Value)>) -> Vec<u8> {
    let map = Value::Map(
        entries
            .into_iter()
            .map(|(k, v)| (Value::Integer(k.into()), v))
            .collect(),
    );
    let mut out = Vec::new();
    ciborium::into_writer(&map, &mut out).unwrap();
    out
}

fn es256_cose(raw: &[u8]) -> Vec<u8> {
    cose_map(vec![
        (1, Value::Integer(2.into())),
        (3, Value::Integer((-7).into())),
        (-1, Value::Integer(1.into())),
        (-2, Value::Bytes(raw[1..33].to_vec())),
        (-3, Value::Bytes(raw[33..].to_vec())),
    ])
}

#[test]
fn cose_keys_round_trip() {
    for owner in &owners() {
        let key = owner.key();
        let raw = b64(&key.public_key);
        let cose = match key.key_alg().unwrap() {
            KeyAlg::Es256 => es256_cose(&raw),
            KeyAlg::EdDsa => cose_map(vec![
                (1, Value::Integer(1.into())),
                (3, Value::Integer((-8).into())),
                (-1, Value::Integer(6.into())),
                (-2, Value::Bytes(raw.clone())),
            ]),
            KeyAlg::Ed25519MlDsa87 => unreachable!("browser WebAuthn COSE keys are ES256 or EdDSA"),
        };
        let parsed = owner_key_from_cose(&key.credential_id, &cose, "").unwrap();
        assert_eq!(parsed, key);
        assert_eq!(verify(&owner.assertion(), &[parsed], &EXPECTED), Ok(()));
    }
}

#[test]
fn cose_keys_that_are_not_es256_or_eddsa_are_rejected() {
    let id = encode(b"id");
    let bad = VerifyError::Malformed("COSE key");
    // RS256: kty 3, alg -257, n, e.
    let rs256 = cose_map(vec![
        (1, Value::Integer(3.into())),
        (3, Value::Integer((-257).into())),
        (-1, Value::Bytes(vec![0xab; 256])),
        (-2, Value::Bytes(vec![1, 0, 1])),
    ]);
    assert_eq!(owner_key_from_cose(&id, &rs256, ""), Err(bad.clone()));

    let raw = b64(&Owner::es256(1).key().public_key);
    let good = es256_cose(&raw);
    assert!(owner_key_from_cose(&id, &good, "").is_ok());
    // P-384 curve, wrong alg, short coordinate, trailing bytes, duplicate label, not a map.
    let p384 = cose_map(vec![
        (1, Value::Integer(2.into())),
        (3, Value::Integer((-7).into())),
        (-1, Value::Integer(2.into())),
        (-2, Value::Bytes(raw[1..33].to_vec())),
        (-3, Value::Bytes(raw[33..].to_vec())),
    ]);
    let wrong_alg = cose_map(vec![
        (1, Value::Integer(2.into())),
        (3, Value::Integer((-8).into())),
        (-1, Value::Integer(1.into())),
        (-2, Value::Bytes(raw[1..33].to_vec())),
        (-3, Value::Bytes(raw[33..].to_vec())),
    ]);
    let short = cose_map(vec![
        (1, Value::Integer(2.into())),
        (3, Value::Integer((-7).into())),
        (-1, Value::Integer(1.into())),
        (-2, Value::Bytes(raw[1..32].to_vec())),
        (-3, Value::Bytes(raw[33..].to_vec())),
    ]);
    let mut trailing = good.clone();
    trailing.push(0);
    let duplicate = cose_map(vec![
        (1, Value::Integer(2.into())),
        (3, Value::Integer((-7).into())),
        (-1, Value::Integer(1.into())),
        (-2, Value::Bytes(raw[1..33].to_vec())),
        (-3, Value::Bytes(raw[33..].to_vec())),
        (1, Value::Integer(1.into())),
    ]);
    let mut array = Vec::new();
    ciborium::into_writer(&Value::Array(vec![]), &mut array).unwrap();
    for cose in [
        p384,
        wrong_alg,
        short,
        trailing,
        duplicate,
        array,
        vec![],
        vec![0xff],
        good[..10].to_vec(),
    ] {
        assert_eq!(owner_key_from_cose(&id, &cose, ""), Err(bad.clone()));
    }
    assert_eq!(
        owner_key_from_cose("!!", &good, ""),
        Err(VerifyError::Malformed("credential id"))
    );
}

/// A real assertion from a `YubiKey` 5, captured by the webauthn-rs project
/// (webauthn-rs-core 0.6.2, `core.rs`, `test_authentication`): rp id
/// `localhost`, origin `http://localhost:8080`. It was made without user
/// verification, so the full check gets as far as the UV flag; every earlier
/// step, including the signature, has passed by then.
#[test]
fn real_yubikey_assertion() {
    let challenge = [
        90, 5, 243, 254, 68, 239, 221, 101, 20, 214, 76, 60, 134, 111, 142, 26, 129, 146, 225, 144,
        135, 95, 253, 219, 18, 161, 199, 216, 251, 213, 167, 195,
    ];
    let x = [
        46, 121, 76, 233, 118, 208, 250, 74, 227, 182, 8, 145, 45, 46, 5, 9, 199, 186, 84, 83, 7,
        237, 130, 73, 16, 90, 17, 54, 33, 255, 54, 56,
    ];
    let y = [
        117, 105, 1, 23, 253, 223, 67, 135, 253, 219, 253, 223, 17, 247, 91, 197, 205, 225, 143,
        59, 47, 138, 70, 120, 74, 155, 177, 177, 166, 233, 48, 71,
    ];
    let id =
        "at-FfKGsOI21EhtCu7Vx-7t7FKkpUOyKXIkEBBD_vC-eym_AdW6Y9V8WyKxHmii11EBQEe7uFQ0bkYwb0GWmUQ";
    let mut raw = vec![0x04];
    raw.extend_from_slice(&x);
    raw.extend_from_slice(&y);
    let key = owner_key_from_cose(id, &es256_cose(&raw), "").unwrap();
    let assertion = Assertion {
        credential_id: id.to_string(),
        authenticator_data: "SZYN5YgOjGh0NBcPZHZgW4_krrmihjLHmVzzuoMdl2MBAAAAFA".to_string(),
        client_data_json: "eyJjaGFsbGVuZ2UiOiJXZ1h6X2tUdjNXVVUxa3c4aG0tT0dvR1M0WkNIWF8zYkVxSEgyUHZWcDhNIiwiY2xpZW50RXh0ZW5zaW9ucyI6e30sImhhc2hBbGdvcml0aG0iOiJTSEEtMjU2Iiwib3JpZ2luIjoiaHR0cDovL2xvY2FsaG9zdDo4MDgwIiwidHlwZSI6IndlYmF1dGhuLmdldCJ9".to_string(),
        signature: "MEYCIQDmLVOqv85cdRup4Fr8Pf9zC4AWO-XKBJqa8xPwYFCCMAIhAOiExLoyes0xipmUmq0BVlqJaCKLn_MFKG9GIDsCGq_-".to_string(),
    };
    let expected = Expected {
        rp_id: "localhost",
        origin: "http://localhost:8080",
        challenge: &challenge,
    };
    let keys = [key];
    assert_eq!(
        verify(&assertion, &keys, &expected),
        Err(VerifyError::NotVerified)
    );

    // The same capture fails on each earlier check when it's changed.
    let other = Expected {
        challenge: b"other",
        ..expected
    };
    assert_eq!(
        verify(&assertion, &keys, &other),
        Err(VerifyError::WrongChallenge)
    );
    let other = Expected {
        origin: "https://localhost:8080",
        ..expected
    };
    assert_eq!(
        verify(&assertion, &keys, &other),
        Err(VerifyError::WrongOrigin)
    );
    let other = Expected {
        rp_id: "example.com",
        ..expected
    };
    assert_eq!(verify(&assertion, &keys, &other), Err(VerifyError::WrongRp));
    let mut tampered = assertion.clone();
    tampered.authenticator_data = "SZYN5YgOjGh0NBcPZHZgW4_krrmihjLHmVzzuoMdl2MFAAAAFA".to_string();
    assert_eq!(
        verify(&tampered, &keys, &expected),
        Err(VerifyError::BadSignature)
    );
}

#[test]
fn owner_key_serde_shape() {
    let key = Owner::eddsa(2).key();
    let json = serde_json::to_value(&key).unwrap();
    assert_eq!(json["alg"], "eddsa");
    assert_eq!(serde_json::to_value(KeyAlg::Es256).unwrap(), "es256");
    assert!(!key.credential_id.contains('='));
    let back: OwnerKey = serde_json::from_value(json).unwrap();
    assert_eq!(back, key);
}

const HUB: mixtape_verify::Hub<'static> = mixtape_verify::Hub {
    origin: ORIGIN,
    rp_id: RP,
};

fn manifest_json(number: u64) -> Vec<u8> {
    serde_json::to_vec(&mixtape_core::release::Manifest {
        format: mixtape_core::release::FORMAT,
        number,
        created: 0,
        hub: ORIGIN.to_owned(),
        sources: Vec::new(),
        owner_keys: Vec::new(),
        projects: Vec::new(),
        delegations_not_before: None,
        client_builds: std::collections::BTreeMap::new(),
    })
    .unwrap()
}

/// An update labelled `label` whose manifest bytes are `bytes`, signed by `owner` for HUB.
fn update(owner: &Owner, bytes: &[u8], label: u64) -> SignedRelease {
    let digest = Sha256::digest(bytes);
    SignedRelease::owner(
        label,
        encode(bytes),
        owner.assert_with(RP, UP_UV, &client_data("webauthn.get", &digest, ORIGIN, "")),
    )
}

#[test]
fn a_signed_update_verifies() {
    let owner = Owner::es256(1);
    let bytes = manifest_json(7);
    let v = verify_release(update(&owner, &bytes, 7), &[owner.key()], &HUB).unwrap();
    assert_eq!(v.number(), 7);
    assert_eq!(v.digest(), <[u8; 32]>::from(Sha256::digest(&bytes)));
}

/// Nothing unsigned is read as a manifest: a bad label or unparseable bytes under a
/// signature that doesn't verify are refused for the signature.
#[test]
fn an_unsigned_update_is_refused_for_its_signature_before_its_manifest_is_read() {
    let owner = Owner::es256(1);
    let stranger = Owner::es256(9);
    let keys = [owner.key()];
    for (bytes, label) in [
        (manifest_json(7), 8),
        (b"not a manifest".to_vec(), 7),
        (b"{\"number\":7}".to_vec(), 7),
    ] {
        let forged = update(&stranger, &bytes, label);
        assert!(
            matches!(
                verify_release(forged, &keys, &HUB),
                Err(ReleaseRefused::Signature(VerifyError::UnknownKey))
            ),
            "{}",
            String::from_utf8_lossy(&bytes)
        );
        let mut tampered = update(&owner, &bytes, label);
        tampered.signature.as_mut().unwrap().signature = update(&owner, b"other bytes", label)
            .signature
            .unwrap()
            .signature;
        assert!(matches!(
            verify_release(tampered, &keys, &HUB),
            Err(ReleaseRefused::Signature(_))
        ));
    }
    // Signed, the same faults are reported for what they are.
    assert_eq!(
        verify_release(update(&owner, &manifest_json(7), 8), &keys, &HUB).unwrap_err(),
        ReleaseRefused::Label {
            label: 8,
            manifest: 7
        }
    );
    assert!(matches!(
        verify_release(update(&owner, b"not a manifest", 7), &keys, &HUB),
        Err(ReleaseRefused::Manifest(_))
    ));
}

/// An assertion made for an empty origin and relying party is never accepted, even one
/// that is properly signed for them.
#[test]
fn an_empty_hub_address_verifies_nothing() {
    let owner = Owner::es256(1);
    let empty = Expected {
        rp_id: "",
        origin: "",
        challenge: CHALLENGE,
    };
    let a = owner.assert_with("", UP_UV, &client_data("webauthn.get", CHALLENGE, "", ""));
    assert_eq!(verify(&a, &[owner.key()], &empty), Err(VerifyError::NoHub));
    let half = Expected {
        rp_id: RP,
        origin: "",
        challenge: CHALLENGE,
    };
    assert_eq!(
        verify(&owner.assertion(), &[owner.key()], &half),
        Err(VerifyError::NoHub)
    );
}

#[test]
fn only_the_exact_update_applied_before_is_recognised_without_a_signature() {
    let owner = Owner::es256(1);
    let bytes = manifest_json(7);
    let signed = update(&owner, &bytes, 7);
    let hex = verify_release(signed.clone(), &[owner.key()], &HUB)
        .unwrap()
        .digest_hex();
    let again = already_applied(signed.clone(), 7, &hex).unwrap();
    assert_eq!(again.number(), 7);
    assert_eq!(again.digest_hex(), hex);
    assert_eq!(
        already_applied(signed.clone(), 6, &hex).unwrap_err(),
        ReleaseRefused::NotApplied
    );
    let other = update(&owner, &manifest_json(8), 8);
    assert_eq!(
        already_applied(other, 7, &hex).unwrap_err(),
        ReleaseRefused::NotApplied
    );
}

fn manifest_with_keys(number: u64, created: u64, keys: Vec<OwnerKey>) -> Vec<u8> {
    serde_json::to_vec(&Manifest {
        format: FORMAT,
        number,
        created,
        hub: ORIGIN.to_owned(),
        sources: Vec::new(),
        owner_keys: keys,
        projects: Vec::new(),
        delegations_not_before: None,
        client_builds: std::collections::BTreeMap::new(),
    })
    .unwrap()
}

fn sign_delegation(owner: &Owner, del: &Delegation) -> SignedDelegation {
    let bytes = serde_json::to_vec(del).unwrap();
    let digest = mixtape_verify::delegation_challenge(&bytes);
    let signature = owner.assert_with(RP, UP_UV, &client_data("webauthn.get", &digest, ORIGIN, ""));
    SignedDelegation { bytes, signature }
}

fn make_delegated_release(
    owner: &Owner,
    delegate: &ed25519_dalek::SigningKey,
    del: &Delegation,
    manifest_bytes: &[u8],
    number: u64,
) -> SignedRelease {
    use ed25519_dalek::Signer as _;
    let digest: [u8; 32] = Sha256::digest(manifest_bytes).into();
    let ed_sig = delegate.sign(&digest);
    SignedRelease::delegated(
        number,
        encode(manifest_bytes),
        DelegatedSignature {
            delegation: sign_delegation(owner, del),
            signature: encode(&ed_sig.to_bytes()),
        },
    )
}

#[test]
fn valid_delegation_and_delegated_release_verify() {
    let owner = Owner::es256(1);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[7u8; 32]);
    let now = 1_700_000_000;
    let del = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(delegate.verifying_key().as_bytes()),
        delegate_alg: None,
        issued_at: now,
        expires_at: Some(now + MAX_DELEGATION_TTL),
        scope: DelegationScope::Full,
    };
    let signed_del = sign_delegation(&owner, &del);
    let keys = [owner.key()];

    let parsed = verify_delegation(&signed_del, ORIGIN, &keys, now + 100).unwrap();
    assert_eq!(parsed, del);

    let m_bytes = manifest_with_keys(2, now + 100, keys.to_vec());
    let rel = make_delegated_release(&owner, &delegate, &del, &m_bytes, 2);
    let verified = verify_release_at(&rel, ORIGIN, &keys, Some(1), now + 100, None).unwrap();
    assert_eq!(verified.number(), 2);
    assert_eq!(
        verified.trust_level(),
        TrustLevel::Delegated {
            expires_at: del.expires_at,
            scope: DelegationScope::Full,
        }
    );

    // Owner release has TrustLevel::Owner.
    let owner_rel = update(&owner, &m_bytes, 2);
    let owner_verified =
        verify_release_at(&owner_rel, ORIGIN, &keys, Some(1), now + 100, None).unwrap();
    assert_eq!(owner_verified.trust_level(), TrustLevel::Owner);
}

#[test]
fn delegation_rejects_expiry_ttl_skew_wrong_hub_and_forged_key() {
    let owner = Owner::es256(1);
    let stranger = Owner::es256(2);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[9u8; 32]);
    let pk = encode(delegate.verifying_key().as_bytes());
    let now = 1_700_000_000;
    let keys = [owner.key()];

    let base = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: pk.clone(),
        delegate_alg: None,
        issued_at: now,
        expires_at: Some(now + 3600),
        scope: DelegationScope::Full,
    };

    // Expired at exact boundary (now == expires_at) and past it.
    let s = sign_delegation(&owner, &base);
    assert_eq!(
        verify_delegation(&s, ORIGIN, &keys, base.expires_at.unwrap()).unwrap_err(),
        VerifyError::DelegationExpired
    );
    assert_eq!(
        verify_delegation(&s, ORIGIN, &keys, base.expires_at.unwrap() + 1).unwrap_err(),
        VerifyError::DelegationExpired
    );

    // Issued too far in the future (> 300s skew).
    assert!(matches!(
        verify_delegation(&s, ORIGIN, &keys, now - 301).unwrap_err(),
        VerifyError::DelegationInvalid(_)
    ));
    // Within 300s skew is accepted.
    assert!(verify_delegation(&s, ORIGIN, &keys, now - 300).is_ok());

    // TTL > the bounded maximum (one year) rejected.
    let too_long = Delegation {
        expires_at: Some(now + MAX_DELEGATION_TTL + 1),
        ..base.clone()
    };
    assert!(matches!(
        verify_delegation(&sign_delegation(&owner, &too_long), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::DelegationInvalid(_)
    ));

    // expires_at <= issued_at rejected.
    let zero_ttl = Delegation {
        expires_at: Some(now),
        ..base.clone()
    };
    assert!(matches!(
        verify_delegation(&sign_delegation(&owner, &zero_ttl), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::DelegationInvalid(_)
    ));

    // Wrong hub in payload rejected.
    let wrong_hub = Delegation {
        hub: "https://other.example.com".to_owned(),
        ..base.clone()
    };
    assert!(matches!(
        verify_delegation(&sign_delegation(&owner, &wrong_hub), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::DelegationInvalid(_)
    ));

    // Unsupported format rejected.
    let bad_format = Delegation {
        format: FORMAT + 1,
        ..base.clone()
    };
    assert!(matches!(
        verify_delegation(&sign_delegation(&owner, &bad_format), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::DelegationInvalid(_)
    ));

    // Stranger signature rejected.
    assert_eq!(
        verify_delegation(&sign_delegation(&stranger, &base), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::UnknownKey
    );
}

#[test]
fn delegated_release_refuses_key_rotation_ambiguous_and_expired_creation() {
    let owner = Owner::es256(1);
    let extra = Owner::es256(2);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[11u8; 32]);
    let other_delegate = ed25519_dalek::SigningKey::from_bytes(&[12u8; 32]);
    let now = 1_700_000_000;
    let keys = [owner.key()];
    let del = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(delegate.verifying_key().as_bytes()),
        delegate_alg: None,
        issued_at: now,
        expires_at: Some(now + 3600),
        scope: DelegationScope::Full,
    };

    // Key rotation (adding or changing keys) in delegated release is refused.
    let m_rotate = manifest_with_keys(2, now + 10, vec![owner.key(), extra.key()]);
    let rotate_rel = make_delegated_release(&owner, &delegate, &del, &m_rotate, 2);
    assert_eq!(
        verify_release_at(&rotate_rel, ORIGIN, &keys, Some(1), now + 10, None).unwrap_err(),
        ReleaseRefused::DelegatedKeyChange
    );

    // Signed by wrong Ed25519 delegate key is refused.
    let m2 = manifest_with_keys(2, now + 10, keys.to_vec());
    let wrong_del = make_delegated_release(&owner, &other_delegate, &del, &m2, 2);
    assert_eq!(
        verify_release_at(&wrong_del, ORIGIN, &keys, Some(1), now + 10, None).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::BadSignature)
    );

    // Manifest created after delegation.expires_at is refused even if checked earlier.
    let m_late = manifest_with_keys(2, del.expires_at.unwrap() + 1, keys.to_vec());
    let late_rel = make_delegated_release(&owner, &delegate, &del, &m_late, 2);
    assert_eq!(
        verify_release_at(&late_rel, ORIGIN, &keys, Some(1), now + 10, None).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::DelegationExpired)
    );

    // Both signature and delegated set -> AmbiguousSignature.
    let mut both = update(&owner, &m2, 2);
    both.delegated = make_delegated_release(&owner, &delegate, &del, &m2, 2).delegated;
    assert_eq!(
        verify_release_at(&both, ORIGIN, &keys, Some(1), now + 10, None).unwrap_err(),
        ReleaseRefused::AmbiguousSignature
    );

    // Neither signature nor delegated set -> AmbiguousSignature.
    let neither = SignedRelease {
        number: 2,
        manifest: encode(&m2),
        signature: None,
        delegated: None,
    };
    assert_eq!(
        verify_release_at(&neither, ORIGIN, &keys, Some(1), now + 10, None).unwrap_err(),
        ReleaseRefused::AmbiguousSignature
    );
}

#[test]
fn l7_domain_separation_rejects_bare_sha256_and_unknown_delegation_fields() {
    let owner = Owner::es256(1);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[21u8; 32]);
    let now = 1_700_000_000;
    let keys = [owner.key()];
    let del = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(delegate.verifying_key().as_bytes()),
        delegate_alg: None,
        issued_at: now,
        expires_at: Some(now + 3600),
        scope: DelegationScope::Full,
    };
    let bytes = serde_json::to_vec(&del).unwrap();

    // Signing bare SHA-256(bytes) without the domain separation prefix MUST fail.
    let bare_digest = Sha256::digest(&bytes);
    let bare_sig = owner.assert_with(
        RP,
        UP_UV,
        &client_data("webauthn.get", &bare_digest, ORIGIN, ""),
    );
    let bare_del = SignedDelegation {
        bytes,
        signature: bare_sig,
    };
    assert_eq!(
        verify_delegation(&bare_del, ORIGIN, &keys, now + 10).unwrap_err(),
        VerifyError::WrongChallenge
    );

    // Unknown field inside signed delegation payload MUST fail (`deny_unknown_fields`).
    let extra_bytes = format!(
        r#"{{"format":1,"hub":"{ORIGIN}","delegate_public_key":"{}","issued_at":{now},"expires_at":{},"scope":"full","admin":true}}"#,
        encode(delegate.verifying_key().as_bytes()),
        now + 3600
    )
    .into_bytes();
    let extra_digest = mixtape_verify::delegation_challenge(&extra_bytes);
    let extra_sig = owner.assert_with(
        RP,
        UP_UV,
        &client_data("webauthn.get", &extra_digest, ORIGIN, ""),
    );
    let extra_del = SignedDelegation {
        bytes: extra_bytes,
        signature: extra_sig,
    };
    assert_eq!(
        verify_delegation(&extra_del, ORIGIN, &keys, now + 10).unwrap_err(),
        VerifyError::DelegationInvalid("malformed payload")
    );
}

#[test]
fn m4_revocation_epoch_rejects_earlier_delegations() {
    let owner = Owner::es256(1);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[22u8; 32]);
    let now = 1_700_000_000;
    let keys = [owner.key()];
    let del = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(delegate.verifying_key().as_bytes()),
        delegate_alg: None,
        issued_at: now,
        expires_at: Some(now + 3600),
        scope: DelegationScope::Full,
    };
    let m2 = manifest_with_keys(2, now + 10, keys.to_vec());
    let rel = make_delegated_release(&owner, &delegate, &del, &m2, 2);

    // Cutoff after issued_at -> DelegationRevoked!
    assert_eq!(
        verify_release_at(&rel, ORIGIN, &keys, Some(1), now + 10, Some(now + 1)).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::DelegationRevoked)
    );
    // Cutoff equal to issued_at -> still valid.
    assert!(verify_release_at(&rel, ORIGIN, &keys, Some(1), now + 10, Some(now)).is_ok());
}

#[test]
fn l1_already_applied_preserves_real_trust_level_and_m5_verify_stored_allows_expired_serving() {
    let owner = Owner::es256(1);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[23u8; 32]);
    let now = 1_700_000_000;
    let keys = [owner.key()];
    let del = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(delegate.verifying_key().as_bytes()),
        delegate_alg: None,
        issued_at: now,
        expires_at: Some(now + 3600),
        scope: DelegationScope::Full,
    };
    let m2 = manifest_with_keys(2, now + 10, keys.to_vec());
    let del_rel = make_delegated_release(&owner, &delegate, &del, &m2, 2);
    let verified = verify_release_at(&del_rel, ORIGIN, &keys, Some(1), now + 10, None).unwrap();

    // L1: already_applied must preserve TrustLevel::Delegated (never upgrade to Owner).
    let reapplied = already_applied(del_rel.clone(), 2, &verified.digest_hex()).unwrap();
    assert_eq!(
        reapplied.trust_level(),
        TrustLevel::Delegated {
            expires_at: del.expires_at,
            scope: DelegationScope::Full,
        }
    );

    // Owner release still yields TrustLevel::Owner.
    let owner_rel = update(&owner, &m2, 2);
    let owner_v = verify_release_at(&owner_rel, ORIGIN, &keys, Some(1), now + 10, None).unwrap();
    let owner_re = already_applied(owner_rel, 2, &owner_v.digest_hex()).unwrap();
    assert_eq!(owner_re.trust_level(), TrustLevel::Owner);

    // M5: verify_stored_release verifies full signature chain + TTL <= one year without wall-clock expiry,
    // while still rejecting a forged signature or over-long TTL.
    let stored = mixtape_verify::verify_stored_release(&del_rel, ORIGIN, &keys, Some(1)).unwrap();
    assert_eq!(stored.number(), 2);
    let oversized_delegation = Delegation {
        expires_at: Some(now + MAX_DELEGATION_TTL + 1),
        ..del
    };
    let oversized_release =
        make_delegated_release(&owner, &delegate, &oversized_delegation, &m2, 2);
    assert!(
        mixtape_verify::verify_stored_release(&oversized_release, ORIGIN, &keys, Some(1)).is_err(),
        "verify_stored_release must still enforce MAX_DELEGATION_TTL"
    );
}

#[test]
fn every_lifetime_preset_verifies_and_never_expiring_delegations_end_only_by_revocation() {
    use mixtape_core::release::DelegationLifetime;
    let owner = Owner::es256(1);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[31u8; 32]);
    let now = 1_700_000_000;
    let keys = [owner.key()];
    for lifetime in DelegationLifetime::ALL {
        let del = Delegation {
            format: FORMAT,
            hub: ORIGIN.to_owned(),
            delegate_public_key: encode(delegate.verifying_key().as_bytes()),
            delegate_alg: None,
            issued_at: now,
            expires_at: lifetime.ttl_secs().map(|t| now + t),
            scope: DelegationScope::Full,
        };
        let signed = sign_delegation(&owner, &del);
        assert_eq!(
            verify_delegation(&signed, ORIGIN, &keys, now + 60).unwrap(),
            del,
            "{lifetime:?}"
        );
        let m2 = manifest_with_keys(2, now + 60, keys.to_vec());
        let rel = make_delegated_release(&owner, &delegate, &del, &m2, 2);
        let verified = verify_release_at(&rel, ORIGIN, &keys, Some(1), now + 60, None).unwrap();
        assert_eq!(
            verified.trust_level(),
            TrustLevel::Delegated {
                expires_at: del.expires_at,
                scope: DelegationScope::Full,
            }
        );
        let applied = already_applied(rel, 2, &verified.digest_hex()).unwrap();
        assert_eq!(applied.trust_level(), verified.trust_level());
    }

    // A bounded expiry past the one-year maximum is still refused, by the client and by
    // the hub's check of stored updates.
    let too_long = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(delegate.verifying_key().as_bytes()),
        delegate_alg: None,
        issued_at: now,
        expires_at: Some(now + 400 * 86_400),
        scope: DelegationScope::Full,
    };
    assert!(matches!(
        verify_delegation(&sign_delegation(&owner, &too_long), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::DelegationInvalid(_)
    ));
    let m2 = manifest_with_keys(2, now + 60, keys.to_vec());
    let long_rel = make_delegated_release(&owner, &delegate, &too_long, &m2, 2);
    assert!(mixtape_verify::verify_stored_release(&long_rel, ORIGIN, &keys, Some(1)).is_err());

    // A never-expiring delegation still verifies years later, and a manifest created long
    // after issue is fine...
    let never = Delegation {
        expires_at: None,
        ..too_long
    };
    let later = now + 10 * 365 * 86_400;
    let m_late = manifest_with_keys(2, later, keys.to_vec());
    let never_rel = make_delegated_release(&owner, &delegate, &never, &m_late, 2);
    assert!(verify_release_at(&never_rel, ORIGIN, &keys, Some(1), later, None).is_ok());
    // ...but is still refused when issued in the future (clock skew)...
    assert!(matches!(
        verify_delegation(&sign_delegation(&owner, &never), ORIGIN, &keys, now - 301).unwrap_err(),
        VerifyError::DelegationInvalid(_)
    ));
    // ...and is ended by an owner-signed revocation epoch after its issue (Lock now).
    assert_eq!(
        verify_release_at(&never_rel, ORIGIN, &keys, Some(1), later, Some(now + 1)).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::DelegationRevoked)
    );
    assert_eq!(
        mixtape_verify::verify_delegation_at(
            &sign_delegation(&owner, &never),
            ORIGIN,
            &keys,
            later,
            Some(now + 1)
        )
        .unwrap_err(),
        VerifyError::DelegationRevoked
    );

    // An explicit `null` reads as no expiry too, but only because the owner signed it.
    let null_bytes = format!(
        r#"{{"format":1,"hub":"{ORIGIN}","delegate_public_key":"{}","issued_at":{now},"expires_at":null,"scope":"full"}}"#,
        encode(delegate.verifying_key().as_bytes()),
    )
    .into_bytes();
    let stranger = Owner::es256(2);
    let digest = mixtape_verify::delegation_challenge(&null_bytes);
    let forged = SignedDelegation {
        bytes: null_bytes,
        signature: stranger.assert_with(
            RP,
            UP_UV,
            &client_data("webauthn.get", &digest, ORIGIN, ""),
        ),
    };
    assert_eq!(
        verify_delegation(&forged, ORIGIN, &keys, now).unwrap_err(),
        VerifyError::UnknownKey
    );
}

/// Decision 0108: a full-scope, never-expiring delegation carries a newly paired machine's
/// first update, but never a change to the owner keys, and Pause's revocation epoch ends it.
#[test]
fn a_full_delegation_signs_the_first_update_but_never_a_key_change() {
    use ed25519_dalek::Signer as _;
    let owner = Owner::es256(1);
    let extra = Owner::es256(2);
    let delegate = ed25519_dalek::SigningKey::from_bytes(&[41u8; 32]);
    let now = 1_700_000_000;
    let keys = [owner.key()];
    let full = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(delegate.verifying_key().as_bytes()),
        delegate_alg: None,
        issued_at: now,
        expires_at: None,
        scope: DelegationScope::Full,
    };
    assert_eq!(
        verify_delegation(&sign_delegation(&owner, &full), ORIGIN, &keys, now + 5).unwrap(),
        full
    );

    // Update 1 on a machine that has applied nothing yet.
    let m1 = manifest_with_keys(1, now + 10, keys.to_vec());
    let first = make_delegated_release(&owner, &delegate, &full, &m1, 1);
    let verified = verify_release_at(&first, ORIGIN, &keys, None, now + 10, None).unwrap();
    assert_eq!(
        verified.trust_level(),
        TrustLevel::Delegated {
            expires_at: None,
            scope: DelegationScope::Full,
        }
    );
    let applied = already_applied(first, 1, &verified.digest_hex()).unwrap();
    assert_eq!(applied.trust_level(), verified.trust_level());

    // Legacy pre-0108 routine-only delegations are retired and refused cleanly.
    let legacy_bytes = format!(
        r#"{{"format":1,"hub":"{ORIGIN}","delegate_public_key":"{}","issued_at":{now},"expires_at":null,"scope":"routine-only"}}"#,
        encode(delegate.verifying_key().as_bytes()),
    )
    .into_bytes();
    let legacy_digest = mixtape_verify::delegation_challenge(&legacy_bytes);
    let legacy_signed = SignedDelegation {
        bytes: legacy_bytes,
        signature: owner.assert_with(
            RP,
            UP_UV,
            &client_data("webauthn.get", &legacy_digest, ORIGIN, ""),
        ),
    };
    assert_eq!(
        verify_delegation(&legacy_signed, ORIGIN, &keys, now + 5).unwrap_err(),
        VerifyError::DelegationInvalid(
            "retired routine-only scope; resume background sync with your passkey"
        )
    );
    let legacy_rel = SignedRelease::delegated(
        1,
        encode(&m1),
        DelegatedSignature {
            delegation: legacy_signed,
            signature: encode(&delegate.sign(&Sha256::digest(&m1)).to_bytes()),
        },
    );
    assert_eq!(
        verify_release_at(&legacy_rel, ORIGIN, &keys, None, now + 10, None).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::DelegationInvalid(
            "retired routine-only scope; resume background sync with your passkey"
        ))
    );

    // Adding a passkey (or removing one) always needs the owner's own signature, first
    // update or not.
    for last in [None, Some(1)] {
        let m_keys = manifest_with_keys(2, now + 10, vec![owner.key(), extra.key()]);
        let rel = make_delegated_release(&owner, &delegate, &full, &m_keys, 2);
        assert_eq!(
            verify_release_at(&rel, ORIGIN, &keys, last, now + 10, None).unwrap_err(),
            ReleaseRefused::DelegatedKeyChange
        );
    }

    // A full delegation signed by a key this machine doesn't trust is refused.
    let stranger_del = sign_delegation(&extra, &full);
    assert_eq!(
        verify_delegation(&stranger_del, ORIGIN, &keys, now).unwrap_err(),
        VerifyError::UnknownKey
    );
    // So is one for another hub.
    let elsewhere = Delegation {
        hub: "https://other.example.ts.net".to_owned(),
        ..full.clone()
    };
    assert!(verify_delegation(&sign_delegation(&owner, &elsewhere), ORIGIN, &keys, now).is_err());

    // Pause sync advances the revocation epoch past its issue: refused from then on.
    let m2 = manifest_with_keys(2, now + 20, keys.to_vec());
    let later = make_delegated_release(&owner, &delegate, &full, &m2, 2);
    assert_eq!(
        verify_release_at(&later, ORIGIN, &keys, Some(1), now + 20, Some(now + 1)).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::DelegationRevoked)
    );
}

fn hybrid_delegate_keys(
    ed_seed: [u8; 32],
    pq_seed: [u8; 32],
) -> (ed25519_dalek::SigningKey, Vec<u8>) {
    use ml_dsa::{Keypair as _, MlDsa87, Seed, SigningKey as MlDsaSigningKey};
    let ed = ed25519_dalek::SigningKey::from_bytes(&ed_seed);
    let pq = MlDsaSigningKey::<MlDsa87>::from_seed(&Seed::from(pq_seed));
    let mut raw = Vec::with_capacity(mixtape_core::release::HYBRID_ML_DSA_87_PUBLIC_KEY_LEN);
    raw.extend_from_slice(ed.verifying_key().as_bytes());
    raw.extend_from_slice(pq.verifying_key().encode().as_slice());
    (ed, raw)
}

fn hybrid_sign_bytes(ed: &ed25519_dalek::SigningKey, pq_seed: [u8; 32], msg: &[u8]) -> Vec<u8> {
    use ed25519_dalek::Signer as _;
    use ml_dsa::{ExpandedSigningKey, MlDsa87, Seed};
    let ed_sig = ed.sign(msg);
    let pq_sk = ExpandedSigningKey::<MlDsa87>::from_seed(&Seed::from(pq_seed));
    let pq_sig = pq_sk
        .sign_deterministic(msg, mixtape_core::release::ML_DSA_RELEASE_CONTEXT)
        .unwrap();
    let mut out = Vec::with_capacity(mixtape_core::release::HYBRID_ML_DSA_87_SIGNATURE_LEN);
    out.extend_from_slice(&ed_sig.to_bytes());
    out.extend_from_slice(pq_sig.encode().as_slice());
    out
}

fn make_hybrid_delegated_release(
    owner: &Owner,
    ed: &ed25519_dalek::SigningKey,
    pq_seed: [u8; 32],
    del: &Delegation,
    manifest_bytes: &[u8],
    number: u64,
) -> SignedRelease {
    let digest: [u8; 32] = Sha256::digest(manifest_bytes).into();
    let sig = hybrid_sign_bytes(ed, pq_seed, &digest);
    SignedRelease::delegated(
        number,
        encode(manifest_bytes),
        DelegatedSignature {
            delegation: sign_delegation(owner, del),
            signature: encode(&sig),
        },
    )
}

#[test]
fn hybrid_ed25519_mldsa87_delegation_and_release_verify_and_fail_closed() {
    let owner = Owner::es256(1);
    let ed_seed = [51u8; 32];
    let pq_seed = [52u8; 32];
    let (ed, hybrid_pk) = hybrid_delegate_keys(ed_seed, pq_seed);
    let now = 1_700_000_000;
    let keys = [owner.key()];

    let del = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(&hybrid_pk),
        delegate_alg: Some(KeyAlg::Ed25519MlDsa87.name().to_owned()),
        issued_at: now,
        expires_at: None,
        scope: DelegationScope::Full,
    };

    // Valid hybrid delegation and release verify cleanly.
    let signed_del = sign_delegation(&owner, &del);
    let parsed = verify_delegation(&signed_del, ORIGIN, &keys, now + 10).unwrap();
    assert_eq!(parsed, del);
    assert_eq!(parsed.delegate_key_alg(), Some(KeyAlg::Ed25519MlDsa87));

    let m1 = manifest_with_keys(1, now + 10, keys.to_vec());
    let rel = make_hybrid_delegated_release(&owner, &ed, pq_seed, &del, &m1, 1);
    let verified = verify_release_at(&rel, ORIGIN, &keys, None, now + 10, None).unwrap();
    assert_eq!(verified.number(), 1);
    assert_eq!(
        verified.trust_level(),
        TrustLevel::Delegated {
            expires_at: None,
            scope: DelegationScope::Full,
        }
    );
    let stored = mixtape_verify::verify_stored_release(&rel, ORIGIN, &keys, None).unwrap();
    assert_eq!(stored.number(), 1);

    // Corrupting 1 bit of the Ed25519 half fails with BadSignature.
    let mut bad_ed_rel = rel.clone();
    let mut raw_sig = b64(&bad_ed_rel.delegated.as_ref().unwrap().signature);
    raw_sig[17] ^= 0x04;
    bad_ed_rel.delegated.as_mut().unwrap().signature = encode(&raw_sig);
    assert_eq!(
        verify_release_at(&bad_ed_rel, ORIGIN, &keys, None, now + 10, None).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::BadSignature)
    );

    // Corrupting 1 bit of the ML-DSA-87 half (challenge, response, or hint) fails with BadSignature.
    for offset in [
        mixtape_core::release::ED25519_SIGNATURE_LEN,
        mixtape_core::release::ED25519_SIGNATURE_LEN + 500,
        mixtape_core::release::HYBRID_ML_DSA_87_SIGNATURE_LEN - 1,
    ] {
        let mut bad_pq_rel = rel.clone();
        let mut raw_sig = b64(&bad_pq_rel.delegated.as_ref().unwrap().signature);
        raw_sig[offset] ^= 0x01;
        bad_pq_rel.delegated.as_mut().unwrap().signature = encode(&raw_sig);
        assert_eq!(
            verify_release_at(&bad_pq_rel, ORIGIN, &keys, None, now + 10, None).unwrap_err(),
            ReleaseRefused::Signature(VerifyError::BadSignature),
            "bit flip at offset {offset} must fail with BadSignature"
        );
    }

    // Wrong-length hybrid signature (e.g. truncated to classical 64-byte Ed25519 sig) fails.
    let mut truncated_sig_rel = rel;
    let raw_sig = b64(&truncated_sig_rel.delegated.as_ref().unwrap().signature);
    truncated_sig_rel.delegated.as_mut().unwrap().signature = encode(&raw_sig[..64]);
    assert_eq!(
        verify_release_at(&truncated_sig_rel, ORIGIN, &keys, None, now + 10, None).unwrap_err(),
        ReleaseRefused::Signature(VerifyError::Malformed("signature"))
    );
}

#[test]
fn hybrid_delegation_rejects_algorithm_downgrade_and_mismatch() {
    let owner = Owner::es256(1);
    let (ed, hybrid_pk) = hybrid_delegate_keys([53u8; 32], [54u8; 32]);
    let now = 1_700_000_000;
    let keys = [owner.key()];
    let del = Delegation {
        format: FORMAT,
        hub: ORIGIN.to_owned(),
        delegate_public_key: encode(&hybrid_pk),
        delegate_alg: Some(KeyAlg::Ed25519MlDsa87.name().to_owned()),
        issued_at: now,
        expires_at: None,
        scope: DelegationScope::Full,
    };

    // 1. delegate_alg: None (classical Ed25519) with 2624-byte hybrid key.
    let downgrade_alg = Delegation {
        delegate_alg: None,
        ..del.clone()
    };
    assert_eq!(
        verify_delegation(&sign_delegation(&owner, &downgrade_alg), ORIGIN, &keys, now)
            .unwrap_err(),
        VerifyError::Malformed("public key")
    );

    // 2. delegate_alg: Some("ed25519+ml-dsa-87") with 32-byte classical key.
    let short_pk = Delegation {
        delegate_public_key: encode(ed.verifying_key().as_bytes()),
        ..del.clone()
    };
    assert_eq!(
        verify_delegation(&sign_delegation(&owner, &short_pk), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::Malformed("public key")
    );

    // 3. delegate_alg: Some("es256") is refused as a delegate algorithm.
    let es256_del = Delegation {
        delegate_alg: Some(KeyAlg::Es256.name().to_owned()),
        ..del.clone()
    };
    assert_eq!(
        verify_delegation(&sign_delegation(&owner, &es256_del), ORIGIN, &keys, now).unwrap_err(),
        VerifyError::DelegationInvalid("unsupported delegate algorithm")
    );

    // 4. Unknown delegate_alg is refused.
    let unknown_alg_del = Delegation {
        delegate_alg: Some("ml-dsa-44".to_owned()),
        ..del.clone()
    };
    assert_eq!(
        verify_delegation(
            &sign_delegation(&owner, &unknown_alg_del),
            ORIGIN,
            &keys,
            now
        )
        .unwrap_err(),
        VerifyError::DelegationInvalid("unsupported delegate algorithm")
    );
}

#[test]
fn hybrid_owner_key_verifies_webauthn_assertion_shape() {
    let ed_seed = [61u8; 32];
    let pq_seed = [62u8; 32];
    let (ed, hybrid_pk) = hybrid_delegate_keys(ed_seed, pq_seed);
    let key = owner_key(b"pq-cred", KeyAlg::Ed25519MlDsa87, &hybrid_pk, "PQ Key").unwrap();
    assert_eq!(key.alg, "ed25519+ml-dsa-87");
    assert_eq!(key.key_alg(), Some(KeyAlg::Ed25519MlDsa87));

    let auth_data = auth_data(RP, UP_UV);
    let cd = client_data("webauthn.get", EXPECTED.challenge, ORIGIN, "");
    let mut message = auth_data.clone();
    message.extend_from_slice(&Sha256::digest(&cd));
    let sig = hybrid_sign_bytes(&ed, pq_seed, &message);

    let assertion = mixtape_core::release::Signature {
        credential_id: key.credential_id.clone(),
        authenticator_data: encode(&auth_data),
        client_data_json: encode(cd.as_bytes()),
        signature: encode(&sig),
    };
    assert_eq!(
        verify(&assertion, std::slice::from_ref(&key), &EXPECTED),
        Ok(())
    );

    let mut flipped = sig;
    flipped[mixtape_core::release::ED25519_SIGNATURE_LEN + 10] ^= 0x01;
    let bad = mixtape_core::release::Signature {
        signature: encode(&flipped),
        ..assertion
    };
    assert_eq!(
        verify(&bad, &[key], &EXPECTED),
        Err(VerifyError::BadSignature)
    );
}
