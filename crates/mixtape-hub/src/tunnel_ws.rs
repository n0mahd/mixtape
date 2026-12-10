//! Async RFC 6455 WebSocket transport and multiplexed HTTP/SSE tunnel framing shared by
//! the hub's outbound relay adapter (`tunnel.rs`) and the `mxtp relay` server (`relay.rs`).
//!
//! Uses only crates already present in the workspace lockfile (`tokio`, `tokio-rustls`,
//! `rustls-platform-verifier`, `sha1`, `base64`, `serde_json`, `getrandom`, `bytes`).

use std::collections::HashSet;
use std::io;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use base64::Engine as _;
use bytes::{Buf as _, BytesMut};
use rustls_pki_types::ServerName;
use serde::{Deserialize, Serialize};
use sha1::{Digest as _, Sha1};
use tokio::io::{
    AsyncRead, AsyncReadExt as _, AsyncWrite, AsyncWriteExt as _, ReadHalf, WriteHalf,
};
use tokio::net::TcpStream;

/// RFC 6455 WebSocket GUID.
const WS_GUID: &str = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";

/// Tunnel upgrade path on the relay server.
pub const TUNNEL_PATH: &str = "/_mixtape/tunnel";
/// Relay health check path.
pub const HEALTH_PATH: &str = "/_mixtape/health";
/// Header carrying the hub's target subdomain slug during the tunnel handshake.
pub const SUBDOMAIN_HEADER: &str = "x-mixtape-subdomain";

/// Maximum single WebSocket frame or reassembled binary message (256 KiB).
pub const MAX_WS_FRAME: usize = 256 * 1024;
/// Maximum number of fragments allowed in a single fragmented WebSocket message.
pub const MAX_FRAGMENTS: usize = 64;
/// Maximum raw tunnel bearer token length (bytes).
pub const MAX_TOKEN_BYTES: usize = 4096;
/// Maximum HTTP upgrade handshake response bytes (16 KiB).
const MAX_HANDSHAKE_BYTES: usize = 16 * 1024;
/// Maximum serialized request/response header block (64 KiB).
pub const MAX_HEAD_BYTES: usize = 64 * 1024;
/// Chunk size when streaming HTTP request/response bodies through the tunnel.
pub const BODY_CHUNK_SIZE: usize = 64 * 1024;
/// Outbound WebSocket frame queue depth per tunnel connection.
pub const WS_OUTBOX_CAP: usize = 256;
/// Grace period to flush a Close frame and drain the writer task on shutdown.
pub const WRITER_SHUTDOWN_GRACE: Duration = Duration::from_secs(2);
/// Timeout for TCP connect, TLS handshake, and HTTP/1.1 WebSocket upgrade.
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(15);

const OP_CONTINUATION: u8 = 0x0;
const OP_BINARY: u8 = 0x2;
const OP_CLOSE: u8 = 0x8;
const OP_PING: u8 = 0x9;
const OP_PONG: u8 = 0xA;

const TAG_REQ_HEAD: u8 = 1;
const TAG_REQ_BODY: u8 = 2;
const TAG_REQ_END: u8 = 3;
const TAG_RES_HEAD: u8 = 4;
const TAG_RES_BODY: u8 = 5;
const TAG_RES_END: u8 = 6;
const TAG_RST: u8 = 7;

/// Computes `Sec-WebSocket-Accept` from a `Sec-WebSocket-Key`.
#[must_use]
pub fn accept_key(key: &str) -> String {
    let mut h = Sha1::new();
    h.update(key.as_bytes());
    h.update(WS_GUID.as_bytes());
    base64::engine::general_purpose::STANDARD.encode(h.finalize())
}

/// Validates a relay subdomain slug: a single lowercase DNS label (`a-z`, `0-9`, `-`,
/// 1..=63 bytes, starting and ending with an alphanumeric character) and not reserved.
#[must_use]
pub fn is_valid_subdomain(slug: &str) -> bool {
    let bytes = slug.as_bytes();
    if bytes.is_empty() || bytes.len() > 63 {
        return false;
    }
    let starts_ok = bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit();
    let ends_ok =
        bytes[bytes.len() - 1].is_ascii_lowercase() || bytes[bytes.len() - 1].is_ascii_digit();
    if !starts_ok || !ends_ok {
        return false;
    }
    if !bytes
        .iter()
        .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || *b == b'-')
    {
        return false;
    }
    !matches!(slug, "www" | "relay" | "admin")
}

/// Validates a raw bearer token before placing it in an HTTP `Authorization` header.
///
/// # Errors
/// Empty token, oversized token, or any ASCII control characters (including CR/LF/NUL).
pub fn validate_tunnel_token(token: &str) -> Result<(), String> {
    if token.is_empty() {
        return Err("tunnel token cannot be empty".to_owned());
    }
    if token.len() > MAX_TOKEN_BYTES {
        return Err("tunnel token is too long".to_owned());
    }
    if token.bytes().any(|b| b.is_ascii_control() || b == 0x7f) {
        return Err("tunnel token contains invalid control characters".to_owned());
    }
    Ok(())
}

/// Returns true for RFC 9110 §7.6.1 hop-by-hop headers (including all `proxy-*` headers)
/// that must not be forwarded across proxy boundaries.
#[must_use]
pub fn is_hop_by_hop(name: &str) -> bool {
    let lower = name.to_ascii_lowercase();
    lower.starts_with("proxy-")
        || matches!(
            lower.as_str(),
            "connection" | "keep-alive" | "te" | "trailers" | "transfer-encoding" | "upgrade"
        )
}

/// Returns true for proxy/Tailscale identity headers that must be stripped at untrusted
/// tunnel boundaries as defense in depth.
#[must_use]
pub fn is_stripped_identity_header(name: &str) -> bool {
    let lower = name.to_ascii_lowercase();
    lower.starts_with("tailscale-") || lower == "x-forwarded-user"
}

/// Collects lowercase header names nominated in any `Connection` header values per
/// RFC 9110 §7.6.1 so they are stripped alongside standard hop-by-hop headers.
#[must_use]
pub fn connection_nominated<'a>(
    headers: impl IntoIterator<Item = (&'a str, &'a str)>,
) -> HashSet<String> {
    let mut nominated = HashSet::new();
    for (name, value) in headers {
        if name.eq_ignore_ascii_case("connection") {
            for token in value.split(',') {
                let clean = token.trim().to_ascii_lowercase();
                if !clean.is_empty() {
                    nominated.insert(clean);
                }
            }
        }
    }
    nominated
}

/// Filters HTTP request headers for forwarding across a tunnel boundary: strips RFC 9110
/// hop-by-hop headers (`proxy-*`, `connection`, `Connection`-nominated headers) AND
/// untrusted identity headers (`tailscale-*`, `x-forwarded-user`).
#[must_use]
pub fn filter_request_headers(headers: &[(String, String)]) -> Vec<(String, String)> {
    let nominated = connection_nominated(headers.iter().map(|(k, v)| (k.as_str(), v.as_str())));
    headers
        .iter()
        .filter(|(k, _)| {
            let lower = k.to_ascii_lowercase();
            !is_hop_by_hop(&lower)
                && !nominated.contains(&lower)
                && !is_stripped_identity_header(&lower)
        })
        .cloned()
        .collect()
}

/// Filters HTTP response headers for forwarding across a tunnel boundary: strips RFC 9110
/// hop-by-hop headers (`proxy-*`, `connection`, `Connection`-nominated headers).
#[must_use]
pub fn filter_response_headers(headers: &[(String, String)]) -> Vec<(String, String)> {
    let nominated = connection_nominated(headers.iter().map(|(k, v)| (k.as_str(), v.as_str())));
    headers
        .iter()
        .filter(|(k, _)| {
            let lower = k.to_ascii_lowercase();
            !is_hop_by_hop(&lower) && !nominated.contains(&lower)
        })
        .cloned()
        .collect()
}

/// Returns true if a comma-separated `Connection` header value contains `token`
/// (case-insensitive).
#[must_use]
pub fn header_contains_token(value: &str, token: &str) -> bool {
    value
        .split(',')
        .any(|part| part.trim().eq_ignore_ascii_case(token))
}

/// Returns true if `host` is a known ephemeral random-subdomain tunnel host whose hostname
/// changes on restart and therefore breaks WebAuthn passkeys (`rp_id`).
#[must_use]
pub fn is_ephemeral_tunnel_host(host: &str) -> bool {
    const EPHEMERAL_SUFFIXES: &[&str] = &[
        ".trycloudflare.com",
        ".ngrok-free.app",
        ".ngrok-free.dev",
        ".ngrok.io",
        ".loca.lt",
        ".serveo.net",
    ];
    let h = host.trim().trim_end_matches('.').to_ascii_lowercase();
    EPHEMERAL_SUFFIXES.iter().any(|s| h.ends_with(s))
}

/// HTTP request head forwarded from the relay to the hub.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ReqHead {
    pub method: String,
    pub uri: String,
    pub headers: Vec<(String, String)>,
}

/// HTTP response head forwarded from the hub back to the relay.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ResHead {
    pub status: u16,
    pub headers: Vec<(String, String)>,
}

/// One multiplexed tunnel frame carried inside a WebSocket binary message.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum TunnelFrame {
    ReqHead { id: u32, head: ReqHead },
    ReqBody { id: u32, data: Vec<u8> },
    ReqEnd { id: u32 },
    ResHead { id: u32, head: ResHead },
    ResBody { id: u32, data: Vec<u8> },
    ResEnd { id: u32 },
    Rst { id: u32, reason: String },
}

impl TunnelFrame {
    fn encode_bytes(tag: u8, id: u32, payload: &[u8]) -> Vec<u8> {
        let mut out = Vec::with_capacity(5 + payload.len());
        out.push(tag);
        out.extend_from_slice(&id.to_be_bytes());
        out.extend_from_slice(payload);
        out
    }

    fn encode_head<T: Serialize>(
        tag: u8,
        id: u32,
        head: &T,
        limit_msg: &'static str,
    ) -> io::Result<Vec<u8>> {
        let json =
            serde_json::to_vec(head).map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
        if json.len() > MAX_HEAD_BYTES {
            return Err(io::Error::new(io::ErrorKind::InvalidData, limit_msg));
        }
        Ok(Self::encode_bytes(tag, id, &json))
    }

    /// Encodes the frame as `[tag: u8][stream_id: u32 BE][payload...]`.
    ///
    /// # Errors
    /// Header JSON serialization fails or exceeds [`MAX_HEAD_BYTES`].
    pub fn encode(&self) -> io::Result<Vec<u8>> {
        match self {
            Self::ReqHead { id, head } => Self::encode_head(
                TAG_REQ_HEAD,
                *id,
                head,
                "request headers exceed tunnel limit",
            ),
            Self::ReqBody { id, data } => Ok(Self::encode_bytes(TAG_REQ_BODY, *id, data)),
            Self::ReqEnd { id } => Ok(Self::encode_bytes(TAG_REQ_END, *id, &[])),
            Self::ResHead { id, head } => Self::encode_head(
                TAG_RES_HEAD,
                *id,
                head,
                "response headers exceed tunnel limit",
            ),
            Self::ResBody { id, data } => Ok(Self::encode_bytes(TAG_RES_BODY, *id, data)),
            Self::ResEnd { id } => Ok(Self::encode_bytes(TAG_RES_END, *id, &[])),
            Self::Rst { id, reason } => {
                let bytes = reason.as_bytes();
                let take = bytes.len().min(256);
                Ok(Self::encode_bytes(TAG_RST, *id, &bytes[..take]))
            }
        }
    }

    /// Decodes a binary WebSocket message into a [`TunnelFrame`].
    ///
    /// # Errors
    /// Truncated frame, unknown tag, or invalid header JSON.
    pub fn decode(bytes: &[u8]) -> io::Result<Self> {
        if bytes.len() < 5 {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "truncated tunnel frame",
            ));
        }
        let tag = bytes[0];
        let id = u32::from_be_bytes([bytes[1], bytes[2], bytes[3], bytes[4]]);
        let payload = &bytes[5..];
        match tag {
            TAG_REQ_HEAD => {
                if payload.len() > MAX_HEAD_BYTES {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "request head too large",
                    ));
                }
                let head: ReqHead = serde_json::from_slice(payload)
                    .map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
                Ok(Self::ReqHead { id, head })
            }
            TAG_REQ_BODY => Ok(Self::ReqBody {
                id,
                data: payload.to_vec(),
            }),
            TAG_REQ_END => Ok(Self::ReqEnd { id }),
            TAG_RES_HEAD => {
                if payload.len() > MAX_HEAD_BYTES {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "response head too large",
                    ));
                }
                let head: ResHead = serde_json::from_slice(payload)
                    .map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
                Ok(Self::ResHead { id, head })
            }
            TAG_RES_BODY => Ok(Self::ResBody {
                id,
                data: payload.to_vec(),
            }),
            TAG_RES_END => Ok(Self::ResEnd { id }),
            TAG_RST => Ok(Self::Rst {
                id,
                reason: String::from_utf8_lossy(payload).into_owned(),
            }),
            _ => Err(io::Error::new(
                io::ErrorKind::InvalidData,
                format!("unknown tunnel frame tag {tag}"),
            )),
        }
    }
}

/// Incoming WebSocket event produced by [`WsReader`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum WsEvent {
    Binary(Vec<u8>),
    Ping(Vec<u8>),
    Pong(Vec<u8>),
    Close,
}

/// Trait alias for erased async streams (plain TCP or rustls TLS).
pub trait AsyncIo: AsyncRead + AsyncWrite + Send + Unpin {}
impl<T: AsyncRead + AsyncWrite + Send + Unpin> AsyncIo for T {}

/// Boxed async stream returned by [`connect_websocket`].
pub type BoxedIo = Pin<Box<dyn AsyncIo>>;

/// Cancellation-safe reader of RFC 6455 WebSocket frames.
///
/// Buffers partial reads in `buf` via `AsyncReadExt::read_buf` and stores in-progress
/// fragmented message state across interleaved control frames so `next_event()` is safe
/// to poll inside `tokio::select!`.
pub struct WsReader<R> {
    reader: R,
    buf: BytesMut,
    expect_masked: bool,
    assembled: Option<Vec<u8>>,
    fragments: usize,
}

impl<R> std::fmt::Debug for WsReader<R> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("WsReader")
            .field("expect_masked", &self.expect_masked)
            .field("buffered_bytes", &self.buf.len())
            .field("fragments", &self.fragments)
            .finish_non_exhaustive()
    }
}

/// Writes RFC 6455 WebSocket frames to an async writer.
pub struct WsWriter<W> {
    writer: W,
    client_masked: bool,
}

impl<W> std::fmt::Debug for WsWriter<W> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("WsWriter")
            .field("client_masked", &self.client_masked)
            .finish_non_exhaustive()
    }
}

/// Splits an upgraded async stream into a [`WsReader`] and [`WsWriter`].
/// `is_client = true` masks outgoing frames and expects unmasked incoming frames (RFC 6455).
pub fn split_ws<S: AsyncRead + AsyncWrite + Unpin>(
    stream: S,
    is_client: bool,
) -> (WsReader<ReadHalf<S>>, WsWriter<WriteHalf<S>>) {
    let (r, w) = tokio::io::split(stream);
    (
        WsReader {
            reader: r,
            buf: BytesMut::with_capacity(8192),
            expect_masked: !is_client,
            assembled: None,
            fragments: 0,
        },
        WsWriter {
            writer: w,
            client_masked: is_client,
        },
    )
}

/// Attempts to parse one complete RFC 6455 frame from `buf` without advancing `buf` unless
/// the entire frame is present. Rejects invalid headers/oversized frames immediately.
fn try_parse_frame(
    buf: &mut BytesMut,
    expect_masked: bool,
) -> io::Result<Option<(bool, u8, Vec<u8>)>> {
    if buf.len() < 2 {
        return Ok(None);
    }
    let fin = buf[0] & 0x80 != 0;
    if buf[0] & 0x70 != 0 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "unexpected WebSocket RSV bits",
        ));
    }
    let opcode = buf[0] & 0x0f;
    let masked = buf[1] & 0x80 != 0;
    if masked != expect_masked {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "WebSocket frame masking mismatch",
        ));
    }
    let len_code = buf[1] & 0x7f;
    let (len, mut offset): (usize, usize) = match len_code {
        n @ 0..=125 => (usize::from(n), 2),
        126 => {
            if buf.len() < 4 {
                return Ok(None);
            }
            (usize::from(u16::from_be_bytes([buf[2], buf[3]])), 4)
        }
        127 => {
            if buf.len() < 10 {
                return Ok(None);
            }
            let raw = u64::from_be_bytes([
                buf[2], buf[3], buf[4], buf[5], buf[6], buf[7], buf[8], buf[9],
            ]);
            let len = usize::try_from(raw).map_err(|_| {
                io::Error::new(io::ErrorKind::InvalidData, "WebSocket frame too large")
            })?;
            (len, 10)
        }
        _ => unreachable!(),
    };
    if len > MAX_WS_FRAME {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "WebSocket frame exceeds limit",
        ));
    }
    let mask_len = if masked { 4 } else { 0 };
    let total = offset
        .checked_add(mask_len)
        .and_then(|v| v.checked_add(len))
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "WebSocket frame overflow"))?;
    if buf.len() < total {
        return Ok(None);
    }

    let mask = if masked {
        let m = [
            buf[offset],
            buf[offset + 1],
            buf[offset + 2],
            buf[offset + 3],
        ];
        offset += 4;
        Some(m)
    } else {
        None
    };

    let mut payload = buf[offset..offset + len].to_vec();
    buf.advance(total);
    if let Some(m) = mask {
        for (i, b) in payload.iter_mut().enumerate() {
            *b ^= m[i & 3];
        }
    }
    Ok(Some((fin, opcode, payload)))
}

impl<R: AsyncRead + Unpin> WsReader<R> {
    /// Reads the next WebSocket event in a cancellation-safe manner (reassembling
    /// fragmented binary messages up to [`MAX_WS_FRAME`] and [`MAX_FRAGMENTS`], even when
    /// control frames are interleaved). Returns `Ok(None)` on clean EOF.
    ///
    /// # Errors
    /// Protocol violation, oversized frame, excessive fragments, or underlying I/O error.
    pub async fn next_event(&mut self) -> io::Result<Option<WsEvent>> {
        loop {
            if let Some((fin, opcode, payload)) =
                try_parse_frame(&mut self.buf, self.expect_masked)?
            {
                if let Some(event) = self.handle_frame(fin, opcode, payload)? {
                    return Ok(Some(event));
                }
                continue;
            }
            let n = self.reader.read_buf(&mut self.buf).await?;
            if n == 0 {
                if self.buf.is_empty() && self.assembled.is_none() {
                    return Ok(None);
                }
                return Err(io::Error::new(
                    io::ErrorKind::UnexpectedEof,
                    "truncated WebSocket frame at EOF",
                ));
            }
        }
    }

    fn handle_frame(
        &mut self,
        fin: bool,
        opcode: u8,
        payload: Vec<u8>,
    ) -> io::Result<Option<WsEvent>> {
        // Control frames (Ping, Pong, Close) must never be fragmented and must be <= 125 bytes
        // per RFC 6455 §5.5, and may interleave with fragmented data frames.
        match opcode {
            OP_PING if fin && payload.len() <= 125 => Ok(Some(WsEvent::Ping(payload))),
            OP_PONG if fin && payload.len() <= 125 => Ok(Some(WsEvent::Pong(payload))),
            OP_CLOSE if fin && payload.len() <= 125 => Ok(Some(WsEvent::Close)),
            OP_PING | OP_PONG | OP_CLOSE => Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "invalid WebSocket control frame",
            )),
            OP_BINARY => {
                if self.assembled.is_some() {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "nested fragmented WebSocket message",
                    ));
                }
                if fin {
                    return Ok(Some(WsEvent::Binary(payload)));
                }
                self.assembled = Some(payload);
                self.fragments = 1;
                Ok(None)
            }
            OP_CONTINUATION => {
                let Some(buf) = self.assembled.as_mut() else {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "unexpected WebSocket continuation frame",
                    ));
                };
                self.fragments += 1;
                if self.fragments > MAX_FRAGMENTS {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "fragmented WebSocket message exceeds fragment limit",
                    ));
                }
                if buf.len().saturating_add(payload.len()) > MAX_WS_FRAME {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "fragmented WebSocket message exceeds limit",
                    ));
                }
                buf.extend_from_slice(&payload);
                if fin {
                    self.fragments = 0;
                    return Ok(Some(WsEvent::Binary(
                        self.assembled.take().unwrap_or_default(),
                    )));
                }
                Ok(None)
            }
            _ => Err(io::Error::new(
                io::ErrorKind::InvalidData,
                format!("unsupported WebSocket opcode {opcode:#x}"),
            )),
        }
    }
}

impl<W: AsyncWrite + Unpin> WsWriter<W> {
    async fn write_frame(&mut self, opcode: u8, payload: &[u8]) -> io::Result<()> {
        if payload.len() > MAX_WS_FRAME {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "WebSocket payload exceeds limit",
            ));
        }
        let mut header = Vec::with_capacity(14);
        header.push(0x80 | (opcode & 0x0f));
        let mask_bit = if self.client_masked { 0x80 } else { 0x00 };
        let len = payload.len();
        if len < 126 {
            header.push(mask_bit | u8::try_from(len).unwrap_or(0));
        } else if let Ok(short) = u16::try_from(len) {
            header.push(mask_bit | 0x7e);
            header.extend_from_slice(&short.to_be_bytes());
        } else {
            header.push(mask_bit | 0x7f);
            header.extend_from_slice(&(len as u64).to_be_bytes());
        }
        if self.client_masked {
            let mut mask = [0u8; 4];
            getrandom::fill(&mut mask)
                .map_err(|e| io::Error::other(format!("random mask failed: {e}")))?;
            header.extend_from_slice(&mask);
            self.writer.write_all(&header).await?;
            let mut masked = payload.to_vec();
            for (i, b) in masked.iter_mut().enumerate() {
                *b ^= mask[i & 3];
            }
            self.writer.write_all(&masked).await?;
        } else {
            self.writer.write_all(&header).await?;
            self.writer.write_all(payload).await?;
        }
        self.writer.flush().await
    }

    /// Sends a single binary WebSocket frame.
    ///
    /// # Errors
    /// Payload exceeds [`MAX_WS_FRAME`] or writing fails.
    pub async fn write_binary(&mut self, payload: &[u8]) -> io::Result<()> {
        self.write_frame(OP_BINARY, payload).await
    }

    /// Sends a WebSocket Ping frame (payload truncated to 125 bytes per RFC 6455).
    ///
    /// # Errors
    /// Writing fails.
    pub async fn write_ping(&mut self, payload: &[u8]) -> io::Result<()> {
        let len = payload.len().min(125);
        self.write_frame(OP_PING, &payload[..len]).await
    }

    /// Sends a WebSocket Pong frame (payload truncated to 125 bytes per RFC 6455).
    ///
    /// # Errors
    /// Writing fails.
    pub async fn write_pong(&mut self, payload: &[u8]) -> io::Result<()> {
        let len = payload.len().min(125);
        self.write_frame(OP_PONG, &payload[..len]).await
    }

    /// Sends a WebSocket Close frame.
    ///
    /// # Errors
    /// Writing fails.
    pub async fn write_close(&mut self) -> io::Result<()> {
        self.write_frame(OP_CLOSE, &[]).await
    }
}

/// Outbound message queued to the shared WebSocket writer task.
#[derive(Debug)]
pub enum WsOutbound {
    Binary(Vec<u8>),
    Ping(Vec<u8>),
    Pong(Vec<u8>),
    Close,
}

/// Spawns a bounded background writer task driving `ws_tx` from an `mpsc` outbox.
#[must_use]
pub fn spawn_ws_writer<W: AsyncWrite + Unpin + Send + 'static>(
    mut ws_tx: WsWriter<W>,
    cap: usize,
) -> (
    tokio::sync::mpsc::Sender<WsOutbound>,
    tokio::task::JoinHandle<()>,
) {
    let (out_tx, mut out_rx) = tokio::sync::mpsc::channel::<WsOutbound>(cap);
    let task = tokio::spawn(async move {
        while let Some(msg) = out_rx.recv().await {
            let res = match msg {
                WsOutbound::Binary(bytes) => ws_tx.write_binary(&bytes).await,
                WsOutbound::Ping(payload) => ws_tx.write_ping(&payload).await,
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
    (out_tx, task)
}

/// Best-effort close frame via `try_send` (so a full outbox never hangs shutdown) and
/// bounded graceful writer drain, aborting the writer task if the TCP socket is stalled.
pub async fn close_and_shutdown_writer(
    out_tx: tokio::sync::mpsc::Sender<WsOutbound>,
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

/// Encodes `frame` and awaits delivery to the outbound WebSocket queue. Returns `false` if
/// encoding fails or the writer channel is closed.
pub async fn send_frame(
    out_tx: &tokio::sync::mpsc::Sender<WsOutbound>,
    frame: &TunnelFrame,
) -> bool {
    let Ok(encoded) = frame.encode() else {
        return false;
    };
    out_tx.send(WsOutbound::Binary(encoded)).await.is_ok()
}

/// Non-blocking best-effort `Rst` frame enqueue (never blocks the shared reader loop).
pub fn try_send_rst(out_tx: &tokio::sync::mpsc::Sender<WsOutbound>, id: u32, reason: &str) {
    if let Ok(encoded) = (TunnelFrame::Rst {
        id,
        reason: reason.to_owned(),
    })
    .encode()
    {
        let _ = out_tx.try_send(WsOutbound::Binary(encoded));
    }
}

/// Awaits delivery of an `Rst` frame on the outbound WebSocket queue.
pub async fn send_rst(
    out_tx: &tokio::sync::mpsc::Sender<WsOutbound>,
    id: u32,
    reason: impl Into<String>,
) {
    let _ = send_frame(
        out_tx,
        &TunnelFrame::Rst {
            id,
            reason: reason.into(),
        },
    )
    .await;
}

/// Errors returned while connecting a hub to a relay server.
#[derive(Debug)]
pub enum ConnectError {
    /// Relay rejected the hub's credentials or subdomain (`401` / `403`).
    Rejected { status: u16, body: String },
    /// Transport, TLS, or WebSocket handshake error.
    Transport(String),
}

impl std::fmt::Display for ConnectError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Rejected { status, body } => {
                if body.is_empty() {
                    write!(f, "relay rejected tunnel authentication (HTTP {status})")
                } else {
                    write!(
                        f,
                        "relay rejected tunnel authentication (HTTP {status}): {body}"
                    )
                }
            }
            Self::Transport(msg) => f.write_str(msg),
        }
    }
}

impl std::error::Error for ConnectError {}

fn build_tls_connector() -> Result<tokio_rustls::TlsConnector, String> {
    use rustls_platform_verifier::BuilderVerifierExt as _;
    let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
    let mut cfg = rustls::ClientConfig::builder_with_provider(provider)
        .with_safe_default_protocol_versions()
        .map_err(|e| format!("TLS config error: {e}"))?
        .with_platform_verifier()
        .map_err(|e| format!("platform TLS verifier error: {e}"))?
        .with_no_client_auth();
    cfg.alpn_protocols = vec![b"http/1.1".to_vec()];
    Ok(tokio_rustls::TlsConnector::from(Arc::new(cfg)))
}

async fn verify_handshake_response(io: &mut BoxedIo, key: &str) -> Result<(), ConnectError> {
    // Read response headers byte-by-byte up to `\r\n\r\n` so zero WebSocket frame
    // bytes are buffered ahead of `WsReader`.
    let mut head = Vec::with_capacity(512);
    let mut byte = [0u8; 1];
    while !head.ends_with(b"\r\n\r\n") {
        if head.len() >= MAX_HANDSHAKE_BYTES {
            return Err(ConnectError::Transport(
                "relay handshake response headers too long".to_owned(),
            ));
        }
        let n = io
            .read(&mut byte)
            .await
            .map_err(|e| ConnectError::Transport(format!("handshake read failed: {e}")))?;
        if n == 0 {
            return Err(ConnectError::Transport(
                "relay closed connection during handshake".to_owned(),
            ));
        }
        head.push(byte[0]);
    }

    let head_str = String::from_utf8_lossy(&head);
    let mut lines = head_str.split("\r\n");
    let status_line = lines.next().unwrap_or_default();
    let status: u16 = status_line
        .split_whitespace()
        .nth(1)
        .and_then(|s| s.parse().ok())
        .ok_or_else(|| {
            ConnectError::Transport(format!("malformed relay HTTP status: {status_line:?}"))
        })?;
    if status == 401 || status == 403 {
        let mut body_buf = vec![0u8; 256];
        let n = tokio::time::timeout(Duration::from_millis(200), io.read(&mut body_buf))
            .await
            .ok()
            .and_then(Result::ok)
            .unwrap_or(0);
        let body = String::from_utf8_lossy(&body_buf[..n]).trim().to_owned();
        return Err(ConnectError::Rejected { status, body });
    }
    if status != 101 {
        return Err(ConnectError::Transport(format!(
            "relay did not upgrade to WebSocket (HTTP {status})"
        )));
    }
    let want_accept = accept_key(key);
    let mut got_accept = false;
    let mut got_upgrade = false;
    let mut got_connection = false;
    for line in lines {
        if let Some((k, v)) = line.split_once(':') {
            let k = k.trim();
            let v = v.trim();
            if k.eq_ignore_ascii_case("sec-websocket-accept") && v == want_accept {
                got_accept = true;
            } else if k.eq_ignore_ascii_case("upgrade") && v.eq_ignore_ascii_case("websocket") {
                got_upgrade = true;
            } else if k.eq_ignore_ascii_case("connection") && header_contains_token(v, "upgrade") {
                got_connection = true;
            }
        }
    }
    if !got_accept || !got_upgrade || !got_connection {
        return Err(ConnectError::Transport(
            "relay sent incomplete WebSocket upgrade headers".to_owned(),
        ));
    }
    Ok(())
}

/// Opens an authenticated outbound WebSocket tunnel connection to `relay_url`.
///
/// Validates `subdomain` and `token` (preventing CRLF header injection) and handles
/// bracketed IPv6 literals such as `http://[::1]:8443`.
///
/// # Errors
/// Returns [`ConnectError::Rejected`] on `401`/`403` and [`ConnectError::Transport`] on
/// invalid parameters, network, TLS, or WebSocket handshake failures.
pub async fn connect_websocket(
    relay_url: &url::Url,
    subdomain: &str,
    token: &str,
) -> Result<(WsReader<ReadHalf<BoxedIo>>, WsWriter<WriteHalf<BoxedIo>>), ConnectError> {
    if !is_valid_subdomain(subdomain) {
        return Err(ConnectError::Transport(format!(
            "invalid subdomain {subdomain:?}"
        )));
    }
    validate_tunnel_token(token).map_err(ConnectError::Transport)?;

    let use_tls = match relay_url.scheme() {
        "https" => true,
        "http" => false,
        other => {
            return Err(ConnectError::Transport(format!(
                "unsupported relay_url scheme {other:?}"
            )));
        }
    };
    let raw_host = relay_url
        .host_str()
        .ok_or_else(|| ConnectError::Transport("relay_url has no host".to_owned()))?;
    // `url::Url::host_str()` includes `[` and `]` around IPv6 literals. Keep brackets for
    // the HTTP `Host` header, but strip them for `TcpStream::connect` and TLS `ServerName`.
    let dial_host = raw_host.trim_matches(['[', ']']);
    let port = relay_url.port().unwrap_or(if use_tls { 443 } else { 80 });
    let host_header = if relay_url.port().is_some() {
        format!("{raw_host}:{port}")
    } else {
        raw_host.to_owned()
    };
    let request_path = format!("{}{TUNNEL_PATH}", relay_url.path().trim_end_matches('/'));

    let connect_fut = async {
        let tcp = TcpStream::connect((dial_host, port))
            .await
            .map_err(|e| ConnectError::Transport(format!("connect {dial_host}:{port}: {e}")))?;
        let _ = tcp.set_nodelay(true);
        let mut io: BoxedIo = if use_tls {
            let connector = build_tls_connector().map_err(ConnectError::Transport)?;
            let server_name = ServerName::try_from(dial_host.to_owned()).map_err(|e| {
                ConnectError::Transport(format!("invalid TLS host {dial_host:?}: {e}"))
            })?;
            let tls = connector
                .connect(server_name, tcp)
                .await
                .map_err(|e| ConnectError::Transport(format!("TLS handshake failed: {e}")))?;
            Box::pin(tls)
        } else {
            Box::pin(tcp)
        };

        let mut nonce = [0u8; 16];
        getrandom::fill(&mut nonce)
            .map_err(|e| ConnectError::Transport(format!("random key failed: {e}")))?;
        let key = base64::engine::general_purpose::STANDARD.encode(nonce);
        let req = format!(
            "GET {request_path} HTTP/1.1\r\n\
             Host: {host_header}\r\n\
             Upgrade: websocket\r\n\
             Connection: Upgrade\r\n\
             Sec-WebSocket-Key: {key}\r\n\
             Sec-WebSocket-Version: 13\r\n\
             Authorization: Bearer {token}\r\n\
             X-Mixtape-Subdomain: {subdomain}\r\n\
             \r\n"
        );
        io.write_all(req.as_bytes())
            .await
            .map_err(|e| ConnectError::Transport(format!("handshake write failed: {e}")))?;
        io.flush()
            .await
            .map_err(|e| ConnectError::Transport(format!("handshake flush failed: {e}")))?;

        verify_handshake_response(&mut io, &key).await?;
        Ok(split_ws(io, true))
    };

    tokio::time::timeout(HANDSHAKE_TIMEOUT, connect_fut)
        .await
        .map_err(|_| ConnectError::Transport("relay handshake timed out".to_owned()))?
}

#[cfg(test)]
mod tests {
    use super::*;

    fn raw_unmasked_frame(fin: bool, opcode: u8, payload: &[u8]) -> Vec<u8> {
        let mut out = Vec::new();
        out.push((if fin { 0x80 } else { 0x00 }) | (opcode & 0x0f));
        let len = payload.len();
        if len < 126 {
            out.push(u8::try_from(len).unwrap());
        } else {
            out.push(0x7e);
            out.extend_from_slice(&u16::try_from(len).unwrap().to_be_bytes());
        }
        out.extend_from_slice(payload);
        out
    }

    #[test]
    fn rfc6455_accept_key_vector() {
        assert_eq!(
            accept_key("dGhlIHNhbXBsZSBub25jZQ=="),
            "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
        );
    }

    #[test]
    fn subdomain_validation_rules() {
        for ok in ["a", "alice", "my-hub-1", "a1b2c3"] {
            assert!(is_valid_subdomain(ok), "{ok}");
        }
        for bad in [
            "",
            "-alice",
            "alice-",
            "Alice",
            "a.b",
            "a_b",
            "www",
            "relay",
            "admin",
            &"a".repeat(64),
        ] {
            assert!(!is_valid_subdomain(bad), "{bad}");
        }
    }

    #[test]
    fn ephemeral_tunnel_hosts_are_detected() {
        assert!(is_ephemeral_tunnel_host("random-words.trycloudflare.com"));
        assert!(is_ephemeral_tunnel_host("abc123.ngrok-free.app"));
        assert!(is_ephemeral_tunnel_host("xyz.loca.lt"));
        assert!(!is_ephemeral_tunnel_host("hub.example.com"));
        assert!(!is_ephemeral_tunnel_host("alice.hub.mixtapeai.dev"));
        assert!(!is_ephemeral_tunnel_host("localhost"));
    }

    #[test]
    fn header_filtering_strips_identity_proxy_and_connection_nominated_headers() {
        let raw = vec![
            ("host".to_owned(), "alice.hub.example.com".to_owned()),
            (
                "connection".to_owned(),
                "keep-alive, X-Custom-Hop".to_owned(),
            ),
            ("x-custom-hop".to_owned(), "drop-me".to_owned()),
            ("proxy-connection".to_owned(), "keep-alive".to_owned()),
            ("tailscale-user-login".to_owned(), "owner@github".to_owned()),
            ("tailscale-user-name".to_owned(), "Owner".to_owned()),
            ("x-forwarded-user".to_owned(), "owner".to_owned()),
            ("cookie".to_owned(), "__Host-mixtape=abc".to_owned()),
        ];
        let req_filtered = filter_request_headers(&raw);
        let keys: Vec<&str> = req_filtered.iter().map(|(k, _)| k.as_str()).collect();
        assert_eq!(keys, vec!["host", "cookie"]);

        let resp_filtered = filter_response_headers(&raw);
        let resp_keys: Vec<&str> = resp_filtered.iter().map(|(k, _)| k.as_str()).collect();
        assert!(!resp_keys.contains(&"connection"));
        assert!(!resp_keys.contains(&"x-custom-hop"));
        assert!(!resp_keys.contains(&"proxy-connection"));
    }

    #[test]
    fn tunnel_frame_round_trip() {
        let frames = [
            TunnelFrame::ReqHead {
                id: 7,
                head: ReqHead {
                    method: "POST".to_owned(),
                    uri: "/api/events?x=1".to_owned(),
                    headers: vec![("host".to_owned(), "alice.hub.example.com".to_owned())],
                },
            },
            TunnelFrame::ReqBody {
                id: 7,
                data: b"hello".to_vec(),
            },
            TunnelFrame::ReqEnd { id: 7 },
            TunnelFrame::ResHead {
                id: 7,
                head: ResHead {
                    status: 200,
                    headers: vec![
                        ("set-cookie".to_owned(), "a=1".to_owned()),
                        ("set-cookie".to_owned(), "b=2".to_owned()),
                    ],
                },
            },
            TunnelFrame::ResBody {
                id: 7,
                data: b"event: update\ndata: 1\n\n".to_vec(),
            },
            TunnelFrame::ResEnd { id: 7 },
            TunnelFrame::Rst {
                id: 7,
                reason: "client closed".to_owned(),
            },
        ];
        for f in frames {
            let raw = f.encode().unwrap();
            let decoded = TunnelFrame::decode(&raw).unwrap();
            assert_eq!(decoded, f);
        }
    }

    #[tokio::test]
    async fn ws_reader_and_writer_round_trip_masked_and_unmasked() {
        let (a, b) = tokio::io::duplex(4096);
        let (mut cr, mut cw) = split_ws(a, true);
        let (mut sr, mut sw) = split_ws(b, false);

        cw.write_binary(b"from-client").await.unwrap();
        assert_eq!(
            sr.next_event().await.unwrap(),
            Some(WsEvent::Binary(b"from-client".to_vec()))
        );

        sw.write_binary(b"from-server").await.unwrap();
        assert_eq!(
            cr.next_event().await.unwrap(),
            Some(WsEvent::Binary(b"from-server".to_vec()))
        );

        sw.write_ping(b"hi").await.unwrap();
        assert_eq!(
            cr.next_event().await.unwrap(),
            Some(WsEvent::Ping(b"hi".to_vec()))
        );
        cw.write_pong(b"hi").await.unwrap();
        assert_eq!(
            sr.next_event().await.unwrap(),
            Some(WsEvent::Pong(b"hi".to_vec()))
        );

        cw.write_close().await.unwrap();
        assert_eq!(sr.next_event().await.unwrap(), Some(WsEvent::Close));
    }

    /// Regression test (Finding #1): cancelling `next_event()` mid-frame inside
    /// `tokio::select!` must preserve already-read bytes and never desynchronize framing.
    #[tokio::test]
    async fn ws_reader_is_cancellation_safe_mid_frame() {
        let (client_io, mut server_io) = tokio::io::duplex(4096);
        let (mut cr, _cw) = split_ws(client_io, true);

        let full_frame = raw_unmasked_frame(true, OP_BINARY, b"hello-cancellation-safe-world!");
        let split_at = 7;

        // Write only the first 7 bytes (header + partial payload).
        server_io.write_all(&full_frame[..split_at]).await.unwrap();

        // Race `cr.next_event()` against a short timer so it reads partial bytes and gets cancelled!
        tokio::select! {
            _ = cr.next_event() => panic!("frame is incomplete, must not complete yet"),
            () = tokio::time::sleep(Duration::from_millis(20)) => {}
        }

        // Now write the rest of the frame plus a second frame back-to-back.
        server_io.write_all(&full_frame[split_at..]).await.unwrap();
        server_io
            .write_all(&raw_unmasked_frame(true, OP_BINARY, b"second-frame"))
            .await
            .unwrap();

        assert_eq!(
            cr.next_event().await.unwrap(),
            Some(WsEvent::Binary(b"hello-cancellation-safe-world!".to_vec()))
        );
        assert_eq!(
            cr.next_event().await.unwrap(),
            Some(WsEvent::Binary(b"second-frame".to_vec()))
        );
    }

    /// Regression test (Finding #3): fragmented binary messages survive interleaved
    /// Ping/Pong control frames; invalid `OP_CLOSE` and >`MAX_FRAGMENTS` are rejected.
    #[tokio::test]
    async fn ws_reader_handles_interleaved_pings_and_enforces_close_and_fragment_limits() {
        // 1. Fragmented message with interleaved Ping and Pong.
        let (client_io, mut server_io) = tokio::io::duplex(4096);
        let (mut cr, _cw) = split_ws(client_io, true);
        server_io
            .write_all(&raw_unmasked_frame(false, OP_BINARY, b"part1-"))
            .await
            .unwrap();
        server_io
            .write_all(&raw_unmasked_frame(true, OP_PING, b"p1"))
            .await
            .unwrap();
        server_io
            .write_all(&raw_unmasked_frame(false, OP_CONTINUATION, b"part2-"))
            .await
            .unwrap();
        server_io
            .write_all(&raw_unmasked_frame(true, OP_PONG, b"p2"))
            .await
            .unwrap();
        server_io
            .write_all(&raw_unmasked_frame(true, OP_CONTINUATION, b"part3"))
            .await
            .unwrap();

        assert_eq!(
            cr.next_event().await.unwrap(),
            Some(WsEvent::Ping(b"p1".to_vec()))
        );
        assert_eq!(
            cr.next_event().await.unwrap(),
            Some(WsEvent::Pong(b"p2".to_vec()))
        );
        assert_eq!(
            cr.next_event().await.unwrap(),
            Some(WsEvent::Binary(b"part1-part2-part3".to_vec()))
        );

        // 2. Fragmented OP_CLOSE (`!fin`) is rejected.
        let (c2, mut s2) = tokio::io::duplex(1024);
        let (mut r2, _) = split_ws(c2, true);
        s2.write_all(&raw_unmasked_frame(false, OP_CLOSE, b""))
            .await
            .unwrap();
        assert!(r2.next_event().await.is_err());

        // 3. Oversized OP_CLOSE (`> 125` bytes) is rejected.
        let (c3, mut s3) = tokio::io::duplex(1024);
        let (mut r3, _) = split_ws(c3, true);
        s3.write_all(&raw_unmasked_frame(true, OP_CLOSE, &[b'x'; 126]))
            .await
            .unwrap();
        assert!(r3.next_event().await.is_err());

        // 4. Exceeding MAX_FRAGMENTS (e.g. 0-byte continuation flood) is rejected.
        let (c4, mut s4) = tokio::io::duplex(8192);
        let (mut r4, _) = split_ws(c4, true);
        s4.write_all(&raw_unmasked_frame(false, OP_BINARY, b"a"))
            .await
            .unwrap();
        for _ in 0..MAX_FRAGMENTS {
            s4.write_all(&raw_unmasked_frame(false, OP_CONTINUATION, b""))
                .await
                .unwrap();
        }
        assert!(r4.next_event().await.is_err());
    }

    /// Regression test (Finding #8): `connect_websocket` rejects CRLF tokens and invalid
    /// subdomains before dialing.
    #[tokio::test]
    async fn connect_websocket_rejects_crlf_token_and_bad_subdomain() {
        let url = url::Url::parse("http://127.0.0.1:1").unwrap();
        assert!(
            connect_websocket(&url, "alice", "good\r\nX-Injected: 1")
                .await
                .is_err()
        );
        assert!(
            connect_websocket(&url, "alice\r\nEvil: 1", "token")
                .await
                .is_err()
        );
        assert!(connect_websocket(&url, "BAD_SLUG", "token").await.is_err());
    }
}
