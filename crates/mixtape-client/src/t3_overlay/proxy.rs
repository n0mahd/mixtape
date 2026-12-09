//! Signed reverse proxy implementing T3 Code's `View → Use Custom Frontend…` URL protocol.
//!
//! - `GET /@t3code/desktop-frontend`: ML-DSA-44 signed handshake + 15-second SSE heartbeat.
//! - `GET /__mixtape__/overlay.js`: ML-DSA-44 signed Shadow-DOM overlay bundle carrying the
//!   per-process ephemeral API bearer token in memory only.
//! - `GET /*`: proxies stock T3 UI assets from `server-runtime.json`'s `origin`, injects
//!   `<script type="module" src="/__mixtape__/overlay.js"></script>` once right before
//!   `</body>` on `index.html`, and signs every response with ML-DSA-44.
//! - Rejects non-GET requests and T3 backend-proxied prefixes (`/api`, `/oauth`,
//!   `/.well-known`, `/ws`, `/mcp`) cleanly.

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
/// Maximum buffered response size (`DESKTOP_FRONTEND_MAX_BYTES = 64 MiB` in T3 Code).
pub const DESKTOP_FRONTEND_MAX_BYTES: usize = 64 * 1024 * 1024;
/// Overlay script path injected into T3's `index.html`.
pub const OVERLAY_SCRIPT_PATH: &str = "/__mixtape__/overlay.js";

const OVERLAY_SCRIPT_TAG: &str =
    "<script type=\"module\" src=\"/__mixtape__/overlay.js\"></script>";
const OVERLAY_JS_TEMPLATE: &str = include_str!("../../assets/t3-overlay/overlay.js");

/// Prefixes T3 Desktop routes directly to its backend (`DEV_PROXIED_PATH_PREFIXES` in `devProxy.ts`).
const DEV_PROXIED_PATH_PREFIXES: &[&str] = &["/api", "/oauth", "/.well-known", "/ws", "/mcp"];

/// Returns true if `pathname` is one of T3's backend-proxied prefixes.
#[must_use]
pub fn is_dev_proxied_path(pathname: &str) -> bool {
    DEV_PROXIED_PATH_PREFIXES.iter().any(|prefix| {
        pathname == *prefix
            || pathname
                .strip_prefix(prefix)
                .is_some_and(|rest| rest.starts_with('/'))
    })
}

/// Extracts and validates the 32-hex T3 Desktop challenge header, if present.
fn extract_challenge(headers: &HeaderMap) -> Option<String> {
    let val = headers.get(DESKTOP_FRONTEND_HEADER)?.to_str().ok()?;
    crypto::valid_challenge(val).then(|| val.to_owned())
}

/// Handles `GET /@t3code/desktop-frontend`: signed handshake + 15-second SSE keepalive stream.
pub(crate) async fn handle_watch(
    State(state): State<Arc<OverlayState>>,
    headers: HeaderMap,
) -> Response {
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

/// Handles `GET /__mixtape__/overlay.js`: serves the Shadow-DOM overlay JS with the ephemeral
/// per-process API bearer token and exact loopback API base injected in memory only.
pub(crate) async fn handle_overlay_js(
    State(state): State<Arc<OverlayState>>,
    req: Request,
) -> Response {
    if *req.method() != Method::GET {
        return method_rejected(req.headers());
    }
    let challenge = extract_challenge(req.headers());
    let path_and_query = req
        .uri()
        .path_and_query()
        .map_or(OVERLAY_SCRIPT_PATH, |pq| pq.as_str())
        .to_owned();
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

/// Fallback reverse proxy for stock T3 Code UI assets (`GET /*`).
pub(crate) async fn handle_proxy(State(state): State<Arc<OverlayState>>, req: Request) -> Response {
    if *req.method() != Method::GET {
        return method_rejected(req.headers());
    }
    let path = req.uri().path().to_owned();
    if is_dev_proxied_path(&path) || path == DESKTOP_FRONTEND_WATCH_PATH {
        return StatusCode::NOT_FOUND.into_response();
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
    if body.len() > DESKTOP_FRONTEND_MAX_BYTES {
        return signed_response(
            &state,
            challenge.as_deref(),
            &path_and_query,
            StatusCode::BAD_GATEWAY,
            "text/plain; charset=utf-8",
            b"Upstream response exceeded 64 MiB limit.\n".to_vec(),
        );
    }

    if status == StatusCode::OK
        && is_html(&content_type)
        && (path == "/" || path == "/index.html")
        && let Ok(html) = std::str::from_utf8(&body)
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
    // T3's devProxy plugin returns 404 when a T3 challenge header is present; plain callers get 405.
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

async fn fetch_upstream(
    state: &OverlayState,
    path_and_query: &str,
    accept: &str,
) -> Result<(StatusCode, String, Vec<u8>), String> {
    let origin = state.upstream.get()?;
    match fetch_once(&state.http, &origin, path_and_query, accept).await {
        Ok(res) => Ok(res),
        Err(first_err) => {
            // T3 Code may have restarted on a new port; re-read server-runtime.json once.
            if let Ok(fresh_origin) = state.upstream.reload()
                && fresh_origin != origin
            {
                return fetch_once(&state.http, &fresh_origin, path_and_query, accept).await;
            }
            Err(first_err)
        }
    }
}

async fn fetch_once(
    http: &reqwest::Client,
    origin: &str,
    path_and_query: &str,
    accept: &str,
) -> Result<(StatusCode, String, Vec<u8>), String> {
    let target = format!("{origin}{path_and_query}");
    let resp = http
        .get(&target)
        .timeout(Duration::from_secs(20))
        .header(header::ACCEPT, accept)
        .header(header::ACCEPT_ENCODING, "identity")
        .send()
        .await
        .map_err(|e| format!("Couldn't reach stock T3 Code UI: {}", e.without_url()))?;

    let status = StatusCode::from_u16(resp.status().as_u16()).unwrap_or(StatusCode::BAD_GATEWAY);
    let content_type = resp
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_owned();
    let bytes = resp.bytes().await.map_err(|e| {
        format!(
            "Couldn't read stock T3 Code UI response: {}",
            e.without_url()
        )
    })?;
    Ok((status, content_type, bytes.to_vec()))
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
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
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
        // Idempotent: never injects twice.
        assert_eq!(inject_overlay_script(&injected), injected);
    }

    #[test]
    fn recognizes_dev_proxied_prefixes_exactly() {
        for p in [
            "/api",
            "/api/v1",
            "/oauth/cb",
            "/.well-known/openid",
            "/ws",
            "/mcp/test",
        ] {
            assert!(is_dev_proxied_path(p), "{p}");
        }
        for p in [
            "/",
            "/index.html",
            "/assets/app.js",
            "/apiv2",
            "/__mixtape__/overlay.js",
        ] {
            assert!(!is_dev_proxied_path(p), "{p}");
        }
    }
}
