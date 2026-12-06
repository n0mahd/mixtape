//! mixtaped runs every minute. A standing problem goes to the hub in every report but is
//! printed (to the journal, or `~/Library/Logs/mixtaped.log` on a Mac) only when the set of
//! problems changes, so the log doesn't grow by the same lines every minute.

mod common;

use std::process::Command;

use common::{Key, World};
use mixtape_client::pass::{self, Fetched, Said};
use mixtape_client::sources::NoHub;

fn unreachable(w: &mut World, why: &str, dry_run: bool) -> Run {
    let p = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Unreachable(why.into()),
        &NoHub,
        dry_run,
        1,
    );
    w.state = p.state.clone();
    said(w, p, dry_run)
}

/// A pass, with what `mixtaped run` decides to print of its problems after it.
struct Run {
    pass: pass::Pass,
    said: Said,
}

fn said(w: &World, pass: pass::Pass, dry_run: bool) -> Run {
    let said = pass::said(&w.paths, &pass.problems, dry_run);
    Run { pass, said }
}

#[test]
fn a_standing_problem_is_said_once_and_reported_every_pass() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let mut said = Vec::new();
    for _ in 0..10 {
        let p = unreachable(&mut w, "connection refused", false);
        assert!(
            p.pass
                .report
                .problems
                .iter()
                .any(|m| m.contains("couldn't reach the hub (connection refused)")),
            "every report carries it: {:?}",
            p.pass.report.problems
        );
        said.push(p.said);
    }
    assert_eq!(said[0], Said::Changed, "said the first time");
    assert!(
        said[1..].iter().all(|s| *s == Said::Unchanged),
        "not said again: {said:?}"
    );

    // A look always shows every problem, and doesn't change what the timer said.
    assert_eq!(
        unreachable(&mut w, "connection refused", true).said,
        Said::Changed
    );
    assert_eq!(
        unreachable(&mut w, "connection refused", false).said,
        Said::Unchanged
    );

    // A different problem is said.
    assert_eq!(unreachable(&mut w, "timed out", false).said, Said::Changed);
    assert_eq!(
        unreachable(&mut w, "timed out", false).said,
        Said::Unchanged
    );

    // Once nothing is wrong it says so once, then nothing.
    assert_eq!(nothing(&mut w).said, Said::Cleared);
    assert!(
        !w.paths.state.with_file_name("problems-said.json").exists(),
        "no problems, nothing kept"
    );
    assert_eq!(nothing(&mut w).said, Said::Unchanged);
}

/// A pass whose hub has no update yet: no problems at all.
fn nothing(w: &mut World) -> Run {
    let p = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Nothing,
        &NoHub,
        false,
        1,
    );
    assert_eq!(p.problems, Vec::<String>::new());
    said(w, p, false)
}

#[test]
fn the_kept_list_is_private_and_a_clean_start_says_nothing() {
    use std::os::unix::fs::PermissionsExt as _;
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    assert_eq!(nothing(&mut w).said, Said::Unchanged);
    assert_eq!(unreachable(&mut w, "down", false).said, Said::Changed);
    let file = w.paths.state.with_file_name("problems-said.json");
    assert_eq!(
        std::fs::metadata(&file).unwrap().permissions().mode() & 0o777,
        0o600
    );
}

/// The real binary, run ten times against a hub that can't be reached: the problem is
/// printed once, and `--dry-run` and `status` print it every time.
#[test]
fn the_timers_run_prints_a_standing_problem_once() {
    let home = tempfile::tempdir().unwrap();
    let paths = mixtape_client::config::Paths::new(home.path());
    mixtape_client::config::Config {
        // Nothing listens on port 1.
        hub: "https://127.0.0.1:1".into(),
        client_id: "c1".into(),
        token: "t".into(),
        machine: "box".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: mixtape_client::config::CookiesConfig::default(),
        artifacts: mixtape_client::config::ArtifactsConfig::default(),
    }
    .save(&paths.config)
    .unwrap();
    mixtape_client::config::State {
        owner_keys: vec![Key::new(1, "Laptop").owner()],
        ..Default::default()
    }
    .save(&paths.state)
    .unwrap();
    let mixtaped = |args: &[&str]| {
        let out = Command::new(env!("CARGO_BIN_EXE_mixtaped"))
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
        log += &mixtaped(&["run"]);
    }
    assert_eq!(
        log.matches("problem: couldn't reach the hub").count(),
        1,
        "{log}"
    );
    for _ in 0..2 {
        assert!(mixtaped(&["run", "--dry-run"]).contains("problem: couldn't reach the hub"));
        assert!(mixtaped(&["status"]).contains("problem: couldn't reach the hub"));
    }
    assert!(
        !mixtaped(&["run"]).contains("problem:"),
        "a look changes nothing"
    );
}

/// An outage seen through the network library: the same cause reads the same every run
/// whatever the library's own words were, so the timer says it once; the time it began is
/// written once; and every report carries it with its kind.
#[test]
fn an_outage_is_said_once_per_cause_and_its_start_is_written_once() {
    use mixtape_client::http::Unreachable;
    use mixtape_core::distribution::{ContactError, NetErrorKind, PROTOCOL_VERSION, ProblemKind};

    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let down = |w: &mut World, cause: NetErrorKind, words: &str, run: u64| {
        let p = pass::run(
            &w.paths,
            &w.config,
            &w.state,
            Fetched::Unreachable(Unreachable {
                cause,
                said: words.to_owned(),
                // What the library says can change every run (an address, a port).
                detail: Some(format!("error sending request: attempt {run}")),
            }),
            &NoHub,
            false,
            run,
        );
        let wrote = p.state != w.state;
        w.state = p.state.clone();
        (said(w, p, false), wrote)
    };

    let mut prints = 0;
    let mut writes = 0;
    for run in 10..20 {
        let (r, wrote) = down(&mut w, NetErrorKind::Tls, "the TLS connection failed", run);
        prints += usize::from(r.said != Said::Unchanged);
        writes += usize::from(wrote);
        let item = &r.pass.report.problem_items[0];
        assert_eq!(
            item.kind,
            ProblemKind::HubUnreachable {
                cause: NetErrorKind::Tls
            }
        );
        assert_eq!(r.pass.report.protocol_version, Some(PROTOCOL_VERSION));
        assert!(r.pass.report.client_version.is_some());
        assert!(r.pass.detail.is_some());
    }
    assert_eq!(prints, 1, "said once through the whole outage");
    assert_eq!(writes, 1, "state.json written once, when it began");
    assert_eq!(
        w.state.last_contact_error,
        Some(ContactError {
            at: 10,
            kind: NetErrorKind::Tls
        })
    );

    // Another cause is news: said, and the run of failures is counted from it.
    let (r, wrote) = down(
        &mut w,
        NetErrorKind::Dns,
        "its name doesn't resolve (DNS)",
        30,
    );
    assert_eq!(r.said, Said::Changed);
    assert!(wrote);
    assert_eq!(
        w.state.last_contact_error,
        Some(ContactError {
            at: 30,
            kind: NetErrorKind::Dns
        })
    );
    let (r, wrote) = down(
        &mut w,
        NetErrorKind::Dns,
        "its name doesn't resolve (DNS)",
        31,
    );
    assert_eq!(r.said, Said::Unchanged);
    assert!(!wrote);

    // Back again: the report the hub gets carries the outage, once.
    let p = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Nothing,
        &NoHub,
        false,
        40,
    );
    assert_eq!(
        p.report.last_contact_error,
        Some(ContactError {
            at: 30,
            kind: NetErrorKind::Dns
        })
    );
}
