//! Who may reach Local Mixtape. Every request must name this address in `Host` and start
//! with the per-start secret; every change must also come from this origin and carry the
//! page's CSRF token (checked by the handler that reads the form). Answers carry the
//! hub's strict headers, and never a CORS header.

use std::sync::Arc;

use axum::extract::{Request, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, Uri, header};
use axum::middleware::Next;
use axum::response::{IntoResponse, Response};

use super::{Clock, token};

/// What `/alive` answers, so a second `mxtp ui` knows the address is still Local Mixtape.
pub(crate) const ALIVE: &str = "local-mixtape";

const CSP: &str = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; \
img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

/// The secrets of one start of Local Mixtape.
#[derive(Debug)]
pub struct Gate {
    port: u16,
    /// The first part of every path.
    secret: String,
    /// Carried by every form that changes something.
    csrf: String,
    clock: Clock,
}

impl Gate {
    /// Fresh secrets for a Local Mixtape listening on `127.0.0.1:<port>`.
    #[must_use]
    pub fn new(port: u16) -> Self {
        let gate = Self {
            port,
            secret: token(),
            csrf: token(),
            clock: Clock::default(),
        };
        gate.clock.touch();
        gate
    }

    fn host(&self) -> String {
        format!("127.0.0.1:{}", self.port)
    }

    fn origin(&self) -> String {
        format!("http://127.0.0.1:{}", self.port)
    }

    /// The page's address, secret included, ending in `/`.
    #[must_use]
    pub fn address(&self) -> String {
        format!("{}{}", self.origin(), self.base())
    }

    /// The path every link on the page starts with, ending in `/`.
    #[must_use]
    pub fn base(&self) -> String {
        format!("/{}/", self.secret)
    }

    /// The token forms carry.
    #[must_use]
    pub fn csrf(&self) -> &str {
        &self.csrf
    }

    /// Whether a form's token is this start's.
    #[must_use]
    pub fn csrf_ok(&self, sent: &str) -> bool {
        same(sent.as_bytes(), self.csrf.as_bytes())
    }

    pub(crate) fn idle_for(&self) -> u64 {
        self.clock.idle_for()
    }

    /// A change must come from this page: the browser's `Origin`, or, when a browser sends
    /// none, `Sec-Fetch-Site: same-origin`. A request with neither is refused.
    fn same_origin(&self, headers: &HeaderMap) -> bool {
        let value = |name: &str| headers.get(name).and_then(|v| v.to_str().ok());
        match value("origin") {
            Some(origin) => origin == self.origin(),
            None => value("sec-fetch-site") == Some("same-origin"),
        }
    }
}

/// Compares two secrets in time that doesn't depend on where they differ.
fn same(a: &[u8], b: &[u8]) -> bool {
    a.len() == b.len() && a.iter().zip(b).fold(0u8, |acc, (x, y)| acc | (x ^ y)) == 0
}

/// The answer to anything the gate refuses or that isn't here: the same bare 404 either
/// way, so nothing tells a caller which part was wrong.
pub(crate) async fn not_found() -> Response {
    (StatusCode::NOT_FOUND, "Not found.\n").into_response()
}

fn refused() -> Response {
    (StatusCode::NOT_FOUND, "Not found.\n").into_response()
}

/// The request's path without the secret, or None when it doesn't start with it.
fn strip(uri: &Uri, secret: &str) -> Option<Uri> {
    let path = uri.path().strip_prefix('/')?;
    let (first, rest) = path.split_once('/').unwrap_or((path, ""));
    if !same(first.as_bytes(), secret.as_bytes()) {
        return None;
    }
    let rest = format!("/{rest}");
    let with_query = match uri.query() {
        Some(q) => format!("{rest}?{q}"),
        None => rest,
    };
    with_query.parse().ok()
}

/// The gate itself: see the module's documentation.
pub(crate) async fn check(State(gate): State<Arc<Gate>>, mut req: Request, next: Next) -> Response {
    let host_ok = req
        .headers()
        .get(header::HOST)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|h| h == gate.host());
    if !host_ok {
        return refused();
    }
    let Some(inner) = strip(req.uri(), &gate.secret) else {
        return refused();
    };
    let reads = matches!(*req.method(), Method::GET | Method::HEAD);
    if !reads && !gate.same_origin(req.headers()) {
        return (
            StatusCode::FORBIDDEN,
            "Changes are accepted only from Local Mixtape's own page.\n",
        )
            .into_response();
    }
    *req.uri_mut() = inner;
    gate.clock.touch();
    let is_static = req.uri().path().starts_with("/static/");
    let mut res = next.run(req).await;
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_SECURITY_POLICY,
        HeaderValue::from_static(CSP),
    );
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    h.insert(
        header::REFERRER_POLICY,
        HeaderValue::from_static("no-referrer"),
    );
    h.insert(header::X_FRAME_OPTIONS, HeaderValue::from_static("DENY"));
    h.insert(
        "cross-origin-opener-policy",
        HeaderValue::from_static("same-origin"),
    );
    h.insert(
        "cross-origin-resource-policy",
        HeaderValue::from_static("same-origin"),
    );
    h.insert(
        "permissions-policy",
        HeaderValue::from_static("camera=(), microphone=(), geolocation=(), interest-cohort=()"),
    );
    let cache = if is_static { "no-cache" } else { "no-store" };
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static(cache));
    res
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn secrets_compare_whole() {
        assert!(same(b"abc", b"abc"));
        assert!(!same(b"abc", b"abd"));
        assert!(!same(b"abc", b"ab"));
        assert!(!same(b"", b"a"));
    }

    #[test]
    fn only_the_secret_opens_a_path() {
        let s = "s3cret";
        let uri: Uri = "/s3cret/next?x=1".parse().unwrap();
        assert_eq!(strip(&uri, s).unwrap(), "/next?x=1");
        assert_eq!(strip(&"/s3cret".parse().unwrap(), s).unwrap(), "/");
        for bad in ["/", "/s3cre/next", "/s3cret2/", "/next", "//s3cret/"] {
            assert!(strip(&bad.parse().unwrap(), s).is_none(), "{bad}");
        }
    }
}
