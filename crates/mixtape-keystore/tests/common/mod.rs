//! Shared fixture and ciphertext-assertion helpers for `mixtape-keystore` integration tests.

#![allow(dead_code, reason = "each test binary uses a subset of helpers")]

use std::os::unix::fs::PermissionsExt as _;
use std::path::Path;

use mixtape_keystore::{Keystore, Secret};
use tempfile::TempDir;

// Standard `age` test vector X25519 keypair (never used in production).
pub const LEGACY_X25519_SK: &str =
    "AGE-SECRET-KEY-1GQ9778VQXMMJVE8SK7J6VT8UJ4HDQAJUVSFCWCM02D8GEWQ72PVQ2Y5J33";
pub const LEGACY_X25519_PK: &str = "age1t7rxyev2z3rw82stdlrrepyc39nvn86l5078zqkf5uasdy86jp6svpy7pa";

pub fn legacy_identity_file() -> String {
    format!("# legacy test identity\n# public key: {LEGACY_X25519_PK}\n{LEGACY_X25519_SK}\n")
}

pub fn write_legacy_identity(ks: &Keystore) {
    let path = ks.dir().join("identity.txt");
    std::fs::write(&path, legacy_identity_file()).unwrap();
    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
}

pub fn open_ks() -> (TempDir, Keystore) {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    (tmp, ks)
}

pub fn open_legacy_ks() -> (TempDir, Keystore) {
    let (tmp, ks) = open_ks();
    write_legacy_identity(&ks);
    (tmp, ks)
}

/// Generates a fresh offline hybrid PQ identity and returns `(identity_file_text, public_key)`.
pub fn generate_pq_identity() -> (String, String) {
    let (_tmp, ks) = open_ks();
    ks.set("init", &secret("seed-key-not-real")).unwrap();
    let text = std::fs::read_to_string(ks.dir().join("identity.txt")).unwrap();
    let recipient = text
        .lines()
        .find_map(|l| l.strip_prefix("# public key: "))
        .unwrap()
        .to_owned();
    (text, recipient)
}

pub fn secret(s: &str) -> Secret<String> {
    Secret::new(s.to_owned())
}

pub fn blob(bytes: &[u8]) -> Secret<Vec<u8>> {
    Secret::new(bytes.to_vec())
}

pub fn mode(p: &Path) -> u32 {
    std::fs::metadata(p).unwrap().permissions().mode() & 0o777
}

pub fn contains(hay: &[u8], needle: &[u8]) -> bool {
    hay.windows(needle.len()).any(|w| w == needle)
}

pub fn assert_pq_age(path: &Path) {
    let ct = std::fs::read(path).unwrap();
    assert!(contains(&ct, b"-> mlkem768x25519 "), "{}", path.display());
    assert!(!contains(&ct, b"-> X25519 "), "{}", path.display());
}

pub fn assert_legacy_age(path: &Path) {
    let ct = std::fs::read(path).unwrap();
    assert!(contains(&ct, b"-> X25519 "), "{}", path.display());
}

pub fn get_key(ks: &Keystore, name: &str) -> String {
    ks.get(name).unwrap().unwrap().expose().to_owned()
}
