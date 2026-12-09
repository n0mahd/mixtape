//! Mixtape's local copies on a machine: read-only between checkouts, and whatever was
//! changed or added in one is kept before the copy is reset, or the copy isn't reset.

use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};

use crate::common::{Key, World, signed};
use mixtape_core::distribution::Report;

/// Edits `rel` in the knowledge copy as an older mixtaped's writable copy allowed.
fn edit_copy(w: &World, rel: &str, text: &str) {
    let path = w.copy("knowledge").join(rel);
    fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();
    fs::write(&path, text).unwrap();
}

#[test]
fn kept_edits_stay_in_the_report_until_their_copies_are_deleted() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    edit_copy(&w, "skills/gamma/SKILL.md", "mine\n");

    let pass = w.apply(1, &key);
    let original = "~/.local/share/mixtape/sources/knowledge/skills/gamma/SKILL.md";
    let copy = format!(
        "~/.local/state/mixtape-client/replaced/1970-01-01/{}",
        &original[2..]
    );
    assert_eq!(pass.report.kept.len(), 1);
    assert_eq!(pass.report.kept[0].original, original);
    assert_eq!(pass.report.kept[0].copy, copy);
    assert_eq!(pass.report.kept_edits, pass.report.kept);
    let sent: Report = serde_json::from_slice(&serde_json::to_vec(&pass.report).unwrap()).unwrap();
    assert_eq!(
        sent.kept_edits, pass.report.kept_edits,
        "the hub reads it back"
    );

    // Later runs keep nothing new but still say the edit is waiting in a copy.
    let again = w.apply(1, &key);
    assert_eq!(again.report.kept, []);
    assert_eq!(again.report.kept_edits, pass.report.kept);

    // Once the owner deletes the copies, the report stops naming them.
    fs::remove_dir_all(&w.paths.replaced).unwrap();
    assert_eq!(w.apply(1, &key).report.kept_edits, []);
}

#[test]
fn a_change_that_cant_be_kept_stops_the_update() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    // A link added in the copy: a kept copy can't carry it.
    let alias = w.copy("knowledge/skills/gamma/alias");
    assert!(
        symlink("SKILL.md", &alias).is_err(),
        "the copy's folders are read-only"
    );
    fs::set_permissions(alias.parent().unwrap(), fs::Permissions::from_mode(0o755)).unwrap();
    symlink("SKILL.md", &alias).unwrap();
    w.change_knowledge(&[(
        "skills/alpha/SKILL.md",
        Some("---\nname: alpha\n---\nNew.\n"),
    )]);

    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(pass.failed);
    assert!(
        pass.problems
            .iter()
            .any(|p| p.starts_with("refused update 2:")
                && p.contains("skills/gamma/alias is a link or a special file")
                && p.contains("remove it (`chmod u+w ~/.local/share/mixtape/sources/knowledge/skills/gamma && rm ~/.local/share/mixtape/sources/knowledge/skills/gamma/alias`)")),
        "{:?}",
        pass.problems
    );
    assert!(fs::symlink_metadata(&alias).is_ok(), "nothing was reset");
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\n"
    );
    assert_eq!(w.state.last_applied, Some(1));

    // Moved out of the way, the update goes ahead.
    fs::set_permissions(alias.parent().unwrap(), fs::Permissions::from_mode(0o755)).unwrap();
    fs::remove_file(&alias).unwrap();
    w.apply(2, &key);
    assert_eq!(
        fs::read_to_string(w.copy("knowledge/skills/alpha/SKILL.md")).unwrap(),
        "---\nname: alpha\n---\nNew.\n"
    );
}

#[test]
fn every_file_in_a_copy_is_read_only_after_a_run() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    for copy in ["knowledge", "public-skills"] {
        let mut dirs = vec![w.copy(copy)];
        while let Some(dir) = dirs.pop() {
            for e in fs::read_dir(&dir).unwrap() {
                let e = e.unwrap();
                let m = fs::symlink_metadata(e.path()).unwrap();
                if e.file_name() == ".git" {
                    continue;
                }
                if m.is_dir() {
                    dirs.push(e.path());
                } else {
                    assert_eq!(m.permissions().mode() & 0o222, 0, "{}", e.path().display());
                }
            }
        }
    }
    // Hook scripts stay executable.
    let script = w.copy("knowledge/hooks/guard/run.sh");
    assert_ne!(
        fs::metadata(&script).unwrap().permissions().mode() & 0o111,
        0
    );
}
