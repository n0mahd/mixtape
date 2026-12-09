//! Undoing an update of one of Mixtape's copies puts back exactly what was there: the old tree
//! it replaced (not another one left beside it), the commit it had recorded, and nothing
//! saved in the new tree is lost on the way. An older mixtaped's copy whose hub history was
//! rewritten keeps everything that differs from the new commit.
//!
//! A kill at one exact git step is stood in for by copying Mixtape's copies at that moment
//! (a wrapper `git` does it, in a child process) and putting that copy back once the run
//! is over: the same state a kill there would leave.

use crate::common;

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::Command;

use crate::common::{Key, World, git, signed, source_at};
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

// ------------------------------------------------------------ one exact git step

/// Runs the ignored test `name` again in a child process whose `git` is a wrapper: once
/// `$MIXTAPE_STEP_DIR/arm` exists, the first git command naming a word listed in
/// `$MIXTAPE_STEP_DIR/on` runs `$MIXTAPE_STEP_DIR/hook` before it (or after it, when
/// `$MIXTAPE_STEP_DIR/after` exists). A hook may arm the next one.
fn at_git_step(name: &str) {
    let dir = tempfile::tempdir().unwrap();
    let real = Command::new("sh")
        .args(["-c", "command -v git"])
        .output()
        .unwrap();
    let real = String::from_utf8(real.stdout).unwrap();
    let real = real.trim();
    let bin = dir.path().join("bin");
    fs::create_dir_all(&bin).unwrap();
    let wrapper = format!(
        "#!/bin/sh\nd=\"$MIXTAPE_STEP_DIR\"\nif [ -e \"$d/arm\" ]; then\n  for a in \"$@\"; do\n    \
         if grep -qxF -- \"$a\" \"$d/on\"; then\n      rm -f \"$d/arm\"\n      \
         if [ -e \"$d/after\" ]; then rm -f \"$d/after\"; {real} \"$@\"; s=$?; sh \"$d/hook\" >&2; exit $s; fi\n      \
         sh \"$d/hook\" >&2; break\n    fi\n  done\nfi\nexec {real} \"$@\"\n"
    );
    fs::write(bin.join("git"), wrapper).unwrap();
    fs::set_permissions(bin.join("git"), fs::Permissions::from_mode(0o755)).unwrap();
    let path = format!(
        "{}:{}",
        bin.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let exact = format!("suite::undo_exactly::{name}");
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

/// In the child: the step to act at and the hook, armed. None outside the child.
fn arm(on: &[&str], hook: &str, after: bool) -> Option<PathBuf> {
    let dir = PathBuf::from(std::env::var_os("MIXTAPE_STEP_DIR")?);
    fs::write(dir.join("on"), on.join("\n") + "\n").unwrap();
    fs::write(dir.join("hook"), hook).unwrap();
    if after {
        fs::write(dir.join("after"), "").unwrap();
    }
    fs::write(dir.join("arm"), "").unwrap();
    Some(dir)
}

/// A hook that copies Mixtape's copies as they are at that moment to `snapshot`.
fn snapshot_hook(w: &World, snapshot: &Path) -> String {
    format!(
        "cp -Rp '{}' '{}'",
        w.paths.sources.display(),
        snapshot.display()
    )
}

/// Puts Mixtape's copies back as `snapshot` holds them: the state a kill at that step leaves.
fn as_if_killed_there(w: &World, snapshot: &Path) {
    common::unseal_all(&w.paths.sources);
    fs::remove_dir_all(&w.paths.sources).unwrap();
    let done = Command::new("cp")
        .arg("-Rp")
        .arg(snapshot)
        .arg(&w.paths.sources)
        .status()
        .unwrap();
    assert!(done.success());
    common::unseal_all(snapshot);
}

/// N1: an update killed just before its checkout, while an old tree left from before sits
/// beside the copy, is undone into the tree it replaced, not into that one.
#[test]
fn an_interrupted_checkout_is_undone_into_the_tree_it_replaced() {
    at_git_step("in_child_an_interrupted_checkout_is_undone_into_the_tree_it_replaced");
}

#[test]
#[ignore = "run by an_interrupted_checkout_is_undone_into_the_tree_it_replaced"]
fn in_child_an_interrupted_checkout_is_undone_into_the_tree_it_replaced() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let other = w.paths.sources.join(".knowledge.mixtape-0-0");
    fs::create_dir_all(other.join("skills")).unwrap();
    fs::write(other.join("skills/WRONG.md"), "from another tree\n").unwrap();
    bump(&mut w, 2);
    let snapshot = w.root.join("snapshot");
    if arm(&["checkout"], &snapshot_hook(&w, &snapshot), false).is_none() {
        return;
    }
    w.apply(2, &key);
    as_if_killed_there(&w, &snapshot);
    let pass = offline(&w);
    assert!(
        !w.copy("knowledge/skills/WRONG.md").exists(),
        "{}",
        said(&pass)
    );
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\n",
        "the tree it replaced is back: {}",
        said(&pass)
    );
    assert!(
        other.join("skills/WRONG.md").exists(),
        "the other tree stays"
    );
}

/// N3: an update killed right after it recorded its commit, before it finished, is undone
/// with the recorded commit too, so the hub's change isn't taken for an edit made here.
#[test]
fn an_interrupted_checkout_puts_the_recorded_commit_back_too() {
    at_git_step("in_child_an_interrupted_checkout_puts_the_recorded_commit_back_too");
}

#[test]
#[ignore = "run by an_interrupted_checkout_puts_the_recorded_commit_back_too"]
fn in_child_an_interrupted_checkout_puts_the_recorded_commit_back_too() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    let snapshot = w.root.join("snapshot");
    if arm(&["update-ref"], &snapshot_hook(&w, &snapshot), true).is_none() {
        return;
    }
    w.apply(2, &key);
    as_if_killed_there(&w, &snapshot);
    let undone = offline(&w);
    let pass = w.apply(2, &key);
    assert_eq!(pass.report.kept, [], "{}\n{}", said(&undone), said(&pass));
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\nv2\n"
    );
}

/// N2: a save into the new tree of a failed checkout while mixtaped compares it is kept or
/// refused, never lost.
#[test]
fn a_save_while_a_failed_checkouts_new_tree_is_compared_is_never_lost() {
    at_git_step("in_child_a_save_while_a_failed_checkouts_new_tree_is_compared");
}

#[test]
#[ignore = "run by a_save_while_a_failed_checkouts_new_tree_is_compared_is_never_lost"]
fn in_child_a_save_while_a_failed_checkouts_new_tree_is_compared() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    let target = w.home().join(".claude/skills/gamma/late.md");
    let lock = w.copy("knowledge/.git/refs/mixtape/applied.lock");
    let Some(dir) = std::env::var_os("MIXTAPE_STEP_DIR").map(PathBuf::from) else {
        return;
    };
    let d = dir.display();
    // Recording the commit fails; then, at the first git command comparing the new tree's
    // files, a save into it through the link.
    let second = format!(
        "printf 'LATE IN THE NEW TREE\\n' > '{}' && : > '{d}/saved'",
        target.display()
    );
    let first = format!(
        "mkdir -p '{}' && : > '{}'\nprintf 'hash-object\\ncat-file\\n' > '{d}/on'\n\
         cat > '{d}/hook2' <<'EOF'\n{second}\nEOF\nmv '{d}/hook2' '{d}/hook'\n: > '{d}/arm'\n",
        lock.parent().unwrap().display(),
        lock.display()
    );
    arm(&["update-ref"], &first, false);
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(pass.failed, "{}", said(&pass));
    if dir.join("saved").exists() {
        let kept = !kept_holding(&w.paths.replaced, b"LATE IN THE NEW TREE\n").is_empty();
        let there = fs::read(&target).is_ok_and(|b| b == b"LATE IN THE NEW TREE\n");
        assert!(
            kept || there,
            "the save got in and was lost: {}",
            said(&pass)
        );
    }
}

/// N5: a new tree whose saves couldn't be kept isn't reported as kept.
#[test]
fn a_new_tree_whose_saves_couldnt_be_kept_says_so() {
    at_git_step("in_child_a_new_tree_whose_saves_couldnt_be_kept");
}

#[test]
#[ignore = "run by a_new_tree_whose_saves_couldnt_be_kept_says_so"]
fn in_child_a_new_tree_whose_saves_couldnt_be_kept() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    bump(&mut w, 2);
    let link = w.home().join(".claude/skills/gamma/alias");
    let lock = w.copy("knowledge/.git/refs/mixtape/applied.lock");
    // A link saved into the new tree (a kept copy can't carry one), and recording fails.
    let hook = format!(
        "ln -s SKILL.md '{}'; mkdir -p '{}' && : > '{}'",
        link.display(),
        lock.parent().unwrap().display(),
        lock.display()
    );
    if arm(&["update-ref"], &hook, false).is_none() {
        return;
    }
    let failed = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(failed.failed, "{}", said(&failed));
    let _ = fs::remove_file(&lock);
    let next = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    let report = next.report.problems.join("\n");
    assert!(
        !report.contains("Its contents were kept"),
        "{report}\n{}",
        said(&failed)
    );
    assert!(
        report.contains("couldn't keep"),
        "{report}\n{}",
        said(&failed)
    );
}

// ------------------------------------------------------------ older copies

/// Item 5: an older mixtaped's copy, its reflog expired, after the hub's history was
/// rewritten: what differs from the new commit is kept, the person's commit included.
#[test]
fn a_rewritten_hub_history_keeps_what_differs_from_the_new_commit() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    let copy = w.copy("knowledge");
    git(&copy, &["update-ref", "-d", "refs/mixtape/applied"]);
    git(&copy, &["reflog", "expire", "--expire=now", "--all"]);
    writable(&skill);
    fs::write(&skill, "MINE ON THE OLD HISTORY\n").unwrap();
    git(&link, &["commit", "-qam", "mine"]);
    let remote = w.knowledge_remote();
    git(&remote, &["checkout", "-q", "--orphan", "rewritten"]);
    fs::write(
        remote.join("skills/alpha/SKILL.md"),
        "---\nname: alpha\n---\nnew history\n",
    )
    .unwrap();
    git(&remote, &["add", "-A"]);
    git(&remote, &["commit", "-qm", "rewritten"]);
    w.sources[0] = source_at(&remote, mixtape_core::release::SourceId::Knowledge);
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"MINE ON THE OLD HISTORY\n").len(),
        1,
        "{}",
        said(&pass)
    );
}
