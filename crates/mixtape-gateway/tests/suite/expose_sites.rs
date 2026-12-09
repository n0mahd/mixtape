//! `Secret::expose` is the only way to a key's value. This lists every place in the
//! workspace's production code that calls it, so a new one is a reviewed change: each
//! must hand the key to where it belongs and nowhere else.

use std::path::Path;

/// File, and how many calls it may hold, with what each is for.
const ALLOWED: &[(&str, usize, &str)] = &[
    // Validating, encrypting and backing up keys inside the keystore itself.
    (
        "crates/mixtape-keystore/src/store.rs",
        8,
        "validate, encrypt, bundle, passphrase",
    ),
    ("crates/mixtape-keystore/src/secret.rs", 0, "defines it"),
    // The upstream request header (Bearer or named), the one exit for remote servers.
    ("crates/mixtape-gateway/src/lib.rs", 3, "key_header"),
    // Response secret-masking: builds byte needles to scrub leaked secrets before returning.
    (
        "crates/mixtape-gateway/src/mask.rs",
        1,
        "MaskSet::from_secrets",
    ),
    // Hub-managed OAuth2: parse sealed token bundle and send optional client_secret to token URL.
    (
        "crates/mixtape-gateway/src/oauth.rs",
        3,
        "load_bundle, refresh_bundle, exchange_code",
    ),
    // A hub-run server's environment, the one exit for hub servers.
    ("crates/mixtape-gateway/src/stdio.rs", 1, "command"),
    // Bring in: finding the key's value in the agent's old file, to keep a copy without it.
    ("crates/mixtape-fs/src/bring_key.rs", 1, "without_key"),
    // Comparing the two passphrases typed for a backup.
    (
        "crates/mixtape-hub/src/keystore_cmd.rs",
        2,
        "new_passphrase",
    ),
    // Cookie sync (decision 0110). Encrypting a sealed bundle into the vault.
    ("crates/mixtape-keystore/src/vault.rs", 1, "put"),
    // Sealing a domain's cookies: a value's bytes, and a bundle's plaintext.
    ("crates/mixtape-web/src/cookies/seal.rs", 2, "value, plain"),
    // A kept cookie's value written into a sink's answer.
    (
        "crates/mixtape-web/src/cookies/wire.rs",
        1,
        "OutCookie::serialize",
    ),
    // Decrypting a Chromium cookie's value read from its store.
    (
        "crates/mixtape-client/src/cookies/chromium.rs",
        2,
        "decrypt",
    ),
    // A cookie's value written into the hub's request (source push).
    ("crates/mixtape-client/src/cookies/wire.rs", 1, "serialize"),
    // A cookie's value handed to the browser over CDP (sink inject).
    ("crates/mixtape-client/src/cookies/cdp.rs", 1, "set_cookie"),
];

fn walk(dir: &Path, out: &mut Vec<std::path::PathBuf>) {
    for e in std::fs::read_dir(dir).into_iter().flatten().flatten() {
        let p = e.path();
        if p.is_dir() {
            walk(&p, out);
        } else if p.extension().is_some_and(|x| x == "rs") {
            out.push(p);
        }
    }
}

#[test]
fn keys_are_exposed_only_where_they_are_handed_on() {
    let root = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../..")
        .canonicalize()
        .unwrap();
    let mut files = Vec::new();
    for c in std::fs::read_dir(root.join("crates")).unwrap().flatten() {
        walk(&c.path().join("src"), &mut files);
    }
    let mut found = Vec::new();
    for f in files {
        let text = std::fs::read_to_string(&f).unwrap();
        // Production code only: stop at the test module.
        let prod = text.split("#[cfg(test)]").next().unwrap_or_default();
        let n: usize = prod
            .lines()
            .filter(|l| !l.trim_start().starts_with("//"))
            .map(|l| l.matches(".expose()").count())
            .sum();
        if n > 0 {
            let rel = f
                .strip_prefix(&root)
                .unwrap()
                .to_string_lossy()
                .replace('\\', "/");
            found.push((rel, n));
        }
    }
    for (file, n) in &found {
        let allowed = ALLOWED.iter().find(|(f, ..)| f == file);
        match allowed {
            Some((_, max, _)) => assert!(
                n <= max,
                "{file} calls expose() {n} times; the list allows {max}. Review the new call, then update tests/suite/expose_sites.rs"
            ),
            None => panic!(
                "{file} calls Secret::expose(); add it to tests/suite/expose_sites.rs only if it hands the key to where it belongs"
            ),
        }
    }
}
