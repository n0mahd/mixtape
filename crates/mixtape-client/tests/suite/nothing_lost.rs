//! Nothing of the owner's is lost by a pass: edits made through Mixtape's links, the
//! owner's own `@` imports, a settings file saved while a pass runs, and what a first run
//! will change is shown before it changes anything.

use crate::common;

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use crate::common::{Key, World, harness_files, snapshot, write};
use mixtape_client::keep::Keeper;
use mixtape_client::plan::Action;
use mixtape_client::{apply, desired, plan};

/// A path the pass showed with the home as `~`, back as a real path.
fn expand(w: &World, shown: &str) -> PathBuf {
    shown
        .strip_prefix("~/")
        .map_or_else(|| PathBuf::from(shown), |rest| w.home().join(rest))
}

/// Gives the file (through a link too) its owner's write bit, as a copy made by an older
/// mixtaped had.
fn make_writable(path: &Path) {
    let mode = fs::metadata(path).unwrap().permissions().mode();
    fs::set_permissions(path, fs::Permissions::from_mode(mode | 0o200)).unwrap();
}

#[test]
fn edits_made_through_mixtape_links_are_kept_before_the_copy_is_updated() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let link = w.home().join(".claude/skills/gamma");
    let skill = link.join("SKILL.md");

    // The copy behind the link is read-only, so an edit through it fails when it is made.
    let refused = fs::write(&skill, "---\nname: gamma\n---\nMy improvement.\n");
    assert!(
        refused.is_err(),
        "an edit through a skill link must fail, not wait to be undone"
    );

    assert!(
        fs::write(link.join("notes.txt"), "scratch\n").is_err(),
        "nor does a new file"
    );

    // Made writable by hand (or left so by an older mixtaped), edits and a new file get in.
    make_writable(&link);
    make_writable(&skill);
    fs::write(&skill, "---\nname: gamma\n---\nMy improvement.\n").unwrap();
    write(&link.join("notes.txt"), "scratch\n");
    let agents = w.home().join(".codex/AGENTS.md");
    make_writable(&agents);
    fs::write(&agents, "# Global\nRemember: tea.\n").unwrap();

    let pass = w.apply(2, &key);
    let kept: Vec<(&str, PathBuf)> = pass
        .report
        .kept
        .iter()
        .map(|k| (k.original.as_str(), expand(&w, &k.copy)))
        .collect();
    let copy_of = |rel: &str| {
        let original = format!("~/.local/share/mixtape/sources/knowledge/{rel}");
        let (_, copy) = kept
            .iter()
            .find(|(o, _)| *o == original)
            .unwrap_or_else(|| panic!("{original} wasn't kept: {kept:?}"));
        assert!(copy.starts_with(&w.paths.replaced), "{}", copy.display());
        fs::read_to_string(copy).unwrap()
    };
    assert_eq!(
        copy_of("skills/gamma/SKILL.md"),
        "---\nname: gamma\n---\nMy improvement.\n"
    );
    assert_eq!(copy_of("skills/gamma/notes.txt"), "scratch\n");
    assert_eq!(copy_of("AGENTS.md"), "# Global\nRemember: tea.\n");
    for said in [&pass.lines, &pass.summary] {
        assert!(
            said.iter().any(|l| l.starts_with(
                "Kept 3 files edited in Mixtape's read-only copies before updating them: "
            ) && l.contains("skills/gamma/notes.txt")),
            "{said:?}"
        );
    }

    // The copy is the signed text again, read-only again.
    assert_eq!(
        fs::read_to_string(&skill).unwrap(),
        "---\nname: gamma\n---\n"
    );
    assert!(!link.join("notes.txt").exists());
    assert!(fs::write(&skill, "again").is_err());

    // With nothing to do, a run writes nothing at all, copies included.
    let before = snapshot(w.home());
    let again = w.apply(2, &key);
    assert!(again.lines.is_empty(), "{:?}", again.lines);
    assert_eq!(again.report.kept, [], "nothing new to keep");
    assert_eq!(snapshot(w.home()), before, "an idle run writes nothing");
}

#[test]
fn the_owners_own_imports_from_an_adopted_folder_stay() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(&key, &[("AGENTS.md", "# Global\nBe brief.\n")]);
    w.config.adopt = vec!["~/Knowledge".into()];
    write(&w.home().join("Knowledge/memory/me.md"), "I like tea.\n");
    let claude_md = w.home().join(".claude/CLAUDE.md");
    let before = "# Mine\n@~/Knowledge/AGENTS.md\n@~/Knowledge/memory/me.md\nOnly mine.\n";
    write(&claude_md, before);

    let pass = w.apply(1, &key);
    let after = fs::read_to_string(&claude_md).unwrap();
    let import = format!("@{}", w.copy("knowledge/AGENTS.md").display());
    assert_eq!(
        after,
        format!("# Mine\n{import}\n@~/Knowledge/memory/me.md\nOnly mine.\n"),
        "only Mixtape's own import is replaced"
    );

    // A line went (the old import), so the file as it was is kept and the summary says so.
    let kept = pass
        .report
        .kept
        .iter()
        .find(|k| k.original == "~/.claude/CLAUDE.md")
        .unwrap_or_else(|| panic!("no copy kept: {:?}", pass.report.kept));
    assert_eq!(fs::read_to_string(expand(&w, &kept.copy)).unwrap(), before);
    assert!(
        pass.summary
            .iter()
            .any(|l| l.contains("~/.claude/CLAUDE.md lost 1 line (@~/Knowledge/AGENTS.md)")),
        "{:?}",
        pass.summary
    );
    assert!(
        !pass
            .summary
            .iter()
            .any(|l| l.contains("Nothing of yours was deleted or replaced")),
        "{:?}",
        pass.summary
    );
}

#[test]
fn a_settings_file_saved_while_a_pass_runs_is_left_for_the_next_run() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let h = w.home().to_path_buf();
    let settings = h.join(".claude/settings.json");
    fs::write(&settings, "{\n  \"model\": \"opus\"\n}\n").unwrap();
    let d = desired::read(Some(&w.copy("knowledge")), Some(&w.copy("public-skills")));
    let planned = plan::plan(&h, &d, std::slice::from_ref(&w.paths.sources));
    assert!(
        planned
            .actions
            .iter()
            .any(|a| matches!(a, Action::WriteFile { path, .. } if *path == settings)),
        "{:?}",
        planned.actions
    );

    // Claude Code saves a setting between the plan and its write.
    let saved = "{\n  \"model\": \"opus\",\n  \"theme\": \"dark\"\n}\n";
    fs::write(&settings, saved).unwrap();
    let keeper = Keeper::new(&w.paths.replaced, &h, 1);
    let applied = apply::apply(&planned, &h, &keeper);
    assert_eq!(
        fs::read_to_string(&settings).unwrap(),
        saved,
        "the setting saved meanwhile stays"
    );
    assert!(
        applied
            .failed
            .iter()
            .any(|f| f.contains("~/.claude/settings.json")
                && f.contains("changed since the plan was made")),
        "{:?}",
        applied.failed
    );

    // The next run plans from what is there now and keeps it.
    w.apply(2, &key);
    let text = fs::read_to_string(&settings).unwrap();
    let v: serde_json::Value = serde_json::from_str(&text).unwrap();
    assert_eq!(v["theme"], "dark", "{text}");
    assert!(v["hooks"]["PreToolUse"].is_array(), "{text}");
}

#[test]
fn a_dry_run_before_the_first_run_shows_the_whole_plan() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    write(
        &w.home().join(".claude/skills/alpha/SKILL.md"),
        "---\nname: alpha\n---\n",
    );
    let release = common::signed(&w.manifest(1, &[&key]), &key);
    let before = harness_files(&w);
    let dry = w.run(&release, true);
    assert!(!dry.failed, "{:?}", dry.problems);
    assert_eq!(
        harness_files(&w),
        before,
        "a dry run changes no agent's files"
    );
    assert_eq!(w.state.last_applied, None);

    let real = w.apply(1, &key);
    let would: Vec<String> = dry
        .lines
        .iter()
        .filter_map(|l| l.strip_prefix("would ").map(str::to_owned))
        .collect();
    let done: Vec<String> = real
        .lines
        .iter()
        .filter(|l| !l.starts_with("Update 1 is applied"))
        .cloned()
        .collect();
    assert_eq!(would, done, "the dry run showed exactly what the run did");
    assert!(
        would
            .iter()
            .any(|l| l.starts_with("replace folder ~/.claude/skills/alpha")),
        "{would:?}"
    );
}
