//! A hook runs on a machine only where it can: mixtaped skips one whose wrapped script isn't
//! on the machine or can't run there (and says so), and one limited to other machines
//! (silently) (decision "A hook brought into Mixtape carries its script").

use std::fmt::Write as _;
use std::fs;
use std::os::unix::fs::PermissionsExt as _;

use crate::common::{Key, World, signed, write};
use mixtape_core::kernel::HarnessKind;

fn hook(command: &str, machines: Option<&str>) -> (String, String) {
    let mut toml = "description = \"Wrapped\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\n".to_owned();
    if let Some(m) = machines {
        let _ = writeln!(toml, "machines = [\"{m}\"]");
    }
    (
        toml,
        format!("#!/bin/sh\n# Brought into Mixtape.\n{command}\n"),
    )
}

/// Runs one update holding the hook `wrapped` and the plain `guard`; returns the report's
/// problems, Claude Code's settings and how many hooks Claude Code got. Each problem the
/// report carries is in the output once at most.
fn run(w: &mut World, key: &Key) -> (Vec<String>, String, u32) {
    let (problems, settings, managed, _) = run_lines(w, key);
    (problems, settings, managed)
}

fn run_lines(w: &mut World, key: &Key) -> (Vec<String>, String, u32, Vec<String>) {
    let release = signed(&w.manifest(1, &[key]), key);
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    let settings = fs::read_to_string(w.home().join(".claude/settings.json")).unwrap_or_default();
    let managed = pass
        .report
        .harnesses
        .iter()
        .find(|r| r.kind == HarnessKind::ClaudeCode)
        .map_or(0, |r| r.hooks_managed);
    (pass.report.problems, settings, managed, pass.lines)
}

fn world(command: &str, machines: Option<&str>) -> (World, Key) {
    let key = Key::new(1, "Laptop");
    let (toml, script) = hook(command, machines);
    let w = World::with(
        &key,
        &[
            ("hooks/wrapped/hook.toml", &toml),
            ("hooks/wrapped/run.sh", &script),
        ],
    );
    (w, key)
}

#[test]
fn a_wrapped_script_missing_here_skips_the_hook_and_says_so() {
    let (mut w, key) = world("python3 ~/.claude/hooks/guard.py", None);
    let (problems, settings, managed) = run(&mut w, &key);
    assert!(
        problems.contains(
            &"hook wrapped skipped here: ~/.claude/hooks/guard.py is not on this machine"
                .to_owned()
        ),
        "{problems:?}"
    );
    assert!(!settings.contains("mixtape:wrapped"), "{settings}");
    assert!(
        settings.contains("mixtape:guard"),
        "the other hook still goes in"
    );
    assert_eq!(managed, 1);

    // Once the script is on the machine, the next pass installs it.
    write(&w.home().join(".claude/hooks/guard.py"), "print(1)\n");
    let (problems, settings, managed) = run(&mut w, &key);
    assert!(
        !problems.iter().any(|p| p.contains("hook wrapped")),
        "{problems:?}"
    );
    assert!(settings.contains("mixtape:wrapped"), "{settings}");
    assert_eq!(managed, 2);

    // If the script later disappears from the machine, the next pass removes the
    // previously installed Mixtape hook entry so Claude doesn't run a broken command.
    fs::remove_file(w.home().join(".claude/hooks/guard.py")).unwrap();
    let (problems, settings, managed) = run(&mut w, &key);
    assert!(
        problems.contains(
            &"hook wrapped skipped here: ~/.claude/hooks/guard.py is not on this machine"
                .to_owned()
        ),
        "{problems:?}"
    );
    assert!(
        !settings.contains("mixtape:wrapped"),
        "missing script must remove the old managed hook entry: {settings}"
    );
    assert!(settings.contains("mixtape:guard"), "{settings}");
    assert_eq!(managed, 1);
}

#[test]
fn a_wrapped_script_that_cant_run_here_skips_the_hook() {
    let (mut w, key) = world("~/bin/guard", None);
    let tool = w.home().join("bin/guard");
    write(&tool, "#!/bin/sh\nexit 0\n");
    fs::set_permissions(&tool, fs::Permissions::from_mode(0o644)).unwrap();
    let (problems, settings, _) = run(&mut w, &key);
    assert!(
        problems.contains(
            &"hook wrapped skipped here: ~/bin/guard is not runnable on this machine".to_owned()
        ),
        "{problems:?}"
    );
    assert!(!settings.contains("mixtape:wrapped"), "{settings}");

    // A folder where the script should be isn't a script either.
    let (mut w, key) = world("python3 ~/bin", None);
    fs::create_dir_all(w.home().join("bin")).unwrap();
    let (problems, _, _) = run(&mut w, &key);
    assert!(
        problems
            .contains(&"hook wrapped skipped here: ~/bin is not a file on this machine".to_owned()),
        "{problems:?}"
    );
}

#[test]
fn a_hook_for_other_machines_is_left_out_silently() {
    let (mut w, key) = world("echo hi", Some("other-machine"));
    let (problems, settings, managed) = run(&mut w, &key);
    assert!(
        !problems.iter().any(|p| p.contains("wrapped")),
        "{problems:?}"
    );
    assert!(!settings.contains("mixtape:wrapped"), "{settings}");
    assert_eq!(managed, 1);

    // Its own machine (by the name it was paired under, ignoring case) gets it.
    let (mut w, key) = world("echo hi", Some("BOX"));
    let (_, settings, managed) = run(&mut w, &key);
    assert!(settings.contains("mixtape:wrapped"), "{settings}");
    assert_eq!(managed, 2);
}

#[test]
fn a_hook_calling_its_own_copy_needs_nothing_from_the_machine() {
    let key = Key::new(1, "Laptop");
    let (toml, script) = hook("python3 \"$(dirname \"$0\")/guard.py\"", None);
    let mut w = World::with(
        &key,
        &[
            ("hooks/wrapped/hook.toml", &toml),
            ("hooks/wrapped/run.sh", &script),
            ("hooks/wrapped/guard.py", "print(1)\n"),
        ],
    );
    let (problems, settings, managed) = run(&mut w, &key);
    assert!(
        !problems.iter().any(|p| p.contains("wrapped")),
        "{problems:?}"
    );
    assert!(settings.contains("mixtape:wrapped"), "{settings}");
    assert_eq!(managed, 2);
}

#[test]
fn a_skipped_hook_is_said_once_and_reported_every_pass() {
    let (mut w, key) = world("python3 ~/.claude/hooks/guard.py", None);
    let line = "hook wrapped skipped here: ~/.claude/hooks/guard.py is not on this machine";
    let (problems, _, _, lines) = run_lines(&mut w, &key);
    assert!(problems.contains(&line.to_owned()), "{problems:?}");
    assert!(
        lines.contains(&line.to_owned()),
        "said the first time: {lines:?}"
    );
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    let item = pass
        .report
        .problem_items
        .iter()
        .find(|p| p.text == line)
        .expect("reported with its kind");
    assert_eq!(
        item.kind,
        mixtape_core::distribution::ProblemKind::HookSkipped {
            name: "wrapped".to_owned()
        }
    );
    let (problems, _, _, lines) = run_lines(&mut w, &key);
    assert!(
        problems.contains(&line.to_owned()),
        "still reported: {problems:?}"
    );
    assert!(
        !lines.contains(&line.to_owned()),
        "not said again: {lines:?}"
    );
}

/// Every script a line runs is checked, wherever it sits in the line.
#[test]
fn every_script_on_the_line_is_checked() {
    for command in [
        "jq -c . | python3 ~/.claude/hooks/guard.py",
        "timeout 10 python3 ~/.claude/hooks/guard.py",
        "command python3 ~/.claude/hooks/guard.py",
        "python3 -W ignore ~/.claude/hooks/guard.py",
        "uv run --with requests ~/.claude/hooks/guard.py",
        "python3 ~/a.py && python3 ~/.claude/hooks/guard.py",
    ] {
        let (mut w, key) = world(command, Some("box"));
        write(&w.home().join("a.py"), "print(1)\n");
        let (problems, settings, _) = run(&mut w, &key);
        assert!(
            problems.contains(
                &"hook wrapped skipped here: ~/.claude/hooks/guard.py is not on this machine"
                    .to_owned()
            ),
            "{command}: {problems:?}"
        );
        assert!(!settings.contains("mixtape:wrapped"), "{command}");
    }
}

/// A hook meant for every machine whose line Mixtape can't read for sure, or that names a
/// path missing here, isn't installed; limited to this machine, it is.
#[test]
fn a_line_mixtape_cant_read_for_sure_runs_only_where_limited() {
    let (mut w, key) = world("cd ~/.claude/hooks && python3 guard.py", None);
    let (problems, settings, _) = run(&mut w, &key);
    assert!(
        problems.iter().any(|p| p
            .starts_with("hook wrapped skipped here: Mixtape can't tell what its command needs")),
        "{problems:?}"
    );
    assert!(!settings.contains("mixtape:wrapped"));
    let (mut w, key) = world("cd ~/.claude/hooks && python3 guard.py", Some("box"));
    let (_, settings, _) = run(&mut w, &key);
    assert!(
        settings.contains("mixtape:wrapped"),
        "the owner chose this machine"
    );

    let (mut w, key) = world("cat ~/notes/rules.json", None);
    let (problems, settings, _) = run(&mut w, &key);
    assert!(
        problems.contains(
            &"hook wrapped skipped here: ~/notes/rules.json is not on this machine".to_owned()
        ),
        "{problems:?}"
    );
    assert!(!settings.contains("mixtape:wrapped"));
}

/// A wrapper line holding `$` and a character of more than one byte reads like any other.
#[test]
fn a_non_ascii_character_after_a_dollar_is_read() {
    let (mut w, key) = world("echo \"cost: $€\"", None);
    let (problems, settings, _) = run(&mut w, &key);
    assert!(
        !problems.iter().any(|p| p.contains("wrapped")),
        "{problems:?}"
    );
    assert!(settings.contains("mixtape:wrapped"), "{settings}");
}

/// A wrapper calling its own copy is skipped when the copy isn't in its folder.
#[test]
fn an_own_copy_missing_from_the_folder_skips_the_hook() {
    let (mut w, key) = world("python3 \"$(dirname \"$0\")/guard.py\"", None);
    let (problems, settings, _) = run(&mut w, &key);
    assert!(
        problems.contains(
            &"hook wrapped skipped: its run.sh calls guard.py, which isn't in its folder"
                .to_owned()
        ),
        "{problems:?}"
    );
    assert!(!settings.contains("mixtape:wrapped"));
}

/// `machines = []` would run nowhere: refused, and said.
#[test]
fn an_empty_machines_list_is_refused_and_said() {
    let key = Key::new(1, "Laptop");
    let toml = "description = \"W\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\nmachines = []\n";
    let mut w = World::with(
        &key,
        &[
            ("hooks/wrapped/hook.toml", toml),
            ("hooks/wrapped/run.sh", "#!/bin/sh\nexit 0\n"),
        ],
    );
    let (problems, settings, _) = run(&mut w, &key);
    assert!(
        problems.contains(
            &"hook wrapped skipped: its machines list is empty, so it would run on no machine"
                .to_owned()
        ),
        "{problems:?}"
    );
    assert!(!settings.contains("mixtape:wrapped"));
}

/// A dry run (as `mixtaped status`) shows every hook skipped here, said before or not.
#[test]
fn a_dry_run_shows_every_skip() {
    let (mut w, key) = world("python3 ~/.claude/hooks/guard.py", None);
    let line = "hook wrapped skipped here: ~/.claude/hooks/guard.py is not on this machine";
    run_lines(&mut w, &key);
    let release = signed(&w.manifest(1, &[&key]), &key);
    let dry = w.run(&release, true);
    assert!(dry.lines.contains(&line.to_owned()), "{:?}", dry.lines);
}

/// A file the line writes by a redirect (a log) is a path, not a script: it needn't exist
/// or be runnable. One it reads must be there.
#[test]
fn a_redirect_target_is_not_a_script() {
    for (command, input) in [
        (
            "python3 \"$(dirname \"$0\")/guard.py\" >> ~/.claude/hook.log",
            false,
        ),
        (
            "python3 \"$(dirname \"$0\")/guard.py\" 2>>~/.claude/hook.err",
            false,
        ),
        ("python3 \"$(dirname \"$0\")/guard.py\" &>/dev/null", false),
        (
            "python3 \"$(dirname \"$0\")/guard.py\" < ~/.claude/in.json",
            true,
        ),
    ] {
        let key = Key::new(1, "Laptop");
        let (toml, script) = hook(command, None);
        let mut w = World::with(
            &key,
            &[
                ("hooks/wrapped/hook.toml", &toml),
                ("hooks/wrapped/run.sh", &script),
                ("hooks/wrapped/guard.py", "print(1)\n"),
            ],
        );
        let (problems, settings, _) = run(&mut w, &key);
        if input {
            assert!(
                problems.contains(
                    &"hook wrapped skipped here: ~/.claude/in.json is not on this machine"
                        .to_owned()
                ),
                "{command}: {problems:?}"
            );
            write(&w.home().join(".claude/in.json"), "{}\n");
            let (_, settings, _) = run(&mut w, &key);
            assert!(settings.contains("mixtape:wrapped"), "{command}");
        } else {
            assert!(
                !problems.iter().any(|p| p.contains("wrapped")),
                "{command}: {problems:?}"
            );
            assert!(settings.contains("mixtape:wrapped"), "{command}");
        }
    }
}
