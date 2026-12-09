//! Pluggable outbound stable-hostname tunnel adapters for `mixtape-hub`:
//! - `provider = "cloudflare"`: supervises a named Cloudflare Tunnel (`cloudflared tunnel
//!   --no-autoupdate run`) passing its token via `TUNNEL_TOKEN` env (never CLI argv).
//! - `provider = "relay"`: maintains an authenticated outbound RFC 6455 WebSocket tunnel to
//!   an `mxtp relay` server and proxies forwarded HTTP/SSE requests to the hub's local
//!   loopback listener.
//!
//! Ephemeral random-subdomain quick tunnels break WebAuthn passkeys (`rp_id`) across
//! restarts and are intentionally unsupported.

use std::collections::HashMap;
use std::io::{self, Read as _};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::os::unix::fs::{OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::Arc;
use std::time::{Duration, Instant};

use bytes::Bytes;
use futures_util::StreamExt as _;
use serde::Deserialize;
use tokio::sync::{mpsc, watch};
use zeroize::{Zeroize as _, Zeroizing};

use crate::tunnel_ws::{
    BODY_CHUNK_SIZE, ConnectError, ReqHead, ResHead, TunnelFrame, WsEvent, connect_websocket,
    filter_request_headers, filter_response_headers, is_valid_subdomain, validate_tunnel_token,
};

/// Maximum token file size accepted (8 KiB).
const MAX_TOKEN_FILE_BYTES: u64 = 8 * 1024;
/// Maximum concurrent forwarded streams handled per hub tunnel.
const MAX_CONCURRENT_STREAMS: usize = 128;
/// Maximum forwarded request body size accepted over the tunnel (64 MiB).
const MAX_REQUEST_BODY_BYTES: usize = 64 * 1024 * 1024;
/// Outbound frame queue depth for WebSocket writes.
const WS_OUTBOX_CAP: usize = 256;
/// Per-stream request body chunk buffer depth.
const STREAM_BODY_CAP: usize = 16;
/// Maximum time to wait for the local hub to send response headers.
const LOCAL_HEADER_TIMEOUT: Duration = Duration::from_secs(60);

/// `[tunnel]` section in `hub.toml`.
///
/// Plaintext tokens are never accepted in `hub.toml` (`deny_unknown_fields`).
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(tag = "provider", rename_all = "lowercase", deny_unknown_fields)]
pub enum TunnelConfig {
    /// Named Cloudflare Tunnel (`cloudflared tunnel --no-autoupdate run`).
    Cloudflare {
        /// Path to a `0600` file holding the Cloudflare tunnel token.
        token_file: Option<String>,
        /// Name of an environment variable holding the Cloudflare tunnel token.
        token_env: Option<String>,
    },
    /// Built-in Mixtape reverse-tunnel relay (`mxtp relay`).
    Relay {
        /// Base URL of the relay server (e.g. `https://relay.example.com`, or loopback
        /// `http://127.0.0.1:<port>` for local testing).
        relay_url: String,
        /// Stable subdomain slug assigned to this hub (e.g. `alice`).
        subdomain: String,
        /// Path to a `0600` file holding this hub's relay bearer token.
        token_file: String,
    },
}

/// Validates static `[tunnel]` configuration invariants (without reading secrets yet).
///
/// # Errors
/// Returns a plain-English reason when configuration is invalid or insecure.
pub fn validate_tunnel_config(config: &TunnelConfig) -> Result<(), String> {
    match config {
        TunnelConfig::Cloudflare {
            token_file,
            token_env,
        } => match (token_file.as_deref(), token_env.as_deref()) {
            (Some(f), None) => {
                if f.trim().is_empty() {
                    return Err("[tunnel] token_file cannot be empty".to_owned());
                }
                Ok(())
            }
            (None, Some(var)) => {
                if !is_valid_env_name(var) {
                    return Err(format!(
                        "[tunnel] token_env {var:?} is not a valid environment variable name"
                    ));
                }
                Ok(())
            }
            (Some(_), Some(_)) => Err(
                "[tunnel] set either token_file or token_env for provider = \"cloudflare\", not both"
                    .to_owned(),
            ),
            (None, None) => Err(
                "[tunnel] provider = \"cloudflare\" requires token_file or token_env (never put a plaintext token in hub.toml)"
                    .to_owned(),
            ),
        },
        TunnelConfig::Relay {
            relay_url,
            subdomain,
            token_file,
        } => {
            validate_relay_url(relay_url)?;
            if !is_valid_subdomain(subdomain) {
                return Err(format!(
                    "[tunnel] subdomain {subdomain:?} must be 1-63 lowercase letters, digits, or hyphens (starting and ending with a letter or digit, and not reserved)"
                ));
            }
            if token_file.trim().is_empty() {
                return Err("[tunnel] token_file cannot be empty".to_owned());
            }
            Ok(())
        }
    }
}

fn is_valid_env_name(name: &str) -> bool {
    let bytes = name.as_bytes();
    !bytes.is_empty()
        && (bytes[0].is_ascii_alphabetic() || bytes[0] == b'_')
        && bytes
            .iter()
            .all(|b| b.is_ascii_alphanumeric() || *b == b'_')
}

/// Validates a `relay_url`: `https://...`, or loopback `http://127.0.0.1` / `localhost` / `[::1]`.
///
/// # Errors
/// Returns a human-readable error for malformed or non-HTTPS remote URLs.
pub fn validate_relay_url(raw: &str) -> Result<url::Url, String> {
    let url =
        url::Url::parse(raw).map_err(|e| format!("[tunnel] invalid relay_url {raw:?}: {e}"))?;
    if !url.username().is_empty() || url.password().is_some() {
        return Err("[tunnel] relay_url must not contain embedded credentials".to_owned());
    }
    let host = url
        .host_str()
        .ok_or_else(|| format!("[tunnel] relay_url {raw:?} has no host"))?;
    match url.scheme() {
        "https" => Ok(url),
        "http" => {
            let is_loopback = host.eq_ignore_ascii_case("localhost")
                || host
                    .trim_matches(['[', ']'])
                    .parse::<std::net::IpAddr>()
                    .is_ok_and(|ip| ip.is_loopback());
            if !is_loopback {
                return Err(
                    "[tunnel] relay_url must use https:// (plain http:// is only allowed for loopback addresses)"
                        .to_owned(),
                );
            }
            Ok(url)
        }
        other => Err(format!(
            "[tunnel] relay_url scheme {other:?} is unsupported (use https://)"
        )),
    }
}

/// Normalizes an unspecified bind address (`0.0.0.0` or `[::]`) to its loopback
/// counterpart (`127.0.0.1` or `[::1]`) so the local tunnel proxy always dials a valid
/// local destination.
#[must_use]
pub fn normalize_local_addr(addr: SocketAddr) -> SocketAddr {
    match addr.ip() {
        IpAddr::V4(ip) if ip.is_unspecified() => {
            SocketAddr::new(IpAddr::V4(Ipv4Addr::LOCALHOST), addr.port())
        }
        IpAddr::V6(ip) if ip.is_unspecified() => {
            SocketAddr::new(IpAddr::V6(Ipv6Addr::LOCALHOST), addr.port())
        }
        _ => addr,
    }
}

/// Opens `path` without following symlinks (`O_NOFOLLOW`), checks Unix `0600` permissions
/// and file size on the opened file descriptor (eliminating stat-then-read TOCTOU), and
/// reads a bounded, zeroized secret token.
///
/// # Errors
/// Refuses missing files, symlinks, non-regular files, files readable by group/others,
/// oversized files, invalid UTF-8, or empty/control-character tokens.
pub fn read_token_file(path: &Path) -> Result<Zeroizing<String>, String> {
    let file = std::fs::OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW)
        .open(path)
        .map_err(|e| {
            if e.raw_os_error() == Some(libc::ELOOP) {
                format!("tunnel token file {} must not be a symlink", path.display())
            } else {
                format!("can't read tunnel token file {}: {e}", path.display())
            }
        })?;
    let meta = file
        .metadata()
        .map_err(|e| format!("can't inspect tunnel token file {}: {e}", path.display()))?;
    if !meta.is_file() {
        return Err(format!(
            "tunnel token file {} must be a regular file",
            path.display()
        ));
    }
    let mode = meta.permissions().mode() & 0o777;
    if mode & 0o077 != 0 {
        return Err(format!(
            "tunnel token file {} has permissions {:04o}; refusing group- or world-readable token file (run `chmod 600 {}`)",
            path.display(),
            mode,
            path.display()
        ));
    }
    if meta.len() > MAX_TOKEN_FILE_BYTES {
        return Err(format!(
            "tunnel token file {} is too large ({} bytes)",
            path.display(),
            meta.len()
        ));
    }
    let mut bytes = Zeroizing::new(Vec::new());
    file.take(MAX_TOKEN_FILE_BYTES + 1)
        .read_to_end(&mut bytes)
        .map_err(|e| format!("can't read tunnel token file {}: {e}", path.display()))?;
    if bytes.len() as u64 > MAX_TOKEN_FILE_BYTES {
        return Err(format!(
            "tunnel token file {} is too large (> {MAX_TOKEN_FILE_BYTES} bytes)",
            path.display()
        ));
    }
    let raw_vec = std::mem::take(&mut *bytes);
    let raw = match String::from_utf8(raw_vec) {
        Ok(s) => Zeroizing::new(s),
        Err(err) => {
            let mut bad = err.into_bytes();
            bad.zeroize();
            return Err(format!(
                "tunnel token file {} is not valid UTF-8",
                path.display()
            ));
        }
    };
    let token = Zeroizing::new(raw.trim().to_owned());
    validate_tunnel_token(&token)
        .map_err(|reason| format!("tunnel token file {}: {reason}", path.display()))?;
    Ok(token)
}

/// Resolves a `~/`-prefixed path relative to `home`.
fn expand_path(home: &Path, p: &str) -> PathBuf {
    p.strip_prefix("~/")
        .map_or_else(|| PathBuf::from(p), |rest| home.join(rest))
}

/// Builds the `cloudflared` command, passing the token strictly via `TUNNEL_TOKEN` env and
/// never on argv.
#[must_use]
pub fn build_cloudflared_command(binary: &Path, token: &str) -> tokio::process::Command {
    let mut cmd = tokio::process::Command::new(binary);
    cmd.args(["tunnel", "--no-autoupdate", "run"])
        .env("TUNNEL_TOKEN", token)
        .stdin(Stdio::null())
        .kill_on_drop(true);
    cmd
}

/// Validated, credential-loaded tunnel runtime ready to be spawned alongside the hub.
#[derive(Debug)]
pub enum PreparedTunnel {
    Cloudflare {
        binary: PathBuf,
        token: Zeroizing<String>,
    },
    Relay {
        relay_url: url::Url,
        subdomain: String,
        token: Zeroizing<String>,
    },
}

impl PreparedTunnel {
    /// Validates `[tunnel]` and eagerly loads/verifies credentials (`0600` token file or
    /// env var) so misconfiguration fails fast at hub startup.
    ///
    /// # Errors
    /// Invalid config, bad token file permissions, missing token file, or unset env var.
    pub fn prepare(home: &Path, config: &TunnelConfig) -> Result<Self, String> {
        validate_tunnel_config(config)?;
        match config {
            TunnelConfig::Cloudflare {
                token_file,
                token_env,
            } => {
                let token = match (token_file.as_deref(), token_env.as_deref()) {
                    (Some(file), None) => read_token_file(&expand_path(home, file))?,
                    (None, Some(var)) => {
                        let raw = std::env::var(var).map_err(|_| {
                            format!(
                                "[tunnel] environment variable {var} is not set for Cloudflare tunnel"
                            )
                        })?;
                        let trimmed = Zeroizing::new(raw.trim().to_owned());
                        if trimmed.is_empty() {
                            return Err(format!("[tunnel] environment variable {var} is empty"));
                        }
                        trimmed
                    }
                    _ => unreachable!("validate_tunnel_config enforces exactly one source"),
                };
                let binary = std::env::var_os("MIXTAPE_CLOUDFLARED")
                    .map_or_else(|| PathBuf::from("cloudflared"), PathBuf::from);
                Ok(Self::Cloudflare { binary, token })
            }
            TunnelConfig::Relay {
                relay_url,
                subdomain,
                token_file,
            } => {
                let url = validate_relay_url(relay_url)?;
                let token = read_token_file(&expand_path(home, token_file))?;
                Ok(Self::Relay {
                    relay_url: url,
                    subdomain: subdomain.clone(),
                    token,
                })
            }
        }
    }

    /// Spawns the supervised outbound tunnel task targeting `local_addr`, stopping cleanly
    /// when `stop_rx` transitions to `true`.
    #[must_use]
    pub fn spawn(
        self,
        local_addr: SocketAddr,
        stop_rx: watch::Receiver<bool>,
    ) -> tokio::task::JoinHandle<()> {
        match self {
            Self::Cloudflare { binary, token } => {
                tokio::spawn(supervise_cloudflared(binary, token, stop_rx))
            }
            Self::Relay {
                relay_url,
                subdomain,
                token,
            } => tokio::spawn(supervise_relay(
                relay_url,
                subdomain,
                token,
                normalize_local_addr(local_addr),
                stop_rx,
            )),
        }
    }
}

async fn wait_backoff(delay: Duration, stop_rx: &mut watch::Receiver<bool>) -> bool {
    if *stop_rx.borrow() {
        return true;
    }
    tokio::select! {
        () = tokio::time::sleep(delay) => *stop_rx.borrow(),
        res = stop_rx.changed() => res.is_err() || *stop_rx.borrow(),
    }
}

async fn supervise_cloudflared(
    binary: PathBuf,
    token: Zeroizing<String>,
    mut stop_rx: watch::Receiver<bool>,
) {
    let mut backoff = Duration::from_secs(1);
    let max_backoff = Duration::from_secs(30);

    while !*stop_rx.borrow() {
        let started = Instant::now();
        tracing::info!("starting Cloudflare tunnel ({})", binary.display());
        let mut cmd = build_cloudflared_command(&binary, token.as_str());
        let mut child = match cmd.spawn() {
            Ok(c) => c,
            Err(e) => {
                tracing::error!(
                    "failed to spawn {}: {e}; retrying in {}s",
                    binary.display(),
                    backoff.as_secs()
                );
                if wait_backoff(backoff, &mut stop_rx).await {
                    break;
                }
                backoff = (backoff * 2).min(max_backoff);
                continue;
            }
        };

        tokio::select! {
            status = child.wait() => {
                match status {
                    Ok(s) => tracing::warn!("cloudflared exited ({s}); restarting in {}s", backoff.as_secs()),
                    Err(e) => tracing::warn!("cloudflared wait error ({e}); restarting in {}s", backoff.as_secs()),
                }
                if started.elapsed() >= Duration::from_secs(30) {
                    backoff = Duration::from_secs(1);
                }
                if wait_backoff(backoff, &mut stop_rx).await {
                    break;
                }
                backoff = (backoff * 2).min(max_backoff);
            }
            _ = stop_rx.changed() => {
                if *stop_rx.borrow() {
                    tracing::info!("stopping Cloudflare tunnel");
                    let _ = child.kill().await;
                    let _ = child.wait().await;
                    break;
                }
            }
        }
    }
}

/// Runs a single authenticated relay tunnel session until disconnect or `stop_rx`.
///
/// Exposed for integration tests and called in a supervised loop by [`PreparedTunnel::spawn`].
///
/// # Errors
/// Returns [`ConnectError::Rejected`] on `401`/`403` or [`ConnectError::Transport`] on
/// network/protocol errors.
pub async fn run_relay_once(
    relay_url: &url::Url,
    subdomain: &str,
    token: &str,
    local_addr: SocketAddr,
    stop_rx: &mut watch::Receiver<bool>,
) -> Result<(), ConnectError> {
    let (mut ws_rx, mut ws_tx) = connect_websocket(relay_url, subdomain, token).await?;
    tracing::info!(
        "connected to relay {} as subdomain {subdomain:?}",
        relay_url
    );

    let client = reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .no_proxy()
        .pool_idle_timeout(Duration::from_secs(30))
        .build()
        .map_err(|e| ConnectError::Transport(format!("local proxy client error: {e}")))?;

    let (out_tx, mut out_rx) = mpsc::channel::<WsOutbound>(WS_OUTBOX_CAP);
    let writer_task = tokio::spawn(async move {
        while let Some(msg) = out_rx.recv().await {
            let res = match msg {
                WsOutbound::Binary(bytes) => ws_tx.write_binary(&bytes).await,
                WsOutbound::Pong(payload) => ws_tx.write_pong(&payload).await,
                WsOutbound::Close => {
                    let _ = ws_tx.write_close().await;
                    break;
                }
            };
            if res.is_err() {
                break;
            }
        }
    });

    let local_addr = normalize_local_addr(local_addr);
    let base_local = Arc::new(format!("http://{local_addr}"));
    let mut active: HashMap<u32, ActiveStream> = HashMap::new();

    let mut send_close = false;
    let disconnect_reason: Result<(), ConnectError> = loop {
        tokio::select! {
            ev = ws_rx.next_event() => {
                match ev {
                    Ok(Some(WsEvent::Ping(p))) => {
                        let _ = out_tx.try_send(WsOutbound::Pong(p));
                    }
                    Ok(Some(WsEvent::Pong(_))) => {}
                    Ok(Some(WsEvent::Close) | None) => {
                        break Ok(());
                    }
                    Ok(Some(WsEvent::Binary(raw))) => {
                        let frame = match TunnelFrame::decode(&raw) {
                            Ok(f) => f,
                            Err(e) => {
                                break Err(ConnectError::Transport(format!("invalid tunnel frame: {e}")));
                            }
                        };
                        handle_incoming_frame(
                            frame,
                            &mut active,
                            &client,
                            &base_local,
                            &out_tx,
                        );
                    }
                    Err(e) => {
                        break Err(ConnectError::Transport(format!("tunnel read error: {e}")));
                    }
                }
            }
            res = stop_rx.changed() => {
                if res.is_err() || *stop_rx.borrow() {
                    send_close = true;
                    break Ok(());
                }
            }
        }
    };

    for (_, stream) in active.drain() {
        stream.task.abort();
    }
    close_and_shutdown_writer(out_tx, writer_task, Duration::from_secs(2), send_close).await;
    disconnect_reason
}

/// Best-effort close frame via `try_send` (so a full outbox never hangs shutdown) and
/// bounded graceful writer drain, aborting the writer task if the TCP socket is stalled.
async fn close_and_shutdown_writer(
    out_tx: mpsc::Sender<WsOutbound>,
    mut writer_task: tokio::task::JoinHandle<()>,
    grace: Duration,
    send_close: bool,
) {
    if send_close {
        let _ = out_tx.try_send(WsOutbound::Close);
    }
    drop(out_tx);
    if tokio::time::timeout(grace, &mut writer_task).await.is_err() {
        writer_task.abort();
        let _ = writer_task.await;
    }
}

enum WsOutbound {
    Binary(Vec<u8>),
    Pong(Vec<u8>),
    Close,
}

struct ActiveStream {
    body_tx: Option<mpsc::Sender<Result<Bytes, io::Error>>>,
    body_bytes: usize,
    task: tokio::task::JoinHandle<()>,
}

struct ReceiverStream<T>(mpsc::Receiver<T>);

impl<T> futures_util::Stream for ReceiverStream<T> {
    type Item = T;

    fn poll_next(
        mut self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<Option<Self::Item>> {
        self.0.poll_recv(cx)
    }
}

async fn send_frame(out_tx: &mpsc::Sender<WsOutbound>, frame: &TunnelFrame) {
    if let Ok(encoded) = frame.encode() {
        let _ = out_tx.send(WsOutbound::Binary(encoded)).await;
    }
}

fn try_send_rst(out_tx: &mpsc::Sender<WsOutbound>, id: u32, reason: &str) {
    if let Ok(encoded) = (TunnelFrame::Rst {
        id,
        reason: reason.to_owned(),
    })
    .encode()
    {
        let _ = out_tx.try_send(WsOutbound::Binary(encoded));
    }
}

/// Dispatches an incoming tunnel frame without ever blocking the shared WebSocket reader
/// loop: per-stream backpressure or overflow resets only that stream.
fn handle_incoming_frame(
    frame: TunnelFrame,
    active: &mut HashMap<u32, ActiveStream>,
    client: &reqwest::Client,
    base_local: &Arc<String>,
    out_tx: &mpsc::Sender<WsOutbound>,
) {
    // Reap finished stream tasks opportunistically.
    active.retain(|_, s| !s.task.is_finished());

    match frame {
        TunnelFrame::ReqHead { id, head } => {
            if active.len() >= MAX_CONCURRENT_STREAMS {
                try_send_rst(out_tx, id, "hub stream limit reached");
                return;
            }
            if active.contains_key(&id) {
                return;
            }
            let (body_tx, body_rx) = mpsc::channel::<Result<Bytes, io::Error>>(STREAM_BODY_CAP);
            let client = client.clone();
            let base = Arc::clone(base_local);
            let out = out_tx.clone();
            let task = tokio::spawn(async move {
                proxy_request(id, head, body_rx, client, base, out).await;
            });
            active.insert(
                id,
                ActiveStream {
                    body_tx: Some(body_tx),
                    body_bytes: 0,
                    task,
                },
            );
        }
        TunnelFrame::ReqBody { id, data } => {
            let mut reset_reason: Option<&'static str> = None;
            if let Some(stream) = active.get_mut(&id) {
                stream.body_bytes = stream.body_bytes.saturating_add(data.len());
                if stream.body_bytes > MAX_REQUEST_BODY_BYTES {
                    reset_reason = Some("request body exceeds limit");
                } else if let Some(tx) = &stream.body_tx {
                    match tx.try_send(Ok(Bytes::from(data))) {
                        Ok(()) => {}
                        Err(mpsc::error::TrySendError::Full(_)) => {
                            reset_reason = Some("stream request buffer full");
                        }
                        Err(mpsc::error::TrySendError::Closed(_)) => {
                            reset_reason = Some("upstream closed");
                        }
                    }
                }
            }
            if let Some(reason) = reset_reason {
                if let Some(s) = active.remove(&id) {
                    s.task.abort();
                }
                try_send_rst(out_tx, id, reason);
            }
        }
        TunnelFrame::ReqEnd { id } => {
            if let Some(stream) = active.get_mut(&id) {
                stream.body_tx = None;
            }
        }
        TunnelFrame::Rst { id, .. } => {
            if let Some(stream) = active.remove(&id) {
                stream.task.abort();
            }
        }
        TunnelFrame::ResHead { .. } | TunnelFrame::ResBody { .. } | TunnelFrame::ResEnd { .. } => {}
    }
}

async fn send_rst(out_tx: &mpsc::Sender<WsOutbound>, id: u32, reason: impl Into<String>) {
    send_frame(
        out_tx,
        &TunnelFrame::Rst {
            id,
            reason: reason.into(),
        },
    )
    .await;
}

async fn stream_response_body(id: u32, resp: reqwest::Response, out_tx: &mpsc::Sender<WsOutbound>) {
    let mut stream = resp.bytes_stream();
    while let Some(chunk) = stream.next().await {
        match chunk {
            Ok(bytes) => {
                for slice in bytes.chunks(BODY_CHUNK_SIZE) {
                    send_frame(
                        out_tx,
                        &TunnelFrame::ResBody {
                            id,
                            data: slice.to_vec(),
                        },
                    )
                    .await;
                }
            }
            Err(e) => {
                send_rst(out_tx, id, format!("upstream stream error: {e}")).await;
                return;
            }
        }
    }
    send_frame(out_tx, &TunnelFrame::ResEnd { id }).await;
}

async fn proxy_request(
    id: u32,
    head: ReqHead,
    body_rx: mpsc::Receiver<Result<Bytes, io::Error>>,
    client: reqwest::Client,
    base_local: Arc<String>,
    out_tx: mpsc::Sender<WsOutbound>,
) {
    let Ok(method) = reqwest::Method::from_bytes(head.method.as_bytes()) else {
        send_rst(&out_tx, id, "invalid HTTP method").await;
        return;
    };
    let uri = if head.uri.starts_with('/') {
        head.uri
    } else {
        format!("/{}", head.uri)
    };
    let mut req = client.request(method, format!("{base_local}{uri}"));
    for (k, v) in filter_request_headers(&head.headers) {
        if let (Ok(name), Ok(val)) = (
            reqwest::header::HeaderName::from_bytes(k.as_bytes()),
            reqwest::header::HeaderValue::from_str(&v),
        ) {
            req = req.header(name, val);
        }
    }
    req = req.body(reqwest::Body::wrap_stream(ReceiverStream(body_rx)));

    let resp = match tokio::time::timeout(LOCAL_HEADER_TIMEOUT, req.send()).await {
        Ok(Ok(r)) => r,
        Ok(Err(e)) => {
            send_rst(&out_tx, id, format!("upstream error: {e}")).await;
            return;
        }
        Err(_) => {
            send_rst(&out_tx, id, "upstream header timeout").await;
            return;
        }
    };

    let status = resp.status().as_u16();
    let raw_headers: Vec<(String, String)> = resp
        .headers()
        .iter()
        .filter_map(|(n, v)| Some((n.as_str().to_owned(), v.to_str().ok()?.to_owned())))
        .collect();
    let headers = filter_response_headers(&raw_headers);
    send_frame(
        &out_tx,
        &TunnelFrame::ResHead {
            id,
            head: ResHead { status, headers },
        },
    )
    .await;
    stream_response_body(id, resp, &out_tx).await;
}

async fn supervise_relay(
    relay_url: url::Url,
    subdomain: String,
    token: Zeroizing<String>,
    local_addr: SocketAddr,
    mut stop_rx: watch::Receiver<bool>,
) {
    let mut backoff = Duration::from_millis(250);
    let max_backoff = Duration::from_secs(30);

    while !*stop_rx.borrow() {
        let started = Instant::now();
        match run_relay_once(&relay_url, &subdomain, &token, local_addr, &mut stop_rx).await {
            Ok(()) => {
                if *stop_rx.borrow() {
                    break;
                }
                tracing::warn!(
                    "relay tunnel closed; reconnecting in {}ms",
                    backoff.as_millis()
                );
            }
            Err(ConnectError::Rejected { status, body }) => {
                tracing::error!(
                    "relay rejected tunnel for {subdomain:?} (HTTP {status}: {body}); retrying in 30s"
                );
                backoff = max_backoff;
            }
            Err(ConnectError::Transport(msg)) => {
                tracing::warn!(
                    "relay tunnel error ({msg}); reconnecting in {}ms",
                    backoff.as_millis()
                );
            }
        }
        if started.elapsed() >= Duration::from_secs(30) {
            backoff = Duration::from_millis(250);
        }
        if wait_backoff(backoff, &mut stop_rx).await {
            break;
        }
        backoff = (backoff * 2).min(max_backoff);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn cloudflare_config_rejects_plaintext_token() {
        let err = toml::from_str::<TunnelConfig>(
            r#"
            provider = "cloudflare"
            token = "eyJ-plaintext-secret"
            "#,
        )
        .unwrap_err();
        assert!(err.to_string().contains("unknown field"), "{err}");
    }

    #[test]
    fn cloudflare_config_requires_exactly_one_token_source() {
        let neither: TunnelConfig = toml::from_str(r#"provider = "cloudflare""#).unwrap();
        assert!(validate_tunnel_config(&neither).is_err());

        let both: TunnelConfig = toml::from_str(
            r#"
            provider = "cloudflare"
            token_file = "/tmp/cf.tok"
            token_env = "CLOUDFLARE_TUNNEL_TOKEN"
            "#,
        )
        .unwrap();
        assert!(validate_tunnel_config(&both).is_err());

        let by_file: TunnelConfig = toml::from_str(
            r#"
            provider = "cloudflare"
            token_file = "/tmp/cf.tok"
            "#,
        )
        .unwrap();
        assert!(validate_tunnel_config(&by_file).is_ok());

        let by_env: TunnelConfig = toml::from_str(
            r#"
            provider = "cloudflare"
            token_env = "CLOUDFLARE_TUNNEL_TOKEN"
            "#,
        )
        .unwrap();
        assert!(validate_tunnel_config(&by_env).is_ok());
    }

    #[test]
    fn relay_config_validates_url_and_subdomain() {
        let ok: TunnelConfig = toml::from_str(
            r#"
            provider = "relay"
            relay_url = "https://relay.example.com"
            subdomain = "alice"
            token_file = "/tmp/relay.tok"
            "#,
        )
        .unwrap();
        assert!(validate_tunnel_config(&ok).is_ok());

        let local_ok: TunnelConfig = toml::from_str(
            r#"
            provider = "relay"
            relay_url = "http://127.0.0.1:8443"
            subdomain = "alice-1"
            token_file = "/tmp/relay.tok"
            "#,
        )
        .unwrap();
        assert!(validate_tunnel_config(&local_ok).is_ok());

        let plaintext_remote: TunnelConfig = toml::from_str(
            r#"
            provider = "relay"
            relay_url = "http://relay.example.com"
            subdomain = "alice"
            token_file = "/tmp/relay.tok"
            "#,
        )
        .unwrap();
        assert!(validate_tunnel_config(&plaintext_remote).is_err());

        let bad_slug: TunnelConfig = toml::from_str(
            r#"
            provider = "relay"
            relay_url = "https://relay.example.com"
            subdomain = "alice.evil"
            token_file = "/tmp/relay.tok"
            "#,
        )
        .unwrap();
        assert!(validate_tunnel_config(&bad_slug).is_err());
    }

    #[test]
    fn token_file_refuses_group_or_world_readable_and_accepts_0600() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("tunnel.token");
        std::fs::write(&path, "super-secret-token\n").unwrap();

        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o644)).unwrap();
        let err = read_token_file(&path).unwrap_err();
        assert!(err.contains("0644") && err.contains("chmod 600"), "{err}");

        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o640)).unwrap();
        assert!(read_token_file(&path).is_err());

        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
        let tok = read_token_file(&path).unwrap();
        assert_eq!(tok.as_str(), "super-secret-token");

        // Regression test (Finding #7): symlinks are refused via O_NOFOLLOW.
        let link = dir.path().join("link.token");
        std::os::unix::fs::symlink(&path, &link).unwrap();
        let sym_err = read_token_file(&link).unwrap_err();
        assert!(sym_err.contains("symlink"), "{sym_err}");
    }

    #[test]
    fn normalize_local_addr_maps_unspecified_to_loopback() {
        assert_eq!(
            normalize_local_addr("0.0.0.0:7443".parse().unwrap()),
            "127.0.0.1:7443".parse().unwrap()
        );
        assert_eq!(
            normalize_local_addr("[::]:7443".parse().unwrap()),
            "[::1]:7443".parse().unwrap()
        );
        assert_eq!(
            normalize_local_addr("127.0.0.1:8080".parse().unwrap()),
            "127.0.0.1:8080".parse().unwrap()
        );
    }

    #[test]
    fn cloudflared_command_passes_token_via_env_never_argv() {
        let token = "cf-secret-token-never-in-argv";
        let cmd = build_cloudflared_command(Path::new("/usr/bin/cloudflared"), token);
        let std_cmd = cmd.as_std();
        let args: Vec<_> = std_cmd
            .get_args()
            .map(|a| a.to_string_lossy().into_owned())
            .collect();
        assert_eq!(args, vec!["tunnel", "--no-autoupdate", "run"]);
        assert!(!args.iter().any(|a| a.contains(token)));
        let envs: Vec<_> = std_cmd
            .get_envs()
            .filter_map(|(k, v)| {
                Some((
                    k.to_string_lossy().into_owned(),
                    v?.to_string_lossy().into_owned(),
                ))
            })
            .collect();
        assert!(envs.contains(&("TUNNEL_TOKEN".to_owned(), token.to_owned())));
    }

    #[tokio::test]
    async fn tunnel_shutdown_uses_try_send_close_and_aborts_stalled_writer() {
        use std::sync::atomic::{AtomicBool, Ordering};

        struct DropFlag(Arc<AtomicBool>);
        impl Drop for DropFlag {
            fn drop(&mut self) {
                self.0.store(true, Ordering::SeqCst);
            }
        }

        // Case 1: Full outbox + stalled writer must NOT hang on `Close` and must abort writer.
        let (out_tx, _out_rx) = mpsc::channel::<WsOutbound>(1);
        out_tx.try_send(WsOutbound::Binary(vec![0])).unwrap();
        let dropped = Arc::new(AtomicBool::new(false));
        let dropped_clone = Arc::clone(&dropped);
        let stalled_writer = tokio::spawn(async move {
            let _guard = DropFlag(dropped_clone);
            std::future::pending::<()>().await;
        });

        tokio::time::timeout(
            Duration::from_secs(1),
            close_and_shutdown_writer(out_tx, stalled_writer, Duration::from_millis(40), true),
        )
        .await
        .expect("shutdown must not hang on full outbox or stalled writer");
        assert!(
            dropped.load(Ordering::SeqCst),
            "stalled writer task must be aborted rather than detached"
        );

        // Case 2: Outbox with room delivers `WsOutbound::Close` and drains cleanly.
        let (healthy_tx, mut healthy_rx) = mpsc::channel::<WsOutbound>(4);
        let saw_close = Arc::new(AtomicBool::new(false));
        let saw_close_clone = Arc::clone(&saw_close);
        let healthy_writer = tokio::spawn(async move {
            while let Some(msg) = healthy_rx.recv().await {
                if matches!(msg, WsOutbound::Close) {
                    saw_close_clone.store(true, Ordering::SeqCst);
                    break;
                }
            }
        });

        tokio::time::timeout(
            Duration::from_secs(1),
            close_and_shutdown_writer(healthy_tx, healthy_writer, Duration::from_secs(2), true),
        )
        .await
        .expect("healthy writer should drain promptly");
        assert!(
            saw_close.load(Ordering::SeqCst),
            "shutdown should queue WsOutbound::Close when outbox has room"
        );
    }
}
