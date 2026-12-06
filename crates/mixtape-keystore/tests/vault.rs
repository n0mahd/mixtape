//! The vault against a real folder: round trips, permissions, what is on disk, names and
//! the identity it is sealed to.

use std::os::unix::fs::PermissionsExt as _;
use std::path::Path;

use mixtape_keystore::{Keystore, KeystoreError, Secret};

const CANARY: &[u8] = b"canary-cookie-value-not-real-7f3a";
const NAME: &str = "0123456789abcdef0123456789abcdef";
const OTHER: &str = "fedcba9876543210fedcba9876543210";

fn blob(bytes: &[u8]) -> Secret<Vec<u8>> {
    Secret::new(bytes.to_vec())
}

fn mode(p: &Path) -> u32 {
    std::fs::metadata(p).unwrap().permissions().mode() & 0o777
}

fn contains(hay: &[u8], needle: &[u8]) -> bool {
    hay.windows(needle.len()).any(|w| w == needle)
}

#[test]
fn an_entry_round_trips_sealed_and_private() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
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
    let a = tempfile::tempdir().unwrap();
    let b = tempfile::tempdir().unwrap();
    let va = Keystore::open(a.path())
        .unwrap()
        .vault(&a.path().join("v"), 1024)
        .unwrap();
    va.put(NAME, &blob(CANARY)).unwrap();
    let vb = Keystore::open(b.path())
        .unwrap()
        .vault(&b.path().join("v"), 1024)
        .unwrap();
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
    let tmp = tempfile::tempdir().unwrap();
    let v = Keystore::open(tmp.path())
        .unwrap()
        .vault(&tmp.path().join("v"), 1024)
        .unwrap();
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
    let tmp = tempfile::tempdir().unwrap();
    let v = Keystore::open(tmp.path())
        .unwrap()
        .vault(&tmp.path().join("v"), 8)
        .unwrap();
    assert!(v.put(NAME, &blob(b"12345678")).is_ok());
    assert!(matches!(
        v.put(NAME, &blob(b"123456789")),
        Err(KeystoreError::TooLarge(8))
    ));
}

#[test]
fn remove_and_clear() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    ks.set("search", &Secret::new("test-key-not-real-0001".to_owned()))
        .unwrap();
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
