//! Chromium's cookie encryption against vectors made outside this code (Python's
//! `hashlib.pbkdf2_hmac` and `openssl enc -aes-128-cbc`): Linux `v10` ("peanuts", one
//! round), macOS `v10` (a made-up Keychain password, 1003 rounds), and from `meta.version`
//! 24 the SHA-256 of the host in front of the value. Then a whole `Cookies` store, as the
//! `sqlite3` CLI writes it, read through `chromium::read`.

use std::path::Path;
use std::process::Command;

use mixtape_client::cookies::chromium::{self, Keys, Kind, decrypt, derive, plaintext};
use mixtape_client::cookies::discover::Os;
use mixtape_core::cookies::SameSite;
use mixtape_keystore::Secret;

fn unhex(s: &str) -> Vec<u8> {
    (0..s.len())
        .step_by(2)
        .map(|i| u8::from_str_radix(&s[i..i + 2], 16).unwrap())
        .collect()
}

fn hex(b: &[u8]) -> String {
    use std::fmt::Write as _;
    b.iter().fold(String::new(), |mut s, x| {
        let _ = write!(s, "{x:02x}");
        s
    })
}

/// PBKDF2-HMAC-SHA1("peanuts", "saltysalt", 1, 16).
const PEANUTS_KEY: &str = "fd621fe5a2b402539dfa147ca9272778";
/// PBKDF2-HMAC-SHA1("fake-keychain-password-0001", "saltysalt", 1003, 16).
const MAC_KEY: &str = "76988fb38b15370c803f0d035072ec09";
const MAC_PASSWORD: &str = "fake-keychain-password-0001";
/// "linux-v10-value-not-real" under the peanuts key.
const LINUX_V10: &str = "047d398e93a0363126b93b0ce566647bf5a056af0d38252aa82bd2c48a39bf5a";
/// "mac-v10-value-not-real" under the macOS key.
const MAC_V10: &str = "038e3abeeed161c01525cdb345988fb6181779831441d1ae33eb241671ba82a4";
/// SHA-256(".example.com") ‖ "v24-value-not-real" under the peanuts key.
const V24: &str = "1bb654833fa6f8a731528db92d657dc37c87544a81ba7875d0681273543b4e4f9ed06fec0f29b079ec3d647b475d94382d63e10cfb1f7055ed98efdacef0ea05";

fn v10(ct: &str) -> Vec<u8> {
    let mut b = b"v10".to_vec();
    b.extend(unhex(ct));
    b
}

#[test]
fn keys_derive_as_chromium_derives_them() {
    let linux = derive(&Secret::new("peanuts".to_owned()), 1);
    assert_eq!(hex(linux.expose()), PEANUTS_KEY);
    let mac = derive(&Secret::new(MAC_PASSWORD.to_owned()), 1003);
    assert_eq!(hex(mac.expose()), MAC_KEY);
}

#[test]
fn linux_v10_decrypts_with_peanuts() {
    let key = derive(&Secret::new("peanuts".to_owned()), 1);
    let plain = decrypt(&key, &unhex(LINUX_V10)).unwrap();
    assert_eq!(&plain[..], b"linux-v10-value-not-real");
    // Keys for Linux find the v10 key on their own, without any keyring.
    let mut keys = Keys::new(mixtape_core::cookies::Browser::Chrome, Os::Linux);
    let (kind, plain) = plaintext(&mut keys, &v10(LINUX_V10), ".example.com", 23);
    assert_eq!(kind, Kind::V10);
    assert_eq!(&plain.unwrap()[..], b"linux-v10-value-not-real");
    // The wrong key doesn't decrypt.
    let wrong = derive(&Secret::new("not-peanuts".to_owned()), 1);
    assert!(
        decrypt(&wrong, &unhex(LINUX_V10)).is_none_or(|p| &p[..] != b"linux-v10-value-not-real")
    );
    assert!(
        decrypt(&key, &unhex(&LINUX_V10[..30])).is_none(),
        "not whole blocks"
    );
}

#[test]
fn macos_v10_decrypts_with_the_keychain_password() {
    let key = derive(&Secret::new(MAC_PASSWORD.to_owned()), 1003);
    let mut keys = Keys::fixed(Os::MacOs, Some(key), None);
    let (kind, plain) = plaintext(&mut keys, &v10(MAC_V10), "example.com", 0);
    assert_eq!(kind.label(Os::MacOs), "keychain");
    assert_eq!(&plain.unwrap()[..], b"mac-v10-value-not-real");
    // Without the Keychain's password there is nothing to decrypt with.
    let mut none = Keys::fixed(Os::MacOs, None, None);
    assert!(
        plaintext(&mut none, &v10(MAC_V10), "example.com", 0)
            .1
            .is_none()
    );
}

#[test]
fn version_24_values_start_with_their_hosts_digest() {
    let mut keys = Keys::new(mixtape_core::cookies::Browser::Chrome, Os::Linux);
    let (_, plain) = plaintext(&mut keys, &v10(V24), ".example.com", 24);
    assert_eq!(&plain.unwrap()[..], b"v24-value-not-real");
    // Another host's digest: refused, not handed on with 32 bytes of junk.
    let (_, plain) = plaintext(&mut keys, &v10(V24), ".evil.example", 24);
    assert!(plain.is_none());
    // Before version 24 the digest is part of the value.
    let (_, plain) = plaintext(&mut keys, &v10(V24), ".example.com", 23);
    assert_eq!(plain.unwrap().len(), 32 + b"v24-value-not-real".len());
}

fn sqlite(db: &Path, sql: &str) -> Option<()> {
    let out = match Command::new("sqlite3").arg(db).arg(sql).output() {
        Ok(o) => o,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            eprintln!("note: sqlite3 isn't installed; this test is skipped");
            return None;
        }
        Err(e) => panic!("sqlite3: {e}"),
    };
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    Some(())
}

#[test]
fn a_chromium_store_is_read_whole() {
    let tmp = tempfile::tempdir().unwrap();
    let db = tmp.path().join("Cookies");
    let row = |host: &str, top: &str, name: &str, value: &str, enc: &str, same: i32| {
        format!(
            "INSERT INTO cookies VALUES (13300000000000000, '{host}', '{top}', '{name}', '{value}', X'{enc}', '/', 13411699200000000, 1, 1, 13300000000000000, 1, 1, 1, {same}, 2, 443, 13300000000000000, 0, 0);"
        )
    };
    let sql = [
        "CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);".to_owned(),
        "INSERT INTO meta VALUES ('version', '24'), ('last_compatible_version', '24');".to_owned(),
        "CREATE TABLE cookies(creation_utc INTEGER NOT NULL, host_key TEXT NOT NULL, top_frame_site_key TEXT NOT NULL, name TEXT NOT NULL, value TEXT NOT NULL, encrypted_value BLOB NOT NULL, path TEXT NOT NULL, expires_utc INTEGER NOT NULL, is_secure INTEGER NOT NULL, is_httponly INTEGER NOT NULL, last_access_utc INTEGER NOT NULL, has_expires INTEGER NOT NULL, is_persistent INTEGER NOT NULL, priority INTEGER NOT NULL, samesite INTEGER NOT NULL, source_scheme INTEGER NOT NULL, source_port INTEGER NOT NULL, last_update_utc INTEGER NOT NULL, source_type INTEGER NOT NULL, has_cross_site_ancestor INTEGER NOT NULL, UNIQUE (host_key, top_frame_site_key, name, path, source_scheme, source_port));".to_owned(),
        row(".example.com", "", "sid", "", &hex(&v10(V24)), 1),
        row("plain.example.com", "", "plain", "plain-value-not-real", "", -1),
        row(".example.com", "https://other.example", "partitioned", "", &hex(&v10(V24)), 0),
        row(".example.com", "", "v11", "", "763131aabbccddeeff00112233445566", 2),
        row("evil.example", "", "moved", "", &hex(&v10(V24)), 2),
        row(".google.com", "", "__Secure-1PSIDTS", "bound-value-not-real", "", 0),
    ]
    .join("\n");
    let Some(()) = sqlite(&db, &sql) else { return };
    let mut keys = Keys::fixed(
        Os::Linux,
        Some(derive(&Secret::new("peanuts".to_owned()), 1)),
        None,
    );
    let h = chromium::read(&db, &mut keys).unwrap();
    assert_eq!(h.schema, 24);
    assert_eq!(h.skipped, 1, "the partitioned cookie");
    assert_eq!(
        h.undecryptable, 2,
        "v11 without a keyring, and another host's value"
    );
    let names: Vec<&str> = h.cookies.iter().map(|c| c.meta.key.name.as_str()).collect();
    assert_eq!(names, ["sid", "plain", "__Secure-1PSIDTS"]);
    let sid = &h.cookies[0];
    assert_eq!(sid.value.expose(), "v24-value-not-real");
    assert_eq!(sid.meta.key.domain, "example.com");
    assert!(!sid.meta.host_only && sid.meta.secure && sid.meta.http_only);
    assert_eq!(sid.meta.same_site, SameSite::Lax);
    assert_eq!(sid.meta.expires, Some(1_767_225_600));
    let plain = &h.cookies[1];
    assert!(plain.meta.host_only);
    assert_eq!(plain.meta.same_site, SameSite::Unspecified);
    assert_eq!(plain.value.expose(), "plain-value-not-real");
    assert!(
        h.cookies[2].meta.bound_hint,
        "a Google session timestamp may be device-bound"
    );
    assert_eq!(
        chromium::kinds_label(&h.kinds, Os::Linux),
        "plain 2, v10 2, v11 keyring 1"
    );
}
