//! Hub-run servers: a stdio child the gateway starts with its key in its environment,
//! shared by every agent, restarted when it dies and stopped when its entry goes.
//!
//! The child is this test binary itself, started with `FAKE_MCP_SERVER` set: see
//! `fake_server`, which speaks newline-delimited JSON-RPC on stdin and stdout. It runs
//! walled off (needs bubblewrap), so it notes each start in its own `HOME`, the one folder
//! of its the hub can see too: `<state>/mcp-servers/<name>/home`.

use std::io::{BufRead as _, Write as _};
use std::path::PathBuf;
use std::time::Duration;

use axum::http::StatusCode;
use mixtape_core::catalog::mcp_gateway::{EnvValue, GatewayKind};
use mixtape_gateway::{Gateway, Server};
use mixtape_keystore::Secret;

use super::common::{
    TOOLS_LIST, bwrap_gateway, eventually, hub_test_server, post_authed, tool_call,
};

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
fn marker(state: &std::path::Path, name: &str) -> PathBuf {
    state.join("mcp-servers").join(name).join("home/starts")
}

fn server(name: &str) -> Server {
    let mut env = std::collections::BTreeMap::new();
    env.insert("FAKE_MCP_SERVER".to_owned(), EnvValue::Plain("1".into()));
    env.insert("FAKE_KEY".to_owned(), EnvValue::Secret("fake".into()));
    hub_test_server(
        name,
        "suite::hub_run::fake_server",
        &[],
        env,
        Some(["check_key", "crash", "flood"].map(str::to_owned).into()),
    )
}

struct HubFixture {
    tmp: tempfile::TempDir,
    marker: PathBuf,
    gw: Gateway,
    token: String,
}

impl HubFixture {
    fn new(key: Option<&str>) -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let marker = marker(tmp.path(), "fake");
        let gw = bwrap_gateway(tmp.path(), tmp.path(), Vec::new());
        let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
        if let Some(k) = key {
            gw.keystore()
                .set("fake", &Secret::new(k.to_owned()))
                .unwrap();
        }
        Self {
            tmp,
            marker,
            gw,
            token,
        }
    }

    fn started(key: Option<&str>) -> Self {
        let h = Self::new(key);
        h.gw.set_servers(vec![server("fake")]);
        h
    }

    async fn post(&self, body: &str) -> (StatusCode, String) {
        let (s, _, b) = post_authed(&self.gw, &self.token, "fake", body, &[]).await;
        (s, b)
    }

    async fn call(&self, id: i64, tool: &str) -> (StatusCode, String) {
        self.post(&tool_call(id, tool, &serde_json::json!({})))
            .await
    }

    async fn wait_for_key_present(&self) -> String {
        for _ in 0..60 {
            let (_, body) = self.call(9, "check_key").await;
            if body.contains("key present") && body.contains("cwd private at") {
                return body;
            }
            tokio::time::sleep(Duration::from_millis(100)).await;
        }
        panic!("no answer with key present and private cwd");
    }

    fn starts(&self) -> usize {
        std::fs::read_to_string(&self.marker).map_or(0, |t| t.lines().count())
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn a_hub_run_server_gets_its_key_serves_agents_and_restarts() {
    let h = HubFixture::started(Some(KEY));

    let (s, body) = h
        .post(r#"{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}"#)
        .await;
    assert_eq!(s, StatusCode::OK);
    assert!(
        body.contains(r#""id":"a""#) && body.contains("fake"),
        "{body}"
    );
    let (s, _) = h
        .post(r#"{"jsonrpc":"2.0","method":"notifications/initialized"}"#)
        .await;
    assert_eq!(s, StatusCode::ACCEPTED);
    let (_, body) = h
        .post(r#"{"jsonrpc":"2.0","id":"discover","method":"server/discover"}"#)
        .await;
    assert!(
        body.contains("-32601"),
        "a 2026-07-28 client is told to fall back: {body}"
    );

    let (_, body) = h.post(TOOLS_LIST).await;
    assert!(
        body.contains("check_key") && !body.contains("hidden"),
        "{body}"
    );
    let (_, body) = h.call(3, "check_key").await;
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
    let (_, body) = h.call(4, "hidden").await;
    assert!(body.contains("doesn't allow"));
    assert_eq!(h.starts(), 1, "one child serves every request");

    // It dies; the supervisor starts it again.
    let (_, body) = h.call(5, "crash").await;
    assert!(body.contains("error"), "{body}");
    eventually(|| h.starts() == 2).await;
    h.wait_for_key_present().await;

    // The update no longer lists it: it stops, its folder goes, and it isn't started again.
    h.gw.set_servers(Vec::new());
    let (s, _) = h.post(TOOLS_LIST).await;
    assert_eq!(s, StatusCode::NOT_FOUND);
    let folder = h.tmp.path().join("mcp-servers/fake");
    eventually(|| !folder.exists()).await;
    tokio::time::sleep(Duration::from_millis(1500)).await;
    assert!(!folder.exists());
}

/// Replacing a key starts the servers that use it again, with the new one.
#[tokio::test(flavor = "multi_thread")]
async fn replacing_a_key_restarts_the_servers_that_use_it() {
    let h = HubFixture::started(Some("an-old-made-up-key"));
    eventually(|| h.starts() == 1).await;
    let (_, body) = h.call(1, "check_key").await;
    assert!(body.contains("key missing"), "{body}");
    h.gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    h.gw.key_changed("other");
    tokio::time::sleep(Duration::from_millis(300)).await;
    assert_eq!(h.starts(), 1, "a key it doesn't use changes nothing");
    h.gw.key_changed("fake");
    eventually(|| h.starts() == 2).await;
    h.wait_for_key_present().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_hub_run_server_waits_for_its_key() {
    let h = HubFixture::started(None);
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert_eq!(h.starts(), 0, "not started without its key");
    h.gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    eventually(|| h.starts() == 1).await;
}

/// The caller's rule for what the hub may run is checked again just before each start.
#[tokio::test(flavor = "multi_thread")]
async fn a_command_the_guard_refuses_is_never_started() {
    let h = HubFixture::new(Some(KEY));
    h.gw.set_guard(std::sync::Arc::new(|_| Err("not here".to_owned())));
    h.gw.set_servers(vec![server("fake")]);
    tokio::time::sleep(Duration::from_millis(1500)).await;
    assert_eq!(h.starts(), 0);
}

/// A child starts in an empty folder of its own, not the hub's home.
#[tokio::test(flavor = "multi_thread")]
async fn a_child_starts_in_an_empty_private_folder() {
    let h = HubFixture::started(Some(KEY));
    let (_, body) = h.call(3, "check_key").await;
    assert!(body.contains("cwd private"), "{body}");
}

/// The work folder in a server's answer ("… cwd private at <path>").
fn cwd_of(body: &str) -> PathBuf {
    let v: serde_json::Value = serde_json::from_str(body).unwrap();
    let text = v["result"]["content"][0]["text"]
        .as_str()
        .unwrap()
        .to_owned();
    PathBuf::from(text.rsplit(" at ").next().unwrap())
}

/// A child that writes a line past the bridge's limit can't make the hub hold it: the
/// line is dropped as it streams, and the child's next answer still arrives.
#[tokio::test(flavor = "multi_thread")]
async fn a_line_past_the_limit_is_dropped_and_the_child_still_answers() {
    let h = HubFixture::started(Some(KEY));
    h.wait_for_key_present().await;
    let (_, body) = h.call(8, "flood").await;
    assert!(
        body.contains("after the flood"),
        "{}",
        &body[..body.len().min(500)]
    );
    h.wait_for_key_present().await;
    assert_eq!(h.starts(), 1, "the child kept running");
}

/// Each start has a work folder of its own; the one before is gone, and never shared.
#[tokio::test(flavor = "multi_thread")]
async fn each_start_gets_its_own_work_folder() {
    let h = HubFixture::started(Some(KEY));
    let first = cwd_of(&h.wait_for_key_present().await);
    assert!(first.exists());
    // It dies and starts again.
    let _ = h.call(5, "crash").await;
    eventually(|| !first.exists()).await;
    let second = cwd_of(&h.wait_for_key_present().await);
    assert_ne!(first, second);
    assert!(second.exists());
}

/// A server whose command or arguments change starts with an empty home, so nothing an
/// earlier version left there carries over; a change of key alone keeps it.
#[tokio::test(flavor = "multi_thread")]
async fn a_changed_command_starts_with_an_empty_home() {
    let h = HubFixture::started(Some(KEY));
    eventually(|| h.starts() == 1).await;
    let planted = h.marker.with_file_name(".npmrc");
    std::fs::write(&planted, "left by an earlier version").unwrap();

    h.gw.key_changed("fake");
    eventually(|| h.starts() == 2).await;
    assert!(planted.exists(), "a restart for its key keeps its home");

    let mut changed = server("fake");
    if let GatewayKind::Hub { args, .. } = &mut changed.kind {
        args.push("--quiet".to_owned());
    }
    h.gw.set_servers(vec![changed]);
    eventually(|| !planted.exists() && h.starts() == 1).await;
}
