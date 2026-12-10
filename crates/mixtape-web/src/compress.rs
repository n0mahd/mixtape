//! Compression of the hub's pages and JSON answers, gated against BREACH.
//!
//! BREACH reads a secret out of a compressed page by making the victim's browser fetch it
//! many times with guesses reflected beside the secret and watching the size. Three walls:
//! 1. The CSRF token in a page is masked afresh in every answer (`crate::auth::mask_csrf`),
//!    so there is no repeated secret to guess at.
//! 2. Only a request the browser itself says is from the hub's own pages
//!    (`Sec-Fetch-Site: same-origin`, or `none` for an address typed or bookmarked) may get
//!    a compressed answer. A request another site starts (`cross-site`, or `same-site`
//!    from a sibling service on the same machine's other ports) never does. A request
//!    without `Sec-Fetch-Site` may only when it carries no session cookie (mxtp, the
//!    CLI, `curl`): an old browser sending a cookie gets plain answers.
//! 3. What carries a one-time secret or must stream is never compressed: the MCP gateway,
//!    the wake stream, tree packs (already compressed), the install script and builds,
//!    pairing, gateway tokens, the setup link, and any page showing a new secret (it adds
//!    [`NoCompress`] to its answer).
//!
//! Only text kinds above [`MIN_SIZE`] are compressed, and only with gzip: a Brotli encoder
//! per answer costs more memory and time than its few percent save on a page this size.
//! Static files are minified and compressed at build time instead, Brotli included
//! (`crate::assets`, `build.rs`).

use axum::extract::Request;
use axum::http::{HeaderMap, header};
use axum::middleware::Next;
use axum::response::Response;
use http_body::Body;
use tower_http::compression::predicate::Predicate;
use tower_http::compression::{CompressionLayer, CompressionLevel};

/// Marks an answer that must never be compressed (a one-time secret on it, or a stream).
#[derive(Clone, Copy, Debug)]
pub struct NoCompress;

/// Below this, compression saves too little to be worth it.
pub const MIN_SIZE: u64 = 1024;

const KINDS: &[&str] = &[
    "text/html",
    "application/json",
    "text/plain",
    "image/svg+xml",
    "text/css",
    "application/javascript",
    "text/javascript",
];

/// Paths whose answers are never compressed, whoever asks. (Built-in files under
/// `/static/` choose their own encoding and are marked [`NoCompress`]: nothing in them is
/// secret, so any request may have them compressed.)
fn never(path: &str) -> bool {
    const PREFIXES: &[&str] = &[
        "/gateway/",
        "/api/source/",
        "/install/",
        "/setup/",
        "/mcp/approve/",
        "/mcp/connect/",
    ];
    const EXACT: &[&str] = &[
        "/gateway",
        "/mcp",
        "/oauth/authorize",
        "/oauth/register",
        "/oauth/token",
        "/api/events",
        "/ui/events",
        "/install",
        "/api/pair",
        "/api/cookies/sync",
        "/api/gateway/token",
        "/api/admin/pair-code",
        "/settings/tokens",
        "/machines/pair",
        "/preview/markdown",
    ];
    EXACT.contains(&path) || PREFIXES.iter().any(|p| path.starts_with(p))
}

/// Whether the browser (or a client that isn't one) says this request comes from the
/// hub's own pages.
fn trusted_origin(headers: &HeaderMap) -> bool {
    match headers.get("sec-fetch-site").map(|v| v.to_str()) {
        Some(Ok("same-origin" | "none")) => true,
        Some(_) => false,
        None => !headers
            .get_all(header::COOKIE)
            .iter()
            .filter_map(|v| v.to_str().ok())
            .any(|c| {
                c.split(';').any(|pair| {
                    pair.trim().split_once('=').is_some_and(|(k, _)| {
                        k == crate::auth::COOKIE || k == crate::auth::LOCAL_COOKIE
                    })
                })
            }),
    }
}

/// Whether this request may get a compressed answer at all.
#[must_use]
pub fn may_compress(path: &str, headers: &HeaderMap) -> bool {
    !never(path) && trusted_origin(headers)
}

/// Strips `Accept-Encoding` from a request that may not get a compressed answer, so the
/// compressor after it sends identity.
pub(crate) async fn gate(mut req: Request, next: Next) -> Response {
    if !may_compress(req.uri().path(), req.headers()) {
        req.headers_mut().remove(header::ACCEPT_ENCODING);
    }
    next.run(req).await
}

/// Which answers the compressor may compress: a text kind on the list, over
/// [`MIN_SIZE`] when its size is known, and not marked [`NoCompress`].
#[derive(Clone, Copy, Debug, Default)]
pub struct Answers;

impl Predicate for Answers {
    fn should_compress<B: Body>(&self, response: &axum::http::Response<B>) -> bool {
        if response.extensions().get::<NoCompress>().is_some() {
            return false;
        }
        let kind = response
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .and_then(|v| v.split(';').next())
            .map_or("", str::trim);
        if !KINDS.iter().any(|k| kind.eq_ignore_ascii_case(k)) {
            return false;
        }
        let size = response.body().size_hint().exact().or_else(|| {
            response
                .headers()
                .get(header::CONTENT_LENGTH)
                .and_then(|v| v.to_str().ok())
                .and_then(|v| v.parse().ok())
        });
        // A body of unknown length is a stream: never.
        size.is_some_and(|n| n >= MIN_SIZE)
    }
}

/// The compressor for the hub's dynamic answers: gzip, at a quick level.
#[must_use]
pub fn layer() -> CompressionLayer<Answers> {
    CompressionLayer::new()
        .no_deflate()
        .no_zstd()
        .quality(CompressionLevel::Precise(5))
        .compress_when(Answers)
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::HeaderValue;

    fn headers(pairs: &[(&'static str, &str)]) -> HeaderMap {
        let mut h = HeaderMap::new();
        for (k, v) in pairs {
            h.append(*k, HeaderValue::from_str(v).unwrap());
        }
        h
    }

    #[test]
    fn only_the_hubs_own_pages_get_compressed_answers() {
        let page = "/skills";
        assert!(may_compress(
            page,
            &headers(&[("sec-fetch-site", "same-origin")])
        ));
        assert!(may_compress(page, &headers(&[("sec-fetch-site", "none")])));
        assert!(!may_compress(
            page,
            &headers(&[("sec-fetch-site", "cross-site")])
        ));
        assert!(!may_compress(
            page,
            &headers(&[("sec-fetch-site", "same-site")])
        ));
        // No Sec-Fetch-Site: a client that isn't a browser, unless it sends the session.
        assert!(may_compress(page, &headers(&[])));
        assert!(!may_compress(
            page,
            &headers(&[("cookie", "__Host-mixtape=abc")])
        ));
        assert!(!may_compress(page, &headers(&[("cookie", "mixtape=abc")])));
        assert!(!may_compress(
            page,
            &headers(&[("cookie", "other=1; mixtape=abc")])
        ));
        // Unrelated cookies whose name or value merely contains "mixtape" are not sessions.
        assert!(may_compress(
            page,
            &headers(&[("cookie", "other=mixtape=abc; not_mixtape=1")])
        ));
    }

    /// The gate and the compressor as the router stacks them, over routes answering 4 KB.
    async fn answer_with_cookie(
        path: &str,
        sec_fetch_site: Option<&str>,
        cookie: Option<&str>,
        secret: bool,
    ) -> Option<String> {
        use axum::response::IntoResponse as _;
        use tower::ServiceExt as _;
        let big = "x".repeat(4096);
        let page = move || {
            let big = big.clone();
            async move {
                let mut res =
                    ([(header::CONTENT_TYPE, "text/html; charset=utf-8")], big).into_response();
                if secret {
                    res.extensions_mut().insert(NoCompress);
                }
                res
            }
        };
        let app = axum::Router::new()
            .route("/skills", axum::routing::get(page.clone()))
            .route("/api/events", axum::routing::get(page.clone()))
            .route("/gateway/{s}", axum::routing::any(page.clone()))
            .route("/api/source/{k}/{c}", axum::routing::get(page))
            .layer(layer())
            .layer(axum::middleware::from_fn(gate));
        let mut req = axum::http::Request::get(path).header(header::ACCEPT_ENCODING, "br, gzip");
        if let Some(site) = sec_fetch_site {
            req = req.header("sec-fetch-site", site);
        }
        if let Some(cookie) = cookie {
            req = req.header(header::COOKIE, cookie);
        }
        let res = app
            .oneshot(req.body(axum::body::Body::empty()).unwrap())
            .await
            .unwrap();
        res.headers()
            .get(header::CONTENT_ENCODING)
            .map(|v| v.to_str().unwrap().to_owned())
    }

    async fn answer(path: &str, sec_fetch_site: Option<&str>, secret: bool) -> Option<String> {
        answer_with_cookie(path, sec_fetch_site, None, secret).await
    }

    #[tokio::test]
    async fn local_session_cookie_without_sec_fetch_site_returns_identity() {
        assert_eq!(
            answer_with_cookie("/skills", None, Some("mixtape=session123"), false).await,
            None
        );
        assert_eq!(
            answer_with_cookie("/skills", None, Some("__Host-mixtape=session123"), false).await,
            None
        );
        assert_eq!(
            answer_with_cookie(
                "/skills",
                Some("same-origin"),
                Some("mixtape=session123"),
                false,
            )
            .await
            .as_deref(),
            Some("gzip")
        );
    }

    #[tokio::test]
    async fn the_compressor_follows_the_gate() {
        assert_eq!(
            answer("/skills", Some("same-origin"), false)
                .await
                .as_deref(),
            Some("gzip")
        );
        assert_eq!(
            answer("/skills", Some("none"), false).await.as_deref(),
            Some("gzip")
        );
        assert_eq!(answer("/skills", Some("cross-site"), false).await, None);
        assert_eq!(answer("/skills", Some("same-site"), false).await, None);
        // A page showing a new secret marks itself.
        assert_eq!(answer("/skills", Some("same-origin"), true).await, None);
        for path in [
            "/api/events",
            "/gateway/mixtape",
            "/api/source/knowledge/abc",
        ] {
            assert_eq!(
                answer(path, Some("same-origin"), false).await,
                None,
                "{path}"
            );
        }
    }

    #[test]
    fn secrets_and_streams_are_never_compressed() {
        let same = headers(&[("sec-fetch-site", "same-origin")]);
        for path in [
            "/gateway/mixtape",
            "/api/events",
            "/ui/events",
            "/api/source/knowledge/abc",
            "/install",
            "/install/mxtp-x86_64",
            "/api/pair",
            "/api/gateway/token",
            "/api/admin/pair-code",
            "/setup/token",
            "/settings/tokens",
            "/machines/pair",
            "/preview/markdown",
        ] {
            assert!(!may_compress(path, &same), "{path}");
        }
    }
}
