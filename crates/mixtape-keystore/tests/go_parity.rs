//! Verifies `testdata/go-parity/age_keystore.json` directly against `mixtape-keystore`'s
//! real `Keystore` and `Vault` APIs (PQ `ML-KEM-768 + X25519`, legacy `X25519`, `scrypt`
//! backup bundle framing, and PQ cookie vault entry).
//!
//! `mixtape-keystore` intentionally has no `serde` dependency; this test reads the committed
//! JSON fixture with a small self-contained string/base64 helper.

#![cfg(feature = "store")]

use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use mixtape_keystore::{Keystore, KeystoreError, RestoreWith, Secret};

fn fixture_path() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../testdata/go-parity/age_keystore.json")
}

/// Extracts a JSON string value for a unique `"<key>": "<value>"` field in the fixture.
fn json_str(doc: &str, key: &str) -> String {
    let needle = format!("\"{key}\": \"");
    let start = doc
        .find(&needle)
        .unwrap_or_else(|| panic!("missing JSON key {key:?} in age_keystore.json"))
        + needle.len();
    let bytes = doc.as_bytes();
    let mut i = start;
    let mut out = String::new();
    while i < bytes.len() {
        match bytes[i] {
            b'"' => return out,
            b'\\' => {
                i += 1;
                match bytes[i] {
                    b'"' => out.push('"'),
                    b'\\' => out.push('\\'),
                    b'n' => out.push('\n'),
                    b'r' => out.push('\r'),
                    b't' => out.push('\t'),
                    other => panic!("unsupported escape \\{}", other as char),
                }
            }
            c => out.push(c as char),
        }
        i += 1;
    }
    panic!("unterminated JSON string for {key:?}");
}

/// Decodes standard base64 (with `=` padding).
fn decode_b64(input: &str) -> Vec<u8> {
    fn val(b: u8) -> u8 {
        match b {
            b'A'..=b'Z' => b - b'A',
            b'a'..=b'z' => b - b'a' + 26,
            b'0'..=b'9' => b - b'0' + 52,
            b'+' => 62,
            b'/' => 63,
            _ => panic!("invalid base64 byte {b:?}"),
        }
    }
    let clean: Vec<u8> = input.bytes().filter(|b| !b.is_ascii_whitespace()).collect();
    assert!(clean.len().is_multiple_of(4), "unaligned base64");
    let mut out = Vec::with_capacity(clean.len() / 4 * 3);
    for chunk in clean.as_chunks::<4>().0 {
        let s0 = u32::from(val(chunk[0]));
        let s1 = u32::from(val(chunk[1]));
        let s2 = if chunk[2] == b'=' {
            0
        } else {
            u32::from(val(chunk[2]))
        };
        let s3 = if chunk[3] == b'=' {
            0
        } else {
            u32::from(val(chunk[3]))
        };
        let combined = (s0 << 18) | (s1 << 12) | (s2 << 6) | s3;
        out.push(((combined >> 16) & 0xff) as u8);
        if chunk[2] != b'=' {
            out.push(((combined >> 8) & 0xff) as u8);
        }
        if chunk[3] != b'=' {
            out.push((combined & 0xff) as u8);
        }
    }
    out
}

fn write_private_file(path: &Path, bytes: &[u8]) {
    std::fs::write(path, bytes).expect("write file");
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600)).expect("chmod 0600");
}

#[test]
#[allow(clippy::too_many_lines)]
fn committed_age_keystore_golden_vectors_verify() {
    let doc =
        std::fs::read_to_string(fixture_path()).expect("read testdata/go-parity/age_keystore.json");

    // 1. Hybrid PQ identity (`AGE-SECRET-KEY-PQ-1...` / `age1pq1...`) + single secret file.
    let pq_identity = json_str(&doc, "pq_identity");
    let pq_recipient = json_str(&doc, "pq_recipient");
    let pq_key_name = json_str(&doc, "pq_key_name");
    let pq_plaintext = json_str(&doc, "pq_plaintext");
    let pq_ciphertext = decode_b64(&json_str(&doc, "pq_ciphertext_b64"));

    assert!(pq_identity.starts_with("AGE-SECRET-KEY-PQ-1"));
    assert!(pq_recipient.starts_with("age1pq1"));
    assert!(
        pq_ciphertext
            .windows(b"-> mlkem768x25519 ".len())
            .any(|w| w == b"-> mlkem768x25519 "),
        "PQ ciphertext must carry mlkem768x25519 stanza"
    );

    let tmp_pq = tempfile::tempdir().expect("tempdir");
    let ks_pq = Keystore::open(tmp_pq.path()).expect("open pq keystore");
    write_private_file(
        &ks_pq.dir().join("identity.txt"),
        format!("# public key: {pq_recipient}\n{pq_identity}\n").as_bytes(),
    );
    write_private_file(
        &ks_pq.dir().join(format!("{pq_key_name}.age")),
        &pq_ciphertext,
    );
    assert!(ks_pq.is_post_quantum().expect("is_post_quantum"));
    let got_pq = ks_pq
        .get(&pq_key_name)
        .expect("decrypt pq")
        .expect("present");
    assert_eq!(got_pq.expose().as_str(), pq_plaintext);

    // 2. Legacy X25519 identity (`AGE-SECRET-KEY-1...` / `age1...`) + single secret file.
    let legacy_identity = json_str(&doc, "legacy_identity");
    let legacy_recipient = json_str(&doc, "legacy_recipient");
    let legacy_key_name = json_str(&doc, "legacy_key_name");
    let legacy_plaintext = json_str(&doc, "legacy_plaintext");
    let legacy_ciphertext = decode_b64(&json_str(&doc, "legacy_ciphertext_b64"));

    assert!(legacy_identity.starts_with("AGE-SECRET-KEY-1"));
    assert!(legacy_recipient.starts_with("age1"));
    assert!(
        legacy_ciphertext
            .windows(b"-> X25519 ".len())
            .any(|w| w == b"-> X25519 "),
        "legacy ciphertext must carry X25519 stanza"
    );

    let tmp_legacy = tempfile::tempdir().expect("tempdir");
    let ks_legacy = Keystore::open(tmp_legacy.path()).expect("open legacy keystore");
    write_private_file(
        &ks_legacy.dir().join("identity.txt"),
        format!("# public key: {legacy_recipient}\n{legacy_identity}\n").as_bytes(),
    );
    write_private_file(
        &ks_legacy.dir().join(format!("{legacy_key_name}.age")),
        &legacy_ciphertext,
    );
    assert!(!ks_legacy.is_post_quantum().expect("not pq"));
    let got_legacy = ks_legacy
        .get(&legacy_key_name)
        .expect("decrypt legacy")
        .expect("present");
    assert_eq!(got_legacy.expose().as_str(), legacy_plaintext);

    // Cross-identity negative check: legacy identity cannot decrypt PQ ciphertext.
    write_private_file(&ks_legacy.dir().join("wrong_pq.age"), &pq_ciphertext);
    assert!(matches!(
        ks_legacy.get("wrong_pq"),
        Err(KeystoreError::Undecryptable(_))
    ));

    // 3. Scrypt passphrase backup bundle (`mixtape-keystore-bundle 1\n` framing).
    let scrypt_passphrase = json_str(&doc, "scrypt_passphrase");
    let scrypt_bundle_plaintext = decode_b64(&json_str(&doc, "scrypt_bundle_plaintext_b64"));
    let scrypt_bundle_ciphertext = decode_b64(&json_str(&doc, "scrypt_bundle_ciphertext_b64"));
    let bundle_entry_1_name = json_str(&doc, "bundle_entry_1_name");
    let bundle_entry_1_value = json_str(&doc, "bundle_entry_1_value");
    let bundle_entry_2_name = json_str(&doc, "bundle_entry_2_name");
    let bundle_entry_2_value = json_str(&doc, "bundle_entry_2_value");

    assert!(scrypt_bundle_plaintext.starts_with(b"mixtape-keystore-bundle 1\n"));
    assert!(
        scrypt_bundle_ciphertext
            .windows(b"-> scrypt ".len())
            .any(|w| w == b"-> scrypt "),
        "scrypt backup must carry scrypt stanza"
    );

    let tmp_restore = tempfile::tempdir().expect("tempdir");
    let ks_restore = Keystore::open(tmp_restore.path()).expect("open restore keystore");
    assert!(matches!(
        ks_restore.restore(
            &scrypt_bundle_ciphertext,
            &RestoreWith::Passphrase(Secret::new("wrong-passphrase".to_owned()))
        ),
        Err(KeystoreError::WrongBackupKey)
    ));
    let restored_names = ks_restore
        .restore(
            &scrypt_bundle_ciphertext,
            &RestoreWith::Passphrase(Secret::new(scrypt_passphrase)),
        )
        .expect("restore scrypt bundle");
    assert_eq!(
        restored_names,
        vec![bundle_entry_1_name.clone(), bundle_entry_2_name.clone()]
    );
    assert_eq!(
        ks_restore
            .get(&bundle_entry_1_name)
            .expect("get 1")
            .expect("present")
            .expose()
            .as_str(),
        bundle_entry_1_value
    );
    assert_eq!(
        ks_restore
            .get(&bundle_entry_2_name)
            .expect("get 2")
            .expect("present")
            .expose()
            .as_str(),
        bundle_entry_2_value
    );

    // 4. PQ Cookie Vault entry (`mixtape-cookies 1\n` framing).
    let vault_entry_name = json_str(&doc, "cookie_vault_entry_name");
    let vault_plaintext = decode_b64(&json_str(&doc, "cookie_vault_plaintext_b64"));
    let vault_ciphertext = decode_b64(&json_str(&doc, "cookie_vault_ciphertext_b64"));

    assert!(vault_plaintext.starts_with(b"mixtape-cookies 1\n"));
    assert!(
        vault_ciphertext
            .windows(b"-> mlkem768x25519 ".len())
            .any(|w| w == b"-> mlkem768x25519 "),
        "cookie vault ciphertext must carry mlkem768x25519 stanza"
    );

    let vault = ks_pq
        .vault(&tmp_pq.path().join("cookies/vault"), 1 << 20)
        .expect("open vault");
    write_private_file(
        &vault.dir().join(format!("{vault_entry_name}.age")),
        &vault_ciphertext,
    );
    let decrypted_vault = vault
        .get(&vault_entry_name)
        .expect("decrypt vault")
        .expect("present");
    assert_eq!(
        decrypted_vault.expose().as_slice(),
        vault_plaintext.as_slice()
    );
}
