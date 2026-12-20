//! Share links: a 32-byte random token in the URL, of which the store keeps only the
//! SHA-256; an optional password (PBKDF2-HMAC-SHA256, 600,000 rounds, a 16-byte salt,
//! compared in constant time, at most two checks at once, five tries per link per 15
//! minutes); and, once unlocked, a signed path grant instead of a cookie:
//! `base64url(expiry ‖ HMAC-SHA256(grant.key, link id ‖ 0 ‖ expiry ‖ password epoch))`,
//! good for 12 hours, invalid at once when the password changes or the link is revoked.
//!
//! The hub's preview signs a grant the same way for one site (`<slug>` or
//! `<slug>--v<n>`), over `"preview:" ‖ site ‖ 0 ‖ expiry` ([`make_preview_grant`]): it
//! lets a sandboxed preview, whose requests come from an opaque origin, load its own
//! files under `/a/~<grant>/<site>/`. A link id is base64url, which has no `:`, so a
//! share grant and a preview grant never sign the same bytes and neither passes for the
//! other.

use std::collections::HashMap;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use base64::Engine as _;
use hmac::{KeyInit as _, Mac as _};
use mixtape_core::artifacts::{PasswordHash, ShareLink};
use sha2::{Digest as _, Sha256};

const B64: base64::engine::GeneralPurpose = base64::engine::general_purpose::URL_SAFE_NO_PAD;

/// PBKDF2 rounds for a new password (OWASP's 2023 figure for HMAC-SHA256). Tests run
/// with far fewer: the rounds are stored with each hash.
#[cfg(not(any(test, feature = "testing")))]
pub const PBKDF2_ROUNDS: u32 = 600_000;
#[cfg(any(test, feature = "testing"))]
pub const PBKDF2_ROUNDS: u32 = 1_000;

/// How long an unlock lasts.
pub const GRANT_SECS: u64 = 12 * 3600;
const ATTEMPTS: usize = 5;
const WINDOW: Duration = Duration::from_mins(15);

/// What a new share link holds, as the owner asked for it.
pub(crate) struct NewLink {
    pub label: String,
    /// Pinned to one version, or the live one.
    pub version: Option<mixtape_core::artifacts::VersionNo>,
    /// Days until it expires (1 to 365), or never.
    pub days: Option<u64>,
    pub password: Option<String>,
}

/// Makes a share link for `slug` as `by` (the store refuses an agent) and answers its URL,
/// shown this once: the store keeps only the token's hash. Needs the public listener and a
/// share address.
pub(crate) async fn create(
    s: &crate::AppState,
    st: std::sync::Arc<dyn mixtape_core::artifacts::port::ArtifactStore>,
    by: mixtape_core::artifacts::Publisher,
    slug: mixtape_core::artifacts::SiteSlug,
    want: NewLink,
) -> Result<Result<(ShareLink, String), mixtape_core::artifacts::port::StoreError>, crate::AppError>
{
    use crate::AppError;
    let cfg = s.artifact_rt.config();
    let Some(origin) = cfg.public_origin().filter(|_| cfg.listener()) else {
        return Err(AppError::Bad(
            "Share links need the public listener and a share-link address. Configure them in Settings → Artifacts."
                .into(),
        ));
    };
    let t = crate::clients::now();
    let expires_at = match want.days {
        None => None,
        Some(d) if (1..=365).contains(&d) => Some(t + 86_400 * d),
        Some(_) => return Err(AppError::Bad("Pick when the link expires.".into())),
    };
    let password = match want.password.filter(|p| !p.is_empty()) {
        None => None,
        Some(pw) => {
            if pw.chars().count() > 200 {
                return Err(AppError::Bad("That password is too long.".into()));
            }
            let _permit = s
                .artifact_rt
                .unlock
                .acquire()
                .await
                .map_err(|_| AppError::Internal)?;
            Some(
                tokio::task::spawn_blocking(move || hash_password(&pw))
                    .await
                    .map_err(|_| AppError::Internal)?
                    .map_err(|e| {
                        tracing::error!("share link: {e}");
                        AppError::Internal
                    })?,
            )
        }
    };
    let (token, token_hash) = new_token().map_err(|_| AppError::Internal)?;
    let link = ShareLink {
        id: new_id().map_err(|_| AppError::Internal)?,
        token_hash,
        version: want.version,
        expires_at,
        password,
        pw_epoch: 0,
        label: want.label.trim().to_owned(),
        created_at: t,
        revoked: false,
    };
    let made = super::blocking(move || st.create_share(&by, &slug, link)).await;
    Ok(made.map(|link| (link, format!("{origin}/s/{token}/"))))
}

/// A fresh link token and its SHA-256.
///
/// # Errors
/// The OS has no randomness to give.
pub fn new_token() -> Result<(String, [u8; 32]), String> {
    let mut raw = [0u8; 32];
    getrandom::fill(&mut raw).map_err(|e| format!("no randomness: {e}"))?;
    let token = B64.encode(raw);
    Ok((token.clone(), token_hash(&token)))
}

/// A link id: 12 random bytes.
///
/// # Errors
/// The OS has no randomness to give.
pub fn new_id() -> Result<String, String> {
    let mut raw = [0u8; 12];
    getrandom::fill(&mut raw).map_err(|e| format!("no randomness: {e}"))?;
    Ok(B64.encode(raw))
}

#[must_use]
pub fn token_hash(token: &str) -> [u8; 32] {
    Sha256::digest(token.as_bytes()).into()
}

/// Whether text can be a link token at all (43 base64url characters).
#[must_use]
pub fn token_shape(t: &str) -> bool {
    t.len() == 43
        && t.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
}

/// Hashes a new password.
///
/// # Errors
/// The OS has no randomness to give.
pub fn hash_password(password: &str) -> Result<PasswordHash, String> {
    let mut salt = [0u8; 16];
    getrandom::fill(&mut salt).map_err(|e| format!("no randomness: {e}"))?;
    let mut hash = [0u8; 32];
    pbkdf2::pbkdf2_hmac::<Sha256>(password.as_bytes(), &salt, PBKDF2_ROUNDS, &mut hash);
    Ok(PasswordHash {
        salt,
        iters: PBKDF2_ROUNDS,
        hash,
    })
}

/// Checks a password, in constant time over the hash. Slow on purpose: run it off the
/// async threads, under [`super::Runtime::unlock`].
#[must_use]
pub fn verify_password(password: &str, h: &PasswordHash) -> bool {
    let mut got = [0u8; 32];
    pbkdf2::pbkdf2_hmac::<Sha256>(password.as_bytes(), &h.salt, h.iters.max(1), &mut got);
    got.iter()
        .zip(h.hash.iter())
        .fold(0u8, |acc, (a, b)| acc | (a ^ b))
        == 0
}

/// HMAC-SHA256 over `parts`, in order.
fn sign(key: &[u8; 32], parts: &[&[u8]]) -> [u8; 32] {
    // HMAC takes a key of any length.
    let mut m = <hmac::Hmac<Sha256>>::new_from_slice(key).expect("HMAC takes any key length");
    for p in parts {
        m.update(p);
    }
    m.finalize().into_bytes().into()
}

fn mac(key: &[u8; 32], link: &ShareLink, expiry: u64) -> [u8; 32] {
    sign(
        key,
        &[
            link.id.as_bytes(),
            &[0],
            &expiry.to_be_bytes(),
            &link.pw_epoch.to_be_bytes(),
        ],
    )
}

fn preview_mac(key: &[u8; 32], site: &str, expiry: u64) -> [u8; 32] {
    sign(
        key,
        &[b"preview:", site.as_bytes(), &[0], &expiry.to_be_bytes()],
    )
}

/// `base64url(expiry ‖ mac)` for a grant good until `now + GRANT_SECS`.
fn encode(now: u64, mac: impl FnOnce(u64) -> [u8; 32]) -> String {
    let expiry = now + GRANT_SECS;
    let mut raw = expiry.to_be_bytes().to_vec();
    raw.extend_from_slice(&mac(expiry));
    B64.encode(raw)
}

/// Whether `grant` is unexpired and signed as `mac` signs its expiry.
fn verify(grant: &str, now: u64, mac: impl FnOnce(u64) -> [u8; 32]) -> bool {
    let Ok(raw) = B64.decode(grant) else {
        return false;
    };
    if raw.len() != 40 {
        return false;
    }
    let mut e = [0u8; 8];
    e.copy_from_slice(&raw[..8]);
    let expiry = u64::from_be_bytes(e);
    if expiry <= now || expiry > now + GRANT_SECS {
        return false;
    }
    let want = mac(expiry);
    raw[8..]
        .iter()
        .zip(want.iter())
        .fold(0u8, |acc, (a, b)| acc | (a ^ b))
        == 0
}

/// A grant for `link`, good until `now + GRANT_SECS`.
#[must_use]
pub fn make_grant(key: &[u8; 32], link: &ShareLink, now: u64) -> String {
    encode(now, |e| mac(key, link, e))
}

/// Whether `grant` was made for `link` (as it is now) and hasn't expired.
#[must_use]
pub fn check_grant(key: &[u8; 32], link: &ShareLink, grant: &str, now: u64) -> bool {
    verify(grant, now, |e| mac(key, link, e))
}

/// A preview grant for `site` (`<slug>` or `<slug>--v<n>`, as written in the path), good
/// until `now + GRANT_SECS`.
#[must_use]
pub fn make_preview_grant(key: &[u8; 32], site: &str, now: u64) -> String {
    encode(now, |e| preview_mac(key, site, e))
}

/// Whether `grant` was made for exactly `site` and hasn't expired.
#[must_use]
pub fn check_preview_grant(key: &[u8; 32], site: &str, grant: &str, now: u64) -> bool {
    verify(grant, now, |e| preview_mac(key, site, e))
}

/// Password tries per link.
#[derive(Debug, Default)]
pub(crate) struct Attempts {
    seen: Mutex<HashMap<String, Vec<Instant>>>,
}

impl Attempts {
    /// Counts a try on `link`; false when it has used its five for now.
    pub(crate) fn allow(&self, link: &str) -> bool {
        let mut seen = self
            .seen
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if seen.len() > 10_000 {
            seen.retain(|_, v| v.iter().any(|t| t.elapsed() < WINDOW));
        }
        let tries = seen.entry(link.to_owned()).or_default();
        tries.retain(|t| t.elapsed() < WINDOW);
        if tries.len() >= ATTEMPTS {
            return false;
        }
        tries.push(Instant::now());
        true
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn link() -> ShareLink {
        ShareLink {
            id: "abc".into(),
            token_hash: [0; 32],
            version: None,
            expires_at: None,
            password: None,
            pw_epoch: 0,
            label: String::new(),
            created_at: 0,
            revoked: false,
        }
    }

    #[test]
    fn tokens_are_random_and_hashed() {
        let (a, ha) = new_token().unwrap();
        let (b, _) = new_token().unwrap();
        assert_ne!(a, b);
        assert!(token_shape(&a));
        assert_eq!(token_hash(&a), ha);
        assert!(!token_shape("short"));
    }

    #[test]
    fn passwords_check_in_constant_time() {
        let h = hash_password("correct horse").unwrap();
        assert!(verify_password("correct horse", &h));
        assert!(!verify_password("wrong", &h));
    }

    #[test]
    fn grants_are_signed_bound_and_expire() {
        let key = [7; 32];
        let mut l = link();
        let g = make_grant(&key, &l, 1000);
        assert!(check_grant(&key, &l, &g, 1001));
        assert!(!check_grant(&key, &l, &g, 1000 + GRANT_SECS));
        assert!(!check_grant(&[8; 32], &l, &g, 1001));
        // Tampered expiry or signature.
        let mut raw = B64.decode(&g).unwrap();
        raw[7] ^= 1;
        assert!(!check_grant(&key, &l, &B64.encode(&raw), 1001));
        raw[7] ^= 1;
        raw[39] ^= 1;
        assert!(!check_grant(&key, &l, &B64.encode(&raw), 1001));
        assert!(!check_grant(&key, &l, "not base64!", 1001));
        // A new password retires every grant.
        l.pw_epoch = 1;
        assert!(!check_grant(&key, &l, &g, 1001));
    }

    #[test]
    fn preview_grants_name_one_site_and_never_pass_for_share_grants() {
        let key = [7; 32];
        let g = make_preview_grant(&key, "site", 1000);
        assert!(check_preview_grant(&key, "site", &g, 1001));
        assert!(!check_preview_grant(&key, "site--v1", &g, 1001));
        assert!(!check_preview_grant(&key, "other", &g, 1001));
        assert!(!check_preview_grant(&key, "site", &g, 1000 + GRANT_SECS));
        assert!(!check_preview_grant(&[8; 32], "site", &g, 1001));
        // Neither kind passes for the other, even where the names line up.
        let mut l = link();
        l.id = "site".into();
        let share = make_grant(&key, &l, 1000);
        assert!(!check_preview_grant(&key, "site", &share, 1001));
        assert!(!check_grant(&key, &l, &g, 1001));
        l.id = "preview:site".into();
        assert!(!check_grant(&key, &l, &g, 1001));
    }

    #[test]
    fn five_tries_per_link() {
        let a = Attempts::default();
        for _ in 0..5 {
            assert!(a.allow("x"));
        }
        assert!(!a.allow("x"));
        assert!(a.allow("y"));
    }

    #[derive(serde::Serialize, serde::Deserialize)]
    struct ArtifactsShareFixture {
        schema_version: u32,
        synthetic_only: bool,
        grant_secs: u64,
        pbkdf2: Pbkdf2Vector,
        share_token: ShareTokenVector,
        unlock_grant: UnlockGrantVector,
        preview_grant: PreviewGrantVector,
    }

    #[derive(serde::Serialize, serde::Deserialize)]
    struct Pbkdf2Vector {
        password: String,
        wrong_password: String,
        production_rounds: u32,
        password_hash: PasswordHash,
    }

    #[derive(serde::Serialize, serde::Deserialize)]
    struct ShareTokenVector {
        raw_hex: String,
        b64url: String,
        sha256_hex: String,
    }

    #[derive(serde::Serialize, serde::Deserialize)]
    struct UnlockGrantVector {
        grant_key_hex: String,
        link: ShareLink,
        now: u64,
        expiry: u64,
        mac_input_hex: String,
        mac_hex: String,
        grant_b64url: String,
        valid_at: u64,
        expired_at: u64,
        too_early_at: u64,
        wrong_pw_epoch: u32,
    }

    #[derive(serde::Serialize, serde::Deserialize)]
    struct PreviewGrantVector {
        grant_key_hex: String,
        site: String,
        other_site: String,
        now: u64,
        expiry: u64,
        mac_input_hex: String,
        mac_hex: String,
        grant_b64url: String,
        valid_at: u64,
        expired_at: u64,
    }

    fn artifacts_share_fixture_path() -> std::path::PathBuf {
        std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../testdata/go-parity/artifacts_share.json")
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
        assert!(s.len().is_multiple_of(2));
        (0..s.len())
            .step_by(2)
            .map(|i| u8::from_str_radix(&s[i..i + 2], 16).unwrap())
            .collect()
    }

    #[test]
    #[ignore = "run explicitly to regenerate testdata/go-parity/artifacts_share.json"]
    fn generate_artifacts_share_golden_vector() {
        const PROD_ROUNDS: u32 = 600_000;
        let password = "mixtape-artifact-share-pass-01".to_owned();
        let wrong_password = "mixtape-artifact-share-wrong-99".to_owned();
        let salt: [u8; 16] = [
            0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d,
            0x1e, 0x1f,
        ];
        let mut hash = [0u8; 32];
        pbkdf2::pbkdf2_hmac::<Sha256>(password.as_bytes(), &salt, PROD_ROUNDS, &mut hash);
        let password_hash = PasswordHash {
            salt,
            iters: PROD_ROUNDS,
            hash,
        };
        assert!(verify_password(&password, &password_hash));

        let token_raw: [u8; 32] = std::array::from_fn(|i| 0x20 + u8::try_from(i).unwrap());
        let token_b64url = B64.encode(token_raw);
        assert!(token_shape(&token_b64url));
        let token_digest = token_hash(&token_b64url);

        let grant_key = [0x41u8; 32];
        let now = 1_700_000_000u64;
        let expiry = now + GRANT_SECS;
        let link = ShareLink {
            id: "syntheticLink01".to_owned(),
            token_hash: token_digest,
            version: None,
            expires_at: Some(now + 7 * 86_400),
            password: Some(password_hash.clone()),
            pw_epoch: 2,
            label: "Synthetic test share".to_owned(),
            created_at: now - 60,
            revoked: false,
        };
        let mut unlock_input = Vec::new();
        unlock_input.extend_from_slice(link.id.as_bytes());
        unlock_input.push(0);
        unlock_input.extend_from_slice(&expiry.to_be_bytes());
        unlock_input.extend_from_slice(&link.pw_epoch.to_be_bytes());
        let unlock_mac = mac(&grant_key, &link, expiry);
        let unlock_grant = make_grant(&grant_key, &link, now);

        let site = "demo-report--v1".to_owned();
        let mut preview_input = Vec::new();
        preview_input.extend_from_slice(b"preview:");
        preview_input.extend_from_slice(site.as_bytes());
        preview_input.push(0);
        preview_input.extend_from_slice(&expiry.to_be_bytes());
        let p_mac = preview_mac(&grant_key, &site, expiry);
        let preview_grant = make_preview_grant(&grant_key, &site, now);

        let fixture = ArtifactsShareFixture {
            schema_version: 1,
            synthetic_only: true,
            grant_secs: GRANT_SECS,
            pbkdf2: Pbkdf2Vector {
                password,
                wrong_password,
                production_rounds: PROD_ROUNDS,
                password_hash,
            },
            share_token: ShareTokenVector {
                raw_hex: to_hex(&token_raw),
                b64url: token_b64url,
                sha256_hex: to_hex(&token_digest),
            },
            unlock_grant: UnlockGrantVector {
                grant_key_hex: to_hex(&grant_key),
                link,
                now,
                expiry,
                mac_input_hex: to_hex(&unlock_input),
                mac_hex: to_hex(&unlock_mac),
                grant_b64url: unlock_grant,
                valid_at: now + 1,
                expired_at: expiry,
                too_early_at: now - 1,
                wrong_pw_epoch: 3,
            },
            preview_grant: PreviewGrantVector {
                grant_key_hex: to_hex(&grant_key),
                site,
                other_site: "demo-report".to_owned(),
                now,
                expiry,
                mac_input_hex: to_hex(&preview_input),
                mac_hex: to_hex(&p_mac),
                grant_b64url: preview_grant,
                valid_at: now + 1,
                expired_at: expiry,
            },
        };

        let path = artifacts_share_fixture_path();
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        let mut json = serde_json::to_string_pretty(&fixture).unwrap();
        json.push('\n');
        std::fs::write(&path, json).unwrap();
    }

    #[test]
    #[allow(clippy::too_many_lines)]
    fn committed_artifacts_share_golden_vectors_verify() {
        let raw = std::fs::read_to_string(artifacts_share_fixture_path())
            .expect("read testdata/go-parity/artifacts_share.json");
        let f: ArtifactsShareFixture =
            serde_json::from_str(&raw).expect("parse artifacts_share.json");
        assert_eq!(f.schema_version, 1);
        assert!(f.synthetic_only);
        assert_eq!(f.grant_secs, GRANT_SECS);
        assert_eq!(f.pbkdf2.production_rounds, 600_000);
        assert_eq!(f.pbkdf2.password_hash.iters, 600_000);

        // 1. PBKDF2-HMAC-SHA256 at 600,000 rounds.
        assert!(verify_password(&f.pbkdf2.password, &f.pbkdf2.password_hash));
        assert!(!verify_password(
            &f.pbkdf2.wrong_password,
            &f.pbkdf2.password_hash
        ));

        // 2. Share token shape & SHA-256 digest.
        assert!(token_shape(&f.share_token.b64url));
        assert_eq!(
            to_hex(&token_hash(&f.share_token.b64url)),
            f.share_token.sha256_hex
        );

        // 3. Unlock grant HMAC-SHA256.
        let key: [u8; 32] = from_hex(&f.unlock_grant.grant_key_hex)
            .try_into()
            .expect("32-byte key");
        assert_eq!(
            make_grant(&key, &f.unlock_grant.link, f.unlock_grant.now),
            f.unlock_grant.grant_b64url
        );
        assert_eq!(
            to_hex(&mac(&key, &f.unlock_grant.link, f.unlock_grant.expiry)),
            f.unlock_grant.mac_hex
        );
        assert!(check_grant(
            &key,
            &f.unlock_grant.link,
            &f.unlock_grant.grant_b64url,
            f.unlock_grant.valid_at
        ));
        assert!(!check_grant(
            &key,
            &f.unlock_grant.link,
            &f.unlock_grant.grant_b64url,
            f.unlock_grant.expired_at
        ));
        assert!(!check_grant(
            &key,
            &f.unlock_grant.link,
            &f.unlock_grant.grant_b64url,
            f.unlock_grant.too_early_at
        ));
        let mut rotated = f.unlock_grant.link.clone();
        rotated.pw_epoch = f.unlock_grant.wrong_pw_epoch;
        assert!(!check_grant(
            &key,
            &rotated,
            &f.unlock_grant.grant_b64url,
            f.unlock_grant.valid_at
        ));

        // 4. Preview grant HMAC-SHA256 & domain separation from unlock grants.
        let pkey: [u8; 32] = from_hex(&f.preview_grant.grant_key_hex)
            .try_into()
            .expect("32-byte key");
        assert_eq!(
            make_preview_grant(&pkey, &f.preview_grant.site, f.preview_grant.now),
            f.preview_grant.grant_b64url
        );
        assert_eq!(
            to_hex(&preview_mac(
                &pkey,
                &f.preview_grant.site,
                f.preview_grant.expiry
            )),
            f.preview_grant.mac_hex
        );
        assert!(check_preview_grant(
            &pkey,
            &f.preview_grant.site,
            &f.preview_grant.grant_b64url,
            f.preview_grant.valid_at
        ));
        assert!(!check_preview_grant(
            &pkey,
            &f.preview_grant.other_site,
            &f.preview_grant.grant_b64url,
            f.preview_grant.valid_at
        ));
        assert!(!check_preview_grant(
            &pkey,
            &f.preview_grant.site,
            &f.preview_grant.grant_b64url,
            f.preview_grant.expired_at
        ));
        // Cross-domain check: preview grant never passes as a share unlock grant and vice versa.
        assert!(!check_preview_grant(
            &pkey,
            &f.unlock_grant.link.id,
            &f.unlock_grant.grant_b64url,
            f.unlock_grant.valid_at
        ));
        let mut fake_link = f.unlock_grant.link.clone();
        fake_link.id = format!("preview:{}", f.preview_grant.site);
        assert!(!check_grant(
            &pkey,
            &fake_link,
            &f.preview_grant.grant_b64url,
            f.preview_grant.valid_at
        ));
    }
}
