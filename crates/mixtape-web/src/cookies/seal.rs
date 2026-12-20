//! A domain's cookies as one vault entry's plaintext, and the only place in the hub
//! (with `wire.rs`, which writes values out to a sink) that reads a cookie's value.
//!
//! The plaintext is `MAGIC`, the domain (`u16` length, bytes), then per cookie its name
//! (`u16`), path (`u16`) and value (`u32`), each length-prefixed, big-endian. Everything
//! else about a cookie (flags, expiry) is metadata and lives in `index.json`. Buffers are
//! sized once and zeroed when dropped, and the result goes straight into a `Secret`.

use mixtape_core::cookies::CookieKey;
use mixtape_keystore::Secret;
use zeroize::Zeroizing;

const MAGIC: &[u8] = b"mixtape-cookies 1\n";

/// A cookie value's text. Every look at a value in the hub's store goes through here.
fn value(v: &Secret<String>) -> &str {
    v.expose()
}

/// A sealed bundle's plaintext bytes.
fn plain(b: &Secret<Vec<u8>>) -> &[u8] {
    b.expose()
}

/// How long a value is, in bytes.
pub(crate) fn value_len(v: &Secret<String>) -> usize {
    value(v).len()
}

/// Whether a value is one a browser can take back: no control characters and no `;`.
pub(crate) fn value_ok(v: &Secret<String>) -> bool {
    !value(v).chars().any(|c| c.is_control() || c == ';')
}

fn len16(n: usize) -> [u8; 2] {
    u16::try_from(n).unwrap_or(u16::MAX).to_be_bytes()
}

/// Seals `cookies` (all of `domain`) into one plaintext. Names and paths are capped by
/// `CookieMeta::validate` well under `u16`, values under `u32`.
pub(crate) fn encode(domain: &str, cookies: &[(CookieKey, Secret<String>)]) -> Secret<Vec<u8>> {
    let size = MAGIC.len()
        + 2
        + domain.len()
        + cookies
            .iter()
            .map(|(k, v)| 2 + k.name.len() + 2 + k.path.len() + 4 + value_len(v))
            .sum::<usize>();
    let mut out = Zeroizing::new(Vec::with_capacity(size));
    out.extend_from_slice(MAGIC);
    out.extend_from_slice(&len16(domain.len()));
    out.extend_from_slice(domain.as_bytes());
    for (k, v) in cookies {
        let v = value(v).as_bytes();
        out.extend_from_slice(&len16(k.name.len()));
        out.extend_from_slice(k.name.as_bytes());
        out.extend_from_slice(&len16(k.path.len()));
        out.extend_from_slice(k.path.as_bytes());
        out.extend_from_slice(&u32::try_from(v.len()).unwrap_or(0).to_be_bytes());
        out.extend_from_slice(v);
    }
    Secret::new(std::mem::take(&mut *out))
}

fn take<'a>(rest: &mut &'a [u8], n: usize) -> Option<&'a [u8]> {
    let (head, tail) = rest.split_at_checked(n)?;
    *rest = tail;
    Some(head)
}

fn take16<'a>(rest: &mut &'a [u8]) -> Option<&'a [u8]> {
    let n = take(rest, 2)?;
    take(rest, usize::from(u16::from_be_bytes([n[0], n[1]])))
}

/// The cookies sealed for `domain`, each value straight into its own `Secret`. None when
/// the plaintext isn't a bundle, or is one for another domain.
pub(crate) fn decode(
    domain: &str,
    bundle: &Secret<Vec<u8>>,
) -> Option<Vec<(CookieKey, Secret<String>)>> {
    let mut rest = plain(bundle).strip_prefix(MAGIC)?;
    if take16(&mut rest)? != domain.as_bytes() {
        return None;
    }
    let mut out = Vec::new();
    while !rest.is_empty() {
        let name = std::str::from_utf8(take16(&mut rest)?).ok()?;
        let path = std::str::from_utf8(take16(&mut rest)?).ok()?;
        let n = take(&mut rest, 4)?;
        let n = usize::try_from(u32::from_be_bytes([n[0], n[1], n[2], n[3]])).ok()?;
        let text = std::str::from_utf8(take(&mut rest, n)?).ok()?;
        let mut owned = String::with_capacity(text.len());
        owned.push_str(text);
        out.push((
            CookieKey {
                domain: domain.to_owned(),
                name: name.to_owned(),
                path: path.to_owned(),
            },
            Secret::new(owned),
        ));
    }
    Some(out)
}

/// Whether two bundles hold the same bytes, compared in time that depends only on their
/// lengths.
pub(crate) fn same(a: &Secret<Vec<u8>>, b: &Secret<Vec<u8>>) -> bool {
    let (a, b) = (plain(a), plain(b));
    a.len() == b.len() && a.iter().zip(b).fold(0u8, |acc, (x, y)| acc | (x ^ y)) == 0
}

#[cfg(test)]
mod tests {
    use super::*;

    fn key(name: &str, path: &str) -> CookieKey {
        CookieKey {
            domain: "github.com".into(),
            name: name.into(),
            path: path.into(),
        }
    }

    #[test]
    fn a_bundle_round_trips_for_its_domain_only() {
        let items = vec![
            (key("a", "/"), Secret::new("one".to_owned())),
            (key("b", "/x"), Secret::new(String::new())),
            (key("c", "/"), Secret::new("ü-utf8".to_owned())),
        ];
        let sealed = encode("github.com", &items);
        let back = decode("github.com", &sealed).unwrap();
        assert_eq!(back.len(), 3);
        for ((k1, v1), (k2, v2)) in items.iter().zip(&back) {
            assert_eq!(k1, k2);
            assert_eq!(v1.expose(), v2.expose());
        }
        assert!(decode("gitlab.com", &sealed).is_none());
        assert!(decode("github.com", &Secret::new(b"junk".to_vec())).is_none());
        let mut cut = sealed.expose().clone();
        cut.pop();
        assert!(decode("github.com", &Secret::new(cut)).is_none());
    }

    #[test]
    fn same_compares_bytes() {
        let a = encode("a.com", &[(key("n", "/"), Secret::new("v1".to_owned()))]);
        let b = encode("a.com", &[(key("n", "/"), Secret::new("v1".to_owned()))]);
        let c = encode("a.com", &[(key("n", "/"), Secret::new("v2".to_owned()))]);
        assert!(same(&a, &b));
        assert!(!same(&a, &c));
        assert!(!same(&a, &Secret::new(Vec::new())));
    }

    #[test]
    fn values_with_control_characters_are_refused() {
        assert!(value_ok(&Secret::new("abc=def".to_owned())));
        assert!(!value_ok(&Secret::new("a\nb".to_owned())));
        assert!(!value_ok(&Secret::new("a;b".to_owned())));
        assert!(!value_ok(&Secret::new("a\0".to_owned())));
    }

    #[derive(serde::Serialize, serde::Deserialize)]
    struct AgeKeystoreFixture {
        schema_version: u32,
        synthetic_only: bool,
        // Hybrid ML-KEM-768 + X25519 identity & single keystore secret
        pq_identity: String,
        pq_recipient: String,
        pq_identity_file_text: String,
        pq_key_name: String,
        pq_plaintext: String,
        pq_ciphertext_b64: String,
        // Legacy X25519 identity & single keystore secret
        legacy_identity: String,
        legacy_recipient: String,
        legacy_identity_file_text: String,
        legacy_key_name: String,
        legacy_plaintext: String,
        legacy_ciphertext_b64: String,
        // Scrypt passphrase backup bundle (`mixtape-keystore-bundle 1\n`)
        scrypt_passphrase: String,
        bundle_entry_1_name: String,
        bundle_entry_1_value: String,
        bundle_entry_2_name: String,
        bundle_entry_2_value: String,
        scrypt_bundle_plaintext_b64: String,
        scrypt_bundle_ciphertext_b64: String,
        // Cookie vault (`mixtape-cookies 1\n`) encrypted to PQ identity
        cookie_vault_domain: String,
        cookie_vault_entry_name: String,
        cookie_vault_cookies: Vec<FixtureCookie>,
        cookie_vault_plaintext_b64: String,
        cookie_vault_ciphertext_b64: String,
    }

    #[derive(Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
    struct FixtureCookie {
        name: String,
        path: String,
        value: String,
    }

    fn age_keystore_fixture_path() -> std::path::PathBuf {
        std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../testdata/go-parity/age_keystore.json")
    }

    #[test]
    #[ignore = "run explicitly to regenerate testdata/go-parity/age_keystore.json"]
    #[allow(clippy::too_many_lines)]
    fn generate_age_keystore_golden_vector() {
        use std::os::unix::fs::PermissionsExt as _;

        use base64::Engine as _;
        use base64::engine::general_purpose::STANDARD;
        use mixtape_keystore::{BackupTo, Keystore};

        // Standard age spec test vector X25519 identity (synthetic, never used in prod).
        const LEGACY_SK: &str =
            "AGE-SECRET-KEY-1GQ9778VQXMMJVE8SK7J6VT8UJ4HDQAJUVSFCWCM02D8GEWQ72PVQ2Y5J33";
        const LEGACY_PK: &str = "age1t7rxyev2z3rw82stdlrrepyc39nvn86l5078zqkf5uasdy86jp6svpy7pa";

        // 1. Generate synthetic PQ keystore & encrypt one secret.
        let pq_tmp = tempfile::tempdir().unwrap();
        let pq_ks = Keystore::open(pq_tmp.path()).unwrap();
        let pq_key_name = "demo.api_token".to_owned();
        let pq_plaintext = "mixtape-test-secret-value-001".to_owned();
        pq_ks
            .set(&pq_key_name, &Secret::new(pq_plaintext.clone()))
            .unwrap();
        let pq_id_text = std::fs::read_to_string(pq_ks.dir().join("identity.txt")).unwrap();
        let pq_recipient = pq_id_text
            .lines()
            .find_map(|l| l.strip_prefix("# public key: "))
            .unwrap()
            .to_owned();
        let pq_identity = pq_id_text
            .lines()
            .find(|l| l.starts_with("AGE-SECRET-KEY-PQ-1"))
            .unwrap()
            .to_owned();
        let pq_ct = std::fs::read(pq_ks.dir().join(format!("{pq_key_name}.age"))).unwrap();

        // 2. Legacy X25519 keystore & encrypt one secret.
        let legacy_tmp = tempfile::tempdir().unwrap();
        let legacy_ks = Keystore::open(legacy_tmp.path()).unwrap();
        let legacy_id_text =
            format!("# synthetic legacy test identity\n# public key: {LEGACY_PK}\n{LEGACY_SK}\n");
        let legacy_id_path = legacy_ks.dir().join("identity.txt");
        std::fs::write(&legacy_id_path, &legacy_id_text).unwrap();
        std::fs::set_permissions(&legacy_id_path, std::fs::Permissions::from_mode(0o600)).unwrap();
        let legacy_key_name = "legacy.token".to_owned();
        let legacy_plaintext = "mixtape-test-legacy-secret-002".to_owned();
        legacy_ks
            .set(&legacy_key_name, &Secret::new(legacy_plaintext.clone()))
            .unwrap();
        let legacy_ct =
            std::fs::read(legacy_ks.dir().join(format!("{legacy_key_name}.age"))).unwrap();

        // 3. Scrypt passphrase backup bundle (`mixtape-keystore-bundle 1\n` framing).
        let bundle_tmp = tempfile::tempdir().unwrap();
        let bundle_ks = Keystore::open(bundle_tmp.path()).unwrap();
        let b1_name = "alpha.service".to_owned();
        let b1_val = "mixtape-test-bundle-secret-alpha".to_owned();
        let b2_name = "beta.service".to_owned();
        let b2_val = "mixtape-test-bundle-secret-beta".to_owned();
        bundle_ks
            .set(&b1_name, &Secret::new(b1_val.clone()))
            .unwrap();
        bundle_ks
            .set(&b2_name, &Secret::new(b2_val.clone()))
            .unwrap();
        let passphrase = "mixtape-test-passphrase-vector".to_owned();
        let (scrypt_ct, count) = bundle_ks
            .export(&BackupTo::Passphrase(Secret::new(passphrase.clone())))
            .unwrap();
        assert_eq!(count, 2);

        let mut bundle_plain = b"mixtape-keystore-bundle 1\n".to_vec();
        for (name, val) in [(&b1_name, &b1_val), (&b2_name, &b2_val)] {
            bundle_plain.extend_from_slice(&u16::try_from(name.len()).unwrap().to_be_bytes());
            bundle_plain.extend_from_slice(name.as_bytes());
            bundle_plain.extend_from_slice(&u32::try_from(val.len()).unwrap().to_be_bytes());
            bundle_plain.extend_from_slice(val.as_bytes());
        }

        // 4. Cookie vault (`mixtape-cookies 1\n` framing) encrypted under the PQ identity.
        let domain = "example.test".to_owned();
        let entry_name = crate::cookies::entry_name(&domain);
        let cookies = vec![
            FixtureCookie {
                name: "session_id".to_owned(),
                path: "/".to_owned(),
                value: "mixtape-test-cookie-val-1".to_owned(),
            },
            FixtureCookie {
                name: "prefs".to_owned(),
                path: "/app".to_owned(),
                value: "theme=studio-ü".to_owned(),
            },
        ];
        let pairs: Vec<(CookieKey, Secret<String>)> = cookies
            .iter()
            .map(|c| {
                (
                    CookieKey {
                        domain: domain.clone(),
                        name: c.name.clone(),
                        path: c.path.clone(),
                    },
                    Secret::new(c.value.clone()),
                )
            })
            .collect();
        let sealed = encode(&domain, &pairs);
        let vault = pq_ks
            .vault(&pq_tmp.path().join("cookies/vault"), 1 << 20)
            .unwrap();
        vault.put(&entry_name, &sealed).unwrap();
        let vault_ct = std::fs::read(vault.dir().join(format!("{entry_name}.age"))).unwrap();

        let fixture = AgeKeystoreFixture {
            schema_version: 1,
            synthetic_only: true,
            pq_identity,
            pq_recipient,
            pq_identity_file_text: pq_id_text,
            pq_key_name,
            pq_plaintext,
            pq_ciphertext_b64: STANDARD.encode(&pq_ct),
            legacy_identity: LEGACY_SK.to_owned(),
            legacy_recipient: LEGACY_PK.to_owned(),
            legacy_identity_file_text: legacy_id_text,
            legacy_key_name,
            legacy_plaintext,
            legacy_ciphertext_b64: STANDARD.encode(&legacy_ct),
            scrypt_passphrase: passphrase,
            bundle_entry_1_name: b1_name,
            bundle_entry_1_value: b1_val,
            bundle_entry_2_name: b2_name,
            bundle_entry_2_value: b2_val,
            scrypt_bundle_plaintext_b64: STANDARD.encode(&bundle_plain),
            scrypt_bundle_ciphertext_b64: STANDARD.encode(&scrypt_ct),
            cookie_vault_domain: domain,
            cookie_vault_entry_name: entry_name,
            cookie_vault_cookies: cookies,
            cookie_vault_plaintext_b64: STANDARD.encode(sealed.expose()),
            cookie_vault_ciphertext_b64: STANDARD.encode(&vault_ct),
        };

        let path = age_keystore_fixture_path();
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        let mut json = serde_json::to_string_pretty(&fixture).unwrap();
        json.push('\n');
        std::fs::write(&path, json).unwrap();
    }

    #[test]
    fn committed_cookie_vault_golden_vector_round_trips_exact_bytes() {
        use std::os::unix::fs::PermissionsExt as _;

        use base64::Engine as _;
        use base64::engine::general_purpose::STANDARD;
        use mixtape_keystore::Keystore;

        let raw = std::fs::read_to_string(age_keystore_fixture_path())
            .expect("read testdata/go-parity/age_keystore.json");
        let f: AgeKeystoreFixture = serde_json::from_str(&raw).expect("parse age_keystore.json");
        assert_eq!(f.schema_version, 1);
        assert!(f.synthetic_only);
        assert_eq!(
            crate::cookies::entry_name(&f.cookie_vault_domain),
            f.cookie_vault_entry_name
        );

        let expected_plain = STANDARD.decode(&f.cookie_vault_plaintext_b64).unwrap();
        let pairs: Vec<(CookieKey, Secret<String>)> = f
            .cookie_vault_cookies
            .iter()
            .map(|c| {
                (
                    CookieKey {
                        domain: f.cookie_vault_domain.clone(),
                        name: c.name.clone(),
                        path: c.path.clone(),
                    },
                    Secret::new(c.value.clone()),
                )
            })
            .collect();
        let reencoded = encode(&f.cookie_vault_domain, &pairs);
        assert_eq!(reencoded.expose().as_slice(), expected_plain.as_slice());

        // Decrypt PQ ciphertext via Keystore::vault and decode via cookies::seal::decode.
        let tmp = tempfile::tempdir().unwrap();
        let ks = Keystore::open(tmp.path()).unwrap();
        let id_path = ks.dir().join("identity.txt");
        std::fs::write(&id_path, &f.pq_identity_file_text).unwrap();
        std::fs::set_permissions(&id_path, std::fs::Permissions::from_mode(0o600)).unwrap();
        let vault = ks
            .vault(&tmp.path().join("cookies/vault"), 1 << 20)
            .unwrap();
        let ct = STANDARD.decode(&f.cookie_vault_ciphertext_b64).unwrap();
        let entry_path = vault
            .dir()
            .join(format!("{}.age", f.cookie_vault_entry_name));
        std::fs::write(&entry_path, &ct).unwrap();
        std::fs::set_permissions(&entry_path, std::fs::Permissions::from_mode(0o600)).unwrap();

        let decrypted = vault.get(&f.cookie_vault_entry_name).unwrap().unwrap();
        assert_eq!(decrypted.expose().as_slice(), expected_plain.as_slice());

        let decoded = decode(&f.cookie_vault_domain, &decrypted).unwrap();
        let got: Vec<FixtureCookie> = decoded
            .iter()
            .map(|(k, v)| FixtureCookie {
                name: k.name.clone(),
                path: k.path.clone(),
                value: v.expose().to_owned(),
            })
            .collect();
        assert_eq!(got, f.cookie_vault_cookies);
        assert!(decode("other.example.test", &decrypted).is_none());
    }
}
