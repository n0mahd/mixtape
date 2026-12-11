//! What mxtp replaces or removes without the new content holding it byte for byte is
//! copied first, to `~/.local/state/mixtape-client/replaced/<UTC date>/<path in the home>`,
//! and the pass (its printed lines and the report sent to the hub) names each copy. When
//! no copy can be made, the original stays and the pass says so.

use crate::common;

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use crate::common::{Key, World, exists, link, signed, write};
use mixtape_core::distribution::{KeptCopy, Report};
use mixtape_harness::claude_project_memory;

const GLOBAL: &str = "# Global\nUse rg.\nBe brief.\n";
/// Where a pass keeps today's copies: the test passes run at second 1 of 1970.
const DAY: &str = ".local/state/mixtape-client/replaced/1970-01-01";

fn world(key: &Key) -> World {
    World::with(key, &[("AGENTS.md", GLOBAL)])
}

/// Every file under `dir`, relative to it.
fn files_under(dir: &Path) -> Vec<PathBuf> {
    fn walk(dir: &Path, at: &Path, out: &mut Vec<PathBuf>) {
        let Ok(entries) = fs::read_dir(dir.join(at)) else {
            return;
        };
        for e in entries {
            let e = e.unwrap();
            let rel = at.join(e.file_name());
            if e.file_type().unwrap().is_dir() {
                walk(dir, &rel, out);
            } else {
                out.push(rel);
            }
        }
    }
    let mut out = Vec::new();
    walk(dir, Path::new(""), &mut out);
    out.sort();
    out
}

fn kept(original: &str) -> KeptCopy {
    KeptCopy {
        original: format!("~/{original}"),
        copy: format!("~/{DAY}/{original}"),
    }
}

#[test]
fn an_own_agents_md_in_another_order_is_kept_before_it_becomes_the_link() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let codex = w.home().join(".codex/AGENTS.md");
    let own = "Be brief.\nUse rg.\n\nBe brief.\n";
    write(&codex, own);

    let pass = w.apply(1, &key);
    assert_eq!(link(&codex), w.copy("knowledge/AGENTS.md"));
    let copy = w.home().join(DAY).join(".codex/AGENTS.md");
    assert_eq!(fs::read_to_string(&copy).unwrap(), own, "byte for byte");
    assert_eq!(pass.report.kept, [kept(".codex/AGENTS.md")]);
    assert!(
        pass.lines.contains(&format!(
            "Kept a copy of ~/.codex/AGENTS.md as ~/{DAY}/.codex/AGENTS.md; copy it back to restore it."
        )),
        "{:?}",
        pass.lines
    );
    let sent: Report = serde_json::from_slice(&serde_json::to_vec(&pass.report).unwrap()).unwrap();
    assert_eq!(sent.kept, pass.report.kept, "the hub reads it back");

    let again = w.apply(2, &key);
    assert_eq!(again.report.kept, []);
    assert_eq!(
        files_under(&w.paths.replaced),
        [PathBuf::from("1970-01-01/.codex/AGENTS.md")],
        "no second copy"
    );
}

#[test]
fn claudes_own_text_is_kept_before_it_becomes_just_the_import() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let claude = w.home().join(".claude/CLAUDE.md");
    let own = "Be brief.\n\nUse rg.\nBe brief.\n";
    write(&claude, own);

    let pass = w.apply(1, &key);
    assert_eq!(
        fs::read_to_string(&claude).unwrap(),
        format!("@{}\n", w.copy("knowledge/AGENTS.md").display())
    );
    assert_eq!(
        fs::read_to_string(w.home().join(DAY).join(".claude/CLAUDE.md")).unwrap(),
        own
    );
    assert_eq!(pass.report.kept, [kept(".claude/CLAUDE.md")]);

    assert_eq!(w.apply(2, &key).report.kept, []);
    assert_eq!(
        files_under(&w.paths.replaced),
        [PathBuf::from("1970-01-01/.claude/CLAUDE.md")]
    );
}

#[test]
fn adding_the_import_keeps_a_copy_only_when_the_text_changes_as_written() {
    let key = Key::new(1, "Laptop");
    // Every line stays as it was, the import added after them: nothing to keep.
    let mut w = world(&key);
    write(&w.home().join(".claude/CLAUDE.md"), "Mine.\n");
    let pass = w.apply(1, &key);
    assert_eq!(pass.report.kept, []);
    assert!(!exists(&w.paths.replaced));

    // Windows line endings become plain newlines: the original is kept.
    let mut w = world(&key);
    write(&w.home().join(".claude/CLAUDE.md"), "Mine.\r\n");
    let pass = w.apply(1, &key);
    assert_eq!(pass.report.kept, [kept(".claude/CLAUDE.md")]);
    assert_eq!(
        fs::read(w.home().join(DAY).join(".claude/CLAUDE.md")).unwrap(),
        b"Mine.\r\n"
    );
}

#[test]
fn a_copy_that_cant_be_made_leaves_the_original_and_is_reported() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    let codex = w.home().join(".codex/AGENTS.md");
    let own = "Be brief.\nUse rg.\n";
    write(&codex, own);
    let state = w.home().join(".local/state/mixtape-client");
    fs::create_dir_all(&state).unwrap();
    fs::set_permissions(&state, fs::Permissions::from_mode(0o500)).unwrap();
    if fs::write(state.join("probe"), "").is_ok() {
        eprintln!("skipped: this user can write into a read-only folder");
        return;
    }

    let release = signed(&w.manifest(1, &[&key]), &key);
    let pass = w.run(&release, false);
    assert!(pass.failed);
    assert_eq!(fs::read_to_string(&codex).unwrap(), own, "left as it is");
    assert!(fs::symlink_metadata(&codex).unwrap().is_file());
    assert!(
        pass.problems.iter().any(|p| p.starts_with(
            "couldn't keep a copy in ~/.local/state/mixtape-client/replaced and replace ~/.codex/AGENTS.md"
        ) && p.contains("no copy of it could be kept")
            && p.ends_with("so it was left as it is")),
        "{:?}",
        pass.problems
    );
    assert_eq!(pass.report.problems, pass.problems);
    assert_eq!(pass.report.kept, []);

    // A dry run says what a pass would do.
    let dry = w.run(&release, true);
    assert!(
        dry.lines.iter().any(|l| l.starts_with(
            "would keep a copy in ~/.local/state/mixtape-client/replaced and replace ~/.codex/AGENTS.md with a link to"
        )),
        "{:?}",
        dry.lines
    );

    // Writable again, the next pass makes the copy and the link.
    fs::set_permissions(&state, fs::Permissions::from_mode(0o700)).unwrap();
    let pass = w.apply(1, &key);
    assert_eq!(pass.report.kept, [kept(".codex/AGENTS.md")]);
    assert_eq!(link(&codex), w.copy("knowledge/AGENTS.md"));
}

#[test]
fn an_exact_copy_of_a_skill_is_adopted_without_a_copy() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let alpha = w.home().join(".claude/skills/alpha");
    write(&alpha.join("SKILL.md"), "---\nname: alpha\n---\n");
    let pass = w.apply(1, &key);
    assert_eq!(link(&alpha), w.copy("knowledge/skills/alpha"));
    assert_eq!(pass.report.kept, []);
    assert!(!exists(&w.paths.replaced), "nothing to keep");
}

#[test]
fn a_memory_folder_that_differs_only_in_an_execute_bit_is_kept_before_it_becomes_the_link() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let shop = w.checkout("shop", "shop", &[("AGENTS.md", "# Shop\n")]);
    let store = w.owner_knowledge().join("memory/projects/shop");
    let note = "---\nname: deploys\n---\nDeploys run from CI.\n";
    write(&store.join("deploys.md"), note);
    w.config.memory_store = Some("~/Knowledge".into());
    let memory = claude_project_memory(w.home(), &shop);
    write(&memory.join("deploys.md"), note);
    fs::set_permissions(memory.join("deploys.md"), fs::Permissions::from_mode(0o755)).unwrap();

    let pass = w.apply(1, &key);
    assert_eq!(link(&memory), store);
    let rel = memory.strip_prefix(w.home()).unwrap();
    let copy = w.home().join(DAY).join(rel).join("deploys.md");
    assert_eq!(fs::read_to_string(&copy).unwrap(), note);
    assert_ne!(
        fs::metadata(&copy).unwrap().permissions().mode() & 0o111,
        0,
        "the execute bit is kept"
    );
    assert_eq!(
        pass.report.kept,
        [kept(rel.to_str().unwrap())],
        "{:?}",
        pass.lines
    );
}

#[test]
fn a_settings_file_in_its_own_layout_is_kept_before_mixtape_lays_it_out() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let settings = w.home().join(".claude/settings.json");
    let own = "{\"model\": \"opus\"}";
    write(&settings, own);

    let pass = w.apply(1, &key);
    let v: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&settings).unwrap()).unwrap();
    assert_eq!(v["model"], "opus");
    assert!(v["hooks"]["PreToolUse"].is_array(), "{v}");
    assert_eq!(pass.report.kept, [kept(".claude/settings.json")]);
    assert_eq!(
        fs::read_to_string(w.home().join(DAY).join(".claude/settings.json")).unwrap(),
        own
    );

    // Now in Mixtape's layout, a rewrite that only takes Mixtape's hook out keeps nothing.
    w.change_knowledge(&[
        ("hooks/guard/hook.toml", None),
        ("hooks/guard/run.sh", None),
    ]);
    let pass = w.apply(2, &key);
    assert_eq!(pass.report.kept, [], "{:?}", pass.lines);
    assert_eq!(
        fs::read_to_string(&settings).unwrap(),
        "{\n  \"model\": \"opus\"\n}\n"
    );
}

fn apply_now(w: &World, plan: &mixtape_client::plan::Plan) -> Vec<String> {
    let keeper = mixtape_client::keep::Keeper::new(&w.paths.replaced, w.home(), 1);
    mixtape_client::apply::apply(plan, w.home(), &keeper).failed
}

#[test]
fn a_hand_made_hook_an_mixtape_hook_replaces_is_named_and_kept_before_it_goes() {
    let key = Key::new(1, "Laptop");
    let replaces = format!("{}replaces = \"mine.sh\"\n", common::HOOK);
    let mut w = World::with(&key, &[("hooks/guard/hook.toml", replaces.as_str())]);
    let settings = w.home().join(".claude/settings.json");
    let own = serde_json::json!({"hooks": {"PreToolUse": [
        {"matcher": "Bash", "hooks": [{"type": "command", "command": "mine.sh"}]}
    ]}});
    let own = format!("{}\n", serde_json::to_string_pretty(&own).unwrap());
    write(&settings, &own);

    let dry = w.run(&signed(&w.manifest(1, &[&key]), &key), true);
    assert!(
        dry.lines.contains(
            &"would keep a copy in ~/.local/state/mixtape-client/replaced and write \
              ~/.claude/settings.json (update Mixtape's hooks), removing your own copy of hook \
              guard, which Mixtape runs now"
                .to_owned()
        ),
        "{:?}",
        dry.lines
    );
    let pass = w.apply(1, &key);
    let text = fs::read_to_string(&settings).unwrap();
    assert!(!text.contains("\"mine.sh\""), "{text}");
    assert_eq!(
        fs::read_to_string(w.home().join(DAY).join(".claude/settings.json")).unwrap(),
        own
    );
    assert!(
        pass.summary.iter().any(|l| l.contains(
            "Your own copy of hook guard in ~/.claude/settings.json was removed, since Mixtape runs it now"
        )),
        "{:?}",
        pass.summary
    );
}

#[test]
fn antigravity_and_gemini_replaced_hooks_are_named_backed_up_and_removed() {
    let key = Key::new(1, "Laptop");
    let ag_manifest = "\
description = \"Antigravity guard\"
event = \"pre-tool-use\"
run = \"run.sh\"
harnesses = [\"antigravity\"]
replaces = \"python3 ~/.gemini/hooks/ag-guard.py\"
";
    let gem_manifest = "\
description = \"Gemini guard\"
event = \"pre-tool-use\"
matcher = \"run_shell_command\"
run = \"run.sh\"
timeout = 5
harnesses = [\"gemini\"]
replaces = \"$HOME/bin/gem-guard.sh\"
";
    let mut w = World::with(
        &key,
        &[
            ("hooks/ag-guard/hook.toml", ag_manifest),
            ("hooks/ag-guard/run.sh", "#!/bin/sh\nexit 0\n"),
            ("hooks/gem-guard/hook.toml", gem_manifest),
            ("hooks/gem-guard/run.sh", "#!/bin/sh\nexit 0\n"),
        ],
    );

    // Enable Antigravity (`~/.gemini/config`) and Gemini CLI (`~/.gemini/tmp`).
    fs::create_dir_all(w.home().join(".gemini/config")).unwrap();
    fs::create_dir_all(w.home().join(".gemini/tmp")).unwrap();
    let ag_path = w.home().join(".gemini/config/hooks.json");
    let ag_own = "{\n  \"pre_run_command\": [\n    {\n      \"command\": \"python3 ~/.gemini/hooks/ag-guard.py\",\n      \"show_output\": true\n    }\n  ],\n  \"keep-me\": {\n    \"Stop\": [\n      {\n        \"type\": \"command\",\n        \"command\": \"echo keep\"\n      }\n    ]\n  }\n}\n";
    write(&ag_path, ag_own);

    let gem_path = w.home().join(".gemini/settings.json");
    let gem_own = "{\n  // owner comment\n  \"hooks\": {\n    \"BeforeTool\": [\n      {\n        \"matcher\": \"run_shell_command\",\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"$HOME/bin/gem-guard.sh\",\n            \"timeout\": 5000\n          }\n        ]\n      }\n    ]\n  }\n}\n";
    write(&gem_path, gem_own);

    let dry = w.run(&signed(&w.manifest(1, &[&key]), &key), true);
    assert!(
        dry.lines
            .iter()
            .any(|l| l.contains("~/.gemini/config/hooks.json")
                && l.contains("removing your own copy of hook ag-guard, which Mixtape runs now")),
        "{:?}",
        dry.lines
    );
    assert!(
        dry.lines
            .iter()
            .any(|l| l.contains("~/.gemini/settings.json")
                && l.contains("removing your own copy of hook gem-guard, which Mixtape runs now")),
        "{:?}",
        dry.lines
    );

    let pass = w.apply(1, &key);
    let ag_after = fs::read_to_string(&ag_path).unwrap();
    assert!(!ag_after.contains("ag-guard.py"), "{ag_after}");
    assert!(ag_after.contains("\"mixtape:ag-guard\""), "{ag_after}");
    assert!(ag_after.contains("\"keep-me\""), "{ag_after}");
    assert_eq!(
        fs::read_to_string(w.home().join(DAY).join(".gemini/config/hooks.json")).unwrap(),
        ag_own
    );

    let gem_after = fs::read_to_string(&gem_path).unwrap();
    assert!(!gem_after.contains("gem-guard.sh"), "{gem_after}");
    assert!(gem_after.contains("# mixtape:gem-guard"), "{gem_after}");
    assert!(gem_after.contains("// owner comment"), "{gem_after}");
    assert!(gem_after.contains("\"timeout\": 5000"), "{gem_after}");
    assert_eq!(
        fs::read_to_string(w.home().join(DAY).join(".gemini/settings.json")).unwrap(),
        gem_own
    );

    assert!(
        pass.summary.iter().any(|l| l.contains(
            "Your own copy of hook ag-guard in ~/.gemini/config/hooks.json was removed, since Mixtape runs it now"
        )),
        "{:?}",
        pass.summary
    );
    assert!(
        pass.summary.iter().any(|l| l.contains(
            "your own copy of hook gem-guard in ~/.gemini/settings.json was removed, since Mixtape runs it now"
        )),
        "{:?}",
        pass.summary
    );

    // Next pass is completely idle (nothing left to replace or write).
    let idle = w.run(&signed(&w.manifest(1, &[&key]), &key), true);
    assert!(
        idle.lines.iter().all(|l| !l.contains(".gemini/")),
        "second pass must be idle: {:?}",
        idle.lines
    );
}

#[test]
fn codex_toml_and_opencode_jsonc_are_kept_before_mixtape_edits_them_in_place() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(
        &key,
        &[(
            "mixtape/placements.toml",
            "[global.alpha]\noff = [\"open-code\"]\n",
        )],
    );
    let h = w.home().to_path_buf();
    let jsonc = h.join(".config/opencode/opencode.jsonc");
    let own = "{\n  // mine\n  \"model\": \"x\"\n}\n";
    write(&jsonc, own);

    let pass = w.apply(1, &key);
    let text = fs::read_to_string(&jsonc).unwrap();
    assert!(
        text.contains("// mixtape:alpha") && text.contains("// mine"),
        "{text}"
    );
    assert!(
        pass.report
            .kept
            .contains(&kept(".config/opencode/opencode.jsonc"))
    );
    assert_eq!(
        fs::read_to_string(h.join(DAY).join(".config/opencode/opencode.jsonc")).unwrap(),
        own
    );

    // Codex: a project's skill switched off in the home config.toml.
    let shop = w.checkout(
        "shop",
        "shop",
        &[(".agents/skills/notes/SKILL.md", "---\nname: notes\n---\n")],
    );
    std::os::unix::fs::symlink("../../.agents/skills/notes", {
        fs::create_dir_all(shop.join(".claude/skills")).unwrap();
        shop.join(".claude/skills/notes")
    })
    .unwrap();
    common::git(&shop, &["add", "-A"]);
    common::git(&shop, &["commit", "--quiet", "-m", "share"]);
    let codex = h.join(".codex/config.toml");
    let mine = "# my Codex settings\nmodel = \"gpt\"\n";
    write(&codex, mine);
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some("[project.shop.notes]\noff = [\"codex\"]\n"),
    )]);
    let pass = w.apply(2, &key);
    assert!(
        fs::read_to_string(&codex)
            .unwrap()
            .contains("# mixtape:notes")
    );
    assert!(
        pass.report.kept.contains(&kept(".codex/config.toml")),
        "{:?}",
        pass.report.kept
    );
    assert_eq!(
        fs::read_to_string(h.join(DAY).join(".codex/config.toml")).unwrap(),
        mine
    );
}

#[test]
fn a_hook_file_changed_after_planning_its_removal_stays() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let hooks = w.home().join(".codex/hooks.json");
    assert!(exists(&hooks));
    w.change_knowledge(&[
        ("hooks/guard/hook.toml", None),
        ("hooks/guard/run.sh", None),
    ]);
    let keeper = mixtape_client::keep::Keeper::new(&w.paths.replaced, w.home(), 1);
    let checked = mixtape_client::release::check(
        &signed(&w.manifest(2, &[&key]), &key),
        &w.state,
        &w.config.hub,
    )
    .unwrap();
    let synced = mixtape_client::sources::sync(
        &checked.release,
        &w.paths.sources,
        &mixtape_client::sources::NoHub,
        &keeper,
    );
    assert_eq!(synced.refused, None);
    let plan = w.plan_now();
    assert!(
        plan.actions.iter().any(|a| matches!(
            a,
            mixtape_client::plan::Action::RemoveFile { path, .. } if *path == hooks
        )),
        "{:?}",
        plan.actions
    );

    // The owner adds a hook of their own before the removal runs.
    let mut v: serde_json::Value = serde_json::from_slice(&fs::read(&hooks).unwrap()).unwrap();
    v["hooks"]["Stop"] =
        serde_json::json!([{"hooks": [{"type": "command", "command": "mine.sh"}]}]);
    let saved = serde_json::to_vec_pretty(&v).unwrap();
    fs::write(&hooks, &saved).unwrap();
    let failed = apply_now(&w, &plan);
    assert!(
        failed
            .iter()
            .any(|f| f.contains("~/.codex/hooks.json") && f.contains("the next run plans again")),
        "{failed:?}"
    );
    assert_eq!(fs::read(&hooks).unwrap(), saved);

    // The next run keeps the owner's hook and takes out only Mixtape's.
    w.apply(2, &key);
    let v: serde_json::Value = serde_json::from_slice(&fs::read(&hooks).unwrap()).unwrap();
    assert!(v["hooks"]["Stop"].is_array(), "{v}");
    assert!(v["hooks"].get("PreToolUse").is_none(), "{v}");
}

#[test]
fn an_adopted_folder_keeps_a_copy_only_as_planned() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    // An exact copy where the link was: planned as a swap that needs no copy.
    let alpha = w.home().join(".claude/skills/alpha");
    fs::remove_file(&alpha).unwrap();
    write(&alpha.join("SKILL.md"), "---\nname: alpha\n---\n");
    let plan = w.plan_now();
    let adopt = plan
        .actions
        .iter()
        .find(
            |a| matches!(a, mixtape_client::plan::Action::AdoptDir { path, .. } if *path == alpha),
        )
        .unwrap_or_else(|| panic!("{:?}", plan.actions));
    assert!(!adopt.keeps(), "{adopt:?}");

    // Mixtape's copy gains an execute bit meanwhile: the swap is no longer the one planned.
    let target = w.copy("knowledge/skills/alpha/SKILL.md");
    fs::set_permissions(&target, fs::Permissions::from_mode(0o555)).unwrap();
    let failed = apply_now(&w, &plan);
    assert!(
        failed.iter().any(|f| f.contains("~/.claude/skills/alpha")
            && f.contains("changed since the plan was made")),
        "{failed:?}"
    );
    assert!(
        fs::symlink_metadata(&alpha).unwrap().is_dir(),
        "the folder stays"
    );
    assert!(
        !exists(&w.paths.replaced),
        "nothing kept that the plan didn't say"
    );
}

#[test]
fn dropped_instruction_lines_are_named_before_they_go() {
    let key = Key::new(1, "Laptop");
    let mut w = world(&key);
    w.config.adopt = vec!["~/Knowledge".into()];
    fs::create_dir_all(w.home().join("Knowledge")).unwrap();
    write(
        &w.home().join(".claude/CLAUDE.md"),
        "# Mine\n@~/Knowledge/AGENTS.md\n",
    );
    let dry = w.run(&signed(&w.manifest(1, &[&key]), &key), true);
    assert!(
        dry.lines.contains(
            &"would keep a copy in ~/.local/state/mixtape-client/replaced and write \
              ~/.claude/CLAUDE.md (add the import of the global instructions), removing 1 \
              line: `@~/Knowledge/AGENTS.md`"
                .to_owned()
        ),
        "{:?}",
        dry.lines
    );
}

#[test]
fn what_a_stopped_run_left_is_reported_and_left_alone() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let aside = w.home().join(".claude/skills/.alpha.mixtape-99-0");
    write(&aside.join("SKILL.md"), "mine\n");
    let pass = w.apply(1, &key);
    assert!(
        pass.problems.contains(
            &"~/.claude/skills/.alpha.mixtape-99-0 was left by an mxtp run that stopped \
              part-way; it may hold the original of ~/.claude/skills/alpha, so look inside \
              before deleting it"
                .to_owned()
        ),
        "{:?}",
        pass.problems
    );
    assert_eq!(
        fs::read_to_string(aside.join("SKILL.md")).unwrap(),
        "mine\n"
    );
}
