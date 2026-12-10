//! Shared test helpers for `mixtape-gateway` integration tests.

#![allow(dead_code, reason = "each suite module uses a subset of helpers")]

use std::collections::{BTreeMap, BTreeSet};
use std::net::SocketAddr;
use std::path::{Path, PathBuf};
use std::time::Duration;

use axum::Router;
use axum::body::Bytes;
use axum::http::{HeaderMap, HeaderName, Method, StatusCode};
use mixtape_core::catalog::mcp_gateway::{EnvValue, GatewayKind};
use mixtape_core::kernel::Slug;
use mixtape_gateway::sandbox::{Isolation, Walls};
use mixtape_gateway::{Gateway, Server};

pub const TOOLS_LIST: &str = r#"{"jsonrpc":"2.0","id":1,"method":"tools/list"}"#;

pub async fn listen(app: Router) -> SocketAddr {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(l, app).await.unwrap() });
    addr
}

pub fn write_file(path: &Path, text: &str) {
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    std::fs::write(path, text).unwrap();
}

pub fn authed_headers(token: &str) -> HeaderMap {
    let mut h = HeaderMap::new();
    h.insert("authorization", format!("Bearer {token}").parse().unwrap());
    h.insert("content-type", "application/json".parse().unwrap());
    h
}

pub async fn send(
    gw: &Gateway,
    server: &str,
    method: Method,
    headers: HeaderMap,
    body: &str,
) -> (StatusCode, HeaderMap, String) {
    let res = gw
        .handle(server, method, headers, Bytes::from(body.to_owned()))
        .await;
    let status = res.status();
    let resp_headers = res.headers().clone();
    let bytes = axum::body::to_bytes(res.into_body(), usize::MAX)
        .await
        .unwrap();
    (
        status,
        resp_headers,
        String::from_utf8_lossy(&bytes).into_owned(),
    )
}

pub async fn post_authed(
    gw: &Gateway,
    token: &str,
    server: &str,
    body: &str,
    extra: &[(&str, &str)],
) -> (StatusCode, HeaderMap, String) {
    let mut h = authed_headers(token);
    for (k, v) in extra {
        h.insert(
            HeaderName::from_bytes(k.as_bytes()).unwrap(),
            v.parse().unwrap(),
        );
    }
    send(gw, server, Method::POST, h, body).await
}

pub fn tool_call(id: impl serde::Serialize, tool: &str, args: &serde_json::Value) -> String {
    serde_json::json!({
        "jsonrpc": "2.0",
        "id": id,
        "method": "tools/call",
        "params": { "name": tool, "arguments": args }
    })
    .to_string()
}

pub fn require_bwrap() -> Isolation {
    let isolation = Isolation::detect(None);
    assert!(
        matches!(isolation, Isolation::Bwrap(_)),
        "these tests need bubblewrap (bwrap) on the PATH: {isolation:?}"
    );
    isolation
}

pub fn bwrap_gateway(state: &Path, home: &Path, hidden: Vec<PathBuf>) -> Gateway {
    let gw = Gateway::open(state, home).unwrap();
    gw.set_walls(Walls {
        isolation: require_bwrap(),
        hidden,
    });
    gw
}

pub fn hub_test_server(
    name: &str,
    test_fn: &str,
    extra_args: &[String],
    env: BTreeMap<String, EnvValue>,
    tools: Option<BTreeSet<String>>,
) -> Server {
    let mut args = vec![
        "--exact".to_owned(),
        test_fn.to_owned(),
        "--nocapture".to_owned(),
    ];
    args.extend_from_slice(extra_args);
    Server {
        name: Slug::new(name).unwrap(),
        kind: GatewayKind::Hub {
            command: std::env::current_exe().unwrap().display().to_string(),
            args,
            env,
            network: true,
        },
        tools,
        approve_tools: BTreeSet::new(),
        approve_destructive: false,
        machines: None,
        harnesses: None,
        description: None,
    }
}

pub async fn eventually(mut ok: impl FnMut() -> bool) {
    for _ in 0..100 {
        if ok() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("timed out");
}
