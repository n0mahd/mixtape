//! The vault against a real folder: round trips, permissions, what is on disk, names and
//! the identity it is sealed to.

mod common;

use common::{
    assert_legacy_age, assert_pq_age, blob, contains, mode, open_ks, open_legacy_ks, secret,
};
use mixtape_keystore::{Keystore, KeystoreError};

const CANARY: &[u8] = b"canary-cookie-value-not-real-7f3a";
const NAME: &str = "0123456789abcdef0123456789abcdef";
const OTHER: &str = "fedcba9876543210fedcba9876543210";

#[test]
fn an_entry_round_trips_sealed_and_private() {
    let (tmp, ks) = open_ks();
    let dir = tmp.path().join("cookies/vault");
    let v = ks.vault(&dir, 1 << 20).unwrap();
    assert_eq!(mode(&dir), 0o700);
    assert!(v.get(NAME).unwrap().is_none());
    v.put(NAME, &blob(CANARY)).unwrap();
    assert_eq!(v.get(NAME).unwrap().unwrap().expose().as_slice(), CANARY);
    let file = dir.join(format!("{NAME}.age"));
    assert_eq!(mode(&file), 0o600);
    // Nothing on disk, under the vault or the keystore, holds the plaintext.
    for d in [dir.as_path(), ks.dir()] {
        for e in std::fs::read_dir(d).unwrap() {
            let bytes = std::fs::read(e.unwrap().path()).unwrap();
            assert!(!contains(&bytes, CANARY));
        }
    }
    // The same identity as the keystore's: a second handle opens it.
    let again = Keystore::open(tmp.path())
        .unwrap()
        .vault(&dir, 1 << 20)
        .unwrap();
    assert_eq!(
        again.get(NAME).unwrap().unwrap().expose().as_slice(),
        CANARY
    );
}

#[test]
fn another_identity_cannot_open_it() {
    let (a, ka) = open_ks();
    let (b, kb) = open_ks();
    let va = ka.vault(&a.path().join("v"), 1024).unwrap();
    va.put(NAME, &blob(CANARY)).unwrap();
    let vb = kb.vault(&b.path().join("v"), 1024).unwrap();
    // Make b's identity first, then hand it a's sealed file.
    vb.put(OTHER, &blob(b"x")).unwrap();
    std::fs::copy(
        a.path().join(format!("v/{NAME}.age")),
        b.path().join(format!("v/{NAME}.age")),
    )
    .unwrap();
    assert!(matches!(vb.get(NAME), Err(KeystoreError::Undecryptable(_))));
}

#[test]
fn names_are_only_hex_hashes() {
    let (tmp, ks) = open_ks();
    let v = ks.vault(&tmp.path().join("v"), 1024).unwrap();
    for bad in [
        "",
        "github.com",
        "../../keystore/identity",
        "0123456789ABCDEF0123456789ABCDEF",
        "0123456789abcdef0123456789abcde",
        "0123456789abcdef0123456789abcdef0",
        "0123456789abcdef/123456789abcdef",
        "0123456789abcdef.123456789abcdef",
    ] {
        assert!(
            matches!(v.put(bad, &blob(b"x")), Err(KeystoreError::BadEntryName)),
            "{bad}"
        );
        assert!(matches!(v.get(bad), Err(KeystoreError::BadEntryName)));
        assert!(matches!(v.remove(bad), Err(KeystoreError::BadEntryName)));
    }
}

#[test]
fn entries_are_capped() {
    let (tmp, ks) = open_ks();
    let v = ks.vault(&tmp.path().join("v"), 8).unwrap();
    assert!(v.put(NAME, &blob(b"12345678")).is_ok());
    assert!(matches!(
        v.put(NAME, &blob(b"123456789")),
        Err(KeystoreError::TooLarge(8))
    ));
}

#[test]
fn remove_and_clear() {
    let (tmp, ks) = open_ks();
    ks.set("search", &secret("test-key-not-real-0001")).unwrap();
    let dir = tmp.path().join("v");
    let v = ks.vault(&dir, 1024).unwrap();
    v.put(NAME, &blob(CANARY)).unwrap();
    v.put(OTHER, &blob(CANARY)).unwrap();
    std::fs::write(dir.join("unrelated.txt"), "kept").unwrap();
    assert!(v.remove(NAME).unwrap());
    assert!(!v.remove(NAME).unwrap());
    assert_eq!(v.clear().unwrap(), 1);
    assert!(v.get(OTHER).unwrap().is_none());
    assert!(dir.join("unrelated.txt").exists());
    // The keystore's own keys and identity are untouched, and no vault entry is a key.
    assert_eq!(ks.names().unwrap(), ["search"]);
    assert!(ks.get("search").unwrap().is_some());
}

#[test]
fn upgrade_to_post_quantum_reencrypts_cookie_vault_and_explicit_vaults() {
    let (tmp, ks) = open_legacy_ks();

    // Standard hub cookie vault at `<state>/cookies/vault` plus an extra custom vault.
    let cookie_dir = tmp.path().join("cookies/vault");
    let cookie_vault = ks.vault(&cookie_dir, 1 << 20).unwrap();
    let extra_dir = tmp.path().join("extra-vault");
    let extra_vault = ks.vault(&extra_dir, 1 << 20).unwrap();

    let payload_a: Vec<u8> = (0u8..=255).cycle().take(4096).collect();
    let payload_b = b"custom-vault-binary-\x00\xff-payload".to_vec();
    cookie_vault.put(NAME, &blob(&payload_a)).unwrap();
    extra_vault.put(OTHER, &blob(&payload_b)).unwrap();
    assert_eq!(cookie_vault.names().unwrap(), [NAME]);
    assert_eq!(extra_vault.names().unwrap(), [OTHER]);

    // Before upgrade: both vaults use legacy X25519.
    assert_legacy_age(&cookie_dir.join(format!("{NAME}.age")));
    assert_legacy_age(&extra_dir.join(format!("{OTHER}.age")));

    // Upgrade re-encrypts both the explicit vault and the auto-discovered cookie vault.
    assert!(
        ks.upgrade_to_post_quantum_with_vaults(&[&extra_vault])
            .unwrap()
    );
    assert!(ks.is_post_quantum().unwrap());

    // Both vault files are now pure PQ, mode 0600, and decrypt byte-for-byte identically.
    for (dir, entry, expected) in [
        (&cookie_dir, NAME, payload_a.as_slice()),
        (&extra_dir, OTHER, payload_b.as_slice()),
    ] {
        let p = dir.join(format!("{entry}.age"));
        assert_pq_age(&p);
        assert_eq!(mode(&p), 0o600);
        assert!(!contains(&std::fs::read(&p).unwrap(), expected));
    }
    assert_eq!(
        cookie_vault.get(NAME).unwrap().unwrap().expose().as_slice(),
        payload_a.as_slice()
    );
    assert_eq!(
        extra_vault.get(OTHER).unwrap().unwrap().expose().as_slice(),
        payload_b.as_slice()
    );

    // Legacy X25519 identity can no longer decrypt the upgraded vault entries.
    let (legacy_only, legacy_ks) = open_legacy_ks();
    let legacy_v = legacy_ks
        .vault(&legacy_only.path().join("v"), 1 << 20)
        .unwrap();
    std::fs::copy(
        cookie_dir.join(format!("{NAME}.age")),
        legacy_only.path().join(format!("v/{NAME}.age")),
    )
    .unwrap();
    assert!(matches!(
        legacy_v.get(NAME),
        Err(KeystoreError::Undecryptable(_))
    ));
}

#[test]
fn upgrade_to_post_quantum_auto_discovers_hub_cookie_vault() {
    let (tmp, ks) = open_legacy_ks();

    let cookie_dir = tmp.path().join("cookies/vault");
    let v = ks.vault(&cookie_dir, 1 << 20).unwrap();
    v.put(NAME, &blob(CANARY)).unwrap();

    // Plain `upgrade_to_post_quantum()` automatically upgrades `<state>/cookies/vault`.
    assert!(ks.upgrade_to_post_quantum().unwrap());
    assert!(ks.is_post_quantum().unwrap());
    assert_pq_age(&cookie_dir.join(format!("{NAME}.age")));
    assert_eq!(v.get(NAME).unwrap().unwrap().expose().as_slice(), CANARY);
}
