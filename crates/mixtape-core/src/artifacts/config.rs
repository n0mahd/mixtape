//! A site's config: `mixtape-artifact.json` (or Spacefast's `sf.jsonc`) at the root of an
//! upload. Clean URLs, an SPA fallback, redirects, a closed set of response headers, a
//! directory listing and page meta. Unknown keys and bad entries become warnings, never
//! errors: a site with an odd config still publishes.
//!
//! Parsing JSON needs `serde_json`, which the core doesn't take: callers parse the text
//! (after [`strip_jsonc`]) into [`RawConfig`] and call [`SiteConfig::from_raw`].

use std::collections::BTreeMap;

use serde::de::IgnoredAny;
use serde::{Deserialize, Serialize};

use super::FilePath;

/// The few response headers a site may set. Anything that changes security (CSP, frame
/// options, cookies, CORS credentials) is the hub's alone.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum AllowedHeader {
    CacheControl,
    ContentLanguage,
    Link,
    XRobotsTag,
    AccessControlAllowOrigin,
}

impl AllowedHeader {
    /// The header named, case-insensitively, if it is one of these.
    #[must_use]
    pub fn parse(name: &str) -> Option<Self> {
        match name.to_ascii_lowercase().as_str() {
            "cache-control" => Some(Self::CacheControl),
            "content-language" => Some(Self::ContentLanguage),
            "link" => Some(Self::Link),
            "x-robots-tag" => Some(Self::XRobotsTag),
            "access-control-allow-origin" => Some(Self::AccessControlAllowOrigin),
            _ => None,
        }
    }

    #[must_use]
    pub fn name(self) -> &'static str {
        match self {
            Self::CacheControl => "cache-control",
            Self::ContentLanguage => "content-language",
            Self::Link => "link",
            Self::XRobotsTag => "x-robots-tag",
            Self::AccessControlAllowOrigin => "access-control-allow-origin",
        }
    }
}

/// A path pattern: exact (`/about`), with named segments (`/blog/:slug`), or ending in a
/// splat (`/docs/*`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(transparent)]
pub struct Pattern(String);

/// What a [`Pattern`] captured: named segments, and the splat's rest.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Captures {
    pub params: BTreeMap<String, String>,
    pub splat: Option<String>,
}

impl Captures {
    /// `dest` with `:name` and `*` (or `:splat`) filled in.
    #[must_use]
    pub fn apply(&self, dest: &str) -> String {
        let mut out = String::new();
        for (i, seg) in dest.split('/').enumerate() {
            if i > 0 {
                out.push('/');
            }
            if seg == "*" || seg == ":splat" {
                out.push_str(self.splat.as_deref().unwrap_or(""));
            } else if let Some(name) = seg.strip_prefix(':') {
                out.push_str(self.params.get(name).map_or(seg, String::as_str));
            } else {
                out.push_str(seg);
            }
        }
        out
    }
}

impl Pattern {
    /// # Errors
    /// Not an absolute path, or a `*` anywhere but at the end.
    pub fn new(s: &str) -> Result<Self, String> {
        if !s.starts_with('/') || s.len() > 512 || s.chars().any(char::is_control) {
            return Err(format!("{s}: a pattern is a path starting with /"));
        }
        if s.find('*').is_some_and(|i| i != s.len() - 1) {
            return Err(format!("{s}: * may only end a pattern"));
        }
        Ok(Self(s.to_owned()))
    }

    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }

    /// What `path` captured, when it matches.
    #[must_use]
    pub fn matches(&self, path: &str) -> Option<Captures> {
        let mut caps = Captures::default();
        let pat: Vec<&str> = self.0.split('/').collect();
        let got: Vec<&str> = path.split('/').collect();
        for (i, p) in pat.iter().enumerate() {
            if *p == "*" && i == pat.len() - 1 {
                caps.splat = Some(got.get(i..).map_or_else(String::new, |r| r.join("/")));
                return Some(caps);
            }
            let g = got.get(i)?;
            if let Some(name) = p.strip_prefix(':') {
                if g.is_empty() {
                    return None;
                }
                caps.params.insert(name.to_owned(), (*g).to_owned());
            } else if p != g {
                return None;
            }
        }
        (got.len() == pat.len()).then_some(caps)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Redirect {
    pub from: Pattern,
    pub to: String,
    pub status: u16,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HeaderRule {
    pub source: Pattern,
    pub headers: Vec<(AllowedHeader, String)>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Meta {
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub favicon: Option<FilePath>,
}

/// A site's config, checked.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SiteConfig {
    /// `/about` serves `about.html`, and `/about.html` redirects to `/about`.
    #[serde(default = "yes")]
    pub clean_urls: bool,
    /// The file a navigation gets when nothing else matched (a single-page app).
    #[serde(default)]
    pub fallback: Option<FilePath>,
    #[serde(default)]
    pub redirects: Vec<Redirect>,
    #[serde(default)]
    pub headers: Vec<HeaderRule>,
    /// A folder without an index lists its files.
    #[serde(default)]
    pub listing: bool,
    #[serde(default)]
    pub meta: Meta,
}

fn yes() -> bool {
    true
}

impl Default for SiteConfig {
    fn default() -> Self {
        Self {
            clean_urls: true,
            fallback: None,
            redirects: Vec::new(),
            headers: Vec::new(),
            listing: false,
            meta: Meta::default(),
        }
    }
}

/// The config as written, Mixtape's names and Spacefast's both.
#[derive(Debug, Default, Deserialize)]
#[serde(default)]
pub struct RawConfig {
    #[serde(alias = "cleanUrls", alias = "clean-urls")]
    pub clean_urls: Option<bool>,
    #[serde(alias = "spa", alias = "spaFallback", alias = "notFoundFallback")]
    pub fallback: Option<RawFallback>,
    pub redirects: Option<Vec<RawRedirect>>,
    pub headers: Option<Vec<RawHeaderRule>>,
    #[serde(alias = "directoryListing", alias = "directory_listing")]
    pub listing: Option<bool>,
    pub meta: Option<RawMeta>,
    #[serde(alias = "$schema")]
    pub schema: Option<IgnoredAny>,
    #[serde(flatten)]
    #[allow(clippy::zero_sized_map_values)]
    pub unknown: BTreeMap<String, IgnoredAny>,
}

/// `"fallback": "index.html"`, or Spacefast's `"spa": true`.
#[derive(Debug, Deserialize)]
#[serde(untagged)]
pub enum RawFallback {
    Flag(bool),
    Path(String),
}

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
pub struct RawRedirect {
    #[serde(alias = "source")]
    pub from: String,
    #[serde(alias = "destination")]
    pub to: String,
    #[serde(alias = "statusCode", alias = "type")]
    pub status: Option<u16>,
    pub permanent: Option<bool>,
}

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
pub struct RawHeaderRule {
    #[serde(alias = "path")]
    pub source: String,
    pub headers: RawHeaders,
}

/// `[{ "key": …, "value": … }]` or `{ "Cache-Control": … }`.
#[derive(Debug, Deserialize)]
#[serde(untagged)]
pub enum RawHeaders {
    List(Vec<RawHeader>),
    Map(BTreeMap<String, String>),
}

impl Default for RawHeaders {
    fn default() -> Self {
        Self::List(Vec::new())
    }
}

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
pub struct RawHeader {
    #[serde(alias = "name")]
    pub key: String,
    pub value: String,
}

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
pub struct RawMeta {
    pub title: Option<String>,
    pub description: Option<String>,
    pub favicon: Option<String>,
}

/// A header value a site may set: visible ASCII and spaces, at most 1024 bytes.
#[must_use]
pub fn header_value_ok(v: &str) -> bool {
    !v.is_empty() && v.len() <= 1024 && v.bytes().all(|b| b == b' ' || b.is_ascii_graphic())
}

fn clip(s: &str, chars: usize) -> String {
    s.chars().take(chars).collect()
}

impl SiteConfig {
    /// Checks a raw config, keeping every entry that passes and saying why each other
    /// one was dropped.
    #[must_use]
    pub fn from_raw(raw: RawConfig) -> (Self, Vec<String>) {
        let mut warn = Vec::new();
        let mut cfg = Self::default();
        for key in raw.unknown.keys() {
            warn.push(format!("Unknown config key {key} was ignored."));
        }
        if let Some(c) = raw.clean_urls {
            cfg.clean_urls = c;
        }
        cfg.fallback = match raw.fallback {
            None | Some(RawFallback::Flag(false)) => None,
            Some(RawFallback::Flag(true)) => FilePath::new("index.html").ok(),
            Some(RawFallback::Path(p)) => match FilePath::new(p.trim_start_matches('/')) {
                Ok(p) => Some(p),
                Err(e) => {
                    warn.push(format!("fallback ignored: {e}"));
                    None
                }
            },
        };
        for r in raw.redirects.unwrap_or_default().into_iter().take(200) {
            let status = r.status.unwrap_or(if r.permanent.unwrap_or(false) {
                308
            } else {
                307
            });
            if ![301, 302, 303, 307, 308].contains(&status) {
                warn.push(format!(
                    "Redirect from {} ignored: status {status}.",
                    r.from
                ));
                continue;
            }
            let to_ok = (r.to.starts_with('/') && !r.to.starts_with("//"))
                || r.to.starts_with("https://")
                || r.to.starts_with("http://");
            if !to_ok || r.to.len() > 1024 || !r.to.bytes().all(|b| b.is_ascii_graphic()) {
                warn.push(format!(
                    "Redirect from {} ignored: bad destination.",
                    r.from
                ));
                continue;
            }
            match Pattern::new(&r.from) {
                Ok(from) => cfg.redirects.push(Redirect {
                    from,
                    to: r.to,
                    status,
                }),
                Err(e) => warn.push(format!("Redirect ignored: {e}.")),
            }
        }
        for h in raw.headers.unwrap_or_default().into_iter().take(100) {
            let source = match Pattern::new(&h.source) {
                Ok(p) => p,
                Err(e) => {
                    warn.push(format!("Headers ignored: {e}."));
                    continue;
                }
            };
            let pairs: Vec<(String, String)> = match h.headers {
                RawHeaders::List(l) => l.into_iter().map(|x| (x.key, x.value)).collect(),
                RawHeaders::Map(m) => m.into_iter().collect(),
            };
            let mut headers = Vec::new();
            for (k, v) in pairs {
                match AllowedHeader::parse(&k) {
                    None => warn.push(format!("Header {k} isn't one a site may set.")),
                    Some(_) if !header_value_ok(&v) => {
                        warn.push(format!("Header {k} ignored: its value isn't plain text."));
                    }
                    Some(a) => headers.push((a, v)),
                }
            }
            if !headers.is_empty() {
                cfg.headers.push(HeaderRule { source, headers });
            }
        }
        cfg.listing = raw.listing.unwrap_or(false);
        if let Some(m) = raw.meta {
            cfg.meta.title = clip(m.title.as_deref().unwrap_or(""), 120);
            cfg.meta.description = clip(m.description.as_deref().unwrap_or(""), 500);
            cfg.meta.favicon = m.favicon.and_then(|f| {
                FilePath::new(f.trim_start_matches('/'))
                    .map_err(|e| warn.push(format!("favicon ignored: {e}")))
                    .ok()
            });
        }
        (cfg, warn)
    }

    /// The extra headers for a request path, last rule winning per header.
    #[must_use]
    pub fn headers_for(&self, path: &str) -> Vec<(AllowedHeader, String)> {
        let mut out: BTreeMap<AllowedHeader, String> = BTreeMap::new();
        for rule in &self.headers {
            if rule.source.matches(path).is_some() {
                for (h, v) in &rule.headers {
                    out.insert(*h, v.clone());
                }
            }
        }
        out.into_iter().collect()
    }
}

/// JSONC to JSON: drops `//` and `/* */` comments and trailing commas outside strings.
#[must_use]
pub fn strip_jsonc(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut chars = text.chars().peekable();
    let mut in_str = false;
    while let Some(c) = chars.next() {
        if in_str {
            out.push(c);
            if c == '\\' {
                if let Some(n) = chars.next() {
                    out.push(n);
                }
            } else if c == '"' {
                in_str = false;
            }
            continue;
        }
        match c {
            '"' => {
                in_str = true;
                out.push(c);
            }
            '/' if chars.peek() == Some(&'/') => {
                for n in chars.by_ref() {
                    if n == '\n' {
                        out.push('\n');
                        break;
                    }
                }
            }
            '/' if chars.peek() == Some(&'*') => {
                chars.next();
                let mut prev = ' ';
                for n in chars.by_ref() {
                    if prev == '*' && n == '/' {
                        break;
                    }
                    prev = n;
                }
                out.push(' ');
            }
            _ => out.push(c),
        }
    }
    // Trailing commas: a `,` followed only by whitespace before `}` or `]`.
    let mut cleaned = String::with_capacity(out.len());
    let b: Vec<char> = out.chars().collect();
    let mut in_str = false;
    let mut i = 0;
    while i < b.len() {
        let c = b[i];
        if in_str {
            cleaned.push(c);
            if c == '\\' && i + 1 < b.len() {
                cleaned.push(b[i + 1]);
                i += 1;
            } else if c == '"' {
                in_str = false;
            }
        } else if c == '"' {
            in_str = true;
            cleaned.push(c);
        } else if c == ',' {
            let next = b[i + 1..].iter().find(|c| !c.is_whitespace());
            if !matches!(next, Some('}' | ']')) {
                cleaned.push(c);
            }
        } else {
            cleaned.push(c);
        }
        i += 1;
    }
    cleaned
}

#[cfg(test)]
mod tests {
    use super::*;

    fn parse(text: &str) -> (SiteConfig, Vec<String>) {
        let raw: RawConfig = serde_json::from_str(&strip_jsonc(text)).unwrap();
        SiteConfig::from_raw(raw)
    }

    #[test]
    fn defaults_are_clean_urls_without_listing() {
        let (c, w) = parse("{}");
        assert!(c.clean_urls && !c.listing && c.fallback.is_none());
        assert_eq!(w, Vec::<String>::new());
    }

    #[test]
    fn spacefast_names_and_jsonc_are_read() {
        let (c, w) = parse(
            r#"{
              // Spacefast's names
              "cleanUrls": false, /* inline */
              "spa": true,
              "directoryListing": true,
              "redirects": [{"source": "/old/:id", "destination": "/new/:id", "type": 301},],
              "headers": [{"source": "/assets/*", "headers": [{"key": "Cache-Control", "value": "max-age=60"}]}],
              "meta": {"title": "T", "favicon": "/fav.png"},
              "url": "http://x//y",
            }"#,
        );
        assert!(!c.clean_urls && c.listing);
        assert_eq!(c.fallback.unwrap().as_str(), "index.html");
        assert_eq!(c.redirects[0].status, 301);
        assert_eq!(c.headers[0].headers[0].0, AllowedHeader::CacheControl);
        assert_eq!(c.meta.favicon.unwrap().as_str(), "fav.png");
        assert_eq!(w, vec!["Unknown config key url was ignored.".to_owned()]);
    }

    #[test]
    fn bad_entries_warn_and_never_fail() {
        let (c, w) = parse(r#"{"headers": [], "fallback": "../x"}"#);
        assert!(c.fallback.is_none());
        assert_eq!(w.len(), 1);
        let (c, w) = parse(
            r#"{"headers": [{"source": "/*", "headers": {"Content-Security-Policy": "x", "Link": "a\u0001b", "X-Robots-Tag": "noindex"}}],
                "redirects": [{"from": "/a", "to": "//evil"}, {"from": "a", "to": "/b"}, {"from": "/c", "to": "/d", "status": 200}]}"#,
        );
        assert_eq!(
            c.headers[0].headers,
            vec![(AllowedHeader::XRobotsTag, "noindex".into())]
        );
        assert_eq!(c.redirects.len(), 0);
        assert_eq!(w.len(), 5, "{w:?}");
    }

    #[test]
    fn patterns_capture_and_fill() {
        let p = Pattern::new("/blog/:year/:slug").unwrap();
        let caps = p.matches("/blog/2026/hello").unwrap();
        assert_eq!(caps.apply("/posts/:year/:slug"), "/posts/2026/hello");
        assert!(p.matches("/blog/2026").is_none());
        let s = Pattern::new("/docs/*").unwrap();
        assert_eq!(s.matches("/docs/a/b").unwrap().apply("/v2/*"), "/v2/a/b");
        assert!(s.matches("/doc").is_none());
        assert!(Pattern::new("/a/*/b").is_err());
        assert!(Pattern::new("a").is_err());
        assert!(Pattern::new("/exact").unwrap().matches("/exact").is_some());
        assert!(
            Pattern::new("/exact")
                .unwrap()
                .matches("/exact/x")
                .is_none()
        );
    }

    #[test]
    fn header_values_are_plain() {
        assert!(header_value_ok("max-age=60, public"));
        assert!(!header_value_ok(""));
        assert!(!header_value_ok("a\r\nb"));
        assert!(!header_value_ok("é"));
        assert!(!header_value_ok(&"a".repeat(1025)));
    }

    #[test]
    fn jsonc_keeps_strings_whole() {
        assert_eq!(
            strip_jsonc(r#"{"a": "// not a comment", "b": "/* nor */",}"#),
            r#"{"a": "// not a comment", "b": "/* nor */"}"#
        );
    }
}
