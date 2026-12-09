//! Hub-run servers run walled off (decision "Hub-run servers run walled off"): a real
//! child in a real bubblewrap sandbox tries to read what it mustn't, and a daemon it starts
//! must die with it. Needs bubblewrap (`bwrap`) on the PATH; CI installs it.
//!
//! The child is this test binary itself, started with `WALLED_SERVER` set: see
//! `walled_server`, which speaks newline-delimited JSON-RPC on stdin and stdout.

use std::collections::BTreeMap;
use std::io::{BufRead as _, Read as _, Write as _};
use std::net::TcpListener;
use std::path::{Path, PathBuf};
use std::time::Duration;

use axum::body::Bytes;
use axum::http::{HeaderMap, Method};
use mixtape_core::catalog::mcp_gateway::{EnvValue, GatewayKind};
use mixtape_core::kernel::Slug;
use mixtape_gateway::sandbox::{Isolation, Walls};
use mixtape_gateway::{Gateway, Server};
use mixtape_keystore::Secret;

const KEY: &str = "test-key-not-real-walls-0001";

/// The fake server, and the daemon it can start. A no-op in an ordinary test run.
#[test]
fn walled_server() {
    if std::env::var_os("WALLED_SERVER").is_none() {
        return;
    }
    match std::env::var("WALLED_ROLE").as_deref() {
        // Starts the daemon in its own process group and leaves at once, so the daemon
        // is nobody's child: it has daemonized.
        Ok("fork") => {
            use std::os::unix::process::CommandExt as _;
            std::process::Command::new(std::env::current_exe().unwrap())
                .args(["--exact", "suite::sandbox::walled_server", "--nocapture"])
                .env("WALLED_ROLE", "hold")
                .stdin(std::process::Stdio::null())
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .process_group(0)
                .spawn()
                .unwrap();
            std::process::exit(0);
        }
        // The daemon: holds a connection open for as long as it lives.
        Ok("hold") => {
            let port = std::env::var("HOLD_PORT").unwrap();
            let mut c = std::net::TcpStream::connect(format!("127.0.0.1:{port}")).unwrap();
            c.write_all(b"held\n").unwrap();
            loop {
                std::thread::sleep(Duration::from_secs(1));
            }
        }
        _ => {}
    }
    let mut out = std::io::stdout();
    for line in std::io::stdin().lock().lines() {
        let Ok(line) = line else { break };
        let Ok(v) = serde_json::from_str::<serde_json::Value>(&line) else {
            continue;
        };
        let result = match v["method"].as_str() {
            Some("initialize") => serde_json::json!({
                "protocolVersion": "2025-11-25",
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "walled", "version": "1"}
            }),
            Some("tools/call") => {
                let text = match v["params"]["name"].as_str() {
                    Some("daemon") => {
                        let status = std::process::Command::new(std::env::current_exe().unwrap())
                            .args(["--exact", "suite::sandbox::walled_server", "--nocapture"])
                            .env("WALLED_ROLE", "fork")
                            .stdin(std::process::Stdio::null())
                            .stdout(std::process::Stdio::null())
                            .stderr(std::process::Stdio::null())
                            .status()
                            .unwrap();
                        format!("forked {status}")
                    }
                    _ => probe().to_string(),
                };
                serde_json::json!({"content": [{"type": "text", "text": text}]})
            }
            _ => continue,
        };
        writeln!(
            out,
            "{}",
            serde_json::json!({"jsonrpc": "2.0", "id": v["id"], "result": result})
        )
        .unwrap();
        out.flush().unwrap();
    }
    std::process::exit(0);
}

/// What the server can see and do from inside, as JSON.
fn probe() -> serde_json::Value {
    let tag = std::env::var("TAG").unwrap();
    let cwd = std::env::current_dir().unwrap();
    let cwd_was_empty = std::fs::read_dir(&cwd).unwrap().next().is_none();
    std::fs::write(cwd.join("mine"), "x").unwrap();
    std::fs::write(format!("/tmp/{tag}"), "x").unwrap();
    let tmp: Vec<String> = std::fs::read_dir("/tmp")
        .unwrap()
        .flatten()
        .map(|e| e.file_name().to_string_lossy().into_owned())
        .collect();
    let seen: BTreeMap<String, bool> = std::env::var("PROBE")
        .unwrap_or_default()
        .lines()
        .map(|p| (p.to_owned(), std::fs::symlink_metadata(p).is_ok()))
        .collect();
    let status = std::fs::read_to_string("/proc/self/status").unwrap();
    let field = |name: &str| {
        status
            .lines()
            .find_map(|l| l.strip_prefix(name))
            .map_or_else(String::new, |v| v.trim().to_owned())
    };
    let net = std::env::var("NET_PORT").is_ok_and(|port| {
        std::net::TcpStream::connect(format!("127.0.0.1:{port}"))
            .and_then(|mut c| c.write_all(b"hello\n"))
            .is_ok()
    });
    let listed: BTreeMap<String, Vec<String>> = std::env::var("LIST")
        .unwrap_or_default()
        .lines()
        .map(|d| {
            let mut names: Vec<String> = std::fs::read_dir(d).map_or_else(
                |_| Vec::new(),
                |r| {
                    r.flatten()
                        .map(|e| e.file_name().to_string_lossy().into_owned())
                        .collect()
                },
            );
            names.sort();
            (d.to_owned(), names)
        })
        .collect();
    serde_json::json!({
        "key": std::env::var("FAKE_KEY").is_ok_and(|k| k == KEY),
        "env": std::env::vars().map(|(k, _)| k).collect::<Vec<_>>(),
        "seen": seen,
        "cwd": cwd,
        "cwd_was_empty": cwd_was_empty,
        "tmp": tmp,
        "no_new_privs": field("NoNewPrivs:"),
        "caps": field("CapEff:"),
        "pid": std::process::id(),
        "net": net,
        "home": std::env::var("HOME").unwrap(),
        "path": std::env::var("PATH").unwrap_or_default(),
        "path_all_visible": std::env::var("PATH").unwrap_or_default().split(':').all(|d| Path::new(d).is_dir()),
        "listed": listed,
    })
}

struct World {
    _tmp: tempfile::TempDir,
    root: PathBuf,
    home: PathBuf,
    state: PathBuf,
    secrets: Vec<PathBuf>,
    tools: PathBuf,
}

fn write(p: &Path, text: &str) {
    std::fs::create_dir_all(p.parent().unwrap()).unwrap();
    std::fs::write(p, text).unwrap();
}

/// A hub's files laid out the way a real one has them, every one made up.
fn world() -> World {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().to_path_buf();
    let home = root.join("home");
    let state = root.join("state");
    let config = root.join("config/mixtape/hub.toml");
    write(&config, "allowed_logins = [\"me@example\"]\n");
    write(&home.join(".ssh/id_test"), "made-up ssh key\n");
    write(&home.join("Knowledge/memory/note.md"), "a note\n");
    write(&home.join("Skills/s/SKILL.md"), "a skill\n");
    write(&home.join("Projects/app/AGENTS.md"), "a project\n");
    // Two folders its arguments name: one it may read, and one holding a hidden folder,
    // which it isn't shown at all.
    let tools = root.join("shared/tools");
    write(&tools.join("readme"), "fine to read\n");
    write(
        &root.join("shared/holder/readme"),
        "in a folder holding a hidden one\n",
    );
    write(&root.join("shared/holder/private/secret"), "never read\n");
    let secrets = vec![
        state.join("keystore/identity.txt"),
        state.join("keystore"),
        config.clone(),
        config.parent().unwrap().to_path_buf(),
        home.join(".ssh/id_test"),
        home.join("Knowledge/memory/note.md"),
        home.join("Skills/s/SKILL.md"),
        home.join("Projects/app/AGENTS.md"),
        root.join("shared/holder/private/secret"),
        root.join("shared/holder/readme"),
    ];
    World {
        _tmp: tmp,
        root,
        home,
        state,
        secrets,
        tools,
    }
}

fn walls(w: &World) -> Walls {
    let isolation = Isolation::detect(None);
    assert!(
        matches!(isolation, Isolation::Bwrap(_)),
        "these tests need bubblewrap (bwrap) in /usr/bin or /bin, working: {isolation:?}"
    );
    Walls {
        isolation,
        hidden: vec![
            w.root.join("config/mixtape"),
            w.root.join("config/mixtape/hub.toml"),
            w.home.join("Knowledge"),
            w.home.join("Skills"),
            w.home.join("Projects"),
            w.root.join("shared/holder/private"),
        ],
    }
}

fn server(name: &str, env: &[(&str, EnvValue)], args: &[String]) -> Server {
    let mut all: BTreeMap<String, EnvValue> = env
        .iter()
        .map(|(k, v)| ((*k).to_owned(), v.clone()))
        .collect();
    all.insert("WALLED_SERVER".into(), EnvValue::Plain("1".into()));
    all.insert(
        "TAG".into(),
        EnvValue::Plain(format!("mixtape-walled-{name}-{}", std::process::id())),
    );
    let mut a = vec![
        "--exact".to_owned(),
        "suite::sandbox::walled_server".to_owned(),
        "--nocapture".to_owned(),
    ];
    a.extend_from_slice(args);
    Server {
        name: Slug::new(name).unwrap(),
        kind: GatewayKind::Hub {
            command: std::env::current_exe().unwrap().display().to_string(),
            args: a,
            env: all,
            network: true,
        },
        tools: None,
        approve_tools: std::collections::BTreeSet::new(),
        approve_destructive: false,
        machines: None,
        harnesses: None,
        description: None,
    }
}

/// One tool call through the gateway; the text the tool answered.
async fn call(gw: &Gateway, token: &str, server: &str, tool: &str) -> String {
    let mut h = HeaderMap::new();
    h.insert("authorization", format!("Bearer {token}").parse().unwrap());
    let body = serde_json::json!({"jsonrpc": "2.0", "id": 1, "method": "tools/call",
        "params": {"name": tool, "arguments": {}}});
    for _ in 0..100 {
        let res = gw
            .handle(
                server,
                Method::POST,
                h.clone(),
                Bytes::from(body.to_string()),
            )
            .await;
        let b = axum::body::to_bytes(res.into_body(), usize::MAX)
            .await
            .unwrap();
        let v: serde_json::Value = serde_json::from_slice(&b).unwrap_or_default();
        if let Some(text) = v["result"]["content"][0]["text"].as_str() {
            return text.to_owned();
        }
        if let Some(m) = v["error"]["message"].as_str()
            && m.contains("isolate")
        {
            return m.to_owned();
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    panic!("{server} never answered");
}

fn listener() -> (TcpListener, u16) {
    let l = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = l.local_addr().unwrap().port();
    (l, port)
}

#[tokio::test(flavor = "multi_thread")]
#[allow(clippy::too_many_lines)] // one walled-off world, probed from inside and outside
async fn a_hub_run_server_sees_only_what_it_needs_and_its_daemon_dies_with_it() {
    let w = world();
    let gw = Gateway::open(&w.state, &w.home).unwrap();
    gw.set_walls(walls(&w));
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    let (net, net_port) = listener();
    let (hold, hold_port) = listener();

    // The hub user's real ~/.ssh, if it has one, is out of sight too.
    let mut probes: Vec<PathBuf> = w.secrets.clone();
    if let Some(real) = std::env::var_os("HOME").map(PathBuf::from)
        && real.join(".ssh").exists()
    {
        probes.push(real.join(".ssh"));
    }
    // One's own folder (its home and work folders), as two would look for it.
    let other_folder = w.state.join("mcp-servers/one");
    probes.push(other_folder.clone());
    probes.push(w.tools.join("readme"));
    let probe_list = probes
        .iter()
        .map(|p| p.display().to_string())
        .collect::<Vec<_>>()
        .join("\n");
    let tools_arg = vec![
        w.tools.display().to_string(),
        w.root.join("shared/holder").display().to_string(),
    ];
    let common = |key: bool| {
        let mut env = vec![
            ("PROBE", EnvValue::Plain(probe_list.clone())),
            ("NET_PORT", EnvValue::Plain(net_port.to_string())),
            ("HOLD_PORT", EnvValue::Plain(hold_port.to_string())),
            (
                "LIST",
                EnvValue::Plain(format!(
                    "{}\n{}",
                    w.state.display(),
                    w.state.join("mcp-servers").display()
                )),
            ),
        ];
        if key {
            env.push(("FAKE_KEY", EnvValue::Secret("fake".into())));
        }
        env
    };
    gw.set_servers(vec![
        server("one", &common(true), &tools_arg),
        server("two", &common(false), &tools_arg),
    ]);

    let one: serde_json::Value =
        serde_json::from_str(&call(&gw, &token, "one", "probe").await).unwrap();
    assert_eq!(
        one["key"], true,
        "it has its own key, from its environment: {one}"
    );
    for p in &w.secrets {
        assert_eq!(
            one["seen"][p.display().to_string()],
            false,
            "{} is out of sight: {one}",
            p.display()
        );
    }
    if let Some(real) = std::env::var_os("HOME").map(PathBuf::from)
        && real.join(".ssh").exists()
    {
        assert_eq!(
            one["seen"][real.join(".ssh").display().to_string()],
            false,
            "the real ~/.ssh: {one}"
        );
    }
    assert_eq!(
        one["seen"][w.tools.join("readme").display().to_string()],
        true,
        "what its arguments name, it reads: {one}"
    );
    let mut env: Vec<String> = serde_json::from_value(one["env"].clone()).unwrap();
    env.sort();
    assert_eq!(
        env,
        [
            "FAKE_KEY",
            "HOLD_PORT",
            "HOME",
            "LIST",
            "NET_PORT",
            "PATH",
            "PROBE",
            "PWD",
            "TAG",
            "WALLED_SERVER"
        ],
        "only what it was given, nothing of the hub's: {one}"
    );
    assert_eq!(
        one["listed"][w.state.display().to_string()],
        serde_json::json!(["mcp-servers"]),
        "of the hub's state folder it sees only the way to its own folder: {one}"
    );
    assert_eq!(
        one["listed"][w.state.join("mcp-servers").display().to_string()],
        serde_json::json!(["one"]),
        "and not another server's: {one}"
    );
    assert_eq!(
        one["path_all_visible"], true,
        "its PATH holds only folders it can see, not the hub's whole PATH: {one}"
    );
    assert_eq!(one["cwd_was_empty"], true);
    assert!(
        one["cwd"]
            .as_str()
            .unwrap()
            .starts_with(&w.state.join("mcp-servers/one/work-").display().to_string()),
        "it starts in a work folder of this start's own: {one}"
    );
    assert_eq!(
        one["home"],
        w.state.join("mcp-servers/one/home").display().to_string(),
        "its HOME is its own folder"
    );
    assert_eq!(one["no_new_privs"], "1", "{one}");
    assert_eq!(one["caps"], "0000000000000000", "{one}");
    assert_eq!(one["net"], true, "the network stays on: {one}");
    let mut got = String::new();
    net.accept().unwrap().0.read_to_string(&mut got).unwrap();
    assert_eq!(got, "hello\n");

    // Its /tmp and work folder are its own.
    let two: serde_json::Value =
        serde_json::from_str(&call(&gw, &token, "two", "probe").await).unwrap();
    assert_eq!(
        two["key"], false,
        "another server's key isn't in its environment"
    );
    let one_tag = format!("mixtape-walled-one-{}", std::process::id());
    let tmp: Vec<String> = serde_json::from_value(two["tmp"].clone()).unwrap();
    assert!(!tmp.contains(&one_tag), "one's /tmp isn't two's: {two}");
    assert!(
        !Path::new("/tmp").join(&one_tag).exists(),
        "nor the hub's /tmp"
    );
    assert_eq!(
        two["seen"][other_folder.display().to_string()],
        false,
        "two can't see one's folder: {two}"
    );
    assert!(
        Path::new(one["cwd"].as_str().unwrap())
            .join("mine")
            .exists(),
        "which the hub can"
    );

    // A daemon it starts dies when the server stops.
    hold.set_nonblocking(false).unwrap();
    let said = call(&gw, &token, "one", "daemon").await;
    assert!(said.starts_with("forked"), "{said}");
    let (mut daemon, _) = hold.accept().unwrap();
    daemon
        .set_read_timeout(Some(Duration::from_secs(10)))
        .unwrap();
    let mut line = [0u8; 5];
    daemon.read_exact(&mut line).unwrap();
    assert_eq!(&line, b"held\n");
    gw.set_servers(vec![server("two", &common(false), &tools_arg)]);
    let mut rest = Vec::new();
    let ended = daemon.read_to_end(&mut rest);
    assert!(
        ended.is_ok(),
        "the daemon's connection closed when its server stopped (a timeout means it outlived it): {ended:?}"
    );
    // Its folder goes with it.
    for _ in 0..50 {
        if !w.state.join("mcp-servers/one").exists() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    assert!(!w.state.join("mcp-servers/one").exists());
}

/// Without a bubblewrap that works, no hub-run server starts, and callers are told why.
#[tokio::test(flavor = "multi_thread")]
async fn without_bubblewrap_no_hub_run_server_starts() {
    let w = world();
    assert_eq!(
        Isolation::detect(Some(Path::new("/nonexistent/bwrap"))),
        Isolation::Missing
    );
    // A fake bwrap the hub's user could have put on its PATH is never used.
    let fake = w.root.join("bin/bwrap");
    write(&fake, "#!/bin/sh\nshift $(($# - 1))\nexec \"$1\"\n");
    {
        use std::os::unix::fs::PermissionsExt as _;
        std::fs::set_permissions(&fake, std::fs::Permissions::from_mode(0o755)).unwrap();
    }
    let untrusted = Isolation::detect(Some(&fake));
    assert!(
        matches!(&untrusted, Isolation::Broken(why) if why.contains("root's alone")),
        "{untrusted:?}"
    );
    let broken = Isolation::check(Path::new("/usr/bin/false"));
    assert!(matches!(&broken, Isolation::Broken(_)), "{broken:?}");
    assert!(broken.refusal().unwrap().contains("can't isolate servers"));

    for isolation in [Isolation::Missing, untrusted, broken] {
        let gw = Gateway::open(&w.state, &w.home).unwrap();
        gw.set_walls(Walls {
            isolation: isolation.clone(),
            hidden: Vec::new(),
        });
        let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
        gw.set_servers(vec![server("one", &[], &[])]);
        let said = call(&gw, &token, "one", "probe").await;
        assert_eq!(Some(said.as_str()), isolation.refusal(), "{isolation:?}");
        tokio::time::sleep(Duration::from_millis(1200)).await;
        assert!(
            !w.state.join("mcp-servers/one").exists(),
            "never started, not even its folder made"
        );
    }
    assert_eq!(
        Isolation::Missing.refusal(),
        Some("Not started: this hub can't isolate servers (install bubblewrap)")
    );
}

/// The same walls when the hub's home is reached through a link and the command lives in
/// `~/.local/bin`: the server never sees the real home's `.local`, so not the keystore.
#[tokio::test(flavor = "multi_thread")]
async fn a_home_behind_a_link_hides_the_keystore_the_same() {
    let tmp = tempfile::tempdir().unwrap();
    // Not resolved first: the link is the point.
    let real_home = tmp.path().join("data/u");
    let home = tmp.path().join("home-link");
    std::fs::create_dir_all(real_home.join(".local/bin")).unwrap();
    std::os::unix::fs::symlink(&real_home, &home).unwrap();
    // A real file there, as `pipx` or `uv tool` leave one, so its links lead nowhere else.
    let exe = std::env::current_exe().unwrap();
    let placed = real_home.join(".local/bin/walled");
    if std::fs::hard_link(&exe, &placed).is_err() {
        std::fs::copy(&exe, &placed).unwrap();
    }
    // As mixtape-hub derives it: through the home as named.
    let state = home.join(".local/state/mixtape-hub");
    let gw = Gateway::open(&state, &home).unwrap();
    gw.set_walls(Walls {
        isolation: Isolation::detect(None),
        hidden: vec![state.clone()],
    });
    assert!(matches!(gw.isolation(), Isolation::Bwrap(_)));
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    gw.keystore()
        .set("fake", &Secret::new(KEY.to_owned()))
        .unwrap();
    let identity = real_home.join(".local/state/mixtape-hub/keystore/identity.txt");
    assert!(identity.exists(), "the keystore made its identity");
    let probes = [
        identity.clone(),
        state.join("keystore/identity.txt"),
        real_home.join(".local/state/mixtape-hub/keystore"),
        real_home.join(".local/bin/walled"),
    ];
    let mut s = server(
        "one",
        &[(
            "PROBE",
            EnvValue::Plain(
                probes
                    .iter()
                    .map(|p| p.display().to_string())
                    .collect::<Vec<_>>()
                    .join("\n"),
            ),
        )],
        &[],
    );
    if let GatewayKind::Hub { command, .. } = &mut s.kind {
        *command = "~/.local/bin/walled".to_owned();
    }
    gw.set_servers(vec![s]);
    let one: serde_json::Value =
        serde_json::from_str(&call(&gw, &token, "one", "probe").await).unwrap();
    for p in &probes[..3] {
        assert_eq!(
            one["seen"][p.display().to_string()],
            false,
            "{} is out of sight: {one}",
            p.display()
        );
    }
    assert_eq!(
        one["seen"][probes[3].display().to_string()],
        true,
        "only ~/.local/bin is shown, for its command: {one}"
    );
}
