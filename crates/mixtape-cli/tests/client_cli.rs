//! Integration tests that invoke the real `mxtp` binary (`CARGO_BIN_EXE_mxtp`).

use std::fs;
use std::io::{Read as _, Write as _};
use std::net::TcpListener;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use mixtape_client::builtin_artifacts::NUDGE;
use mixtape_client::config::{ArtifactsConfig, Config, CookiesConfig, Paths, State};
use mixtape_client::dream::{DREAM_ACTIVE_ENV, acquire_lock, record_attempt};
use mixtape_core::dream::{
    DREAM_FILE, DreamAgent, DreamCadence, DreamMode, DreamRunReport, DreamStatus,
};
use mixtape_core::release::OwnerKey;
use serde_json::Value;

// ---------------------------------------------------------------- --version probe

/// The probe a new build must pass before it is swapped in.
#[test]
fn mxtp_says_its_version() {
    let out = Command::new(env!("CARGO_BIN_EXE_mxtp"))
        .arg("--version")
        .output()
        .unwrap();
    assert!(out.status.success());
    assert_eq!(
        String::from_utf8(out.stdout).unwrap(),
        format!("mxtp {}\n", mixtape_core::version::current_version())
    );
}

// ---------------------------------------------------------------- problems-said CLI

/// The real binary, run ten times against a hub that can't be reached: the problem is
/// printed once, and `--dry-run` and `status` print it every time.
#[test]
fn the_timers_run_prints_a_standing_problem_once() {
    let home = tempfile::tempdir().unwrap();
    let paths = Paths::new(home.path());
    Config {
        // Nothing listens on port 1.
        hub: "https://127.0.0.1:1".into(),
        client_id: "c1".into(),
        token: "t".into(),
        machine: "box".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: CookiesConfig::default(),
        artifacts: ArtifactsConfig::default(),
        board_remote_actions: false,
    }
    .save(&paths.config)
    .unwrap();
    State {
        owner_keys: vec![OwnerKey {
            credential_id: "k1".into(),
            alg: "es256".into(),
            public_key: "AAAA".into(),
            name: "Laptop".into(),
        }],
        ..Default::default()
    }
    .save(&paths.state)
    .unwrap();
    let mxtp = |args: &[&str]| {
        let out = Command::new(env!("CARGO_BIN_EXE_mxtp"))
            .args(args)
            .env_clear()
            .env("HOME", home.path())
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .output()
            .unwrap();
        String::from_utf8_lossy(&out.stdout).into_owned() + &String::from_utf8_lossy(&out.stderr)
    };
    let mut log = String::new();
    for _ in 0..10 {
        log += &mxtp(&["run"]);
    }
    assert_eq!(
        log.matches("problem: couldn't reach the hub").count(),
        1,
        "{log}"
    );
    for _ in 0..2 {
        assert!(mxtp(&["run", "--dry-run"]).contains("problem: couldn't reach the hub"));
        assert!(mxtp(&["status"]).contains("problem: couldn't reach the hub"));
    }
    assert!(
        !mxtp(&["run"]).contains("problem:"),
        "a look changes nothing"
    );
}

// ---------------------------------------------------------------- artifacts nudge

/// Runs the real `mxtp artifacts nudge` with `event` on stdin and `tmp` as `TMPDIR`.
fn nudge(event: &str, tmp: &Path) -> (i32, String) {
    let mut child = Command::new(env!("CARGO_BIN_EXE_mxtp"))
        .args(["artifacts", "nudge"])
        .env("TMPDIR", tmp)
        .env_remove("HOME")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    child
        .stdin
        .take()
        .unwrap()
        .write_all(event.as_bytes())
        .unwrap_or_else(|e| panic!("the nudge must read all it is sent: {e}"));
    let out = child.wait_with_output().unwrap();
    (
        out.status.code().unwrap_or(-1),
        String::from_utf8(out.stdout).unwrap(),
    )
}

fn said(out: &str, event: &str) {
    let v: Value = serde_json::from_str(out.trim()).unwrap_or_else(|e| panic!("{out:?}: {e}"));
    assert_eq!(v["hookSpecificOutput"]["hookEventName"], event, "{out}");
    assert_eq!(v["hookSpecificOutput"]["additionalContext"], NUDGE);
}

#[test]
fn the_nudge_speaks_for_pages_in_every_harness_shape() {
    let tmp = tempfile::tempdir().unwrap();
    let t = tmp.path().canonicalize().unwrap();
    let page = t.join("report.html");
    let p = page.display();
    let codex_patch = format!(
        "*** Begin Patch\n*** Add File: {}\n+<svg/>\n*** End Patch\n",
        t.join("chart.svg").display()
    );
    let cases: Vec<(String, &str)> = vec![
        // Claude Code
        (
            format!(
                r#"{{"hook_event_name":"PostToolUse","tool_name":"Write","cwd":"{}","tool_input":{{"file_path":"{p}","content":"x"}}}}"#,
                t.display()
            ),
            "PostToolUse",
        ),
        // Claude Code, a relative path against cwd
        (
            format!(
                r#"{{"hook_event_name":"PostToolUse","tool_name":"Edit","cwd":"{}","tool_input":{{"file_path":"report.HTM"}}}}"#,
                t.display()
            ),
            "PostToolUse",
        ),
        // Codex: apply_patch
        (
            serde_json::json!({
                "hook_event_name": "PostToolUse",
                "tool_name": "apply_patch",
                "tool_input": {"command": codex_patch},
            })
            .to_string(),
            "PostToolUse",
        ),
        // Gemini CLI
        (
            format!(
                r#"{{"hook_event_name":"AfterTool","tool_name":"write_file","tool_input":{{"file_path":"{p}"}}}}"#
            ),
            "AfterTool",
        ),
        // Copilot CLI: the arguments as a JSON string
        (
            serde_json::json!({
                "toolName": "create",
                "cwd": t,
                "toolArgs": serde_json::json!({"path": page}).to_string(),
            })
            .to_string(),
            "PostToolUse",
        ),
        // Antigravity
        (
            format!(
                r#"{{"hookEventName":"PostToolUse","toolCall":{{"name":"write_to_file","args":{{"filePath":"{p}"}}}}}}"#
            ),
            "PostToolUse",
        ),
    ];
    for (event, name) in &cases {
        let (code, out) = nudge(event, &t);
        assert_eq!(code, 0, "{event}");
        said(&out, name);
    }
}

#[test]
fn the_nudge_is_silent_in_a_git_work_tree_but_not_in_the_temp_folder() {
    // This crate's own target folder is inside the repo's work tree, and not a temp folder.
    let in_repo = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join("nudge-in-repo");
    fs::create_dir_all(&in_repo).unwrap();
    let elsewhere = tempfile::tempdir().unwrap();
    let event = |path: &Path| {
        format!(
            r#"{{"hook_event_name":"PostToolUse","tool_input":{{"file_path":"{}"}}}}"#,
            path.display()
        )
    };
    let (code, out) = nudge(&event(&in_repo.join("page.html")), elsewhere.path());
    assert_eq!(
        (code, out.as_str()),
        (0, ""),
        "a page in a repo is the repo's"
    );

    // A git work tree inside the temp folder: still worth publishing.
    let tmp = tempfile::tempdir().unwrap();
    let scratch = tmp.path().canonicalize().unwrap().join("scratch");
    fs::create_dir_all(scratch.join(".git")).unwrap();
    let (code, out) = nudge(&event(&scratch.join("page.svg")), tmp.path());
    assert_eq!(code, 0);
    said(&out, "PostToolUse");

    // And with TMPDIR pointing at the repo, the repo's pages count as temp ones.
    let (code, out) = nudge(&event(&in_repo.join("page.html")), &in_repo);
    assert_eq!(code, 0);
    said(&out, "PostToolUse");
}

#[test]
fn the_nudge_says_nothing_otherwise_and_always_exits_0() {
    let tmp = tempfile::tempdir().unwrap();
    let t = tmp.path();
    let big = format!(
        r#"{{"tool_input":{{"file_path":"{}/x.html","content":"{}"}}}}"#,
        t.display(),
        "a".repeat(2 << 20)
    );
    for event in [
        String::new(),
        "not json".to_owned(),
        "[]".to_owned(),
        r#"{"tool_input":{"file_path":"/tmp/notes.md"}}"#.to_owned(),
        r#"{"tool_input":{"file_path":"/tmp/script.html.rs"}}"#.to_owned(),
        r#"{"tool_input":{"file_path":42}}"#.to_owned(),
        r#"{"toolArgs":"not json either"}"#.to_owned(),
        big,
    ] {
        let (code, out) = nudge(&event, t);
        assert_eq!((code, out.as_str()), (0, ""), "{event:.80}");
    }
}

// ---------------------------------------------------------------- dream CLI

struct MockHub {
    base_url: String,
    token: String,
    status: Arc<Mutex<DreamStatus>>,
    reports: Arc<Mutex<Vec<DreamRunReport>>>,
    stop: Arc<std::sync::atomic::AtomicBool>,
    handle: Option<std::thread::JoinHandle<()>>,
}

impl MockHub {
    fn start(token: &str, status: DreamStatus) -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        listener.set_nonblocking(true).unwrap();

        let expected_token = token.to_owned();
        let status_arc = Arc::new(Mutex::new(status));
        let reports_arc = Arc::new(Mutex::new(Vec::new()));
        let stop = Arc::new(std::sync::atomic::AtomicBool::new(false));

        let st = Arc::clone(&status_arc);
        let rp = Arc::clone(&reports_arc);
        let shutdown = Arc::clone(&stop);
        let tok = expected_token.clone();

        let handle = std::thread::spawn(move || {
            while !shutdown.load(std::sync::atomic::Ordering::Relaxed) {
                match listener.accept() {
                    Ok((mut stream, _)) => {
                        let _ = stream.set_nonblocking(false);
                        let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
                        handle_http(&mut stream, &tok, &st, &rp);
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        std::thread::sleep(Duration::from_millis(10));
                    }
                    Err(_) => break,
                }
            }
        });

        Self {
            base_url: format!("http://127.0.0.1:{}", addr.port()),
            token: expected_token,
            status: status_arc,
            reports: reports_arc,
            stop,
            handle: Some(handle),
        }
    }

    fn set_status(&self, status: DreamStatus) {
        *self.status.lock().unwrap() = status;
    }

    fn reports(&self) -> Vec<DreamRunReport> {
        self.reports.lock().unwrap().clone()
    }
}

impl Drop for MockHub {
    fn drop(&mut self) {
        self.stop.store(true, std::sync::atomic::Ordering::Relaxed);
        if let Some(h) = self.handle.take() {
            let _ = h.join();
        }
    }
}

fn handle_http(
    stream: &mut std::net::TcpStream,
    expected_token: &str,
    status: &Mutex<DreamStatus>,
    reports: &Mutex<Vec<DreamRunReport>>,
) {
    let mut raw = Vec::new();
    let mut buf = [0u8; 4096];
    let header_end = loop {
        match stream.read(&mut buf) {
            Ok(0) | Err(_) => return,
            Ok(n) => {
                raw.extend_from_slice(&buf[..n]);
                if let Some(pos) = raw.windows(4).position(|w| w == b"\r\n\r\n") {
                    break pos + 4;
                }
            }
        }
    };

    let head = String::from_utf8_lossy(&raw[..header_end]).to_string();
    let mut lines = head.lines();
    let req_line = lines.next().unwrap_or("");
    let mut parts = req_line.split_whitespace();
    let method = parts.next().unwrap_or("");
    let path = parts.next().unwrap_or("");

    let mut content_len = 0usize;
    let mut auth_ok = false;
    let expected_auth = format!("Bearer {expected_token}");
    for line in lines {
        if let Some((k, v)) = line.split_once(':') {
            if k.eq_ignore_ascii_case("content-length") {
                content_len = v.trim().parse().unwrap_or(0);
            } else if k.eq_ignore_ascii_case("authorization") {
                auth_ok = v.trim() == expected_auth;
            }
        }
    }

    while raw.len() < header_end + content_len {
        match stream.read(&mut buf) {
            Ok(0) | Err(_) => break,
            Ok(n) => raw.extend_from_slice(&buf[..n]),
        }
    }
    let body = &raw[header_end..raw.len().min(header_end + content_len)];

    if !auth_ok {
        let _ = stream.write_all(
            b"HTTP/1.1 401 Unauthorized\r\nContent-Length: 13\r\nConnection: close\r\n\r\nUnauthorized\n",
        );
        return;
    }

    match (method, path) {
        ("GET", "/api/dream/status") => {
            let json = serde_json::to_vec(&*status.lock().unwrap()).unwrap();
            let resp = format!(
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
                json.len()
            );
            let _ = stream.write_all(resp.as_bytes());
            let _ = stream.write_all(&json);
        }
        ("POST", "/api/dream/report") => match serde_json::from_slice::<DreamRunReport>(body) {
            Ok(report) => {
                reports.lock().unwrap().push(report);
                let _ = stream.write_all(
                    b"HTTP/1.1 204 No Content\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
                );
            }
            Err(_) => {
                let _ = stream.write_all(
                    b"HTTP/1.1 400 Bad Request\r\nContent-Length: 9\r\nConnection: close\r\n\r\nBad JSON\n",
                );
            }
        },
        _ => {
            let _ = stream.write_all(
                b"HTTP/1.1 404 Not Found\r\nContent-Length: 10\r\nConnection: close\r\n\r\nNot Found\n",
            );
        }
    }
}

fn write_fake_bin(dir: &Path, name: &str, script: &str) -> PathBuf {
    fs::create_dir_all(dir).unwrap();
    let path = dir.join(name);
    fs::write(&path, script).unwrap();
    fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
    path
}

fn save_paired_config(paths: &Paths, hub: &MockHub, machine: &str) -> Config {
    let cfg = Config {
        hub: hub.base_url.clone(),
        client_id: "cid-1".to_owned(),
        token: hub.token.clone(),
        machine: machine.to_owned(),
        adopt: Vec::new(),
        project_roots: vec!["~/Projects".to_owned()],
        memory_store: None,
        cookies: CookiesConfig::default(),
        artifacts: ArtifactsConfig::default(),
        board_remote_actions: false,
    };
    cfg.save(&paths.config).unwrap();
    cfg
}

fn write_signed_dream_toml(paths: &Paths, toml: &str) {
    let file = paths.sources.join("knowledge").join(DREAM_FILE);
    fs::create_dir_all(file.parent().unwrap()).unwrap();
    fs::write(file, toml).unwrap();
}

fn write_file_with_mtime(path: &Path, bytes: &[u8], secs: u64) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    let mut f = fs::File::create(path).unwrap();
    f.write_all(bytes).unwrap();
    f.set_modified(UNIX_EPOCH + Duration::from_secs(secs))
        .unwrap();
}

fn run_dream_cli(paths: &Paths, path_env: &str, args: &[&str]) -> std::process::Output {
    Command::new(env!("CARGO_BIN_EXE_mxtp"))
        .args(args)
        .env("HOME", &paths.home)
        .env("PATH", path_env)
        .output()
        .unwrap()
}

#[test]
fn dream_run_locks_masks_secrets_posts_report_and_respects_light_vs_deep() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_secs();

    let hub = MockHub::start(
        "tok-dream-1",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Both,
            session_threshold: 15,
            deep_interval_days: 30,
            machine: Some("workstation".to_owned()),
            agent: Some(DreamAgent::ClaudeCode),
            scopes: mixtape_core::dream::DreamScopes::default(),
            last_run: None,
            last_deep_at: Some(now - 5 * 86_400),
        },
    );
    save_paired_config(&paths, &hub, "workstation");
    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"both\"\nsession_threshold = 15\ndeep_interval_days = 30\nmachine = \"workstation\"\nagent = \"claude-code\"\n",
    );

    write_file_with_mtime(
        &paths.home.join(".claude/projects/p/a.jsonl"),
        b"{}\n",
        now - 10,
    );
    write_file_with_mtime(
        &paths.home.join(".claude/projects/p/b.jsonl"),
        b"{}\n",
        now - 5,
    );

    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(
        &bin_dir,
        "claude",
        "#!/bin/sh\necho \"Active=$MIXTAPE_DREAM_ACTIVE Args=$1 $2\"\necho \"Merged 2 notes. Saw API_KEY=supersecretvalue1234567890\"\n",
    );
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    assert_dry_run_ok(&paths, &path_env, "Light", 2);
    assert!(hub.reports().is_empty(), "dry-run must not post report");

    assert_locked_run_rejected(&paths, &path_env);
    assert!(hub.reports().is_empty(), "blocked run must not post report");

    record_attempt(&paths.dream_last_attempt, now - 60).unwrap();

    let light_out = run_dream_cli(&paths, &path_env, &["dream", "run"]);
    assert!(
        light_out.status.success(),
        "{}",
        String::from_utf8_lossy(&light_out.stderr)
    );
    assert!(
        !paths.dream_last_attempt.exists(),
        "manual dream run success must clear backoff file"
    );
    let reports = hub.reports();
    assert_eq!(reports.len(), 1);
    assert_eq!(reports[0].mode, DreamMode::Light);
    assert_eq!(reports[0].agent, DreamAgent::ClaudeCode);
    assert_eq!(reports[0].machine, "workstation");
    assert!(reports[0].ok);
    assert_eq!(reports[0].sessions_scanned, 2);
    assert!(
        reports[0].summary.contains("Active=1 Args=-p --"),
        "{}",
        reports[0].summary
    );
    assert!(
        reports[0].summary.contains("Merged 2 notes."),
        "{}",
        reports[0].summary
    );
    assert!(!reports[0].summary.contains("supersecretvalue1234567890"));

    hub.set_status(DreamStatus {
        enabled: true,
        cadence: DreamCadence::Both,
        session_threshold: 15,
        deep_interval_days: 30,
        machine: Some("workstation".to_owned()),
        agent: Some(DreamAgent::ClaudeCode),
        scopes: mixtape_core::dream::DreamScopes::default(),
        last_run: Some(reports[0].clone()),
        last_deep_at: Some(now - 31 * 86_400),
    });
    let deep_out = run_dream_cli(&paths, &path_env, &["dream", "run"]);
    assert!(
        deep_out.status.success(),
        "{}",
        String::from_utf8_lossy(&deep_out.stderr)
    );
    assert_eq!(hub.reports().len(), 2);
    assert_eq!(hub.reports()[1].mode, DreamMode::Deep);

    assert_dream_status_ok(&paths, &path_env, "workstation", "Claude Code");
}

fn assert_locked_run_rejected(paths: &Paths, path_env: &str) {
    let held_lock = acquire_lock(&paths.dream_lock).unwrap().unwrap();
    let blocked = run_dream_cli(paths, path_env, &["dream", "run"]);
    assert!(
        !blocked.status.success(),
        "overlapping run must be rejected"
    );
    let blocked_err = String::from_utf8_lossy(&blocked.stderr);
    assert!(blocked_err.contains("already running"), "{blocked_err}");
    drop(held_lock);
}

fn assert_dry_run_ok(paths: &Paths, path_env: &str, expected_mode: &str, sessions: u32) {
    let dry = run_dream_cli(paths, path_env, &["dream", "run", "--dry-run"]);
    assert!(
        dry.status.success(),
        "{:?}",
        String::from_utf8_lossy(&dry.stderr)
    );
    let out = String::from_utf8_lossy(&dry.stdout);
    assert!(out.contains(&format!("Mode: {expected_mode}")), "{out}");
    assert!(
        out.contains(&format!("Sessions since last dream: {sessions}")),
        "{out}"
    );
}

fn assert_dream_status_ok(paths: &Paths, path_env: &str, machine: &str, agent: &str) {
    let status_out = run_dream_cli(paths, path_env, &["dream", "status"]);
    assert!(status_out.status.success());
    let status_text = String::from_utf8_lossy(&status_out.stdout);
    assert!(status_text.contains("Enabled: yes"), "{status_text}");
    assert!(status_text.contains(machine), "{status_text}");
    assert!(status_text.contains(agent), "{status_text}");
}

#[test]
fn dream_maybe_skips_recursively_when_dream_active_env_is_set() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let hub = MockHub::start(
        "tok-rec",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Daily,
            session_threshold: 1,
            deep_interval_days: 30,
            machine: Some("box".to_owned()),
            agent: Some(DreamAgent::Pi),
            scopes: mixtape_core::dream::DreamScopes::default(),
            last_run: None,
            last_deep_at: None,
        },
    );
    save_paired_config(&paths, &hub, "box");
    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"daily\"\nmachine = \"box\"\nagent = \"pi\"\n",
    );
    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(&bin_dir, "pi", "#!/bin/sh\necho \"should never run\"\n");
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    let out = Command::new(env!("CARGO_BIN_EXE_mxtp"))
        .args(["dream", "maybe"])
        .env("HOME", &paths.home)
        .env("PATH", &path_env)
        .env(DREAM_ACTIVE_ENV, "1")
        .output()
        .unwrap();
    assert!(out.status.success());
    assert!(
        hub.reports().is_empty(),
        "MIXTAPE_DREAM_ACTIVE=1 must skip recursive dream runs"
    );
}
