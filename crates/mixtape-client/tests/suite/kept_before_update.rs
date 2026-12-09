//! Before mixtaped updates one of its copies it keeps everything in it that differs from the
//! commit it last checked out there, whatever put it there and whatever it is named; the
//! copy's folders are read-only, so nothing gets in through a link; and the hub hears only
//! of recent kept edits.

#[cfg(target_os = "linux")]
use std::ffi::OsStr;
use std::fs;
#[cfg(target_os = "linux")]
use std::os::unix::ffi::OsStrExt as _;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};

use crate::common::{Key, World, git, signed};
use mixtape_client::pass::{self, Fetched};

/// Every kept copy under `dir` holding exactly `needle`.
fn kept_holding(dir: &Path, needle: &[u8]) -> Vec<PathBuf> {
    let mut out = Vec::new();
    let mut stack = vec![dir.to_path_buf()];
    while let Some(d) = stack.pop() {
        for e in fs::read_dir(&d).into_iter().flatten().flatten() {
            let p = e.path();
            let m = fs::symlink_metadata(&p).unwrap();
            if m.is_dir() {
                stack.push(p);
            } else if m.is_file() && fs::read(&p).is_ok_and(|b| b == needle) {
                out.push(p);
            }
        }
    }
    out
}

/// Gives a path (through a link too) its owner's write bit, as an older mixtaped left it.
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

/// N1: a commit made in the copy, and a file staged there and then deleted.
#[test]
fn what_was_committed_or_staged_in_a_copy_is_kept() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    writable(&skill);
    fs::write(&skill, "---\nname: gamma\n---\nCOMMITTED\n").unwrap();
    let git_here = |args: &[&str]| git(&link, args);
    git_here(&["commit", "-qam", "improve gamma"]);
    writable(&link);
    fs::write(link.join("staged.md"), "STAGED ONLY\n").unwrap();
    git_here(&["add", "staged.md"]);
    fs::remove_file(link.join("staged.md")).unwrap();

    let pass = w.apply(1, &key);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"---\nname: gamma\n---\nCOMMITTED\n").len(),
        1,
        "the committed edit is kept: {}",
        said(&pass)
    );
    assert_eq!(
        kept_holding(&w.paths.replaced, b"STAGED ONLY\n").len(),
        1,
        "the staged file is kept: {}",
        said(&pass)
    );
    assert_eq!(
        fs::read_to_string(&skill).unwrap(),
        "---\nname: gamma\n---\n"
    );
}

/// N2: a file whose name isn't UTF-8 (Linux: macOS's file systems refuse such names).
#[cfg(target_os = "linux")]
#[test]
fn a_file_whose_name_isnt_utf8_is_kept() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    writable(&link);
    let odd = link.join(OsStr::from_bytes(b"notes-\xff.md"));
    fs::write(&odd, "ODD NAME\n").unwrap();
    let pass = w.apply(1, &key);
    assert_eq!(
        kept_holding(&w.paths.replaced, b"ODD NAME\n").len(),
        1,
        "{}",
        said(&pass)
    );
    assert!(
        fs::symlink_metadata(&odd).is_err(),
        "the copy is the signed tree again"
    );
}

/// N3: nothing new gets into a copy through a link: no new file, no save by rename, no
/// delete, no new folder.
#[test]
fn a_copys_folders_refuse_new_files_renames_and_deletes() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");
    assert!(fs::write(link.join("new.md"), "x").is_err(), "a new file");
    let saved_by_rename = fs::write(link.join(".SKILL.md.tmp"), "x")
        .and_then(|()| fs::rename(link.join(".SKILL.md.tmp"), &skill));
    assert!(saved_by_rename.is_err(), "a save by rename");
    assert!(fs::remove_file(&skill).is_err(), "a delete");
    assert!(fs::create_dir(link.join("sub")).is_err(), "a new folder");
    assert_eq!(
        fs::read_to_string(&skill).unwrap(),
        "---\nname: gamma\n---\n"
    );
}

/// N4: a Python cache can't be written into a copy, so nothing is kept again and again.
#[test]
fn a_cache_written_into_a_copy_is_not_kept_every_run() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let scripts = w.home().join(".claude/skills/gamma/scripts/__pycache__");
    for _ in 0..2 {
        let _ = fs::create_dir_all(&scripts)
            .and_then(|()| fs::write(scripts.join("run.pyc"), b"\0pyc"));
        let pass = w.apply(1, &key);
        assert_eq!(pass.report.kept, [], "{}", said(&pass));
    }
}

/// N4: the hub hears of kept edits for a week, then no more.
#[test]
fn kept_edits_are_reported_for_a_week() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let skill = w.copy("knowledge/skills/gamma/SKILL.md");
    writable(&skill);
    fs::write(&skill, "mine\n").unwrap();
    let run = |w: &World, now: u64| {
        let release = signed(&w.manifest(1, &[&key]), &key);
        pass::run(
            &w.paths,
            &w.config,
            &w.state,
            Fetched::Release(Box::new(release)),
            &mixtape_client::sources::NoHub,
            false,
            now,
        )
    };
    assert_eq!(run(&w, 1).report.kept_edits.len(), 1);
    assert_eq!(
        run(&w, 6 * 86_400).report.kept_edits.len(),
        1,
        "still this week"
    );
    assert_eq!(
        run(&w, 8 * 86_400).report.kept_edits,
        [],
        "a week on, no warning"
    );
}

/// N4: a link in a copy (an install run inside it) refuses the update and says what to do.
#[test]
fn a_link_in_a_copy_is_named_with_how_to_remove_it() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let bin = w.copy("knowledge/skills/gamma");
    writable(&bin);
    symlink("SKILL.md", bin.join("tool")).unwrap();
    w.change_knowledge(&[("skills/alpha/SKILL.md", Some("---\nname: alpha\n---\nv2\n"))]);
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(pass.failed);
    let text = said(&pass);
    assert!(
        text.contains("~/.local/share/mixtape/sources/knowledge/skills/gamma/tool")
            && text.contains("remove it"),
        "{text}"
    );
}

/// The dry run says what a real run would keep.
#[test]
fn a_dry_run_says_what_would_be_kept() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let skill = w.copy("knowledge/skills/gamma/SKILL.md");
    writable(&skill);
    fs::write(&skill, "mine\n").unwrap();
    let dry = w.run(&signed(&w.manifest(1, &[&key]), &key), true);
    assert!(
        dry.lines.iter().any(|l| l.starts_with(
            "would keep 1 file edited on this machine in Mixtape's copy of the knowledge repo before updating it: skills/gamma/SKILL.md"
        )),
        "{:?}",
        dry.lines
    );
    assert_eq!(
        fs::read_to_string(&skill).unwrap(),
        "mine\n",
        "a dry run keeps nothing yet"
    );
}

/// What was kept from one copy is named even when the next copy refuses the update.
#[test]
fn kept_files_are_named_when_a_later_copy_refuses() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let gamma = w.copy("knowledge/skills/gamma");
    writable(&gamma);
    fs::write(gamma.join("mine.md"), "KNOWLEDGE EDIT\n").unwrap();
    let beta = w.copy("public-skills/beta");
    writable(&beta);
    symlink("/etc/hostname", beta.join("oops")).unwrap();
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(pass.failed);
    assert!(said(&pass).contains("mine.md"), "{}", said(&pass));
    assert_eq!(
        kept_holding(&w.paths.replaced, b"KNOWLEDGE EDIT\n").len(),
        1
    );
}

/// A crash's git lock doesn't stop every later update, and the report's list of kept
/// copies stays small.
#[test]
fn a_stale_git_lock_is_cleared_and_the_kept_list_is_capped() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let gamma = w.copy("knowledge/skills/gamma");
    writable(&gamma);
    for n in 0..60 {
        fs::write(gamma.join(format!("note-{n}.md")), format!("{n}\n")).unwrap();
    }
    let lock = w.copy("knowledge/.git/index.lock");
    fs::write(&lock, "").unwrap();
    let long_ago = std::time::SystemTime::now() - std::time::Duration::from_secs(3600);
    fs::File::options()
        .write(true)
        .open(&lock)
        .unwrap()
        .set_modified(long_ago)
        .unwrap();
    w.change_knowledge(&[("skills/alpha/SKILL.md", Some("---\nname: alpha\n---\nv2\n"))]);
    let pass = w.apply(2, &key);
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\nv2\n"
    );
    assert_eq!(pass.report.kept.len(), 50, "capped");
}

/// One pass at a time: while another holds mixtaped's lock, a run changes nothing.
#[test]
fn a_run_while_another_runs_changes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    fs::create_dir_all(&w.paths.sources).unwrap();
    let held = fs::File::create(w.paths.sources.join(".lock")).unwrap();
    held.lock().unwrap();
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(
        pass.lines
            .iter()
            .any(|l| l.contains("another mixtaped run is busy")),
        "{:?}",
        pass.lines
    );
    assert!(!w.home().join(".claude/skills").exists(), "nothing linked");
    drop(held);
    w.apply(1, &key);
    assert!(w.home().join(".claude/skills/alpha").exists());
}

/// A config write keeps its copy of the file as it is first, then re-checks the bytes it
/// was planned from, then writes: a file saved in between is kept, and left as it is.
#[test]
fn a_config_file_is_kept_before_it_is_checked_again() {
    use mixtape_client::keep::Keeper;
    use mixtape_client::plan::Action;
    use mixtape_client::{apply, desired, plan};
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let h = w.home().to_path_buf();
    let settings = h.join(".claude/settings.json");
    // In its own layout: Mixtape's write lays the whole file out again, so it keeps a copy.
    fs::write(&settings, "{\"model\": \"opus\"}").unwrap();
    let d = desired::read(Some(&w.copy("knowledge")), Some(&w.copy("public-skills")));
    let planned = plan::plan(&h, &d, std::slice::from_ref(&w.paths.sources));
    assert!(
        planned
            .actions
            .iter()
            .any(|a| matches!(a, Action::WriteFile { path, .. } if *path == settings) && a.keeps()),
        "{:?}",
        planned.actions
    );
    let saved = "{\"model\": \"opus\", \"theme\": \"dark\"}";
    fs::write(&settings, saved).unwrap();
    let applied = apply::apply(&planned, &h, &Keeper::new(&w.paths.replaced, &h, 1));
    assert!(
        applied
            .failed
            .iter()
            .any(|f| f.contains("~/.claude/settings.json")),
        "{:?}",
        applied.failed
    );
    assert_eq!(
        fs::read_to_string(&settings).unwrap(),
        saved,
        "left as it is"
    );
    assert_eq!(
        kept_holding(&w.paths.replaced, saved.as_bytes()).len(),
        1,
        "the copy came before the check"
    );
}
