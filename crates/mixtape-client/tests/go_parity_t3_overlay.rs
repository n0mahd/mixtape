//! Golden cryptographic & wire parity vectors for `mixtape-client::t3_overlay::crypto`
//! (`testdata/go-parity/t3_overlay.json`).
//!
//! All seeds, challenges, instances, and payloads here are 100% synthetic deterministic
//! test fixtures used to prove byte-for-byte bidirectional Rust <-> Go compatibility.
//!
//! Run `cargo test -p mixtape-client --test go_parity_t3_overlay --locked` to verify the
//! committed golden vectors.
//!
//! To regenerate `testdata/go-parity/t3_overlay.json`:
//! `cargo test -p mixtape-client --test go_parity_t3_overlay generate_t3_overlay_golden_vector -- --ignored`

use std::path::{Path, PathBuf};

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use mixtape_client::t3_overlay::crypto::{
    ML_DSA_44_SPKI_PREFIX, OverlayIdentity, SEED_LEN, SPKI_DER_LEN, VERIFYING_KEY_LEN,
    compute_fingerprint, encode_spki_der, handshake_proof_payload, response_proof_payload,
    sha256_hex, valid_challenge, verify_proof,
};
use ml_dsa::{Keypair as _, MlDsa44, Seed, SigningKey};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};
use zeroize::Zeroizing;

#[derive(Debug, Serialize, Deserialize)]
struct T3OverlayFixture {
    schema_version: u32,
    synthetic_only: bool,
    algorithm: String,
    oid: String,
    context_hex: String,
    seed_hex: String,
    raw_verifying_key_len: usize,
    spki_prefix_hex: String,
    spki_der_len: usize,
    spki_der_b64url: String,
    fingerprint: String,
    challenge: String,
    instance: String,
    handshake: HandshakeVector,
    response: ResponseVector,
    negative_cases: NegativeCases,
}

#[derive(Debug, Serialize, Deserialize)]
struct HandshakeVector {
    payload_utf8: String,
    signature_b64url: String,
    signature_len: usize,
}

#[derive(Debug, Serialize, Deserialize)]
struct ResponseVector {
    url: String,
    status: u16,
    content_type: String,
    body_utf8: String,
    body_sha256_hex: String,
    payload_utf8: String,
    signature_b64url: String,
    signature_len: usize,
}

#[derive(Debug, Serialize, Deserialize)]
struct NegativeCases {
    tampered_payload_utf8: String,
    flipped_signature_b64url: String,
    wrong_prefix_spki_b64url: String,
}

fn fixture_path() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../testdata/go-parity/t3_overlay.json")
}

fn to_hex(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        let _ = write!(out, "{b:02x}");
    }
    out
}

fn from_hex(s: &str) -> Vec<u8> {
    assert!(s.len().is_multiple_of(2), "odd hex length");
    (0..s.len())
        .step_by(2)
        .map(|i| u8::from_str_radix(&s[i..i + 2], 16).expect("valid hex"))
        .collect()
}

fn build_fixture() -> T3OverlayFixture {
    let seed_arr: [u8; SEED_LEN] =
        Sha256::digest(b"mixtape-go-parity-t3-overlay-mldsa44-v1").into();
    let seed_zero = Zeroizing::new(seed_arr);
    let identity = OverlayIdentity::from_seed(&seed_zero).expect("identity from seed");

    let signing = SigningKey::<MlDsa44>::from_seed(&Seed::from(seed_arr));
    let vk_raw = signing.verifying_key().encode();
    assert_eq!(vk_raw.as_slice().len(), VERIFYING_KEY_LEN);
    let spki = encode_spki_der(vk_raw.as_slice());
    assert_eq!(spki.len(), SPKI_DER_LEN);
    let spki_b64url = URL_SAFE_NO_PAD.encode(&spki);
    assert_eq!(spki_b64url, identity.public_key_b64url());

    let fingerprint = compute_fingerprint(&spki_b64url);
    assert_eq!(fingerprint, identity.fingerprint());

    let challenge = "0123456789abcdef0123456789abcdef".to_owned();
    assert!(valid_challenge(&challenge));
    let instance = "11111111-2222-4333-8444-555555555555".to_owned();

    let hs_payload = handshake_proof_payload(&challenge, &instance);
    let hs_sig = signing
        .expanded_key()
        .sign_deterministic(&hs_payload, b"")
        .expect("sign handshake");
    let hs_sig_bytes = hs_sig.encode();
    let hs_sig_b64url = URL_SAFE_NO_PAD.encode(hs_sig_bytes.as_slice());

    // Include `&` in URL and `<` / `>` in HTML to verify Go SetEscapeHTML(false) parity.
    let url = "/?tab=skills&view=compact".to_owned();
    let status = 200u16;
    let content_type = "text/html; charset=utf-8".to_owned();
    let body_utf8 = "<html><body>mixtape-overlay-parity-v1</body></html>".to_owned();
    let body_sha256_hex = sha256_hex(body_utf8.as_bytes());
    let resp_payload = response_proof_payload(
        &challenge,
        &instance,
        &url,
        status,
        &content_type,
        &body_sha256_hex,
    );
    let resp_sig = signing
        .expanded_key()
        .sign_deterministic(&resp_payload, b"")
        .expect("sign response");
    let resp_sig_bytes = resp_sig.encode();
    let resp_sig_b64url = URL_SAFE_NO_PAD.encode(resp_sig_bytes.as_slice());

    let mut flipped_sig = hs_sig_bytes.as_slice().to_vec();
    flipped_sig[42] ^= 0x01;
    let mut wrong_spki = spki;
    wrong_spki[16] ^= 0x01;

    T3OverlayFixture {
        schema_version: 1,
        synthetic_only: true,
        algorithm: "ML-DSA-44".to_owned(),
        oid: "2.16.840.1.101.3.4.3.17".to_owned(),
        context_hex: String::new(),
        seed_hex: to_hex(&seed_arr),
        raw_verifying_key_len: VERIFYING_KEY_LEN,
        spki_prefix_hex: to_hex(&ML_DSA_44_SPKI_PREFIX),
        spki_der_len: SPKI_DER_LEN,
        spki_der_b64url: spki_b64url,
        fingerprint,
        challenge,
        instance,
        handshake: HandshakeVector {
            payload_utf8: String::from_utf8(hs_payload).expect("utf8"),
            signature_b64url: hs_sig_b64url,
            signature_len: hs_sig_bytes.as_slice().len(),
        },
        response: ResponseVector {
            url,
            status,
            content_type,
            body_utf8,
            body_sha256_hex,
            payload_utf8: String::from_utf8(resp_payload).expect("utf8"),
            signature_b64url: resp_sig_b64url,
            signature_len: resp_sig_bytes.as_slice().len(),
        },
        negative_cases: NegativeCases {
            tampered_payload_utf8:
                r#"["t3code-frontend-v1","0123456789abcdef0123456789abcdef","11111111-2222-4333-8444-555555555556",null,null,null,null]"#
                    .to_owned(),
            flipped_signature_b64url: URL_SAFE_NO_PAD.encode(&flipped_sig),
            wrong_prefix_spki_b64url: URL_SAFE_NO_PAD.encode(&wrong_spki),
        },
    }
}

#[test]
#[ignore = "run explicitly to regenerate testdata/go-parity/t3_overlay.json"]
fn generate_t3_overlay_golden_vector() {
    let fixture = build_fixture();
    let path = fixture_path();
    std::fs::create_dir_all(path.parent().expect("parent")).expect("mkdir");
    let mut json = serde_json::to_string_pretty(&fixture).expect("serialize");
    json.push('\n');
    std::fs::write(&path, json).expect("write t3_overlay.json");
}

#[test]
fn committed_t3_overlay_golden_vectors_verify() {
    let raw =
        std::fs::read_to_string(fixture_path()).expect("read testdata/go-parity/t3_overlay.json");
    let f: T3OverlayFixture = serde_json::from_str(&raw).expect("parse t3_overlay.json");
    assert_eq!(f.schema_version, 1);
    assert!(f.synthetic_only);
    assert_eq!(f.spki_der_len, SPKI_DER_LEN);
    assert_eq!(from_hex(&f.spki_prefix_hex), ML_DSA_44_SPKI_PREFIX);

    // Derive OverlayIdentity from seed and verify exact SPKI + fingerprint parity.
    let seed_vec = from_hex(&f.seed_hex);
    let seed_arr: [u8; SEED_LEN] = seed_vec.try_into().expect("32-byte seed");
    let id = OverlayIdentity::from_seed(&Zeroizing::new(seed_arr)).expect("from_seed");
    assert_eq!(id.public_key_b64url(), f.spki_der_b64url);
    assert_eq!(id.fingerprint(), f.fingerprint);
    assert_eq!(compute_fingerprint(&f.spki_der_b64url), f.fingerprint);

    let spki_bytes = URL_SAFE_NO_PAD
        .decode(&f.spki_der_b64url)
        .expect("decode spki");
    assert_eq!(spki_bytes.len(), SPKI_DER_LEN);
    assert_eq!(
        &spki_bytes[..ML_DSA_44_SPKI_PREFIX.len()],
        &ML_DSA_44_SPKI_PREFIX
    );

    // Handshake proof payload & ML-DSA-44 signature (empty context).
    assert!(valid_challenge(&f.challenge));
    let expected_hs = handshake_proof_payload(&f.challenge, &f.instance);
    assert_eq!(expected_hs, f.handshake.payload_utf8.as_bytes());
    assert!(verify_proof(
        &f.spki_der_b64url,
        f.handshake.payload_utf8.as_bytes(),
        &f.handshake.signature_b64url
    ));

    // Response proof payload & ML-DSA-44 signature (empty context, unescaped `&`).
    assert_eq!(
        sha256_hex(f.response.body_utf8.as_bytes()),
        f.response.body_sha256_hex
    );
    assert!(f.response.payload_utf8.contains("?tab=skills&view=compact"));
    let expected_resp = response_proof_payload(
        &f.challenge,
        &f.instance,
        &f.response.url,
        f.response.status,
        &f.response.content_type,
        &f.response.body_sha256_hex,
    );
    assert_eq!(expected_resp, f.response.payload_utf8.as_bytes());
    assert!(verify_proof(
        &f.spki_der_b64url,
        f.response.payload_utf8.as_bytes(),
        &f.response.signature_b64url
    ));

    // Also verify OverlayIdentity's own sign_handshake / sign_response with live instance.
    let live_hs_sig = id.sign_handshake(&f.challenge).expect("sign_handshake");
    let live_hs_payload = handshake_proof_payload(&f.challenge, id.instance());
    assert!(verify_proof(
        id.public_key_b64url(),
        &live_hs_payload,
        &live_hs_sig
    ));
    let live_resp_sig = id
        .sign_response(
            &f.challenge,
            &f.response.url,
            f.response.status,
            &f.response.content_type,
            f.response.body_utf8.as_bytes(),
        )
        .expect("sign_response");
    let live_resp_payload = response_proof_payload(
        &f.challenge,
        id.instance(),
        &f.response.url,
        f.response.status,
        &f.response.content_type,
        &f.response.body_sha256_hex,
    );
    assert!(verify_proof(
        id.public_key_b64url(),
        &live_resp_payload,
        &live_resp_sig
    ));

    // Negative cases must fail closed.
    assert!(!verify_proof(
        &f.spki_der_b64url,
        f.negative_cases.tampered_payload_utf8.as_bytes(),
        &f.handshake.signature_b64url
    ));
    assert!(!verify_proof(
        &f.spki_der_b64url,
        f.handshake.payload_utf8.as_bytes(),
        &f.negative_cases.flipped_signature_b64url
    ));
    assert!(!verify_proof(
        &f.negative_cases.wrong_prefix_spki_b64url,
        f.handshake.payload_utf8.as_bytes(),
        &f.handshake.signature_b64url
    ));
}
