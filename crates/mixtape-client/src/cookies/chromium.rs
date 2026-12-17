//! Chromium's cookie store (`Cookies`): the `cookies` table, with values encrypted under
//! a key derived from the browser's Safe Storage password, and `meta.version`.
//!
//! - No `encrypted_value`: the `value` column is the value.
//! - `v10` on Linux: the key is PBKDF2-HMAC-SHA1("peanuts", "saltysalt", 1 round).
//! - `v11` on Linux: PBKDF2-HMAC-SHA1(the Secret Service's password, "saltysalt", 1).
//! - `v10` on macOS: PBKDF2-HMAC-SHA1(the Keychain's password, "saltysalt", 1003).
//!
//! The rest is AES-128-CBC with an IV of sixteen spaces and PKCS#7 padding. From
//! `meta.version` 24 the plaintext starts with SHA-256 of the cookie's `host_key`, which
//! is checked and taken off. Values go from the decrypted buffer (zeroed when dropped)
//! straight into a `Secret`; the derived keys are `Secret`s too, kept in memory only.

use std::collections::BTreeMap;
use std::num::NonZeroU32;
use std::path::Path;

use aws_lc_rs::cipher::{AES_128, DecryptionContext, PaddedBlockDecryptingKey, UnboundCipherKey};
use aws_lc_rs::iv::FixedLength;
use mixtape_core::cookies::{Browser, CookieMeta, KeyringIssue, SameSite, SourceScheme};
use mixtape_keystore::Secret;
use sha2::{Digest as _, Sha256};
use zeroize::Zeroizing;

use super::discover::{Keyring, Os};
use super::sqlite::{Db, Row, Table, Value};
use super::{Cookie, Harvest};

/// An AES-128 key's length.
pub const KEY_LEN: usize = 16;
const SALT: &[u8] = b"saltysalt";
const IV: [u8; 16] = [b' '; 16];
/// Linux's fixed password for `v10` values (no keyring).
const LINUX_V10_PASSWORD: &str = "peanuts";
/// The `meta.version` from which values start with SHA-256 of their host.
pub const HOST_DIGEST_VERSION: i64 = 24;

/// A derived AES key, kept only in memory.
pub type Key = Secret<[u8; KEY_LEN]>;

/// The AES key PBKDF2-HMAC-SHA1 derives from `password` in `rounds` rounds.
#[must_use]
pub fn derive(password: &Secret<String>, rounds: u32) -> Key {
    let mut out = [0u8; KEY_LEN];
    aws_lc_rs::pbkdf2::derive(
        aws_lc_rs::pbkdf2::PBKDF2_HMAC_SHA1,
        NonZeroU32::new(rounds).unwrap_or(NonZeroU32::MIN),
        SALT,
        password.expose().as_bytes(),
        &mut out,
    );
    let key = Secret::new(out);
    zeroize::Zeroize::zeroize(&mut out);
    key
}

/// `ciphertext` decrypted with `key` (AES-128-CBC, IV of spaces, PKCS#7), or None when it
/// doesn't decrypt (the wrong key, or damaged).
#[must_use]
pub fn decrypt(key: &Key, ciphertext: &[u8]) -> Option<Zeroizing<Vec<u8>>> {
    if ciphertext.is_empty() || !ciphertext.len().is_multiple_of(16) {
        return None;
    }
    let unbound = UnboundCipherKey::new(&AES_128, key.expose()).ok()?;
    let cipher = PaddedBlockDecryptingKey::cbc_pkcs7(unbound).ok()?;
    let mut buf = Zeroizing::new(ciphertext.to_vec());
    let len = cipher
        .decrypt(&mut buf, DecryptionContext::Iv128(FixedLength::from(IV)))
        .ok()?
        .len();
    buf.truncate(len);
    Some(buf)
}

/// Which key a value's prefix needs.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Kind {
    /// Not encrypted.
    Plain,
    V10,
    V11,
}

impl Kind {
    /// How doctor names it on `os`.
    #[must_use]
    pub const fn label(self, os: Os) -> &'static str {
        match (self, os) {
            (Self::Plain, _) => "plain",
            (Self::V10, Os::Linux) => "v10",
            (Self::V11, Os::Linux) => "v11 keyring",
            (Self::V10 | Self::V11, Os::MacOs) => "keychain",
        }
    }
}

/// A key, before and after it was looked up.
enum Slot {
    Unasked,
    Missing(Option<KeyringIssue>),
    Found(Key),
}

impl Slot {
    fn of(key: Option<Key>) -> Self {
        match key {
            Some(k) => Self::Found(k),
            None => Self::Missing(None),
        }
    }

    const fn known(&self) -> &'static str {
        match self {
            Self::Unasked => "unasked",
            Self::Missing(_) => "missing",
            Self::Found(_) => "found",
        }
    }

    const fn issue(&self) -> Option<KeyringIssue> {
        match self {
            Self::Missing(i) => *i,
            Self::Unasked | Self::Found(_) => None,
        }
    }
}

/// The keys a profile's values need, looked up in the keyring only when a value needs
/// one, and kept once found.
pub struct Keys {
    os: Os,
    keyring: Option<Keyring>,
    v10: Slot,
    v11: Slot,
}

impl std::fmt::Debug for Keys {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Keys")
            .field("os", &self.os)
            .field("v10", &self.v10.known())
            .field("v11", &self.v11.known())
            .finish_non_exhaustive()
    }
}

impl Keys {
    /// Keys for `browser` on `os`, from its keyring entry when a value needs it.
    #[must_use]
    pub const fn new(browser: Browser, os: Os) -> Self {
        Self {
            os,
            keyring: super::discover::keyring(browser),
            v10: Slot::Unasked,
            v11: Slot::Unasked,
        }
    }

    /// Keys given outright (tests, and a key already derived).
    #[must_use]
    pub fn fixed(os: Os, v10: Option<Key>, v11: Option<Key>) -> Self {
        Self {
            os,
            keyring: None,
            v10: Slot::of(v10),
            v11: Slot::of(v11),
        }
    }

    fn lookup(&self, kind: Kind) -> Slot {
        match (kind, self.os) {
            (Kind::V10, Os::Linux) => {
                Slot::Found(derive(&Secret::new(LINUX_V10_PASSWORD.to_owned()), 1))
            }
            (Kind::V11, Os::Linux) => {
                let Some(kr) = self.keyring.as_ref() else {
                    return Slot::Missing(None);
                };
                match super::keyring::lookup(kr, Os::Linux) {
                    super::keyring::Lookup::Found(pw) => Slot::Found(derive(&pw, 1)),
                    super::keyring::Lookup::Issue(i) => Slot::Missing(Some(i)),
                }
            }
            (Kind::V10, Os::MacOs) => {
                let Some(kr) = self.keyring.as_ref() else {
                    return Slot::Missing(None);
                };
                match super::keyring::lookup(kr, Os::MacOs) {
                    super::keyring::Lookup::Found(pw) => Slot::Found(derive(&pw, 1003)),
                    super::keyring::Lookup::Issue(i) => Slot::Missing(Some(i)),
                }
            }
            _ => Slot::Missing(None),
        }
    }

    /// Resets any failed lookup slots so a subsequent pass can retry once the keyring
    /// is unlocked or installed, while keeping already-derived keys in memory.
    pub fn clear_missing(&mut self) {
        if matches!(self.v10, Slot::Missing(_)) {
            self.v10 = Slot::Unasked;
        }
        if matches!(self.v11, Slot::Missing(_)) {
            self.v11 = Slot::Unasked;
        }
    }

    /// The keyring issue recorded by a failed lookup, if any.
    #[must_use]
    pub const fn issue(&self) -> Option<KeyringIssue> {
        if let Some(i) = self.v11.issue() {
            return Some(i);
        }
        self.v10.issue()
    }

    /// The key for `kind`, looked up once.
    pub fn key(&mut self, kind: Kind) -> Option<&Key> {
        if kind == Kind::Plain {
            return None;
        }
        let unasked = matches!(
            if kind == Kind::V10 {
                &self.v10
            } else {
                &self.v11
            },
            Slot::Unasked
        );
        if unasked {
            let found = self.lookup(kind);
            if kind == Kind::V10 {
                self.v10 = found;
            } else {
                self.v11 = found;
            }
        }
        match if kind == Kind::V10 {
            &self.v10
        } else {
            &self.v11
        } {
            Slot::Found(k) => Some(k),
            _ => None,
        }
    }
}

/// A value's plaintext: decrypted with the key its prefix names and, from `version` 24,
/// with its host's SHA-256 checked and taken off. None when it can't be had.
pub fn plaintext(
    keys: &mut Keys,
    encrypted: &[u8],
    host_key: &str,
    version: i64,
) -> (Kind, Option<Zeroizing<Vec<u8>>>) {
    let kind = if encrypted.starts_with(b"v10") {
        Kind::V10
    } else if encrypted.starts_with(b"v11") {
        Kind::V11
    } else {
        return (Kind::Plain, None);
    };
    let Some(key) = keys.key(kind) else {
        return (kind, None);
    };
    let Some(mut plain) = decrypt(key, &encrypted[3..]) else {
        return (kind, None);
    };
    if version >= HOST_DIGEST_VERSION {
        let digest = Sha256::digest(host_key.as_bytes());
        if plain.len() < 32 || plain[..32] != digest[..] {
            return (kind, None);
        }
        plain.drain(..32);
    }
    (kind, Some(plain))
}

/// The store's `meta.version`, 0 when it has none.
fn version(db: &Db) -> i64 {
    let Ok(meta) = db.table("meta") else {
        return 0;
    };
    let (k, v) = (meta.col("key"), meta.col("value"));
    db.rows(&meta)
        .unwrap_or_default()
        .iter()
        .find(|r| r.at(k).text() == Some("version"))
        .and_then(|r| match r.at(v) {
            Value::Int(i) => Some(*i),
            other => other.text()?.trim().parse().ok(),
        })
        .unwrap_or(0)
}

/// The first of `names` the table has.
fn col(t: &Table, names: &[&str]) -> Option<usize> {
    names.iter().find_map(|n| t.col(n))
}

fn flag(row: &Row, c: Option<usize>) -> bool {
    row.at(c).int().is_some_and(|v| v != 0)
}

const fn same_site_of(raw: Option<i64>) -> SameSite {
    match raw {
        Some(0) => SameSite::None,
        Some(1) => SameSite::Lax,
        Some(2) => SameSite::Strict,
        _ => SameSite::Unspecified,
    }
}

const fn source_scheme_of(raw: Option<i64>) -> SourceScheme {
    match raw {
        Some(1) => SourceScheme::NonSecure,
        Some(2) => SourceScheme::Secure,
        _ => SourceScheme::Unspecified,
    }
}

/// Every cookie in the Chromium store at `path`. Partitioned cookies are left out, and
/// so is a value that can't be decrypted (counted).
///
/// # Errors
/// The store can't be read.
pub fn read(path: &Path, keys: &mut Keys) -> Result<Harvest, String> {
    read_matching(path, keys, |_| true)
}

/// Cookies in the Chromium store at `path` whose normalized domain satisfies
/// `allow_domain`. Non-matching rows are skipped before reading or decrypting their
/// values (so the OS keyring is never touched for them).
///
/// # Errors
/// The store can't be read.
pub fn read_matching(
    path: &Path,
    keys: &mut Keys,
    allow_domain: impl Fn(&str) -> bool,
) -> Result<Harvest, String> {
    let db = Db::open(path).map_err(|e| e.to_string())?;
    let t = db.table("cookies").map_err(|e| e.to_string())?;
    let version = version(&db);
    let c = |names: &[&str]| col(&t, names);
    let (host, name, value, enc, cpath) = (
        c(&["host_key"]),
        c(&["name"]),
        c(&["value"]),
        c(&["encrypted_value"]),
        c(&["path"]),
    );
    let (expires, has_expires, secure, http_only, same_site, top_frame, source_scheme_col) = (
        c(&["expires_utc"]),
        c(&["has_expires", "is_persistent", "persistent"]),
        c(&["is_secure", "secure"]),
        c(&["is_httponly", "httponly"]),
        c(&["samesite"]),
        c(&["top_frame_site_key"]),
        c(&["source_scheme"]),
    );
    // A Device Bound Session Credentials column, where a build keeps one.
    let bound: Vec<usize> = t
        .columns
        .iter()
        .enumerate()
        .filter(|(_, n)| n.contains("bound") || n.contains("dbsc"))
        .map(|(i, _)| i)
        .collect();
    let rows = db.rows(&t).map_err(|e| e.to_string())?;
    let mut out = Harvest {
        schema: version,
        ..Harvest::default()
    };
    for row in &rows {
        if !row.at(top_frame).bytes().is_empty() {
            out.skipped += 1;
            continue;
        }
        let Some(host_key) = row.at(host).text() else {
            out.skipped += 1;
            continue;
        };
        let Ok(domain) = mixtape_core::cookies::normalize_domain(host_key) else {
            out.skipped += 1;
            continue;
        };
        if !allow_domain(&domain) {
            out.skipped += 1;
            continue;
        }
        let encrypted = row.at(enc).bytes();
        let (kind, plain) = if encrypted.is_empty() {
            let mut held = Zeroizing::new(Vec::new());
            held.extend_from_slice(row.at(value).bytes());
            (Kind::Plain, Some(held))
        } else {
            plaintext(keys, encrypted, host_key, version)
        };
        *out.kinds.entry(kind).or_default() += 1;
        let Some(plain) = plain else {
            out.undecryptable += 1;
            continue;
        };
        let has_expires = has_expires.is_none_or(|_| flag(row, has_expires));
        let name_text = row.at(name).text().unwrap_or_default().to_owned();
        let meta = CookieMeta {
            key: mixtape_core::cookies::CookieKey {
                domain: domain.clone(),
                name: name_text.clone(),
                path: row.at(cpath).text().unwrap_or("/").to_owned(),
            },
            host_only: !host_key.starts_with('.'),
            secure: flag(row, secure),
            http_only: flag(row, http_only),
            same_site: same_site_of(row.at(same_site).int()),
            expires: mixtape_core::cookies::chromium_expiry(
                row.at(expires).int().unwrap_or(0),
                has_expires,
            ),
            bound_hint: mixtape_core::cookies::may_be_device_bound(&domain, &name_text)
                || bound.iter().any(|&i| flag(row, Some(i))),
            source_scheme: source_scheme_of(row.at(source_scheme_col).int()),
        };
        match Cookie::new(meta, &plain) {
            Some(c) => out.cookies.push(c),
            None => out.skipped += 1,
        }
    }
    if out.undecryptable > 0 {
        out.keyring_issue = keys.issue();
    }
    Ok(out)
}

/// How many values of each kind, for doctor.
#[must_use]
pub fn kinds_label(kinds: &BTreeMap<Kind, usize>, os: Os) -> String {
    let parts: Vec<String> = kinds
        .iter()
        .map(|(k, n)| format!("{} {n}", k.label(os)))
        .collect();
    if parts.is_empty() {
        "no cookies".to_owned()
    } else {
        parts.join(", ")
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn read_matching_skips_non_allowlisted_rows_before_decryption() {
        let tmp = tempfile::tempdir().unwrap();
        let db = tmp.path().join("Cookies");
        // Put an encrypted v11 cookie on private-bank.example (no key provided!) and a
        // plain cookie on github.com. If read_matching tried to decrypt non-allowlisted
        // rows, `undecryptable` would be 1 and `kinds` would include V11.
        let sql = "\
CREATE TABLE meta (key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);\n\
INSERT INTO meta VALUES ('version', '24');\n\
CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT, expires_utc INTEGER, has_expires INTEGER, is_secure INTEGER, is_httponly INTEGER, samesite INTEGER);\n\
INSERT INTO cookies VALUES ('.github.com', '', 'sid', 'ok', X'', '/', 13411699200000000, 1, 1, 1, 1);\n\
INSERT INTO cookies VALUES ('.private-bank.example', '', 'vault', '', X'76313100112233445566778899aabbccddeeff', '/', 13411699200000000, 1, 1, 1, 1);";
        let Ok(out) = std::process::Command::new("sqlite3")
            .arg(&db)
            .arg(sql)
            .output()
        else {
            return;
        };
        assert!(
            out.status.success(),
            "{}",
            String::from_utf8_lossy(&out.stderr)
        );

        let mut keys = Keys::fixed(Os::Linux, None, None);
        let h = read_matching(&db, &mut keys, |d| d == "github.com").unwrap();
        assert_eq!(h.cookies.len(), 1);
        assert_eq!(h.cookies[0].meta.key.domain, "github.com");
        assert_eq!(
            h.undecryptable, 0,
            "non-allowlisted encrypted rows must never be decrypted"
        );
        assert!(!h.kinds.contains_key(&Kind::V11));
        assert_eq!(h.skipped, 1);
        assert_eq!(
            h.cookies[0].meta.source_scheme,
            SourceScheme::Unspecified,
            "tables without a source_scheme column default to Unspecified"
        );
    }

    #[test]
    fn reads_source_scheme_column_when_present() {
        let tmp = tempfile::tempdir().unwrap();
        let db = tmp.path().join("Cookies");
        let sql = "\
CREATE TABLE meta (key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);\n\
INSERT INTO meta VALUES ('version', '24');\n\
CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT, expires_utc INTEGER, has_expires INTEGER, is_secure INTEGER, is_httponly INTEGER, samesite INTEGER, source_scheme INTEGER);\n\
INSERT INTO cookies VALUES ('.google.com', '', 'SID', 'v1', X'', '/', 13411699200000000, 1, 0, 0, -1, 2);\n\
INSERT INTO cookies VALUES ('plain.example', '', 'http_id', 'v2', X'', '/', 13411699200000000, 1, 0, 0, -1, 1);\n\
INSERT INTO cookies VALUES ('legacy.example', '', 'old', 'v3', X'', '/', 13411699200000000, 1, 0, 0, -1, 0);";
        let Ok(out) = std::process::Command::new("sqlite3")
            .arg(&db)
            .arg(sql)
            .output()
        else {
            return;
        };
        assert!(
            out.status.success(),
            "{}",
            String::from_utf8_lossy(&out.stderr)
        );
        let mut keys = Keys::fixed(Os::Linux, None, None);
        let h = read(&db, &mut keys).unwrap();
        assert_eq!(h.cookies.len(), 3);
        let by_name = |n: &str| {
            h.cookies
                .iter()
                .find(|c| c.meta.key.name == n)
                .unwrap()
                .meta
                .source_scheme
        };
        assert_eq!(by_name("SID"), SourceScheme::Secure);
        assert_eq!(by_name("http_id"), SourceScheme::NonSecure);
        assert_eq!(by_name("old"), SourceScheme::Unspecified);
    }
}
