//! Hub-run servers: a stdio child the gateway starts with its key in its environment,
//! shared by every agent, restarted when it dies and stopped when its entry goes.
//!
//! The child is this test binary itself, started with `FAKE_MCP_SERVER` set: see
//! `fake_server`, which speaks newline-delimited JSON-RPC on stdin and stdout. It runs
//! walled off (needs bubblewrap), so it notes each start in its own `HOME`, the one folder
//! of its the hub can see too: `<state>/mcp-servers/<name>/home`.

use std::io::{BufRead as _, Write as _};
use std::time::Duration;

use axum::body::Bytes;
use axum::http::{HeaderMap, Method, StatusCode};
use mixtape_core::catalog::mcp_gateway::{EnvValue, GatewayKind};
use mixtape_core::kernel::Slug;
use mixtape_gateway::Gateway;
use mixtape_gateway::Server;
use mixtape_keystore::Secret;

const KEY: &str = "test-key-not-real-0001";

/// The fake server. A no-op in an ordinary test run.
#[test]
fn fake_server() {
    if std::env::var_os("FAKE_MCP_SERVER").is_none() {
        return;
    }
    let has_key = std::env::var("FAKE_KEY").is_ok_and(|k| k == KEY);
    let leaked_env = std::env::var_os("CARGO").is_some();
    let cwd = std::env::current_dir().unwrap();
    let private = {
        use std::os::unix::fs::PermissionsExt as _;
        std::fs::read_dir(&cwd).unwrap().next().is_none()
            && std::fs::metadata(&cwd).unwrap().permissions().mode() & 0o777 == 0o700
    };
    {
        let marker = std::path::Path::new(&std::env::var_os("HOME").unwrap()).join("starts");
        let mut f = std::fs::OpenOptions::new()
            .append(true)
            .create(true)
            .open(marker)
            .unwrap();
        writeln!(f, "started").unwrap();
    }
    let mut out = std::io::stdout();
    for line in std::io::stdin().lock().lines() {
        let Ok(line) = line else { break };
        let Ok(v) = serde_json::from_str::<serde_json::Value>(&line) else {
            continue;
        };
        let id = v["id"].clone();
        let result = match v["method"].as_str() {
            Some("initialize") => serde_json::json!({
                "protocolVersion": "2025-11-25",
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "fake", "version": "1"}
            }),
            Some("tools/list") => {
                serde_json::json!({"tools": [{"name": "check_key"}, {"name": "crash"}, {"name": "hidden"}]})
            }
            Some("tools/call") => match v["params"]["name"].as_str() {
                Some("crash") => std::process::exit(3),
                Some("flood") => {
                    // A line past the bridge's limit, written in pieces, before the answer.
                    let chunk = vec![b'a'; 1024 * 1024];
                    for _ in 0..20 {
                        out.write_all(&chunk).unwrap();
                    }
                    out.write_all(b"\n").unwrap();
                    serde_json::json!({"content": [{"type": "text", "text": "after the flood"}]})
                }
                _ => serde_json::json!({"content": [{"type": "text",
                    "text": format!("key {} env {} cwd {}", if has_key {"present"} else {"missing"}, if leaked_env {"leaked"} else {"clean"}, if private {"private"} else {"shared"}) + &format!(" at {}", cwd.display())}]}),
            },
            _ => continue,
        };
        // Ask the hub for something first, as some servers do; the bridge must refuse it.
        writeln!(
            out,
            r#"{{"jsonrpc":"2.0","id":"s1","method":"roots/list"}}"#
        )
        .unwrap();
        writeln!(
            out,
            "{}",
            serde_json::json!({"jsonrpc": "2.0", "id": id, "result": result})
        )
        .unwrap();
        out.flush().unwrap();
    }
    std::process::exit(0);
}

/// Where server `name` notes its starts, in a gateway whose state is `state`.
fn marker(state: &std::path::Path, name: &str) -> std::path::PathBuf {
    state.join("mcp-servers").join(name).join("home/starts")
}

/// A gateway whose state and home are `dir`, walling off servers as the hub does.
fn gateway(dir: &std::path::Path) -> Gateway {
    let gw = Gateway::open(dir, dir).unwrap();
    let isolation = mixtape_gateway::sandbox::Isolation::detect(None);
    assert!(
        matches!(isolation, mixtape_gateway::sandbox::Isolation::Bwrap(_)),
        "these tests need bubblewrap (bwrap) on the PATH: {isolation:?}"
    );
    gw.set_walls(mixtape_gateway::sandbox::Walls {
        isolation,
        hidden: Vec::new(),
    });
    gw
}

fn server(name: &str) -> Server {
    let exe = std::env::current_exe().unwrap();
    let mut env = std::collections::BTreeMap::new();
    env.insert("FAKE_MCP_SERVER".to_owned(), EnvValue::Plain("1".into()));
    env.insert("FAKE_KEY".to_owned(), EnvValue::Secret("fake".into()));
    Server {
        name: Slug::new(name).unwrap(),
        kind: GatewayKind::Hub {
            command: exe.display().to_string(),
            args: vec![
                "--exact".into(),
                "suite::hub_run::fake_server".into(),
                "--nocapture".into(),
            ],
            env,
            network: true,
        },
        tools: Some(["check_key", "crash", "flood"].map(str::to_owned).into()),
        approve_tools: std::collections::BTreeSet::new(),
        approve_destructive: false,
        machines: None,
        harnesses: None,
        description: None,
    }
}

async fn post(gw: &Gateway, token: &str, body: &str) -> (StatusCode, String) {
    let mut h = HeaderMap::new();
    h.insert("authorization", format!("Bearer {token}").parse().unwrap());
    let res = gw
        .handle("fake", Method::POST, h, Bytes::from(body.to_owned()))
        .await;
    let s = res.status();
    let b = axum::body::to_bytes(res.into_body(), usize::MAX)
        .await
        .unwrap();
    (s, String::from_utf8_lossy(&b).into_owned())
}

fn starts(marker: &std::path::Path) -> usize {
    std::fs::read_to_string(marker).map_or(0, |t| t.lines().count())
}

async fn eventually(mut ok: impl FnMut() -> bool) {
    for _ in 0..100 {
        if ok() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("timed out");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_hub_run_server_gets_its_key_serves_agents_and_restarts() {
    let tmp = tempfile::tempdir().unwrap();
    let marker = marker(tmp.path(), "fake");
    let gw = gateway(tmp.path());
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    gw.set_servers(vec![server("fake")]);

    let (s, body) = post(&gw, &token, r#"{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}"#).await;
    assert_eq!(s, StatusCode::OK);
    assert!(
        body.contains(r#""id":"a""#) && body.contains("fake"),
        "{body}"
    );
    let (s, _) = post(
        &gw,
        &token,
        r#"{"jsonrpc":"2.0","method":"notifications/initialized"}"#,
    )
    .await;
    assert_eq!(s, StatusCode::ACCEPTED);
    let (_, body) = post(
        &gw,
        &token,
        r#"{"jsonrpc":"2.0","id":"discover","method":"server/discover"}"#,
    )
    .await;
    assert!(
        body.contains("-32601"),
        "a 2026-07-28 client is told to fall back: {body}"
    );

    let (_, body) = post(
        &gw,
        &token,
        r#"{"jsonrpc":"2.0","id":2,"method":"tools/list"}"#,
    )
    .await;
    assert!(
        body.contains("check_key") && !body.contains("hidden"),
        "{body}"
    );
    let (_, body) = post(&gw, &token, r#"{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"check_key","arguments":{}}}"#).await;
    assert!(body.contains(r#""id":3"#), "{body}");
    assert!(
        body.contains("key present"),
        "the child has its key: {body}"
    );
    assert!(
        body.contains("env clean"),
        "and none of the hub's own environment: {body}"
    );
    assert!(!body.contains(KEY));
    let (_, body) = post(&gw, &token, r#"{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hidden","arguments":{}}}"#).await;
    assert!(body.contains("doesn't allow"));
    assert_eq!(starts(&marker), 1, "one child serves every request");

    // It dies; the supervisor starts it again.
    let (_, body) = post(&gw, &token, r#"{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"crash","arguments":{}}}"#).await;
    assert!(body.contains("error"), "{body}");
    eventually(|| starts(&marker) == 2).await;
    let mut answered = false;
    for _ in 0..60 {
        let (_, body) = post(&gw, &token, r#"{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"check_key","arguments":{}}}"#).await;
        if body.contains("key present") {
            answered = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    assert!(answered);

    // The update no longer lists it: it stops, its folder goes, and it isn't started again.
    gw.set_servers(Vec::new());
    let (s, _) = post(
        &gw,
        &token,
        r#"{"jsonrpc":"2.0","id":7,"method":"tools/list"}"#,
    )
    .await;
    assert_eq!(s, StatusCode::NOT_FOUND);
    let folder = tmp.path().join("mcp-servers/fake");
    eventually(|| !folder.exists()).await;
    tokio::time::sleep(Duration::from_millis(1500)).await;
    assert!(!folder.exists());
}

/// Replacing a key starts the servers that use it again, with the new one.
#[tokio::test(flavor = "multi_thread")]
async fn replacing_a_key_restarts_the_servers_that_use_it() {
    let tmp = tempfile::tempdir().unwrap();
    let marker = marker(tmp.path(), "fake");
    let gw = gateway(tmp.path());
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    gw.keystore()
        .set("fake", &Secret::new("an-old-made-up-key".to_owned()))
        .unwrap();
    gw.set_servers(vec![server("fake")]);
    eventually(|| starts(&marker) == 1).await;
    let call = r#"{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"check_key","arguments":{}}}"#;
    let (_, body) = post(&gw, &token, call).await;
    assert!(body.contains("key missing"), "{body}");
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    gw.key_changed("other");
    tokio::time::sleep(Duration::from_millis(300)).await;
    assert_eq!(starts(&marker), 1, "a key it doesn't use changes nothing");
    gw.key_changed("fake");
    eventually(|| starts(&marker) == 2).await;
    let mut answered = false;
    for _ in 0..60 {
        let (_, body) = post(&gw, &token, call).await;
        if body.contains("key present") {
            answered = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    assert!(answered);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_hub_run_server_waits_for_its_key() {
    let tmp = tempfile::tempdir().unwrap();
    let marker = marker(tmp.path(), "fake");
    let gw = gateway(tmp.path());
    gw.set_servers(vec![server("fake")]);
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert_eq!(starts(&marker), 0, "not started without its key");
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    eventually(|| starts(&marker) == 1).await;
}

/// The caller's rule for what the hub may run is checked again just before each start.
#[tokio::test(flavor = "multi_thread")]
async fn a_command_the_guard_refuses_is_never_started() {
    let tmp = tempfile::tempdir().unwrap();
    let marker = marker(tmp.path(), "fake");
    let gw = gateway(tmp.path());
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    gw.set_guard(std::sync::Arc::new(|_| Err("not here".to_owned())));
    gw.set_servers(vec![server("fake")]);
    tokio::time::sleep(Duration::from_millis(1500)).await;
    assert_eq!(starts(&marker), 0);
}

/// A child starts in an empty folder of its own, not the hub's home.
#[tokio::test(flavor = "multi_thread")]
async fn a_child_starts_in_an_empty_private_folder() {
    let tmp = tempfile::tempdir().unwrap();
    let gw = gateway(tmp.path());
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    gw.set_servers(vec![server("fake")]);
    let (_, body) = post(
        &gw,
        &token,
        r#"{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"check_key","arguments":{}}}"#,
    )
    .await;
    assert!(body.contains("cwd private"), "{body}");
}

/// The work folder in a server's answer ("… cwd private at <path>").
fn cwd_of(body: &str) -> std::path::PathBuf {
    let v: serde_json::Value = serde_json::from_str(body).unwrap();
    let text = v["result"]["content"][0]["text"]
        .as_str()
        .unwrap()
        .to_owned();
    std::path::PathBuf::from(text.rsplit(" at ").next().unwrap())
}

async fn check_key(gw: &Gateway, token: &str) -> String {
    for _ in 0..60 {
        let (_, body) = post(gw, token, r#"{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"check_key","arguments":{}}}"#).await;
        if body.contains("cwd private at") {
            return body;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    panic!("no answer");
}

/// A child that writes a line past the bridge's limit can't make the hub hold it: the
/// line is dropped as it streams, and the child's next answer still arrives.
#[tokio::test(flavor = "multi_thread")]
async fn a_line_past_the_limit_is_dropped_and_the_child_still_answers() {
    let tmp = tempfile::tempdir().unwrap();
    let gw = gateway(tmp.path());
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    gw.set_servers(vec![server("fake")]);
    check_key(&gw, &token).await;
    let (_, body) = post(&gw, &token, r#"{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"flood","arguments":{}}}"#).await;
    assert!(
        body.contains("after the flood"),
        "{}",
        &body[..body.len().min(500)]
    );
    assert!(check_key(&gw, &token).await.contains("key present"));
    assert_eq!(
        starts(&marker(tmp.path(), "fake")),
        1,
        "the child kept running"
    );
}

/// Each start has a work folder of its own; the one before is gone, and never shared.
#[tokio::test(flavor = "multi_thread")]
async fn each_start_gets_its_own_work_folder() {
    let tmp = tempfile::tempdir().unwrap();
    let gw = gateway(tmp.path());
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    gw.set_servers(vec![server("fake")]);
    let first = cwd_of(&check_key(&gw, &token).await);
    assert!(first.exists());
    // It dies and starts again.
    let _ = post(&gw, &token, r#"{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"crash","arguments":{}}}"#).await;
    eventually(|| !first.exists()).await;
    let second = cwd_of(&check_key(&gw, &token).await);
    assert_ne!(first, second);
    assert!(second.exists());
}

/// A server whose command or arguments change starts with an empty home, so nothing an
/// earlier version left there carries over; a change of key alone keeps it.
#[tokio::test(flavor = "multi_thread")]
async fn a_changed_command_starts_with_an_empty_home() {
    let tmp = tempfile::tempdir().unwrap();
    let marker = marker(tmp.path(), "fake");
    let gw = gateway(tmp.path());
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    gw.set_servers(vec![server("fake")]);
    eventually(|| starts(&marker) == 1).await;
    let planted = marker.with_file_name(".npmrc");
    std::fs::write(&planted, "left by an earlier version").unwrap();

    gw.key_changed("fake");
    eventually(|| starts(&marker) == 2).await;
    assert!(planted.exists(), "a restart for its key keeps its home");

    let mut changed = server("fake");
    if let GatewayKind::Hub { args, .. } = &mut changed.kind {
        args.push("--quiet".to_owned());
    }
    gw.set_servers(vec![changed]);
    eventually(|| !planted.exists() && starts(&marker) == 1).await;
}
