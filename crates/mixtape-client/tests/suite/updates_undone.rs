//! An update of one of Mixtape's copies that fails or is interrupted part way is undone with
//! nothing lost: saves in its new tree are kept, an interrupted checkout is put back whole
//! (offline too), and what is left for the owner is said once and reported to the hub. An
//! older mixtaped's copy is compared with what mixtaped checked out, and runs that keep finding
//! the lock held reach the hub. Tests that need a save or a failure at one exact git step,
//! or a lock held by another process, run parts of themselves in a child process.

use crate::common;

use std::fs;
use std::io::BufRead as _;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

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

fn readable(w: &World, skill: &str) -> bool {
    fs::read(w.home().join(format!(".claude/skills/{skill}/SKILL.md"))).is_ok()
}

fn offline(w: &World) -> pass::Pass {
    pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Unreachable("offline".into()),
        &mixtape_client::sources::NoHub,
        false,
        1,
    )
}

// ------------------------------------------------------------ in a child process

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
    let exact = format!("suite::updates_undone::{name}");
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

fn arm(on: &[&str], hook: &str) -> bool {
    let Some(dir) = std::env::var_os("MIXTAPE_STEP_DIR").map(PathBuf::from) else {
        return false;
    };
    fs::write(dir.join("on"), on.join("\n") + "\n").unwrap();
    fs::write(dir.join("hook"), hook).unwrap();
    fs::write(dir.join("arm"), "").unwrap();
    true
}

/// Item 1: a save into the new tree of a checkout that then fails is kept.
#[test]
fn a_save_in_a_failed_checkouts_new_tree_is_kept() {
    at_git_step("in_child_a_save_in_a_failed_checkouts_new_tree");
}

#[test]
#[ignore = "run by a_save_in_a_failed_checkouts_new_tree_is_kept"]
fn in_child_a_save_in_a_failed_checkouts_new_tree() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    let target = w.home().join(".claude/skills/gamma/agent-notes.md");
    let lock = w.copy("knowledge/.git/refs/mixtape/applied.lock");
    // After the new tree's files are written: a save into it, and recording the commit fails.
    let hook = format!(
        "printf 'SAVED BEFORE THE FAILURE\\n' > '{}'; mkdir -p '{}' && : > '{}'",
        target.display(),
        lock.parent().unwrap().display(),
        lock.display()
    );
    if !arm(&["update-ref"], &hook) {
        return;
    }
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(pass.failed, "{}", said(&pass));
    assert_eq!(
        kept_holding(&w.paths.replaced, b"SAVED BEFORE THE FAILURE\n").len(),
        1,
        "{}",
        said(&pass)
    );
    assert!(
        said(&pass).contains("agent-notes.md"),
        "named: {}",
        said(&pass)
    );
}

/// Holds mixtaped's lock in a child process (so no child of this process can keep a copy of
/// it) until `release` is removed.
#[test]
#[ignore = "run by repeated_busy_runs_reach_the_hub"]
fn in_child_hold_the_lock() {
    let (Some(lock), Some(release)) = (
        std::env::var_os("MIXTAPE_HOLD_LOCK"),
        std::env::var_os("MIXTAPE_HOLD_UNTIL"),
    ) else {
        return;
    };
    let file = fs::File::create(lock).unwrap();
    file.lock().unwrap();
    println!("held");
    while Path::new(&release).exists() {
        std::thread::sleep(std::time::Duration::from_millis(20));
    }
}

/// Item 6: runs that keep finding mixtaped's lock held say so to the hub.
#[test]
fn repeated_busy_runs_reach_the_hub() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let until = w.root.join("hold");
    fs::write(&until, "").unwrap();
    let mut child = Command::new(std::env::current_exe().unwrap())
        .args([
            "suite::updates_undone::in_child_hold_the_lock",
            "--exact",
            "--ignored",
            "--nocapture",
            "--test-threads=1",
        ])
        .env("MIXTAPE_HOLD_LOCK", w.paths.sources.join(".lock"))
        .env("MIXTAPE_HOLD_UNTIL", &until)
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    let mut out = std::io::BufReader::new(child.stdout.take().unwrap());
    let held = (&mut out)
        .lines()
        .map_while(Result::ok)
        .any(|l| l.contains("held"));
    assert!(held);
    let release = signed(&w.manifest(1, &[&key]), &key);
    let runs: Vec<pass::Pass> = (0..3).map(|_| w.run(&release, false)).collect();
    fs::remove_file(&until).unwrap();
    std::io::copy(&mut out, &mut std::io::sink()).unwrap();
    assert!(child.wait().unwrap().success());
    let busy = |p: &pass::Pass| {
        p.report
            .problems
            .iter()
            .any(|p| p.contains("couldn't take its lock for"))
    };
    assert!(!busy(&runs[0]) && !busy(&runs[1]), "{}", said(&runs[1]));
    assert!(busy(&runs[2]), "{}", said(&runs[2]));
    let after = w.apply(1, &key);
    assert!(!busy(&after), "{}", said(&after));
}

// ------------------------------------------------------------ interrupted checkouts

/// A copy as a kill left it just before `git checkout`: the old tree moved aside without
/// its `.git`, which is in the new, empty tree with the old index and HEAD beside it.
fn killed_before_the_checkout(w: &World) -> PathBuf {
    let copy = w.copy("knowledge");
    let head = git(&copy, &["rev-parse", "HEAD"]);
    writable(&copy);
    let aside = w.paths.sources.join(".knowledge.mixtape-99999-0");
    fs::rename(&copy, &aside).unwrap();
    fs::create_dir(&copy).unwrap();
    fs::write(
        aside.join(".git/mixtape-undo"),
        format!(
            "head={head}\napplied={head}\ntree={}\n",
            aside.file_name().unwrap().to_string_lossy()
        ),
    )
    .unwrap();
    fs::rename(
        aside.join(".git/index"),
        aside.join(".git/index.mixtape-old"),
    )
    .unwrap();
    writable(&aside);
    fs::rename(aside.join(".git"), copy.join(".git")).unwrap();
    copy
}

/// Item 3: a checkout killed before it began is undone while the hub can't be reached.
#[test]
fn a_checkout_killed_before_it_began_is_undone_offline() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    killed_before_the_checkout(&w);
    let pass = offline(&w);
    assert!(
        readable(&w, "alpha") && readable(&w, "gamma"),
        "{}",
        said(&pass)
    );
    let online = w.apply(2, &key);
    assert_eq!(online.report.kept, [], "{}", said(&online));
}

/// Item 3: a checkout killed after it wrote the new tree but before it recorded its commit
/// is undone, so the hub's change isn't taken for an edit made here.
#[test]
fn a_checkout_killed_before_its_commit_was_recorded_is_undone() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    let copy = killed_before_the_checkout(&w);
    let commit = w.sources[0].commit.as_str().to_owned();
    git(
        &copy,
        &[
            "fetch",
            "-q",
            w.knowledge_remote().to_str().unwrap(),
            &commit,
        ],
    );
    git(&copy, &["checkout", "-q", "--force", "--detach", &commit]);
    let pass = offline(&w);
    assert!(readable(&w, "alpha"), "{}", said(&pass));
    let online = w.apply(2, &key);
    assert_eq!(online.report.kept, [], "{}", said(&online));
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\nv2\n"
    );
}

/// Item 4: an old tree left for the owner is said once, reported to the hub every run, and
/// the command it gives removes it.
#[test]
fn an_old_tree_left_for_the_owner_is_said_once_and_reported_every_run() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let left = w.paths.sources.join(".knowledge.mixtape-77-0");
    fs::create_dir_all(left.join("skills")).unwrap();
    fs::write(left.join("skills/maybe.md"), "x").unwrap();
    fs::set_permissions(left.join("skills"), fs::Permissions::from_mode(0o555)).unwrap();
    let command = format!("chmod -R u+w '{0}' && rm -rf '{0}'", left.display());
    let first = w.apply(1, &key);
    let names = |l: &String| l.contains(&command);
    assert!(first.lines.iter().any(names), "{}", said(&first));
    assert!(
        first.report.problems.iter().any(names),
        "{:?}",
        first.report.problems
    );
    let second = w.apply(1, &key);
    assert!(
        !second.lines.iter().any(names),
        "said once: {}",
        said(&second)
    );
    assert!(second.report.problems.iter().any(names), "still reported");
    assert!(
        Command::new("sh")
            .args(["-c", &command])
            .status()
            .unwrap()
            .success()
    );
    let third = w.apply(1, &key);
    assert!(
        !third.report.problems.iter().any(names),
        "{:?}",
        third.report.problems
    );
}

// ------------------------------------------------------------ older copies

/// Item 5: a person's own branch checked out again isn't taken as what mixtaped checked out.
#[test]
fn an_older_copys_baseline_is_mixtapeds_own_checkout_not_a_branch() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    let copy = w.copy("knowledge");
    git(&copy, &["update-ref", "-d", "refs/mixtape/applied"]);
    common::unseal_all(&copy);
    writable(&skill);
    git(&link, &["checkout", "-q", "-b", "mine"]);
    fs::write(&skill, "MY BRANCH COMMIT\n").unwrap();
    git(&link, &["commit", "-qam", "mine"]);
    git(&link, &["checkout", "-q", "--detach", "HEAD~1"]);
    git(&link, &["checkout", "-q", "mine"]);
    bump(&mut w, 2);
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"MY BRANCH COMMIT\n").len(),
        1,
        "{}",
        said(&pass)
    );
}

/// Item 5: with HEAD's reflog expired, an older copy is compared with where HEAD and the
/// new commit meet.
#[test]
fn an_older_copy_with_an_expired_reflog_is_compared_with_the_merge_base() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    let copy = w.copy("knowledge");
    git(&copy, &["update-ref", "-d", "refs/mixtape/applied"]);
    git(&copy, &["reflog", "expire", "--expire=now", "--all"]);
    writable(&skill);
    fs::write(&skill, "EXPIRED REFLOG COMMIT\n").unwrap();
    git(&link, &["commit", "-qam", "mine"]);
    bump(&mut w, 2);
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"EXPIRED REFLOG COMMIT\n").len(),
        1,
        "{}",
        said(&pass)
    );
}
