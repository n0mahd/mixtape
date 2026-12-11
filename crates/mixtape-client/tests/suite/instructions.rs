//! Instruction files on a machine, against a temp home: an agent's own file is swapped for
//! the link (or Claude's `CLAUDE.md` for just the import) only when all its text is already
//! in the global `AGENTS.md`, re-checked when applied; and Claude Code's AGENTS.md option
//! lands in `settings.json` beside Mixtape's hooks.

use std::fs;
use std::path::{Path, PathBuf};

use mixtape_client::config::Paths;
use mixtape_client::desired::{self, Desired};
use mixtape_client::keep::Keeper;
use mixtape_client::{apply, plan};

use crate::common;

struct Machine {
    _tmp: tempfile::TempDir,
    home: PathBuf,
    knowledge: PathBuf,
}

impl Machine {
    fn new(global: &str, harness_markers: &[&str]) -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let knowledge = tmp.path().join("sources/knowledge");
        fs::create_dir_all(&knowledge).unwrap();
        fs::write(knowledge.join("AGENTS.md"), global).unwrap();
        for m in harness_markers {
            fs::create_dir_all(home.join(m)).unwrap();
        }
        Self {
            _tmp: tmp,
            home,
            knowledge,
        }
    }

    fn store(&self) -> PathBuf {
        self.knowledge.join("AGENTS.md")
    }

    fn desired(&self) -> Desired {
        common::check_in(&self.knowledge);
        desired::read(Some(&self.knowledge), None)
    }

    fn plan(&self, desired: &Desired) -> plan::Plan {
        plan::plan(
            &self.home,
            desired,
            &[self.knowledge.parent().unwrap().to_path_buf()],
        )
    }

    /// Applies `p` and returns what was done in words, and what failed.
    fn apply(&self, p: &plan::Plan) -> (Vec<String>, Vec<String>) {
        let paths = Paths::new(&self.home);
        let applied = apply::apply(p, &self.home, &Keeper::new(&paths.replaced, &self.home, 1));
        let done = applied
            .done
            .iter()
            .map(|a| a.describe(&self.home, &paths.replaced))
            .collect();
        (done, applied.failed)
    }

    fn write(&self, rel: &str, text: &str) -> PathBuf {
        let path = self.home.join(rel);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(&path, text).unwrap();
        path
    }
}

fn link_target(path: &Path) -> Option<PathBuf> {
    fs::read_link(path).ok()
}

#[test]
fn an_own_file_fully_in_global_is_linked_and_one_that_isnt_is_kept_and_reported() {
    let h = Machine::new(
        "# Global\n\n<!-- mixtape: from ~/.codex/AGENTS.md -->\n\nUse rg.\n",
        &[".codex", ".pi/agent"],
    );
    let codex = h.write(".codex/AGENTS.md", "Use rg.\n");
    let pi = h.write(".pi/agent/AGENTS.md", "Use rg.\nPi only.\n");
    let d = h.desired();
    let p = h.plan(&d);
    assert!(
        p.conflicts
            .iter()
            .any(|c| c.contains("~/.pi/agent/AGENTS.md has text that isn't in the global")),
        "{:?}",
        p.conflicts
    );
    let (done, failed) = h.apply(&p);
    assert!(failed.is_empty(), "{failed:?}");
    assert!(
        done.iter()
            .any(|l| l.contains("replace ~/.codex/AGENTS.md with a link")),
        "{done:?}"
    );
    assert_eq!(link_target(&codex), Some(h.store()));
    assert_eq!(fs::read_to_string(&pi).unwrap(), "Use rg.\nPi only.\n");
    assert!(h.plan(&d).actions.is_empty(), "nothing left to do");
}

#[test]
fn a_file_edited_after_planning_is_kept() {
    let h = Machine::new("# Global\nUse rg.\n", &[".codex"]);
    let codex = h.write(".codex/AGENTS.md", "Use rg.\n");
    let p = h.plan(&h.desired());
    assert_eq!(p.actions.len(), 1, "{:?}", p.actions);
    // The owner adds a line between planning and applying.
    fs::write(&codex, "Use rg.\nNew rule.\n").unwrap();
    let failed = h.apply(&p).1;
    assert_eq!(failed.len(), 1, "{failed:?}");
    assert!(failed[0].contains("changed since the plan"), "{failed:?}");
    assert_eq!(fs::read_to_string(&codex).unwrap(), "Use rg.\nNew rule.\n");

    // The global file loses the line meanwhile: also kept.
    let h = Machine::new("# Global\nUse rg.\n", &[".codex"]);
    let codex = h.write(".codex/AGENTS.md", "Use rg.\n");
    let p = h.plan(&h.desired());
    fs::write(h.store(), "# Global\n").unwrap();
    let failed = h.apply(&p).1;
    assert!(
        failed[0].contains("no longer hold all its text"),
        "{failed:?}"
    );
    assert!(fs::symlink_metadata(&codex).unwrap().is_file());
}

#[test]
fn claudes_own_text_in_global_leaves_just_the_import() {
    let h = Machine::new("# Global\nUse rg.\n", &[".claude"]);
    let claude = h.write(".claude/CLAUDE.md", "Use rg.\n");
    let p = h.plan(&h.desired());
    let failed = h.apply(&p).1;
    assert!(failed.is_empty(), "{failed:?}");
    assert_eq!(
        fs::read_to_string(&claude).unwrap(),
        format!("@{}\n", h.store().display())
    );

    // Text Global lacks stays, with the import added.
    let h = Machine::new("# Global\n", &[".claude"]);
    let claude = h.write(".claude/CLAUDE.md", "Mine.\n");
    let failed = h.apply(&h.plan(&h.desired())).1;
    assert!(failed.is_empty(), "{failed:?}");
    assert_eq!(
        fs::read_to_string(&claude).unwrap(),
        format!("Mine.\n@{}\n", h.store().display())
    );
}

#[test]
fn claudes_agents_md_option_is_written_beside_mixtape_hooks() {
    let h = Machine::new("# Global\n", &[".claude"]);
    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions]\nclaude-reads-agents-md = \"alongside\"\n",
    )
    .unwrap();
    let hook = h.knowledge.join("hooks/guard");
    fs::create_dir_all(&hook).unwrap();
    fs::write(
        hook.join("hook.toml"),
        "description = \"Guard\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\n",
    )
    .unwrap();
    fs::write(hook.join("run.sh"), "#!/bin/sh\n").unwrap();
    {
        use std::os::unix::fs::PermissionsExt as _;
        fs::set_permissions(hook.join("run.sh"), fs::Permissions::from_mode(0o755)).unwrap();
    }
    h.write(".claude/settings.json", "{\n  \"model\": \"opus\"\n}\n");

    let d = h.desired();
    assert!(d.problems.is_empty(), "{:?}", d.problems);
    let p = h.plan(&d);
    let settings = h.home.join(".claude/settings.json");
    let writes: Vec<_> = p
        .actions
        .iter()
        .filter(|a| matches!(a, plan::Action::WriteFile { path, .. } if *path == settings))
        .collect();
    assert_eq!(writes.len(), 1, "one write carries both: {:?}", p.actions);
    let failed = h.apply(&p).1;
    assert!(failed.is_empty(), "{failed:?}");
    let v: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&settings).unwrap()).unwrap();
    assert_eq!(v["model"], "opus");
    assert_eq!(
        v["pluginConfigs"]["cc-plugin-agents-md@builtin"]["options"]["instructionFiles"],
        "claude-md-and-agents-md"
    );
    assert!(v["hooks"]["PreToolUse"].is_array(), "{v}");
    assert!(h.plan(&d).actions.is_empty(), "nothing left to do");
}

#[test]
fn without_a_choice_claudes_setting_is_left_alone() {
    let h = Machine::new("# Global\n", &[".claude"]);
    h.write(".claude/CLAUDE.md", &format!("@{}\n", h.store().display()));
    let before = "{\"pluginConfigs\":{\"cc-plugin-agents-md@builtin\":{\"options\":{\"instructionFiles\":\"claude-md\"}}}}\n";
    h.write(".claude/settings.json", before);
    assert_eq!(h.plan(&h.desired()).actions, []);

    // An [instructions] table that doesn't parse is reported; the rest still plans.
    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions]\nclaude-reads-agents-md = \"sometimes\"\n",
    )
    .unwrap();
    let d = h.desired();
    assert!(d.claude_agents_md.is_none());
    assert_eq!(d.problems.len(), 1, "{:?}", d.problems);
}

#[test]
fn global_opt_out_removes_only_mixtape_symlink_and_preserves_user_files() {
    let h = Machine::new(
        "# Global\nBe brief.\n",
        &[".codex", ".pi/agent", ".gemini/config"],
    );
    let antigravity_file = h.write(".gemini/config/AGENTS.md", "My own antigravity rules.\n");

    // First pass links Codex and Pi; leaves Antigravity's own file alone.
    let d = h.desired();
    let p = h.plan(&d);
    let (_, failed) = h.apply(&p);
    assert!(failed.is_empty(), "{failed:?}");
    let codex = h.home.join(".codex/AGENTS.md");
    let pi = h.home.join(".pi/agent/AGENTS.md");
    assert_eq!(link_target(&codex), Some(h.store()));
    assert_eq!(link_target(&pi), Some(h.store()));

    // Opt out Codex and Antigravity in placements.toml.
    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions]\nglobal-off = [\"codex\", \"antigravity\"]\n",
    )
    .unwrap();
    let d_off = h.desired();
    let p_off = h.plan(&d_off);
    assert!(
        p_off.conflicts.is_empty(),
        "opted-out Antigravity own file must not conflict: {:?}",
        p_off.conflicts
    );
    let (_, failed) = h.apply(&p_off);
    assert!(failed.is_empty(), "{failed:?}");
    assert!(
        fs::symlink_metadata(&codex).is_err(),
        "Mixtape symlink removed for opted-out Codex"
    );
    assert_eq!(link_target(&pi), Some(h.store()), "Pi stays linked");
    assert_eq!(
        fs::read_to_string(&antigravity_file).unwrap(),
        "My own antigravity rules.\n",
        "user-authored file never touched"
    );
    // Idle pass does nothing.
    assert_eq!(h.plan(&d_off).actions, []);

    // Opt Codex back in -> re-linked cleanly.
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions]\nglobal-off = [\"antigravity\"]\n",
    )
    .unwrap();
    let d_on = h.desired();
    let (_, failed) = h.apply(&h.plan(&d_on));
    assert!(failed.is_empty(), "{failed:?}");
    assert_eq!(link_target(&codex), Some(h.store()));
}

#[test]
fn global_opt_out_for_claude_strips_only_mixtape_import_and_preserves_user_text() {
    // Case 1: CLAUDE.md holds only Mixtape's import -> opting out removes the file.
    let h = Machine::new("# Global\n", &[".claude"]);
    let claude = h.home.join(".claude/CLAUDE.md");
    let (_, failed) = h.apply(&h.plan(&h.desired()));
    assert!(failed.is_empty(), "{failed:?}");
    assert_eq!(
        fs::read_to_string(&claude).unwrap(),
        format!("@{}\n", h.store().display())
    );
    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions]\nglobal-off = [\"claude-code\"]\n",
    )
    .unwrap();
    let d_off = h.desired();
    let (_, failed) = h.apply(&h.plan(&d_off));
    assert!(failed.is_empty(), "{failed:?}");
    assert!(fs::symlink_metadata(&claude).is_err());
    assert_eq!(h.plan(&d_off).actions, []);

    // Case 2: CLAUDE.md has user-authored text beside Mixtape's import -> only import stripped.
    let owned_machine = Machine::new("# Global\n", &[".claude"]);
    let claude_owned = owned_machine.write(
        ".claude/CLAUDE.md",
        &format!(
            "# My Claude rules\n@{}\nKeep this line.\n",
            owned_machine.store().display()
        ),
    );
    fs::create_dir_all(owned_machine.knowledge.join("mixtape")).unwrap();
    fs::write(
        owned_machine.knowledge.join("mixtape/placements.toml"),
        "[instructions]\nglobal-off = [\"claude-code\"]\n",
    )
    .unwrap();
    let owned_off = owned_machine.desired();
    let (_, failed) = owned_machine.apply(&owned_machine.plan(&owned_off));
    assert!(failed.is_empty(), "{failed:?}");
    assert_eq!(
        fs::read_to_string(&claude_owned).unwrap(),
        "# My Claude rules\nKeep this line.\n"
    );
    assert_eq!(owned_machine.plan(&owned_off).actions, []);

    // Re-enabling Claude restores the import beside the owner's lines.
    fs::remove_file(owned_machine.knowledge.join("mixtape/placements.toml")).unwrap();
    let owned_on = owned_machine.desired();
    let (_, failed) = owned_machine.apply(&owned_machine.plan(&owned_on));
    assert!(failed.is_empty(), "{failed:?}");
    assert_eq!(
        fs::read_to_string(&claude_owned).unwrap(),
        format!(
            "# My Claude rules\nKeep this line.\n@{}\n",
            owned_machine.store().display()
        )
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn project_instruction_bridges_sync_cleanly_and_never_fault_on_existing_files() {
    let h = Machine::new("# Global\n", &[".claude", ".codex", ".gemini/config"]);
    let project = h.home.join("Projects/shop");
    fs::create_dir_all(&project).unwrap();
    fs::write(project.join("CLAUDE.md"), "# Shop\nUse pnpm.\n").unwrap();
    common::check_in(&project);
    let _ = std::process::Command::new("git")
        .args(["remote", "add", "origin", "https://example.test/shop.git"])
        .current_dir(&project)
        .status();

    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions.project.shop.\"CLAUDE.md\"]\nbridge = [\"codex\", \"antigravity\"]\n",
    )
    .unwrap();

    let (checkouts, _) = mixtape_client::checkout::find(
        &[h.home.join("Projects")],
        &[mixtape_core::release::ProjectRef {
            name: mixtape_core::kernel::Slug::new("shop").unwrap(),
            remote: "https://example.test/shop.git".to_owned(),
        }],
    );
    assert_eq!(checkouts.len(), 1);
    let machine = plan::Machine {
        checkouts,
        ..plan::Machine::default()
    };

    // 1. Plan & apply creates AGENTS.md -> CLAUDE.md once and excludes it.
    let d = h.desired();
    let p = plan::plan_machine(
        &h.home,
        &d,
        &[h.knowledge.parent().unwrap().to_path_buf()],
        &machine,
    );
    assert!(
        p.actions.iter().any(|a| matches!(
            a,
            plan::Action::SyncInstructionBridges { detail, .. }
                if detail.contains("create AGENTS.md -> CLAUDE.md")
        )),
        "{:?}",
        p.actions
    );
    let (_, failed) = h.apply(&p);
    assert!(failed.is_empty(), "{failed:?}");
    assert_eq!(
        link_target(&project.join("AGENTS.md")),
        Some(PathBuf::from("CLAUDE.md"))
    );
    let exclude = fs::read_to_string(project.join(".git/info/exclude")).unwrap();
    assert!(exclude.contains(
        "# mixtape:instruction-bridges:start\n/AGENTS.md\n# mixtape:instruction-bridges:end"
    ));

    // 2. Idle pass plans zero bridge actions.
    let p_idle = plan::plan_machine(
        &h.home,
        &d,
        &[h.knowledge.parent().unwrap().to_path_buf()],
        &machine,
    );
    assert!(
        !p_idle
            .actions
            .iter()
            .any(|a| matches!(a, plan::Action::SyncInstructionBridges { .. })),
        "idle pass must emit no bridge action: {:?}",
        p_idle.actions
    );

    // 3. Clearing the bridge removes AGENTS.md symlink and cleans exclude block.
    fs::remove_file(h.knowledge.join("mixtape/placements.toml")).unwrap();
    let d_clear = h.desired();
    let p_clear = plan::plan_machine(
        &h.home,
        &d_clear,
        &[h.knowledge.parent().unwrap().to_path_buf()],
        &machine,
    );
    let (_, failed) = h.apply(&p_clear);
    assert!(failed.is_empty(), "{failed:?}");
    assert!(fs::symlink_metadata(project.join("AGENTS.md")).is_err());
    let exclude_after = fs::read_to_string(project.join(".git/info/exclude")).unwrap();
    assert!(!exclude_after.contains("instruction-bridges"));

    // 4. Existing user-authored AGENTS.md is skipped cleanly with zero conflicts (no /machines fault).
    fs::write(project.join("AGENTS.md"), "# User authored\n").unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions.project.shop.\"CLAUDE.md\"]\nbridge = [\"codex\"]\n",
    )
    .unwrap();
    let d_skip = h.desired();
    let p_skip = plan::plan_machine(
        &h.home,
        &d_skip,
        &[h.knowledge.parent().unwrap().to_path_buf()],
        &machine,
    );
    assert!(
        p_skip.conflicts.is_empty(),
        "skipped_existing must not become a machine fault: {:?}",
        p_skip.conflicts
    );
    assert!(
        p_skip.notes.is_empty(),
        "standing skipped-bridge notices must not go into plan.notes: {:?}",
        p_skip.notes
    );
    assert!(
        p_skip
            .standing_notes
            .iter()
            .any(|n| n.contains("already exists, so Mixtape skipped the local instruction bridge")),
        "{:?}",
        p_skip.standing_notes
    );
    assert_eq!(
        fs::read_to_string(project.join("AGENTS.md")).unwrap(),
        "# User authored\n"
    );
}

#[test]
fn skipped_existing_bridge_produces_zero_stdout_lines_on_second_idle_pass() {
    let key = common::Key::new(1, "Laptop");
    let mut w = common::World::with(
        &key,
        &[(
            "mixtape/placements.toml",
            "[instructions.project.shop.\"CLAUDE.md\"]\nbridge = [\"codex\"]\n",
        )],
    );
    let shop = w.home().join("Projects/shop");
    fs::create_dir_all(&shop).unwrap();
    fs::write(shop.join("CLAUDE.md"), "# Shop Claude\n").unwrap();
    common::check_in(&shop);
    fs::write(shop.join("AGENTS.md"), "# User authored AGENTS\n").unwrap();
    common::git(
        &shop,
        &["remote", "add", "origin", "https://example.test/shop.git"],
    );
    w.projects.push(mixtape_core::release::ProjectRef {
        name: mixtape_core::kernel::Slug::new("shop").unwrap(),
        remote: "https://example.test/shop.git".to_owned(),
    });
    // Point memory_store at a checkout whose origin matches knowledge so memory doesn't emit a standing note.
    let knowledge_remote = w.root.join("remotes/knowledge");
    common::git(
        &knowledge_remote,
        &[
            "remote",
            "add",
            "origin",
            knowledge_remote.to_str().unwrap(),
        ],
    );
    w.config.memory_store = Some(knowledge_remote.to_string_lossy().into_owned());

    let release = common::signed(&w.manifest(1, &[&key]), &key);
    let first = w.run(&release, false);
    assert!(!first.failed, "{:?}", first.problems);
    assert!(
        first
            .lines
            .iter()
            .any(|l| l.contains("already exists, so Mixtape skipped the local instruction bridge")),
        "first pass announces the skipped bridge once: {:?}",
        first.lines
    );
    assert!(
        !first.problems.iter().any(|p| p.contains("AGENTS.md")),
        "skipped bridge must not become a machine fault: {:?}",
        first.problems
    );

    // 2nd idle pass: ZERO stdout lines, changed is None, and zero disk writes!
    let before = common::snapshot(w.home());
    let second = w.run(&release, false);
    assert!(!second.failed, "{:?}", second.problems);
    assert!(
        second.lines.is_empty(),
        "second idle pass with skipped_existing bridge must print nothing: {:?}",
        second.lines
    );
    assert_eq!(second.changed, None, "idle pass must not mark changed");
    assert_eq!(
        common::snapshot(w.home()),
        before,
        "idle pass must write nothing"
    );

    // Dry run still surfaces the standing skipped-bridge notice!
    let dry = w.run(&release, true);
    assert!(
        dry.lines
            .iter()
            .any(|l| l.contains("already exists, so Mixtape skipped the local instruction bridge")),
        "dry run should still show skipped bridge notice: {:?}",
        dry.lines
    );
}

#[test]
fn worktree_foreign_symlink_does_not_loop_bridge_sync() {
    let h = Machine::new("# Global\n", &[".claude", ".codex"]);
    let main_repo = h.home.join("Projects/shop");
    let wt_parent = h.home.join("Worktrees");
    fs::create_dir_all(&wt_parent).unwrap();
    let wt_repo = wt_parent.join("shop-wt");
    fs::create_dir_all(&main_repo).unwrap();
    fs::write(main_repo.join("CLAUDE.md"), "# Shop Claude\n").unwrap();
    fs::write(main_repo.join("README.md"), "# Readme\n").unwrap();
    common::check_in(&main_repo);
    common::git(
        &main_repo,
        &["remote", "add", "origin", "https://example.test/shop.git"],
    );
    common::git(
        &main_repo,
        &[
            "worktree",
            "add",
            "-b",
            "wt",
            wt_repo.to_str().unwrap(),
            "HEAD",
        ],
    );

    // Put /AGENTS.md in the shared exclude block (as if another worktree bridged it), and
    // replace AGENTS.md with a user-owned foreign symlink -> README.md.
    fs::write(
        main_repo.join(".git/info/exclude"),
        "# mixtape:instruction-bridges:start\n/AGENTS.md\n# mixtape:instruction-bridges:end\n",
    )
    .unwrap();
    std::os::unix::fs::symlink("README.md", main_repo.join("AGENTS.md")).unwrap();
    std::os::unix::fs::symlink("README.md", wt_repo.join("AGENTS.md")).unwrap();

    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions.project.shop.\"CLAUDE.md\"]\nbridge = [\"codex\"]\n",
    )
    .unwrap();
    let (mut checkouts, _) = mixtape_client::checkout::find(
        &[h.home.join("Projects")],
        &[mixtape_core::release::ProjectRef {
            name: mixtape_core::kernel::Slug::new("shop").unwrap(),
            remote: "https://example.test/shop.git".to_owned(),
        }],
    );
    assert_eq!(checkouts.len(), 1);
    checkouts.push(mixtape_client::checkout::Checkout {
        project: mixtape_core::kernel::Slug::new("shop").unwrap(),
        root: wt_repo.clone(),
        tracked: Ok(mixtape_client::checkout::Tracked::default()),
    });
    let machine = plan::Machine {
        checkouts,
        ..plan::Machine::default()
    };
    let d = h.desired();
    let p = plan::plan_machine(
        &h.home,
        &d,
        &[h.knowledge.parent().unwrap().to_path_buf()],
        &machine,
    );
    assert!(
        !p.actions
            .iter()
            .any(|a| matches!(a, plan::Action::SyncInstructionBridges { .. })),
        "foreign symlink in linked worktree must not loop SyncInstructionBridges: {:?}",
        p.actions
    );
    assert_eq!(
        link_target(&main_repo.join("AGENTS.md")),
        Some(PathBuf::from("README.md"))
    );
    assert_eq!(
        link_target(&wt_repo.join("AGENTS.md")),
        Some(PathBuf::from("README.md"))
    );
}

#[test]
fn regular_bridge_self_heals_missing_exclude_block() {
    let h = Machine::new("# Global\n", &[".claude", ".codex"]);
    let blog_parent = h.home.join("Projects2");
    let repo2 = blog_parent.join("blog");
    fs::create_dir_all(&repo2).unwrap();
    fs::write(repo2.join("AGENTS.md"), "# Blog\n").unwrap();
    common::check_in(&repo2);
    common::git(
        &repo2,
        &["remote", "add", "origin", "https://example.test/blog.git"],
    );
    fs::write(
        repo2.join("CLAUDE.md"),
        mixtape_fs::instruction_links::render_claude_import_bridge("AGENTS.md"),
    )
    .unwrap();
    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions.project.blog.\"AGENTS.md\"]\nbridge = [\"claude-code\"]\n",
    )
    .unwrap();
    let (checkouts2, _) = mixtape_client::checkout::find(
        &[blog_parent],
        &[mixtape_core::release::ProjectRef {
            name: mixtape_core::kernel::Slug::new("blog").unwrap(),
            remote: "https://example.test/blog.git".to_owned(),
        }],
    );
    let machine2 = plan::Machine {
        checkouts: checkouts2,
        ..plan::Machine::default()
    };
    let d2 = h.desired();
    let p2 = plan::plan_machine(
        &h.home,
        &d2,
        &[h.knowledge.parent().unwrap().to_path_buf()],
        &machine2,
    );
    assert!(
        p2.actions
            .iter()
            .any(|a| matches!(a, plan::Action::SyncInstructionBridges { .. })),
        "missing exclude block for regular-file bridge must self-heal: {:?}",
        p2.actions
    );
    let (_, failed) = h.apply(&p2);
    assert!(failed.is_empty(), "{failed:?}");
    let exclude = fs::read_to_string(repo2.join(".git/info/exclude")).unwrap();
    assert!(exclude.contains("/CLAUDE.md"), "{exclude}");
}

#[test]
fn global_opt_out_remove_link_counts_in_summary_instructions() {
    let key = common::Key::new(1, "Laptop");
    let mut w = common::World::new(&key);
    let r1 = common::signed(&w.manifest(1, &[&key]), &key);
    let p1 = w.run(&r1, false);
    assert!(!p1.failed, "{:?}", p1.problems);
    assert!(w.home().join(".codex/AGENTS.md").is_symlink());

    // Opt Codex out of Global in update 2.
    let knowledge = w.root.join("remotes/knowledge");
    common::write(
        &knowledge.join("mixtape/placements.toml"),
        "[instructions]\nglobal-off = [\"codex\"]\n",
    );
    common::git(&knowledge, &["add", "-A"]);
    common::git(&knowledge, &["commit", "-q", "-m", "opt out codex"]);
    w.sources[0] = common::source_at(&knowledge, mixtape_core::release::SourceId::Knowledge);
    let r2 = common::signed(&w.manifest(2, &[&key]), &key);
    let p2 = w.run(&r2, false);
    assert!(!p2.failed, "{:?}", p2.problems);
    assert!(
        p2.summary
            .iter()
            .any(|s| s.contains("the global instructions")),
        "removing opted-out global symlink should count under instructions in summary: {:?}",
        p2.summary
    );
}
