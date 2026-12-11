//! Signed reverse proxy implementing T3 Code's `View → Use Custom Frontend…` URL protocol.
//!
//! - `GET /@t3code/desktop-frontend`: ML-DSA-44 signed handshake + 15-second SSE heartbeat.
//! - `GET /__mixtape__/overlay.js`: Host + T3-challenge/`Sec-Fetch-Site: same-origin` gated
//!   Shadow-DOM overlay bundle carrying the per-process ephemeral API bearer token in memory
//!   only, with `Cross-Origin-Resource-Policy: same-origin` and `nosniff`.
//! - `GET /__mixtape__/overlay-core.js`: Host + T3-challenge/`Sec-Fetch-Site: same-origin` gated
//!   shared non-DOM ES module imported by `overlay.js` (zero embedded secrets, ML-DSA-44 signed
//!   when challenged).
//! - `GET /__mixtape__/fonts/alfa-slab-one.woff2`: Host + T3-challenge/`Sec-Fetch-Site: same-origin`
//!   gated subsetted Alfa Slab One display webfont (`font/woff2`), ML-DSA-44 signed when challenged.
//! - `GET /*`: proxies stock T3 UI assets from `server-runtime.json`'s `origin` with strict
//!   path normalization checks, streaming 64 MiB cap, fail-closed `Content-Encoding` check,
//!   SPA HTML injection of `<script type="module" src="/__mixtape__/overlay.js"></script>`
//!   before `</body>`, and ML-DSA-44 response signing.

use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use axum::body::{Body, Bytes};
use axum::extract::{Request, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use tokio::sync::mpsc;

use super::OverlayState;
use super::api::{host_allowed, is_same_origin_fetch};
use super::crypto;

/// Request/response header carrying the per-request challenge (request) and instance UUID (response).
pub const DESKTOP_FRONTEND_HEADER: &str = "x-t3code-desktop-frontend";
/// Handshake response header carrying base64url DER SPKI of the ML-DSA-44 public key.
pub const DESKTOP_FRONTEND_KEY: &str = "x-t3code-frontend-key";
/// Response header carrying the base64url ML-DSA-44 signature over the canonical proof payload.
pub const DESKTOP_FRONTEND_PROOF: &str = "x-t3code-frontend-proof";
/// Exact watch/handshake path T3 Desktop opens.
pub const DESKTOP_FRONTEND_WATCH_PATH: &str = "/@t3code/desktop-frontend";
/// Default SSE heartbeat interval (`DESKTOP_FRONTEND_HEARTBEAT_MS = 15_000` in T3 Code).
pub const DESKTOP_FRONTEND_HEARTBEAT: Duration = Duration::from_secs(15);
/// Default cold-startup retry budget while T3 Code's backend binds its listener.
pub const DEFAULT_STARTUP_RETRY_BUDGET: Duration = Duration::from_secs(4);
/// Maximum buffered response size (`DESKTOP_FRONTEND_MAX_BYTES = 64 MiB` in T3 Code).
pub const DESKTOP_FRONTEND_MAX_BYTES: usize = 64 * 1024 * 1024;
/// Overlay script path injected into T3's `index.html`.
pub const OVERLAY_SCRIPT_PATH: &str = "/__mixtape__/overlay.js";
/// Shared non-DOM ES module imported by `/__mixtape__/overlay.js`.
pub const OVERLAY_CORE_SCRIPT_PATH: &str = "/__mixtape__/overlay-core.js";
/// Subsetted Alfa Slab One webfont served for the drawer's `MIXTAPE` wordmark.
pub const OVERLAY_FONT_PATH: &str = "/__mixtape__/fonts/alfa-slab-one.woff2";

const OVERLAY_SCRIPT_TAG: &str =
    "<script type=\"module\" src=\"/__mixtape__/overlay.js\"></script>";
const OVERLAY_JS_TEMPLATE: &str = include_str!("../../assets/t3-overlay/overlay.js");
const OVERLAY_CORE_JS: &str = include_str!("../../assets/overlay-core.js");
const ALFA_SLAB_ONE_WOFF2: &[u8] = include_bytes!("../../assets/t3-overlay/alfa-slab-one.woff2");

/// Prefixes T3 Desktop routes directly to its backend (`DEV_PROXIED_PATH_PREFIXES` in `devProxy.ts`).
const DEV_PROXIED_PATH_PREFIXES: &[&str] = &["/api", "/oauth", "/.well-known", "/ws", "/mcp"];

/// Returns true if `pathname` matches one of T3's backend-proxied prefixes (case-insensitive).
#[must_use]
pub fn is_dev_proxied_path(pathname: &str) -> bool {
    let lower = pathname.to_ascii_lowercase();
    DEV_PROXIED_PATH_PREFIXES.iter().any(|prefix| {
        lower == *prefix
            || lower
                .strip_prefix(prefix)
                .is_some_and(|rest| rest.starts_with('/'))
    })
}

/// Validates a raw request path before proxying upstream, blocking traversal, dot-segments,
/// backslashes, leading `//`, encoded separators, and T3 backend-proxied prefixes even under
/// percent-encoding or WHATWG URL normalization.
///
/// # Errors
/// Returns `400 Bad Request` for malformed/traversal paths and `404 Not Found` for
/// backend-proxied or internal paths.
pub fn validate_proxy_path(raw_path: &str) -> Result<(), StatusCode> {
    if !raw_path.starts_with('/')
        || raw_path.starts_with("//")
        || raw_path.contains('\\')
        || raw_path.bytes().any(|b| b < 0x20 || b == 0x7f)
    {
        return Err(StatusCode::BAD_REQUEST);
    }
    if raw_path.split('/').any(|seg| seg == "." || seg == "..") {
        return Err(StatusCode::BAD_REQUEST);
    }

    let decoded = percent_decode_path(raw_path).ok_or(StatusCode::BAD_REQUEST)?;
    if decoded.starts_with("//")
        || decoded.contains('\\')
        || decoded.bytes().any(|b| b < 0x20 || b == 0x7f)
        || decoded.split('/').any(|seg| seg == "." || seg == "..")
    {
        return Err(StatusCode::BAD_REQUEST);
    }

    // Also verify the exact path WHATWG `url::Url` (used by `reqwest`) produces.
    let parsed = reqwest::Url::parse(&format!("http://127.0.0.1{raw_path}"))
        .map_err(|_| StatusCode::BAD_REQUEST)?;
    let normalized = parsed.path();
    let normalized_decoded = percent_decode_path(normalized).ok_or(StatusCode::BAD_REQUEST)?;

    for candidate in [
        raw_path,
        decoded.as_str(),
        normalized,
        normalized_decoded.as_str(),
    ] {
        let lower = candidate.to_ascii_lowercase();
        if is_dev_proxied_path(&lower)
            || lower == DESKTOP_FRONTEND_WATCH_PATH
            || lower == "/__mixtape__"
            || lower.starts_with("/__mixtape__/")
        {
            return Err(StatusCode::NOT_FOUND);
        }
    }
    Ok(())
}

/// Decodes `%XX` escapes in a URL path. Rejects malformed escapes and percent-encoded path
/// separators (`%2f` / `%5c`) or NUL bytes (`%00`).
fn percent_decode_path(raw: &str) -> Option<String> {
    let bytes = raw.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' {
            if i + 2 >= bytes.len() {
                return None;
            }
            let hi = hex_nibble(bytes[i + 1])?;
            let lo = hex_nibble(bytes[i + 2])?;
            let b = (hi << 4) | lo;
            if matches!(b, 0x00 | b'/' | b'\\') {
                return None;
            }
            out.push(b);
            i += 3;
        } else {
            out.push(bytes[i]);
            i += 1;
        }
    }
    String::from_utf8(out).ok()
}

fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

/// Extracts and validates the 32-hex T3 Desktop challenge header, if present.
fn extract_challenge(headers: &HeaderMap) -> Option<String> {
    let val = headers.get(DESKTOP_FRONTEND_HEADER)?.to_str().ok()?;
    crypto::valid_challenge(val).then(|| val.to_owned())
}

fn apply_security_headers(headers: &mut HeaderMap) {
    headers.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    headers.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    headers.insert(
        "cross-origin-resource-policy",
        HeaderValue::from_static("same-origin"),
    );
}

/// Handles `GET /@t3code/desktop-frontend`: signed handshake + 15-second SSE keepalive stream.
pub(crate) async fn handle_watch(
    State(state): State<Arc<OverlayState>>,
    headers: HeaderMap,
) -> Response {
    if !host_allowed(&headers, state.port()) {
        return StatusCode::FORBIDDEN.into_response();
    }
    let Some(challenge) = extract_challenge(&headers) else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let Ok(proof) = state.identity.sign_handshake(&challenge) else {
        return StatusCode::INTERNAL_SERVER_ERROR.into_response();
    };

    let (tx, rx) = mpsc::channel::<Bytes>(8);
    let heartbeat = state.heartbeat;
    let mut shutdown = state.shutdown_tx.subscribe();
    tokio::spawn(async move {
        if tx
            .send(Bytes::from_static(b": connected\n\n"))
            .await
            .is_err()
        {
            return;
        }
        let start = tokio::time::Instant::now() + heartbeat;
        let mut tick = tokio::time::interval_at(start, heartbeat);
        loop {
            tokio::select! {
                () = tx.closed() => return,
                _ = shutdown.recv() => return,
                _ = tick.tick() => {
                    if tx.send(Bytes::from_static(b": ping\n\n")).await.is_err() {
                        return;
                    }
                }
            }
        }
    });

    let mut res = Body::new(HeartbeatBody { rx }).into_response();
    let h = res.headers_mut();
    apply_security_headers(h);
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    h.insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static("no-store, no-transform"),
    );
    h.insert("x-accel-buffering", HeaderValue::from_static("no"));
    if let Ok(inst) = HeaderValue::from_str(state.identity.instance()) {
        h.insert(DESKTOP_FRONTEND_HEADER, inst);
    }
    if let Ok(pk) = HeaderValue::from_str(state.identity.public_key_b64url()) {
        h.insert(DESKTOP_FRONTEND_KEY, pk);
    }
    if let Ok(sig) = HeaderValue::from_str(&proof) {
        h.insert(DESKTOP_FRONTEND_PROOF, sig);
    }
    res
}

/// Enforces loopback `Host`, `GET`-only method, and either T3 Desktop's 32-hex
/// `x-t3code-desktop-frontend` challenge header or `Sec-Fetch-Site: same-origin` on built-in
/// overlay assets (`overlay.js`, `overlay-core.js`, fonts).
fn gate_overlay_asset(
    state: &OverlayState,
    req: &Request,
    default_path: &str,
) -> Result<(Option<String>, String), Box<Response>> {
    if !host_allowed(req.headers(), state.port()) {
        return Err(Box::new(StatusCode::FORBIDDEN.into_response()));
    }
    if *req.method() != Method::GET {
        return Err(Box::new(method_rejected(req.headers())));
    }
    let challenge = extract_challenge(req.headers());
    if challenge.is_none() && !is_same_origin_fetch(req.headers()) {
        let mut res = (StatusCode::FORBIDDEN, "Forbidden.\n").into_response();
        apply_security_headers(res.headers_mut());
        return Err(Box::new(res));
    }
    let path_and_query = req
        .uri()
        .path_and_query()
        .map_or(default_path, |pq| pq.as_str())
        .to_owned();
    Ok((challenge, path_and_query))
}

/// Handles `GET /__mixtape__/overlay.js`: serves the Shadow-DOM overlay JS with the ephemeral
/// per-process API bearer token and exact loopback API base injected in memory only.
///
/// Requires loopback `Host` AND either T3 Desktop's 32-hex `x-t3code-desktop-frontend`
/// challenge header or `Sec-Fetch-Site: same-origin` (stopping cross-origin `<script>`
/// inclusion from stealing the ephemeral API token).
pub(crate) async fn handle_overlay_js(
    State(state): State<Arc<OverlayState>>,
    req: Request,
) -> Response {
    let (challenge, path_and_query) = match gate_overlay_asset(&state, &req, OVERLAY_SCRIPT_PATH) {
        Ok(ok) => ok,
        Err(res) => return *res,
    };
    let api_base = format!("http://127.0.0.1:{}/__mixtape__/api", state.port());
    let script = OVERLAY_JS_TEMPLATE
        .replace("__MIXTAPE_API_BASE__", &api_base)
        .replace("__MIXTAPE_API_TOKEN__", state.identity.api_token());
    let content_type = "application/javascript; charset=utf-8";
    signed_response(
        &state,
        challenge.as_deref(),
        &path_and_query,
        StatusCode::OK,
        content_type,
        script.into_bytes(),
    )
}

/// Handles `GET /__mixtape__/overlay-core.js`: serves the shared non-DOM ES module imported by
/// `/__mixtape__/overlay.js` (and reused by Herdr Desktop's `QuickJS` overlay mod).
pub(crate) async fn handle_overlay_core_js(
    State(state): State<Arc<OverlayState>>,
    req: Request,
) -> Response {
    let (challenge, path_and_query) =
        match gate_overlay_asset(&state, &req, OVERLAY_CORE_SCRIPT_PATH) {
            Ok(ok) => ok,
            Err(res) => return *res,
        };
    signed_response(
        &state,
        challenge.as_deref(),
        &path_and_query,
        StatusCode::OK,
        "application/javascript; charset=utf-8",
        OVERLAY_CORE_JS.as_bytes().to_vec(),
    )
}

/// Handles `GET /__mixtape__/fonts/alfa-slab-one.woff2`: serves the subsetted Alfa Slab One
/// webfont (`font/woff2`) for the Shadow-DOM drawer wordmark.
///
/// Requires loopback `Host` AND either T3 Desktop's 32-hex `x-t3code-desktop-frontend`
/// challenge header or `Sec-Fetch-Site: same-origin`, returning an ML-DSA-44 signed response
/// when challenged.
pub(crate) async fn handle_overlay_font(
    State(state): State<Arc<OverlayState>>,
    req: Request,
) -> Response {
    let (challenge, path_and_query) = match gate_overlay_asset(&state, &req, OVERLAY_FONT_PATH) {
        Ok(ok) => ok,
        Err(res) => return *res,
    };
    signed_response(
        &state,
        challenge.as_deref(),
        &path_and_query,
        StatusCode::OK,
        "font/woff2",
        ALFA_SLAB_ONE_WOFF2.to_vec(),
    )
}

/// Fallback reverse proxy for stock T3 Code UI assets (`GET /*`).
pub(crate) async fn handle_proxy(State(state): State<Arc<OverlayState>>, req: Request) -> Response {
    if !host_allowed(req.headers(), state.port()) {
        return StatusCode::FORBIDDEN.into_response();
    }
    if *req.method() != Method::GET {
        return method_rejected(req.headers());
    }
    let path = req.uri().path().to_owned();
    if let Err(status) = validate_proxy_path(&path) {
        return status.into_response();
    }
    let path_and_query = req
        .uri()
        .path_and_query()
        .map_or("/", |pq| pq.as_str())
        .to_owned();
    let challenge = extract_challenge(req.headers());
    let accept = req
        .headers()
        .get(header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("*/*")
        .to_owned();

    let upstream = match fetch_upstream(&state, &path_and_query, &accept).await {
        Ok(u) => u,
        Err(msg) => {
            return signed_response(
                &state,
                challenge.as_deref(),
                &path_and_query,
                StatusCode::BAD_GATEWAY,
                "text/plain; charset=utf-8",
                format!("{msg}\n").into_bytes(),
            );
        }
    };

    let (status, content_type, mut body) = upstream;
    // Inject into any 200 text/html SPA document carrying `</body>` (including deep routes).
    if status == StatusCode::OK
        && is_html(&content_type)
        && let Ok(html) = std::str::from_utf8(&body)
        && html.to_ascii_lowercase().contains("</body>")
    {
        body = inject_overlay_script(html).into_bytes();
    }

    signed_response(
        &state,
        challenge.as_deref(),
        &path_and_query,
        status,
        &content_type,
        body,
    )
}

fn method_rejected(headers: &HeaderMap) -> Response {
    if headers.contains_key(DESKTOP_FRONTEND_HEADER) {
        StatusCode::NOT_FOUND.into_response()
    } else {
        (
            StatusCode::METHOD_NOT_ALLOWED,
            [(header::ALLOW, "GET")],
            "Only GET requests are allowed.\n",
        )
            .into_response()
    }
}

enum FetchError {
    Connect(String),
    Rejected(String),
}

async fn fetch_upstream(
    state: &OverlayState,
    path_and_query: &str,
    accept: &str,
) -> Result<(StatusCode, String, Vec<u8>), String> {
    let deadline = tokio::time::Instant::now() + state.startup_retry_budget;
    let mut shutdown = state.shutdown_tx.subscribe();
    let mut backoff = Duration::from_millis(100);
    let mut attempt = 0usize;

    loop {
        let origin_res = if attempt == 0 {
            state.upstream.get()
        } else {
            state.upstream.reload()
        };
        attempt += 1;

        let retry_err = match origin_res {
            Ok(origin) => {
                match fetch_once(
                    &state.http,
                    &origin,
                    path_and_query,
                    accept,
                    state.max_bytes,
                )
                .await
                {
                    Ok(res) => return Ok(res),
                    Err(FetchError::Rejected(msg)) => return Err(msg),
                    Err(FetchError::Connect(err)) => {
                        // T3 Code may have restarted on a new port; try a changed origin once
                        // immediately before entering the cold-start retry backoff.
                        if attempt == 1
                            && let Ok(fresh_origin) = state.upstream.reload()
                            && fresh_origin != origin
                        {
                            match fetch_once(
                                &state.http,
                                &fresh_origin,
                                path_and_query,
                                accept,
                                state.max_bytes,
                            )
                            .await
                            {
                                Ok(res) => return Ok(res),
                                Err(FetchError::Rejected(msg)) => return Err(msg),
                                Err(FetchError::Connect(err2)) => err2,
                            }
                        } else {
                            err
                        }
                    }
                }
            }
            Err(err) => err,
        };

        let now = tokio::time::Instant::now();
        let Some(remaining) = deadline.checked_duration_since(now) else {
            return Err(retry_err);
        };
        if remaining.is_zero() {
            return Err(retry_err);
        }
        let sleep_for = backoff.min(remaining);
        backoff = (backoff + Duration::from_millis(50)).min(Duration::from_millis(250));

        tokio::select! {
            _ = shutdown.recv() => return Err(retry_err),
            () = tokio::time::sleep(sleep_for) => {}
        }
    }
}

async fn fetch_once(
    http: &reqwest::Client,
    origin: &str,
    path_and_query: &str,
    accept: &str,
    max_bytes: usize,
) -> Result<(StatusCode, String, Vec<u8>), FetchError> {
    let target = format!("{origin}{path_and_query}");
    let mut resp = http
        .get(&target)
        .timeout(Duration::from_secs(20))
        .header(header::ACCEPT, accept)
        .header(header::ACCEPT_ENCODING, "identity")
        .send()
        .await
        .map_err(|e| {
            let is_connect = e.is_connect();
            let msg = format!("Couldn't reach stock T3 Code UI: {}", e.without_url());
            if is_connect {
                FetchError::Connect(msg)
            } else {
                FetchError::Rejected(msg)
            }
        })?;

    // Fail closed if upstream ignored `Accept-Encoding: identity` so we never sign and serve
    // raw compressed bytes without `Content-Encoding`.
    for enc in resp.headers().get_all(header::CONTENT_ENCODING) {
        let Ok(val) = enc.to_str() else {
            return Err(FetchError::Rejected(
                "Upstream returned unreadable Content-Encoding.".to_owned(),
            ));
        };
        let trimmed = val.trim();
        if !trimmed.is_empty() && !trimmed.eq_ignore_ascii_case("identity") {
            return Err(FetchError::Rejected(format!(
                "Upstream returned unsupported Content-Encoding {trimmed:?}."
            )));
        }
    }

    if resp.content_length().is_some_and(|n| n > max_bytes as u64) {
        return Err(FetchError::Rejected(
            "Upstream response exceeded size limit.".to_owned(),
        ));
    }

    let status = StatusCode::from_u16(resp.status().as_u16()).unwrap_or(StatusCode::BAD_GATEWAY);
    let content_type = resp
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_owned();

    let mut body = Vec::new();
    while let Some(chunk) = resp.chunk().await.map_err(|e| {
        FetchError::Rejected(format!(
            "Couldn't read stock T3 Code UI response: {}",
            e.without_url()
        ))
    })? {
        if body.len().saturating_add(chunk.len()) > max_bytes {
            return Err(FetchError::Rejected(
                "Upstream response exceeded size limit.".to_owned(),
            ));
        }
        body.extend_from_slice(&chunk);
    }

    Ok((status, content_type, body))
}

fn is_html(content_type: &str) -> bool {
    content_type
        .split(';')
        .next()
        .is_some_and(|mime| mime.trim().eq_ignore_ascii_case("text/html"))
}

/// Injects the single `<script type="module" src="/__mixtape__/overlay.js"></script>` tag
/// immediately before the closing `</body>` tag (case-insensitive), or appends it if absent.
#[must_use]
pub fn inject_overlay_script(html: &str) -> String {
    if html.contains(OVERLAY_SCRIPT_PATH) {
        return html.to_owned();
    }
    let lower = html.to_ascii_lowercase();
    if let Some(pos) = lower.rfind("</body>") {
        let mut out = String::with_capacity(html.len() + OVERLAY_SCRIPT_TAG.len() + 1);
        out.push_str(&html[..pos]);
        out.push_str(OVERLAY_SCRIPT_TAG);
        out.push('\n');
        out.push_str(&html[pos..]);
        out
    } else {
        format!("{html}\n{OVERLAY_SCRIPT_TAG}\n")
    }
}

fn signed_response(
    state: &OverlayState,
    challenge: Option<&str>,
    url: &str,
    status: StatusCode,
    content_type: &str,
    body: Vec<u8>,
) -> Response {
    let proof = challenge.and_then(|c| {
        state
            .identity
            .sign_response(c, url, status.as_u16(), content_type, &body)
            .ok()
    });
    let mut res = (status, body).into_response();
    let h = res.headers_mut();
    apply_security_headers(h);
    if !content_type.is_empty()
        && let Ok(ct) = HeaderValue::from_str(content_type)
    {
        h.insert(header::CONTENT_TYPE, ct);
    }
    if let Some(proof) = proof {
        if let Ok(inst) = HeaderValue::from_str(state.identity.instance()) {
            h.insert(DESKTOP_FRONTEND_HEADER, inst);
        }
        if let Ok(sig) = HeaderValue::from_str(&proof) {
            h.insert(DESKTOP_FRONTEND_PROOF, sig);
        }
    }
    res
}

struct HeartbeatBody {
    rx: mpsc::Receiver<Bytes>,
}

impl http_body::Body for HeartbeatBody {
    type Data = Bytes;
    type Error = std::convert::Infallible;

    fn poll_frame(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<http_body::Frame<Bytes>, Self::Error>>> {
        self.rx
            .poll_recv(cx)
            .map(|chunk| chunk.map(|b| Ok(http_body::Frame::data(b))))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn injects_single_script_tag_before_closing_body() {
        let html = "<!doctype html><html><body><div id=\"root\"></div></body></html>";
        let injected = inject_overlay_script(html);
        assert!(injected.contains(
            "<div id=\"root\"></div><script type=\"module\" src=\"/__mixtape__/overlay.js\"></script>\n</body>"
        ));
        assert_eq!(inject_overlay_script(&injected), injected);
    }

    #[test]
    fn recognizes_dev_proxied_prefixes_and_blocks_normalization_bypasses() {
        for p in [
            "/api",
            "/api/v1",
            "/API/v1",
            "/oauth/cb",
            "/.well-known/openid",
            "/ws",
            "/mcp/test",
            "/%61pi/threads",
            "/%77s",
            "/@t3code/desktop-frontend",
            "/__mixtape__/api/status",
            "/__mixtape__/api/board",
            "/__mixtape__/api/board/action",
            "/__mixtape__/api/board/preview/att_1.html",
            "/__mixtape__/api/board/preview-grant/att_1.html",
            "/__mixtape__/board-preview/~1700000300.abc/att_1.html",
        ] {
            assert_eq!(
                validate_proxy_path(p),
                Err(StatusCode::NOT_FOUND),
                "expected 404 for {p}"
            );
        }
        for p in [
            "/x/../api/threads",
            "//api/threads",
            "/./api/threads",
            "/%2e%2e/api/threads",
            "/foo%2fbar",
            "/foo\\bar",
            "/%zz",
        ] {
            assert_eq!(
                validate_proxy_path(p),
                Err(StatusCode::BAD_REQUEST),
                "expected 400 for {p}"
            );
        }
        for ok in [
            "/",
            "/index.html",
            "/threads/abc-123",
            "/assets/app.js",
            "/apiv2",
        ] {
            assert_eq!(validate_proxy_path(ok), Ok(()), "expected Ok for {ok}");
        }
    }
}
