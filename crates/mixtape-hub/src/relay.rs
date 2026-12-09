//! Self-hostable zero-trust reverse-tunnel relay server (`mxtp relay`).
//!
//! Authenticates hubs by constant-time SHA-256 token hash mapped to an exact allowed
//! `<subdomain>` slug, routes incoming `Host: <subdomain>.<domain>` requests over the
//! active outbound WebSocket tunnel, and streams HTTP/SSE responses back untouched.
//!
//! The relay never inspects or modifies passkey sessions, signed update manifests, or MCP
//! secrets. Front it with TLS termination (Caddy, nginx, or Cloudflare).

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::pin::Pin;
use std::sync::atomic::{AtomicU32, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};
use std::time::{Duration, Instant};

use axum::body::Body;
use axum::extract::{Request, State};
use axum::http::{HeaderMap, HeaderName, HeaderValue, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use bytes::Bytes;
use futures_util::Stream;
use http_body_util::BodyExt as _;
use serde::Deserialize;
use sha2::{Digest as _, Sha256};
use subtle::ConstantTimeEq as _;
use tokio::net::TcpListener;
use tokio::sync::{OwnedSemaphorePermit, Semaphore, mpsc, oneshot, watch};

use crate::tunnel_ws::{
    BODY_CHUNK_SIZE, HEALTH_PATH, MAX_TOKEN_BYTES, ReqHead, ResHead, SUBDOMAIN_HEADER, TUNNEL_PATH,
    TunnelFrame, WsEvent, accept_key, filter_request_headers, filter_response_headers,
    header_contains_token, is_valid_subdomain, split_ws,
};

/// Default loopback bind address for `mxtp relay`.
pub const DEFAULT_RELAY_BIND: &str = "127.0.0.1:8443";
/// Default maximum forwarded request body size (64 MiB).
pub const DEFAULT_MAX_BODY_BYTES: usize = 64 * 1024 * 1024;
/// Default maximum concurrent streams per connected hub.
pub const DEFAULT_MAX_STREAMS: usize = 128;
/// Outbound WebSocket frame queue per hub tunnel.
const WS_OUTBOX_CAP: usize = 256;
/// Per-stream response body chunk queue depth.
const RES_BODY_CAP: usize = 32;

pub const USAGE: &str = "usage: mxtp relay --domain <domain> --tokens-file <path> [--bind <addr>] [--max-body-mb <N>] [--max-streams <N>]
       mxtp relay hash-token

Options:
  --bind <addr>          TCP address to listen on (default: 127.0.0.1:8443)
  --domain <domain>      Base domain routed as <subdomain>.<domain> (e.g. hub.example.com)
  --tokens-file <path>   TOML file mapping subdomain slugs to SHA-256 token digests
  --max-body-mb <N>      Maximum request body size in MiB (default: 64)
  --max-streams <N>      Maximum concurrent requests per hub tunnel (default: 128)

Subcommands:
  hash-token             Read a raw token from stdin or a hidden prompt and print sha256:<hex>";

/// Verdict of constant-time tunnel token verification.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum AuthVerdict {
    /// Token matches the requested subdomain slug.
    Authorized,
    /// Token is valid for a different subdomain (subdomain hijack attempt).
    WrongSubdomain,
    /// Token does not match any configured subdomain.
    Unauthorized,
}

/// Constant-time lookup table mapping allowed subdomain slugs to SHA-256 token digests.
#[derive(Clone, Debug)]
pub struct TokenStore {
    entries: Vec<(String, [u8; 32])>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct TokensFile {
    subdomains: HashMap<String, String>,
}

/// Computes `sha256:<64-lowercase-hex>` for a raw tunnel bearer token.
#[must_use]
pub fn hash_token_hex(raw: &str) -> String {
    let digest: [u8; 32] = Sha256::digest(raw.as_bytes()).into();
    let mut out = String::with_capacity(7 + 64);
    out.push_str("sha256:");
    for b in digest {
        use std::fmt::Write as _;
        let _ = write!(&mut out, "{b:02x}");
    }
    out
}

/// Parses a 64-character hex SHA-256 digest (with optional `sha256:` prefix).
///
/// # Errors
/// Invalid length or non-hex characters.
pub fn parse_sha256_hex(raw: &str) -> Result<[u8; 32], String> {
    let hex = raw.trim().strip_prefix("sha256:").unwrap_or(raw.trim());
    if hex.len() != 64 || !hex.is_ascii() {
        return Err(format!(
            "expected a 64-character hex SHA-256 digest (optionally prefixed with sha256:), got {} chars",
            hex.len()
        ));
    }
    let mut out = [0u8; 32];
    for (i, slot) in out.iter_mut().enumerate() {
        let pair = &hex[i * 2..i * 2 + 2];
        *slot = u8::from_str_radix(pair, 16)
            .map_err(|_| format!("invalid hex byte {pair:?} in SHA-256 digest"))?;
    }
    Ok(out)
}

impl TokenStore {
    /// Builds a [`TokenStore`] from `(subdomain, raw_hex_digest)` pairs.
    ///
    /// # Errors
    /// Invalid subdomain slug, duplicate slug, or malformed SHA-256 digest.
    pub fn from_digests<I, K, V>(pairs: I) -> Result<Self, String>
    where
        I: IntoIterator<Item = (K, V)>,
        K: Into<String>,
        V: AsRef<str>,
    {
        let mut entries = Vec::new();
        let mut seen = std::collections::HashSet::new();
        for (slug, digest_str) in pairs {
            let slug = slug.into();
            if !is_valid_subdomain(&slug) {
                return Err(format!(
                    "invalid subdomain {slug:?} in tokens file (must be 1-63 lowercase letters, digits, or hyphens)"
                ));
            }
            if !seen.insert(slug.clone()) {
                return Err(format!("duplicate subdomain {slug:?} in tokens file"));
            }
            let digest = parse_sha256_hex(digest_str.as_ref())
                .map_err(|e| format!("subdomain {slug:?}: {e}"))?;
            entries.push((slug, digest));
        }
        Ok(Self { entries })
    }

    /// Loads a [`TokenStore`] from a `tokens.toml` file (`[subdomains]` table).
    ///
    /// # Errors
    /// Unreadable file, invalid TOML, invalid subdomain, or invalid SHA-256 hash.
    pub fn load(path: &Path) -> Result<Self, String> {
        let meta = std::fs::metadata(path)
            .map_err(|e| format!("can't read tokens file {}: {e}", path.display()))?;
        let mode = meta.permissions().mode() & 0o777;
        if mode & 0o077 != 0 {
            tracing::warn!(
                "tokens file {} has permissions {:04o} (recommend chmod 600)",
                path.display(),
                mode
            );
        }
        let text = std::fs::read_to_string(path)
            .map_err(|e| format!("can't read tokens file {}: {e}", path.display()))?;
        let parsed: TokensFile = toml::from_str(&text)
            .map_err(|e| format!("{} isn't valid tokens TOML: {e}", path.display()))?;
        Self::from_digests(parsed.subdomains)
    }

    /// Verifies `presented_token` for `requested_subdomain` in constant time across all
    /// configured entries so callers cannot distinguish unknown tokens by timing and one
    /// hub can never hijack another hub's subdomain.
    #[must_use]
    pub fn verify(&self, requested_subdomain: &str, presented_token: &str) -> AuthVerdict {
        if presented_token.is_empty() || presented_token.len() > MAX_TOKEN_BYTES {
            return AuthVerdict::Unauthorized;
        }
        let presented: [u8; 32] = Sha256::digest(presented_token.as_bytes()).into();
        let mut authorized = false;
        let mut wrong_subdomain = false;
        for (slug, digest) in &self.entries {
            if bool::from(digest.ct_eq(&presented)) {
                if slug == requested_subdomain {
                    authorized = true;
                } else {
                    wrong_subdomain = true;
                }
            }
        }
        if authorized {
            AuthVerdict::Authorized
        } else if wrong_subdomain {
            AuthVerdict::WrongSubdomain
        } else {
            AuthVerdict::Unauthorized
        }
    }

    /// Number of configured subdomains.
    #[must_use]
    pub fn len(&self) -> usize {
        self.entries.len()
    }

    /// Returns true if no subdomains are configured.
    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.entries.is_empty()
    }
}

/// Validated runtime configuration for `mxtp relay`.
#[derive(Clone, Debug)]
pub struct RelayConfig {
    pub domain: String,
    pub tokens: TokenStore,
    pub max_body_bytes: usize,
    pub max_streams_per_hub: usize,
    pub response_header_timeout: Duration,
    pub request_body_idle_timeout: Duration,
    pub request_body_total_timeout: Duration,
    pub ping_interval: Duration,
    pub pong_timeout: Duration,
}

impl RelayConfig {
    /// Creates a [`RelayConfig`] with production defaults.
    ///
    /// # Errors
    /// Invalid base domain.
    pub fn new(domain: &str, tokens: TokenStore) -> Result<Self, String> {
        let domain = normalize_domain(domain)?;
        Ok(Self {
            domain,
            tokens,
            max_body_bytes: DEFAULT_MAX_BODY_BYTES,
            max_streams_per_hub: DEFAULT_MAX_STREAMS,
            response_header_timeout: Duration::from_secs(60),
            request_body_idle_timeout: Duration::from_secs(30),
            request_body_total_timeout: Duration::from_secs(300),
            ping_interval: Duration::from_secs(20),
            pong_timeout: Duration::from_secs(10),
        })
    }
}

fn normalize_domain(raw: &str) -> Result<String, String> {
    let d = raw.trim().trim_matches('.').to_ascii_lowercase();
    if d.is_empty()
        || !d.contains('.')
        || d.len() > 253
        || !d
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'.' || b == b'-')
    {
        return Err(format!(
            "domain {raw:?} must be a valid DNS domain name (such as hub.example.com)"
        ));
    }
    Ok(d)
}

/// Extracts and lowercases the single `<subdomain>` label from a `Host` header for
/// `base_domain`. Enforces ASCII input, valid optional `:u16` port, at most one trailing
/// dot, and RFC 1123 single-label rules.
fn subdomain_from_host(host_header: &str, base_domain: &str) -> Option<String> {
    if !host_header.is_ascii() {
        return None;
    }
    let trimmed = host_header.trim();
    if trimmed.is_empty() || trimmed.bytes().any(|b| b.is_ascii_control() || b == b' ') {
        return None;
    }
    let host_no_port = if let Some((h, port_str)) = trimmed.split_once(':') {
        if port_str.is_empty()
            || !port_str.bytes().all(|b| b.is_ascii_digit())
            || port_str.parse::<u16>().is_err()
        {
            return None;
        }
        h
    } else {
        trimmed
    };
    // Allow at most one trailing DNS root dot; reject double dots like `example.com..`.
    let host = host_no_port.strip_suffix('.').unwrap_or(host_no_port);
    if host.ends_with('.') {
        return None;
    }
    let suffix_len = base_domain.len() + 1;
    if host.len() <= suffix_len {
        return None;
    }
    let split_at = host.len() - suffix_len;
    let (prefix, suffix) = host.split_at(split_at);
    if !suffix.starts_with('.') || !suffix[1..].eq_ignore_ascii_case(base_domain) {
        return None;
    }
    let slug = prefix.to_ascii_lowercase();
    is_valid_subdomain(&slug).then_some(slug)
}

enum RelayOutbound {
    Binary(Vec<u8>),
    Ping(Vec<u8>),
    Pong(Vec<u8>),
    Close,
}

struct StreamSink {
    head_tx: Option<oneshot::Sender<Result<ResHead, String>>>,
    body_tx: mpsc::Sender<Result<Bytes, io::Error>>,
}

struct ActiveTunnel {
    conn_id: u64,
    next_stream_id: AtomicU32,
    out_tx: mpsc::Sender<RelayOutbound>,
    streams: Mutex<HashMap<u32, StreamSink>>,
    permits: Arc<Semaphore>,
    close_tx: watch::Sender<bool>,
}

impl ActiveTunnel {
    fn alloc_stream_id(&self) -> u32 {
        loop {
            let id = self.next_stream_id.fetch_add(1, Ordering::Relaxed);
            if id != 0 {
                return id;
            }
        }
    }

    fn remove_stream(&self, id: u32) -> Option<StreamSink> {
        self.streams
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .remove(&id)
    }

    fn fail_all(&self, reason: &str) {
        let drained: Vec<_> = self
            .streams
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .drain()
            .collect();
        for (_, mut sink) in drained {
            if let Some(tx) = sink.head_tx.take() {
                let _ = tx.send(Err(reason.to_owned()));
            }
            let _ = sink
                .body_tx
                .try_send(Err(io::Error::new(io::ErrorKind::BrokenPipe, reason)));
        }
    }
}

struct RelayState {
    config: RelayConfig,
    tunnels: Mutex<HashMap<String, Arc<ActiveTunnel>>>,
    next_conn_id: AtomicU64,
}

impl RelayState {
    fn new(config: RelayConfig) -> Self {
        Self {
            config,
            tunnels: Mutex::new(HashMap::new()),
            next_conn_id: AtomicU64::new(1),
        }
    }

    fn get_tunnel(&self, subdomain: &str) -> Option<Arc<ActiveTunnel>> {
        self.tunnels
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .get(subdomain)
            .cloned()
    }

    fn register_tunnel(&self, subdomain: &str, tunnel: Arc<ActiveTunnel>) {
        let prev = self
            .tunnels
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .insert(subdomain.to_owned(), tunnel);
        if let Some(old) = prev {
            let _ = old.close_tx.send(true);
            let _ = old.out_tx.try_send(RelayOutbound::Close);
            old.fail_all("superseded by new hub connection");
        }
    }

    fn unregister_if_same(&self, subdomain: &str, conn_id: u64) {
        let mut map = self
            .tunnels
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if map.get(subdomain).is_some_and(|t| t.conn_id == conn_id) {
            map.remove(subdomain);
        }
    }
}

/// Builds the Axum router for [`serve`].
fn router(state: Arc<RelayState>) -> axum::Router {
    axum::Router::new()
        .fallback(handle_request)
        .with_state(state)
}

/// Serves the relay on `listener` until `shutdown` transitions to `true`.
///
/// # Errors
/// Axum server error.
pub async fn serve(
    listener: TcpListener,
    config: RelayConfig,
    mut shutdown: watch::Receiver<bool>,
) -> Result<(), String> {
    let state = Arc::new(RelayState::new(config));
    let app = router(Arc::clone(&state));
    let res = axum::serve(listener, app)
        .with_graceful_shutdown(async move {
            let _ = shutdown.wait_for(|v| *v).await;
        })
        .await
        .map_err(|e| e.to_string());

    // Close any open hub tunnels cleanly on relay shutdown.
    let active: Vec<Arc<ActiveTunnel>> = state
        .tunnels
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .drain()
        .map(|(_, t)| t)
        .collect();
    for t in active {
        let _ = t.close_tx.send(true);
        let _ = t.out_tx.try_send(RelayOutbound::Close);
        t.fail_all("relay shutting down");
    }
    res
}

async fn handle_request(State(state): State<Arc<RelayState>>, req: Request) -> Response {
    let path = req.uri().path();
    if path == HEALTH_PATH {
        return (StatusCode::OK, "ok\n").into_response();
    }
    if path == TUNNEL_PATH {
        return handle_tunnel_upgrade(&state, req);
    }
    forward_http(state, req).await
}

fn bearer_token(headers: &HeaderMap) -> Option<&str> {
    let val = headers.get(header::AUTHORIZATION)?.to_str().ok()?;
    val.strip_prefix("Bearer ").map(str::trim)
}

fn handle_tunnel_upgrade(state: &Arc<RelayState>, req: Request) -> Response {
    if req.method() != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "expected GET").into_response();
    }
    let Some(slug) = req
        .headers()
        .get(SUBDOMAIN_HEADER)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .map(str::to_owned)
    else {
        return (StatusCode::BAD_REQUEST, "missing subdomain header").into_response();
    };
    if !is_valid_subdomain(&slug) {
        return (StatusCode::BAD_REQUEST, "invalid subdomain").into_response();
    }
    let Some(token) = bearer_token(req.headers()) else {
        return (StatusCode::UNAUTHORIZED, "missing bearer token").into_response();
    };
    match state.config.tokens.verify(&slug, token) {
        AuthVerdict::Authorized => {}
        AuthVerdict::WrongSubdomain => {
            tracing::warn!("rejected tunnel auth: token not authorized for subdomain {slug:?}");
            return (
                StatusCode::FORBIDDEN,
                "token is not authorized for this subdomain",
            )
                .into_response();
        }
        AuthVerdict::Unauthorized => {
            tracing::warn!("rejected tunnel auth: invalid token for subdomain {slug:?}");
            return (StatusCode::UNAUTHORIZED, "invalid tunnel token").into_response();
        }
    }

    let is_ws = req
        .headers()
        .get(header::UPGRADE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.eq_ignore_ascii_case("websocket"));
    let has_conn_upgrade = req
        .headers()
        .get_all(header::CONNECTION)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .any(|v| header_contains_token(v, "upgrade"));
    let has_version_13 = req
        .headers()
        .get("sec-websocket-version")
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.trim() == "13");
    let Some(ws_key) = req
        .headers()
        .get("sec-websocket-key")
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
    else {
        return (StatusCode::BAD_REQUEST, "missing Sec-WebSocket-Key").into_response();
    };
    if !is_ws || !has_conn_upgrade || !has_version_13 {
        return (StatusCode::BAD_REQUEST, "invalid WebSocket upgrade headers").into_response();
    }

    let accept = accept_key(&ws_key);
    let on_upgrade = hyper::upgrade::on(req);
    let state_clone = Arc::clone(state);
    let slug_clone = slug.clone();
    tokio::spawn(async move {
        match on_upgrade.await {
            Ok(upgraded) => {
                run_tunnel_connection(state_clone, slug_clone, upgraded).await;
            }
            Err(e) => {
                tracing::warn!("WebSocket upgrade failed for {slug_clone:?}: {e}");
            }
        }
    });

    Response::builder()
        .status(StatusCode::SWITCHING_PROTOCOLS)
        .header(header::UPGRADE, "websocket")
        .header(header::CONNECTION, "Upgrade")
        .header("sec-websocket-accept", accept)
        .body(Body::empty())
        .unwrap_or_else(|_| StatusCode::INTERNAL_SERVER_ERROR.into_response())
}

async fn run_tunnel_connection(
    state: Arc<RelayState>,
    subdomain: String,
    upgraded: hyper::upgrade::Upgraded,
) {
    let io = hyper_util::rt::TokioIo::new(upgraded);
    let (mut ws_rx, mut ws_tx) = split_ws(io, false);
    let (out_tx, mut out_rx) = mpsc::channel::<RelayOutbound>(WS_OUTBOX_CAP);
    let (close_tx, mut close_rx) = watch::channel(false);
    let conn_id = state.next_conn_id.fetch_add(1, Ordering::Relaxed);
    let tunnel = Arc::new(ActiveTunnel {
        conn_id,
        next_stream_id: AtomicU32::new(1),
        out_tx: out_tx.clone(),
        streams: Mutex::new(HashMap::new()),
        permits: Arc::new(Semaphore::new(state.config.max_streams_per_hub)),
        close_tx,
    });
    state.register_tunnel(&subdomain, Arc::clone(&tunnel));
    tracing::info!("hub tunnel online: {subdomain} (conn #{conn_id})");

    let writer_task = tokio::spawn(async move {
        while let Some(msg) = out_rx.recv().await {
            let res = match msg {
                RelayOutbound::Binary(bytes) => ws_tx.write_binary(&bytes).await,
                RelayOutbound::Ping(p) => ws_tx.write_ping(&p).await,
                RelayOutbound::Pong(p) => ws_tx.write_pong(&p).await,
                RelayOutbound::Close => {
                    let _ = ws_tx.write_close().await;
                    break;
                }
            };
            if res.is_err() {
                break;
            }
        }
    });

    let mut ping_tick = tokio::time::interval(state.config.ping_interval);
    ping_tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
    // Skip the immediate first tick.
    ping_tick.tick().await;
    let mut awaiting_pong: Option<PingState> = None;

    loop {
        tokio::select! {
            ev = ws_rx.next_event() => {
                match ev {
                    Ok(Some(WsEvent::Ping(p))) => {
                        let _ = out_tx.try_send(RelayOutbound::Pong(p));
                    }
                    Ok(Some(WsEvent::Pong(_))) => {
                        awaiting_pong = None;
                    }
                    Ok(Some(WsEvent::Close) | None) => break,
                    Ok(Some(WsEvent::Binary(raw))) => {
                        awaiting_pong = None;
                        let Ok(frame) = TunnelFrame::decode(&raw) else {
                            tracing::warn!("hub {subdomain:?} sent invalid tunnel frame; closing");
                            break;
                        };
                        dispatch_hub_frame(&tunnel, frame);
                    }
                    Err(e) => {
                        tracing::debug!("hub tunnel {subdomain:?} read ended: {e}");
                        break;
                    }
                }
            }
            _ = ping_tick.tick() => {
                match handle_ping_tick(
                    &out_tx,
                    &mut awaiting_pong,
                    state.config.pong_timeout,
                    Instant::now(),
                ) {
                    PingTickOutcome::Continue => {}
                    PingTickOutcome::TimedOut => {
                        tracing::warn!("hub tunnel {subdomain:?} timed out waiting for pong");
                        break;
                    }
                    PingTickOutcome::Closed => break,
                }
            }
            res = close_rx.changed() => {
                if res.is_err() || *close_rx.borrow() {
                    break;
                }
            }
        }
    }

    state.unregister_if_same(&subdomain, conn_id);
    tunnel.fail_all("hub tunnel disconnected");
    drop(tunnel);
    close_and_shutdown_writer(out_tx, writer_task, Duration::from_secs(2)).await;
    tracing::info!("hub tunnel offline: {subdomain} (conn #{conn_id})");
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct PingState {
    awaiting_since: Instant,
    sent: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum PingTickOutcome {
    Continue,
    TimedOut,
    Closed,
}

/// Evaluates one periodic heartbeat tick. Only disconnects immediately if the outbound
/// writer channel is closed; a temporarily full outbox (e.g. a sustained slow-uplink
/// upload) keeps the tunnel open and lets `pong_timeout` decide whether the peer is dead.
fn handle_ping_tick(
    out_tx: &mpsc::Sender<RelayOutbound>,
    awaiting_pong: &mut Option<PingState>,
    pong_timeout: Duration,
    now: Instant,
) -> PingTickOutcome {
    if let Some(state) = *awaiting_pong
        && now.saturating_duration_since(state.awaiting_since) >= pong_timeout
    {
        return PingTickOutcome::TimedOut;
    }
    if awaiting_pong.is_none_or(|state| !state.sent) {
        let awaiting_since = awaiting_pong.map_or(now, |state| state.awaiting_since);
        match out_tx.try_send(RelayOutbound::Ping(b"mx".to_vec())) {
            Ok(()) => {
                *awaiting_pong = Some(PingState {
                    awaiting_since,
                    sent: true,
                });
            }
            Err(mpsc::error::TrySendError::Full(_)) => {
                *awaiting_pong = Some(PingState {
                    awaiting_since,
                    sent: false,
                });
            }
            Err(mpsc::error::TrySendError::Closed(_)) => {
                return PingTickOutcome::Closed;
            }
        }
    }
    PingTickOutcome::Continue
}

/// Best-effort close frame and bounded graceful writer drain, aborting the writer task if
/// the underlying TCP socket is stalled/half-open.
async fn close_and_shutdown_writer(
    out_tx: mpsc::Sender<RelayOutbound>,
    mut writer_task: tokio::task::JoinHandle<()>,
    grace: Duration,
) {
    let _ = out_tx.try_send(RelayOutbound::Close);
    drop(out_tx);
    if tokio::time::timeout(grace, &mut writer_task).await.is_err() {
        writer_task.abort();
        let _ = writer_task.await;
    }
}

fn send_rst_only(out_tx: &mpsc::Sender<RelayOutbound>, id: u32, reason: &str) {
    if let Ok(encoded) = (TunnelFrame::Rst {
        id,
        reason: reason.to_owned(),
    })
    .encode()
    {
        let _ = out_tx.try_send(RelayOutbound::Binary(encoded));
    }
}

/// Dispatches one frame received from the hub without ever awaiting on a per-stream or
/// outbox channel: a stalled consumer resets only its own stream and never blocks the
/// shared tunnel reader loop.
fn dispatch_hub_frame(tunnel: &ActiveTunnel, frame: TunnelFrame) {
    match frame {
        TunnelFrame::ResHead { id, head } => {
            let tx = {
                let mut map = tunnel
                    .streams
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner);
                map.get_mut(&id).and_then(|s| s.head_tx.take())
            };
            if let Some(tx) = tx {
                let _ = tx.send(Ok(head));
            } else {
                send_rst_only(&tunnel.out_tx, id, "unknown stream");
            }
        }
        TunnelFrame::ResBody { id, data } => {
            let tx = {
                let map = tunnel
                    .streams
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner);
                map.get(&id).map(|s| s.body_tx.clone())
            };
            let Some(tx) = tx else {
                // If an earlier Rst was dropped when out_tx was saturated, re-signal Rst
                // immediately so the hub stops streaming into an abandoned slot.
                send_rst_only(&tunnel.out_tx, id, "unknown stream");
                return;
            };
            match tx.try_send(Ok(Bytes::from(data))) {
                Ok(()) => {}
                Err(mpsc::error::TrySendError::Full(_)) => {
                    tunnel.remove_stream(id);
                    send_rst_only(&tunnel.out_tx, id, "slow client");
                }
                Err(mpsc::error::TrySendError::Closed(_)) => {
                    tunnel.remove_stream(id);
                    send_rst_only(&tunnel.out_tx, id, "client disconnected");
                }
            }
        }
        TunnelFrame::ResEnd { id } => {
            // Removing the sink drops `body_tx`, cleanly terminating the downstream stream.
            tunnel.remove_stream(id);
        }
        TunnelFrame::Rst { id, reason } => {
            if let Some(mut sink) = tunnel.remove_stream(id) {
                if let Some(tx) = sink.head_tx.take() {
                    let _ = tx.send(Err(reason.clone()));
                }
                let _ = sink
                    .body_tx
                    .try_send(Err(io::Error::new(io::ErrorKind::BrokenPipe, reason)));
            }
        }
        TunnelFrame::ReqHead { .. } | TunnelFrame::ReqBody { .. } | TunnelFrame::ReqEnd { .. } => {}
    }
}

/// RAII cleanup guard active from the moment a stream is inserted into `tunnel.streams`
/// until ownership transfers to [`TunnelResponseStream`]. Guarantees pre-header client
/// disconnects never leak relay stream slots or hub proxy tasks.
struct StreamGuard {
    id: u32,
    tunnel: Arc<ActiveTunnel>,
    armed: bool,
}

impl StreamGuard {
    fn new(id: u32, tunnel: Arc<ActiveTunnel>) -> Self {
        Self {
            id,
            tunnel,
            armed: true,
        }
    }

    fn disarm(&mut self) {
        self.armed = false;
    }
}

impl Drop for StreamGuard {
    fn drop(&mut self) {
        if self.armed {
            send_rst(&self.tunnel, self.id, "client disconnected");
        }
    }
}

struct TunnelResponseStream {
    id: u32,
    tunnel: Arc<ActiveTunnel>,
    body_rx: mpsc::Receiver<Result<Bytes, io::Error>>,
    _permit: OwnedSemaphorePermit,
    finished: bool,
}

impl Stream for TunnelResponseStream {
    type Item = Result<Bytes, io::Error>;

    fn poll_next(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<Option<Self::Item>> {
        match self.body_rx.poll_recv(cx) {
            Poll::Ready(None) => {
                self.finished = true;
                Poll::Ready(None)
            }
            Poll::Ready(Some(item)) => Poll::Ready(Some(item)),
            Poll::Pending => Poll::Pending,
        }
    }
}

impl Drop for TunnelResponseStream {
    fn drop(&mut self) {
        if !self.finished {
            self.tunnel.remove_stream(self.id);
            if let Ok(encoded) = (TunnelFrame::Rst {
                id: self.id,
                reason: "client closed".to_owned(),
            })
            .encode()
            {
                let _ = self.tunnel.out_tx.try_send(RelayOutbound::Binary(encoded));
            }
        }
    }
}

async fn stream_request_body(
    id: u32,
    mut req_body: Body,
    tunnel: &ActiveTunnel,
    config: &RelayConfig,
) -> Result<(), (StatusCode, &'static str)> {
    let mut total_bytes: usize = 0;
    let deadline = Instant::now() + config.request_body_total_timeout;
    loop {
        let remaining = deadline.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            return Err((StatusCode::REQUEST_TIMEOUT, "request body timed out"));
        }
        let wait = config.request_body_idle_timeout.min(remaining);
        let Ok(next) = tokio::time::timeout(wait, req_body.frame()).await else {
            return Err((StatusCode::REQUEST_TIMEOUT, "request body timed out"));
        };
        let Some(frame_res) = next else {
            break;
        };
        let Ok(frame) = frame_res else {
            return Err((StatusCode::BAD_REQUEST, "failed reading request body"));
        };
        let Ok(data) = frame.into_data() else {
            continue;
        };
        total_bytes = total_bytes.saturating_add(data.len());
        if total_bytes > config.max_body_bytes {
            return Err((StatusCode::PAYLOAD_TOO_LARGE, "request body too large"));
        }
        for slice in data.chunks(BODY_CHUNK_SIZE) {
            if let Ok(encoded) = (TunnelFrame::ReqBody {
                id,
                data: slice.to_vec(),
            })
            .encode()
                && tunnel
                    .out_tx
                    .send(RelayOutbound::Binary(encoded))
                    .await
                    .is_err()
            {
                return Err((StatusCode::BAD_GATEWAY, "hub tunnel closed"));
            }
        }
    }
    if let Ok(end_encoded) = (TunnelFrame::ReqEnd { id }).encode()
        && tunnel
            .out_tx
            .send(RelayOutbound::Binary(end_encoded))
            .await
            .is_err()
    {
        return Err((StatusCode::BAD_GATEWAY, "hub tunnel closed"));
    }
    Ok(())
}

fn send_rst(tunnel: &ActiveTunnel, id: u32, reason: &str) {
    tunnel.remove_stream(id);
    send_rst_only(&tunnel.out_tx, id, reason);
}

fn build_tunnel_response(
    id: u32,
    tunnel: Arc<ActiveTunnel>,
    permit: OwnedSemaphorePermit,
    res_head: &ResHead,
    body_rx: mpsc::Receiver<Result<Bytes, io::Error>>,
) -> Response {
    let status = StatusCode::from_u16(res_head.status).unwrap_or(StatusCode::BAD_GATEWAY);
    let mut builder = Response::builder().status(status);
    for (k, v) in filter_response_headers(&res_head.headers) {
        if let (Ok(name), Ok(val)) = (
            HeaderName::from_bytes(k.as_bytes()),
            HeaderValue::from_str(&v),
        ) {
            builder = builder.header(name, val);
        }
    }
    let stream = TunnelResponseStream {
        id,
        tunnel,
        body_rx,
        _permit: permit,
        finished: false,
    };
    builder
        .body(Body::from_stream(stream))
        .unwrap_or_else(|_| StatusCode::BAD_GATEWAY.into_response())
}

fn single_host_header(headers: &HeaderMap) -> Result<&str, (StatusCode, &'static str)> {
    let mut all = headers.get_all(header::HOST).iter();
    let Some(first) = all.next() else {
        return Err((StatusCode::BAD_REQUEST, "missing Host header"));
    };
    if all.next().is_some() {
        return Err((StatusCode::BAD_REQUEST, "multiple Host headers"));
    }
    first
        .to_str()
        .map_err(|_| (StatusCode::BAD_REQUEST, "invalid Host header"))
}

async fn forward_http(state: Arc<RelayState>, req: Request) -> Response {
    let host = match single_host_header(req.headers()) {
        Ok(h) => h.to_owned(),
        Err(e) => return e.into_response(),
    };
    let Some(slug) = subdomain_from_host(&host, &state.config.domain) else {
        return (StatusCode::NOT_FOUND, "unknown host").into_response();
    };
    let Some(tunnel) = state.get_tunnel(&slug) else {
        return (StatusCode::SERVICE_UNAVAILABLE, "hub offline").into_response();
    };
    let Ok(permit) = Arc::clone(&tunnel.permits).try_acquire_owned() else {
        return (StatusCode::SERVICE_UNAVAILABLE, "hub busy").into_response();
    };

    if let Some(len) = req
        .headers()
        .get(header::CONTENT_LENGTH)
        .and_then(|v| v.to_str().ok())
        .and_then(|s| s.parse::<usize>().ok())
        && len > state.config.max_body_bytes
    {
        return (StatusCode::PAYLOAD_TOO_LARGE, "request body too large").into_response();
    }

    let method = req.method().as_str().to_owned();
    let uri = req
        .uri()
        .path_and_query()
        .map_or_else(|| "/".to_owned(), |pq| pq.as_str().to_owned());
    let raw_headers: Vec<(String, String)> = req
        .headers()
        .iter()
        .filter_map(|(n, v)| Some((n.as_str().to_owned(), v.to_str().ok()?.to_owned())))
        .collect();
    let headers = filter_request_headers(&raw_headers);

    let id = tunnel.alloc_stream_id();
    let (head_tx, head_rx) = oneshot::channel();
    let (body_tx, body_rx) = mpsc::channel(RES_BODY_CAP);
    tunnel
        .streams
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .insert(
            id,
            StreamSink {
                head_tx: Some(head_tx),
                body_tx,
            },
        );
    let mut guard = StreamGuard::new(id, Arc::clone(&tunnel));

    let Ok(head_encoded) = (TunnelFrame::ReqHead {
        id,
        head: ReqHead {
            method,
            uri,
            headers,
        },
    })
    .encode() else {
        return (StatusCode::BAD_REQUEST, "request headers too large").into_response();
    };
    if tunnel
        .out_tx
        .send(RelayOutbound::Binary(head_encoded))
        .await
        .is_err()
    {
        return (StatusCode::BAD_GATEWAY, "hub tunnel closed").into_response();
    }

    if let Err(err) = stream_request_body(id, req.into_body(), &tunnel, &state.config).await {
        return err.into_response();
    }

    let res_head = match tokio::time::timeout(state.config.response_header_timeout, head_rx).await {
        Ok(Ok(Ok(head))) => head,
        Ok(Ok(Err(_)) | Err(_)) => {
            return (StatusCode::BAD_GATEWAY, "hub did not return a response").into_response();
        }
        Err(_) => {
            return (StatusCode::GATEWAY_TIMEOUT, "hub response timed out").into_response();
        }
    };

    guard.disarm();
    build_tunnel_response(id, tunnel, permit, &res_head, body_rx)
}

#[derive(Debug)]
struct CliArgs {
    bind: SocketAddr,
    domain: String,
    tokens_file: PathBuf,
    max_body_bytes: usize,
    max_streams: usize,
}

fn parse_cli(args: &[String]) -> Result<CliArgs, String> {
    let mut bind_str = DEFAULT_RELAY_BIND.to_owned();
    let mut domain: Option<String> = None;
    let mut tokens_file: Option<PathBuf> = None;
    let mut max_body_mb: usize = DEFAULT_MAX_BODY_BYTES / (1024 * 1024);
    let mut max_streams: usize = DEFAULT_MAX_STREAMS;

    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "--bind" => {
                i += 1;
                bind_str.clone_from(args.get(i).ok_or_else(|| {
                    "--bind requires an address (e.g. 127.0.0.1:8443)".to_owned()
                })?);
            }
            "--domain" => {
                i += 1;
                domain = Some(
                    args.get(i)
                        .ok_or_else(|| {
                            "--domain requires a base domain (e.g. hub.example.com)".to_owned()
                        })?
                        .clone(),
                );
            }
            "--tokens-file" => {
                i += 1;
                tokens_file = Some(PathBuf::from(
                    args.get(i)
                        .ok_or_else(|| "--tokens-file requires a path".to_owned())?,
                ));
            }
            "--max-body-mb" => {
                i += 1;
                let raw = args
                    .get(i)
                    .ok_or_else(|| "--max-body-mb requires a positive integer".to_owned())?;
                max_body_mb = raw
                    .parse::<usize>()
                    .ok()
                    .filter(|&n| (1..=1024).contains(&n))
                    .ok_or_else(|| "--max-body-mb must be between 1 and 1024".to_owned())?;
            }
            "--max-streams" => {
                i += 1;
                let raw = args
                    .get(i)
                    .ok_or_else(|| "--max-streams requires a positive integer".to_owned())?;
                max_streams = raw
                    .parse::<usize>()
                    .ok()
                    .filter(|&n| (1..=4096).contains(&n))
                    .ok_or_else(|| "--max-streams must be between 1 and 4096".to_owned())?;
            }
            other => {
                return Err(format!("unknown option {other:?}\n{USAGE}"));
            }
        }
        i += 1;
    }

    let bind: SocketAddr = bind_str.parse().map_err(|_| {
        format!("--bind {bind_str:?} isn't a valid IP:port address (such as {DEFAULT_RELAY_BIND})")
    })?;
    let domain = domain.ok_or_else(|| format!("--domain is required\n{USAGE}"))?;
    let tokens_file = tokens_file.ok_or_else(|| format!("--tokens-file is required\n{USAGE}"))?;
    Ok(CliArgs {
        bind,
        domain,
        tokens_file,
        max_body_bytes: max_body_mb.saturating_mul(1024 * 1024),
        max_streams,
    })
}

fn run_hash_token() -> Result<(), String> {
    use std::io::{IsTerminal as _, Read as _};
    let raw = if io::stdin().is_terminal() {
        rpassword::prompt_password("Tunnel token: ")
            .map_err(|e| format!("failed reading token: {e}"))?
    } else {
        let mut buf = String::new();
        io::stdin()
            .take((MAX_TOKEN_BYTES + 16) as u64)
            .read_to_string(&mut buf)
            .map_err(|e| format!("failed reading token from stdin: {e}"))?;
        buf
    };
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("token cannot be empty".to_owned());
    }
    println!("{}", hash_token_hex(trimmed));
    Ok(())
}

/// Runs the `mxtp relay` CLI/server.
pub fn run(args: &[String]) {
    match args.first().map(String::as_str) {
        Some("-h" | "--help" | "help") => {
            println!("{USAGE}");
            return;
        }
        Some("hash-token") => {
            if let Err(e) = run_hash_token() {
                eprintln!("mxtp relay: {e}");
                std::process::exit(1);
            }
            return;
        }
        _ => {}
    }

    let cli = parse_cli(args).unwrap_or_else(|e| {
        eprintln!("mxtp relay: {e}");
        std::process::exit(1);
    });
    let tokens = TokenStore::load(&cli.tokens_file).unwrap_or_else(|e| {
        eprintln!("mxtp relay: {e}");
        std::process::exit(1);
    });
    let mut config = RelayConfig::new(&cli.domain, tokens).unwrap_or_else(|e| {
        eprintln!("mxtp relay: {e}");
        std::process::exit(1);
    });
    config.max_body_bytes = cli.max_body_bytes;
    config.max_streams_per_hub = cli.max_streams;

    crate::init_logging();

    let rt = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(4)
        .enable_all()
        .build()
        .unwrap_or_else(|e| {
            eprintln!("mxtp relay: can't start async runtime: {e}");
            std::process::exit(1);
        });

    rt.block_on(async move {
        if !cli.bind.ip().is_loopback() {
            tracing::warn!(
                "relay is listening on non-loopback address {}: put a TLS reverse proxy (Caddy, nginx, Cloudflare) in front of it",
                cli.bind
            );
        }
        let listener = TcpListener::bind(cli.bind).await.unwrap_or_else(|e| {
            eprintln!("mxtp relay: can't listen on {}: {e}", cli.bind);
            std::process::exit(1);
        });
        let bound = listener.local_addr().unwrap_or(cli.bind);
        tracing::info!(
            "mixtape relay listening on {bound} for *.{} ({} subdomains configured)",
            config.domain,
            config.tokens.len()
        );
        let (stop_tx, stop_rx) = watch::channel(false);
        let signal_task = tokio::spawn(async move {
            let mut term =
                tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate()).ok();
            tokio::select! {
                _ = tokio::signal::ctrl_c() => {}
                () = async {
                    if let Some(t) = &mut term {
                        t.recv().await;
                    } else {
                        std::future::pending::<()>().await;
                    }
                } => {}
            }
            let _ = stop_tx.send(true);
        });
        if let Err(e) = serve(listener, config, stop_rx).await {
            eprintln!("mxtp relay: {e}");
            std::process::exit(1);
        }
        signal_task.abort();
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn token_store_constant_time_verification_prevents_hijack() {
        let store = TokenStore::from_digests([
            ("alice", hash_token_hex("alice-secret-token")),
            ("bob", hash_token_hex("bob-secret-token")),
        ])
        .unwrap();

        assert_eq!(
            store.verify("alice", "alice-secret-token"),
            AuthVerdict::Authorized
        );
        assert_eq!(
            store.verify("bob", "bob-secret-token"),
            AuthVerdict::Authorized
        );
        // Alice's token must never register Bob's subdomain.
        assert_eq!(
            store.verify("bob", "alice-secret-token"),
            AuthVerdict::WrongSubdomain
        );
        // Unknown or empty tokens are rejected.
        assert_eq!(
            store.verify("alice", "wrong-token"),
            AuthVerdict::Unauthorized
        );
        assert_eq!(store.verify("alice", ""), AuthVerdict::Unauthorized);
    }

    #[test]
    fn subdomain_extraction_enforces_strict_host_parsing() {
        assert_eq!(
            subdomain_from_host("alice.hub.example.com", "hub.example.com").as_deref(),
            Some("alice")
        );
        assert_eq!(
            subdomain_from_host("alice.hub.example.com:8443", "hub.example.com").as_deref(),
            Some("alice")
        );
        // Uppercase DNS hostnames normalize to lowercase slug.
        assert_eq!(
            subdomain_from_host("ALICE.Hub.Example.COM.", "hub.example.com").as_deref(),
            Some("alice")
        );
        // Invalid ports, double trailing dots, extra labels, and non-matching hosts fail.
        for bad in [
            "hub.example.com",
            "a.b.hub.example.com",
            "evil.other.com",
            "alice.hub.example.com:bogus",
            "alice.hub.example.com:80@evil.com",
            "alice.hub.example.com:99999",
            "alice.hub.example.com:",
            "alice.hub.example.com..",
            "alíce.hub.example.com",
        ] {
            assert_eq!(
                subdomain_from_host(bad, "hub.example.com"),
                None,
                "expected None for {bad:?}"
            );
        }
    }

    #[test]
    fn single_host_header_rejects_missing_and_duplicate() {
        let mut h = HeaderMap::new();
        assert_eq!(
            single_host_header(&h).unwrap_err().0,
            StatusCode::BAD_REQUEST
        );

        h.append(
            header::HOST,
            HeaderValue::from_static("alice.hub.example.com"),
        );
        assert_eq!(single_host_header(&h).unwrap(), "alice.hub.example.com");

        h.append(
            header::HOST,
            HeaderValue::from_static("bob.hub.example.com"),
        );
        assert_eq!(
            single_host_header(&h).unwrap_err().0,
            StatusCode::BAD_REQUEST
        );
    }

    #[test]
    fn dispatch_unknown_res_body_triggers_rst() {
        let (out_tx, mut out_rx) = mpsc::channel(4);
        let (close_tx, _close_rx) = watch::channel(false);
        let tunnel = ActiveTunnel {
            conn_id: 1,
            next_stream_id: AtomicU32::new(1),
            out_tx,
            streams: Mutex::new(HashMap::new()),
            permits: Arc::new(Semaphore::new(4)),
            close_tx,
        };
        dispatch_hub_frame(
            &tunnel,
            TunnelFrame::ResBody {
                id: 99,
                data: b"stray".to_vec(),
            },
        );
        let msg = out_rx.try_recv().expect("must emit Rst for unknown stream");
        let RelayOutbound::Binary(raw) = msg else {
            panic!("expected binary frame");
        };
        assert!(matches!(
            TunnelFrame::decode(&raw).unwrap(),
            TunnelFrame::Rst { id: 99, .. }
        ));
    }

    #[test]
    fn ping_tick_full_outbox_does_not_disconnect_and_only_breaks_on_closed_or_timeout() {
        let (out_tx, mut out_rx) = mpsc::channel(1);
        // Fill the outbox to simulate a sustained slow-uplink request upload.
        out_tx.try_send(RelayOutbound::Binary(vec![1])).unwrap();

        let t0 = Instant::now();
        let timeout = Duration::from_secs(10);
        let mut awaiting_pong = None;

        // Full outbox must not disconnect while the channel remains open.
        assert_eq!(
            handle_ping_tick(&out_tx, &mut awaiting_pong, timeout, t0),
            PingTickOutcome::Continue
        );
        assert_eq!(
            awaiting_pong,
            Some(PingState {
                awaiting_since: t0,
                sent: false,
            })
        );

        // Still full before pong_timeout: stays alive.
        assert_eq!(
            handle_ping_tick(
                &out_tx,
                &mut awaiting_pong,
                timeout,
                t0 + Duration::from_secs(4)
            ),
            PingTickOutcome::Continue
        );

        // Once the outbox drains, the next tick retries and queues the Ping.
        assert!(matches!(
            out_rx.try_recv().unwrap(),
            RelayOutbound::Binary(_)
        ));
        assert_eq!(
            handle_ping_tick(
                &out_tx,
                &mut awaiting_pong,
                timeout,
                t0 + Duration::from_secs(5)
            ),
            PingTickOutcome::Continue
        );
        assert_eq!(
            awaiting_pong,
            Some(PingState {
                awaiting_since: t0,
                sent: true,
            })
        );
        assert!(matches!(
            out_rx.try_recv().unwrap(),
            RelayOutbound::Ping(p) if p == b"mx"
        ));

        // If no pong/binary frame arrives by pong_timeout, disconnect via TimedOut.
        assert_eq!(
            handle_ping_tick(
                &out_tx,
                &mut awaiting_pong,
                timeout,
                t0 + Duration::from_secs(10)
            ),
            PingTickOutcome::TimedOut
        );

        // When the writer channel is closed, ping tick immediately reports Closed.
        drop(out_rx);
        awaiting_pong = None;
        assert_eq!(
            handle_ping_tick(&out_tx, &mut awaiting_pong, timeout, t0),
            PingTickOutcome::Closed
        );
    }

    #[tokio::test]
    async fn relay_shutdown_aborts_stalled_writer_task_after_timeout() {
        use std::sync::atomic::AtomicBool;

        struct DropFlag(Arc<AtomicBool>);
        impl Drop for DropFlag {
            fn drop(&mut self) {
                self.0.store(true, Ordering::SeqCst);
            }
        }

        let (out_tx, _out_rx) = mpsc::channel::<RelayOutbound>(1);
        out_tx.try_send(RelayOutbound::Binary(vec![0])).unwrap();
        let dropped = Arc::new(AtomicBool::new(false));
        let dropped_clone = Arc::clone(&dropped);
        let stalled_writer = tokio::spawn(async move {
            let _guard = DropFlag(dropped_clone);
            std::future::pending::<()>().await;
        });

        tokio::time::timeout(
            Duration::from_secs(1),
            close_and_shutdown_writer(out_tx, stalled_writer, Duration::from_millis(40)),
        )
        .await
        .expect("shutdown must not hang on full outbox or stalled writer");
        assert!(
            dropped.load(Ordering::SeqCst),
            "stalled writer task must be aborted rather than detached"
        );
    }
}
