//! Nothing is lost when an update of one of Mixtape's copies meets the unusual: a save at
//! any step of the checkout, entries git was told to hide, a failure part way, a crash
//! followed by a pass that can't reach the hub, a copy an older mixtaped made, a copy partly
//! removed by hand, and a clock that jumps. Tests that need a save or a failure at one
//! exact git step run again in a child process whose `git` is a wrapper doing it.

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::{Duration, SystemTime};

use crate::common::{Key, World, git, signed};
use mixtape_client::pass::{self, Fetched};

fn kept_holding(dir: &Path, needle: &[u8]) -> Vec<PathBuf> {
    let mut out = Vec::new();
    let mut stack = vec![dir.to_path_buf()];
    while let Some(d) = stack.pop() {
        for e in fs::read_dir(&d).into_iter().flatten().flatten() {
            let p = e.path();
            let m = fs::symlink_metadata(&p).unwrap();
            if m.is_dir() {
                stack.push(p);
            } else if m.is_file()
                && m.len() == needle.len() as u64
                && fs::read(&p).is_ok_and(|b| b == needle)
            {
                out.push(p);
            }
        }
    }
    out
}

fn writable(path: &Path) {
    let mode = fs::metadata(path).unwrap().permissions().mode();
    fs::set_permissions(path, fs::Permissions::from_mode(mode | 0o200)).unwrap();
}

fn said(pass: &pass::Pass) -> String {
    [&pass.lines, &pass.problems, &pass.summary]
        .into_iter()
        .flatten()
        .cloned()
        .collect::<Vec<_>>()
        .join("\n")
}

fn bump(w: &mut World, n: u64) {
    w.change_knowledge(&[(
        "skills/alpha/SKILL.md",
        Some(&format!("---\nname: alpha\n---\nv{n}\n")),
    )]);
}

// ------------------------------------------------------------ one exact git step

/// Runs the ignored test `name` of this binary again in a child process whose `git` runs
/// `$MIXTAPE_STEP_DIR/hook` once, before the first git command naming one of the words in
/// `$MIXTAPE_STEP_DIR/on`, after the child writes `$MIXTAPE_STEP_DIR/arm`.
fn at_git_step(name: &str) {
    let dir = tempfile::tempdir().unwrap();
    let real = Command::new("sh")
        .args(["-c", "command -v git"])
        .output()
        .unwrap();
    let real = String::from_utf8(real.stdout).unwrap();
    let bin = dir.path().join("bin");
    fs::create_dir_all(&bin).unwrap();
    let wrapper = format!(
        "#!/bin/sh\nd=\"$MIXTAPE_STEP_DIR\"\nif [ -e \"$d/arm\" ]; then\n  for a in \"$@\"; do\n    \
         if grep -qxF -- \"$a\" \"$d/on\"; then rm -f \"$d/arm\"; sh \"$d/hook\" >&2; break; fi\n  \
         done\nfi\nexec {} \"$@\"\n",
        real.trim()
    );
    fs::write(bin.join("git"), wrapper).unwrap();
    fs::set_permissions(bin.join("git"), fs::Permissions::from_mode(0o755)).unwrap();
    let path = format!(
        "{}:{}",
        bin.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let exact = format!("suite::kept_through_failures::{name}");
    let out = Command::new(std::env::current_exe().unwrap())
        .args([
            exact.as_str(),
            "--exact",
            "--ignored",
            "--nocapture",
            "--test-threads=1",
        ])
        .env("PATH", path)
        .env("MIXTAPE_STEP_DIR", dir.path())
        .output()
        .unwrap();
    let text = format!(
        "{}{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
    assert!(out.status.success() && text.contains("1 passed"), "{text}");
    assert!(
        !dir.path().join("arm").exists(),
        "the step never came: {text}"
    );
}

/// In the child: the step to act at, and what to do there, armed for the next git command.
fn arm(on: &[&str], hook: &str) -> Option<PathBuf> {
    let dir = PathBuf::from(std::env::var_os("MIXTAPE_STEP_DIR")?);
    fs::write(dir.join("on"), on.join("\n") + "\n").unwrap();
    fs::write(dir.join("hook"), hook).unwrap();
    fs::write(dir.join("arm"), "").unwrap();
    Some(dir)
}

/// M1: a save made through a link while the fresh tree is checked out stays.
#[test]
fn a_save_during_the_checkout_is_never_cleaned_away() {
    at_git_step("in_child_a_save_during_the_checkout");
}

#[test]
#[ignore = "run by a_save_during_the_checkout_is_never_cleaned_away"]
fn in_child_a_save_during_the_checkout() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    let target = w.home().join(".claude/skills/gamma/agent-notes.md");
    // Right after the new tree's files are written, before anything else git runs.
    let hook = format!("printf 'SAVED MID-UPDATE\\n' > '{}'", target.display());
    if arm(&["clean", "update-ref"], &hook).is_none() {
        return;
    }
    w.apply(2, &key);
    w.apply(2, &key);
    let still = fs::read(&target).is_ok_and(|b| b == b"SAVED MID-UPDATE\n");
    assert!(
        still || !kept_holding(&w.paths.replaced, b"SAVED MID-UPDATE\n").is_empty(),
        "the save is gone"
    );
}

/// M3: a failure after the new tree was checked out leaves the copy as it was, HEAD and
/// index included, so the next pass keeps nothing that isn't an edit.
#[test]
fn a_failure_after_the_checkout_rolls_head_and_index_back() {
    at_git_step("in_child_a_failure_after_the_checkout");
}

#[test]
#[ignore = "run by a_failure_after_the_checkout_rolls_head_and_index_back"]
fn in_child_a_failure_after_the_checkout() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    // Recording the checked-out commit fails: its ref is locked at that moment.
    let lock = w.copy("knowledge/.git/refs/mixtape/applied.lock");
    let hook = format!(
        "mkdir -p '{}' && : > '{}'",
        lock.parent().unwrap().display(),
        lock.display()
    );
    if arm(&["update-ref"], &hook).is_none() {
        return;
    }
    let failed = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(failed.failed, "{}", said(&failed));
    fs::remove_file(&lock).unwrap();
    let pass = w.apply(2, &key);
    assert_eq!(
        pass.report.kept,
        [],
        "nothing kept that wasn't an edit: {}",
        said(&pass)
    );
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\nv2\n"
    );
}

/// L2: a save into the old tree after it was compared (someone made a folder writable and
/// works in it) is kept before the old tree goes.
#[test]
fn a_late_save_into_the_old_tree_is_kept() {
    at_git_step("in_child_a_late_save_into_the_old_tree");
}

#[test]
#[ignore = "run by a_late_save_into_the_old_tree_is_kept"]
fn in_child_a_late_save_into_the_old_tree() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let gamma = w.copy("knowledge/skills/gamma");
    writable(&gamma);
    fs::write(gamma.join("first.md"), "FIRST\n").unwrap();
    let hook = format!(
        "for d in '{}'/.knowledge.mixtape-*/skills/gamma; do printf 'LATE SAVE\\n' > \"$d/late.md\"; done",
        w.paths.sources.display()
    );
    if arm(&["checkout"], &hook).is_none() {
        return;
    }
    bump(&mut w, 2);
    w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert_eq!(kept_holding(&w.paths.replaced, b"FIRST\n").len(), 1);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"LATE SAVE\n").len(),
        1,
        "the late save is kept"
    );
}

// ------------------------------------------------------------ the rest

/// M2: an edit to a file git was told to assume unchanged is kept.
#[test]
fn an_edit_git_was_told_to_ignore_is_kept() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    git(&link, &["update-index", "--assume-unchanged", "SKILL.md"]);
    writable(&skill);
    fs::write(&skill, "ASSUMED EDIT\n").unwrap();
    bump(&mut w, 2);
    let pass = w.apply(2, &key);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"ASSUMED EDIT\n").len(),
        1,
        "{}",
        said(&pass)
    );
    assert_eq!(
        fs::read_to_string(&skill).unwrap(),
        "---\nname: gamma\n---\n"
    );
}

/// M2: an edit to a skip-worktree file is kept, and the skill is whole again afterwards.
#[test]
fn an_edit_to_a_skip_worktree_file_is_kept_and_the_skill_comes_back() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    git(&link, &["update-index", "--skip-worktree", "SKILL.md"]);
    writable(&skill);
    fs::write(&skill, "SKIPPED EDIT\n").unwrap();
    for n in 2..4 {
        bump(&mut w, n);
        w.apply(n, &key);
    }
    assert_eq!(kept_holding(&w.paths.replaced, b"SKIPPED EDIT\n").len(), 1);
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/gamma/SKILL.md")).unwrap(),
        "---\nname: gamma\n---\n"
    );
}

/// M3: a lock a crash left on the recorded-commit ref doesn't block later updates.
#[test]
fn a_stale_lock_on_a_ref_is_cleared() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let lock = w.copy("knowledge/.git/refs/mixtape/applied.lock");
    fs::create_dir_all(lock.parent().unwrap()).unwrap();
    fs::write(&lock, "").unwrap();
    let long_ago = SystemTime::now() - Duration::from_secs(3600);
    fs::File::options()
        .write(true)
        .open(&lock)
        .unwrap()
        .set_modified(long_ago)
        .unwrap();
    bump(&mut w, 2);
    let pass = w.apply(2, &key);
    assert_eq!(pass.report.kept, [], "{}", said(&pass));
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\nv2\n"
    );
}

/// M4: after a crash with the copy moved aside, a pass that can't reach the hub puts it
/// back, so agents' links work again.
#[test]
fn an_interrupted_update_is_put_back_while_the_hub_is_unreachable() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let copy = w.copy("knowledge");
    writable(&copy);
    fs::rename(&copy, w.paths.sources.join(".knowledge.mixtape-99999-0")).unwrap();
    let offline = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Unreachable("offline".into()),
        &mixtape_client::sources::NoHub,
        false,
        1,
    );
    assert!(
        fs::read(w.home().join(".claude/skills/alpha/SKILL.md")).is_ok(),
        "{}",
        said(&offline)
    );
}

/// A copy an older mixtaped made records no commit; a commit made in it since its last
/// update is still kept.
#[test]
fn a_commit_in_a_copy_an_older_mixtaped_made_is_kept() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    git(
        &w.copy("knowledge"),
        &["update-ref", "-d", "refs/mixtape/applied"],
    );
    writable(&skill);
    fs::write(&skill, "OLD-VERSION COMMIT\n").unwrap();
    git(&link, &["commit", "-qam", "mine"]);
    bump(&mut w, 2);
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"OLD-VERSION COMMIT\n").len(),
        1,
        "{}",
        said(&pass)
    );
}

/// L3: a copy partly removed by hand says how to finish removing it, and that works.
#[test]
fn a_partly_removed_copy_says_how_to_finish() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let _ = Command::new("rm").arg("-rf").arg(&w.paths.sources).output();
    // Each run names one copy and the command that finishes removing it; the person runs it.
    for n in 0..3 {
        let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
        if !pass.failed {
            break;
        }
        let text = said(&pass);
        if n == 0 {
            let copy = w.copy("knowledge");
            assert!(
                text.contains(&format!("chmod -R u+w {0} && rm -rf {0}", copy.display())),
                "{text}"
            );
        }
        let command = text.split('`').nth(1).unwrap_or_else(|| panic!("{text}"));
        assert!(
            Command::new("sh")
                .args(["-c", command])
                .status()
                .unwrap()
                .success()
        );
    }
    assert!(fs::read(w.home().join(".claude/skills/alpha/SKILL.md")).is_ok());
}

/// L6: the same bytes with another execute bit aren't an edit.
#[test]
fn a_mode_change_alone_is_not_an_edit() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let skill = w.copy("knowledge/skills/gamma/SKILL.md");
    let m = fs::metadata(&skill).unwrap().permissions().mode();
    fs::set_permissions(&skill, fs::Permissions::from_mode(m | 0o100)).unwrap();
    let pass = w.apply(1, &key);
    assert_eq!(pass.report.kept, [], "{}", said(&pass));
}

/// L4: kept copies survive a clock that jumps ahead, and a big newest day doesn't push
/// older days out.
#[test]
fn kept_copies_survive_a_clock_jump_and_a_big_day() {
    use mixtape_client::keep::Keeper;
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().join("home");
    let root = home.join("state/replaced");
    let day = 86_400;
    let now = 20_000 * day;
    Keeper::new(&root, &home, now)
        .file(&home.join("x/edit.md"), b"PRECIOUS", false)
        .unwrap();
    Keeper::new(&root, &home, now + 100 * day)
        .file(&home.join("x/other.md"), b"other", false)
        .unwrap();
    assert_eq!(
        kept_holding(&root, b"PRECIOUS").len(),
        1,
        "after a clock jump"
    );

    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().join("home");
    let root = home.join("state/replaced");
    Keeper::new(&root, &home, now)
        .file(&home.join("x/yesterday.md"), b"YESTERDAY", false)
        .unwrap();
    let today = Keeper::new(&root, &home, now + day);
    let seed = today.file(&home.join("x/seed.md"), b"s", false).unwrap();
    let folder = root.join(
        seed.strip_prefix(&root)
            .unwrap()
            .components()
            .next()
            .unwrap(),
    );
    fs::File::create(folder.join("big.bin"))
        .unwrap()
        .set_len(600 * 1024 * 1024)
        .unwrap();
    Keeper::new(&root, &home, now + day)
        .file(&home.join("x/today.md"), b"TODAY", false)
        .unwrap();
    assert_eq!(
        kept_holding(&root, b"YESTERDAY").len(),
        1,
        "after a big day"
    );
}
