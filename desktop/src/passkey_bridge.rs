//! Zero-capability, origin-bound loopback HTTP bridge for native desktop passkeys.
//!
//! The `hub` webview receives ZERO Tauri IPC capabilities. Instead, when the hub window
//! opens for a paired `hub_origin`, Mixtape Desktop starts this loopback-only HTTP server
//! on `127.0.0.1:0` with a per-launch 256-bit bearer token and injects a small
//! `initialization_script` solely into the `hub` webview's top frame.
//!
//! Every HTTP request is gated on:
//! - Exact `Host: 127.0.0.1:<port>`
//! - Exact `Origin: <hub_origin>` (echoed in `Access-Control-Allow-Origin`, never `*`)
//! - `OPTIONS` CORS + Private Network Access (`Access-Control-Allow-Private-Network: true`)
//! - Constant-time `Authorization: Bearer <token>` on every non-`OPTIONS` route
//! - Bounded header (16 KiB) and body (64 KiB) sizes and short socket I/O timeouts.

use std::fmt::{self, Write as _};
use std::io::{Read as _, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::thread::{self, JoinHandle};
use std::time::Duration;

use serde::Serialize;
use tauri::Url;
use zeroize::Zeroizing;

use crate::biometric::UserVerifier;
use crate::passkey::{CreateOptions, GetOptions, PasskeyError, PasskeyStore, b64url_encode};

const MAX_HEADER_BYTES: usize = 16 * 1024;
const MAX_BODY_BYTES: usize = 64 * 1024;
const MAX_CONCURRENT_CONNS: usize = 16;
const READ_TIMEOUT: Duration = Duration::from_secs(5);
const WRITE_TIMEOUT: Duration = Duration::from_secs(5);

struct BridgeState {
    hub_origin: String,
    hub_rp_id: String,
    port: u16,
    token: Zeroizing<String>,
    store: Arc<PasskeyStore>,
    verifier: Arc<dyn UserVerifier>,
    active_conns: AtomicUsize,
}

/// Running loopback passkey bridge bound to one paired `hub_origin`.
/// Dropping the bridge stops its listener thread cleanly.
pub struct PasskeyBridge {
    addr: SocketAddr,
    hub_origin: String,
    token: Zeroizing<String>,
    shutdown: Arc<AtomicBool>,
    thread: Option<JoinHandle<()>>,
}

impl fmt::Debug for PasskeyBridge {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("PasskeyBridge")
            .field("addr", &self.addr)
            .field("hub_origin", &self.hub_origin)
            .field("token", &"<redacted>")
            .finish_non_exhaustive()
    }
}

impl Drop for PasskeyBridge {
    fn drop(&mut self) {
        self.shutdown.store(true, Ordering::SeqCst);
        // Unblock the accept() call on the listener thread.
        let _ = TcpStream::connect_timeout(&self.addr, Duration::from_millis(100));
        if let Some(handle) = self.thread.take() {
            let _ = handle.join();
        }
    }
}

impl PasskeyBridge {
    /// Starts a new loopback-only bridge on `127.0.0.1:0` bound strictly to `hub_origin`.
    ///
    /// # Errors
    /// Returns an error if `hub_origin` is not a valid canonical origin, OS randomness
    /// fails, or `127.0.0.1:0` cannot be bound.
    pub fn start(
        hub_origin: &str,
        store: Arc<PasskeyStore>,
        verifier: Arc<dyn UserVerifier>,
    ) -> Result<Self, String> {
        let (canonical_origin, rp_id) = parse_bridge_origin(hub_origin)?;

        let mut token_raw = Zeroizing::new([0u8; 32]);
        getrandom::fill(token_raw.as_mut())
            .map_err(|e| format!("couldn't generate bridge token: {e}"))?;
        let token = Zeroizing::new(b64url_encode(token_raw.as_ref()));

        let listener = TcpListener::bind(("127.0.0.1", 0))
            .map_err(|e| format!("couldn't bind loopback passkey bridge: {e}"))?;
        let addr = listener
            .local_addr()
            .map_err(|e| format!("couldn't inspect bridge socket address: {e}"))?;

        let shutdown = Arc::new(AtomicBool::new(false));
        let state = Arc::new(BridgeState {
            hub_origin: canonical_origin.clone(),
            hub_rp_id: rp_id,
            port: addr.port(),
            token: token.clone(),
            store,
            verifier,
            active_conns: AtomicUsize::new(0),
        });

        let shutdown_bg = Arc::clone(&shutdown);
        let thread = thread::Builder::new()
            .name("mixtape-passkey-bridge".to_owned())
            .spawn(move || serve_loop(&listener, &state, &shutdown_bg))
            .map_err(|e| format!("couldn't start bridge thread: {e}"))?;

        Ok(Self {
            addr,
            hub_origin: canonical_origin,
            token,
            shutdown,
            thread: Some(thread),
        })
    }

    /// Loopback socket address (`127.0.0.1:<port>`).
    #[must_use]
    pub const fn addr(&self) -> SocketAddr {
        self.addr
    }

    /// Bound loopback port.
    #[must_use]
    pub const fn port(&self) -> u16 {
        self.addr.port()
    }

    /// Exact allowed `Origin` string.
    #[must_use]
    pub fn hub_origin(&self) -> &str {
        &self.hub_origin
    }

    /// Per-launch bearer token (used in tests and when generating the webview init script).
    #[must_use]
    pub fn token(&self) -> &str {
        self.token.as_str()
    }

    /// Generates the `initialization_script` injected solely into the `hub` webview.
    ///
    /// Security properties:
    /// - Refuses to install outside the top frame or outside `hub_origin` (protects
    ///   opaque-origin artifact sandbox iframes).
    /// - Keeps the per-launch bearer token strictly inside an IIFE closure (never stored
    ///   on `window`, `document`, `localStorage`, or `sessionStorage`).
    /// - Exposes `window.__MIXTAPE_NATIVE_PASSKEY__` and shims `navigator.credentials`
    ///   and `window.PublicKeyCredential`.
    #[must_use]
    pub fn initialization_script(&self) -> String {
        build_init_script(&self.hub_origin, self.port(), &self.token)
    }
}

fn parse_bridge_origin(raw: &str) -> Result<(String, String), String> {
    let trimmed = raw.trim();
    let parsed = Url::parse(trimmed).map_err(|_| "invalid hub origin".to_owned())?;
    let canonical = parsed.origin().ascii_serialization();
    if canonical == "null" || canonical != trimmed {
        return Err("hub origin must be a canonical scheme://host[:port] origin".to_owned());
    }
    let Some(raw_host) = parsed.host_str() else {
        return Err("hub origin has no host".to_owned());
    };
    let host = raw_host.to_ascii_lowercase();
    if host.is_empty() || host.starts_with('[') || host.parse::<std::net::IpAddr>().is_ok() {
        return Err("hub origin must use a domain name".to_owned());
    }
    match parsed.scheme() {
        "https" => {}
        "http" if host == "localhost" => {}
        _ => return Err("hub origin must use https (or http://localhost)".to_owned()),
    }
    Ok((canonical, host))
}

fn serve_loop(listener: &TcpListener, state: &Arc<BridgeState>, shutdown: &AtomicBool) {
    for stream in listener.incoming() {
        if shutdown.load(Ordering::SeqCst) {
            break;
        }
        let Ok(stream) = stream else {
            continue;
        };
        if state.active_conns.fetch_add(1, Ordering::SeqCst) >= MAX_CONCURRENT_CONNS {
            state.active_conns.fetch_sub(1, Ordering::SeqCst);
            let _ = write_response(
                &mut &stream,
                503,
                "Service Unavailable",
                None,
                &[],
                br#"{"error":"Too many concurrent passkey requests.","code":"busy"}"#,
            );
            continue;
        }
        let st = Arc::clone(state);
        let _ = thread::Builder::new()
            .name("mixtape-passkey-req".to_owned())
            .spawn(move || {
                handle_connection(stream, &st);
                st.active_conns.fetch_sub(1, Ordering::SeqCst);
            });
    }
}

struct ParsedRequest {
    method: String,
    target: String,
    host: Option<String>,
    origin: Option<String>,
    authorization: Option<String>,
    body: Vec<u8>,
}

enum ParseError {
    BadRequest(&'static str),
    PayloadTooLarge,
    Io,
}

fn read_request(stream: &mut TcpStream) -> Result<ParsedRequest, ParseError> {
    let _ = stream.set_read_timeout(Some(READ_TIMEOUT));
    let _ = stream.set_write_timeout(Some(WRITE_TIMEOUT));

    let (buf, header_end) = read_raw_headers(stream)?;
    let (method, target, host, origin, authorization, body_len) =
        parse_headers(&buf[..header_end])?;
    let body = read_body(stream, &buf[header_end + 4..], body_len)?;

    Ok(ParsedRequest {
        method,
        target,
        host,
        origin,
        authorization,
        body,
    })
}

fn read_raw_headers(stream: &mut TcpStream) -> Result<(Vec<u8>, usize), ParseError> {
    let mut buf = Vec::with_capacity(2048);
    let mut chunk = [0u8; 2048];
    loop {
        if let Some(pos) = find_header_end(&buf) {
            return Ok((buf, pos));
        }
        if buf.len() >= MAX_HEADER_BYTES {
            return Err(ParseError::BadRequest("HTTP headers too large."));
        }
        let n = stream.read(&mut chunk).map_err(|_| ParseError::Io)?;
        if n == 0 {
            return Err(ParseError::Io);
        }
        let remaining = MAX_HEADER_BYTES.saturating_sub(buf.len());
        buf.extend_from_slice(&chunk[..n.min(remaining)]);
        if n > remaining && find_header_end(&buf).is_none() {
            return Err(ParseError::BadRequest("HTTP headers too large."));
        }
    }
}

type ParsedHeaders = (
    String,
    String,
    Option<String>,
    Option<String>,
    Option<String>,
    usize,
);

fn parse_headers(header_bytes: &[u8]) -> Result<ParsedHeaders, ParseError> {
    let header_str =
        std::str::from_utf8(header_bytes).map_err(|_| ParseError::BadRequest("Invalid UTF-8."))?;
    let mut lines = header_str.split("\r\n");
    let request_line = lines
        .next()
        .ok_or(ParseError::BadRequest("Empty request."))?;
    let mut parts = request_line.split(' ');
    let method = parts
        .next()
        .ok_or(ParseError::BadRequest("Missing method."))?;
    let target = parts
        .next()
        .ok_or(ParseError::BadRequest("Missing target."))?;
    let version = parts
        .next()
        .ok_or(ParseError::BadRequest("Missing HTTP version."))?;
    if parts.next().is_some() || !matches!(version, "HTTP/1.1" | "HTTP/1.0") {
        return Err(ParseError::BadRequest("Unsupported HTTP request line."));
    }

    let mut host: Option<String> = None;
    let mut origin: Option<String> = None;
    let mut authorization: Option<String> = None;
    let mut content_length: Option<usize> = None;

    for line in lines.filter(|l| !l.is_empty()) {
        let (name, value) = line
            .split_once(':')
            .ok_or(ParseError::BadRequest("Malformed header."))?;
        let val = value.trim();
        match name.trim().to_ascii_lowercase().as_str() {
            "host" => set_unique(&mut host, val, "Duplicate Host header.")?,
            "origin" => set_unique(&mut origin, val, "Duplicate Origin header.")?,
            "authorization" => {
                set_unique(&mut authorization, val, "Duplicate Authorization header.")?;
            }
            "content-length" => {
                if content_length.is_some() {
                    return Err(ParseError::BadRequest("Duplicate Content-Length header."));
                }
                let parsed = val
                    .parse::<usize>()
                    .map_err(|_| ParseError::BadRequest("Invalid Content-Length."))?;
                if parsed > MAX_BODY_BYTES {
                    return Err(ParseError::PayloadTooLarge);
                }
                content_length = Some(parsed);
            }
            "transfer-encoding" => {
                return Err(ParseError::BadRequest(
                    "Transfer-Encoding is not supported.",
                ));
            }
            _ => {}
        }
    }

    Ok((
        method.to_owned(),
        target.to_owned(),
        host,
        origin,
        authorization,
        content_length.unwrap_or(0),
    ))
}

fn set_unique(slot: &mut Option<String>, val: &str, err: &'static str) -> Result<(), ParseError> {
    if slot.is_some() {
        return Err(ParseError::BadRequest(err));
    }
    *slot = Some(val.to_owned());
    Ok(())
}

fn read_body(
    stream: &mut TcpStream,
    already: &[u8],
    body_len: usize,
) -> Result<Vec<u8>, ParseError> {
    let mut body = Vec::with_capacity(body_len);
    let take = already.len().min(body_len);
    body.extend_from_slice(&already[..take]);
    let mut chunk = [0u8; 2048];
    while body.len() < body_len {
        let need = (body_len - body.len()).min(chunk.len());
        let n = stream
            .read(&mut chunk[..need])
            .map_err(|_| ParseError::Io)?;
        if n == 0 {
            return Err(ParseError::BadRequest("Truncated request body."));
        }
        body.extend_from_slice(&chunk[..n]);
    }
    Ok(body)
}

fn find_header_end(buf: &[u8]) -> Option<usize> {
    buf.windows(4).position(|w| w == b"\r\n\r\n")
}

#[derive(Serialize)]
struct ErrorBody<'a> {
    error: &'a str,
    code: &'a str,
    #[serde(rename = "domName")]
    dom_name: &'a str,
}

#[derive(Serialize)]
struct StatusBody {
    available: bool,
    has_credential: bool,
}

fn handle_connection(mut stream: TcpStream, state: &BridgeState) {
    let req = match read_request(&mut stream) {
        Ok(r) => r,
        Err(ParseError::PayloadTooLarge) => {
            let _ = write_json_error(
                &mut stream,
                413,
                "Payload Too Large",
                None,
                "Request body exceeds 64 KiB limit.",
                "payload_too_large",
                "OperationError",
            );
            return;
        }
        Err(ParseError::BadRequest(msg)) => {
            let _ = write_json_error(
                &mut stream,
                400,
                "Bad Request",
                None,
                msg,
                "bad_request",
                "TypeError",
            );
            return;
        }
        Err(ParseError::Io) => return,
    };

    // 1. Strict Host check: must be exact `127.0.0.1:<port>`.
    let expected_host = format!("127.0.0.1:{}", state.port);
    if req.host.as_deref() != Some(expected_host.as_str()) {
        let _ = write_json_error(
            &mut stream,
            403,
            "Forbidden",
            None,
            "Invalid Host header.",
            "forbidden_host",
            "SecurityError",
        );
        return;
    }

    // 2. Strict Origin check: must equal the paired hub_origin verbatim.
    if req.origin.as_deref() != Some(state.hub_origin.as_str()) {
        let _ = write_json_error(
            &mut stream,
            403,
            "Forbidden",
            None,
            "Origin not allowed.",
            "forbidden_origin",
            "SecurityError",
        );
        return;
    }

    let origin = state.hub_origin.as_str();
    let (path, query) = req
        .target
        .split_once('?')
        .map_or((req.target.as_str(), ""), |(p, q)| (p, q));

    // 3. CORS + Private Network Access preflight (`OPTIONS`).
    if req.method == "OPTIONS" {
        handle_preflight(&mut stream, origin, path);
        return;
    }

    // 4. Constant-time Bearer token check on every non-OPTIONS request.
    let provided = req
        .authorization
        .as_deref()
        .and_then(|h| h.strip_prefix("Bearer "));
    if !provided.is_some_and(|tok| ct_eq(tok.as_bytes(), state.token.as_bytes())) {
        let _ = write_json_error(
            &mut stream,
            401,
            "Unauthorized",
            Some(origin),
            "Missing or invalid passkey bridge token.",
            "unauthorized",
            "SecurityError",
        );
        return;
    }

    // 5. Route dispatch.
    dispatch_authenticated(
        &mut stream,
        state,
        origin,
        &req.method,
        path,
        query,
        &req.body,
    );
}

fn handle_preflight(stream: &mut TcpStream, origin: &str, path: &str) {
    if matches!(path, "/create" | "/get" | "/status") {
        let _ = write_response(
            stream,
            204,
            "No Content",
            Some(origin),
            &[
                ("Access-Control-Allow-Methods", "GET, POST, OPTIONS"),
                (
                    "Access-Control-Allow-Headers",
                    "Authorization, Content-Type",
                ),
                ("Access-Control-Allow-Private-Network", "true"),
                ("Access-Control-Max-Age", "600"),
            ],
            b"",
        );
    } else {
        let _ = write_json_error(
            stream,
            404,
            "Not Found",
            Some(origin),
            "Unknown passkey bridge endpoint.",
            "not_found",
            "NotSupportedError",
        );
    }
}

fn dispatch_authenticated(
    stream: &mut TcpStream,
    state: &BridgeState,
    origin: &str,
    method: &str,
    path: &str,
    query: &str,
    body: &[u8],
) {
    match (method, path) {
        ("GET", "/status") => {
            let allow_ids = parse_allow_query(query);
            let has_credential = state.store.has_credential_for(&state.hub_rp_id, &allow_ids);
            let payload = serde_json::to_vec(&StatusBody {
                available: true,
                has_credential,
            })
            .unwrap_or_default();
            let _ = write_response(stream, 200, "OK", Some(origin), &[], &payload);
        }
        ("POST", "/create") => match serde_json::from_slice::<CreateOptions>(body) {
            Ok(opts) => match state.store.create(origin, &opts, state.verifier.as_ref()) {
                Ok(resp) => {
                    let payload = serde_json::to_vec(&resp).unwrap_or_default();
                    let _ = write_response(stream, 200, "OK", Some(origin), &[], &payload);
                }
                Err(err) => send_passkey_error(stream, origin, &err),
            },
            Err(_) => {
                let _ = write_json_error(
                    stream,
                    400,
                    "Bad Request",
                    Some(origin),
                    "Malformed WebAuthn create options.",
                    "invalid_input",
                    "TypeError",
                );
            }
        },
        ("POST", "/get") => match serde_json::from_slice::<GetOptions>(body) {
            Ok(opts) => match state.store.get(origin, &opts, state.verifier.as_ref()) {
                Ok(resp) => {
                    let payload = serde_json::to_vec(&resp).unwrap_or_default();
                    let _ = write_response(stream, 200, "OK", Some(origin), &[], &payload);
                }
                Err(err) => send_passkey_error(stream, origin, &err),
            },
            Err(_) => {
                let _ = write_json_error(
                    stream,
                    400,
                    "Bad Request",
                    Some(origin),
                    "Malformed WebAuthn get options.",
                    "invalid_input",
                    "TypeError",
                );
            }
        },
        (_, "/create" | "/get" | "/status") => {
            let _ = write_json_error(
                stream,
                405,
                "Method Not Allowed",
                Some(origin),
                "Method not allowed.",
                "method_not_allowed",
                "NotSupportedError",
            );
        }
        _ => {
            let _ = write_json_error(
                stream,
                404,
                "Not Found",
                Some(origin),
                "Unknown passkey bridge endpoint.",
                "not_found",
                "NotSupportedError",
            );
        }
    }
}

fn parse_allow_query(query: &str) -> Vec<String> {
    for pair in query.split('&') {
        if let Some((k, v)) = pair.split_once('=')
            && k == "allow"
        {
            return v
                .split(',')
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(str::to_owned)
                .collect();
        }
    }
    Vec::new()
}

fn send_passkey_error(stream: &mut TcpStream, origin: &str, err: &PasskeyError) {
    let (status, reason) = match err {
        PasskeyError::Security(_) | PasskeyError::NotAllowed(_) => (403, "Forbidden"),
        PasskeyError::InvalidInput(_) | PasskeyError::NotSupported(_) => (400, "Bad Request"),
        PasskeyError::InvalidState(_) => (409, "Conflict"),
        PasskeyError::NoLocalCredential => (404, "Not Found"),
        PasskeyError::Store(_) => (500, "Internal Server Error"),
    };
    let msg = err.to_string();
    let _ = write_json_error(
        stream,
        status,
        reason,
        Some(origin),
        &msg,
        err.code(),
        err.dom_name(),
    );
}

fn write_json_error(
    stream: &mut TcpStream,
    status: u16,
    reason: &str,
    cors_origin: Option<&str>,
    error: &str,
    code: &str,
    dom_name: &str,
) -> std::io::Result<()> {
    let body = serde_json::to_vec(&ErrorBody {
        error,
        code,
        dom_name,
    })
    .unwrap_or_default();
    write_response(stream, status, reason, cors_origin, &[], &body)
}

fn write_response(
    stream: &mut impl Write,
    status: u16,
    reason: &str,
    cors_origin: Option<&str>,
    extra_headers: &[(&str, &str)],
    body: &[u8],
) -> std::io::Result<()> {
    let mut head = format!(
        "HTTP/1.1 {status} {reason}\r\n\
         Cache-Control: no-store\r\n\
         X-Content-Type-Options: nosniff\r\n\
         Connection: close\r\n"
    );
    if !body.is_empty() {
        head.push_str("Content-Type: application/json\r\n");
    }
    if let Some(origin) = cors_origin {
        head.push_str("Access-Control-Allow-Origin: ");
        head.push_str(origin);
        head.push_str("\r\nVary: Origin\r\n");
    }
    for (k, v) in extra_headers {
        head.push_str(k);
        head.push_str(": ");
        head.push_str(v);
        head.push_str("\r\n");
    }
    let _ = write!(head, "Content-Length: {}\r\n\r\n", body.len());
    stream.write_all(head.as_bytes())?;
    if !body.is_empty() {
        stream.write_all(body)?;
    }
    stream.flush()
}

/// Constant-time byte-slice equality (avoiding early-exit timing side channels).
fn ct_eq(a: &[u8], b: &[u8]) -> bool {
    let max_len = a.len().max(b.len());
    let mut diff = usize::from(a.len() != b.len());
    for i in 0..max_len {
        let ba = a.get(i).copied().unwrap_or(0);
        let bb = b.get(i).copied().unwrap_or(0);
        diff |= usize::from(ba ^ bb);
    }
    diff == 0
}

const INIT_SCRIPT_BODY: &str = r#"
  if (window.top !== window || window.location.origin !== HUB_ORIGIN) return;
  if (window.__MIXTAPE_NATIVE_PASSKEY__) return;

  function toB64(input) {
    if (typeof input === "string") return input;
    var bytes;
    if (input instanceof ArrayBuffer) {
      bytes = new Uint8Array(input);
    } else if (ArrayBuffer.isView(input)) {
      bytes = new Uint8Array(input.buffer, input.byteOffset, input.byteLength);
    } else {
      throw new TypeError("Expected ArrayBuffer or TypedArray.");
    }
    var s = "";
    for (var i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
    return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function toBuf(b64) {
    var s = String(b64).replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var bin = atob(s);
    var out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }

  function bridgeError(payload) {
    var msg = (payload && payload.error) || "Desktop passkey operation failed.";
    var domName = (payload && payload.domName) || "NotAllowedError";
    var err;
    try {
      err = new DOMException(msg, domName);
    } catch (_) {
      err = new Error(msg);
      err.name = domName;
    }
    if (payload && payload.code === "no_local_credential") {
      err.mixtapeNoLocalPasskey = true;
    }
    return err;
  }

  async function bridgeCall(method, path, body) {
    var headers = { "Authorization": "Bearer " + BRIDGE_TOKEN };
    var init = { method: method, mode: "cors", credentials: "omit", headers: headers };
    if (body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(body);
    }
    var res = await window.fetch(BRIDGE_URL + path, init);
    var text = await res.text();
    var data = {};
    try { data = text ? JSON.parse(text) : {}; } catch (_) {}
    if (!res.ok) throw bridgeError(data);
    return data;
  }

  async function nativeStatus() {
    return bridgeCall("GET", "/status");
  }

  async function nativeCreate(pk) {
    if (!pk || typeof pk !== "object") throw new TypeError("Missing publicKey options.");
    var payload = {
      challenge: toB64(pk.challenge),
      rp: pk.rp ? { id: pk.rp.id || undefined, name: pk.rp.name || undefined } : {},
      user: pk.user ? {
        id: toB64(pk.user.id),
        name: pk.user.name,
        displayName: pk.user.displayName
      } : undefined,
      pubKeyCredParams: Array.isArray(pk.pubKeyCredParams) ? pk.pubKeyCredParams.map(function (p) {
        return { type: p.type, alg: p.alg };
      }) : [],
      excludeCredentials: Array.isArray(pk.excludeCredentials) ? pk.excludeCredentials.map(function (c) {
        return { id: toB64(c.id), type: c.type || "public-key" };
      }) : [],
      timeout: pk.timeout
    };
    var res = await bridgeCall("POST", "/create", payload);
    var transports = Array.isArray(res.response && res.response.transports)
      ? res.response.transports.slice()
      : ["internal"];
    return {
      id: res.id,
      rawId: toBuf(res.rawId),
      type: res.type || "public-key",
      authenticatorAttachment: "platform",
      getClientExtensionResults: function () { return {}; },
      response: {
        attestationObject: toBuf(res.response.attestationObject),
        clientDataJSON: toBuf(res.response.clientDataJSON),
        getTransports: function () { return transports.slice(); }
      }
    };
  }

  async function nativeGet(pk) {
    if (!pk || typeof pk !== "object") throw new TypeError("Missing publicKey options.");
    var payload = {
      challenge: toB64(pk.challenge),
      rpId: pk.rpId || undefined,
      allowCredentials: Array.isArray(pk.allowCredentials) ? pk.allowCredentials.map(function (c) {
        return { id: toB64(c.id), type: c.type || "public-key" };
      }) : [],
      userVerification: pk.userVerification,
      timeout: pk.timeout
    };
    var res = await bridgeCall("POST", "/get", payload);
    return {
      id: res.id,
      rawId: toBuf(res.rawId),
      type: res.type || "public-key",
      authenticatorAttachment: "platform",
      getClientExtensionResults: function () { return {}; },
      response: {
        authenticatorData: toBuf(res.response.authenticatorData),
        clientDataJSON: toBuf(res.response.clientDataJSON),
        signature: toBuf(res.response.signature),
        userHandle: res.response.userHandle ? toBuf(res.response.userHandle) : null
      }
    };
  }

  var api = Object.freeze({
    available: true,
    create: nativeCreate,
    get: nativeGet,
    status: nativeStatus
  });
  try {
    Object.defineProperty(window, "__MIXTAPE_NATIVE_PASSKEY__", {
      value: api,
      writable: false,
      configurable: false,
      enumerable: false
    });
  } catch (_) {
    window.__MIXTAPE_NATIVE_PASSKEY__ = api;
  }

  if (typeof window.PublicKeyCredential === "undefined") {
    var PKC = function PublicKeyCredential() {};
    PKC.isUserVerifyingPlatformAuthenticatorAvailable = function () { return Promise.resolve(true); };
    PKC.isConditionalMediationAvailable = function () { return Promise.resolve(false); };
    try {
      Object.defineProperty(window, "PublicKeyCredential", {
        value: PKC,
        configurable: true,
        writable: true
      });
    } catch (_) {
      window.PublicKeyCredential = PKC;
    }
  }

  var existing = navigator.credentials;
  var origCreate = existing && typeof existing.create === "function" ? existing.create.bind(existing) : null;
  var origGet = existing && typeof existing.get === "function" ? existing.get.bind(existing) : null;
  var shimCreate = function (options) {
    if (options && options.publicKey) return nativeCreate(options.publicKey);
    if (origCreate) return origCreate(options);
    return Promise.reject(new DOMException("Unsupported credential request.", "NotSupportedError"));
  };
  var shimGet = function (options) {
    if (options && options.publicKey) return nativeGet(options.publicKey);
    if (origGet) return origGet(options);
    return Promise.reject(new DOMException("Unsupported credential request.", "NotSupportedError"));
  };

  if (existing) {
    try {
      Object.defineProperty(existing, "create", { value: shimCreate, configurable: true, writable: true });
      Object.defineProperty(existing, "get", { value: shimGet, configurable: true, writable: true });
    } catch (_) {
      try {
        Object.defineProperty(navigator, "credentials", {
          value: Object.freeze({ create: shimCreate, get: shimGet }),
          configurable: true
        });
      } catch (__) {}
    }
  } else {
    try {
      Object.defineProperty(navigator, "credentials", {
        value: Object.freeze({ create: shimCreate, get: shimGet }),
        configurable: true
      });
    } catch (_) {}
  }
})();"#;

fn build_init_script(hub_origin: &str, port: u16, token: &str) -> String {
    let origin_js = serde_json::to_string(hub_origin).unwrap_or_else(|_| "\"\"".to_owned());
    let bridge_url_js =
        serde_json::to_string(&format!("http://127.0.0.1:{port}")).unwrap_or_default();
    let token_js = serde_json::to_string(token).unwrap_or_else(|_| "\"\"".to_owned());
    format!(
        "(function () {{\n  var HUB_ORIGIN = {origin_js};\n  var BRIDGE_URL = {bridge_url_js};\n  var BRIDGE_TOKEN = {token_js};{INIT_SCRIPT_BODY}"
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ct_eq_checks_exact_equality() {
        assert!(ct_eq(b"secret-token-123", b"secret-token-123"));
        assert!(!ct_eq(b"secret-token-123", b"secret-token-124"));
        assert!(!ct_eq(b"short", b"longer"));
        assert!(!ct_eq(b"", b"x"));
        assert!(ct_eq(b"", b""));
    }

    #[test]
    fn init_script_guards_top_frame_and_origin_without_exposing_token() {
        let script = build_init_script("https://hub.example.ts.net:7443", 54321, "tok-secret-xyz");
        assert!(script.contains("window.top !== window || window.location.origin !== HUB_ORIGIN"));
        assert!(script.contains("window.__MIXTAPE_NATIVE_PASSKEY__"));
        assert!(script.contains("window.PublicKeyCredential"));
        assert!(script.contains("mixtapeNoLocalPasskey = true"));
        assert!(!script.contains("localStorage"));
        assert!(!script.contains("sessionStorage"));
    }
}
