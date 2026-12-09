//! mxtp swapping itself for a build the owner's passkey signed: the versioned layout,
//! the digest check before anything runs, the first-run check with automatic rollback, and
//! a pass that has nothing to do writing nothing (decision 0042).
// Builds are A, B, C and D, as the decision names them.
#![allow(clippy::many_single_char_names)]

mod common;

use std::cell::Cell;
use std::fs;
use std::io::Write;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::sync::Mutex;

use common::{HUB, Key, signed};
use mixtape_client::config::State;
use mixtape_client::self_update::{
    self, Layout, Outcome, RETRY_REFUSED_SECS, Request, Source, Status, UpdateState,
};
use mixtape_core::release::{ClientBuild, FORMAT, Manifest};
use sha2::{Digest, Sha256};

/// Tests here write programs and run them; one at a time, so no other test's fork holds a
/// program open for writing while it starts (ETXTBSY).
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

const NOW: u64 = 1_700_000_000;

fn sha(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    Sha256::digest(bytes)
        .iter()
        .fold(String::new(), |mut s, b| {
            let _ = write!(s, "{b:02x}");
            s
        })
}

fn build(bytes: &[u8]) -> ClientBuild {
    ClientBuild {
        sha256: sha(bytes),
        version: None,
    }
}

/// A stand-in mxtp: answers `--version` as `version` says, writes its arguments to
/// `mark` when run, and ends with `exit`.
fn program(name: &str, version: &str, mark: &Path, exit: u8) -> Vec<u8> {
    format!(
        "#!/bin/sh\n# {name}\nif [ \"$1\" = --version ]; then {version}; fi\necho \"{name} $*\" >> '{}'\nexit {exit}\n",
        mark.display()
    )
    .into_bytes()
}

fn answers() -> &'static str {
    "echo 'mxtp 9.9.9'; exit 0"
}

/// A hub serving `bytes` as the build, counting downloads.
struct Serves {
    bytes: Vec<u8>,
    asked: Cell<u32>,
}

impl Serves {
    fn new(bytes: &[u8]) -> Self {
        Self {
            bytes: bytes.to_vec(),
            asked: Cell::new(0),
        }
    }
}

impl Source for Serves {
    fn download(&self, _target: &str, out: &mut dyn Write, _limit: u64) -> Result<(), String> {
        self.asked.set(self.asked.get() + 1);
        out.write_all(&self.bytes).map_err(|e| e.to_string())
    }
}

struct Machine {
    _dir: tempfile::TempDir,
    home: PathBuf,
    layout: Layout,
    mark: PathBuf,
}

impl Machine {
    /// A home with the install script's plain `~/.local/bin/mxtp` (`running`).
    fn new(running: &[u8]) -> Self {
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().to_path_buf();
        let layout = Layout::new(&home);
        fs::create_dir_all(layout.bin_link.parent().unwrap()).unwrap();
        fs::write(&layout.bin_link, running).unwrap();
        fs::set_permissions(&layout.bin_link, fs::Permissions::from_mode(0o755)).unwrap();
        Self {
            mark: home.join("ran"),
            _dir: dir,
            home,
            layout,
        }
    }

    fn update(&self, expected: &ClientBuild, from: &Serves, now: u64) -> Outcome {
        let args = vec!["run".to_owned(), "--after-self-update".to_owned()];
        self_update::update(
            &Request {
                layout: &self.layout,
                target: "linux-x86_64",
                expected,
                child_args: &args,
                now,
            },
            from,
        )
    }

    fn ran(&self) -> String {
        fs::read_to_string(&self.mark).unwrap_or_default()
    }

    fn record(&self) -> UpdateState {
        UpdateState::load(&self.layout.state).expect("update-state.json")
    }

    /// Every path under the home, with a link's target or a file's digest, to show what a
    /// pass changed.
    fn footprint(&self) -> Vec<String> {
        let mut out = Vec::new();
        walk(&self.home, &self.home, &mut out);
        out.sort();
        out
    }
}

fn walk(root: &Path, dir: &Path, out: &mut Vec<String>) {
    for e in fs::read_dir(dir).unwrap().flatten() {
        let p = e.path();
        let rel = p.strip_prefix(root).unwrap().display().to_string();
        let meta = fs::symlink_metadata(&p).unwrap();
        if meta.is_symlink() {
            out.push(format!("{rel} -> {}", fs::read_link(&p).unwrap().display()));
        } else if meta.is_dir() {
            out.push(format!("{rel}/"));
            walk(root, &p, out);
        } else {
            out.push(format!("{rel} {}", sha(&fs::read(&p).unwrap())));
        }
    }
}

fn prefix(b: &ClientBuild) -> &str {
    &b.sha256[..16]
}

fn mode(path: &Path) -> u32 {
    fs::metadata(path).unwrap().permissions().mode() & 0o777
}

#[test]
fn a_signed_build_is_swapped_in_kept_beside_the_old_one_and_older_ones_pruned() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let a = b"#!/bin/sh\n# build A\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let b_bytes = program("B", answers(), &m.mark, 0);
    let b = build(&b_bytes);
    let hub = Serves::new(&b_bytes);

    let out = m.update(&b, &hub, NOW);
    assert_eq!(out, Outcome::Updated);
    assert_eq!(hub.asked.get(), 1);
    assert_eq!(
        m.ran(),
        "B run --after-self-update\n",
        "the new build ran the pass"
    );

    let new = m.layout.binary(prefix(&b));
    let old = m.layout.binary(&sha(&a)[..16]);
    assert_eq!(fs::read(&new).unwrap(), b_bytes);
    assert_eq!(
        fs::read(&old).unwrap(),
        a,
        "the running build is kept for rollback"
    );
    for bin in [&new, &old] {
        assert_eq!(mode(bin), 0o755);
        assert!(bin.with_file_name(".install-complete").is_file());
    }
    assert_eq!(
        fs::read_link(m.layout.current()).unwrap(),
        Path::new("versions").join(prefix(&b)).join("mxtp")
    );
    assert_eq!(
        fs::read_link(m.layout.previous()).unwrap(),
        Path::new("versions").join(&sha(&a)[..16]).join("mxtp")
    );
    assert_eq!(
        fs::read_link(&m.layout.bin_link).unwrap(),
        m.layout.current(),
        "~/.local/bin/mxtp now leads to current"
    );
    assert_eq!(fs::read(&m.layout.bin_link).unwrap(), b_bytes);
    let r = m.record();
    assert_eq!(r.status, Status::Ok);
    assert_eq!(
        (r.from_sha256.as_str(), r.target_sha256.as_str()),
        (sha(&a).as_str(), b.sha256.as_str())
    );
    assert_eq!(mode(&m.layout.state), 0o600);

    // The next signed build, from the build now running: A goes, B is the one kept.
    let c_bytes = program("C", answers(), &m.mark, 0);
    let c = build(&c_bytes);
    let out = m.update(&c, &Serves::new(&c_bytes), NOW);
    assert_eq!(out, Outcome::Updated);
    let mut kept: Vec<String> = fs::read_dir(m.layout.versions())
        .unwrap()
        .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
        .collect();
    kept.sort();
    let mut want = vec![prefix(&b).to_owned(), prefix(&c).to_owned()];
    want.sort();
    assert_eq!(kept, want, "only current and previous are kept");
    assert_eq!(fs::read(m.layout.previous()).unwrap(), b_bytes);
    assert_eq!(fs::read(m.layout.current()).unwrap(), c_bytes);
}

#[test]
fn a_download_that_isnt_the_signed_build_is_refused_and_nothing_runs_or_changes() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let a = b"#!/bin/sh\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let signed_bytes = program("B", answers(), &m.mark, 0);
    let b = build(&signed_bytes);
    let evil = program("EVIL", answers(), &m.mark, 0);
    let hub = Serves::new(&evil);
    let before = m.footprint();

    let Outcome::Problem(p) = m.update(&b, &hub, NOW) else {
        panic!("refused")
    };
    assert!(
        p.text.contains("isn't the one your passkey signed"),
        "{}",
        p.text
    );
    assert_eq!(
        p.kind,
        mixtape_core::distribution::ProblemKind::BuildRefused
    );
    assert_eq!(m.ran(), "", "nothing it sent ever ran");
    assert!(!m.layout.versions().join(prefix(&b)).exists());
    assert!(
        fs::symlink_metadata(&m.layout.bin_link).unwrap().is_file(),
        "nothing live changed"
    );
    assert_eq!(fs::read(&m.layout.bin_link).unwrap(), a);
    assert_eq!(
        fs::read_dir(m.layout.versions()).unwrap().count(),
        0,
        "no download left behind"
    );
    assert_eq!(m.record().status, Status::Refused);
    assert_ne!(m.footprint(), before);

    // Not downloaded again every minute; said the same way each pass.
    let after = m.footprint();
    assert_eq!(m.update(&b, &hub, NOW + 60), Outcome::Problem(p.clone()));
    assert_eq!(hub.asked.get(), 1);
    assert_eq!(m.footprint(), after, "a standing refusal writes nothing");
    // After a while the hub may serve the signed build again.
    let fixed = Serves::new(&signed_bytes);
    let out = m.update(&b, &fixed, NOW + RETRY_REFUSED_SECS);
    assert_eq!(out, Outcome::Updated);
}

#[test]
fn a_build_that_wont_start_is_never_swapped_in_and_not_tried_again() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let a = b"#!/bin/sh\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let broken = program("B", "exit 4", &m.mark, 0);
    let b = build(&broken);
    let hub = Serves::new(&broken);

    let Outcome::Problem(problem) = m.update(&b, &hub, NOW) else {
        panic!("refused")
    };
    assert_eq!(
        problem.kind,
        mixtape_core::distribution::ProblemKind::BuildRolledBack
    );
    let p = &problem.text;
    assert!(
        p.contains("didn't work here") && p.contains("didn't start"),
        "{p}"
    );
    assert_eq!(m.ran(), "", "it never ran a pass");
    assert!(
        !m.layout.versions().join(prefix(&b)).exists(),
        "the broken build is gone"
    );
    assert!(fs::symlink_metadata(&m.layout.bin_link).unwrap().is_file());
    assert!(fs::symlink_metadata(m.layout.current()).is_err());
    assert_eq!(m.record().status, Status::RolledBack);

    let after = m.footprint();
    assert_eq!(
        m.update(&b, &hub, NOW + 86_400),
        Outcome::Problem(problem.clone())
    );
    assert_eq!(hub.asked.get(), 1, "a broken build is tried once");
    assert_eq!(m.footprint(), after);
}

#[test]
fn a_build_whose_first_run_fails_is_rolled_back_to_the_previous_one() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let a = b"#!/bin/sh\n# build A\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let b_bytes = program("B", answers(), &m.mark, 0);
    let b = build(&b_bytes);
    assert_eq!(m.update(&b, &Serves::new(&b_bytes), NOW), Outcome::Updated);

    let c_bytes = program("C", answers(), &m.mark, 3);
    let c = build(&c_bytes);
    let hub = Serves::new(&c_bytes);
    let Outcome::Problem(problem) = m.update(&c, &hub, NOW) else {
        panic!("rolled back")
    };
    let p = &problem.text;
    assert!(
        p.contains(&c.sha256[..8]) && p.contains("went back to build"),
        "{p}"
    );
    assert!(p.contains(&b.sha256[..8]), "{p}");
    assert!(p.contains("exit status: 3"), "{p}");
    assert!(
        m.ran().ends_with("C run --after-self-update\n"),
        "{}",
        m.ran()
    );
    assert_eq!(
        fs::read(m.layout.current()).unwrap(),
        b_bytes,
        "current is B again"
    );
    assert_eq!(fs::read(&m.layout.bin_link).unwrap(), b_bytes);
    assert!(!m.layout.versions().join(prefix(&c)).exists());
    let r = m.record();
    assert_eq!(
        (r.status, r.target_sha256.as_str()),
        (Status::RolledBack, c.sha256.as_str())
    );

    // The next pass runs B, still named C: no download, no run, nothing written.
    let after = m.footprint();
    assert_eq!(
        m.update(&c, &hub, NOW + 60),
        Outcome::Problem(problem.clone())
    );
    assert_eq!(hub.asked.get(), 1);
    assert_eq!(m.footprint(), after);
    // A newer signed build is tried.
    let d_bytes = program("D", answers(), &m.mark, 0);
    let d = build(&d_bytes);
    assert_eq!(
        m.update(&d, &Serves::new(&d_bytes), NOW + 120),
        Outcome::Updated
    );
}

#[test]
fn the_signed_build_already_running_or_a_binary_from_elsewhere_writes_nothing() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let a = b"#!/bin/sh\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let hub = Serves::new(b"never asked");
    let before = m.footprint();
    assert_eq!(m.update(&build(&a), &hub, NOW), Outcome::Idle);
    assert_eq!(
        m.footprint(),
        before,
        "the signed build already runs: nothing written"
    );

    // An mxtp from a build folder or a package is someone else's to replace.
    let elsewhere = m.home.join("target/mxtp");
    fs::create_dir_all(elsewhere.parent().unwrap()).unwrap();
    fs::write(&elsewhere, &a).unwrap();
    fs::remove_file(&m.layout.bin_link).unwrap();
    std::os::unix::fs::symlink(&elsewhere, &m.layout.bin_link).unwrap();
    let linked_elsewhere = m.footprint();
    assert_eq!(m.update(&build(b"other"), &hub, NOW), Outcome::Idle);
    assert_eq!(m.footprint(), linked_elsewhere, "nothing was written");
    // And with no ~/.local/bin/mxtp at all.
    fs::remove_file(&m.layout.bin_link).unwrap();
    let none = m.footprint();
    assert_eq!(m.update(&build(b"other"), &hub, NOW), Outcome::Idle);
    assert_eq!(m.footprint(), none, "nothing was written");
    assert_eq!(hub.asked.get(), 0, "nothing was downloaded");
    assert!(!m.layout.lib.exists());
}

/// Only an update the owner's passkey signed names a build to act on; one that names none
/// for this machine changes nothing.
#[test]
fn only_the_owners_signed_update_names_the_build() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let Some(target) = self_update::this_target() else {
        return;
    };
    let key = Key::new(1, "laptop");
    let state = State {
        owner_keys: vec![key.owner()],
        ..State::default()
    };
    let a = b"#!/bin/sh\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let b_bytes = program("B", answers(), &m.mark, 0);
    let mut manifest = Manifest {
        format: FORMAT,
        number: 1,
        created: NOW,
        hub: HUB.into(),
        sources: Vec::new(),
        owner_keys: vec![key.owner()],
        projects: Vec::new(),
        delegations_not_before: None,
        client_builds: std::collections::BTreeMap::new(),
    };
    let args = vec!["run".to_owned(), "--after-self-update".to_owned()];
    let hub = Serves::new(&b_bytes);
    let consider = |m: &Machine, manifest: &Manifest, state: &State| {
        self_update::consider(
            &m.layout,
            HUB,
            state,
            &signed(manifest, &key),
            (&args, NOW),
            &hub,
        )
    };

    let before = m.footprint();
    assert_eq!(
        consider(&m, &manifest, &state),
        Outcome::Idle,
        "no builds named"
    );
    manifest.client_builds.insert(
        if target == "linux-aarch64" {
            "linux-x86_64"
        } else {
            "linux-aarch64"
        }
        .to_owned(),
        build(&b_bytes),
    );
    assert_eq!(
        consider(&m, &manifest, &state),
        Outcome::Idle,
        "none for this machine"
    );
    assert_eq!(m.footprint(), before);
    assert_eq!(hub.asked.get(), 0);

    // From a hub that isn't the one paired with: refused like the pass refuses it.
    manifest
        .client_builds
        .insert(target.to_owned(), build(&b_bytes));
    assert_eq!(
        self_update::consider(
            &m.layout,
            "https://other.example",
            &state,
            &signed(&manifest, &key),
            (&args, NOW),
            &hub,
        ),
        Outcome::Idle
    );
    // Signed by a key this machine doesn't trust.
    let stranger = Key::new(9, "stranger");
    assert_eq!(
        self_update::consider(
            &m.layout,
            HUB,
            &state,
            &signed(&manifest, &stranger),
            (&args, NOW),
            &hub,
        ),
        Outcome::Idle
    );
    assert_eq!(hub.asked.get(), 0);

    assert_eq!(consider(&m, &manifest, &state), Outcome::Updated);
    assert_eq!(m.ran(), "B run --after-self-update\n");
}

#[test]
fn post_swap_hook_runs_after_verified_swap_not_on_idle_or_failure() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let a = b"#!/bin/sh\n# build A\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let args = vec!["run".to_owned(), "--after-self-update".to_owned()];

    let calls = Cell::new(0u32);
    let seen_current_at_hook: std::cell::RefCell<Option<Vec<u8>>> = std::cell::RefCell::new(None);
    let run = |expected: &ClientBuild, from: &Serves, now: u64| {
        self_update::update_with_post_swap(
            &Request {
                layout: &m.layout,
                target: "linux-x86_64",
                expected,
                child_args: &args,
                now,
            },
            from,
            &|| {
                calls.set(calls.get() + 1);
                *seen_current_at_hook.borrow_mut() = fs::read(m.layout.current()).ok();
            },
        )
    };

    // 1. Idle (already on A): hook does NOT fire.
    assert_eq!(run(&build(&a), &Serves::new(&a), NOW), Outcome::Idle);
    assert_eq!(calls.get(), 0);

    // 2. Hash mismatch (Refused): hook does NOT fire.
    let b_bytes = program("B", answers(), &m.mark, 0);
    let b = build(&b_bytes);
    assert!(matches!(
        run(&b, &Serves::new(b"wrong bytes"), NOW),
        Outcome::Problem(_)
    ));
    assert_eq!(calls.get(), 0);

    // 3. First-run failure (RolledBack): hook does NOT fire.
    let bad_bytes = program("BAD", answers(), &m.mark, 7);
    assert!(matches!(
        run(
            &build(&bad_bytes),
            &Serves::new(&bad_bytes),
            NOW + RETRY_REFUSED_SECS
        ),
        Outcome::Problem(_)
    ));
    assert_eq!(calls.get(), 0);

    // 4. Verified swap to B: hook fires exactly ONCE, after `current` already points to B.
    assert_eq!(
        run(&b, &Serves::new(&b_bytes), NOW + RETRY_REFUSED_SECS),
        Outcome::Updated
    );
    assert_eq!(calls.get(), 1);
    assert_eq!(
        seen_current_at_hook.borrow().as_deref(),
        Some(b_bytes.as_slice()),
        "`current` must already point to the new binary when the post-swap restart hook runs"
    );
}

#[test]
fn post_swap_hook_runs_once_when_interrupted_pending_swap_settles() {
    let _one = ONE_AT_A_TIME.lock().unwrap();
    let a = b"#!/bin/sh\n# build A\nexit 0\n".to_vec();
    let m = Machine::new(&a);
    let args = vec!["run".to_owned(), "--after-self-update".to_owned()];

    let b_bytes = program("B", answers(), &m.mark, 0);
    let b = build(&b_bytes);
    assert_eq!(m.update(&b, &Serves::new(&b_bytes), NOW), Outcome::Updated);

    // Simulate a swap whose first run was interrupted while Pending.
    let pending = UpdateState {
        from_sha256: sha(&a),
        target_sha256: b.sha256.clone(),
        status: Status::Pending,
        detail: None,
        at: None,
    };
    fs::write(&m.layout.state, serde_json::to_vec(&pending).unwrap()).unwrap();

    let calls = Cell::new(0u32);
    let run = |now: u64| {
        self_update::update_with_post_swap(
            &Request {
                layout: &m.layout,
                target: "linux-x86_64",
                expected: &b,
                child_args: &args,
                now,
            },
            &Serves::new(&b_bytes),
            &|| calls.set(calls.get() + 1),
        )
    };

    assert_eq!(run(NOW + 60), Outcome::Idle);
    assert_eq!(calls.get(), 1);
    assert_eq!(m.record().status, Status::Ok);

    // Subsequent idle pass does NOT fire hook again.
    assert_eq!(run(NOW + 120), Outcome::Idle);
    assert_eq!(calls.get(), 1);
}
