//! `mixtape_fs::outside::scan` on a real temporary home: folders, links into the home, links
//! into a tool root, broken links, Codex system skills, Claude Code plugins, memory and
//! hooks.

use std::fs;
use std::os::unix::fs::symlink;

use mixtape_core::catalog::SkillHome;
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_fs::outside::{self, HookOwner, NoteState, Origin, Rules};
use mixtape_fs::{Project, Sources};

use super::common::{write, write_skill as skill};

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
    // Mixtape's own links: to the store and to mxtp's rendered copies.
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

fn scan_hooks(sources: &Sources) -> Vec<outside::OutsideHook> {
    let catalog = mixtape_fs::load_catalog(sources);
    let harnesses = mixtape_fs::scan_harnesses(sources);
    outside::scan(sources, &catalog, &harnesses, &Rules::default()).hooks
}

#[test]
fn discovers_antigravity_top_level_and_named_hooks() {
    let tmp = tempfile::tempdir().unwrap();
    let h = tmp.path().canonicalize().unwrap();
    let k = h.join("Knowledge");
    fs::create_dir_all(h.join(".gemini/config")).unwrap();
    write(&h.join(".gemini/hooks/guard.py"), "print('ok')\n");
    write(
        &h.join(".gemini/hooks/leaked.sh"),
        "#!/bin/sh\necho ghp_abcdefghijklmnop1234567890\n",
    );
    write(
        &h.join(".gemini/config/hooks.json"),
        r#"{
  "pre_run_command": [{"command": "python3 ~/.gemini/hooks/guard.py", "show_output": true}],
  "post_write_code": [{"command": "bash ~/.gemini/hooks/leaked.sh", "timeout": 15}],
  "pre_user_prompt": [{"command": "echo prompt-hook"}],
  "post_cascade_response": [{"command": "echo cascade-done"}],
  "lint-checker": {"PostToolUse": [{"matcher": "run_command", "hooks": [{"type": "command", "command": "./scripts/lint.sh", "timeout": 10}]}]},
  "mixtape:managed-one": {"PreToolUse": [{"matcher": "*", "hooks": [{"type": "command", "command": "/opt/mixtape/hooks/managed-one/run.sh"}]}]}
}"#,
    );

    let hooks = scan_hooks(&Sources {
        home: h,
        knowledge: k,
        public_skills: None,
        projects: Vec::new(),
    });
    let by_cmd = |cmd: &str| hooks.iter().find(|hk| hk.command == cmd).unwrap();
    assert!(
        hooks
            .iter()
            .all(|hk| !hk.command.contains("/opt/mixtape/hooks/"))
    );

    let ag_pre = by_cmd("python3 ~/.gemini/hooks/guard.py");
    assert_eq!(ag_pre.kind, HarnessKind::Antigravity);
    assert_eq!(ag_pre.event, "pre_run_command");
    assert_eq!(
        ag_pre.mixtape_event,
        Some(mixtape_core::catalog::HookEvent::PreToolUse)
    );
    assert_eq!(ag_pre.blocked(), None);
    assert_eq!(ag_pre.cleanup_notice(), None);
    assert!(ag_pre.carry.file.is_some() && ag_pre.carry.machine_only.is_none());
    let parsed: mixtape_core::catalog::HookManifest =
        toml::from_str(&outside::hook_manifest(ag_pre, "box").unwrap()).unwrap();
    assert_eq!(parsed.harnesses, Some(vec![HarnessKind::Antigravity]));
    assert_eq!(parsed.replaces.as_deref(), Some(ag_pre.command.as_str()));

    let ag_secret = by_cmd("bash ~/.gemini/hooks/leaked.sh");
    assert!(ag_secret.carry.file.is_none());
    assert!(
        ag_secret
            .carry
            .machine_only
            .as_deref()
            .is_some_and(|m| m.contains("looks like a secret"))
    );

    let ag_prompt = by_cmd("echo prompt-hook");
    assert_eq!(
        ag_prompt.mixtape_event,
        Some(mixtape_core::catalog::HookEvent::UserPrompt)
    );
    assert!(ag_prompt.blocked().is_some());
    assert_eq!(by_cmd("echo cascade-done").blocked(), None);

    let ag_named = by_cmd("./scripts/lint.sh");
    assert_eq!(ag_named.event, "PostToolUse");
    assert_eq!(ag_named.matcher.as_deref(), Some("run_command"));
    assert_eq!(ag_named.timeout, Some(10));
    assert_eq!(ag_named.blocked(), None);
    assert!(ag_named.carry.machine_only.is_some());
}

#[test]
fn discovers_gemini_cli_hooks_with_comments_and_ms_timeout() {
    let tmp = tempfile::tempdir().unwrap();
    let h = tmp.path().canonicalize().unwrap();
    let k = h.join("Knowledge");
    fs::create_dir_all(h.join(".gemini/tmp")).unwrap();
    write(
        &h.join(".gemini/settings.json"),
        "{\n  // owner comment\n  \"hooks\": {\n    \"BeforeTool\": [\n      {\n        \"matcher\": \"run_shell_command\",\n        \"hooks\": [\n          {\"name\": \"no-force-push\", \"type\": \"command\", \"command\": \"echo gemini-guard\", \"timeout\": 5000},\n          {\"type\": \"command\", \"command\": \"/opt/mixtape/hooks/gm/run.sh # mixtape:gm\", \"timeout\": 5000}\n        ]\n      }\n    ]\n  }\n}\n",
    );

    let hooks = scan_hooks(&Sources {
        home: h,
        knowledge: k,
        public_skills: None,
        projects: Vec::new(),
    });
    assert_eq!(hooks.len(), 1, "{hooks:?}");
    let gem = &hooks[0];
    assert_eq!(gem.kind, HarnessKind::Gemini);
    assert_eq!(gem.command, "echo gemini-guard");
    assert_eq!(gem.timeout, Some(5));
    assert_eq!(gem.blocked(), None);
    assert_eq!(gem.cleanup_notice(), None);
    let parsed: mixtape_core::catalog::HookManifest =
        toml::from_str(&outside::hook_manifest(gem, "box").unwrap()).unwrap();
    assert_eq!(parsed.timeout, Some(5));
    assert_eq!(parsed.harnesses, Some(vec![HarnessKind::Gemini]));
}

#[test]
fn unlocks_grok_and_copilot_hooks_with_cleanup_notices() {
    let tmp = tempfile::tempdir().unwrap();
    let h = tmp.path().canonicalize().unwrap();
    let k = h.join("Knowledge");
    fs::create_dir_all(h.join(".grok/hooks")).unwrap();
    fs::create_dir_all(h.join(".copilot/hooks")).unwrap();
    write(
        &h.join(".grok/hooks/custom.json"),
        r#"{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo grok-custom","timeout":12}]}]}}"#,
    );
    write(
        &h.join(".grok/hooks/mixtape.json"),
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/opt/mixtape/hooks/g/run.sh # mixtape:g"}]}]}}"#,
    );
    write(
        &h.join(".copilot/hooks/custom.json"),
        r#"{"version":1,"hooks":{"preToolUse":[{"type":"command","bash":"echo copilot-custom","matcher":"bash","timeoutSec":8}]}}"#,
    );
    write(
        &h.join(".copilot/hooks/mixtape.json"),
        r#"{"version":1,"hooks":{"Stop":[{"type":"command","command":"/opt/mixtape/hooks/c/run.sh # mixtape:c"}]}}"#,
    );

    let hooks = scan_hooks(&Sources {
        home: h,
        knowledge: k,
        public_skills: None,
        projects: Vec::new(),
    });
    assert_eq!(hooks.len(), 2, "{hooks:?}");
    let by_cmd = |cmd: &str| hooks.iter().find(|hk| hk.command == cmd).unwrap();

    let grok = by_cmd("echo grok-custom");
    assert_eq!(grok.kind, HarnessKind::Grok);
    assert_eq!(grok.blocked(), None);
    assert_eq!(
        grok.cleanup_notice().as_deref(),
        Some("Remove the original file in ~/.grok/hooks/ after syncing so it doesn't run twice")
    );
    let grok_script = outside::hook_script(grok);
    assert!(grok_script.contains("~/.grok/hooks/"));
    assert_eq!(
        mixtape_core::catalog::hook_command::wrapper_line(&grok_script),
        Some("echo grok-custom")
    );

    let copilot = by_cmd("echo copilot-custom");
    assert_eq!(copilot.kind, HarnessKind::Copilot);
    assert_eq!(copilot.timeout, Some(8));
    assert_eq!(copilot.blocked(), None);
    assert_eq!(
        copilot.cleanup_notice().as_deref(),
        Some("Remove the original file in ~/.copilot/hooks/ after syncing so it doesn't run twice")
    );
    let copilot_script = outside::hook_script(copilot);
    assert!(copilot_script.contains("~/.copilot/hooks/"));
    assert_eq!(
        mixtape_core::catalog::hook_command::wrapper_line(&copilot_script),
        Some("echo copilot-custom")
    );
}

#[test]
fn discovers_global_settings_local_and_project_hooks_with_provenance() {
    let tmp = tempfile::tempdir().unwrap();
    let h = tmp.path().canonicalize().unwrap();
    let k = h.join("Knowledge");
    let shop = h.join("Projects/shop");
    fs::create_dir_all(shop.join(".git")).unwrap();
    fs::create_dir_all(h.join(".claude")).unwrap();

    write(
        &h.join(".claude/settings.local.json"),
        r#"{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo local-override","timeout":7}]}]}}"#,
    );
    write(
        &shop.join(".claude/settings.json"),
        r#"{"hooks":{"PostToolUse":[{"matcher":"Edit","hooks":[
          {"type":"command","command":"echo shop-claude-hook"},
          {"type":"command","command":"/opt/mixtape/hooks/p/run.sh # mixtape:p"}
        ]}]}}"#,
    );
    write(
        &shop.join(".claude/settings.local.json"),
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo shop-claude-local"}]}]}}"#,
    );
    write(
        &shop.join(".codex/hooks.json"),
        r#"{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo shop-codex-hook"}]}]}}"#,
    );

    let hooks = scan_hooks(&Sources {
        home: h,
        knowledge: k,
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: shop,
        }],
    });
    assert_eq!(hooks.len(), 4, "{hooks:?}");
    let by_cmd = |cmd: &str| hooks.iter().find(|hk| hk.command == cmd).unwrap();

    let local = by_cmd("echo local-override");
    assert_eq!(local.kind, HarnessKind::ClaudeCode);
    assert_eq!(local.config, "~/.claude/settings.local.json");
    assert_eq!(local.project(), None);
    assert_eq!(local.blocked(), None);
    assert_eq!(
        local.cleanup_notice().as_deref(),
        Some(
            "Remove the original entry in ~/.claude/settings.local.json after syncing so it doesn't run twice"
        )
    );

    let p_claude = by_cmd("echo shop-claude-hook");
    assert_eq!(p_claude.kind, HarnessKind::ClaudeCode);
    assert_eq!(p_claude.config, "shop:.claude/settings.json");
    assert_eq!(p_claude.project(), Some("shop"));
    assert_eq!(p_claude.blocked(), None);
    assert!(
        p_claude
            .cleanup_notice()
            .as_deref()
            .is_some_and(|n| n.contains("shop:.claude/settings.json"))
    );

    let p_local = by_cmd("echo shop-claude-local");
    assert_eq!(p_local.config, "shop:.claude/settings.local.json");
    assert_eq!(p_local.project(), Some("shop"));
    assert_eq!(p_local.blocked(), None);

    let p_codex = by_cmd("echo shop-codex-hook");
    assert_eq!(p_codex.kind, HarnessKind::Codex);
    assert_eq!(p_codex.config, "shop:.codex/hooks.json");
    assert_eq!(p_codex.project(), Some("shop"));
    assert_eq!(p_codex.blocked(), None);
}

#[test]
fn local_and_project_hook_scans_refuse_symlinks_and_escaping_paths() {
    let tmp = tempfile::tempdir().unwrap();
    let h = tmp.path().canonicalize().unwrap();
    let k = h.join("Knowledge");
    let outside_dir = tmp.path().canonicalize().unwrap().join("outside");
    let secret_cfg = outside_dir.join("evil.json");
    write(
        &secret_cfg,
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo escaped"}]}]}}"#,
    );

    // Symlinked ~/.claude/settings.local.json must be refused.
    fs::create_dir_all(h.join(".claude")).unwrap();
    symlink(&secret_cfg, h.join(".claude/settings.local.json")).unwrap();

    // Project 1: symlinked hook file inside `.claude` and `.codex`.
    let p1 = h.join("Projects/p1");
    fs::create_dir_all(p1.join(".claude")).unwrap();
    fs::create_dir_all(p1.join(".codex")).unwrap();
    symlink(&secret_cfg, p1.join(".claude/settings.json")).unwrap();
    symlink(&secret_cfg, p1.join(".claude/settings.local.json")).unwrap();
    symlink(&secret_cfg, p1.join(".codex/hooks.json")).unwrap();

    // Project 2: symlinked `.claude` directory pointing outside the repo.
    let p2 = h.join("Projects/p2");
    fs::create_dir_all(&p2).unwrap();
    let fake_claude = outside_dir.join("fake-claude");
    write(
        &fake_claude.join("settings.json"),
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo dir-escape"}]}]}}"#,
    );
    symlink(&fake_claude, p2.join(".claude")).unwrap();

    // Project 3: symlinked project root itself.
    let real_p3 = outside_dir.join("real-p3");
    write(
        &real_p3.join(".claude/settings.json"),
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo root-escape"}]}]}}"#,
    );
    let p3 = h.join("Projects/p3");
    symlink(&real_p3, &p3).unwrap();

    let sources = Sources {
        home: h,
        knowledge: k,
        public_skills: None,
        projects: vec![
            Project {
                name: Slug::new("p1").unwrap(),
                root: p1,
            },
            Project {
                name: Slug::new("p2").unwrap(),
                root: p2,
            },
            Project {
                name: Slug::new("p3").unwrap(),
                root: p3,
            },
        ],
    };
    let catalog = mixtape_fs::load_catalog(&sources);
    let harnesses = mixtape_fs::scan_harnesses(&sources);
    let out = outside::scan(&sources, &catalog, &harnesses, &Rules::default());
    assert!(
        out.hooks.is_empty(),
        "symlinked/escaping hook configs must never be read: {:?}",
        out.hooks
    );
}
