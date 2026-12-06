//! A small RFC 6455 WebSocket client over a plain TCP connection, for the browser's
//! `DevTools` endpoint on the loopback address: the opening handshake (its
//! `Sec-WebSocket-Accept` checked), masked text frames out, and frames in with
//! continuation frames joined, pings answered and close honoured. A frame or message over
//! [`MAX_MESSAGE`] is refused. The handshake, and each call given a deadline
//! ([`Ws::set_deadline`]), ends by [`DEADLINE`] however slowly the server drips bytes.
//! Buffers that may hold a cookie's value are zeroed when dropped.

use std::io::{self, Read as _, Write as _};
use std::net::{SocketAddr, TcpStream};
use std::time::{Duration, Instant};

use base64::Engine as _;
use sha1::{Digest as _, Sha1};
use zeroize::Zeroizing;

/// The largest message (or single frame) accepted.
pub const MAX_MESSAGE: usize = 16 << 20;
/// How long a read or write may wait.
pub const TIMEOUT: Duration = Duration::from_secs(5);
/// How long the handshake, or one `DevTools` call, may take in all.
pub const DEADLINE: Duration = Duration::from_secs(10);
const GUID: &str = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";
const MAX_HANDSHAKE: usize = 16 * 1024;

pub const OP_CONTINUATION: u8 = 0x0;
pub const OP_TEXT: u8 = 0x1;
pub const OP_BINARY: u8 = 0x2;
pub const OP_CLOSE: u8 = 0x8;
pub const OP_PING: u8 = 0x9;
pub const OP_PONG: u8 = 0xA;

/// `Sec-WebSocket-Accept` for a `Sec-WebSocket-Key`.
#[must_use]
pub fn accept_key(key: &str) -> String {
    let mut h = Sha1::new();
    h.update(key.as_bytes());
    h.update(GUID.as_bytes());
    base64::engine::general_purpose::STANDARD.encode(h.finalize())
}

/// One client frame: FIN set, `opcode`, masked with `mask`.
#[must_use]
pub fn frame(opcode: u8, payload: &[u8], mask: [u8; 4]) -> Zeroizing<Vec<u8>> {
    let mut out = Zeroizing::new(Vec::with_capacity(payload.len() + 14));
    out.push(0x80 | (opcode & 0x0f));
    let len = payload.len();
    if len < 126 {
        out.push(0x80 | u8::try_from(len).unwrap_or(0));
    } else if let Ok(short) = u16::try_from(len) {
        out.push(0x80 | 0x7e);
        out.extend_from_slice(&short.to_be_bytes());
    } else {
        out.push(0x80 | 0x7f);
        out.extend_from_slice(&(len as u64).to_be_bytes());
    }
    out.extend_from_slice(&mask);
    out.extend(payload.iter().enumerate().map(|(i, b)| b ^ mask[i % 4]));
    out
}

fn bad(why: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, why)
}

/// A connected WebSocket.
#[derive(Debug)]
pub struct Ws {
    stream: TcpStream,
    closed: bool,
    deadline: Option<Instant>,
}

impl Ws {
    /// Connects to `addr` and asks for `path` (`/devtools/browser/<id>`) as a WebSocket,
    /// with `host` as the `Host` header.
    ///
    /// # Errors
    /// The connection or handshake failed, or the server's accept key is wrong.
    pub fn connect(addr: SocketAddr, host: &str, path: &str) -> io::Result<Self> {
        Self::handshake(TcpStream::connect_timeout(&addr, TIMEOUT)?, host, path)
    }

    /// Asks for `path` as a WebSocket on a connection already made (and checked).
    ///
    /// # Errors
    /// The handshake failed, or the server's accept key is wrong.
    pub fn handshake(mut stream: TcpStream, host: &str, path: &str) -> io::Result<Self> {
        stream.set_read_timeout(Some(TIMEOUT))?;
        stream.set_write_timeout(Some(TIMEOUT))?;
        stream.set_nodelay(true)?;
        let nonce = *uuid::Uuid::new_v4().as_bytes();
        let key = base64::engine::general_purpose::STANDARD.encode(nonce);
        let request = format!(
            "GET {path} HTTP/1.1\r\nHost: {host}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
        );
        stream.write_all(request.as_bytes())?;
        // Closed until the handshake is done, so dropping it early sends no close frame.
        let mut ws = Self {
            stream,
            closed: true,
            deadline: Some(Instant::now() + DEADLINE),
        };
        // Byte by byte up to the blank line, so no frame bytes are read with it.
        let mut head = Vec::with_capacity(512);
        let mut byte = [0u8; 1];
        while !head.ends_with(b"\r\n\r\n") {
            if head.len() >= MAX_HANDSHAKE {
                return Err(bad("the handshake answer is too long"));
            }
            match ws.fill(&mut byte) {
                Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => {
                    return Err(bad("the server closed during the handshake"));
                }
                r => r?,
            }
            head.push(byte[0]);
        }
        let text = String::from_utf8_lossy(&head);
        let mut lines = text.split("\r\n");
        let status = lines.next().unwrap_or_default();
        if status.split_whitespace().nth(1) != Some("101") {
            return Err(bad("the server didn't switch to a WebSocket"));
        }
        let want = accept_key(&key);
        let accepted = lines.any(|l| {
            l.split_once(':').is_some_and(|(k, v)| {
                k.trim().eq_ignore_ascii_case("sec-websocket-accept") && v.trim() == want
            })
        });
        if !accepted {
            return Err(bad("the server's Sec-WebSocket-Accept is wrong"));
        }
        ws.closed = false;
        ws.deadline = None;
        Ok(ws)
    }

    /// Bounds every read from now on: none may end after `deadline`, however slowly the
    /// server drips its bytes. None lifts it.
    pub fn set_deadline(&mut self, deadline: Option<Instant>) {
        self.deadline = deadline;
    }

    /// Fills `buf`, each read waiting at most [`TIMEOUT`] and never past the deadline.
    fn fill(&mut self, buf: &mut [u8]) -> io::Result<()> {
        let mut at = 0;
        while at < buf.len() {
            let wait = match self.deadline {
                Some(d) => {
                    let left = d.saturating_duration_since(Instant::now());
                    if left.is_zero() {
                        return Err(io::Error::new(
                            io::ErrorKind::TimedOut,
                            "the browser took too long to answer",
                        ));
                    }
                    left.min(TIMEOUT)
                }
                None => TIMEOUT,
            };
            self.stream.set_read_timeout(Some(wait))?;
            match self.stream.read(&mut buf[at..]) {
                Ok(0) => return Err(io::ErrorKind::UnexpectedEof.into()),
                Ok(n) => at += n,
                Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
                Err(e) => return Err(e),
            }
        }
        Ok(())
    }

    fn mask() -> [u8; 4] {
        let b = uuid::Uuid::new_v4();
        let b = b.as_bytes();
        [b[0], b[1], b[2], b[3]]
    }

    /// Sends one text message.
    ///
    /// # Errors
    /// The connection failed or is closed.
    pub fn send_text(&mut self, payload: &[u8]) -> io::Result<()> {
        self.send(OP_TEXT, payload)
    }

    fn send(&mut self, opcode: u8, payload: &[u8]) -> io::Result<()> {
        if self.closed {
            return Err(io::Error::new(io::ErrorKind::NotConnected, "closed"));
        }
        if payload.len() > MAX_MESSAGE {
            return Err(bad("the message is too big"));
        }
        let f = frame(opcode, payload, Self::mask());
        self.stream.write_all(&f)
    }

    /// One frame: (FIN, opcode, payload).
    fn read_frame(&mut self) -> io::Result<(bool, u8, Zeroizing<Vec<u8>>)> {
        let mut h = [0u8; 2];
        self.fill(&mut h)?;
        let fin = h[0] & 0x80 != 0;
        if h[0] & 0x70 != 0 {
            return Err(bad("a frame sets reserved bits"));
        }
        let opcode = h[0] & 0x0f;
        let masked = h[1] & 0x80 != 0;
        let len = match h[1] & 0x7f {
            126 => {
                let mut b = [0u8; 2];
                self.fill(&mut b)?;
                u64::from(u16::from_be_bytes(b))
            }
            127 => {
                let mut b = [0u8; 8];
                self.fill(&mut b)?;
                u64::from_be_bytes(b)
            }
            n => u64::from(n),
        };
        if len > MAX_MESSAGE as u64 {
            return Err(bad("a frame is too big"));
        }
        let mut mask = [0u8; 4];
        if masked {
            self.fill(&mut mask)?;
        }
        let len = usize::try_from(len).map_err(|_| bad("a frame is too big"))?;
        let mut payload = Zeroizing::new(vec![0u8; len]);
        self.fill(&mut payload)?;
        if masked {
            for (i, b) in payload.iter_mut().enumerate() {
                *b ^= mask[i % 4];
            }
        }
        Ok((fin, opcode, payload))
    }

    /// The next whole text (or binary) message: continuation frames joined, pings
    /// answered with pongs on the way.
    ///
    /// # Errors
    /// The connection failed or closed, or the server broke the protocol.
    pub fn recv(&mut self) -> io::Result<Zeroizing<Vec<u8>>> {
        let mut message: Option<Zeroizing<Vec<u8>>> = None;
        loop {
            if self.closed {
                return Err(io::Error::new(io::ErrorKind::ConnectionAborted, "closed"));
            }
            let (fin, opcode, payload) = self.read_frame()?;
            match opcode {
                OP_PING => {
                    if !fin || payload.len() > 125 {
                        return Err(bad("a bad ping"));
                    }
                    self.send(OP_PONG, &payload)?;
                }
                OP_PONG => {}
                OP_CLOSE => {
                    let _ = self.send(OP_CLOSE, &payload[..payload.len().min(2)]);
                    self.closed = true;
                    return Err(io::Error::new(
                        io::ErrorKind::ConnectionAborted,
                        "the server closed the WebSocket",
                    ));
                }
                OP_TEXT | OP_BINARY => {
                    if message.is_some() {
                        return Err(bad("a new message began before the last ended"));
                    }
                    if fin {
                        return Ok(payload);
                    }
                    message = Some(payload);
                }
                OP_CONTINUATION => {
                    let Some(m) = message.as_mut() else {
                        return Err(bad("a continuation frame with no message"));
                    };
                    if m.len() + payload.len() > MAX_MESSAGE {
                        return Err(bad("a message is too big"));
                    }
                    // Grown into fresh zeroed memory rather than reallocated in place.
                    let mut joined = Zeroizing::new(Vec::with_capacity(m.len() + payload.len()));
                    joined.extend_from_slice(m);
                    joined.extend_from_slice(&payload);
                    *m = joined;
                    if fin {
                        return message.ok_or_else(|| bad("no message"));
                    }
                }
                _ => return Err(bad("an unknown opcode")),
            }
        }
    }

    /// Says goodbye (a close frame), best effort.
    pub fn close(&mut self) {
        if !self.closed {
            let _ = self.send(OP_CLOSE, &1000u16.to_be_bytes());
            self.closed = true;
        }
        let _ = self.stream.shutdown(std::net::Shutdown::Both);
    }
}

impl Drop for Ws {
    fn drop(&mut self) {
        self.close();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_accept_key_is_rfc_6455s_example() {
        assert_eq!(
            accept_key("dGhlIHNhbXBsZSBub25jZQ=="),
            "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
        );
    }

    #[test]
    fn frames_carry_the_length_in_the_shortest_form() {
        let m = [1, 2, 3, 4];
        let f = frame(OP_TEXT, &[0u8; 125], m);
        assert_eq!((f[0], f[1]), (0x81, 0x80 | 0x7d));
        assert_eq!(f.len(), 2 + 4 + 125);
        let f = frame(OP_TEXT, &[0u8; 126], m);
        assert_eq!(f[1], 0x80 | 0x7e);
        assert_eq!(u16::from_be_bytes([f[2], f[3]]), 126);
        let f = frame(OP_TEXT, &vec![0u8; 70_000], m);
        assert_eq!(f[1], 0x80 | 0x7f);
        assert_eq!(u64::from_be_bytes(f[2..10].try_into().unwrap()), 70_000);
        // Masked: zeros come out as the mask.
        assert_eq!(&f[14..18], &m);
    }
}
