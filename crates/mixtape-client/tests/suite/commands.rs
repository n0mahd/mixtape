//! Slash commands and subagents on a machine with several agents: each gets them in its
//! own format, from one folder where agents share one, with placements, exact copies,
//! kept edits and dry runs as for skills.

use crate::common;

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::Path;

use crate::common::{Key, World, exists, harness_files, link, snapshot, write};

const REVIEW: &str = "---\ndescription: Review the diff\nargument-hint: \"[focus]\"\nallowed-tools: Bash(git diff:*)\n---\nDiff: !`git diff`\n\nReview $ARGUMENTS.\n";
const REVIEWER: &str =
    "---\nname: reviewer\ndescription: Reviews code.\nmodel: sonnet\n---\nYou review code.\n";
const SCOUT: &str =
    "---\nname: scout\ndescription: Read-only recon.\ntools: Read, Grep\n---\nLook around.\n";

/// Claude Code, Codex, `OpenCode`, Pi and Grok Build set up, with one command and two
/// subagents in the store.
fn world(key: &Key) -> World {
    let w = World::with(
        key,
        &[
            ("commands/review.md", REVIEW),
            ("agents/reviewer.md", REVIEWER),
            ("agents/scout.md", SCOUT),
        ],
    );
    for marker in [".config/opencode", ".pi/agent", ".grok"] {
        fs::create_dir_all(w.home().join(marker)).unwrap();
    }
    w
}

fn read(path: &Path) -> String {
    fs::read_to_string(path).unwrap_or_else(|e| panic!("{}: {e}", path.display()))
}

#[test]
fn every_agent_gets_commands_and_subagents_in_its_own_format() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let h = w.home().to_path_buf();
    let pass = w.apply(1, &key);
    let store = |rel: &str| w.copy("knowledge").join(rel);

    // Claude Code's folder is Grok Build's too, so it holds the one link for both; Pi
    // reads the store file as it is.
    assert_eq!(
        link(&h.join(".claude/commands/review.md")),
        store("commands/review.md")
    );
    assert_eq!(
        link(&h.join(".pi/agent/prompts/review.md")),
        store("commands/review.md")
    );
    assert!(
        !exists(&h.join(".grok/commands")),
        "Grok Build reads Claude Code's"
    );
    // OpenCode gets its own file, rendered in Mixtape's copies.
    let oc = w.copy("rendered/opencode/commands/review.md");
    assert_eq!(link(&h.join(".config/opencode/commands/review.md")), oc);
    assert_eq!(
        read(&oc),
        "---\n# Made by Mixtape from commands/review.md; edit it there.\ndescription: \"Review the diff\"\n---\nDiff: !`git diff`\n\nReview $ARGUMENTS.\n"
    );
    assert!(!exists(&h.join(".codex/prompts")), "Codex has no commands");

    for name in ["reviewer", "scout"] {
        let md = format!("{name}.md");
        assert_eq!(
            link(&h.join(".claude/agents").join(&md)),
            store(&format!("agents/{md}"))
        );
    }
    assert_eq!(
        link(&h.join(".config/opencode/agents/reviewer.md")),
        w.copy("rendered/opencode/agents/reviewer.md")
    );
    assert_eq!(
        link(&h.join(".codex/agents/reviewer.toml")),
        w.copy("rendered/codex/agents/reviewer.toml")
    );
    // A subagent limited to some tools isn't given to agents that name tools differently.
    assert!(!exists(&h.join(".config/opencode/agents/scout.md")));
    assert!(!exists(&h.join(".codex/agents/scout.toml")));
    for agent in ["OpenCode", "Codex"] {
        let want = format!(
            "subagent scout isn't written for {agent}: it sets `tools`, which {agent} has no way to carry over"
        );
        assert!(pass.problems.contains(&want), "{want}: {:?}", pass.problems);
    }
    assert!(
        pass.summary[0].contains("linked 5 skills, 1 command, 2 subagents"),
        "{:?}",
        pass.summary
    );

    let before = snapshot(&h);
    let again = w.apply(1, &key);
    assert_eq!(snapshot(&h), before, "a second run changes nothing");
    assert!(
        !again.lines.iter().any(|l| l.starts_with("write")),
        "{:?}",
        again.lines
    );
}

#[test]
fn an_agent_switched_off_loses_its_link_and_its_rendered_copy() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let h = w.home().to_path_buf();
    w.apply(1, &key);
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some(
            "[command.review]\noff = [\"open-code\", \"grok\"]\n\n[agent.reviewer]\noff = [\"codex\"]\n",
        ),
    )]);
    let pass = w.apply(2, &key);
    assert!(!exists(&h.join(".config/opencode/commands/review.md")));
    assert!(!exists(&w.copy("rendered/opencode/commands/review.md")));
    assert!(!exists(&h.join(".codex/agents/reviewer.toml")));
    assert!(!exists(&w.copy("rendered/codex/agents/reviewer.toml")));
    assert!(exists(&h.join(".config/opencode/agents/reviewer.md")));
    // Grok Build reads Claude Code's only folder and has no switch for one command.
    assert!(exists(&h.join(".claude/commands/review.md")));
    assert!(
        pass.problems.iter().any(|p| p.starts_with(
            "command review is off for Grok Build, but Mixtape can't hide it from them"
        )),
        "{:?}",
        pass.problems
    );

    // Off for Claude Code only: Grok Build gets its own folder instead.
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some("[command.review]\noff = [\"claude-code\"]\n"),
    )]);
    w.apply(3, &key);
    assert!(!exists(&h.join(".claude/commands/review.md")));
    assert_eq!(
        link(&h.join(".grok/commands/review.md")),
        w.copy("knowledge/commands/review.md")
    );
}

#[test]
fn an_own_file_stays_unless_it_is_the_same_bytes() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let h = w.home().to_path_buf();
    // Brought into Mixtape from this machine: the same bytes, so it becomes the link.
    write(&h.join(".claude/commands/review.md"), REVIEW);
    // The person's own, different: left alone and reported.
    write(
        &h.join(".claude/agents/reviewer.md"),
        "---\nname: reviewer\n---\nMine.\n",
    );
    let pass = w.apply(1, &key);
    assert_eq!(
        link(&h.join(".claude/commands/review.md")),
        w.copy("knowledge/commands/review.md")
    );
    assert!(
        pass.report.kept.is_empty(),
        "nothing was lost, so nothing is kept"
    );
    assert_eq!(
        read(&h.join(".claude/agents/reviewer.md")),
        "---\nname: reviewer\n---\nMine.\n"
    );
    assert!(
        pass.problems.contains(
            &"~/.claude/agents/reviewer.md is your own folder or file, so Mixtape didn't link its subagent reviewer.md there"
                .to_owned()
        ),
        "{:?}",
        pass.problems
    );
}

#[test]
fn an_edited_rendered_copy_is_kept_before_it_is_replaced() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let h = w.home().to_path_buf();
    w.apply(1, &key);
    let rendered = w.copy("rendered/opencode/agents/reviewer.md");
    assert_eq!(
        fs::metadata(&rendered).unwrap().permissions().mode() & 0o777,
        0o444
    );
    // Someone saved over it through the link (an editor's save makes a new, writable file).
    fs::remove_file(&rendered).unwrap();
    write(&rendered, "edited on this machine\n");
    w.change_knowledge(&[(
        "agents/reviewer.md",
        Some("---\nname: reviewer\ndescription: Reviews code, carefully.\n---\nYou review code.\n"),
    )]);
    let pass = w.apply(2, &key);
    assert!(read(&rendered).contains("Reviews code, carefully."));
    assert_eq!(pass.report.kept.len(), 1, "{:?}", pass.lines);
    let copy = h.join(pass.report.kept[0].copy.trim_start_matches("~/"));
    assert_eq!(read(&copy), "edited on this machine\n");
}

#[test]
fn a_dry_run_names_the_rendered_files_and_changes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let before = harness_files(&w);
    let release = common::signed(&w.manifest(1, &[&key]), &key);
    let dry = w.run(&release, true);
    for line in [
        "would write ~/.local/share/mixtape/sources/rendered/opencode/commands/review.md (Mixtape's OpenCode copy of command review)",
        "would write ~/.local/share/mixtape/sources/rendered/codex/agents/reviewer.toml (Mixtape's Codex copy of subagent reviewer)",
    ] {
        assert!(
            dry.lines.contains(&line.to_owned()),
            "{line}: {:?}",
            dry.lines
        );
    }
    assert_eq!(harness_files(&w), before);
    assert!(!exists(&w.copy("rendered")));
}

#[test]
fn files_that_break_the_installable_rule_are_skipped() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let h = w.home().to_path_buf();
    let remote = w.knowledge_remote();
    fs::write(remote.join("commands/binary.md"), [0xff, 0xfe, 0x00]).unwrap();
    // A link to a hidden file elsewhere in the repo; one leaving the repo refuses the whole
    // update (`installable::an_update_with_a_link_out_of_the_repo_is_refused_whole`).
    fs::create_dir_all(remote.join(".private")).unwrap();
    fs::write(remote.join(".private/x.md"), "# x\n").unwrap();
    std::os::unix::fs::symlink("../.private/x.md", remote.join("commands/outside.md")).unwrap();
    w.change_knowledge(&[]);
    let pass = w.apply(1, &key);
    for (name, why) in [
        ("binary.md", "it isn't text (UTF-8)"),
        ("outside.md", "external symlink"),
    ] {
        let want = format!("command {name} skipped: {why}");
        assert!(pass.problems.contains(&want), "{want}: {:?}", pass.problems);
        assert!(!exists(&h.join(".claude/commands").join(name)));
    }
}
