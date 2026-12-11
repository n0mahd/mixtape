//! Bringing something found on this machine into Mixtape (Local Mixtape): the item is
//! read with the hub's rules into a proposal, which waits in the outbox until the hub
//! answers.

use std::fs;
use std::os::unix::fs::PermissionsExt as _;

use base64::Engine as _;
use mixtape_client::config::{Config, Paths};
use mixtape_client::{bring, outbox};
use mixtape_core::proposal::Kind;

fn home() -> (tempfile::TempDir, Paths) {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    fs::create_dir_all(home.join(".claude/skills/scratchpad/scripts")).unwrap();
    fs::write(
        home.join(".claude/skills/scratchpad/SKILL.md"),
        "---\nname: scratchpad\ndescription: mine\n---\nNotes.\n",
    )
    .unwrap();
    let script = home.join(".claude/skills/scratchpad/scripts/run.sh");
    fs::write(&script, "#!/bin/sh\necho hi\n").unwrap();
    fs::set_permissions(&script, fs::Permissions::from_mode(0o755)).unwrap();
    fs::write(home.join(".claude/skills/scratchpad/.env"), "TOKEN=x\n").unwrap();
    let paths = Paths::new(&home);
    (tmp, paths)
}

#[test]
fn a_skill_folder_becomes_a_proposal_and_waits_for_the_hub() {
    let (_tmp, paths) = home();
    let p = bring::proposal_for(&paths, "skill:~/.claude/skills/scratchpad").unwrap();
    assert_eq!(p.kind, Kind::Skill);
    assert_eq!(p.name, "scratchpad");
    assert_eq!(p.found, "~/.claude/skills/scratchpad");
    let files: Vec<(&str, bool)> = p
        .files
        .iter()
        .map(|f| (f.path.as_str(), f.executable))
        .collect();
    assert_eq!(
        files,
        [("SKILL.md", false), ("scripts/run.sh", true)],
        "hidden files stay behind"
    );
    let script = base64::engine::general_purpose::STANDARD
        .decode(&p.files[1].content)
        .unwrap();
    assert_eq!(script, b"#!/bin/sh\necho hi\n");
    assert!(
        paths
            .home
            .join(".claude/skills/scratchpad/SKILL.md")
            .is_file(),
        "nothing on the machine moves"
    );

    let key = p.key.clone();
    outbox::queue(&paths.outbox, p, 100).unwrap();
    let mode = fs::metadata(paths.outbox.join(format!("{key}.json")))
        .unwrap()
        .permissions()
        .mode();
    assert_eq!(mode & 0o777, 0o600);
    assert_eq!(outbox::list(&paths.outbox).len(), 1);

    // The hub can't be reached: it stays, to go with the next run.
    let config = Config {
        hub: "http://127.0.0.1:9".into(),
        client_id: "c".into(),
        token: "t".into(),
        machine: "box".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: mixtape_client::config::CookiesConfig::default(),
        artifacts: mixtape_client::config::ArtifactsConfig::default(),
        board_remote_actions: false,
    };
    let flushed = outbox::flush(&paths.outbox, &config);
    assert!(flushed.sent.is_empty() && flushed.refused.is_empty());
    assert!(flushed.later.is_some());
    assert_eq!(outbox::list(&paths.outbox).len(), 1);

    outbox::remove(&paths.outbox, &key);
    assert_eq!(outbox::list(&paths.outbox).len(), 0);
}

#[test]
fn only_what_the_scan_found_can_be_brought_in() {
    let (_tmp, paths) = home();
    for key in [
        "skill:~/.claude/skills/nothing-here",
        "skill:/etc",
        "skill:~/.claude/skills/../../.ssh",
        "hook:~/.claude/settings.json#0000",
        "note:anything",
        "",
    ] {
        assert!(bring::proposal_for(&paths, key).is_err(), "{key}");
    }
}

/// A hub on 127.0.0.1 that answers `/api/proposals` with 503 for the proposal `stuck` and
/// takes every other, counting what it was sent by key.
fn proposals_hub(stuck: String) -> (String, std::sync::Arc<std::sync::Mutex<Vec<String>>>) {
    use std::io::{BufRead as _, Read as _, Write as _};
    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let hub = format!("http://{}", listener.local_addr().unwrap());
    let asked = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
    let seen = asked.clone();
    std::thread::spawn(move || {
        for conn in listener.incoming() {
            let Ok(conn) = conn else { continue };
            let mut reader = std::io::BufReader::new(conn);
            let mut length = 0;
            loop {
                let mut line = String::new();
                if reader.read_line(&mut line).unwrap_or(0) == 0 {
                    break;
                }
                if let Some(v) = line.to_ascii_lowercase().strip_prefix("content-length:") {
                    length = v.trim().parse().unwrap_or(0);
                }
                if line == "\r\n" {
                    break;
                }
            }
            let mut body = vec![0; length];
            let _ = reader.read_exact(&mut body);
            let sent: serde_json::Value = serde_json::from_slice(&body).unwrap_or_default();
            let key = sent["key"].as_str().unwrap_or_default().to_owned();
            seen.lock().unwrap().push(key.clone());
            let answer = if key == stuck {
                "HTTP/1.1 503 Service Unavailable\r\ncontent-length: 4\r\nconnection: close\r\n\r\nbusy"
                    .to_owned()
            } else {
                let status = serde_json::json!({
                    "key": key, "kind": sent["kind"], "name": sent["name"],
                    "state": "waiting", "at": 1
                })
                .to_string();
                format!(
                    "HTTP/1.1 200 OK\r\ncontent-type: application/json\r\ncontent-length: {}\r\nconnection: close\r\n\r\n{status}",
                    status.len()
                )
            };
            let _ = reader.get_mut().write_all(answer.as_bytes());
        }
    });
    (hub, asked)
}

#[test]
fn a_proposal_the_hub_cant_take_waits_its_turn_and_holds_up_no_other() {
    let (_tmp, paths) = home();
    let note = |name: &str| mixtape_core::proposal::NewProposal {
        key: mixtape_client::memory_return::key("shop", &format!("{name}.md"), name.as_bytes()),
        kind: Kind::Note,
        name: name.to_owned(),
        files: vec![mixtape_core::proposal::File {
            path: format!("{name}.md"),
            content: base64::engine::general_purpose::STANDARD.encode(name),
            executable: false,
        }],
        base: None,
        found: format!("~/{name}.md"),
        project: None,
    };
    let (stuck, fine) = (note("stuck"), note("fine"));
    // The stuck one is older, so it goes first.
    outbox::queue(&paths.outbox, stuck.clone(), 1).unwrap();
    outbox::queue(&paths.outbox, fine.clone(), 2).unwrap();
    let (hub, asked) = proposals_hub(stuck.key.clone());
    let config = Config {
        hub,
        client_id: "c".into(),
        token: "t".into(),
        machine: "box".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: mixtape_client::config::CookiesConfig::default(),
        artifacts: mixtape_client::config::ArtifactsConfig::default(),
        board_remote_actions: false,
    };
    let mut backoff = outbox::Backoff::default();
    let t0 = std::time::Instant::now();
    let flushed = outbox::flush_with(&paths.outbox, &config, &mut backoff, t0);
    assert_eq!(flushed.sent.len(), 1, "the other one went: {flushed:?}");
    assert_eq!(flushed.sent[0].key, fine.key);
    assert!(flushed.later.is_some());
    assert_eq!(
        *asked.lock().unwrap(),
        [stuck.key.clone(), fine.key.clone()]
    );
    assert_eq!(
        outbox::list(&paths.outbox).len(),
        1,
        "the stuck one stays queued"
    );

    // The next passes, within its minute, don't ask the hub about it at all.
    for s in [1, 30, 59] {
        let at = t0 + std::time::Duration::from_secs(s);
        let flushed = outbox::flush_with(&paths.outbox, &config, &mut backoff, at);
        assert!(flushed.sent.is_empty() && flushed.later.is_none());
    }
    assert_eq!(asked.lock().unwrap().len(), 2);
    // After it, it is tried again, and then waits five minutes.
    let at = t0 + std::time::Duration::from_secs(61);
    let _ = outbox::flush_with(&paths.outbox, &config, &mut backoff, at);
    assert_eq!(asked.lock().unwrap().len(), 3);
    let _ = outbox::flush_with(
        &paths.outbox,
        &config,
        &mut backoff,
        at + std::time::Duration::from_secs(120),
    );
    assert_eq!(asked.lock().unwrap().len(), 3, "waits five minutes now");
    // A manual run (a fresh process) tries everything at once.
    let _ = outbox::flush(&paths.outbox, &config);
    assert_eq!(asked.lock().unwrap().len(), 4);
}
