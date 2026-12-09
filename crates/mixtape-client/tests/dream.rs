//! Integration tests for Memory Dreaming (built-in `dream` skill, cross-harness session
//! counter, strict allowlisted headless runner, locking, backoff, `mxtp dream status|run|maybe`).

mod common;

use std::ffi::OsStr;
use std::fs::{self, File};
use std::io::{Read as _, Write as _};
use std::net::TcpListener;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use common::{Key, World, exists, link, snapshot};
use mixtape_client::builtin_dream::{self, NAME};
use mixtape_client::config::{ArtifactsConfig, Config, CookiesConfig, Paths};
use mixtape_client::dream::{
    self, CHECK_THROTTLE_SECS, DREAM_ACTIVE_ENV, FAILURE_BACKOFF_SECS, MAX_SCAN_ENTRIES_PER_ROOT,
    MaybeOutcome, acquire_lock, build_command, claim_spawn_slot, count_recent_sessions,
    execute_agent, in_backoff, maybe_with, record_attempt, run_pass_with,
};
use mixtape_core::dream::{
    DREAM_FILE, DreamAgent, DreamCadence, DreamMode, DreamRunReport, DreamStatus,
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
fn builtin_dream_skill_installs_removes_yields_to_owner_and_passes_scanner() {
    let flags = mixtape_core::scan::scan(
        builtin_dream::SKILL_MD,
        mixtape_core::scan::Format::Markdown,
    );
    assert!(flags.is_empty(), "scanner flags: {flags:?}");

    let key = Key::new(1, "Laptop");
    let mut w = World::with(&key, &[("mixtape/dream.toml", "enabled = true\n")]);
    let h = w.home().to_path_buf();

    // Enabled: links built-in dream skill read-only (0444).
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

    // Idle pass writes nothing.
    let before = snapshot(&h);
    let idle = w.apply(1, &key);
    assert!(idle.lines.is_empty(), "{:?}", idle.lines);
    assert_eq!(snapshot(&h), before, "idle pass must write nothing");

    // Disabled: removes both harness links and builtin_skills/dream cleanly.
    w.change_knowledge(&[("mixtape/dream.toml", Some("enabled = false\n"))]);
    let off = w.apply(2, &key);
    assert!(!off.failed, "{:?}", off.problems);
    assert!(!exists(&folder), "builtin_skills/dream should be removed");
    for dir in [".claude/skills", ".agents/skills"] {
        assert!(!exists(&h.join(dir).join(NAME)), "{dir}");
    }

    // Owner's own skills/dream always wins even when Dreaming is enabled.
    w.change_knowledge(&[
        ("mixtape/dream.toml", Some("enabled = true\n")),
        (
            "skills/dream/SKILL.md",
            Some("---\nname: dream\ndescription: Custom owner dream.\n---\nCustom.\n"),
        ),
    ]);
    let own = w.apply(3, &key);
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
        &home.join(".t3/userdata/providers/antigravity/p1/antigravity-acp/brain/old/.system_generated/logs/transcript.jsonl"),
        b"{}\n",
        cutoff,
    );

    // Newer files (mtime > cutoff) across all 4 harnesses MUST be counted.
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/new1.jsonl"),
        b"{}\n",
        cutoff + 1,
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
        &home.join(".t3/userdata/providers/antigravity/p1/antigravity-acp/brain/conv1/.system_generated/logs/transcript.jsonl"),
        b"{}\n",
        cutoff + 300,
    );

    // Non-jsonl, nested Claude subdirs, symlinks, and depth > 5 must be ignored.
    write_file_with_mtime(
        &home.join(".claude/projects/repo-a/readme.md"),
        b"hi",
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

    assert_eq!(count_recent_sessions(home, cutoff), 5);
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
        ["-p", "--", p]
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

    assert_eq!(build_command(DreamAgent::Gemini, p).program, "gemini");
    assert_eq!(
        build_command(DreamAgent::Gemini, p).args,
        [format!("--prompt={p}")]
    );

    assert_eq!(build_command(DreamAgent::Pi, p).program, "pi");
    assert_eq!(build_command(DreamAgent::Pi, p).args, ["-p", "--", p]);
}

// ---------------------------------------------------------------- 4. `mxtp dream run` end-to-end

fn run_dream_cli(paths: &Paths, path_env: &str, args: &[&str]) -> std::process::Output {
    Command::new(env!("CARGO_BIN_EXE_mixtaped"))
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

    // Recent Deep run (5 days ago) => recommended_mode should be Light.
    let hub = MockHub::start(
        "tok-dream-1",
        DreamStatus {
            enabled: true,
            cadence: DreamCadence::Both,
            session_threshold: 15,
            deep_interval_days: 30,
            machine: Some("workstation".to_owned()),
            agent: Some(DreamAgent::ClaudeCode),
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

    // Pre-existing failure backoff is cleared on a successful manual `mxtp dream run`.
    record_attempt(&paths.dream_last_attempt, now - 60).unwrap();

    // Real Light run succeeds, sets MIXTAPE_DREAM_ACTIVE=1, masks secrets, clears backoff, and posts report.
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

    // 31 days since last Deep run => auto-selects Deep mode.
    hub.set_status(DreamStatus {
        enabled: true,
        cadence: DreamCadence::Both,
        session_threshold: 15,
        deep_interval_days: 30,
        machine: Some("workstation".to_owned()),
        agent: Some(DreamAgent::ClaudeCode),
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
    };
    dream::spawn_maybe_if_due(&paths, &cfg);
    assert!(!paths.dream_lock.exists());
    assert!(!paths.dream_last_attempt.exists());
    assert!(!paths.dream_last_check.exists());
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

    let out = Command::new(env!("CARGO_BIN_EXE_mixtaped"))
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
