//! `mixtaped daemon` remembers, in memory only, which of Mixtape's copies stood still since
//! git last checked them in full; an idle pass of the update already applied then runs no
//! git for those copies. Any change at all (an edit, a chmod, a new, removed or linked file,
//! `HEAD`, the index, a newer update) is checked in full again, keeping first whatever
//! changed, exactly as every pass did before.

use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use crate::common::{Key, World, git, harness_files, signed, snapshot};
use mixtape_client::clock::Clock;
use mixtape_client::pass::{self, Fetched, Pass};
use mixtape_client::sources::NoHub;
use mixtape_client::warm::Warm;
use mixtape_core::release::SignedRelease;

/// A pass as `mixtaped daemon` runs it, keeping the resulting state.
fn warm_run(w: &mut World, release: &SignedRelease, warm: &mut Warm) -> Pass {
    let pass = pass::run_warm(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Release(Box::new(release.clone())),
        &NoHub,
        (false, Clock::at(1)),
        warm,
    );
    w.state = pass.state.clone();
    pass
}

/// Update 1 applied, and a daemon that has since checked both copies in full once.
fn settled(key: &Key) -> (World, SignedRelease, Warm) {
    let mut w = World::new(key);
    w.apply(1, key);
    let release = signed(&w.manifest(1, &[key]), key);
    let mut warm = Warm::daemon().trusting_fresh_stamps();
    let p = warm_run(&mut w, &release, &mut warm);
    assert!(!p.failed, "{:?}", p.problems);
    assert_eq!(
        warm.copies_taken_unchanged(),
        0,
        "the first pass checks in full"
    );
    assert_eq!(warm.copies_remembered(), 2, "both copies stood still");
    (w, release, warm)
}

#[test]
fn an_idle_pass_takes_copies_that_stood_still_as_they_are() {
    let key = Key::new(1, "Laptop");
    let (mut w, release, mut warm) = settled(&key);
    let home = harness_files(&w);
    let copies = snapshot(&w.paths.sources);
    for n in 1..=3 {
        let p = warm_run(&mut w, &release, &mut warm);
        assert!(!p.failed, "{:?}", p.problems);
        assert!(
            p.lines.is_empty(),
            "an idle pass says nothing: {:?}",
            p.lines
        );
        assert_eq!(warm.copies_taken_unchanged(), 2 * n);
    }
    assert_eq!(harness_files(&w), home, "nothing of the agents' changed");
    assert_eq!(snapshot(&w.paths.sources), copies, "nor of the copies");
    // The plan is still made every pass: a link removed by hand is put back at once.
    let link = w.home().join(".claude/skills/gamma");
    let target = fs::read_link(&link).unwrap();
    fs::remove_file(&link).unwrap();
    let p = warm_run(&mut w, &release, &mut warm);
    assert!(!p.failed, "{:?}", p.problems);
    assert_eq!(fs::read_link(&link).unwrap(), target);
}

/// The real `git` on PATH.
fn real_git() -> PathBuf {
    std::env::split_paths(&std::env::var_os("PATH").unwrap())
        .map(|d| d.join("git"))
        .find(|g| g.is_file())
        .expect("git on PATH")
}

#[test]
fn an_idle_pass_runs_no_git_for_its_copies() {
    let Some(log) = std::env::var_os("MIXTAPE_TEST_GIT_LOG").map(PathBuf::from) else {
        // Runs this same test again in a child whose `git` notes each run it makes.
        let shim = tempfile::tempdir().unwrap();
        let log = shim.path().join("git.log");
        let git = shim.path().join("git");
        fs::write(
            &git,
            format!(
                "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$MIXTAPE_TEST_GIT_LOG\"\nexec '{}' \"$@\"\n",
                real_git().display()
            ),
        )
        .unwrap();
        fs::set_permissions(&git, fs::Permissions::from_mode(0o755)).unwrap();
        let path = std::env::join_paths(
            std::iter::once(shim.path().to_path_buf())
                .chain(std::env::split_paths(&std::env::var_os("PATH").unwrap())),
        )
        .unwrap();
        let out = Command::new(std::env::current_exe().unwrap())
            .args([
                "--exact",
                "suite::warm::an_idle_pass_runs_no_git_for_its_copies",
                "--nocapture",
                "--test-threads=1",
            ])
            .env("PATH", path)
            .env("MIXTAPE_TEST_GIT_LOG", &log)
            .output()
            .unwrap();
        let said = String::from_utf8_lossy(&out.stdout).into_owned()
            + &String::from_utf8_lossy(&out.stderr);
        assert!(out.status.success(), "{said}");
        assert!(said.contains("1 passed"), "the child ran the test: {said}");
        assert!(
            fs::read_to_string(&log).is_ok_and(|t| t.contains("status")),
            "the shim saw git"
        );
        return;
    };
    let runs = || -> Vec<String> {
        fs::read_to_string(&log)
            .unwrap_or_default()
            .lines()
            .map(str::to_owned)
            .collect()
    };
    let key = Key::new(1, "Laptop");
    let (mut w, release, mut warm) = settled(&key);

    // An idle pass as a one-shot `mixtaped run` makes it, for comparison.
    let before = runs().len();
    let p = w.run(&release, false);
    assert!(!p.failed, "{:?}", p.problems);
    let cold: Vec<String> = runs()[before..].to_vec();

    let before = runs().len();
    let p = warm_run(&mut w, &release, &mut warm);
    assert!(!p.failed, "{:?}", p.problems);
    let warm_runs: Vec<String> = runs()[before..].to_vec();
    eprintln!(
        "git runs in an idle pass: {} one-shot, {} warm: {warm_runs:?}",
        cold.len(),
        warm_runs.len()
    );
    for kind in ["status", "ls-files", "checkout", "update-ref", "cat-file"] {
        assert!(
            !warm_runs.iter().any(|r| r.contains(kind)),
            "no `git {kind}` for a copy that stood still: {warm_runs:?}"
        );
    }
    // What is left is reading the pinned tree once to hold hooks and definitions to it.
    assert!(warm_runs.len() <= 3, "{warm_runs:?}");
    assert!(
        cold.iter().any(|r| r.contains("status")),
        "a one-shot pass still checks every copy in full: {cold:?}"
    );
    assert!(
        !cold.iter().any(|r| r.starts_with("cat-file -s")),
        "hooks are held to the tree's blob ids, not read back one by one: {cold:?}"
    );
}

/// Unlocks `rel` in the knowledge copy (and its folder) as a person could.
fn unlock(w: &World, rel: &str) -> PathBuf {
    let path = w.copy("knowledge").join(rel);
    if let Some(dir) = path.parent() {
        fs::set_permissions(dir, fs::Permissions::from_mode(0o755)).unwrap();
    }
    if fs::symlink_metadata(&path).is_ok_and(|m| m.is_file()) {
        fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();
    }
    path
}

/// After `change` to the knowledge copy, the next pass checks it in full (the public
/// skills copy, untouched, is still taken as it is), and `then` sees what that did.
fn falls_back(change: impl FnOnce(&World), then: impl FnOnce(&World, &Pass)) {
    let key = Key::new(1, "Laptop");
    let (mut w, release, mut warm) = settled(&key);
    change(&w);
    let taken = warm.copies_taken_unchanged();
    let p = warm_run(&mut w, &release, &mut warm);
    assert_eq!(
        warm.copies_taken_unchanged() - taken,
        1,
        "only the untouched copy is taken as it is: {:?} {:?}",
        p.lines,
        p.problems
    );
    then(&w, &p);
}

const GAMMA: &str = "skills/gamma/SKILL.md";

fn read_only(path: &Path) -> bool {
    fs::symlink_metadata(path).unwrap().permissions().mode() & 0o222 == 0
}

#[test]
fn an_edit_is_kept_and_put_right() {
    falls_back(
        |w| fs::write(unlock(w, GAMMA), "mine\n").unwrap(),
        |w, p| {
            assert!(!p.failed, "{:?}", p.problems);
            assert_eq!(p.report.kept.len(), 1, "{:?}", p.report.kept);
            assert!(p.report.kept[0].original.ends_with(GAMMA));
            let path = w.copy("knowledge").join(GAMMA);
            assert_eq!(
                fs::read_to_string(&path).unwrap(),
                "---\nname: gamma\n---\n"
            );
            assert!(read_only(&path));
        },
    );
}

#[test]
fn a_chmod_alone_is_seen_and_locked_again() {
    falls_back(
        |w| {
            let path = w.copy("knowledge").join(GAMMA);
            fs::set_permissions(path, fs::Permissions::from_mode(0o644)).unwrap();
        },
        |w, p| {
            assert!(!p.failed, "{:?}", p.problems);
            assert!(read_only(&w.copy("knowledge").join(GAMMA)));
        },
    );
}

#[test]
fn a_new_file_is_kept_and_taken_out() {
    falls_back(
        |w| fs::write(unlock(w, "skills/gamma/notes.md"), "notes\n").unwrap(),
        |w, p| {
            assert!(!p.failed, "{:?}", p.problems);
            assert!(
                p.report
                    .kept
                    .iter()
                    .any(|k| k.original.ends_with("notes.md")),
                "{:?}",
                p.report.kept
            );
            assert!(!w.copy("knowledge/skills/gamma/notes.md").exists());
        },
    );
}

#[test]
fn a_removed_file_comes_back() {
    falls_back(
        |w| fs::remove_file(unlock(w, GAMMA)).unwrap(),
        |w, p| {
            assert!(!p.failed, "{:?}", p.problems);
            assert!(w.copy("knowledge").join(GAMMA).is_file());
        },
    );
}

#[test]
fn a_planted_link_is_refused_as_before() {
    falls_back(
        |w| symlink("/etc", unlock(w, "skills/gamma/evil")).unwrap(),
        |_, p| {
            assert!(p.failed);
            assert!(
                p.problems
                    .iter()
                    .any(|m| m.contains("skills/gamma/evil is a link or a special file")),
                "{:?}",
                p.problems
            );
        },
    );
}

#[test]
fn head_moved_to_a_branch_is_checked_out_detached_again() {
    falls_back(
        |w| {
            git(&w.copy("knowledge"), &["switch", "--quiet", "-c", "mine"]);
        },
        |w, p| {
            assert!(!p.failed, "{:?}", p.problems);
            let head = fs::read_to_string(w.copy("knowledge/.git/HEAD")).unwrap();
            assert!(!head.starts_with("ref:"), "detached again: {head}");
        },
    );
}

#[test]
fn an_entry_hidden_in_the_index_is_seen_and_cleared() {
    falls_back(
        |w| {
            git(
                &w.copy("knowledge"),
                &["update-index", "--assume-unchanged", GAMMA],
            );
        },
        |w, p| {
            assert!(!p.failed, "{:?}", p.problems);
            let flags = git(&w.copy("knowledge"), &["ls-files", "-v", GAMMA]);
            assert!(flags.starts_with('H'), "no longer hidden: {flags}");
        },
    );
}

#[test]
fn an_edit_hidden_in_the_index_is_kept_too() {
    falls_back(
        |w| {
            git(
                &w.copy("knowledge"),
                &["update-index", "--assume-unchanged", GAMMA],
            );
            fs::write(unlock(w, GAMMA), "hidden\n").unwrap();
        },
        |w, p| {
            assert!(!p.failed, "{:?}", p.problems);
            assert!(
                p.report.kept.iter().any(|k| k.original.ends_with(GAMMA)),
                "{:?}",
                p.report.kept
            );
            assert_eq!(
                fs::read_to_string(w.copy("knowledge").join(GAMMA)).unwrap(),
                "---\nname: gamma\n---\n"
            );
        },
    );
}

#[test]
fn a_newer_update_is_checked_in_full() {
    let key = Key::new(1, "Laptop");
    let (mut w, _, mut warm) = settled(&key);
    w.change_knowledge(&[(
        "skills/gamma/SKILL.md",
        Some("---\nname: gamma\n---\nNew.\n"),
    )]);
    let release = signed(&w.manifest(2, &[&key]), &key);
    let taken = warm.copies_taken_unchanged();
    let p = warm_run(&mut w, &release, &mut warm);
    assert!(!p.failed, "{:?}", p.problems);
    assert_eq!(
        warm.copies_taken_unchanged(),
        taken,
        "nothing taken as it was"
    );
    assert_eq!(w.state.last_applied, Some(2));
    assert!(
        fs::read_to_string(w.copy("knowledge").join(GAMMA))
            .unwrap()
            .contains("New.")
    );
}

#[test]
fn every_so_often_a_copy_is_checked_in_full_whatever_its_stamp() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let release = signed(&w.manifest(1, &[&key]), &key);
    let mut warm = Warm::every(Duration::ZERO).trusting_fresh_stamps();
    for _ in 0..3 {
        let p = warm_run(&mut w, &release, &mut warm);
        assert!(!p.failed, "{:?}", p.problems);
    }
    assert_eq!(warm.copies_taken_unchanged(), 0);
}

#[test]
fn a_one_shot_run_remembers_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let release = signed(&w.manifest(1, &[&key]), &key);
    let mut warm = Warm::cold();
    for _ in 0..2 {
        assert!(!warm_run(&mut w, &release, &mut warm).failed);
    }
    assert_eq!(warm.copies_remembered(), 0);
    assert_eq!(warm.copies_taken_unchanged(), 0);
}

#[test]
fn a_copy_changed_within_the_last_seconds_isnt_remembered() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let release = signed(&w.manifest(1, &[&key]), &key);
    // As the daemon runs, a moment after something touched a file in each copy: too new
    // to trust its stamp yet (a change in the same tick of the file system's clock could
    // leave it as it was).
    for copy in ["knowledge/AGENTS.md", "public-skills/beta/SKILL.md"] {
        let path = w.copy(copy);
        let mode = fs::metadata(&path).unwrap().permissions();
        fs::set_permissions(&path, mode).unwrap();
    }
    let mut warm = Warm::daemon();
    assert!(!warm_run(&mut w, &release, &mut warm).failed);
    assert_eq!(warm.copies_remembered(), 0);
}
