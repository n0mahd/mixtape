//! The hub's own stylesheets, scripts, images and fonts, built into the binary.
//!
//! Each file is named by an 8-hex version taken from SHA-256 of its bytes, worked out once
//! per start: pages link `/static/<version>/<name>`, which is cached for a year
//! (`immutable`) because a change to the file is a new address. The plain
//! `/static/<name>` stays for links outside the pages (the app manifest's icons, the
//! install script's icon, an old page), revalidated each time with an `ETag` and answered
//! `304 Not Modified` when unchanged. Text files (CSS, scripts, SVG, the manifest) are
//! minified and compressed with Brotli and gzip at build time (`build.rs`), and only those
//! two forms are built in: a client that takes neither gets the gzip form unpacked, once.
//! The icon sprite is drawn at start and gzipped then. Nothing in these files is secret,
//! so they are compressed for any request that accepts it (unlike pages: see
//! `crate::compress`).
//!
//! `mixtape.css` loads its fonts by relative address (`fonts/inter.woff2`), so its
//! version covers the fonts too, and a font is served for good under that version.

use std::io::{Read as _, Write as _};
use std::sync::{LazyLock, OnceLock};

use axum::extract::Path;
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use sha2::{Digest as _, Sha256};

use mixtape_core::kernel::HarnessKind;

use crate::compress::NoCompress;
use crate::icons;

/// A year: the longest `max-age` browsers honour.
const IMMUTABLE: &str = "public, max-age=31536000, immutable";

/// A text file's Brotli and gzip forms, made by `build.rs` from `static/<name>`.
macro_rules! text {
    ($name:literal, $mime:literal) => {
        (
            $name,
            $mime,
            Body::Packed {
                br: include_bytes!(concat!(env!("OUT_DIR"), "/static/", $name, ".br")),
                gz: include_bytes!(concat!(env!("OUT_DIR"), "/static/", $name, ".gz")),
            },
        )
    };
}

/// A file served as it is.
macro_rules! raw {
    ($name:literal, $mime:literal) => {
        (
            $name,
            $mime,
            Body::Raw(include_bytes!(concat!("../static/", $name))),
        )
    };
}

/// What is built in for one file.
#[derive(Clone, Copy)]
enum Body {
    Raw(&'static [u8]),
    Packed {
        br: &'static [u8],
        gz: &'static [u8],
    },
}

const FILES: &[(&str, &str, Body)] = &[
    text!("mixtape.css", "text/css; charset=utf-8"),
    text!("mixtape.js", "text/javascript; charset=utf-8"),
    text!("board.js", "text/javascript; charset=utf-8"),
    text!("passkey.js", "text/javascript; charset=utf-8"),
    text!("artifacts.js", "text/javascript; charset=utf-8"),
    text!("home-tip.js", "text/javascript; charset=utf-8"),
    text!("optimistic.js", "text/javascript; charset=utf-8"),
    text!("this-machine.js", "text/javascript; charset=utf-8"),
    text!("optimistic.css", "text/css; charset=utf-8"),
    text!("mark.svg", "image/svg+xml"),
    text!("emblem.svg", "image/svg+xml"),
    raw!("logo.png", "image/png"),
    raw!("favicon.png", "image/png"),
    raw!("icon-192.png", "image/png"),
    raw!("icon-512.png", "image/png"),
    text!("manifest.webmanifest", "application/manifest+json"),
    raw!("fonts/inter.woff2", "font/woff2"),
    raw!("fonts/alfa-slab-one.woff2", "font/woff2"),
    raw!("fonts/ibm-plex-mono-400.woff2", "font/woff2"),
    raw!("fonts/ibm-plex-mono-500.woff2", "font/woff2"),
];

/// The service worker, served at `/sw.js` (see [`service_worker`]).
const SERVICE_WORKER: (&str, &str, Body) = text!("sw.js", "text/javascript; charset=utf-8");

/// One file, ready to serve.
struct Asset {
    name: String,
    mime: &'static str,
    /// The file as it is, when it is built in that way.
    raw: Option<Vec<u8>>,
    br: Option<&'static [u8]>,
    gz: Option<std::borrow::Cow<'static, [u8]>>,
    /// The gzip form unpacked, for a client that takes no encoding; made when first asked.
    plain: OnceLock<Vec<u8>>,
    /// 8 hex characters of SHA-256 (for `mixtape.css`, of it and the fonts it loads).
    version: String,
    /// `/static/<version>/<name>`.
    url: String,
}

fn hex8(digest: &[u8]) -> String {
    digest
        .iter()
        .take(4)
        .fold(String::with_capacity(8), |mut out, b| {
            use std::fmt::Write as _;
            let _ = write!(out, "{b:02x}");
            out
        })
}

fn gzip(bytes: &[u8]) -> Option<Vec<u8>> {
    let mut enc = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::best());
    enc.write_all(bytes).ok()?;
    enc.finish().ok()
}

fn gunzip(bytes: &[u8]) -> Vec<u8> {
    let mut out = Vec::new();
    // Built in by build.rs and checked by the tests, so this can't fail in practice.
    let _ = flate2::read::GzDecoder::new(bytes).read_to_end(&mut out);
    out
}

impl Asset {
    fn new(name: &str, mime: &'static str, body: Body, version: String) -> Self {
        let (raw, br, gz) = match body {
            Body::Raw(bytes) => (Some(bytes.to_vec()), None, None),
            Body::Packed { br, gz } => (None, Some(br), Some(std::borrow::Cow::Borrowed(gz))),
        };
        Self {
            url: format!("/static/{version}/{name}"),
            name: name.to_owned(),
            mime,
            raw,
            br,
            gz,
            plain: OnceLock::new(),
            version,
        }
    }

    /// A file drawn at start: kept as it is, with its gzip form when that is smaller.
    fn drawn(name: &str, mime: &'static str, bytes: Vec<u8>) -> Self {
        let version = hex8(&Sha256::digest(&bytes));
        let gz = gzip(&bytes).filter(|g| g.len() < bytes.len());
        Self {
            url: format!("/static/{version}/{name}"),
            name: name.to_owned(),
            mime,
            raw: Some(bytes),
            br: None,
            gz: gz.map(std::borrow::Cow::Owned),
            plain: OnceLock::new(),
            version,
        }
    }

    /// The file itself, uncompressed.
    fn bytes(&self) -> &[u8] {
        match (&self.raw, &self.gz) {
            (Some(raw), _) => raw,
            (None, Some(gz)) => self.plain.get_or_init(|| gunzip(gz)),
            (None, None) => &[],
        }
    }
}

/// The bytes a version is taken from: the file, or for a built-in text file its Brotli
/// form, which changes exactly when the minified file does.
fn identity(body: Body) -> &'static [u8] {
    match body {
        Body::Raw(bytes) | Body::Packed { br: bytes, .. } => bytes,
    }
}

struct Assets {
    files: Vec<Asset>,
    sw: Asset,
}

static ASSETS: LazyLock<Assets> = LazyLock::new(|| {
    let fonts: Vec<&[u8]> = FILES
        .iter()
        .filter(|(n, ..)| n.starts_with("fonts/"))
        .map(|&(_, _, b)| identity(b))
        .collect();
    let mut files: Vec<Asset> = FILES
        .iter()
        .map(|&(name, mime, body)| {
            let mut h = Sha256::new();
            h.update(identity(body));
            if name == "mixtape.css" {
                for f in &fonts {
                    h.update(f);
                }
            }
            Asset::new(name, mime, body, hex8(&h.finalize()))
        })
        .collect();
    files.push(Asset::drawn(
        "icons.svg",
        "image/svg+xml",
        icons::sprite().into_bytes(),
    ));
    let (name, mime, body) = SERVICE_WORKER;
    let sw = Asset::new(name, mime, body, hex8(&Sha256::digest(identity(body))));
    Assets { files, sw }
});

/// Works out every file's version and compressed forms now, off the request path.
pub(crate) fn warm() {
    std::thread::spawn(|| LazyLock::force(&ASSETS));
}

fn find(name: &str) -> Option<&'static Asset> {
    ASSETS.files.iter().find(|a| a.name == name)
}

/// The versioned address of a built-in file, `/static/<version>/<name>`, for the pages.
/// A name that isn't built in falls back to `/static/<name>` (and a 404 there).
#[must_use]
pub fn url(name: &str) -> &'static str {
    find(name).map_or("/static/missing", |a| a.url.as_str())
}

/// Every mark's `<use>` of the sprite, by sprite id.
static MARKS: LazyLock<Vec<(&'static str, String)>> = LazyLock::new(|| {
    let href = url("icons.svg");
    HarnessKind::ALL
        .iter()
        .map(|&k| icons::sprite_id(k))
        .chain(["all"])
        .map(|id| (id, icons::sprite_use(href, id)))
        .collect()
});

fn mark(id: &str) -> &'static str {
    MARKS
        .iter()
        .find(|(i, _)| *i == id)
        .map_or("", |(_, m)| m.as_str())
}

/// An agent's mark for the hub's pages: drawn from the cached sprite (`icons.svg`), so a
/// page listing 90 skills carries 90 short `<use>` lines, not 90 copies of each drawing.
#[must_use]
pub fn agent_mark(kind: HarnessKind) -> &'static str {
    mark(icons::sprite_id(kind))
}

/// The "every agent" mark, from the sprite.
#[must_use]
pub fn all_agents_mark() -> &'static str {
    mark("all")
}

/// The `ETag` of one version.
fn etag(a: &Asset) -> String {
    format!("\"{}\"", a.version)
}

/// Whether `If-None-Match` names this version (any of its tags, weak or strong, or `*`).
fn not_modified(headers: &HeaderMap, a: &Asset) -> bool {
    headers
        .get_all(header::IF_NONE_MATCH)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(','))
        .map(|t| t.trim().trim_start_matches("W/").trim_matches('"'))
        .any(|t| t == "*" || t == a.version)
}

/// The encoding to send: Brotli, else gzip, when the request accepts it (`q=0` refuses).
fn pick<'a>(headers: &HeaderMap, a: &'a Asset) -> (Option<&'static str>, &'a [u8]) {
    let accepts = |want: &str| {
        headers
            .get_all(header::ACCEPT_ENCODING)
            .iter()
            .filter_map(|v| v.to_str().ok())
            .flat_map(|v| v.split(','))
            .any(|part| {
                let mut it = part.split(';');
                let coding = it.next().unwrap_or("").trim();
                let refused = it.any(|p| {
                    p.trim()
                        .strip_prefix("q=")
                        .and_then(|q| q.trim().parse::<f32>().ok())
                        .is_some_and(|q| q <= 0.0)
                });
                coding.eq_ignore_ascii_case(want) && !refused
            })
    };
    match (a.br, &a.gz) {
        (Some(br), _) if accepts("br") => (Some("br"), br),
        (_, Some(gz)) if accepts("gzip") => (Some("gzip"), gz),
        _ => (None, a.bytes()),
    }
}

fn answer(headers: &HeaderMap, a: &Asset, cache: &'static str) -> Response {
    let tag = HeaderValue::from_str(&etag(a)).unwrap_or(HeaderValue::from_static("\"0\""));
    let vary = a.br.is_some() || a.gz.is_some();
    let mut res = if not_modified(headers, a) {
        StatusCode::NOT_MODIFIED.into_response()
    } else {
        let (encoding, body) = pick(headers, a);
        let mut res = (
            [(header::CONTENT_TYPE, HeaderValue::from_static(a.mime))],
            body.to_vec(),
        )
            .into_response();
        if let Some(e) = encoding {
            res.headers_mut()
                .insert(header::CONTENT_ENCODING, HeaderValue::from_static(e));
        }
        res
    };
    let h = res.headers_mut();
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static(cache));
    h.insert(header::ETAG, tag);
    if vary {
        h.insert(header::VARY, HeaderValue::from_static("Accept-Encoding"));
    }
    // Already compressed where it helps; the page compressor leaves it alone.
    res.extensions_mut().insert(NoCompress);
    res
}

fn is_version(s: &str) -> bool {
    s.len() == 8 && s.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// `GET /static/<version>/<name>` (cached for good when the version is the file's, or for
/// a font, `mixtape.css`'s) and `GET /static/<name>` (revalidated by `ETag`).
pub(crate) async fn serve(headers: HeaderMap, Path(path): Path<String>) -> Response {
    if let Some((version, name)) = path.split_once('/').filter(|(v, _)| is_version(v))
        && let Some(a) = find(name)
    {
        let css = find("mixtape.css").map(|c| c.version.as_str());
        let current = version == a.version || (name.starts_with("fonts/") && Some(version) == css);
        // An old page asking for an older version gets today's file, revalidated.
        return answer(&headers, a, if current { IMMUTABLE } else { "no-cache" });
    }
    match find(&path) {
        Some(a) => answer(&headers, a, "no-cache"),
        None => (StatusCode::NOT_FOUND, "Not in the mixtape.\n").into_response(),
    }
}

/// The service worker, at the root so its scope is the whole hub (decision "Tactile Studio
/// visual refresh, crisp labels, info popovers, and PWA install"). It has no fetch handler
/// and caches nothing: it exists only so the hub installs as an app. Always revalidated
/// (`no-cache` with an `ETag`), so a new worker reaches the browser at its next check.
pub(crate) async fn service_worker(headers: HeaderMap) -> Response {
    answer(&headers, &ASSETS.sw, "no-cache")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_page_asset_has_a_version_and_text_is_compressed() {
        for name in [
            "mixtape.css",
            "optimistic.css",
            "mixtape.js",
            "passkey.js",
            "home-tip.js",
            "optimistic.js",
            "this-machine.js",
            "icons.svg",
            "mark.svg",
            "emblem.svg",
        ] {
            let a = find(name).unwrap_or_else(|| panic!("{name} is built in"));
            assert!(is_version(&a.version), "{name}");
            assert_eq!(url(name), format!("/static/{}/{name}", a.version));
            assert!(a.gz.is_some(), "{name} has a gzip form");
        }
        assert!(find("mixtape.css").unwrap().br.is_some());
        assert!(find("fonts/inter.woff2").unwrap().br.is_none());
        assert!(find("htmx.min.js").is_none(), "no htmx");
    }

    #[test]
    fn compressed_forms_decode_to_the_same_minified_file() {
        for a in ASSETS.files.iter().chain([&ASSETS.sw]) {
            let Some(br) = a.br else { continue };
            let mut out = Vec::new();
            brotli::BrotliDecompress(&mut &*br, &mut out).unwrap();
            assert_eq!(out, a.bytes(), "{}", a.name);
            assert!(!out.is_empty(), "{}", a.name);
        }
        // Minified at build time: no comment lines or indentation left in the scripts.
        let js = String::from_utf8(find("mixtape.js").unwrap().bytes().to_vec()).unwrap();
        assert!(
            js.lines()
                .all(|l| !l.starts_with("//") && !l.starts_with(' '))
        );
        let css = String::from_utf8(find("mixtape.css").unwrap().bytes().to_vec()).unwrap();
        assert!(!css.contains("/*") && css.contains("@font-face{font-family:\"Inter\""));
    }
}
