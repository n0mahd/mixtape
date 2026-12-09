//! Golden tests for slash commands and subagents: store files in Claude Code's format
//! (`tests/fixtures/commands/<name>.md`, shaped like the examples in each agent's docs)
//! and the file Mixtape writes for each other agent (`<name>.<format>.<ext>`). Run with
//! `BLESS=1` to rewrite the expected files from the current output, then review the diff.
//! The expected `OpenCode` and Codex files were loaded by `OpenCode` 2.4.2 (`opencode debug
//! agents`) and Codex 0.172.0 (`codex debug prompt-input`) in a throwaway home.

use std::fs;
use std::path::PathBuf;

use mixtape_core::catalog::DefKind::{self, Agent, Command};
use mixtape_harness::commands::{Format, Rendered, parse, render, to_store};

fn fixture(name: &str) -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("tests/fixtures/commands")
        .join(name)
}

fn rendered(kind: DefKind, format: Format, name: &str) -> Rendered {
    let text = fs::read_to_string(fixture(&format!("{name}.md"))).unwrap();
    render(kind, format, name, &parse(&text).unwrap())
}

fn golden(kind: DefKind, format: Format, name: &str) {
    let Rendered::File(bytes) = rendered(kind, format, name) else {
        panic!("{name} wasn't rendered for {format:?}");
    };
    let ext = if format == Format::Codex {
        "toml"
    } else {
        "md"
    };
    let path = fixture(&format!("{name}.{}.{ext}", format.id()));
    if std::env::var_os("BLESS").is_some() {
        fs::write(&path, &bytes).unwrap();
    }
    let want = fs::read(&path).unwrap_or_else(|e| panic!("{}: {e}", path.display()));
    assert_eq!(
        String::from_utf8_lossy(&bytes),
        String::from_utf8_lossy(&want),
        "{}",
        path.display()
    );
}

#[test]
fn claude_code_grok_and_pi_link_the_store_file() {
    for name in ["review", "plain", "forked"] {
        assert_eq!(rendered(Command, Format::Claude, name), Rendered::Store);
    }
    for name in ["reviewer", "scout", "guarded"] {
        assert_eq!(rendered(Agent, Format::Claude, name), Rendered::Store);
    }
}

#[test]
fn opencode_commands_keep_the_description_and_the_whole_prompt() {
    golden(Command, Format::OpenCode, "review");
    golden(Command, Format::OpenCode, "plain");
}

#[test]
fn subagents_that_carry_over_are_written_for_opencode_and_codex() {
    golden(Agent, Format::OpenCode, "reviewer");
    golden(Agent, Format::Codex, "reviewer");
}

#[test]
fn what_would_change_what_it_does_is_not_written() {
    let skip = |kind, format, name| match rendered(kind, format, name) {
        Rendered::Skip(why) => why,
        other => panic!("{name}: {other:?}"),
    };
    assert_eq!(
        skip(Command, Format::OpenCode, "forked"),
        "it sets `context` and `agent`, which OpenCode has no way to carry over"
    );
    assert_eq!(
        skip(Agent, Format::OpenCode, "scout"),
        "it sets `tools`, which OpenCode has no way to carry over"
    );
    assert_eq!(
        skip(Agent, Format::Codex, "guarded"),
        "it sets `permissionMode` and `hooks`, which Codex has no way to carry over"
    );
}

#[test]
fn codex_needs_a_description_and_a_prompt() {
    let def = parse("---\nname: x\n---\nDo it.\n").unwrap();
    assert_eq!(
        render(Agent, Format::Codex, "x", &def),
        Rendered::Skip("it has no description, which Codex requires".to_owned())
    );
    let def = parse("---\ndescription: d\n---\n\n").unwrap();
    assert!(matches!(
        render(Agent, Format::Codex, "x", &def),
        Rendered::Skip(_)
    ));
}

#[test]
fn what_mixtape_wrote_comes_back_as_the_store_file_minus_what_it_dropped() {
    let back = |kind, format: Format, name: &str| {
        let ext = if format == Format::Codex {
            "toml"
        } else {
            "md"
        };
        let text = fs::read_to_string(fixture(&format!("{name}.{}.{ext}", format.id()))).unwrap();
        to_store(kind, format, name, &text).unwrap()
    };
    let reviewer = back(Agent, Format::Codex, "reviewer");
    assert_eq!(reviewer, back(Agent, Format::OpenCode, "reviewer"));
    assert!(
        reviewer.starts_with(
            "---\nname: reviewer\ndescription: \"Reviews code for correctness and \\\"obvious\\\" risks. Use after any change.\"\n---\nYou are a careful code reviewer.\n"
        ),
        "{reviewer}"
    );
    // Rendering the brought-in file again gives the same agent file.
    let def = parse(&reviewer).unwrap();
    let Rendered::File(again) = render(Agent, Format::Codex, "reviewer", &def) else {
        panic!()
    };
    let want = fs::read_to_string(fixture("reviewer.codex.toml")).unwrap();
    assert_eq!(String::from_utf8(again).unwrap(), want);
    let review = back(Command, Format::OpenCode, "review");
    assert!(
        review.starts_with(
            "---\ndescription: \"Review the staged changes: correctness first\"\n---\n## Context\n"
        ),
        "{review}"
    );
    let claude = fs::read_to_string(fixture("review.md")).unwrap();
    assert_eq!(
        to_store(Command, Format::Claude, "review", &claude).unwrap(),
        claude
    );
}

#[test]
fn what_would_be_lost_is_not_brought_in() {
    let oc = "---\ndescription: Build\nmode: primary\n---\nBuild it.\n";
    assert_eq!(
        to_store(Agent, Format::OpenCode, "build", oc),
        Err("it is one of OpenCode's main agents, not a subagent".to_owned())
    );
    let oc = "---\ndescription: Test\nagent: plan\nsubtask: true\n---\nTest $1.\n";
    assert_eq!(
        to_store(Command, Format::OpenCode, "test", oc),
        Err("it sets `agent` and `subtask`, which Mixtape's format has no way to carry".to_owned())
    );
    let codex = "name = \"x\"\ndescription = \"d\"\ndeveloper_instructions = \"p\"\nsandbox_mode = \"read-only\"\n";
    assert_eq!(
        to_store(Agent, Format::Codex, "x", codex),
        Err("it sets `sandbox_mode`, which Mixtape's format has no way to carry".to_owned())
    );
}
