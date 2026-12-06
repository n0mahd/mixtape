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
}
