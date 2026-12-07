//! What mixtaped says to the hub on `POST /api/cookies/sync`, and what it answers: the
//! same JSON as the hub's `mixtape-web/src/cookies/wire.rs` (its comment is the
//! protocol's description). A request with values is written into memory that is zeroed
//! when dropped; an answer's values are read straight into `Secret`s.

use mixtape_core::cookies::{
    Browser, Consent, CookieMeta, PolicyAnswer, Role, SeenDomain, SinkStatus, SourceStatus,
    Tombstone,
};
use mixtape_keystore::Secret;
use serde::{Deserialize, Deserializer, Serialize, Serializer};
use zeroize::Zeroizing;

use super::Cookie;

impl Serialize for Cookie {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        #[derive(Serialize)]
        struct Shape<'a> {
            #[serde(flatten)]
            meta: &'a CookieMeta,
            value: &'a str,
        }
        // The one place a value leaves this machine for the hub: a source's push.
        Shape {
            meta: &self.meta,
            value: self.value.expose(),
        }
        .serialize(s)
    }
}

/// A machine's sync request.
#[derive(Serialize)]
#[allow(missing_debug_implementations, reason = "holds cookie values")]
pub struct SyncRequest<'a> {
    pub protocol: u32,
    pub consent: Consent,
    pub browsers: Vec<String>,
    pub since: u64,
    pub seen: Vec<SeenDomain>,
    /// None: no push this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cookies: Option<&'a [Cookie]>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub sink: Option<SinkStatus>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub source: Option<SourceStatus>,
}

impl SyncRequest<'_> {
    /// The request as JSON in memory that is zeroed when dropped, sized once so it isn't
    /// copied while it grows.
    #[must_use]
    pub fn to_json(&self) -> Option<Zeroizing<Vec<u8>>> {
        let values: usize = self.cookies.unwrap_or_default().iter().map(|c| c.len).sum();
        let n = self.cookies.map_or(0, <[Cookie]>::len);
        let guess = 4096 + values * 6 + n * 512 + self.seen.len() * 300;
        let mut out = Zeroizing::new(Vec::with_capacity(guess));
        serde_json::to_writer(&mut *out, self).ok()?;
        Some(out)
    }
}

/// A value read straight into a `Secret`, with its length (for validation without
/// looking at it again).
#[allow(missing_debug_implementations, reason = "holds a cookie value")]
pub struct Held {
    pub value: Secret<String>,
    pub len: usize,
}

impl<'de> Deserialize<'de> for Held {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        // serde's `String` is moved in, not copied.
        String::deserialize(d).map(|s| Self {
            len: s.len(),
            value: Secret::new(s),
        })
    }
}

/// One cookie on its way to this sink.
#[derive(Deserialize)]
#[allow(missing_debug_implementations, reason = "holds a cookie value")]
pub struct InCookie {
    #[serde(flatten)]
    pub meta: CookieMeta,
    pub value: Held,
}

/// The hub's answer to a sync.
#[derive(Deserialize)]
#[allow(missing_debug_implementations, reason = "holds cookie values")]
pub struct SyncAnswer {
    pub protocol: u32,
    pub enabled: bool,
    pub role: Role,
    #[serde(default)]
    pub browser: Option<Browser>,
    pub policy: PolicyAnswer,
    #[serde(default)]
    pub accepted: usize,
    #[serde(default)]
    pub dropped: usize,
    #[serde(default)]
    pub generation: u64,
    #[serde(default)]
    pub full: bool,
    #[serde(default)]
    pub domains: Vec<String>,
    #[serde(default)]
    pub cookies: Vec<InCookie>,
    #[serde(default)]
    pub delete: Vec<Tombstone>,
}

impl SyncAnswer {
    /// Reads an answer from its JSON.
    ///
    /// # Errors
    /// It isn't an answer.
    pub fn from_json(body: &[u8]) -> Result<Self, String> {
        serde_json::from_slice(body).map_err(|e| {
            // serde's message names a position, never the text it read.
            format!(
                "the hub's cookie answer isn't valid (line {}, column {})",
                e.line(),
                e.column()
            )
        })
    }
}
