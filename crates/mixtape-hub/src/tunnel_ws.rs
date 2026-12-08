//! Async RFC 6455 WebSocket transport and multiplexed HTTP/SSE tunnel framing shared by
//! the hub's outbound relay adapter (`tunnel.rs`) and the `mxtp relay` server (`relay.rs`).
//!
//! Uses only crates already present in the workspace lockfile (`tokio`, `tokio-rustls`,
//! `rustls-platform-verifier`, `sha1`, `base64`, `serde_json`, `getrandom`).

use std::io;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use base64::Engine as _;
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
/// Maximum HTTP upgrade handshake response bytes (16 KiB).
const MAX_HANDSHAKE_BYTES: usize = 16 * 1024;
/// Maximum serialized request/response header block (64 KiB).
pub const MAX_HEAD_BYTES: usize = 64 * 1024;
/// Chunk size when streaming HTTP request/response bodies through the tunnel.
pub const BODY_CHUNK_SIZE: usize = 64 * 1024;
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

/// Returns true for RFC 9110 §7.6.1 hop-by-hop headers that must not be forwarded across
/// proxy boundaries.
#[must_use]
pub fn is_hop_by_hop(name: &str) -> bool {
    matches!(
        name.to_ascii_lowercase().as_str(),
        "connection"
            | "keep-alive"
            | "proxy-authenticate"
            | "proxy-authorization"
            | "te"
            | "trailers"
            | "transfer-encoding"
            | "upgrade"
    )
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
    /// Encodes the frame as `[tag: u8][stream_id: u32 BE][payload...]`.
    ///
    /// # Errors
    /// Header JSON serialization fails or exceeds [`MAX_HEAD_BYTES`].
    pub fn encode(&self) -> io::Result<Vec<u8>> {
        let mut out = Vec::new();
        match self {
            Self::ReqHead { id, head } => {
                let json = serde_json::to_vec(head)
                    .map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
                if json.len() > MAX_HEAD_BYTES {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "request headers exceed tunnel limit",
                    ));
                }
                out.reserve(5 + json.len());
                out.push(TAG_REQ_HEAD);
                out.extend_from_slice(&id.to_be_bytes());
                out.extend_from_slice(&json);
            }
            Self::ReqBody { id, data } => {
                out.reserve(5 + data.len());
                out.push(TAG_REQ_BODY);
                out.extend_from_slice(&id.to_be_bytes());
                out.extend_from_slice(data);
            }
            Self::ReqEnd { id } => {
                out.reserve(5);
                out.push(TAG_REQ_END);
                out.extend_from_slice(&id.to_be_bytes());
            }
            Self::ResHead { id, head } => {
                let json = serde_json::to_vec(head)
                    .map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
                if json.len() > MAX_HEAD_BYTES {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "response headers exceed tunnel limit",
                    ));
                }
                out.reserve(5 + json.len());
                out.push(TAG_RES_HEAD);
                out.extend_from_slice(&id.to_be_bytes());
                out.extend_from_slice(&json);
            }
            Self::ResBody { id, data } => {
                out.reserve(5 + data.len());
                out.push(TAG_RES_BODY);
                out.extend_from_slice(&id.to_be_bytes());
                out.extend_from_slice(data);
            }
            Self::ResEnd { id } => {
                out.reserve(5);
                out.push(TAG_RES_END);
                out.extend_from_slice(&id.to_be_bytes());
            }
            Self::Rst { id, reason } => {
                let bytes = reason.as_bytes();
                let take = bytes.len().min(256);
                out.reserve(5 + take);
                out.push(TAG_RST);
                out.extend_from_slice(&id.to_be_bytes());
                out.extend_from_slice(&bytes[..take]);
            }
        }
        Ok(out)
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

/// Reads RFC 6455 WebSocket frames from an async reader.
pub struct WsReader<R> {
    reader: R,
    expect_masked: bool,
}

impl<R> std::fmt::Debug for WsReader<R> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("WsReader")
            .field("expect_masked", &self.expect_masked)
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
            expect_masked: !is_client,
        },
        WsWriter {
            writer: w,
            client_masked: is_client,
        },
    )
}

impl<R: AsyncRead + Unpin> WsReader<R> {
    async fn read_raw_frame(&mut self, allow_eof: bool) -> io::Result<Option<(bool, u8, Vec<u8>)>> {
        let mut header = [0u8; 2];
        match self.reader.read_exact(&mut header).await {
            Ok(_) => {}
            Err(e) if e.kind() == io::ErrorKind::UnexpectedEof && allow_eof => return Ok(None),
            Err(e) => return Err(e),
        }
        let fin = header[0] & 0x80 != 0;
        if header[0] & 0x70 != 0 {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "unexpected WebSocket RSV bits",
            ));
        }
        let opcode = header[0] & 0x0f;
        let masked = header[1] & 0x80 != 0;
        if masked != self.expect_masked {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "WebSocket frame masking mismatch",
            ));
        }
        let len: usize = match header[1] & 0x7f {
            n @ 0..=125 => usize::from(n),
            126 => {
                let mut ext = [0u8; 2];
                self.reader.read_exact(&mut ext).await?;
                usize::from(u16::from_be_bytes(ext))
            }
            127 => {
                let mut ext = [0u8; 8];
                self.reader.read_exact(&mut ext).await?;
                usize::try_from(u64::from_be_bytes(ext)).map_err(|_| {
                    io::Error::new(io::ErrorKind::InvalidData, "WebSocket frame too large")
                })?
            }
            _ => unreachable!(),
        };
        if len > MAX_WS_FRAME {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "WebSocket frame exceeds limit",
            ));
        }
        let mask = if masked {
            let mut m = [0u8; 4];
            self.reader.read_exact(&mut m).await?;
            Some(m)
        } else {
            None
        };
        let mut payload = vec![0u8; len];
        if len > 0 {
            self.reader.read_exact(&mut payload).await?;
        }
        if let Some(m) = mask {
            for (i, b) in payload.iter_mut().enumerate() {
                *b ^= m[i & 3];
            }
        }
        Ok(Some((fin, opcode, payload)))
    }

    /// Reads the next WebSocket event (reassembling fragmented binary messages up to
    /// [`MAX_WS_FRAME`]). Returns `Ok(None)` on clean EOF.
    ///
    /// # Errors
    /// Protocol violation, oversized frame, or underlying I/O error.
    pub async fn next_event(&mut self) -> io::Result<Option<WsEvent>> {
        let mut assembled: Option<Vec<u8>> = None;
        loop {
            let Some((fin, opcode, payload)) = self.read_raw_frame(assembled.is_none()).await?
            else {
                return Ok(None);
            };
            // Control frames may be interleaved with fragmented data frames (RFC 6455 §5.5).
            match opcode {
                OP_PING if fin && payload.len() <= 125 => return Ok(Some(WsEvent::Ping(payload))),
                OP_PONG if fin && payload.len() <= 125 => return Ok(Some(WsEvent::Pong(payload))),
                OP_PING | OP_PONG => {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "invalid WebSocket control frame",
                    ));
                }
                OP_CLOSE => return Ok(Some(WsEvent::Close)),
                OP_BINARY => {
                    if assembled.is_some() {
                        return Err(io::Error::new(
                            io::ErrorKind::InvalidData,
                            "nested fragmented WebSocket message",
                        ));
                    }
                    if fin {
                        return Ok(Some(WsEvent::Binary(payload)));
                    }
                    assembled = Some(payload);
                }
                OP_CONTINUATION => {
                    let Some(buf) = assembled.as_mut() else {
                        return Err(io::Error::new(
                            io::ErrorKind::InvalidData,
                            "unexpected WebSocket continuation frame",
                        ));
                    };
                    if buf.len().saturating_add(payload.len()) > MAX_WS_FRAME {
                        return Err(io::Error::new(
                            io::ErrorKind::InvalidData,
                            "fragmented WebSocket message exceeds limit",
                        ));
                    }
                    buf.extend_from_slice(&payload);
                    if fin {
                        return Ok(Some(WsEvent::Binary(assembled.take().unwrap_or_default())));
                    }
                }
                _ => {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        format!("unsupported WebSocket opcode {opcode:#x}"),
                    ));
                }
            }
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
    let accepted = lines.any(|l| {
        l.split_once(':').is_some_and(|(k, v)| {
            k.trim().eq_ignore_ascii_case("sec-websocket-accept") && v.trim() == want_accept
        })
    });
    if !accepted {
        return Err(ConnectError::Transport(
            "relay sent invalid Sec-WebSocket-Accept".to_owned(),
        ));
    }
    Ok(())
}

/// Opens an authenticated outbound WebSocket tunnel connection to `relay_url`.
///
/// # Errors
/// Returns [`ConnectError::Rejected`] on `401`/`403` and [`ConnectError::Transport`] on
/// network, TLS, or WebSocket handshake failures.
pub async fn connect_websocket(
    relay_url: &url::Url,
    subdomain: &str,
    token: &str,
) -> Result<(WsReader<ReadHalf<BoxedIo>>, WsWriter<WriteHalf<BoxedIo>>), ConnectError> {
    let use_tls = match relay_url.scheme() {
        "https" => true,
        "http" => false,
        other => {
            return Err(ConnectError::Transport(format!(
                "unsupported relay_url scheme {other:?}"
            )));
        }
    };
    let host = relay_url
        .host_str()
        .ok_or_else(|| ConnectError::Transport("relay_url has no host".to_owned()))?;
    let port = relay_url.port().unwrap_or(if use_tls { 443 } else { 80 });
    let host_header = if relay_url.port().is_some() {
        format!("{host}:{port}")
    } else {
        host.to_owned()
    };
    let request_path = format!("{}{TUNNEL_PATH}", relay_url.path().trim_end_matches('/'));

    let connect_fut = async {
        let tcp = TcpStream::connect((host, port))
            .await
            .map_err(|e| ConnectError::Transport(format!("connect {host}:{port}: {e}")))?;
        let _ = tcp.set_nodelay(true);
        let mut io: BoxedIo = if use_tls {
            let connector = build_tls_connector().map_err(ConnectError::Transport)?;
            let server_name = ServerName::try_from(host.to_owned())
                .map_err(|e| ConnectError::Transport(format!("invalid TLS host {host:?}: {e}")))?;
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
}
