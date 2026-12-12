//! Integration tests for Memory Dreaming (built-in `dream` skill, cross-harness session
//! counter, strict allowlisted headless runner, locking, backoff, `mxtp dream status|run|maybe`).

use std::ffi::OsStr;
use std::fs::{self, File};
use std::io::{Read as _, Write as _};
use std::net::TcpListener;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::{Duration, UNIX_EPOCH};

use crate::common::{Key, World, exists, link, snapshot};
use mixtape_client::builtin_dream::{self, NAME};
use mixtape_client::config::{ArtifactsConfig, Config, CookiesConfig, Paths};
use mixtape_client::dream::{
    self, CHECK_THROTTLE_SECS, FAILURE_BACKOFF_SECS, MAX_SCAN_ENTRIES_PER_ROOT, MaybeOutcome,
    agy_dream_allow_tools, agy_dream_deny_tools, agy_dream_settings_json, build_command,
    build_command_for_home, build_command_for_scopes, claim_spawn_slot,
    claude_dream_disallowed_tools, count_recent_sessions, execute_agent, in_backoff, maybe_with,
    record_attempt, run_pass_with, run_pass_with_scopes,
};
use mixtape_core::dream::{
    DREAM_FILE, DreamAgent, DreamCadence, DreamMode, DreamRunReport, DreamScopeMode, DreamScopes,
    DreamStatus,
};

// ---------------------------------------------------------------- mock hub server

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

    fn set_last_run(&self, report: DreamRunReport) {
        let mut st = self.status.lock().unwrap();
        if report.ok && report.mode == DreamMode::Deep {
            st.last_deep_at = Some(report.at);
        }
        st.last_run = Some(report);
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

// ---------------------------------------------------------------- helpers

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
    let k = paths.sources.join("knowledge/mixtape");
    fs::create_dir_all(&k).unwrap();
    fs::write(paths.sources.join("knowledge").join(DREAM_FILE), toml).unwrap();
}

fn write_file_with_mtime(path: &Path, content: &[u8], unix_secs: u64) {
    if let Some(p) = path.parent() {
        fs::create_dir_all(p).unwrap();
    }
    let mut f = File::create(path).unwrap();
    f.write_all(content).unwrap();
    f.set_modified(UNIX_EPOCH + Duration::from_secs(unix_secs))
        .unwrap();
}

// ---------------------------------------------------------------- 1. Built-in `dream` skill

#[test]
fn builtin_dream_skill_ships_by_default_yields_to_owner_toggles_via_placements_and_passes_scanner()
{
    let flags = mixtape_core::scan::scan(
        builtin_dream::SKILL_MD,
        mixtape_core::scan::Format::Markdown,
    );
    assert!(flags.is_empty(), "scanner flags: {flags:?}");

    // Fresh repo with NO mixtape/dream.toml: built-in dream skill ships alongside mixtape,
    // while automatic scheduled dreaming stays disabled.
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();

    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);
    let folder = builtin_dream::skill_folder(&w.paths.builtin_skills);
    let skill_file = folder.join("SKILL.md");
    assert_eq!(
        fs::read_to_string(&skill_file).unwrap(),
        builtin_dream::SKILL_MD
    );
    assert_eq!(
        fs::metadata(&skill_file).unwrap().permissions().mode() & 0o777,
        0o444
    );
    for dir in [".claude/skills", ".agents/skills"] {
        assert_eq!(link(&h.join(dir).join(NAME)), folder, "{dir}");
    }
    assert!(
        !builtin_dream::enabled(Some(&w.copy("knowledge"))),
        "scheduled dreaming must remain disabled without dream.toml"
    );

    // Idle pass writes nothing.
    let before = snapshot(&h);
    let idle = w.apply(1, &key);
    assert!(idle.lines.is_empty(), "{:?}", idle.lines);
    assert_eq!(snapshot(&h), before, "idle pass must write nothing");

    // Disabled dream.toml keeps scheduled dreaming off while keeping the built-in dream skill.
    w.change_knowledge(&[("mixtape/dream.toml", Some("enabled = false\n"))]);
    let off = w.apply(2, &key);
    assert!(!off.failed, "{:?}", off.problems);
    assert!(exists(&folder), "builtin_skills/dream stays available");
    assert!(!builtin_dream::enabled(Some(&w.copy("knowledge"))));

    // placements.toml still toggles `dream` per agent.
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some("[global.dream]\noff = [\"claude-code\", \"codex\"]\n"),
    )]);
    let toggled = w.apply(3, &key);
    assert!(!toggled.failed, "{:?}", toggled.problems);
    for dir in [".claude/skills", ".agents/skills"] {
        assert!(!exists(&h.join(dir).join(NAME)), "{dir}");
    }

    // Owner's own skills/dream always wins even when Dreaming is enabled.
    w.change_knowledge(&[
        ("mixtape/placements.toml", None),
        ("mixtape/dream.toml", Some("enabled = true\n")),
        (
            "skills/dream/SKILL.md",
            Some("---\nname: dream\ndescription: Custom owner dream.\n---\nCustom.\n"),
        ),
    ]);
    let own = w.apply(4, &key);
    assert!(!own.failed, "{:?}", own.problems);
    assert!(!exists(&folder), "built-in dream must not be materialized");
    assert_eq!(
        link(&h.join(".claude/skills/dream")),
        w.copy("knowledge/skills/dream")
    );
}

// ---------------------------------------------------------------- 2. Cross-harness session counter

#[test]
fn session_counter_filters_by_mtime_ignores_symlinks_and_bounds_depth() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();
    let cutoff = 1_700_000_000u64;

    // Older files (mtime <= cutoff) must NOT be counted.
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/old.jsonl"),
        b"{}\n",
        cutoff,
    );
    write_file_with_mtime(
        &home.join(".codex/sessions/2025/01/old.jsonl"),
        b"{}\n",
        cutoff - 10,
    );
    write_file_with_mtime(
        &home.join(".pi/agent/sessions/old.jsonl"),
        b"{}\n",
        cutoff - 1,
    );
    write_file_with_mtime(
        &home.join(".gemini/antigravity-cli/brain/old/.system_generated/logs/transcript.jsonl"),
        b"{}\n",
        cutoff,
    );
    write_file_with_mtime(
        &home.join(".t3/userdata/providers/antigravity/p1/antigravity-acp/brain/old/.system_generated/logs/transcript.jsonl"),
        b"{}\n",
        cutoff,
    );

    // Newer files (mtime > cutoff) across all 5 harness roots MUST be counted.
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/new1.jsonl"),
        b"{}\n",
        cutoff + 1,
    );
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/new1/subagents/agent-1.jsonl"),
        b"{}\n",
        cutoff + 25,
    );
    write_file_with_mtime(
        &home.join(".claude/projects/repo-b/new2.jsonl"),
        b"{}\n",
        cutoff + 50,
    );
    write_file_with_mtime(
        &home.join(".codex/sessions/2026/12/08/s1.jsonl"),
        b"{}\n",
        cutoff + 100,
    );
    write_file_with_mtime(
        &home.join(".pi/agent/sessions/proj/s1.jsonl"),
        b"{}\n",
        cutoff + 200,
    );
    write_file_with_mtime(
        &home.join(".gemini/antigravity-cli/brain/conv0/.system_generated/logs/transcript.jsonl"),
        b"{}\n",
        cutoff + 250,
    );
    write_file_with_mtime(
        &home.join(".t3/userdata/providers/antigravity/p1/antigravity-acp/brain/conv1/.system_generated/logs/transcript.jsonl"),
        b"{}\n",
        cutoff + 300,
    );

    // Non-jsonl, non-subagent Claude subdirs, symlinks, and depth > 5 must be ignored.
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/readme.md"),
        b"hi",
        cutoff + 10,
    );
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/memory/ignored.jsonl"),
        b"{}\n",
        cutoff + 10,
    );
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/new1/tool-results/ignored.jsonl"),
        b"{}\n",
        cutoff + 10,
    );
    write_file_with_mtime(
        &home.join(".codex/sessions/1/2/3/4/5/6/too-deep.jsonl"),
        b"{}\n",
        cutoff + 10,
    );
    let ext = home.join("external.jsonl");
    write_file_with_mtime(&ext, b"{}\n", cutoff + 10);
    std::os::unix::fs::symlink(&ext, home.join(".claude/projects/repo-a/sym.jsonl")).unwrap();
    std::os::unix::fs::symlink(&ext, home.join(".pi/agent/sessions/sym.jsonl")).unwrap();
    let t3_sym_parent = home
        .join(".t3/userdata/providers/antigravity/p1/antigravity-acp/brain/sym/.system_generated");
    fs::create_dir_all(&t3_sym_parent).unwrap();
    let outside_logs = home.join("outside-logs");
    fs::create_dir_all(&outside_logs).unwrap();
    write_file_with_mtime(&outside_logs.join("transcript.jsonl"), b"{}\n", cutoff + 10);
    std::os::unix::fs::symlink(&outside_logs, t3_sym_parent.join("logs")).unwrap();
    let agy_sym_parent = home.join(".gemini/antigravity-cli/brain/sym/.system_generated");
    fs::create_dir_all(&agy_sym_parent).unwrap();
    std::os::unix::fs::symlink(&outside_logs, agy_sym_parent.join("logs")).unwrap();

    assert_eq!(count_recent_sessions(home, cutoff), 7);
}

#[test]
fn session_counter_per_root_cap_prevents_starvation() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();
    let cutoff = 1_700_000_000u64;

    // Flood Claude's root past MAX_SCAN_ENTRIES_PER_ROOT with non-jsonl entries.
    let flood = home.join(".claude/projects/huge");
    fs::create_dir_all(&flood).unwrap();
    for i in 0..=(MAX_SCAN_ENTRIES_PER_ROOT + 10) {
        File::create(flood.join(format!("f{i}.txt"))).unwrap();
    }

    // Codex and Pi each have their own budget and must still be counted.
    write_file_with_mtime(
        &home.join(".codex/sessions/2026/s1.jsonl"),
        b"{}\n",
        cutoff + 10,
    );
    write_file_with_mtime(
        &home.join(".pi/agent/sessions/s2.jsonl"),
        b"{}\n",
        cutoff + 10,
    );
    assert_eq!(count_recent_sessions(home, cutoff), 2);
}

// ---------------------------------------------------------------- 3. Allowlisted argv builder

#[test]
fn allowlisted_agent_commands_have_exact_argv_and_no_shell() {
    let p = "-p --flag-like dream prompt";
    assert_eq!(build_command(DreamAgent::ClaudeCode, p).program, "claude");
    assert_eq!(
        build_command(DreamAgent::ClaudeCode, p).args,
        [
            "-p",
            "--disallowedTools",
            &claude_dream_disallowed_tools(DreamScopes::default()).join(","),
            "--",
            p,
        ]
    );

    assert_eq!(build_command(DreamAgent::Codex, p).program, "codex");
    assert_eq!(
        build_command(DreamAgent::Codex, p).args,
        ["exec", "--skip-git-repo-check", "--color", "never", "--", p,]
    );

    assert_eq!(build_command(DreamAgent::OpenCode, p).program, "opencode");
    assert_eq!(
        build_command(DreamAgent::OpenCode, p).args,
        ["run", "--", p]
    );

    assert_eq!(build_command(DreamAgent::Antigravity, p).program, "agy");
    assert_eq!(
        build_command(DreamAgent::Antigravity, p).args,
        [
            format!(
                "--settings={}",
                agy_dream_settings_json(None, DreamScopes::default())
            ),
            format!("--print={p}"),
        ]
    );

    assert_eq!(build_command(DreamAgent::Gemini, p).program, "gemini");
    assert_eq!(
        build_command(DreamAgent::Gemini, p).args,
        [format!("--prompt={p}")]
    );

    assert_eq!(build_command(DreamAgent::Pi, p).program, "pi");
    assert_eq!(build_command(DreamAgent::Pi, p).args, ["-p", "--", p]);
}

// ---------------------------------------------------------------- 4. `mxtp dream run` timeout

#[test]
fn dream_run_enforces_hard_timeout_and_posts_failed_report() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let now = 1_700_000_000u64;
    let hub = MockHub::start(
        "tok-timeout",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Daily,
            session_threshold: 15,
            deep_interval_days: 30,
            machine: Some("box".to_owned()),
            agent: Some(DreamAgent::Codex),
            scopes: mixtape_core::dream::DreamScopes::default(),
            last_run: None,
            last_deep_at: None,
        },
    );
    let cfg = save_paired_config(&paths, &hub, "box");

    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(&bin_dir, "codex", "#!/bin/sh\nexec sleep 5\n");
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    let out = run_pass_with(
        &paths,
        &cfg,
        DreamAgent::Codex,
        DreamMode::Light,
        3,
        Duration::from_millis(150),
        Some(OsStr::new(&path_env)),
        || now,
    )
    .unwrap();
    assert!(!out.report.ok);
    assert!(out.report_posted);
    assert!(
        out.report.summary.contains("timed out"),
        "{}",
        out.report.summary
    );
    assert_eq!(hub.reports().len(), 1);
    assert!(!hub.reports()[0].ok);
}

// ---------------------------------------------------------------- 5. `mxtp dream maybe`

#[test]
fn dream_maybe_guards_disabled_machine_due_backoff_and_triggers_when_due() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let now = 1_700_100_000u64;

    let hub = MockHub::start(
        "tok-maybe",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Sessions,
            session_threshold: 2,
            deep_interval_days: 30,
            machine: Some("WorkStation".to_owned()),
            agent: Some(DreamAgent::Pi),
            scopes: mixtape_core::dream::DreamScopes::default(),
            last_run: Some(DreamRunReport {
                at: now - 3600,
                machine: "WorkStation".to_owned(),
                agent: DreamAgent::Pi,
                mode: DreamMode::Deep,
                ok: true,
                summary: "Previous".to_owned(),
                sessions_scanned: 5,
                notes_before: None,
                notes_after: None,
            }),
            last_deep_at: Some(now - 3600),
        },
    );
    save_paired_config(&paths, &hub, "workstation");

    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(&bin_dir, "pi", "#!/bin/sh\necho \"Dreamed cleanly\"\n");
    let run_maybe = |t: u64| {
        maybe_with(
            &paths,
            Duration::from_secs(10),
            Some(OsStr::new(&bin_dir)),
            || t,
        )
        .unwrap()
    };

    assert_eq!(run_maybe(now), MaybeOutcome::SkippedDisabled);
    write_signed_dream_toml(&paths, "enabled = false\n");
    assert_eq!(run_maybe(now), MaybeOutcome::SkippedDisabled);

    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"sessions\"\nsession_threshold = 2\nmachine = \"other-box\"\nagent = \"pi\"\n",
    );
    assert_eq!(run_maybe(now), MaybeOutcome::SkippedWrongMachine);

    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"sessions\"\nsession_threshold = 2\nmachine = \"WorkStation\"\nagent = \"pi\"\n",
    );
    write_file_with_mtime(
        &paths.home.join(".pi/agent/sessions/s1.jsonl"),
        b"{}\n",
        now - 100,
    );
    assert_eq!(run_maybe(now), MaybeOutcome::SkippedNotDue);
    assert!(
        !paths.dream_lock.exists(),
        "skipped maybe must not create dream.lock"
    );

    write_file_with_mtime(
        &paths.home.join(".pi/agent/sessions/s2.jsonl"),
        b"{}\n",
        now - 50,
    );
    record_attempt(&paths.dream_last_attempt, now - 600).unwrap();
    assert!(in_backoff(&paths.dream_last_attempt, now));
    assert_eq!(run_maybe(now), MaybeOutcome::SkippedBackoff);

    record_attempt(&paths.dream_last_attempt, now - FAILURE_BACKOFF_SECS - 1).unwrap();
    let MaybeOutcome::Ran(out) = run_maybe(now) else {
        panic!("expected scheduled pass to run");
    };
    assert!(out.report.ok && out.report_posted);
    assert_eq!(out.report.mode, DreamMode::Light);
    assert_eq!(out.report.agent, DreamAgent::Pi);
    assert_eq!(out.report.sessions_scanned, 2);
    assert_eq!(out.report.summary, "Dreamed cleanly");
    assert_eq!(hub.reports().len(), 1);
    assert!(!paths.dream_last_attempt.exists());

    write_fake_bin(&bin_dir, "pi", "#!/bin/sh\necho \"boom\" >&2\nexit 2\n");
    let MaybeOutcome::Ran(failed) = run_maybe(now) else {
        panic!("expected scheduled failing pass to run");
    };
    assert!(!failed.report.ok && failed.report_posted);
    assert!(
        failed.report.summary.contains("boom"),
        "{}",
        failed.report.summary
    );
    assert!(in_backoff(&paths.dream_last_attempt, now + 60));
    assert_eq!(run_maybe(now + 60), MaybeOutcome::SkippedBackoff);
}

#[test]
fn dream_helpers_are_idle_safe_when_disabled() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let cfg = Config {
        hub: "http://127.0.0.1:1".to_owned(),
        client_id: "c".to_owned(),
        token: "t".to_owned(),
        machine: "box".to_owned(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: CookiesConfig::default(),
        artifacts: ArtifactsConfig::default(),
        board_remote_actions: false,
    };
    dream::spawn_maybe_if_due(&paths, &cfg);
    assert!(!paths.dream_lock.exists());
    assert!(!paths.dream_last_attempt.exists());
    assert!(!paths.dream_last_check.exists());
}

#[test]
fn dream_run_bounds_reader_wait_when_grandchild_holds_pipes_open() {
    let tmp = tempfile::tempdir().unwrap();
    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(
        &bin_dir,
        "pi",
        "#!/bin/sh\necho \"Quick done\"\n(sleep 10) &\nexit 0\n",
    );
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    let started = std::time::Instant::now();
    let res = execute_agent(
        DreamAgent::Pi,
        "test",
        tmp.path(),
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
    )
    .unwrap();
    let elapsed = started.elapsed();
    assert!(res.ok);
    assert!(res.summary.contains("Quick done"), "{}", res.summary);
    assert!(
        elapsed < Duration::from_secs(5),
        "grandchild holding stdout must not block past reader grace: {elapsed:?}"
    );
}

#[test]
fn spawn_throttle_limits_idle_checks_to_15_minutes() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let now = 1_700_200_000u64;
    let cfg = Config {
        hub: "http://127.0.0.1:1".to_owned(),
        client_id: "c".to_owned(),
        token: "t".to_owned(),
        machine: "box".to_owned(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: CookiesConfig::default(),
        artifacts: ArtifactsConfig::default(),
        board_remote_actions: false,
    };
    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"both\"\nmachine = \"box\"\nagent = \"pi\"\n",
    );
    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(&bin_dir, "pi", "#!/bin/sh\nexit 0\n");
    let path_override = Some(OsStr::new(&bin_dir));

    assert!(claim_spawn_slot(&paths, &cfg, now, path_override));
    assert!(!claim_spawn_slot(&paths, &cfg, now + 60, path_override));
    assert!(!claim_spawn_slot(
        &paths,
        &cfg,
        now + CHECK_THROTTLE_SECS - 1,
        path_override
    ));
    assert!(claim_spawn_slot(
        &paths,
        &cfg,
        now + CHECK_THROTTLE_SECS,
        path_override
    ));
}

// ---------------------------------------------------------------- 6. Antigravity headless permissions & fail-closed exit-0

#[test]
fn agy_headless_command_grants_least_privilege_and_preserves_user_permissions() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();
    let settings_dir = home.join(".gemini/antigravity-cli");
    fs::create_dir_all(&settings_dir).unwrap();
    let settings_path = settings_dir.join("settings.json");
    let user_settings = r#"{
  "apiKey": "never-leak-this-value",
  "permissions": {
    "allow": ["mcp(other/status)"],
    "deny": ["mcp(mixtape/delete_skill)", "mcp(mixtape/bring_in)"],
    "ask": ["run_command"]
  }
}"#;
    fs::write(&settings_path, user_settings).unwrap();

    // Verify build_command_for_home produces the expected least-privilege --settings JSON.
    let cmd = build_command_for_home(DreamAgent::Antigravity, "dream now", Some(home));
    assert_eq!(cmd.program, "agy");
    assert_eq!(cmd.args.len(), 2);
    let settings_arg = cmd.args[0]
        .strip_prefix("--settings=")
        .expect("first arg must be --settings=<json>");
    assert_eq!(cmd.args[1], "--print=dream now");
    assert!(
        !settings_arg.contains("never-leak-this-value"),
        "must not leak user settings outside permissions"
    );

    let parsed: serde_json::Value = serde_json::from_str(settings_arg).unwrap();
    let allow: Vec<&str> = parsed["permissions"]["allow"]
        .as_array()
        .unwrap()
        .iter()
        .map(|v| v.as_str().unwrap())
        .collect();
    let deny: Vec<&str> = parsed["permissions"]["deny"]
        .as_array()
        .unwrap()
        .iter()
        .map(|v| v.as_str().unwrap())
        .collect();
    let ask: Vec<&str> = parsed["permissions"]["ask"]
        .as_array()
        .unwrap()
        .iter()
        .map(|v| v.as_str().unwrap())
        .collect();

    assert!(allow.contains(&"mcp(other/status)"));
    assert!(allow.contains(&"mcp(mixtape/mixtape_status)"));
    assert!(allow.contains(&"mcp(mixtape/upsert_memory)"));
    assert!(
        !allow.contains(&"mcp(mixtape/bring_in)"),
        "explicit user deny must not be overridden"
    );
    for forbidden in [
        "mcp(mixtape/*)",
        "mcp(mixtape/upsert_skill)",
        "mcp(mixtape/upsert_instruction)",
        "mcp(mixtape/delete_skill)",
        "mcp(mixtape/request_secret_link)",
    ] {
        assert!(
            !allow.contains(&forbidden),
            "{forbidden} must not be allowed"
        );
    }
    assert!(deny.contains(&"mcp(mixtape/delete_skill)"));
    assert!(deny.contains(&"mcp(mixtape/bring_in)"));
    for tool in agy_dream_deny_tools(DreamScopes::default()) {
        assert!(
            deny.contains(&tool.as_str()),
            "session deny must include out-of-scope {tool}"
        );
    }
    assert_eq!(ask, ["run_command"]);

    // Verify execute_agent passes that exact --settings arg to `agy` and never mutates disk.
    let bin_dir = home.join("fake-bin");
    let captured = home.join("captured-args.txt");
    write_fake_bin(
        &bin_dir,
        "agy",
        &format!(
            "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"{}\"\necho \"Dreamed cleanly\"\n",
            captured.display()
        ),
    );
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let res = execute_agent(
        DreamAgent::Antigravity,
        "dream now",
        home,
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
    )
    .unwrap();
    assert!(res.ok, "{}", res.summary);
    assert_eq!(res.summary, "Dreamed cleanly");
    let argv_dump = fs::read_to_string(&captured).unwrap();
    assert_eq!(
        argv_dump,
        format!("--settings={settings_arg}\n--print=dream now\n")
    );
    assert_eq!(
        fs::read_to_string(&settings_path).unwrap(),
        user_settings,
        "settings.json must remain untouched on disk"
    );

    // Base (no user settings) includes every tool computed for default scopes.
    let defaults = DreamScopes::default();
    let base: serde_json::Value =
        serde_json::from_str(&agy_dream_settings_json(None, defaults)).unwrap();
    let base_allow: Vec<String> = base["permissions"]["allow"]
        .as_array()
        .unwrap()
        .iter()
        .map(|v| v.as_str().unwrap().to_owned())
        .collect();
    assert_eq!(base_allow, agy_dream_allow_tools(defaults));

    // Dynamic scopes: Instructions = On, Skills = Off grants upsert_instruction and drops skills/propose_edit.
    let inst_only = DreamScopes {
        memory: DreamScopeMode::Off,
        instructions: DreamScopeMode::On,
        skills: DreamScopeMode::Off,
    };
    let inst_cmd = build_command_for_scopes(DreamAgent::Antigravity, "dream", None, inst_only);
    let inst_json: serde_json::Value = serde_json::from_str(
        inst_cmd.args[0]
            .strip_prefix("--settings=")
            .expect("settings flag"),
    )
    .unwrap();
    let inst_allow: Vec<&str> = inst_json["permissions"]["allow"]
        .as_array()
        .unwrap()
        .iter()
        .map(|v| v.as_str().unwrap())
        .collect();
    assert!(inst_allow.contains(&"mcp(mixtape/upsert_instruction)"));
    assert!(inst_allow.contains(&"mcp(mixtape/list_instructions)"));
    assert!(!inst_allow.contains(&"mcp(mixtape/upsert_memory)"));
    assert!(!inst_allow.contains(&"mcp(mixtape/upsert_skill)"));
    assert!(!inst_allow.contains(&"mcp(mixtape/propose_edit)"));
}

#[test]
fn all_scopes_off_skips_scheduled_and_manual_passes_cleanly() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let now = 1_700_300_000u64;
    let all_off = DreamScopes {
        memory: DreamScopeMode::Off,
        instructions: DreamScopeMode::Off,
        skills: DreamScopeMode::Off,
    };
    let hub = MockHub::start(
        "tok-all-off",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Daily,
            session_threshold: 1,
            deep_interval_days: 30,
            machine: Some("box".to_owned()),
            agent: Some(DreamAgent::Pi),
            scopes: all_off,
            last_run: None,
            last_deep_at: None,
        },
    );
    let cfg = save_paired_config(&paths, &hub, "box");
    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"daily\"\nmachine = \"box\"\nagent = \"pi\"\n\n[scopes]\nmemory = \"off\"\ninstructions = \"off\"\nskills = \"off\"\n",
    );
    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(&bin_dir, "pi", "#!/bin/sh\necho should-not-run\n");

    assert!(!claim_spawn_slot(
        &paths,
        &cfg,
        now,
        Some(OsStr::new(&bin_dir))
    ));
    let outcome = maybe_with(
        &paths,
        Duration::from_secs(5),
        Some(OsStr::new(&bin_dir)),
        || now,
    )
    .unwrap();
    assert_eq!(outcome, MaybeOutcome::SkippedNoActiveScopes);
    assert_eq!(hub.reports(), Vec::<DreamRunReport>::new());

    let manual = run_pass_with_scopes(
        &paths,
        &cfg,
        DreamAgent::Pi,
        DreamMode::Light,
        all_off,
        0,
        Duration::from_secs(5),
        Some(OsStr::new(&bin_dir)),
        || now,
    );
    assert!(manual.is_err());
}

#[test]
#[allow(clippy::too_many_lines)]
fn exit_zero_agy_soft_denial_fails_closed_retains_backoff_and_keeps_last_dream_at() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let t_prev = 1_700_000_000u64;
    let t_fail = t_prev + 3600;

    let hub = MockHub::start(
        "tok-agy-fail",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Sessions,
            session_threshold: 1,
            deep_interval_days: 30,
            machine: Some("box".to_owned()),
            agent: Some(DreamAgent::Antigravity),
            scopes: mixtape_core::dream::DreamScopes::default(),
            last_run: Some(DreamRunReport {
                at: t_prev,
                machine: "box".to_owned(),
                agent: DreamAgent::Antigravity,
                mode: DreamMode::Deep,
                ok: true,
                summary: "Prior good run".to_owned(),
                sessions_scanned: 3,
                notes_before: None,
                notes_after: None,
            }),
            last_deep_at: Some(t_prev),
        },
    );
    save_paired_config(&paths, &hub, "box");
    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"sessions\"\nsession_threshold = 1\nmachine = \"box\"\nagent = \"antigravity\"\n",
    );
    write_file_with_mtime(
        &paths
            .home
            .join(".gemini/antigravity-cli/brain/s1/.system_generated/logs/transcript.jsonl"),
        b"{}\n",
        t_prev + 100,
    );

    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(
        &bin_dir,
        "agy",
        "#!/bin/sh\necho 'jetski: no output produced — a tool required the \"mcp\" permission (headless mode cannot prompt for it)' >&2\nexit 0\n",
    );
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    let MaybeOutcome::Ran(failed) = maybe_with(
        &paths,
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
        || t_fail,
    )
    .unwrap() else {
        panic!("expected scheduled agy pass to run");
    };
    assert!(!failed.report.ok, "exit 0 + empty stdout must fail closed");
    assert!(failed.report_posted);
    assert!(
        failed
            .report
            .summary
            .starts_with("Dream agent was denied a required headless permission."),
        "{}",
        failed.report.summary
    );
    assert!(
        failed.report.summary.contains("jetski: no output produced"),
        "{}",
        failed.report.summary
    );
    assert!(in_backoff(&paths.dream_last_attempt, t_fail + 60));

    hub.set_last_run(failed.report);
    assert_eq!(
        maybe_with(
            &paths,
            Duration::from_secs(10),
            Some(OsStr::new(&path_env)),
            || t_fail + 60,
        )
        .unwrap(),
        MaybeOutcome::SkippedBackoff
    );

    // After backoff expires, effective_last_dream_at must still be `t_prev` (NOT `t_fail`),
    // so the session at `t_prev + 100` is still counted and triggers a retry.
    write_fake_bin(&bin_dir, "agy", "#!/bin/sh\necho \"Recovered cleanly\"\n");
    let MaybeOutcome::Ran(recovered) = maybe_with(
        &paths,
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
        || t_fail + FAILURE_BACKOFF_SECS,
    )
    .unwrap() else {
        panic!("expected retry after backoff because effective_last_dream_at did not advance");
    };
    assert!(recovered.report.ok, "{}", recovered.report.summary);
    assert_eq!(recovered.report.sessions_scanned, 1);
    assert_eq!(recovered.report.summary, "Recovered cleanly");
    assert!(!paths.dream_last_attempt.exists());
}

#[test]
fn exit_zero_empty_stdout_and_partial_stdout_soft_denial_fail_closed() {
    let tmp = tempfile::tempdir().unwrap();
    let bin_dir = tmp.path().join("fake-bin");
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    // Antigravity stderr soft-denial WITH partial stdout must still fail closed (`ok == false`).
    write_fake_bin(
        &bin_dir,
        "agy",
        "#!/bin/sh\necho \"Partial output before denial\"\necho 'headless mode cannot prompt for mcp permission' >&2\nexit 0\n",
    );
    let partial = execute_agent(
        DreamAgent::Antigravity,
        "test",
        tmp.path(),
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
    )
    .unwrap();
    assert!(
        !partial.ok,
        "partial stdout + agy soft-denial must be ok=false"
    );
    assert_eq!(partial.exit_code, Some(0));
    assert!(
        partial
            .summary
            .starts_with("Dream agent was denied a required headless permission."),
        "{}",
        partial.summary
    );

    // Non-Antigravity agent exiting 0 with empty stdout + stderr diagnostic must also fail closed.
    write_fake_bin(
        &bin_dir,
        "pi",
        "#!/bin/sh\necho 'unexpected silent abort' >&2\nexit 0\n",
    );
    let silent = execute_agent(
        DreamAgent::Pi,
        "test",
        tmp.path(),
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
    )
    .unwrap();
    assert!(
        !silent.ok,
        "exit 0 + empty stdout must be ok=false for all agents"
    );
    assert_eq!(silent.exit_code, Some(0));
    assert!(
        silent
            .summary
            .starts_with("Dream agent exited 0 without producing output."),
        "{}",
        silent.summary
    );
    assert!(
        silent.summary.contains("unexpected silent abort"),
        "{}",
        silent.summary
    );
}

#[test]
fn ansi_and_control_output_cannot_bypass_empty_or_denial_checks() {
    let tmp = tempfile::tempdir().unwrap();
    let bin_dir = tmp.path().join("fake-bin");
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    // ANSI/control-only stdout with exit 0 must NOT bypass empty_stdout detection.
    write_fake_bin(
        &bin_dir,
        "pi",
        "#!/bin/sh\nprintf '\\033[?25l\\033[0m\\n'\nprintf '\\033]0;title\\007'\nexit 0\n",
    );
    let ansi_only = execute_agent(
        DreamAgent::Pi,
        "test",
        tmp.path(),
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
    )
    .unwrap();
    assert!(
        !ansi_only.ok,
        "exit 0 + ANSI-only stdout must fail closed (`ok == false`)"
    );
    assert_eq!(
        ansi_only.summary,
        "Dream agent exited 0 without producing output."
    );

    // Colorized Antigravity stderr soft-denial must still be caught, and ANSI-only stderr
    // must not hide non-empty stdout failure diagnostics.
    write_fake_bin(
        &bin_dir,
        "agy",
        "#!/bin/sh\necho 'Partial stdout'\nprintf '\\033[31mjetski:\\033[0m no output produced\\n' >&2\nexit 0\n",
    );
    let color_denied = execute_agent(
        DreamAgent::Antigravity,
        "test",
        tmp.path(),
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
    )
    .unwrap();
    assert!(!color_denied.ok);
    assert!(
        color_denied
            .summary
            .starts_with("Dream agent was denied a required headless permission."),
        "{}",
        color_denied.summary
    );

    write_fake_bin(
        &bin_dir,
        "pi",
        "#!/bin/sh\necho 'stdout failure reason'\nprintf '\\033[0m\\n' >&2\nexit 1\n",
    );
    let ansi_err = execute_agent(
        DreamAgent::Pi,
        "test",
        tmp.path(),
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
    )
    .unwrap();
    assert!(!ansi_err.ok);
    assert!(
        ansi_err.summary.contains("stdout failure reason"),
        "ANSI-only stderr must not hide stdout failure diagnostics: {}",
        ansi_err.summary
    );
}

#[test]
fn maybe_with_intersects_hub_status_for_immediate_revocation_without_escalation() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let now = 1_700_400_000u64;

    // Signed local policy: Memory = On, Instructions = On, Skills = Suggest.
    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"daily\"\nmachine = \"box\"\nagent = \"antigravity\"\n\n\
         [scopes]\nmemory = \"on\"\ninstructions = \"on\"\nskills = \"suggest\"\n",
    );

    // Hub status downgrades Memory (On -> Off) and Instructions (On -> Suggest),
    // and attempts to escalate Skills (Suggest -> On).
    // Expected effective scopes: Memory = Off, Instructions = Suggest, Skills = Suggest.
    let hub = MockHub::start(
        "tok-intersect",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Daily,
            session_threshold: 1,
            deep_interval_days: 30,
            machine: Some("box".to_owned()),
            agent: Some(DreamAgent::Antigravity),
            scopes: DreamScopes {
                memory: DreamScopeMode::Off,
                instructions: DreamScopeMode::Suggest,
                skills: DreamScopeMode::On,
            },
            last_run: None,
            last_deep_at: None,
        },
    );
    save_paired_config(&paths, &hub, "box");

    let bin_dir = tmp.path().join("fake-bin");
    let captured = tmp.path().join("captured-args.txt");
    write_fake_bin(
        &bin_dir,
        "agy",
        &format!(
            "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"{}\"\necho \"Intersected ok\"\n",
            captured.display()
        ),
    );
    let path_env = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );

    let MaybeOutcome::Ran(out) = maybe_with(
        &paths,
        Duration::from_secs(10),
        Some(OsStr::new(&path_env)),
        || now,
    )
    .unwrap() else {
        panic!("expected intersected pass to run");
    };
    assert!(out.report.ok);

    let argv = fs::read_to_string(&captured).unwrap();
    let mut lines = argv.lines();
    let settings_arg = lines
        .next()
        .expect("settings arg")
        .strip_prefix("--settings=")
        .expect("--settings=");
    let parsed: serde_json::Value = serde_json::from_str(settings_arg).unwrap();
    let allow: Vec<&str> = parsed["permissions"]["allow"]
        .as_array()
        .unwrap()
        .iter()
        .map(|v| v.as_str().unwrap())
        .collect();
    let deny: Vec<&str> = parsed["permissions"]["deny"]
        .as_array()
        .unwrap()
        .iter()
        .map(|v| v.as_str().unwrap())
        .collect();

    // Downgraded Memory = Off and Instructions = Suggest, and non-escalated Skills = Suggest:
    // ONLY propose_edit is allowed; upsert_memory, bring_in, upsert_instruction, upsert_skill are all denied!
    assert!(allow.contains(&"mcp(mixtape/propose_edit)"));
    for must_deny in [
        "mcp(mixtape/upsert_memory)",
        "mcp(mixtape/bring_in)",
        "mcp(mixtape/upsert_instruction)",
        "mcp(mixtape/upsert_skill)",
    ] {
        assert!(
            deny.contains(&must_deny),
            "{must_deny} must be denied after scope intersection"
        );
        assert!(
            !allow.contains(&must_deny),
            "{must_deny} must not be allowed after scope intersection"
        );
    }

    // Prompt must reflect the intersected effective scopes, not raw local or raw hub scopes.
    assert!(argv.contains("Memory: Off"), "{argv}");
    assert!(argv.contains("Instructions: Suggest"), "{argv}");
    assert!(argv.contains("Skills: Suggest"), "{argv}");
}

#[test]
fn disjoint_local_and_hub_scopes_intersect_to_all_off_and_skip_without_spawning() {
    let now = 1_700_400_000u64;
    // Disjoint active scopes (local: Memory = On only; hub: Skills = On only) intersect to all Off
    // and must skip cleanly without spawning the agent.
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    write_signed_dream_toml(
        &paths,
        "enabled = true\ncadence = \"daily\"\nmachine = \"box\"\nagent = \"antigravity\"\n\n\
         [scopes]\nmemory = \"on\"\ninstructions = \"off\"\nskills = \"off\"\n",
    );
    let hub_disjoint = MockHub::start(
        "tok-disjoint",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Daily,
            session_threshold: 1,
            deep_interval_days: 30,
            machine: Some("box".to_owned()),
            agent: Some(DreamAgent::Antigravity),
            scopes: DreamScopes {
                memory: DreamScopeMode::Off,
                instructions: DreamScopeMode::Off,
                skills: DreamScopeMode::On,
            },
            last_run: None,
            last_deep_at: None,
        },
    );
    save_paired_config(&paths, &hub_disjoint, "box");
    let marker = tmp.path().join("must-not-run");
    let bin_dir = tmp.path().join("fake-bin");
    write_fake_bin(
        &bin_dir,
        "agy",
        &format!("#!/bin/sh\ntouch \"{}\"\necho oops\n", marker.display()),
    );
    let outcome = maybe_with(
        &paths,
        Duration::from_secs(5),
        Some(OsStr::new(&bin_dir)),
        || now,
    )
    .unwrap();
    assert_eq!(outcome, MaybeOutcome::SkippedNoActiveScopes);
    assert!(
        !marker.exists(),
        "agent must never be spawned when intersected scopes are all Off"
    );
    assert_eq!(hub_disjoint.reports(), Vec::<DreamRunReport>::new());

    // `mxtp dream run` must also skip cleanly without spawning when local + Hub intersect to all Off.
    let cli_exit = dream::run_cli(&paths, &["run", "--agent", "antigravity"]).unwrap();
    assert_eq!(cli_exit, std::process::ExitCode::SUCCESS);
    assert!(
        !marker.exists(),
        "cli_run must never spawn agent when intersected scopes are all Off"
    );
}
