//! Golden cryptographic & wire parity vectors for `mixtape-verify` / `mixtape-core`
//! (`testdata/go-parity/releases.json`).
//!
//! All keys, credentials, origins, and digests here are 100% synthetic deterministic test
//! fixtures used to prove byte-for-byte bidirectional Rust <-> Go compatibility.
//!
//! Run `cargo test -p mixtape-verify --test go_parity_vectors --locked` to verify the
//! committed golden vectors against `mixtape-verify`.
//!
//! To regenerate `testdata/go-parity/releases.json`:
//! `cargo test -p mixtape-verify --test go_parity_vectors generate_releases_golden_vector -- --ignored`

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ciborium::Value as CborValue;
use mixtape_core::kernel::{Slug, TreeHash};
use mixtape_core::release::{
    ClientBuild, CommitId, DELEGATION_CHALLENGE_DOMAIN, DelegatedSignature, Delegation,
    DelegationScope, ED25519_SIGNATURE_LEN, FORMAT, HYBRID_ML_DSA_87_PUBLIC_KEY_LEN,
    HYBRID_ML_DSA_87_SIGNATURE_LEN, KeyAlg, ML_DSA_RELEASE_CONTEXT, Manifest, OwnerKey, ProjectRef,
    Signature as Assertion, SignedDelegation, SignedRelease, Source, SourceId, TrustLevel,
    check_code,
};
use mixtape_verify::{
    Expected, Hub, ReleaseRefused, VerifyError, delegation_challenge, encode, owner_key_from_cose,
    verify, verify_delegation, verify_release, verify_release_at, verify_stored_release,
};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

const HUB_ORIGIN: &str = "https://hub.example.ts.net:7443";
const HUB_RP_ID: &str = "hub.example.ts.net";
const UP_UV: u8 = 0x05;
const ISSUED_AT: u64 = 1_700_000_000;
const NOW: u64 = 1_700_000_100;

#[derive(Debug, Serialize, Deserialize)]
struct ReleasesFixture {
    schema_version: u32,
    synthetic_only: bool,
    hub: String,
    origin: String,
    rp_id: String,
    now: u64,
    delegation_challenge_domain_hex: String,
    ml_dsa_release_context: String,
    owner_es256: OwnerEs256Vector,
    hybrid_ed25519_mldsa87: HybridDelegatedVector,
    classical_ed25519_legacy: ClassicalDelegatedVector,
    negative_cases: NegativeVectors,
}

#[derive(Debug, Serialize, Deserialize)]
struct OwnerEs256Vector {
    private_scalar_hex: String,
    public_key_sec1_hex: String,
    public_key_sec1_b64url: String,
    credential_id_hex: String,
    credential_id_b64url: String,
    cose_key_cbor_hex: String,
    cose_key_cbor_b64url: String,
    owner_key: OwnerKey,
    manifest: Manifest,
    manifest_json_utf8: String,
    manifest_b64url: String,
    manifest_sha256_hex: String,
    check_code: String,
    auth_data_hex: String,
    client_data_json_utf8: String,
    der_signature_hex: String,
    high_s_der_signature_hex: String,
    signed_release: SignedRelease,
    high_s_signed_release: SignedRelease,
}

#[derive(Debug, Serialize, Deserialize)]
struct HybridDelegatedVector {
    ed25519_seed_hex: String,
    ml_dsa_87_seed_hex: String,
    delegate_alg: String,
    context: String,
    ed25519_public_key_b64url: String,
    ml_dsa_87_public_key_b64url: String,
    hybrid_public_key_b64url: String,
    hybrid_public_key_len: usize,
    delegation: Delegation,
    delegation_json_utf8: String,
    delegation_bytes_b64url: String,
    delegation_challenge_hex: String,
    signed_delegation: SignedDelegation,
    manifest: Manifest,
    manifest_json_utf8: String,
    manifest_b64url: String,
    manifest_sha256_hex: String,
    hybrid_signature_b64url: String,
    hybrid_signature_len: usize,
    signed_release: SignedRelease,
}

#[derive(Debug, Serialize, Deserialize)]
struct ClassicalDelegatedVector {
    ed25519_seed_hex: String,
    ed25519_public_key_b64url: String,
    delegation: Delegation,
    delegation_json_utf8: String,
    delegation_bytes_b64url: String,
    delegation_challenge_hex: String,
    signed_delegation: SignedDelegation,
    manifest: Manifest,
    manifest_json_utf8: String,
    manifest_b64url: String,
    manifest_sha256_hex: String,
    ed25519_signature_b64url: String,
    signed_release: SignedRelease,
}

#[derive(Debug, Serialize, Deserialize)]
struct NegativeReleaseCase {
    description: String,
    expected_error: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    now: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    delegations_not_before: Option<u64>,
    signed_release: SignedRelease,
}

#[derive(Debug, Serialize, Deserialize)]
struct NegativeVectors {
    hybrid_wrong_context: NegativeReleaseCase,
    hybrid_flipped_ed25519_bit: NegativeReleaseCase,
    hybrid_flipped_mldsa87_bit: NegativeReleaseCase,
    expired_delegation: NegativeReleaseCase,
    revoked_delegation: NegativeReleaseCase,
    delegated_key_change: NegativeReleaseCase,
    cose_duplicate_key_hex: String,
    cose_trailing_bytes_hex: String,
}

fn fixture_path(name: &str) -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../testdata/go-parity")
        .join(name)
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
    assert!(s.len().is_multiple_of(2), "odd hex length: {}", s.len());
    (0..s.len())
        .step_by(2)
        .map(|i| u8::from_str_radix(&s[i..i + 2], 16).expect("valid hex"))
        .collect()
}

fn cose_map(entries: Vec<(i64, CborValue)>) -> Vec<u8> {
    let map = CborValue::Map(
        entries
            .into_iter()
            .map(|(k, v)| (CborValue::Integer(k.into()), v))
            .collect(),
    );
    let mut out = Vec::new();
    ciborium::into_writer(&map, &mut out).expect("encode CBOR");
    out
}

fn es256_cose(sec1_uncompressed: &[u8]) -> Vec<u8> {
    assert_eq!(sec1_uncompressed.len(), 65);
    assert_eq!(sec1_uncompressed[0], 0x04);
    cose_map(vec![
        (1, CborValue::Integer(2.into())),
        (3, CborValue::Integer((-7).into())),
        (-1, CborValue::Integer(1.into())),
        (-2, CborValue::Bytes(sec1_uncompressed[1..33].to_vec())),
        (-3, CborValue::Bytes(sec1_uncompressed[33..65].to_vec())),
    ])
}

fn build_auth_data(rp_id: &str, flags: u8, sign_count: u32) -> Vec<u8> {
    let mut out = Sha256::digest(rp_id.as_bytes()).to_vec();
    out.push(flags);
    out.extend_from_slice(&sign_count.to_be_bytes());
    out
}

fn build_client_data_json(challenge: &[u8], origin: &str) -> String {
    format!(
        r#"{{"type":"webauthn.get","challenge":"{}","origin":"{origin}","crossOrigin":false}}"#,
        encode(challenge)
    )
}

fn sign_es256_assertion(
    signing_key: &p256::ecdsa::SigningKey,
    cred_id: &[u8],
    rp_id: &str,
    origin: &str,
    sign_count: u32,
    challenge: &[u8],
) -> (Vec<u8>, String, Vec<u8>, Assertion) {
    use p256::ecdsa::signature::Signer as _;
    let auth_data = build_auth_data(rp_id, UP_UV, sign_count);
    let client_data = build_client_data_json(challenge, origin);
    let mut msg = auth_data.clone();
    msg.extend_from_slice(&Sha256::digest(client_data.as_bytes()));
    let sig: p256::ecdsa::Signature = signing_key.sign(&msg);
    let der = sig.to_der().as_bytes().to_vec();
    let assertion = Assertion {
        credential_id: encode(cred_id),
        authenticator_data: encode(&auth_data),
        client_data_json: encode(client_data.as_bytes()),
        signature: encode(&der),
    };
    (auth_data, client_data, der, assertion)
}

/// Returns `(low_s_der, high_s_der)` for a P-256 ECDSA DER signature so both low-S and
/// high-S encodings are distinct and explicitly covered.
fn low_and_high_s(der: &[u8]) -> (Vec<u8>, Vec<u8>) {
    let sig = p256::ecdsa::Signature::from_der(der).expect("valid DER signature");
    let (r, s) = sig.split_scalars();
    let neg_s = -*s;
    let other = p256::ecdsa::Signature::from_scalars(r.to_bytes(), neg_s.to_bytes())
        .expect("valid scalar")
        .to_der()
        .as_bytes()
        .to_vec();
    if neg_s.to_bytes().as_slice() > s.to_bytes().as_slice() {
        (der.to_vec(), other)
    } else {
        (other, der.to_vec())
    }
}

/// Compact-formats pretty-printed JSON arrays of integers (like `SignedDelegation.bytes`)
/// onto a single line so `releases.json` stays concise and easy to diff.
fn compact_byte_arrays(pretty: &str) -> String {
    let mut out = String::with_capacity(pretty.len());
    let mut lines = pretty.lines().peekable();
    while let Some(line) = lines.next() {
        if line.trim_end().ends_with("\"bytes\": [") {
            out.push_str(line);
            let mut first = true;
            for next in lines.by_ref() {
                let t = next.trim();
                if t == "]" || t == "]," {
                    out.push_str(t);
                    out.push('\n');
                    break;
                }
                if !first {
                    out.push(',');
                }
                out.push_str(t.trim_end_matches(','));
                first = false;
            }
        } else {
            out.push_str(line);
            out.push('\n');
        }
    }
    out
}

fn hybrid_sign(
    ed: &ed25519_dalek::SigningKey,
    pq_seed: [u8; 32],
    msg: &[u8],
    context: &[u8],
) -> Vec<u8> {
    use ed25519_dalek::Signer as _;
    use ml_dsa::{ExpandedSigningKey, MlDsa87, Seed};
    let ed_sig = ed.sign(msg);
    let pq_sk = ExpandedSigningKey::<MlDsa87>::from_seed(&Seed::from(pq_seed));
    let pq_sig = pq_sk
        .sign_deterministic(msg, context)
        .expect("ML-DSA-87 deterministic sign");
    let mut out = Vec::with_capacity(HYBRID_ML_DSA_87_SIGNATURE_LEN);
    out.extend_from_slice(&ed_sig.to_bytes());
    out.extend_from_slice(pq_sig.encode().as_slice());
    out
}

#[allow(clippy::too_many_lines)]
fn build_releases_fixture() -> ReleasesFixture {
    // 1. Deterministic synthetic P-256 owner passkey.
    let owner_scalar: [u8; 32] = Sha256::digest(b"mixtape-go-parity-owner-es256-seed-v1").into();
    let owner_sk = p256::ecdsa::SigningKey::from_slice(&owner_scalar).expect("valid P-256 scalar");
    let owner_sec1 = owner_sk
        .verifying_key()
        .to_sec1_point(false)
        .as_bytes()
        .to_vec();
    let owner_cred_id = b"mixtape-synth-owner-cred-01".to_vec();
    let owner_cred_b64 = encode(&owner_cred_id);
    let cose_cbor = es256_cose(&owner_sec1);
    // Include `&`, `<`, `>` in name to catch Go encoding/json HTML-escaping mismatches.
    let owner_key = owner_key_from_cose(
        &owner_cred_b64,
        &cose_cbor,
        "Synthetic Owner Key & Backup <v1>",
    )
    .expect("owner key from COSE");

    let mut client_builds = BTreeMap::new();
    client_builds.insert(
        "linux-x86_64".to_owned(),
        ClientBuild {
            sha256: "11".repeat(32),
            version: Some("0.1.4".to_owned()),
        },
    );
    client_builds.insert(
        "macos-aarch64".to_owned(),
        ClientBuild {
            sha256: "22".repeat(32),
            version: None,
        },
    );

    let owner_manifest = Manifest {
        format: FORMAT,
        number: 1,
        created: ISSUED_AT,
        hub: HUB_ORIGIN.to_owned(),
        sources: vec![
            Source {
                id: SourceId::Knowledge,
                remote: Some("https://git.example.test/owner/knowledge.git".to_owned()),
                commit: CommitId::new("aa".repeat(20)).expect("commit"),
                tree: TreeHash::new("bb".repeat(20)).expect("tree"),
            },
            Source {
                id: SourceId::PublicSkills,
                remote: None,
                commit: CommitId::new("cc".repeat(20)).expect("commit"),
                tree: TreeHash::new("dd".repeat(20)).expect("tree"),
            },
        ],
        owner_keys: vec![owner_key.clone()],
        projects: vec![ProjectRef {
            name: Slug::new("demo-app").expect("slug"),
            remote: "git@git.example.test:owner/demo-app.git".to_owned(),
        }],
        delegations_not_before: Some(ISSUED_AT - 60),
        client_builds,
    };
    let owner_manifest_bytes = serde_json::to_vec(&owner_manifest).expect("manifest json");
    let owner_manifest_utf8 = String::from_utf8(owner_manifest_bytes.clone()).expect("utf8");
    let owner_manifest_b64 = encode(&owner_manifest_bytes);
    let owner_manifest_digest: [u8; 32] = Sha256::digest(&owner_manifest_bytes).into();
    let (auth_data, client_data, der_sig, owner_assertion) = sign_es256_assertion(
        &owner_sk,
        &owner_cred_id,
        HUB_RP_ID,
        HUB_ORIGIN,
        7,
        &owner_manifest_digest,
    );
    let (low_s_der, high_s_der) = low_and_high_s(&der_sig);
    assert_ne!(low_s_der, high_s_der);
    let low_s_assertion = Assertion {
        signature: encode(&low_s_der),
        ..owner_assertion.clone()
    };
    let high_s_assertion = Assertion {
        signature: encode(&high_s_der),
        ..owner_assertion
    };
    let owner_signed_release = SignedRelease::owner(1, owner_manifest_b64.clone(), low_s_assertion);
    let owner_high_s_release =
        SignedRelease::owner(1, owner_manifest_b64.clone(), high_s_assertion);

    // 2. Hybrid Ed25519 + ML-DSA-87 delegated release.
    let hybrid_ed_seed: [u8; 32] =
        Sha256::digest(b"mixtape-go-parity-hybrid-ed25519-seed-v1").into();
    let hybrid_pq_seed: [u8; 32] =
        Sha256::digest(b"mixtape-go-parity-hybrid-mldsa87-seed-v1").into();
    let hybrid_ed = ed25519_dalek::SigningKey::from_bytes(&hybrid_ed_seed);
    let hybrid_pq = {
        use ml_dsa::{MlDsa87, Seed, SigningKey as MlDsaSigningKey};
        MlDsaSigningKey::<MlDsa87>::from_seed(&Seed::from(hybrid_pq_seed))
    };
    let hybrid_ed_pk = hybrid_ed.verifying_key().to_bytes();
    let hybrid_pq_pk = {
        use ml_dsa::Keypair as _;
        hybrid_pq.verifying_key().encode().to_vec()
    };
    let mut hybrid_pubkey = Vec::with_capacity(HYBRID_ML_DSA_87_PUBLIC_KEY_LEN);
    hybrid_pubkey.extend_from_slice(&hybrid_ed_pk);
    hybrid_pubkey.extend_from_slice(&hybrid_pq_pk);
    assert_eq!(hybrid_pubkey.len(), HYBRID_ML_DSA_87_PUBLIC_KEY_LEN);

    let hybrid_delegation = Delegation {
        format: FORMAT,
        hub: HUB_ORIGIN.to_owned(),
        delegate_public_key: encode(&hybrid_pubkey),
        delegate_alg: Some(KeyAlg::Ed25519MlDsa87.name().to_owned()),
        issued_at: ISSUED_AT,
        expires_at: None,
        scope: DelegationScope::Full,
    };
    let hybrid_del_bytes = serde_json::to_vec(&hybrid_delegation).expect("delegation json");
    let hybrid_del_utf8 = String::from_utf8(hybrid_del_bytes.clone()).expect("utf8");
    let hybrid_del_challenge = delegation_challenge(&hybrid_del_bytes);
    let (_, _, _, hybrid_del_sig) = sign_es256_assertion(
        &owner_sk,
        &owner_cred_id,
        HUB_RP_ID,
        HUB_ORIGIN,
        8,
        &hybrid_del_challenge,
    );
    let hybrid_signed_del = SignedDelegation {
        bytes: hybrid_del_bytes.clone(),
        signature: hybrid_del_sig,
    };

    let hybrid_manifest = Manifest {
        format: FORMAT,
        number: 2,
        created: NOW,
        hub: HUB_ORIGIN.to_owned(),
        sources: vec![Source {
            id: SourceId::Knowledge,
            remote: None,
            commit: CommitId::new("ee".repeat(20)).expect("commit"),
            tree: TreeHash::new("ff".repeat(20)).expect("tree"),
        }],
        owner_keys: vec![owner_key.clone()],
        projects: Vec::new(),
        delegations_not_before: None,
        client_builds: BTreeMap::new(),
    };
    let hybrid_manifest_bytes = serde_json::to_vec(&hybrid_manifest).expect("manifest json");
    let hybrid_manifest_utf8 = String::from_utf8(hybrid_manifest_bytes.clone()).expect("utf8");
    let hybrid_manifest_b64 = encode(&hybrid_manifest_bytes);
    let hybrid_manifest_digest: [u8; 32] = Sha256::digest(&hybrid_manifest_bytes).into();
    let hybrid_sig_bytes = hybrid_sign(
        &hybrid_ed,
        hybrid_pq_seed,
        &hybrid_manifest_digest,
        ML_DSA_RELEASE_CONTEXT,
    );
    assert_eq!(hybrid_sig_bytes.len(), HYBRID_ML_DSA_87_SIGNATURE_LEN);
    let hybrid_sig_b64 = encode(&hybrid_sig_bytes);
    let hybrid_release = SignedRelease::delegated(
        2,
        hybrid_manifest_b64.clone(),
        DelegatedSignature {
            delegation: hybrid_signed_del.clone(),
            signature: hybrid_sig_b64.clone(),
        },
    );

    // 3. Classical Ed25519 legacy delegated release (delegate_alg omitted).
    let legacy_ed_seed: [u8; 32] =
        Sha256::digest(b"mixtape-go-parity-legacy-ed25519-seed-v1").into();
    let legacy_ed = ed25519_dalek::SigningKey::from_bytes(&legacy_ed_seed);
    let legacy_ed_pk_b64 = encode(legacy_ed.verifying_key().as_bytes());
    let legacy_delegation = Delegation {
        format: FORMAT,
        hub: HUB_ORIGIN.to_owned(),
        delegate_public_key: legacy_ed_pk_b64.clone(),
        delegate_alg: None,
        issued_at: ISSUED_AT,
        expires_at: Some(ISSUED_AT + 86_400),
        scope: DelegationScope::Full,
    };
    let legacy_del_bytes = serde_json::to_vec(&legacy_delegation).expect("delegation json");
    let legacy_del_utf8 = String::from_utf8(legacy_del_bytes.clone()).expect("utf8");
    assert!(!legacy_del_utf8.contains("delegate_alg"));
    let legacy_del_challenge = delegation_challenge(&legacy_del_bytes);
    let (_, _, _, legacy_del_sig) = sign_es256_assertion(
        &owner_sk,
        &owner_cred_id,
        HUB_RP_ID,
        HUB_ORIGIN,
        9,
        &legacy_del_challenge,
    );
    let legacy_signed_del = SignedDelegation {
        bytes: legacy_del_bytes.clone(),
        signature: legacy_del_sig,
    };
    let legacy_manifest = Manifest {
        format: FORMAT,
        number: 3,
        created: NOW + 10,
        hub: HUB_ORIGIN.to_owned(),
        sources: vec![Source {
            id: SourceId::Knowledge,
            remote: None,
            commit: CommitId::new("12".repeat(20)).expect("commit"),
            tree: TreeHash::new("34".repeat(20)).expect("tree"),
        }],
        owner_keys: vec![owner_key.clone()],
        projects: Vec::new(),
        delegations_not_before: None,
        client_builds: BTreeMap::new(),
    };
    let legacy_manifest_bytes = serde_json::to_vec(&legacy_manifest).expect("manifest json");
    let legacy_manifest_utf8 = String::from_utf8(legacy_manifest_bytes.clone()).expect("utf8");
    let legacy_manifest_b64 = encode(&legacy_manifest_bytes);
    let legacy_manifest_digest: [u8; 32] = Sha256::digest(&legacy_manifest_bytes).into();
    let legacy_ed_sig_b64 = {
        use ed25519_dalek::Signer as _;
        encode(&legacy_ed.sign(&legacy_manifest_digest).to_bytes())
    };
    let legacy_release = SignedRelease::delegated(
        3,
        legacy_manifest_b64.clone(),
        DelegatedSignature {
            delegation: legacy_signed_del.clone(),
            signature: legacy_ed_sig_b64.clone(),
        },
    );

    // 4. Negative cases.
    let wrong_ctx_sig = hybrid_sign(&hybrid_ed, hybrid_pq_seed, &hybrid_manifest_digest, b"");
    let hybrid_wrong_context = SignedRelease::delegated(
        2,
        hybrid_manifest_b64.clone(),
        DelegatedSignature {
            delegation: hybrid_signed_del.clone(),
            signature: encode(&wrong_ctx_sig),
        },
    );

    let mut flipped_ed = hybrid_sig_bytes.clone();
    flipped_ed[17] ^= 0x04;
    let hybrid_flipped_ed25519 = SignedRelease::delegated(
        2,
        hybrid_manifest_b64.clone(),
        DelegatedSignature {
            delegation: hybrid_signed_del.clone(),
            signature: encode(&flipped_ed),
        },
    );

    let mut flipped_pq = hybrid_sig_bytes;
    flipped_pq[ED25519_SIGNATURE_LEN + 500] ^= 0x01;
    let hybrid_flipped_mldsa87 = SignedRelease::delegated(
        2,
        hybrid_manifest_b64,
        DelegatedSignature {
            delegation: hybrid_signed_del.clone(),
            signature: encode(&flipped_pq),
        },
    );

    // Expired bounded hybrid delegation.
    let expired_del = Delegation {
        format: FORMAT,
        hub: HUB_ORIGIN.to_owned(),
        delegate_public_key: encode(&hybrid_pubkey),
        delegate_alg: Some(KeyAlg::Ed25519MlDsa87.name().to_owned()),
        issued_at: ISSUED_AT,
        expires_at: Some(ISSUED_AT + 86_400),
        scope: DelegationScope::Full,
    };
    let expired_del_bytes = serde_json::to_vec(&expired_del).expect("delegation json");
    let (_, _, _, expired_del_sig) = sign_es256_assertion(
        &owner_sk,
        &owner_cred_id,
        HUB_RP_ID,
        HUB_ORIGIN,
        10,
        &delegation_challenge(&expired_del_bytes),
    );
    let expired_release = SignedRelease::delegated(
        2,
        encode(&hybrid_manifest_bytes),
        DelegatedSignature {
            delegation: SignedDelegation {
                bytes: expired_del_bytes,
                signature: expired_del_sig,
            },
            signature: hybrid_sig_b64.clone(),
        },
    );

    // Delegated manifest attempting to alter owner_keys.
    let extra_scalar: [u8; 32] = Sha256::digest(b"mixtape-go-parity-extra-es256-seed-v1").into();
    let extra_sk = p256::ecdsa::SigningKey::from_slice(&extra_scalar).expect("valid P-256 scalar");
    let extra_sec1 = extra_sk
        .verifying_key()
        .to_sec1_point(false)
        .as_bytes()
        .to_vec();
    let extra_key = owner_key_from_cose(
        &encode(b"mixtape-synth-extra-cred-02"),
        &es256_cose(&extra_sec1),
        "Extra Key",
    )
    .expect("extra key");
    let key_change_manifest = Manifest {
        owner_keys: vec![owner_key.clone(), extra_key],
        ..hybrid_manifest.clone()
    };
    let key_change_bytes = serde_json::to_vec(&key_change_manifest).expect("manifest json");
    let key_change_digest: [u8; 32] = Sha256::digest(&key_change_bytes).into();
    let key_change_sig = hybrid_sign(
        &hybrid_ed,
        hybrid_pq_seed,
        &key_change_digest,
        ML_DSA_RELEASE_CONTEXT,
    );
    let delegated_key_change = SignedRelease::delegated(
        2,
        encode(&key_change_bytes),
        DelegatedSignature {
            delegation: hybrid_signed_del.clone(),
            signature: encode(&key_change_sig),
        },
    );

    // Invalid COSE keys (duplicate map key and trailing bytes).
    let cose_dup = cose_map(vec![
        (1, CborValue::Integer(2.into())),
        (3, CborValue::Integer((-7).into())),
        (-1, CborValue::Integer(1.into())),
        (-2, CborValue::Bytes(owner_sec1[1..33].to_vec())),
        (-3, CborValue::Bytes(owner_sec1[33..65].to_vec())),
        (1, CborValue::Integer(1.into())),
    ]);
    let mut cose_trailing = cose_cbor.clone();
    cose_trailing.push(0x00);

    ReleasesFixture {
        schema_version: 1,
        synthetic_only: true,
        hub: HUB_ORIGIN.to_owned(),
        origin: HUB_ORIGIN.to_owned(),
        rp_id: HUB_RP_ID.to_owned(),
        now: NOW,
        delegation_challenge_domain_hex: to_hex(DELEGATION_CHALLENGE_DOMAIN),
        ml_dsa_release_context: String::from_utf8(ML_DSA_RELEASE_CONTEXT.to_vec()).expect("utf8"),
        owner_es256: OwnerEs256Vector {
            private_scalar_hex: to_hex(&owner_scalar),
            public_key_sec1_hex: to_hex(&owner_sec1),
            public_key_sec1_b64url: encode(&owner_sec1),
            credential_id_hex: to_hex(&owner_cred_id),
            credential_id_b64url: owner_cred_b64,
            cose_key_cbor_hex: to_hex(&cose_cbor),
            cose_key_cbor_b64url: encode(&cose_cbor),
            owner_key,
            manifest: owner_manifest,
            manifest_json_utf8: owner_manifest_utf8,
            manifest_b64url: owner_manifest_b64,
            manifest_sha256_hex: to_hex(&owner_manifest_digest),
            check_code: check_code(&owner_manifest_digest),
            auth_data_hex: to_hex(&auth_data),
            client_data_json_utf8: client_data,
            der_signature_hex: to_hex(&low_s_der),
            high_s_der_signature_hex: to_hex(&high_s_der),
            signed_release: owner_signed_release,
            high_s_signed_release: owner_high_s_release,
        },
        hybrid_ed25519_mldsa87: HybridDelegatedVector {
            ed25519_seed_hex: to_hex(&hybrid_ed_seed),
            ml_dsa_87_seed_hex: to_hex(&hybrid_pq_seed),
            delegate_alg: KeyAlg::Ed25519MlDsa87.name().to_owned(),
            context: String::from_utf8(ML_DSA_RELEASE_CONTEXT.to_vec()).expect("utf8"),
            ed25519_public_key_b64url: encode(&hybrid_ed_pk),
            ml_dsa_87_public_key_b64url: encode(&hybrid_pq_pk),
            hybrid_public_key_b64url: encode(&hybrid_pubkey),
            hybrid_public_key_len: hybrid_pubkey.len(),
            delegation: hybrid_delegation,
            delegation_json_utf8: hybrid_del_utf8,
            delegation_bytes_b64url: encode(&hybrid_del_bytes),
            delegation_challenge_hex: to_hex(&hybrid_del_challenge),
            signed_delegation: hybrid_signed_del,
            manifest: hybrid_manifest,
            manifest_json_utf8: hybrid_manifest_utf8,
            manifest_b64url: encode(&hybrid_manifest_bytes),
            manifest_sha256_hex: to_hex(&hybrid_manifest_digest),
            hybrid_signature_b64url: hybrid_sig_b64,
            hybrid_signature_len: HYBRID_ML_DSA_87_SIGNATURE_LEN,
            signed_release: hybrid_release.clone(),
        },
        classical_ed25519_legacy: ClassicalDelegatedVector {
            ed25519_seed_hex: to_hex(&legacy_ed_seed),
            ed25519_public_key_b64url: legacy_ed_pk_b64,
            delegation: legacy_delegation,
            delegation_json_utf8: legacy_del_utf8,
            delegation_bytes_b64url: encode(&legacy_del_bytes),
            delegation_challenge_hex: to_hex(&legacy_del_challenge),
            signed_delegation: legacy_signed_del,
            manifest: legacy_manifest,
            manifest_json_utf8: legacy_manifest_utf8,
            manifest_b64url: legacy_manifest_b64,
            manifest_sha256_hex: to_hex(&legacy_manifest_digest),
            ed25519_signature_b64url: legacy_ed_sig_b64,
            signed_release: legacy_release,
        },
        negative_cases: NegativeVectors {
            hybrid_wrong_context: NegativeReleaseCase {
                description:
                    "Valid Ed25519 signature + ML-DSA-87 signed with empty context instead of mixtape-release-v1"
                        .to_owned(),
                expected_error: "BadSignature".to_owned(),
                now: None,
                delegations_not_before: None,
                signed_release: hybrid_wrong_context,
            },
            hybrid_flipped_ed25519_bit: NegativeReleaseCase {
                description: "1 bit flipped in Ed25519 half (byte 17 ^= 0x04)".to_owned(),
                expected_error: "BadSignature".to_owned(),
                now: None,
                delegations_not_before: None,
                signed_release: hybrid_flipped_ed25519,
            },
            hybrid_flipped_mldsa87_bit: NegativeReleaseCase {
                description: "1 bit flipped in ML-DSA-87 half (byte 64+500 ^= 0x01)".to_owned(),
                expected_error: "BadSignature".to_owned(),
                now: None,
                delegations_not_before: None,
                signed_release: hybrid_flipped_mldsa87,
            },
            expired_delegation: NegativeReleaseCase {
                description: "Bounded hybrid delegation with expires_at <= now".to_owned(),
                expected_error: "DelegationExpired".to_owned(),
                now: Some(ISSUED_AT + 86_400),
                delegations_not_before: None,
                signed_release: expired_release,
            },
            revoked_delegation: NegativeReleaseCase {
                description: "Hybrid delegation with issued_at < delegations_not_before".to_owned(),
                expected_error: "DelegationRevoked".to_owned(),
                now: Some(NOW),
                delegations_not_before: Some(ISSUED_AT + 1),
                signed_release: hybrid_release,
            },
            delegated_key_change: NegativeReleaseCase {
                description: "Delegated release whose manifest attempts to add an owner key"
                    .to_owned(),
                expected_error: "DelegatedKeyChange".to_owned(),
                now: Some(NOW),
                delegations_not_before: None,
                signed_release: delegated_key_change,
            },
            cose_duplicate_key_hex: to_hex(&cose_dup),
            cose_trailing_bytes_hex: to_hex(&cose_trailing),
        },
    }
}

#[test]
#[ignore = "run explicitly to regenerate testdata/go-parity/releases.json"]
fn generate_releases_golden_vector() {
    let fixture = build_releases_fixture();
    let path = fixture_path("releases.json");
    std::fs::create_dir_all(path.parent().expect("parent")).expect("mkdir");
    let pretty = serde_json::to_string_pretty(&fixture).expect("serialize fixture");
    let json = compact_byte_arrays(&pretty);
    std::fs::write(&path, json).expect("write releases.json");
}

#[test]
#[allow(clippy::too_many_lines)]
fn committed_releases_golden_vectors_verify() {
    let raw = std::fs::read_to_string(fixture_path("releases.json"))
        .expect("read testdata/go-parity/releases.json");
    let fixture: ReleasesFixture = serde_json::from_str(&raw).expect("parse releases.json");
    assert_eq!(fixture.schema_version, 1);
    assert!(fixture.synthetic_only);
    assert_eq!(
        from_hex(&fixture.delegation_challenge_domain_hex),
        DELEGATION_CHALLENGE_DOMAIN
    );
    assert_eq!(
        fixture.ml_dsa_release_context.as_bytes(),
        ML_DSA_RELEASE_CONTEXT
    );

    let keys = [fixture.owner_es256.owner_key.clone()];
    let hub = Hub {
        origin: &fixture.origin,
        rp_id: &fixture.rp_id,
    };

    // 1. Owner ES256: COSE parsing, canonical JSON, low-S and high-S WebAuthn release verification.
    let parsed_cose = owner_key_from_cose(
        &fixture.owner_es256.credential_id_b64url,
        &from_hex(&fixture.owner_es256.cose_key_cbor_hex),
        &fixture.owner_es256.owner_key.name,
    )
    .expect("COSE_Key must parse");
    assert_eq!(parsed_cose, fixture.owner_es256.owner_key);
    assert_eq!(
        serde_json::to_string(&fixture.owner_es256.manifest).expect("manifest json"),
        fixture.owner_es256.manifest_json_utf8
    );
    assert!(
        fixture
            .owner_es256
            .manifest_json_utf8
            .contains("& Backup <v1>")
    );
    assert_eq!(
        encode(fixture.owner_es256.manifest_json_utf8.as_bytes()),
        fixture.owner_es256.manifest_b64url
    );

    let verified_owner = verify_release(fixture.owner_es256.signed_release.clone(), &keys, &hub)
        .expect("owner ES256 release must verify");
    assert_eq!(verified_owner.trust_level(), TrustLevel::Owner);
    assert_eq!(
        verified_owner.digest_hex(),
        fixture.owner_es256.manifest_sha256_hex
    );
    assert_eq!(
        check_code(&verified_owner.digest()),
        fixture.owner_es256.check_code
    );

    assert_ne!(
        fixture.owner_es256.der_signature_hex, fixture.owner_es256.high_s_der_signature_hex,
        "low-S and high-S DER signatures must be distinct"
    );
    let verified_high_s = verify_release(
        fixture.owner_es256.high_s_signed_release.clone(),
        &keys,
        &hub,
    )
    .expect("high-S ES256 release must verify");
    assert_eq!(
        verified_high_s.digest_hex(),
        fixture.owner_es256.manifest_sha256_hex
    );

    // 2. Hybrid Ed25519 + ML-DSA-87 delegated release.
    let h = &fixture.hybrid_ed25519_mldsa87;
    assert_eq!(h.hybrid_public_key_len, HYBRID_ML_DSA_87_PUBLIC_KEY_LEN);
    assert_eq!(h.hybrid_signature_len, HYBRID_ML_DSA_87_SIGNATURE_LEN);
    assert_eq!(
        URL_SAFE_NO_PAD
            .decode(&h.hybrid_public_key_b64url)
            .expect("b64")
            .len(),
        HYBRID_ML_DSA_87_PUBLIC_KEY_LEN
    );
    assert_eq!(
        URL_SAFE_NO_PAD
            .decode(&h.hybrid_signature_b64url)
            .expect("b64")
            .len(),
        HYBRID_ML_DSA_87_SIGNATURE_LEN
    );
    assert_eq!(
        to_hex(&delegation_challenge(&h.signed_delegation.bytes)),
        h.delegation_challenge_hex
    );
    let parsed_hybrid_del =
        verify_delegation(&h.signed_delegation, &fixture.hub, &keys, fixture.now)
            .expect("hybrid delegation must verify");
    assert_eq!(parsed_hybrid_del, h.delegation);
    assert_eq!(
        parsed_hybrid_del.delegate_key_alg(),
        Some(KeyAlg::Ed25519MlDsa87)
    );
    let verified_hybrid = verify_release_at(
        &h.signed_release,
        &fixture.hub,
        &keys,
        Some(1),
        fixture.now,
        None,
    )
    .expect("hybrid delegated release must verify");
    assert_eq!(
        verified_hybrid.trust_level(),
        TrustLevel::Delegated {
            expires_at: None,
            scope: DelegationScope::Full,
        }
    );
    assert_eq!(verified_hybrid.digest_hex(), h.manifest_sha256_hex);
    verify_stored_release(&h.signed_release, &fixture.hub, &keys, Some(1))
        .expect("stored hybrid release must verify");

    // 3. Classical Ed25519 legacy delegated release (delegate_alg omitted).
    let c = &fixture.classical_ed25519_legacy;
    assert!(!c.delegation_json_utf8.contains("delegate_alg"));
    let parsed_legacy_del =
        verify_delegation(&c.signed_delegation, &fixture.hub, &keys, fixture.now)
            .expect("legacy Ed25519 delegation must verify");
    assert_eq!(parsed_legacy_del.delegate_key_alg(), Some(KeyAlg::EdDsa));
    let verified_legacy = verify_release_at(
        &c.signed_release,
        &fixture.hub,
        &keys,
        Some(2),
        fixture.now,
        None,
    )
    .expect("legacy Ed25519 delegated release must verify");
    assert_eq!(
        verified_legacy.trust_level(),
        TrustLevel::Delegated {
            expires_at: c.delegation.expires_at,
            scope: DelegationScope::Full,
        }
    );

    // 4. Negative vectors must fail with exact expected errors.
    let neg = &fixture.negative_cases;
    assert_eq!(
        verify_release_at(
            &neg.hybrid_wrong_context.signed_release,
            &fixture.hub,
            &keys,
            Some(1),
            fixture.now,
            None,
        )
        .unwrap_err(),
        ReleaseRefused::Signature(VerifyError::BadSignature)
    );
    assert_eq!(
        verify_release_at(
            &neg.hybrid_flipped_ed25519_bit.signed_release,
            &fixture.hub,
            &keys,
            Some(1),
            fixture.now,
            None,
        )
        .unwrap_err(),
        ReleaseRefused::Signature(VerifyError::BadSignature)
    );
    assert_eq!(
        verify_release_at(
            &neg.hybrid_flipped_mldsa87_bit.signed_release,
            &fixture.hub,
            &keys,
            Some(1),
            fixture.now,
            None,
        )
        .unwrap_err(),
        ReleaseRefused::Signature(VerifyError::BadSignature)
    );
    assert_eq!(
        verify_release_at(
            &neg.expired_delegation.signed_release,
            &fixture.hub,
            &keys,
            Some(1),
            neg.expired_delegation.now.expect("now"),
            None,
        )
        .unwrap_err(),
        ReleaseRefused::Signature(VerifyError::DelegationExpired)
    );
    assert_eq!(
        verify_release_at(
            &neg.revoked_delegation.signed_release,
            &fixture.hub,
            &keys,
            Some(1),
            neg.revoked_delegation.now.expect("now"),
            neg.revoked_delegation.delegations_not_before,
        )
        .unwrap_err(),
        ReleaseRefused::Signature(VerifyError::DelegationRevoked)
    );
    assert_eq!(
        verify_release_at(
            &neg.delegated_key_change.signed_release,
            &fixture.hub,
            &keys,
            Some(1),
            neg.delegated_key_change.now.expect("now"),
            None,
        )
        .unwrap_err(),
        ReleaseRefused::DelegatedKeyChange
    );
    assert_eq!(
        owner_key_from_cose(
            &fixture.owner_es256.credential_id_b64url,
            &from_hex(&neg.cose_duplicate_key_hex),
            "dup",
        )
        .unwrap_err(),
        VerifyError::Malformed("COSE key")
    );
    assert_eq!(
        owner_key_from_cose(
            &fixture.owner_es256.credential_id_b64url,
            &from_hex(&neg.cose_trailing_bytes_hex),
            "trailing",
        )
        .unwrap_err(),
        VerifyError::Malformed("COSE key")
    );

    // 5. Standalone WebAuthn assertion check (auth_data || SHA-256(client_data_json)).
    let expected = Expected {
        rp_id: &fixture.rp_id,
        origin: &fixture.origin,
        challenge: &from_hex(&fixture.owner_es256.manifest_sha256_hex),
    };
    let owner_sig = fixture
        .owner_es256
        .signed_release
        .signature
        .as_ref()
        .expect("owner signature");
    verify(owner_sig, &keys, &expected).expect("standalone WebAuthn assertion must verify");
}

#[test]
fn committed_desktop_vault_public_cose_and_assertion_verify() {
    let raw = std::fs::read_to_string(fixture_path("desktop_vault.json"))
        .expect("read testdata/go-parity/desktop_vault.json");
    let v: serde_json::Value = serde_json::from_str(&raw).expect("parse desktop_vault.json");
    let cred_id = v["expected"]["credential_id"].as_str().expect("cred_id");
    let cose_b64 = v["expected"]["public_key_cose_b64url"]
        .as_str()
        .expect("cose");
    let cose_bytes = URL_SAFE_NO_PAD.decode(cose_b64).expect("decode cose");
    let key = owner_key_from_cose(cred_id, &cose_bytes, "Desktop Vault Key")
        .expect("desktop COSE_Key must parse");
    assert_eq!(
        key.public_key,
        v["expected"]["public_key_sec1_b64url"]
            .as_str()
            .expect("sec1")
    );
    let assertion: Assertion =
        serde_json::from_value(v["sample_assertion"]["assertion"].clone()).expect("assertion");
    let challenge = from_hex(
        v["sample_assertion"]["challenge_hex"]
            .as_str()
            .expect("challenge_hex"),
    );
    let expected = Expected {
        rp_id: v["expected"]["rp_id"].as_str().expect("rp_id"),
        origin: v["sample_assertion"]["origin"].as_str().expect("origin"),
        challenge: &challenge,
    };
    verify(&assertion, &[key], &expected).expect("desktop vault assertion must verify");
}
