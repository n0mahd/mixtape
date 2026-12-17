//! The WebSocket client and the CDP injector against stand-in servers on a loopback TCP
//! port, written here from RFC 6455 and the `DevTools` protocol rather than from the client:
//! the handshake's accept key, masked client frames in all three length forms, fragmented
//! server messages with a ping between them, close, an oversized frame, and a browser
//! that takes `Storage.setCookies`, `Target.*` and `Network.deleteCookies`.

use std::io::{BufRead as _, BufReader, Read as _, Write as _};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::sync::{Arc, Mutex};
use std::thread::JoinHandle;

use base64::Engine as _;
use mixtape_client::cookies::cdp::{self, Cdp, CdpError};
use mixtape_client::cookies::wire::InCookie;
use mixtape_client::cookies::ws::Ws;
use mixtape_core::cookies::CookieKey;
use serde_json::{Value, json};
use sha1::Digest as _;

/// Reads an HTTP request's head: (path, headers lowercased).
fn read_head(s: &mut TcpStream) -> (String, Vec<(String, String)>) {
    let mut r = BufReader::new(s.try_clone().unwrap());
    let mut line = String::new();
    r.read_line(&mut line).unwrap();
    let path = line
        .split_whitespace()
        .nth(1)
        .unwrap_or_default()
        .to_owned();
    let mut headers = Vec::new();
    loop {
        let mut l = String::new();
        r.read_line(&mut l).unwrap();
        let l = l.trim_end();
        if l.is_empty() {
            break;
        }
        if let Some((k, v)) = l.split_once(':') {
            headers.push((k.trim().to_ascii_lowercase(), v.trim().to_owned()));
        }
    }
    assert!(
        r.buffer().is_empty(),
        "the client sent nothing past its head"
    );
    (path, headers)
}

fn accept_of(key: &str) -> String {
    let mut h = sha1::Sha1::new();
    h.update(key.as_bytes());
    h.update(b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11");
    base64::engine::general_purpose::STANDARD.encode(h.finalize())
}

/// Answers a WebSocket upgrade, with a wrong accept key when `lie`.
fn upgrade(s: &mut TcpStream, headers: &[(String, String)], lie: bool) {
    let key = &headers
        .iter()
        .find(|(k, _)| k == "sec-websocket-key")
        .unwrap()
        .1;
    assert_eq!(
        base64::engine::general_purpose::STANDARD
            .decode(key)
            .unwrap()
            .len(),
        16
    );
    let accept = if lie {
        accept_of("something else")
    } else {
        accept_of(key)
    };
    write!(
        s,
        "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: {accept}\r\n\r\n"
    )
    .unwrap();
}

/// One frame from the client: (FIN, opcode, payload, the length byte as sent).
fn read_frame(s: &mut TcpStream) -> (bool, u8, Vec<u8>, u8) {
    let mut h = [0u8; 2];
    s.read_exact(&mut h).unwrap();
    assert!(h[1] & 0x80 != 0, "a client frame is masked");
    let len = match h[1] & 0x7f {
        126 => {
            let mut b = [0u8; 2];
            s.read_exact(&mut b).unwrap();
            u64::from(u16::from_be_bytes(b))
        }
        127 => {
            let mut b = [0u8; 8];
            s.read_exact(&mut b).unwrap();
            u64::from_be_bytes(b)
        }
        n => u64::from(n),
    };
    let mut mask = [0u8; 4];
    s.read_exact(&mut mask).unwrap();
    let mut p = vec![0u8; usize::try_from(len).unwrap()];
    s.read_exact(&mut p).unwrap();
    for (i, b) in p.iter_mut().enumerate() {
        *b ^= mask[i % 4];
    }
    (h[0] & 0x80 != 0, h[0] & 0x0f, p, h[1] & 0x7f)
}

/// One unmasked server frame.
fn write_frame(s: &mut TcpStream, fin: bool, op: u8, p: &[u8]) {
    let mut f = vec![if fin { 0x80 } else { 0 } | op];
    if p.len() < 126 {
        f.push(u8::try_from(p.len()).unwrap());
    } else if let Ok(n) = u16::try_from(p.len()) {
        f.push(126);
        f.extend_from_slice(&n.to_be_bytes());
    } else {
        f.push(127);
        f.extend_from_slice(&(p.len() as u64).to_be_bytes());
    }
    f.extend_from_slice(p);
    s.write_all(&f).unwrap();
}

/// A server that takes one WebSocket connection and runs `serve` on it.
fn server(
    lie: bool,
    serve: impl FnOnce(&mut TcpStream) + Send + 'static,
) -> (SocketAddr, JoinHandle<()>) {
    let l = TcpListener::bind("127.0.0.1:0").unwrap();
    let addr = l.local_addr().unwrap();
    let h = std::thread::spawn(move || {
        let (mut s, _) = l.accept().unwrap();
        let (_, headers) = read_head(&mut s);
        upgrade(&mut s, &headers, lie);
        if !lie {
            serve(&mut s);
        }
    });
    (addr, h)
}

#[test]
fn the_accept_key_is_checked() {
    let (addr, h) = server(true, |_| {});
    let err = Ws::connect(addr, "127.0.0.1", "/devtools/browser/x").unwrap_err();
    assert!(err.to_string().contains("Accept"), "{err}");
    h.join().unwrap();
}

#[test]
fn client_frames_are_masked_in_every_length_form() {
    let (addr, h) = server(false, |s| {
        for (want_len, want_byte) in [(10usize, 10u8), (300, 126), (70_000, 127)] {
            let (fin, op, p, len_byte) = read_frame(s);
            assert!(fin);
            assert_eq!(op, 1, "text");
            assert_eq!(p.len(), want_len);
            assert_eq!(len_byte, want_byte);
            assert!(p.iter().all(|b| *b == b'a'));
            write_frame(s, true, 1, &p);
        }
    });
    let mut ws = Ws::connect(addr, "127.0.0.1", "/devtools/browser/x").unwrap();
    for n in [10, 300, 70_000] {
        ws.send_text(&vec![b'a'; n]).unwrap();
        assert_eq!(ws.recv().unwrap().len(), n);
    }
    drop(ws);
    h.join().unwrap();
}

#[test]
fn fragments_are_joined_and_pings_answered() {
    let (addr, h) = server(false, |s| {
        write_frame(s, false, 1, b"hel");
        write_frame(s, true, 9, b"p1");
        write_frame(s, false, 0, b"lo ");
        write_frame(s, true, 0, b"world");
        let (fin, op, p, _) = read_frame(s);
        assert!(fin);
        assert_eq!(
            (op, p.as_slice()),
            (0xA, &b"p1"[..]),
            "a pong with the ping's data"
        );
        // Then a close, which the client answers.
        write_frame(s, true, 8, &1000u16.to_be_bytes());
        let (_, op, ..) = read_frame(s);
        assert_eq!(op, 8);
    });
    let mut ws = Ws::connect(addr, "127.0.0.1", "/p").unwrap();
    assert_eq!(&ws.recv().unwrap()[..], b"hello world");
    assert!(ws.recv().is_err(), "closed");
    h.join().unwrap();
}

#[test]
fn an_oversized_frame_is_refused() {
    let (addr, h) = server(false, |s| {
        let mut f = vec![0x81, 127];
        f.extend_from_slice(&(17u64 << 20).to_be_bytes());
        s.write_all(&f).unwrap();
    });
    let mut ws = Ws::connect(addr, "127.0.0.1", "/p").unwrap();
    let err = ws.recv().unwrap_err();
    assert!(err.to_string().contains("too big"), "{err}");
    h.join().unwrap();
}

/// A stand-in browser: `/json/version` on one connection (naming `ws_url`, or its own
/// browser target), then its browser target over a WebSocket. Every call is recorded.
struct Browser {
    port: u16,
    calls: Arc<Mutex<Vec<Value>>>,
    _thread: JoinHandle<()>,
}

fn browser(ws_url: Option<String>, open_pages: bool) -> Browser {
    let l = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = l.local_addr().unwrap().port();
    let calls = Arc::new(Mutex::new(Vec::new()));
    let seen = Arc::clone(&calls);
    let thread = std::thread::spawn(move || {
        // A real Chromium answers /json/version and keeps the connection open, even when
        // asked to close it: so does this one.
        let mut kept_open = Vec::new();
        for conn in l.incoming() {
            let Ok(mut s) = conn else { return };
            let (path, headers) = read_head(&mut s);
            if path == "/json/version" {
                let url = ws_url
                    .clone()
                    .unwrap_or_else(|| format!("ws://127.0.0.1:{port}/devtools/browser/abc-123"));
                let body =
                    json!({ "Browser": "Chrome/131.0.6778.85", "webSocketDebuggerUrl": url })
                        .to_string();
                write!(
                    s,
                    "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
                    body.len()
                )
                .unwrap();
                kept_open.push(s);
                continue;
            }
            assert_eq!(path, "/devtools/browser/abc-123");
            upgrade(&mut s, &headers, false);
            loop {
                let mut h = [0u8; 1];
                if s.peek(&mut h).map_or(true, |n| n == 0) {
                    break;
                }
                let (_, op, p, _) = read_frame(&mut s);
                if op == 8 {
                    break;
                }
                let msg: Value = serde_json::from_slice(&p).unwrap();
                seen.lock().unwrap().push(msg.clone());
                // An event first: the client reads past it.
                write_frame(
                    &mut s,
                    true,
                    1,
                    br#"{"method":"Target.targetCreated","params":{}}"#,
                );
                let id = msg["id"].clone();
                let method = msg["method"].as_str().unwrap_or_default();
                let reply = match method {
                    "Target.getTargets" => json!({ "id": id, "result": { "targetInfos":
                        if open_pages { json!([{ "targetId": "PAGE1", "type": "page" }]) } else { json!([{ "targetId": "SW", "type": "service_worker" }]) } } }),
                    "Target.createTarget" => json!({ "id": id, "result": { "targetId": "NEW1" } }),
                    "Target.attachToTarget" => json!({ "id": id, "result": { "sessionId": "S1" } }),
                    "Network.deleteCookies" if msg["params"]["name"] == "stuck" => {
                        json!({ "id": id, "error": { "code": -32000, "message": "nope" } })
                    }
                    "Storage.getCookies" => json!({ "id": id, "result": { "cookies": [
                        { "domain": ".google.com", "name": "SID", "path": "/", "value": "never-retained-1", "secure": false },
                        { "domain": "flow.google.com", "name": "host_cookie", "path": "/", "value": "never-retained-2", "secure": true },
                        { "domain": ".example.com", "name": "partitioned", "path": "/", "value": "never-retained-3", "partitionKey": { "topLevelSite": "https://a.example", "hasCrossSiteAncestor": false } }
                    ] } }),
                    "Storage.setCookies"
                        if msg["params"]["cookies"]
                            .as_array()
                            .is_some_and(|arr| arr.iter().any(|c| c["name"] == "poison")) =>
                    {
                        json!({ "id": id, "error": { "code": -32602, "message": "Invalid cookie fields" } })
                    }
                    _ => json!({ "id": id, "result": {} }),
                };
                write_frame(&mut s, true, 1, reply.to_string().as_bytes());
            }
        }
    });
    Browser {
        port,
        calls,
        _thread: thread,
    }
}

fn incoming(domain: &str, name: &str, host_only: bool, value: &str) -> InCookie {
    serde_json::from_value(json!({
        "domain": domain, "name": name, "path": "/", "host_only": host_only,
        "secure": true, "http_only": true, "same_site": "lax", "expires": 2_000_000_000,
        "value": value,
    }))
    .unwrap()
}

fn key(domain: &str, name: &str) -> CookieKey {
    CookieKey {
        domain: domain.into(),
        name: name.into(),
        path: "/".into(),
    }
}

#[test]
fn cookies_are_set_on_the_browser_target_and_deleted_in_a_page_session() {
    let b = browser(None, false);
    let mut cdp = Cdp::connect(b.port).unwrap();
    assert_eq!(cdp.browser, "Chrome/131.0.6778.85");
    let a = incoming("example.com", "host", true, "set-value-not-real-1");
    let c = incoming("example.com", "dom", false, "set-value-not-real-2");
    cdp.set_cookies(&[&a, &c]).unwrap();
    cdp.delete_cookies(&[
        (key("example.com", "gone"), true),
        (key("example.com", "stuck"), false),
    ])
    .unwrap();
    drop(cdp);
    let calls = b.calls.lock().unwrap().clone();
    let methods: Vec<&str> = calls
        .iter()
        .map(|c| c["method"].as_str().unwrap())
        .collect();
    assert_eq!(
        methods,
        [
            "Storage.setCookies",
            "Target.getTargets",
            "Target.createTarget",
            "Target.attachToTarget",
            "Network.deleteCookies",
            "Network.deleteCookies",
            "Target.detachFromTarget",
            "Target.closeTarget",
            "Storage.setCookies",
        ]
    );
    let set = &calls[0]["params"]["cookies"];
    assert_eq!(set[0]["url"], "https://example.com/");
    assert!(
        set[0].get("domain").is_none(),
        "a host-only cookie names no domain"
    );
    assert_eq!(set[0]["value"], "set-value-not-real-1");
    assert_eq!(set[1]["domain"], ".example.com");
    assert_eq!(set[1]["sameSite"], "Lax");
    assert_eq!(set[1]["expires"], 2_000_000_000);
    assert_eq!(
        calls[3]["params"],
        json!({ "targetId": "NEW1", "flatten": true })
    );
    assert_eq!(calls[4]["sessionId"], "S1");
    assert_eq!(
        calls[4]["params"],
        json!({ "name": "gone", "domain": "example.com", "path": "/" })
    );
    assert_eq!(calls[5]["params"]["domain"], ".example.com");
    assert_eq!(
        calls[7]["params"]["targetId"], "NEW1",
        "the page opened for it is closed"
    );
    // What deleteCookies refused is set expired instead.
    let fallback = &calls[8]["params"]["cookies"][0];
    assert_eq!(fallback["name"], "stuck");
    assert_eq!(fallback["expires"], 1);
    assert_eq!(fallback["value"], "");
}

#[test]
fn an_open_page_is_used_and_left_open() {
    let b = browser(None, true);
    let mut cdp = Cdp::connect(b.port).unwrap();
    cdp.delete_cookies(&[(key("example.com", "gone"), true)])
        .unwrap();
    drop(cdp);
    let calls = b.calls.lock().unwrap().clone();
    let methods: Vec<&str> = calls
        .iter()
        .map(|c| c["method"].as_str().unwrap())
        .collect();
    assert_eq!(
        methods,
        [
            "Target.getTargets",
            "Target.attachToTarget",
            "Network.deleteCookies",
            "Target.detachFromTarget"
        ]
    );
    assert_eq!(calls[1]["params"]["targetId"], "PAGE1");
}

#[test]
fn a_websocket_anywhere_but_this_ports_loopback_is_refused() {
    for url in [
        "ws://192.0.2.7:9222/devtools/browser/abc-123".to_owned(),
        "ws://localhost:9222/devtools/browser/abc-123".to_owned(),
        "wss://127.0.0.1:9222/devtools/browser/abc-123".to_owned(),
        "ws://127.0.0.1:1/devtools/browser/abc-123".to_owned(),
        "ws://127.0.0.1:9222/devtools/page/abc-123".to_owned(),
    ] {
        let b = browser(Some(url.clone()), false);
        // The stand-in's own port differs from 9222/1, so only its exact URL would pass.
        let got = cdp::version(b.port);
        assert!(matches!(got, Err(CdpError::Refused(_))), "{url}: {got:?}");
        assert!(b.calls.lock().unwrap().is_empty());
    }
    // Nothing listening: unreachable.
    let l = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = l.local_addr().unwrap().port();
    drop(l);
    assert!(matches!(cdp::version(port), Err(CdpError::Unreachable(_))));
}

/// A stand-in browser that answers `/json/version` and the upgrade, then never answers a
/// call: `flood` sends it unrelated events without end, else it drips a frame one byte
/// at a time, each just inside the client's read timeout.
fn stalling_browser(flood: bool) -> (u16, Arc<Mutex<usize>>) {
    let l = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = l.local_addr().unwrap().port();
    let sent = Arc::new(Mutex::new(0usize));
    let count = Arc::clone(&sent);
    std::thread::spawn(move || {
        let mut kept_open = Vec::new();
        for conn in l.incoming() {
            let Ok(mut s) = conn else { return };
            let (path, headers) = read_head(&mut s);
            if path == "/json/version" {
                let body = json!({ "Browser": "Chrome/131.0",
                    "webSocketDebuggerUrl": format!("ws://127.0.0.1:{port}/devtools/browser/abc-123") })
                .to_string();
                write!(
                    s,
                    "HTTP/1.1 200 OK\r\nContent-Length: {}\r\n\r\n{body}",
                    body.len()
                )
                .unwrap();
                kept_open.push(s);
                continue;
            }
            upgrade(&mut s, &headers, false);
            let _ = read_frame(&mut s);
            let count = Arc::clone(&count);
            std::thread::spawn(move || {
                if flood {
                    let event = br#"{"method":"Target.targetInfoChanged","params":{}}"#;
                    let mut f = vec![0x81, u8::try_from(event.len()).unwrap()];
                    f.extend_from_slice(event);
                    while s.write_all(&f).is_ok() {
                        *count.lock().unwrap() += 1;
                    }
                } else {
                    // A frame's header, then its payload a byte every 4 s: each read
                    // waits under the 5 s timeout, so only an overall deadline ends it.
                    let _ = s.write_all(&[0x81, 100]);
                    for _ in 0..100 {
                        std::thread::sleep(std::time::Duration::from_secs(4));
                        if s.write_all(b" ").is_err() {
                            return;
                        }
                        *count.lock().unwrap() += 1;
                    }
                }
            });
        }
    });
    (port, sent)
}

#[test]
fn a_flood_of_unrelated_events_ends_a_call_promptly() {
    let (port, sent) = stalling_browser(true);
    let mut cdp = Cdp::connect(port).unwrap();
    let started = std::time::Instant::now();
    let err = cdp
        .set_cookies(&[&incoming("example.com", "a", true, "flood-value-not-real")])
        .unwrap_err();
    assert!(
        started.elapsed() < std::time::Duration::from_secs(5),
        "{:?}",
        started.elapsed()
    );
    assert!(
        matches!(&err, CdpError::Protocol(m) if m.contains("256")),
        "{err:?}"
    );
    assert!(*sent.lock().unwrap() > cdp::MAX_SKIPPED);
}

#[test]
fn a_dripping_answer_is_given_up_at_the_deadline() {
    let (port, _) = stalling_browser(false);
    let mut cdp = Cdp::connect(port).unwrap();
    let started = std::time::Instant::now();
    let err = cdp
        .set_cookies(&[&incoming("example.com", "a", true, "drip-value-not-real")])
        .unwrap_err();
    let took = started.elapsed().as_secs_f64();
    let deadline = mixtape_client::cookies::ws::DEADLINE.as_secs_f64();
    assert!(matches!(err, CdpError::Unreachable(_)), "{err:?}");
    assert!(took >= deadline - 1.0 && took < deadline + 3.0, "{took}");
}

#[test]
fn get_cookie_keys_reads_live_jar_metadata_without_partitioned_cookies() {
    let b = browser(None, false);
    let mut cdp = Cdp::connect(b.port).unwrap();
    let keys = cdp.get_cookie_keys().unwrap();
    drop(cdp);
    assert_eq!(keys.len(), 2);
    assert!(keys.contains(&(key("google.com", "SID"), false)));
    assert!(keys.contains(&(key("flow.google.com", "host_cookie"), true)));
    let calls = b.calls.lock().unwrap().clone();
    assert_eq!(calls.len(), 1);
    assert_eq!(calls[0]["method"], "Storage.getCookies");
    assert!(calls[0].get("sessionId").is_none());
}

#[test]
fn batch_protocol_error_falls_back_to_per_cookie_so_one_bad_cookie_never_poisons_the_batch() {
    let b = browser(None, false);
    let mut cdp = Cdp::connect(b.port).unwrap();
    let good_1 = incoming("google.com", "SID", false, "val-good-1");
    let bad = incoming("bad.example", "poison", true, "val-bad-secret-never-logged");
    let good_2 = incoming("flow.google.com", "session", true, "val-good-2");
    let rejected = cdp.set_cookies(&[&good_1, &bad, &good_2]).unwrap();
    drop(cdp);

    assert_eq!(rejected.len(), 1);
    assert_eq!(rejected[0].key, key("bad.example", "poison"));
    assert!(rejected[0].host_only);
    assert!(
        !rejected[0].reason.contains("val-bad-secret"),
        "rejection reason must never contain a cookie value"
    );

    let calls = b.calls.lock().unwrap().clone();
    // 1 initial batch of 3 (fails), then 3 single-cookie retries.
    assert_eq!(calls.len(), 4);
    assert_eq!(calls[0]["params"]["cookies"].as_array().unwrap().len(), 3);
    assert_eq!(calls[1]["params"]["cookies"].as_array().unwrap().len(), 1);
    assert_eq!(calls[1]["params"]["cookies"][0]["name"], "SID");
    assert_eq!(calls[2]["params"]["cookies"].as_array().unwrap().len(), 1);
    assert_eq!(calls[2]["params"]["cookies"][0]["name"], "poison");
    assert_eq!(calls[3]["params"]["cookies"].as_array().unwrap().len(), 1);
    assert_eq!(calls[3]["params"]["cookies"][0]["name"], "session");
}

fn spawn_stateful_cdp_browser(jar: Arc<Mutex<Vec<Value>>>, ws_connects: Arc<Mutex<usize>>) -> u16 {
    let cdp_listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let cdp_port = cdp_listener.local_addr().unwrap().port();
    std::thread::spawn(move || {
        let mut kept_open = Vec::new();
        for conn in cdp_listener.incoming() {
            let Ok(mut s) = conn else { return };
            let (path, headers) = read_head(&mut s);
            if path == "/json/version" {
                let body = json!({
                    "Browser": "Chrome/155.0.0.0",
                    "webSocketDebuggerUrl": format!("ws://127.0.0.1:{cdp_port}/devtools/browser/drift-1")
                })
                .to_string();
                write!(
                    s,
                    "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
                    body.len()
                )
                .unwrap();
                kept_open.push(s);
                continue;
            }
            *ws_connects.lock().unwrap() += 1;
            upgrade(&mut s, &headers, false);
            loop {
                let mut h = [0u8; 1];
                if s.peek(&mut h).map_or(true, |n| n == 0) {
                    break;
                }
                let (_, op, p, _) = read_frame(&mut s);
                if op == 8 {
                    break;
                }
                let msg: Value = serde_json::from_slice(&p).unwrap();
                let id = msg["id"].clone();
                let method = msg["method"].as_str().unwrap_or_default();
                let reply = match method {
                    "Storage.getCookies" => {
                        let cookies = jar.lock().unwrap().clone();
                        json!({ "id": id, "result": { "cookies": cookies } })
                    }
                    "Storage.setCookies" => {
                        let mut j = jar.lock().unwrap();
                        for c in msg["params"]["cookies"].as_array().unwrap() {
                            let name = c["name"].as_str().unwrap().to_owned();
                            if name == "dropme" {
                                continue;
                            }
                            let domain = c.get("domain").and_then(Value::as_str).map_or_else(
                                || {
                                    c["url"]
                                        .as_str()
                                        .unwrap()
                                        .split("://")
                                        .nth(1)
                                        .unwrap()
                                        .split('/')
                                        .next()
                                        .unwrap()
                                        .to_owned()
                                },
                                str::to_owned,
                            );
                            let path = c["path"].as_str().unwrap_or("/").to_owned();
                            j.retain(|existing| {
                                !(existing["domain"] == domain
                                    && existing["name"] == name
                                    && existing["path"] == path)
                            });
                            j.push(json!({
                                "domain": domain, "name": name, "path": path,
                                "value": c["value"], "secure": c["secure"],
                            }));
                        }
                        json!({ "id": id, "result": {} })
                    }
                    _ => json!({ "id": id, "result": {} }),
                };
                write_frame(&mut s, true, 1, reply.to_string().as_bytes());
            }
        }
    });
    cdp_port
}

fn spawn_cookie_sync_hub(seen_sinces: Arc<Mutex<Vec<u64>>>) -> u16 {
    let hub_listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let hub_port = hub_listener.local_addr().unwrap().port();
    std::thread::spawn(move || {
        for conn in hub_listener.incoming() {
            let Ok(mut s) = conn else { return };
            let mut reader = BufReader::new(s.try_clone().unwrap());
            let mut req_line = String::new();
            if reader.read_line(&mut req_line).is_err() || req_line.is_empty() {
                continue;
            }
            let mut content_len = 0usize;
            loop {
                let mut line = String::new();
                reader.read_line(&mut line).unwrap();
                let trimmed = line.trim_end();
                if trimmed.is_empty() {
                    break;
                }
                if let Some((k, v)) = trimmed.split_once(':')
                    && k.eq_ignore_ascii_case("content-length")
                {
                    content_len = v.trim().parse().unwrap_or(0);
                }
            }
            let mut body = vec![0u8; content_len];
            if content_len > 0 {
                reader.read_exact(&mut body).unwrap();
            }
            let policy_json = json!({
                "protocol": 1, "enabled": true, "role": "sink", "browser": null,
                "policy": { "mode": "allowlist", "rules": [], "revoked": [], "version": 1 },
                "hard_block_hosts": ["hub.example.ts.net"],
                "hard_block_names": ["__Host-mixtape"],
            });
            let resp_body = if req_line.starts_with("GET /api/cookies/policy") {
                policy_json.to_string()
            } else {
                let req: Value = serde_json::from_slice(&body).unwrap();
                let since = req["since"].as_u64().unwrap();
                seen_sinces.lock().unwrap().push(since);
                if since == 0 {
                    json!({
                        "protocol": 1, "enabled": true, "role": "sink", "browser": null,
                        "policy": policy_json, "generation": 5, "full": true,
                        "domains": ["google.com", "flow.google.com"],
                        "cookies": [
                            { "domain": "google.com", "name": "SID", "path": "/", "host_only": false,
                              "secure": false, "http_only": false, "same_site": "unspecified",
                              "expires": 4_000_000_000_i64, "bound_hint": false, "source_scheme": "secure",
                              "value": "secret-sid-never-in-problem" },
                            { "domain": "flow.google.com", "name": "session", "path": "/", "host_only": true,
                              "secure": true, "http_only": true, "same_site": "lax",
                              "expires": null, "bound_hint": false, "source_scheme": "secure",
                              "value": "secret-flow-never-in-problem" },
                            { "domain": "flow.google.com", "name": "dropme", "path": "/", "host_only": true,
                              "secure": true, "http_only": true, "same_site": "lax",
                              "expires": null, "bound_hint": false, "source_scheme": "secure",
                              "value": "secret-dropme-never-in-problem" }
                        ],
                        "delete": []
                    })
                    .to_string()
                } else {
                    json!({
                        "protocol": 1, "enabled": true, "role": "sink", "browser": null,
                        "policy": policy_json, "generation": 5, "full": false,
                        "domains": [], "cookies": [], "delete": []
                    })
                    .to_string()
                }
            };
            write!(
                s,
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{resp_body}",
                resp_body.len()
            )
            .unwrap();
        }
    });
    hub_port
}

#[test]
fn tick_detects_live_jar_drift_heals_with_single_cdp_connect_and_never_loops() {
    use mixtape_client::config::{ArtifactsConfig, Config, CookiesConfig, Paths};
    use mixtape_client::cookies::sink_state::{self, SinkState};
    use mixtape_client::cookies::{Engine, tick, tick_force};

    let jar: Arc<Mutex<Vec<Value>>> = Arc::new(Mutex::new(Vec::new()));
    let ws_connects = Arc::new(Mutex::new(0usize));
    let cdp_port = spawn_stateful_cdp_browser(Arc::clone(&jar), Arc::clone(&ws_connects));

    let seen_sinces: Arc<Mutex<Vec<u64>>> = Arc::new(Mutex::new(Vec::new()));
    let hub_port = spawn_cookie_sync_hub(Arc::clone(&seen_sinces));

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let config = Config {
        hub: format!("http://127.0.0.1:{hub_port}"),
        client_id: "c1".into(),
        token: "tok".into(),
        machine: "m1".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: CookiesConfig {
            cdp_port,
            ..CookiesConfig::default()
        },
        artifacts: ArtifactsConfig::default(),
        board_remote_actions: false,
    };
    let mut engine = Engine::default();

    // Tick 1: initial full sync. SID and flow.google.com/session land; dropme does not.
    let t1 = tick(&paths, &config, &mut engine);
    assert_eq!(
        t1.lines,
        ["Cookies: injected 2 into Chrome/155.0.0.0, removed 0."]
    );
    assert_eq!(t1.problems.len(), 1, "{:?}", t1.problems);
    assert!(
        t1.problems[0].contains("flow.google.com/dropme"),
        "{:?}",
        t1.problems
    );
    assert!(
        !t1.problems[0].contains("secret-"),
        "problem output must never contain cookie values: {:?}",
        t1.problems
    );
    let state1 = SinkState::load(&sink_state::path(&paths));
    assert_eq!(state1.applied_gen, 5);
    assert_eq!(
        state1.injected.len(),
        2,
        "dropped cookie must NOT be recorded in cookies.json"
    );
    assert_eq!(*ws_connects.lock().unwrap(), 1, "one CDP connect per tick");

    // Tick 2: no drift -> sends since = 5 (no infinite loop despite dropme missing).
    let t2 = tick(&paths, &config, &mut engine);
    assert!(t2.lines.is_empty(), "{:?}", t2.lines);
    assert!(t2.problems.is_empty(), "{:?}", t2.problems);
    assert_eq!(*seen_sinces.lock().unwrap(), vec![0, 5]);
    assert_eq!(*ws_connects.lock().unwrap(), 2, "one CDP connect per tick");

    // Tick 3: simulate Chrome crash wiping flow.google.com/session from the live jar.
    jar.lock()
        .unwrap()
        .retain(|c| c["name"].as_str() != Some("session"));
    let t3 = tick(&paths, &config, &mut engine);
    assert_eq!(
        *seen_sinces.lock().unwrap(),
        vec![0, 5, 0],
        "live-jar drift must trigger since=0 reconciliation"
    );
    assert_eq!(
        t3.lines,
        ["Cookies: injected 2 into Chrome/155.0.0.0, removed 0."]
    );
    assert_eq!(
        *ws_connects.lock().unwrap(),
        3,
        "drift probe and apply must reuse one CDP connection"
    );
    assert!(
        jar.lock()
            .unwrap()
            .iter()
            .any(|c| c["name"] == "session" && c["domain"] == "flow.google.com"),
        "missing session cookie must be healed back into Chrome"
    );

    // Tick 4: explicit --force / fresh launch sends since = 0 even with zero drift.
    let t4 = tick_force(&paths, &config, &mut engine, true);
    assert_eq!(*seen_sinces.lock().unwrap(), vec![0, 5, 0, 0]);
    assert_eq!(
        t4.lines,
        ["Cookies: injected 2 into Chrome/155.0.0.0, removed 0."]
    );
    assert_eq!(*ws_connects.lock().unwrap(), 4);
}

fn query_raw_storage_cookies(port: u16, ws_path: &str) -> Vec<Value> {
    let addr: SocketAddr = format!("127.0.0.1:{port}").parse().unwrap();
    let mut ws = Ws::connect(addr, &format!("127.0.0.1:{port}"), ws_path).unwrap();
    ws.send_text(br#"{"id":1,"method":"Storage.getCookies","params":{}}"#)
        .unwrap();
    loop {
        let msg = ws.recv().unwrap();
        let v: Value = serde_json::from_slice(&msg).unwrap();
        if v.get("id").and_then(Value::as_u64) == Some(1) {
            return v["result"]["cookies"].as_array().unwrap().clone();
        }
    }
}

struct HeadlessChromium {
    child: std::process::Child,
    _profile: tempfile::TempDir,
    port: u16,
    version: cdp::Version,
}

impl Drop for HeadlessChromium {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

fn spawn_headless_chromium() -> HeadlessChromium {
    use std::process::{Command, Stdio};
    use std::time::{Duration, Instant};

    let profile = tempfile::tempdir().unwrap();
    let probe = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = probe.local_addr().unwrap().port();
    drop(probe);
    let child = Command::new("/usr/bin/chromium")
        .args([
            "--headless=new",
            "--no-first-run",
            "--no-default-browser-check",
            "--disable-gpu",
            "--remote-debugging-address=127.0.0.1",
            &format!("--remote-debugging-port={port}"),
            &format!("--user-data-dir={}", profile.path().display()),
            "about:blank",
        ])
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .expect("spawn /usr/bin/chromium");
    let deadline = Instant::now() + Duration::from_secs(15);
    let version = loop {
        match cdp::version(port) {
            Ok(v) => break v,
            Err(_) if Instant::now() < deadline => {
                std::thread::sleep(Duration::from_millis(100));
            }
            Err(e) => panic!("chromium CDP never became ready on port {port}: {e}"),
        }
    };
    HeadlessChromium {
        child,
        _profile: profile,
        port,
        version,
    }
}

#[test]
#[ignore = "spawns real headless /usr/bin/chromium with an isolated temporary profile"]
fn real_headless_chromium_preserves_source_scheme_and_reads_back_live_jar() {
    let chrome = spawn_headless_chromium();
    let make = |v: Value| -> InCookie { serde_json::from_value(v).unwrap() };
    let future = 2_100_000_000_i64;
    let samples = [
        make(json!({
            "domain": "google.com", "name": "SID", "path": "/", "host_only": false,
            "secure": false, "http_only": false, "same_site": "unspecified",
            "expires": future, "bound_hint": false, "source_scheme": "secure", "value": "test-sid-val"
        })),
        make(json!({
            "domain": "google.com", "name": "HSID", "path": "/", "host_only": false,
            "secure": false, "http_only": true, "same_site": "unspecified",
            "expires": future, "bound_hint": false, "source_scheme": "secure", "value": "test-hsid-val"
        })),
        make(json!({
            "domain": "flow.google.com", "name": "host_pref", "path": "/", "host_only": true,
            "secure": false, "http_only": false, "same_site": "lax",
            "expires": null, "bound_hint": false, "source_scheme": "secure", "value": "test-flow-pref"
        })),
        make(json!({
            "domain": "flow.google.com", "name": "host_sess", "path": "/", "host_only": true,
            "secure": true, "http_only": true, "same_site": "lax",
            "expires": future, "bound_hint": false, "source_scheme": "secure", "value": "test-flow-sess"
        })),
        make(json!({
            "domain": "plain.example", "name": "http_id", "path": "/", "host_only": true,
            "secure": false, "http_only": false, "same_site": "lax",
            "expires": future, "bound_hint": false, "source_scheme": "non_secure", "value": "test-http-val"
        })),
    ];
    let refs: Vec<&InCookie> = samples.iter().collect();

    let mut cdp = Cdp::connect(chrome.port).unwrap();
    let rejected = cdp.set_cookies(&refs).unwrap();
    assert!(rejected.is_empty(), "unexpected rejections: {rejected:?}");

    let keys = cdp.get_cookie_keys().unwrap();
    for (domain, name, host_only) in [
        ("google.com", "SID", false),
        ("google.com", "HSID", false),
        ("flow.google.com", "host_pref", true),
        ("flow.google.com", "host_sess", true),
        ("plain.example", "http_id", true),
    ] {
        assert!(keys.contains(&(key(domain, name), host_only)), "{keys:?}");
    }
    drop(cdp);

    let raw_cookies = query_raw_storage_cookies(chrome.port, &chrome.version.path);
    for (domain, name, secure, scheme, sport) in [
        (".google.com", "SID", false, "Secure", 443),
        (".google.com", "HSID", false, "Secure", 443),
        ("flow.google.com", "host_pref", false, "Secure", 443),
        ("flow.google.com", "host_sess", true, "Secure", 443),
        ("plain.example", "http_id", false, "NonSecure", 80),
    ] {
        let got = raw_cookies
            .iter()
            .find(|c| c["domain"] == domain && c["name"] == name)
            .unwrap();
        assert_eq!(got["secure"], secure, "{domain}/{name}");
        assert_eq!(got["sourceScheme"], scheme, "{domain}/{name}");
        assert_eq!(got["sourcePort"], sport, "{domain}/{name}");
    }
    eprintln!(
        "Headless {} verified: .google.com SID/HSID (secure=false, sourceScheme=Secure, sourcePort=443), flow.google.com host-only cookies, plain.example (NonSecure/80), and get_cookie_keys readback.",
        chrome.version.browser
    );
}
