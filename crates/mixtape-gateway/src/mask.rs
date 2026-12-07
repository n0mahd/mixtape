//! Bounded response secret-masking for the MCP gateway.
//!
//! Whenever the gateway injects a secret into a remote request or a hub-run child's
//! environment, an upstream server (especially in an error payload or echoed header) could
//! accidentally repeat that secret back to the agent. This module scrubs exact matches —
//! plus base64 and percent-encoded variants — from response headers, JSON values, and text
//! bodies up to [`MAX_MASK_BYTES`] before returning anything to the caller.

use axum::http::{HeaderMap, HeaderValue};
use base64::Engine as _;
use mixtape_keystore::Secret;
use serde_json::Value;

/// Replacement text written wherever a secret matched.
pub const REDACTED: &str = "[REDACTED]";

/// Largest response body buffered for byte-level masking (1 MiB).
pub const MAX_MASK_BYTES: usize = 1024 * 1024;

/// Shortest secret length eligible for response masking, so short non-secret strings
/// like `"1"` or `"ok"` never corrupt ordinary responses.
const MIN_SECRET_LEN: usize = 8;

/// Pre-computed byte needles derived from one or more injected secrets, zeroed on drop.
pub struct MaskSet {
    needles: Vec<zeroize::Zeroizing<Vec<u8>>>,
}

impl std::fmt::Debug for MaskSet {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "MaskSet({} needles)", self.needles.len())
    }
}

impl MaskSet {
    /// Builds a mask set from `secrets`. Values shorter than [`MIN_SECRET_LEN`] are ignored.
    #[must_use]
    pub fn from_secrets(secrets: &[Secret<String>]) -> Self {
        let mut needles = Vec::new();
        for s in secrets {
            // The single audited `.expose()` in mask.rs: derives byte needles for scrubbing.
            let raw = s.expose();
            if raw.len() < MIN_SECRET_LEN {
                continue;
            }
            push_unique(&mut needles, raw.as_bytes().to_vec());
            let b64 = base64::engine::general_purpose::STANDARD.encode(raw.as_bytes());
            push_unique(&mut needles, b64.into_bytes());
            let b64_url = base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(raw.as_bytes());
            push_unique(&mut needles, b64_url.into_bytes());
            let pct = percent_encode(raw.as_bytes());
            if pct.as_bytes() != raw.as_bytes() {
                push_unique(&mut needles, pct.into_bytes());
            }
        }
        // Longest first so longer encodings are scrubbed before shorter substrings.
        needles.sort_by_key(|a| std::cmp::Reverse(a.len()));
        Self { needles }
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.needles.is_empty()
    }

    /// Replaces every matching needle in `input` with [`REDACTED`].
    #[must_use]
    pub fn scrub_bytes(&self, input: &[u8]) -> Vec<u8> {
        if self.needles.is_empty() || input.is_empty() {
            return input.to_vec();
        }
        let mut current = input.to_vec();
        for needle in &self.needles {
            let n = needle.as_slice();
            if n.len() > current.len() {
                continue;
            }
            if !contains_subslice(&current, n) {
                continue;
            }
            let mut next = Vec::with_capacity(current.len());
            let mut i = 0;
            while i < current.len() {
                if i + n.len() <= current.len() && &current[i..i + n.len()] == n {
                    next.extend_from_slice(REDACTED.as_bytes());
                    i += n.len();
                } else {
                    next.push(current[i]);
                    i += 1;
                }
            }
            current = next;
        }
        current
    }

    /// Replaces every matching needle in `text`.
    #[must_use]
    pub fn scrub_str(&self, text: &str) -> String {
        if self.needles.is_empty() || text.is_empty() {
            return text.to_owned();
        }
        String::from_utf8_lossy(&self.scrub_bytes(text.as_bytes())).into_owned()
    }

    /// Scrubs all string values recursively inside a JSON value.
    pub fn scrub_json(&self, value: &mut Value) {
        if self.needles.is_empty() {
            return;
        }
        match value {
            Value::String(s) => {
                let cleaned = self.scrub_str(s);
                if cleaned != *s {
                    *s = cleaned;
                }
            }
            Value::Array(items) => {
                for item in items {
                    self.scrub_json(item);
                }
            }
            Value::Object(map) => {
                for v in map.values_mut() {
                    self.scrub_json(v);
                }
            }
            Value::Null | Value::Bool(_) | Value::Number(_) => {}
        }
    }

    /// Scrubs header values in place before returning them to the caller.
    pub fn scrub_headers(&self, headers: &mut HeaderMap) {
        if self.needles.is_empty() {
            return;
        }
        let keys: Vec<_> = headers.keys().cloned().collect();
        for key in keys {
            if let Some(val) = headers.get(&key)
                && let Ok(text) = val.to_str()
            {
                let scrubbed = self.scrub_str(text);
                if scrubbed != text
                    && let Ok(hv) = HeaderValue::from_str(&scrubbed)
                {
                    headers.insert(key, hv);
                }
            }
        }
    }
}

fn push_unique(list: &mut Vec<zeroize::Zeroizing<Vec<u8>>>, candidate: Vec<u8>) {
    if candidate.len() >= MIN_SECRET_LEN
        && !list
            .iter()
            .any(|existing| existing.as_slice() == candidate.as_slice())
    {
        list.push(zeroize::Zeroizing::new(candidate));
    }
}

fn contains_subslice(haystack: &[u8], needle: &[u8]) -> bool {
    haystack.windows(needle.len()).any(|w| w == needle)
}

fn percent_encode(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len());
    for &b in bytes {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(char::from(b));
        } else {
            use std::fmt::Write as _;
            let _ = write!(out, "%{b:02X}");
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn scrubs_raw_base64_and_percent_encoded_secrets() {
        let secret = Secret::new("sk_live_demo_secret+123/456".to_owned());
        let mask = MaskSet::from_secrets(&[secret]);
        let b64 = base64::engine::general_purpose::STANDARD.encode("sk_live_demo_secret+123/456");
        let pct = "sk_live_demo_secret%2B123%2F456";
        let payload = format!("err: sk_live_demo_secret+123/456 | b64={b64} | url={pct}");
        let scrubbed = mask.scrub_str(&payload);
        assert!(!scrubbed.contains("sk_live_demo_secret"));
        assert!(!scrubbed.contains(&b64));
        assert!(!scrubbed.contains(pct));
        assert_eq!(scrubbed.matches(REDACTED).count(), 3);
    }

    #[test]
    fn ignores_short_values_and_scrubs_json_and_headers() {
        let short = Secret::new("1234567".to_owned());
        let long = Secret::new("tok_super_secret_98765".to_owned());
        let mask = MaskSet::from_secrets(&[short, long]);

        let mut v = serde_json::json!({
            "error": { "message": "bad key tok_super_secret_98765 (code 1234567)" },
            "nested": ["ok", "tok_super_secret_98765"]
        });
        mask.scrub_json(&mut v);
        let s = v.to_string();
        assert!(!s.contains("tok_super_secret_98765"));
        assert!(s.contains("1234567"));
        assert_eq!(s.matches(REDACTED).count(), 2);

        let mut h = HeaderMap::new();
        h.insert(
            "mcp-session-id",
            HeaderValue::from_static("sess-tok_super_secret_98765"),
        );
        mask.scrub_headers(&mut h);
        assert_eq!(h["mcp-session-id"], "sess-[REDACTED]");
    }
}
