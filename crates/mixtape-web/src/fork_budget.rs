//! How many `git` processes the hub starts for its two hottest paths, counted by a shim
//! named `git` put first on `PATH`: a Live sync placement toggle (commit, then the
//! delegated update that sends it) and a Send the owner's passkey signs.
//!
//! The workspace forbids `unsafe`, so the test can't change its own `PATH`. It runs this
//! same test binary again as a child with the shim on `PATH`, where the ignored inner test
//! does the work and marks where each counted span starts and ends in the shim's log.

use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::process::Command;

use axum::http::{StatusCode, header};
use serde_json::Value;

use crate::distribute::tests::{SendHub, assertion, call, git};

/// The most git processes a Live placement toggle may start, commit and release together.
const TOGGLE_BUDGET: usize = 18;
/// The most git processes an owner-signed Send (start and finish) may start.
const SEND_BUDGET: usize = 20;

const LOG_VAR: &str = "MIXTAPE_FORK_LOG";

fn mark(log: &Path, what: &str) {
    let mut f = std::fs::OpenOptions::new().append(true).open(log).unwrap();
    writeln!(f, "mark {what}").unwrap();
}

/// The lines the shim logged between `mark <name>` and `mark end-<name>`.
fn span<'a>(log: &'a str, name: &str) -> Vec<&'a str> {
    let start = format!("mark {name}");
    let end = format!("mark end-{name}");
    log.lines()
        .skip_while(|l| *l != start)
        .skip(1)
        .take_while(|l| *l != end)
        .filter(|l| l.starts_with("fork "))
        .collect()
}

fn real_git() -> PathBuf {
    std::env::var_os("PATH")
        .iter()
        .flat_map(std::env::split_paths)
        .map(|d| d.join("git"))
        .find(|p| p.is_file())
        .expect("git on PATH")
}

/// Runs [`counted_toggle_and_send`] in a child of this test binary, with a `git` shim
/// first on its `PATH` that logs each process it starts, and checks both spans.
#[test]
fn a_live_toggle_and_a_send_stay_within_their_git_budgets() {
    use std::os::unix::fs::PermissionsExt as _;
    let tmp = tempfile::tempdir().unwrap();
    let shim_dir = tmp.path().join("bin");
    std::fs::create_dir_all(&shim_dir).unwrap();
    let log = tmp.path().join("forks.log");
    std::fs::write(&log, "").unwrap();
    let shim = shim_dir.join("git");
    std::fs::write(
        &shim,
        format!(
            "#!/bin/sh\nprintf 'fork %s\\n' \"$(printf '%s ' \"$@\" | tr '\\n' ' ')\" >> \"${LOG_VAR}\"\nexec '{}' \"$@\"\n",
            real_git().display()
        ),
    )
    .unwrap();
    std::fs::set_permissions(&shim, std::fs::Permissions::from_mode(0o755)).unwrap();
    let path = std::env::join_paths(
        std::iter::once(shim_dir.clone()).chain(
            std::env::var_os("PATH")
                .iter()
                .flat_map(std::env::split_paths),
        ),
    )
    .unwrap();
    let out = Command::new(std::env::current_exe().unwrap())
        .args([
            "--exact",
            "fork_budget::counted_toggle_and_send",
            "--ignored",
            "--test-threads=1",
            "--nocapture",
        ])
        .env("PATH", path)
        .env(LOG_VAR, &log)
        .output()
        .unwrap();
    let log = std::fs::read_to_string(&log).unwrap();
    assert!(
        out.status.success(),
        "{}\n{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
    let toggle = span(&log, "toggle");
    let send = span(&log, "send");
    assert!(
        !toggle.is_empty() && !send.is_empty(),
        "the shim ran: {log}"
    );
    let shown = |forks: &[&str]| {
        forks
            .iter()
            .map(|l| {
                l.rsplit_once("protocol.file.allow=always ")
                    .map_or(*l, |(_, a)| a)
            })
            .collect::<Vec<_>>()
            .join("\n")
    };
    assert!(
        toggle.len() <= TOGGLE_BUDGET && send.len() <= SEND_BUDGET,
        "a Live toggle started {} git processes (budget {TOGGLE_BUDGET}):\n{}\n\nan owner-signed Send started {} (budget {SEND_BUDGET}):\n{}",
        toggle.len(),
        shown(&toggle),
        send.len(),
        shown(&send)
    );
}

/// The counted work. Does nothing unless the outer test started it under the shim.
#[tokio::test]
#[ignore = "run by a_live_toggle_and_a_send_stay_within_their_git_budgets under a git shim"]
async fn counted_toggle_and_send() {
    let Some(log) = std::env::var_os(LOG_VAR).map(PathBuf::from) else {
        return;
    };
    let hub = SendHub::new();
    std::fs::create_dir_all(hub.knowledge.join("skills/notes")).unwrap();
    std::fs::write(
        hub.knowledge.join("skills/notes/SKILL.md"),
        "---\nname: notes\ndescription: Takes notes\n---\n# Notes\n",
    )
    .unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "seed"]);
    hub.send_all().await;
    unlock(&hub).await;

    mark(&log, "toggle");
    let body = form_urlencoded::Serializer::new(String::new())
        .append_pair("csrf", &hub.csrf)
        .append_pair("agent", "claude-code")
        .append_pair("on", "0")
        .finish();
    let mut req = hub.post("/skills/private/notes/agents", &body, true);
    req.headers_mut().insert(
        header::CONTENT_TYPE,
        "application/x-www-form-urlencoded".parse().unwrap(),
    );
    req.headers_mut()
        .insert(header::ACCEPT, "application/json".parse().unwrap());
    let (st, done) = call(&hub.app, req).await;
    assert_eq!(st, StatusCode::OK, "{done}");
    crate::distribute::settle(&hub.state).await;
    mark(&log, "end-toggle");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2], "{done}");

    // Locked again, an edit waits for the passkey: Send signs it.
    hub.writer().delegation.revoke().unwrap();
    std::fs::write(hub.knowledge.join("AGENTS.md"), "# Sent with a tap\n").unwrap();
    git(&hub.knowledge, &["add", "AGENTS.md"]);
    git(
        &hub.knowledge,
        &["commit", "-q", "-m", "edit\n\nMixtape-Change: hub"],
    );
    mark(&log, "send");
    hub.send_all().await;
    mark(&log, "end-send");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);
}

async fn unlock(hub: &SendHub) {
    let (status, body) = call(&hub.app, hub.post("/delegation/start", "{}", true)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let start: Value = serde_json::from_str(&body).unwrap();
    let pending = start["pending"].as_str().unwrap();
    let challenge = crate::distribute::decode_b64(start["challenge"].as_str().unwrap()).unwrap();
    let (status, body) = call(
        &hub.app,
        hub.post("/delegation/finish", &assertion(&challenge, pending), true),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
}
