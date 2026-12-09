//! `mixtape_fs::outside::scan` on a real temporary home: folders, links into the home, links
//! into a tool root, broken links, Codex system skills, Claude Code plugins, memory and
//! hooks.

use std::fs;
use std::os::unix::fs::symlink;
use std::path::Path;

use mixtape_core::catalog::SkillHome;
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_fs::outside::{self, HookOwner, NoteState, Origin, Rules};
use mixtape_fs::{Project, Sources};

fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

fn skill(dir: &Path, body: &str) {
    write(
        &dir.join("SKILL.md"),
        &format!("---\ndescription: x\n---\n{body}\n"),
    );
}

struct Home {
    _tmp: tempfile::TempDir,
    _tools: tempfile::TempDir,
    sources: Sources,
    rules: Rules,
}

fn home() -> Home {
    let tmp = tempfile::tempdir().unwrap();
    let tools = tempfile::tempdir().unwrap();
    let h = tmp.path().canonicalize().unwrap();
    let k = h.join("Knowledge");
    let shop = h.join("Projects/shop");
    fs::create_dir_all(shop.join(".git")).unwrap();
    write(&shop.join("AGENTS.md"), "# Shop\n");
    fs::create_dir_all(h.join(".codex")).unwrap();

    // Agents' own skill folders.
    let claude = h.join(".claude/skills");
    skill(&claude.join("own"), "mine");
    symlink("/etc/hostname", claude.join("own/leak")).unwrap();
    skill(&shop.join("tools/linked"), "in the shop repo");
    symlink(shop.join("tools/linked"), claude.join("linked")).unwrap();
    let tool_skill = tools.path().join("share/sometool/skills/tooled");
    skill(&tool_skill, "a tool's");
    symlink(&tool_skill, claude.join("tooled")).unwrap();
    skill(&h.join(".cua-driver/skills/dotted"), "cua's");
    symlink(h.join(".cua-driver/skills/dotted"), claude.join("dotted")).unwrap();
    symlink(h.join("nowhere"), claude.join("gone")).unwrap();
    skill(&k.join("skills/frommixtape"), "in mixtape");
    symlink(k.join("skills/frommixtape"), claude.join("frommixtape")).unwrap();
    // Codex sees `own` through a link to Claude's folder: one skill, two agents.
    fs::create_dir_all(h.join(".codex/skills")).unwrap();
    symlink(claude.join("own"), h.join(".codex/skills/own")).unwrap();
    // Clashes with Mixtape's skills.
    skill(&claude.join("same"), "identical");
    skill(&k.join("skills/same"), "identical");
    skill(&claude.join("diff"), "theirs");
    skill(&k.join("skills/diff"), "mixtape's");
    skill(&claude.join("kept"), "left outside");
    write(
        &k.join("mixtape/placements.toml"),
        "[keep]\nitems = [\"skill:~/.claude/skills/kept\"]\n\n[project.shop.stock]\noff = [\"codex\"]\n",
    );

    // Built in and plugins.
    skill(&h.join(".codex/skills/.system/imagegen"), "codex's");
    let plugin = h.join(".claude/plugins/cache/market/pr/1.0");
    skill(&plugin.join("skills/review"), "plugin");
    write(
        &h.join(".claude/plugins/installed_plugins.json"),
        &format!(
            r#"{{"version":2,"plugins":{{"pr@market":[{{"scope":"user","installPath":"{}"}}]}}}}"#,
            plugin.display()
        ),
    );
    symlink(plugin.join("skills/review"), claude.join("review")).unwrap();
    // A link inside a plugin's skills folder isn't one of its skills.
    skill(&h.join("elsewhere/linked"), "not the plugin's");
    symlink(h.join("elsewhere/linked"), plugin.join("skills/linked")).unwrap();

    // Hooks: the owner's, Herdr's and Mixtape's own.
    write(
        &h.join(".claude/settings.json"),
        r#"{"hooks":{
          "PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"python3 ~/.claude/hooks/no-worktrees.py","timeout":10}]}],
          "Notification":[{"hooks":[{"type":"command","command":"notify-send hi"}]}],
          "Stop":[{"hooks":[
            {"type":"command","command":"~/.claude/hooks/herdr-agent-state.sh"},
            {"type":"command","command":"/x/hooks/guard/run.sh # mixtape:guard"}]}]}}"#,
    );

    // Claude Code's memory for the shop project, and for a repo Mixtape doesn't know.
    let notes = mixtape_harness::claude_project_memory(&h, &shop);
    write(&notes.join("new.md"), "---\nname: new\n---\nNew.\n");
    write(&notes.join("same.md"), "Same.\n");
    write(&notes.join("differs.md"), "Here.\n");
    write(&k.join("memory/projects/shop/same.md"), "Same.\n");
    write(&k.join("memory/projects/shop/differs.md"), "There.\n");
    write(
        &h.join(".claude/projects/-elsewhere-repo/memory/a.md"),
        "A\n",
    );

    // A project skill in Claude's own folder, and one that's also Global.
    skill(&shop.join(".claude/skills/claude-only"), "only claude");
    skill(&shop.join(".agents/skills/stock"), "stock");
    skill(&shop.join(".agents/skills/same"), "identical");

    let sources = Sources {
        home: h.clone(),
        knowledge: k,
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: shop,
        }],
    };
    let mut rules = Rules::default();
    rules.tool_roots.push(tools.path().canonicalize().unwrap());
    Home {
        _tmp: tmp,
        _tools: tools,
        sources,
        rules,
    }
}

#[test]
fn everything_outside_is_classified() {
    let h = home();
    let catalog = mixtape_fs::load_catalog(&h.sources);
    let harnesses = mixtape_fs::scan_harnesses(&h.sources);
    let out = outside::scan(&h.sources, &catalog, &harnesses, &h.rules);
    let by = |name: &str| {
        out.skills
            .iter()
            .find(|s| s.name == name)
            .unwrap_or_else(|| panic!("{name} missing from {:?}", out.skills))
    };

    let own = by("own");
    assert_eq!(own.origin, Origin::OwnFolder);
    assert_eq!(own.key, "skill:~/.claude/skills/own");
    assert!(own.entries.contains(&"~/.codex/skills/own".to_owned()));
    assert!(
        own.kinds.contains(&HarnessKind::ClaudeCode) && own.kinds.contains(&HarnessKind::Codex)
    );
    assert!(own.blocked().is_none() && own.clash.is_none());
    assert_eq!(own.left_out, ["leak"]);
    assert_eq!(out.skills.iter().filter(|s| s.name == "own").count(), 1);

    let linked = by("linked");
    assert!(matches!(linked.origin, Origin::Linked { .. }));
    assert_eq!(linked.project.as_ref().map(Slug::as_str), Some("shop"));
    assert!(linked.blocked().is_none());

    let tooled = by("tooled");
    assert_eq!(
        tooled.blocked().as_deref(),
        Some("Installed by sometool"),
        "{tooled:?}"
    );
    assert!(tooled.real.is_none());
    assert_eq!(
        by("dotted").blocked().as_deref(),
        Some("Installed by cua-driver")
    );
    assert!(matches!(by("gone").origin, Origin::Broken { .. }));
    assert!(out.skills.iter().all(|s| s.name != "frommixtape"));
    assert!(out.skills.iter().all(|s| s.name != "review"));

    let same = by("same").clash.clone().unwrap();
    assert!(same.same && same.home == SkillHome::Private);
    assert!(!by("diff").clash.clone().unwrap().same);
    assert!(by("kept").kept && !by("own").kept);

    let built: Vec<(HarnessKind, &str)> = out
        .built_in
        .iter()
        .map(|b| (b.agent, b.name.as_str()))
        .collect();
    assert!(
        built.contains(&(HarnessKind::Codex, "imagegen")),
        "{built:?}"
    );
    assert!(
        built.contains(&(HarnessKind::ClaudeCode, "pr:review")),
        "{built:?}"
    );
    assert!(
        built.contains(&(HarnessKind::ClaudeCode, "review")),
        "{built:?}"
    );
    assert!(
        !built.contains(&(HarnessKind::ClaudeCode, "pr:linked")),
        "{built:?}"
    );

    let hook = |part: &str| out.hooks.iter().find(|h| h.command.contains(part)).unwrap();
    let mine = hook("no-worktrees");
    assert_eq!(mine.owner, HookOwner::Owner);
    assert!(mine.blocked().is_none());
    assert_eq!(mine.name, "no-worktrees");
    assert!(mine.key.starts_with("hook:~/.claude/settings.json#") && !mine.key.contains("python"));
    assert_eq!(hook("herdr").blocked().as_deref(), Some("Added by Herdr"));
    assert!(hook("notify").blocked().unwrap().contains("Notification"));
    assert!(
        out.hooks
            .iter()
            .all(|h| !h.command.contains("mixtape:guard"))
    );

    let notes = &out.memory[0];
    assert_eq!(notes.project.as_str(), "shop");
    let state = |f: &str| notes.notes.iter().find(|n| n.file == f).unwrap().state;
    assert_eq!(state("new.md"), NoteState::New);
    assert_eq!(state("same.md"), NoteState::Same);
    assert_eq!(state("differs.md"), NoteState::Differs);
    assert_eq!(out.stray_memory.len(), 1);
    assert_eq!(out.stray_memory[0].key, "-elsewhere-repo");

    assert_eq!(out.claude_only.len(), 1);
    assert_eq!(out.claude_only[0].name, "claude-only");
    assert_eq!(out.duplicates.len(), 1);
    assert!(out.duplicates[0].same && out.duplicates[0].name.as_str() == "same");
    assert_eq!(out.switched_off.len(), 1);
    assert_eq!(out.switched_off[0].agents, [HarnessKind::Codex]);
}

#[test]
fn the_page_cache_and_the_machines_count_agree_with_a_full_scan() {
    use mixtape_fs::read_cache::ReadCache;
    use mixtape_fs::skill_folder::{same_named, same_named_with};
    let h = home();
    let catalog = mixtape_fs::load_catalog(&h.sources);
    let harnesses = mixtape_fs::scan_harnesses(&h.sources);
    let plain = outside::scan(&h.sources, &catalog, &harnesses, &h.rules);
    let cache = ReadCache::new();
    for _ in 0..2 {
        let cached = outside::scan_with(&h.sources, &catalog, &harnesses, &h.rules, Some(&cache));
        assert_eq!(format!("{cached:?}"), format!("{plain:?}"));
        assert_eq!(
            same_named_with(&h.sources, &catalog, &harnesses, Some(&cache)),
            same_named(&h.sources, &catalog, &harnesses)
        );
    }
    // A clash that changes is seen through the cache.
    write(
        &h.sources.knowledge.join("skills/same/SKILL.md"),
        "---\ndescription: x\n---\nnow different\n",
    );
    let plain = outside::scan(&h.sources, &catalog, &harnesses, &h.rules);
    let cached = outside::scan_with(&h.sources, &catalog, &harnesses, &h.rules, Some(&cache));
    assert_eq!(format!("{cached:?}"), format!("{plain:?}"));
    assert!(
        !plain
            .skills
            .iter()
            .find(|s| s.name == "same")
            .unwrap()
            .clash
            .clone()
            .unwrap()
            .same
    );
    assert_eq!(
        outside::skills_outside_count(&h.sources, &h.rules),
        plain.skills.iter().filter(|s| !s.kept).count()
    );
}

#[test]
fn a_memory_folder_already_linked_is_not_outside() {
    let h = home();
    let notes =
        mixtape_harness::claude_project_memory(&h.sources.home, &h.sources.projects[0].root);
    fs::remove_dir_all(&notes).unwrap();
    symlink(h.sources.knowledge.join("memory/projects/shop"), &notes).unwrap();
    let catalog = mixtape_fs::load_catalog(&h.sources);
    let out = outside::scan(&h.sources, &catalog, &[], &h.rules);
    assert!(out.memory.is_empty());
}

#[test]
fn commands_and_subagents_outside_mixtape_are_found_once_in_their_own_format() {
    let tmp = tempfile::tempdir().unwrap();
    let h = tmp.path().canonicalize().unwrap();
    let k = h.join("Knowledge");
    for marker in [".claude", ".config/opencode", ".codex", ".grok"] {
        fs::create_dir_all(h.join(marker)).unwrap();
    }
    let review = "---\ndescription: Review\n---\nReview $ARGUMENTS.\n";
    // An own command, read by Claude Code and Grok Build through the same folder.
    write(&h.join(".claude/commands/review.md"), review);
    // The same name in Mixtape, with the same text: nothing to copy.
    write(&k.join("commands/review.md"), review);
    // An own command that differs from Mixtape's.
    write(&h.join(".claude/commands/deploy.md"), "Deploy mine.\n");
    write(&k.join("commands/deploy.md"), "Deploy Mixtape's.\n");
    // One left outside before.
    write(&h.join(".claude/commands/kept.md"), "Kept.\n");
    write(
        &k.join("mixtape/placements.toml"),
        "[keep]\nitems = [\"command:~/.claude/commands/kept.md\"]\n",
    );
    // OpenCode's own format, brought in as Mixtape's; one that can't be.
    write(
        &h.join(".config/opencode/agents/helper.md"),
        "---\ndescription: Helps\nmode: subagent\n---\nHelp.\n",
    );
    write(
        &h.join(".config/opencode/agents/main.md"),
        "---\ndescription: Main\nmode: primary\n---\nLead.\n",
    );
    // Codex's role file.
    write(
        &h.join(".codex/agents/tester.toml"),
        "name = \"tester\"\ndescription = \"Tests\"\ndeveloper_instructions = \"Test it.\"\n",
    );
    // Mixtape's own links: to the store and to mixtaped's rendered copies.
    write(
        &k.join("agents/mixtape-one.md"),
        "---\ndescription: A\n---\nA.\n",
    );
    fs::create_dir_all(h.join(".claude/agents")).unwrap();
    symlink(
        k.join("agents/mixtape-one.md"),
        h.join(".claude/agents/mixtape-one.md"),
    )
    .unwrap();
    let rendered = h.join(".local/share/mixtape/sources/rendered/codex/agents/mixtape-one.toml");
    write(&rendered, "x");
    symlink(&rendered, h.join(".codex/agents/mixtape-one.toml")).unwrap();
    // A broken link and a file that isn't text.
    symlink(h.join("gone.md"), h.join(".claude/commands/gone.md")).unwrap();
    fs::write(h.join(".claude/commands/binary.md"), [0xff, 0x00]).unwrap();

    let sources = Sources {
        home: h.clone(),
        knowledge: k,
        public_skills: None,
        projects: Vec::new(),
    };
    let catalog = mixtape_fs::load_catalog(&sources);
    let out = outside::scan(&sources, &catalog, &[], &Rules::default());
    let names: Vec<(&str, &str)> = out
        .defs
        .iter()
        .map(|d| (d.kind.id(), d.name.as_str()))
        .collect();
    assert_eq!(
        names,
        [
            ("command", "binary"),
            ("command", "deploy"),
            ("command", "gone"),
            ("command", "kept"),
            ("command", "review"),
            ("agent", "helper"),
            ("agent", "main"),
            ("agent", "tester"),
        ]
    );
    let by = |name: &str| out.defs.iter().find(|d| d.name == name).unwrap();
    let r = by("review");
    assert_eq!(r.key, "command:~/.claude/commands/review.md");
    assert_eq!(r.kinds, [HarnessKind::ClaudeCode, HarnessKind::Grok]);
    assert_eq!(r.origin, Origin::OwnFolder);
    assert_eq!(r.clash.as_ref().map(|c| c.same), Some(true));
    assert_eq!(r.blocked(), None);
    assert_eq!(by("deploy").clash.as_ref().map(|c| c.same), Some(false));
    assert!(by("kept").kept);
    assert_eq!(
        by("helper").store_text.as_deref(),
        Ok("---\nname: helper\ndescription: \"Helps\"\n---\nHelp.\n")
    );
    assert_eq!(by("helper").kinds, [HarnessKind::OpenCode]);
    assert_eq!(
        by("main").blocked().as_deref(),
        Some("It is one of OpenCode's main agents, not a subagent")
    );
    assert_eq!(
        by("tester").store_text.as_deref(),
        Ok("---\nname: tester\ndescription: \"Tests\"\n---\nTest it.\n")
    );
    assert_eq!(by("gone").blocked().as_deref(), Some("Broken link"));
    assert_eq!(
        by("binary").blocked().as_deref(),
        Some("It isn't text (UTF-8)")
    );
    assert_eq!(out.kept(), 1);
}
