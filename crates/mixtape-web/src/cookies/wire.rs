//! What mixtaped and the hub say on `POST /api/cookies/sync` (protocol
//! [`mixtape_core::cookies::PROTOCOL`]). The client (`mixtape-client/src/cookies/wire.rs`)
//! speaks the same JSON.
//!
//! Request, from a machine with its client token (`Authorization: Bearer`):
//!
//! ```json
//! { "protocol": 1,
//!   "consent": { "source": true, "sink": false },
//!   "browsers": ["chrome", "firefox"],
//!   "since": 41,
//!   "seen": [{ "domain": "github.com", "cookies": 12 }],
//!   "cookies": [{ "domain": "github.com", "name": "user_session", "path": "/",
//!                 "host_only": true, "secure": true, "http_only": true,
//!                 "same_site": "lax", "expires": 1767225600, "bound_hint": false,
//!                 "value": "…" }],
//!   "sink": { "browser": "chrome", "open": true, "injected_at": 1765000000 } }
//! ```
//!
//! - `consent` is the machine's own local consent; the hub's role is the other key.
//! - `seen` lists every domain the source read (counts only, never names or values), so
//!   the owner can choose what to keep. `cookies` carries values only for cookies the
//!   policy keeps (the source filters first; the hub filters again and drops the rest).
//!   Absent `cookies` means "no push this time"; a domain this source pushed before that
//!   is in neither `cookies` nor a non-empty `seen` is gone from its browser and is
//!   removed.
//! - `since` is the `generation` of the last answer the machine applied as a sink (0:
//!   never).
//!
//! Answer (never compressed, `Cache-Control: no-store`):
//!
//! ```json
//! { "protocol": 1, "enabled": true, "role": "both", "browser": "chrome",
//!   "policy": { …PolicyAnswer… },
//!   "accepted": 12, "dropped": 1,
//!   "generation": 42, "full": false,
//!   "domains": ["github.com"],
//!   "cookies": [ …same shape as the request's… ],
//!   "delete": [{ "cookie": { "domain": "a.com", "name": "x", "path": "/" } },
//!              { "domain": "b.com" }, "all"] }
//! ```
//!
//! A sink applies it in order: with `full`, it first removes every cookie it injected;
//! then each `delete`; then, for each domain in `domains`, it replaces the cookies it
//! injected there with that domain's `cookies` (none left means remove them all). It sends
//! `generation` as its next `since`. `enabled: false` always comes with `delete: ["all"]`.

use mixtape_core::cookies::{
    Browser, Consent, CookieMeta, PolicyAnswer, Role, SeenDomain, SinkStatus, SourceStatus,
    Tombstone,
};
use mixtape_keystore::Secret;
use serde::{Deserialize, Deserializer, Serialize, Serializer};
use zeroize::Zeroizing;

/// Reads a value straight into a `Secret`: serde's `String` is moved in, not copied.
fn secret<'de, D: Deserializer<'de>>(d: D) -> Result<Secret<String>, D::Error> {
    String::deserialize(d).map(Secret::new)
}

/// One cookie a source sends.
#[derive(Deserialize)]
#[allow(missing_debug_implementations, reason = "holds a cookie value")]
pub(crate) struct InCookie {
    #[serde(flatten)]
    pub meta: CookieMeta,
    #[serde(deserialize_with = "secret")]
    pub value: Secret<String>,
}

/// A machine's sync request.
#[derive(Deserialize)]
#[allow(missing_debug_implementations, reason = "holds cookie values")]
pub(crate) struct SyncRequest {
    pub protocol: u32,
    #[serde(default)]
    pub consent: Consent,
    /// Browsers with a profile on the machine, by slug; ones this hub doesn't know are
    /// left out.
    #[serde(default)]
    pub browsers: Vec<String>,
    #[serde(default)]
    pub since: u64,
    #[serde(default)]
    pub seen: Vec<SeenDomain>,
    #[serde(default)]
    pub cookies: Option<Vec<InCookie>>,
    /// True for a single-site push (such as the Safari Web Extension): merges `seen` and
    /// `cookies` for the pushed domain without removing other domains this source sent before.
    #[serde(default)]
    pub partial: bool,
    #[serde(default)]
    pub sink: Option<SinkStatus>,
    #[serde(default)]
    pub source: Option<SourceStatus>,
}

impl SyncRequest {
    pub(crate) fn browsers(&self) -> Vec<Browser> {
        let mut out: Vec<Browser> = self
            .browsers
            .iter()
            .filter_map(|b| Browser::from_slug(b))
            .collect();
        out.sort();
        out.dedup();
        out
    }
}

/// One cookie on its way to a sink.
#[allow(missing_debug_implementations, reason = "holds a cookie value")]
pub(crate) struct OutCookie {
    pub meta: CookieMeta,
    pub value: Secret<String>,
}

impl Serialize for OutCookie {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        #[derive(Serialize)]
        struct Shape<'a> {
            #[serde(flatten)]
            meta: &'a CookieMeta,
            value: &'a str,
        }
        // The one place a value leaves the hub: into a sink's answer.
        Shape {
            meta: &self.meta,
            value: self.value.expose(),
        }
        .serialize(s)
    }
}

/// The hub's answer to a sync.
#[derive(Serialize)]
#[allow(missing_debug_implementations, reason = "holds cookie values")]
pub(crate) struct SyncAnswer {
    pub protocol: u32,
    pub enabled: bool,
    pub role: Role,
    pub browser: Option<Browser>,
    pub policy: PolicyAnswer,
    pub accepted: usize,
    pub dropped: usize,
    pub generation: u64,
    pub full: bool,
    pub domains: Vec<String>,
    pub cookies: Vec<OutCookie>,
    pub delete: Vec<Tombstone>,
}

impl SyncAnswer {
    /// The answer as JSON in memory that is zeroed when dropped, sized once so it isn't
    /// copied while it grows.
    pub(crate) fn to_json(&self) -> Option<Zeroizing<Vec<u8>>> {
        let values: usize = self
            .cookies
            .iter()
            .map(|c| crate::cookies::seal::value_len(&c.value))
            .sum();
        // Escaping can at most sextuple a value (`\u00XX`); metadata is a few hundred bytes.
        let guess = 4096 + values * 6 + self.cookies.len() * 512 + self.domains.len() * 300;
        let mut out = Zeroizing::new(Vec::with_capacity(guess));
        serde_json::to_writer(&mut *out, self).ok()?;
        Some(out)
    }
}

/// An answer body that zeroes itself once sent.
pub(crate) struct Wiped(pub Zeroizing<Vec<u8>>);

impl AsRef<[u8]> for Wiped {
    fn as_ref(&self) -> &[u8] {
        self.0.as_slice()
    }
}

impl std::fmt::Debug for Wiped {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Wiped(..)")
    }
}
