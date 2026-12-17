//! Injecting cookies into a running Chromium browser through its `DevTools` protocol, on
//! the loopback address only: `http://127.0.0.1:<port>/json/version` names the browser
//! target's WebSocket, which must be `ws://127.0.0.1:<port>/devtools/browser/<id>` and
//! nothing else. Cookies are set with `Storage.setCookies` on the browser target, and
//! removed with `Network.deleteCookies` in a page's session (falling back to setting them
//! expired).
//!
//! Any local user can listen on a free loopback port, so every connection is checked to
//! reach a socket this user owns ([`super::owner`]) before anything is sent on it; and a
//! call gives up after [`ws::DEADLINE`] or [`MAX_SKIPPED`] unrelated messages, so a
//! listener that floods or drips can't hold the sync up.

use std::collections::BTreeSet;
use std::io::Write as _;
use std::net::{Ipv4Addr, SocketAddr, SocketAddrV4, TcpStream};
use std::time::{Duration, Instant};

use mixtape_core::cookies::{CookieKey, CookieMeta, SameSite, SourceScheme};
use mixtape_keystore::Secret;
use serde::de::{DeserializeOwned, IgnoredAny};
use serde::ser::{SerializeMap as _, Serializer};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use zeroize::Zeroizing;

use super::wire::InCookie;
use super::ws::{self, Ws};

/// How long `/json/version` may take.
const HTTP_TIMEOUT: Duration = Duration::from_secs(2);
const MAX_HTTP: u64 = 64 * 1024;
/// Cookies per `Storage.setCookies` call.
const BATCH: usize = 200;
/// How many messages a call reads past (events) before giving up on its answer. Nothing
/// here enables a `DevTools` domain, so a browser sends few.
pub const MAX_SKIPPED: usize = 256;

/// Why the browser couldn't be reached or refused a call. Never carries a value.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum CdpError {
    /// Nothing answers on the port: the browser isn't running with it.
    Unreachable(String),
    /// Something answers, but not as a browser on this machine should.
    Refused(String),
    /// The browser answered a call with an error.
    Protocol(String),
}

impl std::fmt::Display for CdpError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Unreachable(e) => write!(f, "the browser isn't reachable ({e})"),
            Self::Refused(e) => write!(f, "the DevTools endpoint was refused ({e})"),
            Self::Protocol(e) => write!(f, "the browser refused a call ({e})"),
        }
    }
}

/// `/json/version`: the browser's name and its target's WebSocket path.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Version {
    /// `Chrome/131.0.6778.85`, as the browser says.
    pub browser: String,
    /// `/devtools/browser/<id>`.
    pub path: String,
}

fn loopback(port: u16) -> SocketAddr {
    SocketAddr::V4(SocketAddrV4::new(Ipv4Addr::LOCALHOST, port))
}

/// A connection to `127.0.0.1:<port>`, once it is known to reach a socket this user owns.
///
/// # Errors
/// Nothing answers, or another user (or no one this can tell) listens there.
fn connect_checked(port: u16, timeout: Duration) -> Result<TcpStream, CdpError> {
    let stream = TcpStream::connect_timeout(&loopback(port), timeout)
        .map_err(|e| CdpError::Unreachable(e.kind().to_string()))?;
    let client = stream
        .local_addr()
        .map_err(|e| CdpError::Unreachable(e.kind().to_string()))?
        .port();
    super::owner::check(port, client).map_err(CdpError::Refused)?;
    Ok(stream)
}

/// A stream whose every read waits at most until a deadline, however slowly it drips.
struct ByDeadline<'a> {
    stream: &'a mut TcpStream,
    deadline: Instant,
}

impl std::io::Read for ByDeadline<'_> {
    fn read(&mut self, buf: &mut [u8]) -> std::io::Result<usize> {
        let left = self.deadline.saturating_duration_since(Instant::now());
        if left.is_zero() {
            return Err(std::io::ErrorKind::TimedOut.into());
        }
        self.stream.set_read_timeout(Some(left.min(HTTP_TIMEOUT)))?;
        self.stream.read(buf)
    }
}

/// Joins a chunked body's chunks.
fn dechunk(body: &[u8]) -> Option<Vec<u8>> {
    let mut out = Vec::new();
    let mut rest = body;
    loop {
        let line_end = rest.windows(2).position(|w| w == b"\r\n")?;
        let size_text = std::str::from_utf8(&rest[..line_end]).ok()?;
        let size = usize::from_str_radix(size_text.split(';').next()?.trim(), 16).ok()?;
        rest = &rest[line_end + 2..];
        if size == 0 {
            return Some(out);
        }
        out.extend_from_slice(rest.get(..size)?);
        rest = rest.get(size + 2..)?;
    }
}

fn chunked(head: &str) -> bool {
    head.contains("transfer-encoding: chunked")
}

/// The `Content-Length` a (lowercased) head declares.
fn content_length(head: &str) -> Option<usize> {
    head.lines()
        .find_map(|l| l.strip_prefix("content-length:"))
        .and_then(|v| v.trim().parse().ok())
}

/// Reads one HTTP answer: its head (lowercased) and its body, up to the end the head
/// declares (`Content-Length`, or a chunked body's last chunk), else up to the connection
/// closing. Chromium keeps the connection open after answering even when asked to close
/// it, so reading to the close would only end at the timeout.
///
/// # Errors
/// The connection fails or times out before the answer is whole, or it is too long.
fn read_answer(stream: &mut impl std::io::Read) -> Result<(String, Vec<u8>), CdpError> {
    let mut raw = Vec::new();
    let mut buf = [0u8; 4096];
    loop {
        let split = raw.windows(4).position(|w| w == b"\r\n\r\n");
        if let Some(split) = split {
            let head = String::from_utf8_lossy(&raw[..split]).to_ascii_lowercase();
            let body = &raw[split + 4..];
            let whole = if chunked(&head) {
                dechunk(body).is_some()
            } else {
                content_length(&head).is_some_and(|n| body.len() >= n)
            };
            if whole {
                let mut body = body.to_vec();
                if let Some(n) = content_length(&head).filter(|_| !chunked(&head)) {
                    body.truncate(n);
                }
                return Ok((head, body));
            }
        }
        if raw.len() as u64 > MAX_HTTP {
            return Err(CdpError::Refused(
                "/json/version's answer is too long".into(),
            ));
        }
        let n = stream
            .read(&mut buf)
            .map_err(|e| CdpError::Unreachable(e.kind().to_string()))?;
        if n == 0 {
            let split = split.ok_or_else(|| CdpError::Refused("not an HTTP answer".into()))?;
            let head = String::from_utf8_lossy(&raw[..split]).to_ascii_lowercase();
            return Ok((head, raw[split + 4..].to_vec()));
        }
        raw.extend_from_slice(&buf[..n]);
    }
}

/// Asks `http://127.0.0.1:<port>/json/version`, and checks the WebSocket it names is
/// this port's browser target on the loopback address.
///
/// # Errors
/// Nothing answers, or the answer isn't a browser's on this port.
pub fn version(port: u16) -> Result<Version, CdpError> {
    let mut stream = connect_checked(port, HTTP_TIMEOUT)?;
    let io = |e: std::io::Error| CdpError::Unreachable(e.kind().to_string());
    stream.set_read_timeout(Some(HTTP_TIMEOUT)).map_err(io)?;
    stream.set_write_timeout(Some(HTTP_TIMEOUT)).map_err(io)?;
    write!(
        stream,
        "GET /json/version HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nAccept: application/json\r\nConnection: close\r\n\r\n"
    )
    .map_err(io)?;
    let (head, body) = read_answer(&mut ByDeadline {
        stream: &mut stream,
        deadline: Instant::now() + ws::DEADLINE,
    })?;
    if head.split_whitespace().nth(1) != Some("200") {
        return Err(CdpError::Refused("/json/version didn't answer 200".into()));
    }
    let body = if chunked(&head) {
        dechunk(&body).ok_or_else(|| CdpError::Refused("a broken chunked answer".into()))?
    } else {
        body
    };
    let v: Value = serde_json::from_slice(&body)
        .map_err(|_| CdpError::Refused("/json/version isn't JSON".into()))?;
    let url = v
        .get("webSocketDebuggerUrl")
        .and_then(Value::as_str)
        .ok_or_else(|| CdpError::Refused("no webSocketDebuggerUrl".into()))?;
    let prefix = format!("ws://127.0.0.1:{port}/devtools/browser/");
    let id = url
        .strip_prefix(&prefix)
        .filter(|id| {
            !id.is_empty()
                && id.len() <= 128
                && id.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
        })
        .ok_or_else(|| {
            CdpError::Refused(format!(
                "its WebSocket isn't this port's browser on 127.0.0.1 ({prefix}…)"
            ))
        })?;
    let browser = v
        .get("Browser")
        .and_then(Value::as_str)
        .unwrap_or("unknown")
        .chars()
        .filter(|c| !c.is_control())
        .take(80)
        .collect();
    Ok(Version {
        browser,
        path: format!("/devtools/browser/{id}"),
    })
}

/// A cookie as `Storage.setCookies` takes it. A value of None sets it empty and expired:
/// the browser then drops it.
struct Param<'a> {
    meta: &'a CookieMeta,
    value: Option<&'a Secret<String>>,
}

impl Serialize for Param<'_> {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        let m = self.meta;
        let k = &m.key;
        let mut map = s.serialize_map(None)?;
        map.serialize_entry("name", &k.name)?;
        // The one place a value leaves this machine's memory for the browser.
        let value: &str = self.value.map_or("", |v| v.expose().as_str());
        map.serialize_entry("value", value)?;
        if m.host_only {
            // Keep http:// when !secure: passing https:// with secure=false makes
            // Chromium silently force secure=true. sourceScheme/sourcePort below
            // preserve Schemeful SameSite without altering the Secure flag.
            let scheme = if m.secure { "https" } else { "http" };
            map.serialize_entry("url", &format!("{scheme}://{}{}", k.domain, k.path))?;
        } else {
            map.serialize_entry("domain", &format!(".{}", k.domain))?;
        }
        map.serialize_entry("path", &k.path)?;
        map.serialize_entry("secure", &m.secure)?;
        map.serialize_entry("httpOnly", &m.http_only)?;
        if !m.secure && m.source_scheme == SourceScheme::NonSecure {
            map.serialize_entry("sourceScheme", "NonSecure")?;
            map.serialize_entry("sourcePort", &80)?;
        } else {
            map.serialize_entry("sourceScheme", "Secure")?;
            map.serialize_entry("sourcePort", &443)?;
        }
        if m.same_site != SameSite::Unspecified {
            map.serialize_entry("sameSite", m.same_site.label())?;
        }
        if self.value.is_none() {
            map.serialize_entry("expires", &1)?;
        } else if let Some(e) = m.expires {
            map.serialize_entry("expires", &e)?;
        }
        map.end()
    }
}

#[derive(Serialize)]
struct Call<'a, P: Serialize> {
    id: u64,
    method: &'a str,
    params: P,
    #[serde(rename = "sessionId", skip_serializing_if = "Option::is_none")]
    session: Option<&'a str>,
}

#[derive(Serialize)]
struct SetCookies<'a> {
    cookies: &'a [Param<'a>],
}

/// One cookie Chromium refused during `Storage.setCookies` (metadata and error only;
/// never carries a cookie value).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RejectedCookie {
    pub key: CookieKey,
    pub host_only: bool,
    pub reason: String,
}

#[derive(Deserialize)]
struct RpcId {
    #[serde(default)]
    id: Option<u64>,
}

#[derive(Deserialize)]
struct RpcError {
    #[serde(default)]
    message: Option<String>,
}

#[derive(Deserialize)]
struct RpcResponse<R> {
    #[serde(default)]
    result: Option<R>,
    #[serde(default)]
    error: Option<RpcError>,
}

/// Metadata-only projection of a CDP `Network.Cookie`. Cookie values are ignored during
/// JSON parsing and never allocated or retained in memory.
#[derive(Deserialize)]
struct CookieMetaWire {
    domain: String,
    name: String,
    path: String,
    #[serde(default, rename = "partitionKey")]
    partition_key: Option<IgnoredAny>,
}

#[derive(Default, Deserialize)]
struct GetCookiesResult {
    #[serde(default)]
    cookies: Vec<CookieMetaWire>,
}

/// Distinguishes a browser JSON-RPC `error` reply (e.g. `-32602 Invalid cookie fields`)
/// from transport, framing, or flooding failures.
enum RpcCallError {
    Cdp(CdpError),
    Rejected(String),
}

impl From<RpcCallError> for CdpError {
    fn from(e: RpcCallError) -> Self {
        match e {
            RpcCallError::Cdp(c) => c,
            RpcCallError::Rejected(msg) => Self::Protocol(msg),
        }
    }
}

fn parse_cookie_keys(raw: Vec<CookieMetaWire>) -> BTreeSet<(CookieKey, bool)> {
    let mut out = BTreeSet::new();
    for c in raw {
        if c.partition_key.is_some() {
            continue;
        }
        let host_only = !c.domain.starts_with('.');
        let Ok(domain) = mixtape_core::cookies::normalize_domain(&c.domain) else {
            continue;
        };
        out.insert((
            CookieKey {
                domain,
                name: c.name,
                path: c.path,
            },
            host_only,
        ));
    }
    out
}

/// A `DevTools` session with the browser target.
#[derive(Debug)]
pub struct Cdp {
    ws: Ws,
    next: u64,
    /// The browser's own name and version (`Chrome/131.0.6778.85`).
    pub browser: String,
}

impl Cdp {
    /// Connects to the browser listening on `127.0.0.1:<port>`.
    ///
    /// # Errors
    /// Nothing answers, or the endpoint isn't this port's browser.
    pub fn connect(port: u16) -> Result<Self, CdpError> {
        let v = version(port)?;
        let stream = connect_checked(port, ws::TIMEOUT)?;
        let ws = Ws::handshake(stream, &format!("127.0.0.1:{port}"), &v.path)
            .map_err(|e| CdpError::Unreachable(e.to_string()))?;
        Ok(Self {
            ws,
            next: 0,
            browser: v.browser,
        })
    }

    /// Sends one call's bytes and reads past events to its answer's `result`, within
    /// [`ws::DEADLINE`] and [`MAX_SKIPPED`] other messages.
    fn round_trip_typed<R: DeserializeOwned + Default>(
        &mut self,
        id: u64,
        message: &[u8],
    ) -> Result<R, RpcCallError> {
        self.ws.set_deadline(Some(Instant::now() + ws::DEADLINE));
        let answer = self.answer_typed(id, message);
        self.ws.set_deadline(None);
        answer
    }

    fn answer_typed<R: DeserializeOwned + Default>(
        &mut self,
        id: u64,
        message: &[u8],
    ) -> Result<R, RpcCallError> {
        let io = |e: std::io::Error| RpcCallError::Cdp(CdpError::Unreachable(e.to_string()));
        self.ws.send_text(message).map_err(io)?;
        for _ in 0..=MAX_SKIPPED {
            let raw = self.ws.recv().map_err(io)?;
            let Ok(head) = serde_json::from_slice::<RpcId>(&raw) else {
                continue;
            };
            if head.id != Some(id) {
                continue;
            }
            let resp: RpcResponse<R> = serde_json::from_slice(&raw).map_err(|_| {
                RpcCallError::Cdp(CdpError::Protocol("an unexpected DevTools answer".into()))
            })?;
            if let Some(err) = resp.error {
                let said = err
                    .message
                    .as_deref()
                    .unwrap_or("an error")
                    .chars()
                    .take(200)
                    .collect();
                return Err(RpcCallError::Rejected(said));
            }
            return Ok(resp.result.unwrap_or_default());
        }
        Err(RpcCallError::Cdp(CdpError::Protocol(format!(
            "no answer among {MAX_SKIPPED} other messages"
        ))))
    }

    fn call_rpc<P: Serialize, R: DeserializeOwned + Default>(
        &mut self,
        method: &str,
        params: P,
        session: Option<&str>,
    ) -> Result<R, RpcCallError> {
        self.next += 1;
        let id = self.next;
        let mut buf = Zeroizing::new(Vec::with_capacity(1024));
        serde_json::to_writer(
            &mut *buf,
            &Call {
                id,
                method,
                params,
                session,
            },
        )
        .map_err(|_| RpcCallError::Cdp(CdpError::Protocol("a call couldn't be written".into())))?;
        self.round_trip_typed(id, &buf)
    }

    fn call<P: Serialize>(
        &mut self,
        method: &str,
        params: P,
        session: Option<&str>,
    ) -> Result<Value, CdpError> {
        self.call_rpc(method, params, session).map_err(Into::into)
    }

    /// Reads the keys (and host-only flags) of non-partitioned cookies currently in the
    /// browser's default context via `Storage.getCookies`. Cookie values are discarded
    /// during JSON parsing and never retained in memory.
    ///
    /// # Errors
    /// The browser couldn't be reached or refused the call.
    pub fn get_cookie_keys(&mut self) -> Result<BTreeSet<(CookieKey, bool)>, CdpError> {
        let res: GetCookiesResult = self
            .call_rpc("Storage.getCookies", json!({}), None)
            .map_err(CdpError::from)?;
        Ok(parse_cookie_keys(res.cookies))
    }

    fn set(&mut self, params: &[Param<'_>]) -> Result<Vec<RejectedCookie>, CdpError> {
        let mut rejected = Vec::new();
        for chunk in params.chunks(BATCH) {
            match self.call_rpc::<_, Value>(
                "Storage.setCookies",
                SetCookies { cookies: chunk },
                None,
            ) {
                Ok(_) => {}
                Err(RpcCallError::Rejected(reason)) => {
                    if chunk.len() == 1 {
                        rejected.push(RejectedCookie {
                            key: chunk[0].meta.key.clone(),
                            host_only: chunk[0].meta.host_only,
                            reason,
                        });
                    } else {
                        for single in chunk {
                            match self.call_rpc::<_, Value>(
                                "Storage.setCookies",
                                SetCookies {
                                    cookies: std::slice::from_ref(single),
                                },
                                None,
                            ) {
                                Ok(_) => {}
                                Err(RpcCallError::Rejected(single_reason)) => {
                                    rejected.push(RejectedCookie {
                                        key: single.meta.key.clone(),
                                        host_only: single.meta.host_only,
                                        reason: single_reason,
                                    });
                                }
                                Err(RpcCallError::Cdp(e)) => return Err(e),
                            }
                        }
                    }
                }
                Err(RpcCallError::Cdp(e)) => return Err(e),
            }
        }
        Ok(rejected)
    }

    /// Sets `cookies` in the browser's default context in batches of up to 200, falling
    /// back to per-cookie calls if Chromium rejects a batch so one bad cookie cannot
    /// poison the rest. Returns any cookies Chromium refused (metadata only).
    ///
    /// # Errors
    /// The browser couldn't be reached or broke the protocol.
    pub fn set_cookies(&mut self, cookies: &[&InCookie]) -> Result<Vec<RejectedCookie>, CdpError> {
        let params: Vec<Param<'_>> = cookies
            .iter()
            .map(|c| Param {
                meta: &c.meta,
                value: Some(&c.value.value),
            })
            .collect();
        self.set(&params)
    }

    /// Removes the cookies with these keys (and whether each was host-only): with
    /// `Network.deleteCookies` in a page's session (a blank page opened for it, and
    /// closed, when none is open), and any that call couldn't remove set expired instead.
    ///
    /// # Errors
    /// The browser couldn't be reached or refused even the fallback.
    pub fn delete_cookies(&mut self, keys: &[(CookieKey, bool)]) -> Result<(), CdpError> {
        if keys.is_empty() {
            return Ok(());
        }
        let mut left: Vec<&(CookieKey, bool)> = keys.iter().collect();
        if let Ok((session, created)) = self.page_session() {
            left.retain(|(k, host_only)| {
                let domain = if *host_only {
                    k.domain.clone()
                } else {
                    format!(".{}", k.domain)
                };
                let params = json!({ "name": k.name, "domain": domain, "path": k.path });
                self.call("Network.deleteCookies", params, Some(&session))
                    .is_err()
            });
            let _ = self.call(
                "Target.detachFromTarget",
                json!({ "sessionId": session }),
                None,
            );
            if let Some(target) = created {
                let _ = self.call("Target.closeTarget", json!({ "targetId": target }), None);
            }
        }
        if left.is_empty() {
            return Ok(());
        }
        let metas: Vec<CookieMeta> = left
            .iter()
            .map(|(k, host_only)| CookieMeta {
                key: k.clone(),
                host_only: *host_only,
                // Secure, so a `__Secure-`/`__Host-` name is accepted for removal too.
                secure: true,
                http_only: false,
                same_site: SameSite::Unspecified,
                expires: None,
                bound_hint: false,
                source_scheme: SourceScheme::Secure,
            })
            .collect();
        let params: Vec<Param<'_>> = metas
            .iter()
            .map(|meta| Param { meta, value: None })
            .collect();
        let rejected = self.set(&params)?;
        if let Some(first) = rejected.first() {
            return Err(CdpError::Protocol(first.reason.clone()));
        }
        Ok(())
    }

    /// A flattened session attached to a page target, and the target when one was opened
    /// for it.
    fn page_session(&mut self) -> Result<(String, Option<String>), CdpError> {
        let targets = self.call("Target.getTargets", json!({}), None)?;
        let page = targets
            .get("targetInfos")
            .and_then(Value::as_array)
            .and_then(|all| {
                all.iter()
                    .find(|t| t.get("type").and_then(Value::as_str) == Some("page"))
            })
            .and_then(|t| t.get("targetId")?.as_str().map(str::to_owned));
        let (target, created) = if let Some(t) = page {
            (t, None)
        } else {
            let made = self.call("Target.createTarget", json!({ "url": "about:blank" }), None)?;
            let t = made
                .get("targetId")
                .and_then(Value::as_str)
                .ok_or_else(|| CdpError::Protocol("no target was made".into()))?
                .to_owned();
            (t.clone(), Some(t))
        };
        let attached = self.call(
            "Target.attachToTarget",
            json!({ "targetId": target, "flatten": true }),
            None,
        );
        let session = attached.and_then(|a| {
            a.get("sessionId")
                .and_then(Value::as_str)
                .map(str::to_owned)
                .ok_or_else(|| CdpError::Protocol("no session".into()))
        });
        match session {
            Ok(s) => Ok((s, created)),
            Err(e) => {
                if let Some(t) = created {
                    let _ = self.call("Target.closeTarget", json!({ "targetId": t }), None);
                }
                Err(e)
            }
        }
    }
}

/// Which browser a `/json/version` `Browser` names, when it says.
#[must_use]
pub fn browser_of(said: &str) -> Option<mixtape_core::cookies::Browser> {
    use mixtape_core::cookies::Browser as B;
    let s = said.to_ascii_lowercase();
    [
        ("edg", B::Edge),
        ("brave", B::Brave),
        ("ardia", B::Ardia),
        ("arc", B::Arc),
        ("dia/", B::Dia),
        ("chromium", B::Chromium),
        ("chrome", B::Chrome),
    ]
    .into_iter()
    .find(|(word, _)| s.contains(word))
    .map(|(_, b)| b)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn chunked_bodies_join() {
        assert_eq!(
            dechunk(b"4\r\nWiki\r\n5\r\npedia\r\n0\r\n\r\n").as_deref(),
            Some(&b"Wikipedia"[..])
        );
        assert_eq!(dechunk(b"zz\r\n"), None);
    }

    /// Hands out `chunks` one read at a time, then fails as a socket whose read timed out
    /// would: the connection a browser keeps open after its answer.
    struct OpenConnection(std::collections::VecDeque<&'static [u8]>);

    impl std::io::Read for OpenConnection {
        fn read(&mut self, buf: &mut [u8]) -> std::io::Result<usize> {
            let Some(chunk) = self.0.pop_front() else {
                return Err(std::io::ErrorKind::WouldBlock.into());
            };
            buf[..chunk.len()].copy_from_slice(chunk);
            Ok(chunk.len())
        }
    }

    #[test]
    fn an_answer_ends_where_its_head_says_not_at_the_close() {
        let mut open = OpenConnection(
            [
                &b"HTTP/1.1 200 OK\r\nContent-Length:"[..],
                b"7\r\nContent-Type:application/json\r\n\r\n{\"a\"",
                b":1}",
            ]
            .into(),
        );
        let (head, body) = read_answer(&mut open).unwrap();
        assert!(head.starts_with("http/1.1 200 ok"));
        assert_eq!(body, b"{\"a\":1}");

        let mut open = OpenConnection(
            [&b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nWiki\r\n0\r\n\r\n"[..]]
                .into(),
        );
        assert_eq!(
            dechunk(&read_answer(&mut open).unwrap().1).unwrap(),
            b"Wiki"
        );

        // Cut short: the timeout is still an unreachable browser.
        let mut open =
            OpenConnection([&b"HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\n{}"[..]].into());
        assert!(matches!(
            read_answer(&mut open),
            Err(CdpError::Unreachable(_))
        ));

        // No length and no chunks: up to the close.
        let mut closes = &b"HTTP/1.1 200 OK\r\n\r\n{}"[..];
        assert_eq!(read_answer(&mut closes).unwrap().1, b"{}");
    }

    #[test]
    fn browsers_are_named_from_their_version_string() {
        use mixtape_core::cookies::Browser as B;
        assert_eq!(browser_of("Chrome/131.0.6778.85"), Some(B::Chrome));
        assert_eq!(browser_of("HeadlessChrome/131.0"), Some(B::Chrome));
        assert_eq!(browser_of("Edg/120.0"), Some(B::Edge));
        assert_eq!(browser_of("Netscape/4"), None);
    }

    #[test]
    fn params_follow_cdp_and_omit_what_is_unset() {
        let mut meta = CookieMeta {
            key: CookieKey {
                domain: "example.com".into(),
                name: "sid".into(),
                path: "/".into(),
            },
            host_only: true,
            secure: true,
            http_only: true,
            same_site: SameSite::Unspecified,
            expires: None,
            bound_hint: false,
            source_scheme: SourceScheme::Unspecified,
        };
        let v = Secret::new("not-a-real-value".to_owned());
        let p = serde_json::to_value(Param {
            meta: &meta,
            value: Some(&v),
        })
        .unwrap();
        assert_eq!(
            p,
            json!({ "name": "sid", "value": "not-a-real-value", "url": "https://example.com/",
                    "path": "/", "secure": true, "httpOnly": true,
                    "sourceScheme": "Secure", "sourcePort": 443 })
        );
        meta.host_only = false;
        meta.same_site = SameSite::Lax;
        meta.expires = Some(2_000_000_000);
        let p = serde_json::to_value(Param {
            meta: &meta,
            value: None,
        })
        .unwrap();
        assert_eq!(p["domain"], ".example.com");
        assert_eq!(p["sameSite"], "Lax");
        assert_eq!(p["value"], "");
        assert_eq!(p["expires"], 1, "a removal is set expired");
        assert!(p.get("url").is_none());
    }

    #[test]
    fn params_preserve_source_scheme_and_port_without_forcing_secure() {
        let v = Secret::new("not-a-real-value".to_owned());
        // Case 1: domain cookie with secure=false & source_scheme=Secure (.google.com SID)
        let google_sid = CookieMeta {
            key: CookieKey {
                domain: "google.com".into(),
                name: "SID".into(),
                path: "/".into(),
            },
            host_only: false,
            secure: false,
            http_only: false,
            same_site: SameSite::Unspecified,
            expires: Some(2_000_000_000),
            bound_hint: false,
            source_scheme: SourceScheme::Secure,
        };
        let p = serde_json::to_value(Param {
            meta: &google_sid,
            value: Some(&v),
        })
        .unwrap();
        assert_eq!(p["domain"], ".google.com");
        assert!(p.get("url").is_none());
        assert_eq!(p["secure"], false);
        assert_eq!(p["sourceScheme"], "Secure");
        assert_eq!(p["sourcePort"], 443);

        // Case 2: host-only cookie with secure=false & source_scheme=Secure (must keep http://
        // url so Chromium does not silently force secure=true, while setting sourceScheme=Secure).
        let host_secure_origin = CookieMeta {
            key: CookieKey {
                domain: "flow.google.com".into(),
                name: "pref".into(),
                path: "/".into(),
            },
            host_only: true,
            secure: false,
            http_only: false,
            same_site: SameSite::Lax,
            expires: None,
            bound_hint: false,
            source_scheme: SourceScheme::Secure,
        };
        let p = serde_json::to_value(Param {
            meta: &host_secure_origin,
            value: Some(&v),
        })
        .unwrap();
        assert_eq!(p["url"], "http://flow.google.com/");
        assert!(p.get("domain").is_none());
        assert_eq!(p["secure"], false);
        assert_eq!(p["sourceScheme"], "Secure");
        assert_eq!(p["sourcePort"], 443);

        // Case 3: legacy/Unspecified source_scheme with secure=false defaults to Secure/443.
        let mut unspecified = host_secure_origin.clone();
        unspecified.source_scheme = SourceScheme::Unspecified;
        let p = serde_json::to_value(Param {
            meta: &unspecified,
            value: Some(&v),
        })
        .unwrap();
        assert_eq!(p["url"], "http://flow.google.com/");
        assert_eq!(p["sourceScheme"], "Secure");
        assert_eq!(p["sourcePort"], 443);

        // Case 4: explicitly NonSecure cookie with secure=false emits NonSecure/80.
        let mut non_secure = host_secure_origin;
        non_secure.source_scheme = SourceScheme::NonSecure;
        let p = serde_json::to_value(Param {
            meta: &non_secure,
            value: Some(&v),
        })
        .unwrap();
        assert_eq!(p["url"], "http://flow.google.com/");
        assert_eq!(p["secure"], false);
        assert_eq!(p["sourceScheme"], "NonSecure");
        assert_eq!(p["sourcePort"], 80);

        // Case 5: secure=true always emits Secure/443 even if source_scheme were NonSecure.
        let mut always_secure = non_secure;
        always_secure.secure = true;
        let p = serde_json::to_value(Param {
            meta: &always_secure,
            value: Some(&v),
        })
        .unwrap();
        assert_eq!(p["url"], "https://flow.google.com/");
        assert_eq!(p["sourceScheme"], "Secure");
        assert_eq!(p["sourcePort"], 443);
    }

    #[test]
    fn get_cookies_parses_metadata_only_and_skips_partitioned_and_invalid() {
        let payload = json!({
            "cookies": [
                { "domain": ".Google.com", "name": "SID", "path": "/", "value": "secret-1", "secure": false },
                { "domain": "flow.google.com", "name": "host_sid", "path": "/app", "value": "secret-2", "secure": true },
                { "domain": ".example.com", "name": "part", "path": "/", "value": "secret-3", "partitionKey": { "topLevelSite": "https://a.example", "hasCrossSiteAncestor": false } },
                { "domain": "127.0.0.1", "name": "local", "path": "/", "value": "secret-4" }
            ]
        });
        let res: GetCookiesResult = serde_json::from_value(payload).unwrap();
        let keys = parse_cookie_keys(res.cookies);
        assert_eq!(keys.len(), 2);
        assert!(keys.contains(&(
            CookieKey {
                domain: "google.com".into(),
                name: "SID".into(),
                path: "/".into(),
            },
            false
        )));
        assert!(keys.contains(&(
            CookieKey {
                domain: "flow.google.com".into(),
                name: "host_sid".into(),
                path: "/app".into(),
            },
            true
        )));
    }
}
