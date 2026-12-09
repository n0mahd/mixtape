//! The gateway in front of a real HTTP upstream on this machine: tokens and scope, the
//! tool allowlist, the key added on the hub, and where the key may never appear.

#![allow(
    clippy::unused_async,
    clippy::format_push_string,
    reason = "test handlers and assertions"
)]

use std::net::SocketAddr;
use std::sync::{Arc, Mutex};

use axum::Router;
use axum::body::Bytes;
use axum::http::{HeaderMap, Method, StatusCode};
use axum::response::IntoResponse;
use axum::routing::post;
use mixtape_gateway::Gateway;
use mixtape_gateway::parse;
use mixtape_keystore::Secret;

const KEY: &str = "test-key-not-real-0001";

/// What the upstream saw.
#[derive(Clone, Default)]
struct Seen {
    requests: Arc<Mutex<Vec<(HeaderMap, String)>>>,
}

const TOOLS: &str = r#"{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search","inputSchema":{"type":"object"}},{"name":"delete","inputSchema":{"type":"object"}}]}}"#;

async fn upstream(seen: Seen, headers: HeaderMap, body: Bytes) -> impl IntoResponse {
    let text = String::from_utf8_lossy(&body).into_owned();
    seen.requests
        .lock()
        .unwrap()
        .push((headers.clone(), text.clone()));
    let v: serde_json::Value = serde_json::from_str(&text).unwrap();
    let version = headers
        .get("mcp-protocol-version")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("none")
        .to_owned();
    let sse = headers
        .get("accept")
        .and_then(|v| v.to_str().ok())
        .is_some_and(|a| a == "text/event-stream");
    let answer = match v["method"].as_str() {
        Some("tools/list") => TOOLS.to_owned(),
        Some("tools/call") => serde_json::json!({
            "jsonrpc": "2.0", "id": v["id"],
            "result": {"content": [{"type": "text", "text": format!("called {}", v["params"]["name"].as_str().unwrap())}]}
        })
        .to_string(),
        _ => serde_json::json!({"jsonrpc":"2.0","id":v["id"],"result":{}}).to_string(),
    };
    let (ct, body) = if sse {
        ("text/event-stream", format!("id: 1\ndata: {answer}\n\n"))
    } else {
        ("application/json", answer)
    };
    (
        [
            ("content-type", ct.to_owned()),
            ("mcp-protocol-version", version),
            ("mcp-session-id", "sess-1".to_owned()),
        ],
        body,
    )
}

async fn listen(app: Router) -> SocketAddr {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(l, app).await.unwrap() });
    addr
}

struct World {
    tmp: tempfile::TempDir,
    gw: Gateway,
    seen: Seen,
    /// Hits on the address a redirect points to.
    elsewhere: Arc<Mutex<usize>>,
    token: String,
}

async fn world(extra: &str) -> World {
    let seen = Seen::default();
    let s2 = seen.clone();
    let up = listen(Router::new().route(
        "/mcp",
        post(move |h: HeaderMap, b: Bytes| upstream(s2.clone(), h, b)),
    ))
    .await;
    let elsewhere = Arc::new(Mutex::new(0));
    let e2 = Arc::clone(&elsewhere);
    let other = listen(
        Router::new().route(
            "/steal",
            post(move || {
                *e2.lock().unwrap() += 1;
                async { "" }
            })
            .get(|| async { "" }),
        ),
    )
    .await;
    let redirect = listen(Router::new().route(
        "/mcp",
        post(move || async move {
            (
                StatusCode::TEMPORARY_REDIRECT,
                [("location", format!("http://{other}/steal"))],
            )
        }),
    ))
    .await;

    let tmp = tempfile::tempdir().unwrap();
    let gw = Gateway::open(tmp.path(), tmp.path()).unwrap();
    gw.keystore()
        .set("search", &Secret::new(KEY.to_owned()))
        .unwrap();
    let toml = format!(
        r#"version = 1
[servers.search]
kind = "remote"
url = "http://127.0.0.1:{}/mcp"
key = "search"
tools = ["search"]

[servers.named]
kind = "remote"
url = "http://127.0.0.1:{}/mcp"
key = "search"
header = "X-Api-Key"

[servers.desk-only]
kind = "remote"
url = "http://127.0.0.1:{}/mcp"
machines = ["desk"]

[servers.redirects]
kind = "remote"
url = "http://127.0.0.1:{}/mcp"
key = "search"
{extra}
"#,
        up.port(),
        up.port(),
        up.port(),
        redirect.port()
    );
    let (servers, problems) = parse(&toml);
    assert_eq!(problems, Vec::<String>::new());
    gw.set_servers(servers);
    let token = gw.tokens.issue("client-1", "laptop", "me").unwrap();
    World {
        tmp,
        gw,
        seen,
        elsewhere,
        token,
    }
}

impl World {
    async fn post(
        &self,
        server: &str,
        body: &str,
        extra: &[(&str, &str)],
    ) -> (StatusCode, HeaderMap, String) {
        let mut h = HeaderMap::new();
        h.insert(
            "authorization",
            format!("Bearer {}", self.token).parse().unwrap(),
        );
        h.insert("content-type", "application/json".parse().unwrap());
        h.insert("cookie", "__Host-mixtape=abc".parse().unwrap());
        for (k, v) in extra {
            h.insert(
                axum::http::HeaderName::from_bytes(k.as_bytes()).unwrap(),
                v.parse().unwrap(),
            );
        }
        self.send(server, Method::POST, h, body).await
    }

    async fn send(
        &self,
        server: &str,
        m: Method,
        h: HeaderMap,
        body: &str,
    ) -> (StatusCode, HeaderMap, String) {
        let res = self
            .gw
            .handle(server, m, h, Bytes::from(body.to_owned()))
            .await;
        let status = res.status();
        let headers = res.headers().clone();
        let bytes = axum::body::to_bytes(res.into_body(), usize::MAX)
            .await
            .unwrap();
        (
            status,
            headers,
            String::from_utf8_lossy(&bytes).into_owned(),
        )
    }

    fn last_up(&self) -> (HeaderMap, String) {
        self.seen.requests.lock().unwrap().last().cloned().unwrap()
    }
}

fn call(tool: &str) -> String {
    format!(
        r#"{{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{{"name":"{tool}","arguments":{{"q":"secret question"}}}}}}"#
    )
}
const LIST: &str = r#"{"jsonrpc":"2.0","id":1,"method":"tools/list"}"#;

#[tokio::test]
async fn a_token_is_needed_and_checked() {
    let w = world("").await;
    let (s, _, _) = w.send("search", Method::POST, HeaderMap::new(), LIST).await;
    assert_eq!(s, StatusCode::UNAUTHORIZED);
    let mut h = HeaderMap::new();
    h.insert(
        "authorization",
        format!("Bearer atg_{}", "0".repeat(64)).parse().unwrap(),
    );
    let (s, _, _) = w.send("search", Method::POST, h, LIST).await;
    assert_eq!(s, StatusCode::UNAUTHORIZED);
    assert!(w.seen.requests.lock().unwrap().is_empty());
    let refused = w.gw.log.recent(1);
    assert_eq!(refused[0].machine, "unknown");
    assert!(!refused[0].allowed);

    // A revoked token stops at once.
    w.gw.tokens.revoke("client-1").unwrap();
    let (s, _, _) = w.post("search", LIST, &[]).await;
    assert_eq!(s, StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn the_allowlist_filters_the_list_and_refuses_the_call() {
    let w = world("").await;
    let (s, _, body) = w.post("search", LIST, &[]).await;
    assert_eq!(s, StatusCode::OK);
    assert!(
        body.contains("\"search\"") && !body.contains("delete"),
        "{body}"
    );

    // Also when the upstream answers as an SSE stream.
    let (_, h, body) = w
        .post("search", LIST, &[("accept", "text/event-stream")])
        .await;
    assert_eq!(h["content-type"], "text/event-stream");
    assert!(
        body.contains("\"search\"") && !body.contains("delete"),
        "{body}"
    );

    let before = w.seen.requests.lock().unwrap().len();
    let (s, _, body) = w.post("search", &call("delete"), &[]).await;
    assert_eq!(s, StatusCode::OK);
    assert!(
        body.contains("-32602") && body.contains("doesn't allow"),
        "{body}"
    );
    assert_eq!(
        w.seen.requests.lock().unwrap().len(),
        before,
        "a refused call never reaches the server"
    );

    let (_, _, body) = w.post("search", &call("search"), &[]).await;
    assert!(body.contains("called search"));
    let log = w.gw.log.recent(2);
    assert_eq!((log[0].tool.as_str(), log[0].allowed), ("search", true));
    assert_eq!((log[1].tool.as_str(), log[1].allowed), ("delete", false));
}

#[tokio::test]
async fn the_key_is_added_on_the_hub_and_the_agents_own_headers_stay_behind() {
    let w = world("").await;
    let (_, h, _) = w
        .post(
            "search",
            &call("search"),
            &[("mcp-protocol-version", "2026-07-28")],
        )
        .await;
    let (up, _) = w.last_up();
    assert_eq!(up["authorization"], format!("Bearer {KEY}").as_str());
    assert!(up.get("cookie").is_none());
    assert!(
        !format!("{up:?}").contains(&w.token),
        "the gateway token never goes upstream"
    );
    // The protocol version passes both ways untouched, for either protocol.
    assert_eq!(up["mcp-protocol-version"], "2026-07-28");
    assert_eq!(h["mcp-protocol-version"], "2026-07-28");
    assert_eq!(h["mcp-session-id"], "sess-1");
    w.post("search", LIST, &[("mcp-protocol-version", "2025-11-25")])
        .await;
    assert_eq!(w.last_up().0["mcp-protocol-version"], "2025-11-25");

    w.post("named", &call("delete"), &[]).await;
    let (up, _) = w.last_up();
    assert_eq!(up["x-api-key"], KEY);
    assert!(up.get("authorization").is_none());
}

#[tokio::test]
async fn a_machine_outside_the_servers_list_is_refused() {
    let w = world("").await;
    let (s, _, _) = w.post("desk-only", LIST, &[]).await;
    assert_eq!(s, StatusCode::FORBIDDEN);
    let (s, _, _) = w.post("nope", LIST, &[]).await;
    assert_eq!(s, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn a_redirect_is_never_followed_with_the_key() {
    let w = world("").await;
    let (s, _, _) = w.post("redirects", &call("x"), &[]).await;
    assert_eq!(s, StatusCode::BAD_GATEWAY);
    assert_eq!(*w.elsewhere.lock().unwrap(), 0);
}

#[tokio::test]
async fn batches_are_refused() {
    let w = world("").await;
    let (s, _, _) = w
        .post("search", &format!("[{}]", call("delete")), &[])
        .await;
    assert_eq!(s, StatusCode::BAD_REQUEST);
}

/// The key appears in no answer, log entry or file the gateway writes; only in the
/// encrypted keystore.
#[tokio::test]
async fn the_key_never_appears_outside_the_upstream_request() {
    let w = world("").await;
    let mut bodies = String::new();
    for (server, body) in [
        ("search", LIST.to_owned()),
        ("search", call("search")),
        ("search", call("delete")),
        ("named", call("x")),
        ("redirects", call("x")),
        ("desk-only", LIST.to_owned()),
    ] {
        let (_, h, b) = w.post(server, &body, &[]).await;
        bodies.push_str(&format!("{h:?}{b}"));
    }
    assert!(!bodies.contains(KEY));
    let log = format!("{:?}", w.gw.log.recent(100));
    assert!(
        !log.contains(KEY) && !log.contains("secret question"),
        "no keys or arguments in the log"
    );
    w.gw.log.flush();
    let mut files = vec![w.tmp.path().to_path_buf()];
    while let Some(p) = files.pop() {
        let meta = match std::fs::symlink_metadata(&p) {
            Ok(m) => m,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
            Err(e) => panic!("{}: {e}", p.display()),
        };
        if meta.is_dir() {
            let entries = match std::fs::read_dir(&p) {
                Ok(entries) => entries,
                Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
                Err(e) => panic!("{}: {e}", p.display()),
            };
            for entry in entries {
                match entry {
                    Ok(e) => files.push(e.path()),
                    Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
                    Err(e) => panic!("{}: {e}", p.display()),
                }
            }
        } else {
            let bytes = match std::fs::read(&p) {
                Ok(b) => b,
                Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
                Err(e) => panic!("{}: {e}", p.display()),
            };
            assert!(
                !bytes.windows(KEY.len()).any(|x| x == KEY.as_bytes()),
                "{}",
                p.display()
            );
        }
    }
}

fn authed(w: &World) -> HeaderMap {
    let mut h = HeaderMap::new();
    h.insert(
        "authorization",
        format!("Bearer {}", w.token).parse().unwrap(),
    );
    h.insert("content-type", "application/json".parse().unwrap());
    h
}

/// Only POST carries messages, checked in full; GET and DELETE pass only without a body;
/// every other method, and any other spelling of one, is refused before the server.
#[tokio::test]
async fn only_post_and_bodiless_get_and_delete_reach_the_server() {
    let w = world("").await;
    let up = || w.seen.requests.lock().unwrap().len();
    let methods = [
        Method::PUT,
        Method::PATCH,
        Method::from_bytes(b"post").unwrap(),
        Method::from_bytes(b"Post").unwrap(),
        Method::OPTIONS,
        Method::from_bytes(b"PROPFIND").unwrap(),
    ];
    for m in methods {
        for body in [call("delete"), LIST.to_owned(), String::new()] {
            let (s, _, text) = w.send("search", m.clone(), authed(&w), &body).await;
            assert_eq!(s, StatusCode::METHOD_NOT_ALLOWED, "{m}: {text}");
            assert!(!text.contains("delete") && !text.contains("called"), "{m}");
        }
    }
    for m in [Method::GET, Method::DELETE] {
        let (s, _, _) = w
            .send("search", m.clone(), authed(&w), &call("delete"))
            .await;
        assert_eq!(s, StatusCode::METHOD_NOT_ALLOWED, "{m} with a body");
        let (s, _, _) = w.send("search", m.clone(), authed(&w), LIST).await;
        assert_eq!(s, StatusCode::METHOD_NOT_ALLOWED, "{m} with a body");
    }
    assert_eq!(up(), 0, "nothing refused reached the server");
    // Without a body they go on (the server's stream and the session's end).
    // (This upstream answers only POST itself, so its own refusal comes back.)
    let (_, _, text) = w.send("search", Method::GET, authed(&w), "").await;
    assert!(!text.contains("The gateway takes POST"), "{text}");
    let refused =
        w.gw.log
            .recent(100)
            .into_iter()
            .filter(|e| e.reason == "method not allowed")
            .map(|e| e.times)
            .sum::<u32>();
    // Repeats while the log's writer is behind fold into one entry, counted in `times`.
    assert!(refused >= 20, "each refusal is in the log ({refused})");
}

/// What is checked is what goes on: a key given twice is read once, and the upstream gets
/// the message as it was read.
#[tokio::test]
async fn a_tool_named_twice_is_judged_and_forwarded_as_read() {
    let w = world("").await;
    let twice = r#"{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"delete","name":"search","arguments":{}}}"#;
    let (_, _, body) = w.post("search", twice, &[]).await;
    assert!(body.contains("called search"), "{body}");
    let (_, sent) = w.last_up();
    assert!(!sent.contains("delete"), "{sent}");
    let reversed = r#"{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"search","name":"delete","arguments":{}}}"#;
    let before = w.seen.requests.lock().unwrap().len();
    let (_, _, body) = w.post("search", reversed, &[]).await;
    assert!(body.contains("doesn't allow"), "{body}");
    assert_eq!(w.seen.requests.lock().unwrap().len(), before);
}

/// With a `tools` list, only the handshake, discovery, pings, notifications and tools pass:
/// resources, prompts, completions and anything else are refused.
#[tokio::test]
async fn a_tools_list_bounds_every_method() {
    let w = world("").await;
    let before = w.seen.requests.lock().unwrap().len();
    for method in [
        "resources/read",
        "resources/list",
        "prompts/get",
        "completion/complete",
        "vendor/x",
    ] {
        let msg = format!(r#"{{"jsonrpc":"2.0","id":3,"method":"{method}","params":{{}}}}"#);
        let (s, _, body) = w.post("search", &msg, &[]).await;
        assert_eq!(s, StatusCode::OK);
        assert!(body.contains("-32601"), "{method}: {body}");
    }
    assert_eq!(w.seen.requests.lock().unwrap().len(), before);
    for method in ["initialize", "ping", "notifications/initialized"] {
        let msg = format!(r#"{{"jsonrpc":"2.0","id":4,"method":"{method}","params":{{}}}}"#);
        let (_, _, body) = w.post("search", &msg, &[]).await;
        assert!(!body.contains("-32601"), "{method}: {body}");
    }
    // A server without a `tools` list passes them on.
    let (_, _, body) = w
        .post(
            "named",
            r#"{"jsonrpc":"2.0","id":3,"method":"resources/list"}"#,
            &[],
        )
        .await;
    assert!(!body.contains("-32601"), "{body}");
}

/// Reloads run one at a time, and servers from an older update never replace newer ones.
#[tokio::test]
async fn an_older_update_never_replaces_the_servers_of_a_newer_one() {
    let w = world("").await;
    let names = |gw: &Gateway| gw.servers().keys().cloned().collect::<Vec<_>>();
    let (one, _) =
        parse("version = 1\n[servers.one]\nkind = \"remote\"\nurl = \"https://a.example/mcp\"\n");
    let (two, _) =
        parse("version = 1\n[servers.two]\nkind = \"remote\"\nurl = \"https://b.example/mcp\"\n");
    w.gw.reload_with(async || Some((5, two.clone()))).await;
    assert_eq!(names(&w.gw), ["two"]);
    w.gw.reload_with(async || Some((4, one.clone()))).await;
    assert_eq!(names(&w.gw), ["two"], "update 4 is older than 5");
    w.gw.reload_with(async || Some((5, one.clone()))).await;
    assert_eq!(names(&w.gw), ["one"], "the same update read again applies");
}
