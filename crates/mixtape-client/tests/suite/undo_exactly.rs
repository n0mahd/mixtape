//! Undoing an update of one of Mixtape's copies puts back exactly what was there: the old tree
//! it replaced (not another one left beside it), the commit it had recorded, and nothing
//! saved in the new tree is lost on the way. An older mxtp's copy whose hub history was
//! rewritten keeps everything that differs from the new commit.
//!
//! A kill at one exact git step is stood in for by copying Mixtape's copies at that moment
//! (a wrapper `git` does it, in a child process) and putting that copy back once the run
//! is over: the same state a kill there would leave.

use crate::common;

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

use crate::common::{
    Key, World, arm_git_step as arm, git, kept_holding, said, signed, source_at, writable,
};

fn at_git_step(name: &str) {
    common::at_git_step("undo_exactly", name);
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
    w.bump(2);
    let snapshot = w.root.join("snapshot");
    if arm(&["checkout"], &snapshot_hook(&w, &snapshot), false).is_none() {
        return;
    }
    w.apply(2, &key);
    as_if_killed_there(&w, &snapshot);
    let pass = w.offline();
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
    w.bump(2);
    let snapshot = w.root.join("snapshot");
    if arm(&["update-ref"], &snapshot_hook(&w, &snapshot), true).is_none() {
        return;
    }
    w.apply(2, &key);
    as_if_killed_there(&w, &snapshot);
    let undone = w.offline();
    let pass = w.apply(2, &key);
    assert_eq!(pass.report.kept, [], "{}\n{}", said(&undone), said(&pass));
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\nv2\n"
    );
}

/// N2: a save into the new tree of a failed checkout while mxtp compares it is kept or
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
    w.bump(2);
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
    w.bump(2);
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

/// Item 5: an older mxtp's copy, its reflog expired, after the hub's history was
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
