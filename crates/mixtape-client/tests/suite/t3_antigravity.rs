//! End-to-end integration tests for T3 Code isolated Antigravity profiles
//! (`~/.t3/userdata/providers/antigravity/<64-hex>/config/`):
//! - Standalone `~/.gemini/config/` + multiple T3 profiles receive `hooks.json` (`0600` on
//!   creation) and `AGENTS.md` symlink; second pass is idempotent (0 actions).
//! - T3-only Antigravity install (NO `~/.gemini/config/` initially) detects Antigravity as
//!   present and reconciles `<hash>/config/{hooks.json,AGENTS.md}`.
//! - Preserves per-profile user hand-authored hooks (with `Keeper` backup when reformatting or
//!   replacing) and user-authored `<hash>/config/AGENTS.md` (emitting `UserFile` conflict),
//!   and respects `[instructions] global-off`.
//! - Security: refuses symlinked `.t3`/`userdata`/`providers`/`antigravity`/`<hash>`/`config`,
//!   ignores non-64-hex dirs, never reads or touches `antigravity-acp/`, `usage-home/`,
//!   `t3-runtime-modes.json`, `config/config.json`, `config/projects/`, `config/.migrated`,
//!   or root `<hash>/AGENTS.md`; `apply` refuses direct writes into symlinked or private paths.
//! - Graceful skip when `<hash>/config/{hooks.json,AGENTS.md,mcp_config.json}` already symlinks
//!   to `~/.gemini/config/...`; standard conflict on foreign symlinks; reconciles existing
//!   regular `<hash>/config/mcp_config.json` while leaving absent `mcp_config.json` alone;
//!   leaves `<hash>/config/skills` symlink untouched.
//! - `report::harnesses` deduplicates `hooks_managed` by unique `mixtape:*` names across
//!   `~/.gemini/config/hooks.json` and T3 profiles, and surfaces user hooks from
//!   `<hash>/config/hooks.json` in outside scanning.

use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};

use mixtape_client::apply::apply;
use mixtape_client::keep::Keeper;
use mixtape_client::plan::{Action, McpNotes, Plan, present};
use mixtape_client::report;
use mixtape_client::status::detect_agents;
use mixtape_core::kernel::HarnessKind;
use mixtape_fs::T3_ANTIGRAVITY_PROVIDERS_REL;
use serde_json::Value;

use crate::common::{Key, World, exists, link, write};

fn hex64(ch: char) -> String {
    std::iter::repeat_n(ch, 64).collect()
}

fn profile_dir(home: &Path, hash: &str) -> PathBuf {
    home.join(T3_ANTIGRAVITY_PROVIDERS_REL).join(hash)
}

fn hook_files(name: &str, cmd: &str) -> [(String, String); 2] {
    [
        (
            format!("hooks/{name}/hook.toml"),
            format!(
                "description = \"{name}\"\nevent = \"pre-tool-use\"\nmatcher = \"run_command\"\nrun = \"run.sh\"\n"
            ),
        ),
        (
            format!("hooks/{name}/run.sh"),
            format!("#!/bin/sh\n{cmd}\n"),
        ),
    ]
}

fn assert_clean(problems: &[String]) {
    let other: Vec<&String> = problems
        .iter()
        .filter(|p| !p.contains("skill alpha is in both"))
        .collect();
    assert!(other.is_empty(), "unexpected problems: {other:?}");
}

#[test]
fn standalone_and_multiple_t3_profiles_reconcile_hooks_0600_and_agents_md_idempotently() {
    let key = Key::new(11, "Laptop");
    let guard = hook_files("guard", "echo guard");
    let lint = hook_files("lint", "echo lint");
    let mut w = World::with(
        &key,
        &[
            ("AGENTS.md", "# Global Antigravity rules\n"),
            (&guard[0].0, &guard[0].1),
            (&guard[1].0, &guard[1].1),
            (&lint[0].0, &lint[0].1),
            (&lint[1].0, &lint[1].1),
        ],
    );
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".gemini/config")).unwrap();

    let hash_a = hex64('a');
    let hash_b = hex64('b');
    let cfg_a = profile_dir(&h, &hash_a).join("config");
    let cfg_b = profile_dir(&h, &hash_b).join("config");
    fs::create_dir_all(&cfg_a).unwrap();
    fs::create_dir_all(&cfg_b).unwrap();

    // T3 symlinks config/skills -> ~/.gemini/config/skills; Mixtape must leave it alone.
    fs::create_dir_all(h.join(".gemini/config/skills")).unwrap();
    symlink(h.join(".gemini/config/skills"), cfg_a.join("skills")).unwrap();

    let first = w.apply(1, &key);
    assert!(!first.failed, "{:?}", first.problems);
    assert_clean(&first.problems);

    // Standalone `~/.gemini/config/` AND both T3 profiles received hooks.json + AGENTS.md link.
    let store_agents = w.paths.sources.join("knowledge/AGENTS.md");
    for cfg in [h.join(".gemini/config"), cfg_a.clone(), cfg_b.clone()] {
        let agents = cfg.join("AGENTS.md");
        assert!(
            fs::symlink_metadata(&agents)
                .unwrap()
                .file_type()
                .is_symlink(),
            "{} must be symlink",
            agents.display()
        );
        assert_eq!(link(&agents), store_agents);

        let hooks_path = cfg.join("hooks.json");
        let hooks: Value = serde_json::from_slice(&fs::read(&hooks_path).unwrap()).unwrap();
        assert!(hooks.get("mixtape:guard").is_some(), "{hooks}");
        assert!(hooks.get("mixtape:lint").is_some(), "{hooks}");
    }

    // Newly created T3 profile hooks.json files have private 0600 permissions.
    for cfg in [&cfg_a, &cfg_b] {
        let mode = fs::symlink_metadata(cfg.join("hooks.json"))
            .unwrap()
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(mode, 0o600, "newly created T3 hooks.json must be 0600");
    }

    // T3's `config/skills` symlink is untouched.
    assert_eq!(link(&cfg_a.join("skills")), h.join(".gemini/config/skills"));
    // Root `<hash>/AGENTS.md` is NEVER created.
    assert!(!exists(&profile_dir(&h, &hash_a).join("AGENTS.md")));
    assert!(!exists(&profile_dir(&h, &hash_b).join("AGENTS.md")));

    // Second pass is strictly idle (0 actions).
    let second = w.apply(1, &key);
    assert!(!second.failed, "{:?}", second.problems);
    assert!(
        second.lines.is_empty() && second.changed.is_none(),
        "second pass must be idle, got: {:?}",
        second.lines
    );
    assert_clean(&second.problems);
}

#[test]
fn t3_only_install_detects_antigravity_and_reconciles_profiles() {
    let key = Key::new(12, "Laptop");
    let guard = hook_files("guard", "echo guard");
    let mut w = World::with(
        &key,
        &[
            ("AGENTS.md", "# Global rules\n"),
            (&guard[0].0, &guard[0].1),
            (&guard[1].0, &guard[1].1),
        ],
    );
    let h = w.home().to_path_buf();
    // NO `~/.gemini/config` exists initially!
    assert!(!exists(&h.join(".gemini/config")));

    let hash = hex64('1');
    let cfg = profile_dir(&h, &hash).join("config");
    fs::create_dir_all(&cfg).unwrap();

    // Detected by plan::present, status::detect_agents, and scan_harnesses.
    assert!(
        present(&h)
            .iter()
            .any(|l| l.kind == HarnessKind::Antigravity)
    );
    assert!(detect_agents(&h).iter().any(|a| a.id == "antigravity"));

    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_clean(&pass.problems);

    let hooks: Value = serde_json::from_slice(&fs::read(cfg.join("hooks.json")).unwrap()).unwrap();
    assert!(hooks.get("mixtape:guard").is_some(), "{hooks}");
    assert_eq!(
        fs::symlink_metadata(cfg.join("hooks.json"))
            .unwrap()
            .permissions()
            .mode()
            & 0o777,
        0o600
    );
    assert_eq!(
        link(&cfg.join("AGENTS.md")),
        w.paths.sources.join("knowledge/AGENTS.md")
    );
    assert!(!exists(&profile_dir(&h, &hash).join("AGENTS.md")));

    // Idle second pass.
    let again = w.apply(1, &key);
    assert!(
        again.lines.is_empty() && again.changed.is_none(),
        "{:?}",
        again.lines
    );
}

#[test]
fn preserves_user_hooks_with_keeper_backup_and_user_agents_md_and_respects_global_off() {
    let key = Key::new(13, "Laptop");
    let guard = hook_files("guard", "echo guard");
    let mut w = World::with(
        &key,
        &[
            ("AGENTS.md", "# Global rules\n"),
            (&guard[0].0, &guard[0].1),
            (&guard[1].0, &guard[1].1),
        ],
    );
    let h = w.home().to_path_buf();
    let hash_a = hex64('a');
    let hash_b = hex64('b');
    let cfg_a = profile_dir(&h, &hash_a).join("config");
    let cfg_b = profile_dir(&h, &hash_b).join("config");
    fs::create_dir_all(&cfg_a).unwrap();
    fs::create_dir_all(&cfg_b).unwrap();

    // Profile A: hand-authored compact JSON hook (triggers reformat -> Keeper backup) +
    // user-authored AGENTS.md (must NOT be clobbered).
    let hand_hooks = r#"{"my-custom-hook":{"pre_run_command":[{"command":"echo mine"}]}}"#;
    fs::write(cfg_a.join("hooks.json"), hand_hooks).unwrap();
    fs::write(cfg_a.join("AGENTS.md"), "# My private profile rules\n").unwrap();

    let first = w.apply(1, &key);
    assert!(!first.failed, "{:?}", first.problems);

    // User hook is preserved alongside Mixtape's hook.
    let hooks_a: Value =
        serde_json::from_slice(&fs::read(cfg_a.join("hooks.json")).unwrap()).unwrap();
    assert!(hooks_a.get("my-custom-hook").is_some(), "{hooks_a}");
    assert!(hooks_a.get("mixtape:guard").is_some(), "{hooks_a}");
    // Keeper backed up the reformatted hooks.json.
    assert!(
        first
            .report
            .kept
            .iter()
            .any(|k| k.original.ends_with(&format!("{hash_a}/config/hooks.json"))),
        "reformatted T3 hooks.json must be backed up by Keeper: {:?}",
        first.report.kept
    );

    // User-authored AGENTS.md in profile A is untouched and emits a conflict.
    assert!(
        fs::symlink_metadata(cfg_a.join("AGENTS.md"))
            .unwrap()
            .is_file()
    );
    assert_eq!(
        fs::read_to_string(cfg_a.join("AGENTS.md")).unwrap(),
        "# My private profile rules\n"
    );
    assert!(
        first
            .problems
            .iter()
            .any(|p| p.contains(&format!("{hash_a}/config/AGENTS.md"))
                && p.contains("text that isn't in the global instructions")),
        "expected UserFile conflict for profile A AGENTS.md: {:?}",
        first.problems
    );

    // Profile B received Mixtape's AGENTS.md symlink.
    assert!(
        fs::symlink_metadata(cfg_b.join("AGENTS.md"))
            .unwrap()
            .file_type()
            .is_symlink()
    );

    // Opting Antigravity out via `[instructions] global-off = ["antigravity"]` removes
    // Mixtape's symlink from profile B while leaving profile A's user file untouched.
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some("[instructions]\nglobal-off = [\"antigravity\"]\n"),
    )]);
    let opted_out = w.apply(2, &key);
    assert!(!opted_out.failed, "{:?}", opted_out.problems);
    assert!(
        !exists(&cfg_b.join("AGENTS.md")),
        "global-off must remove Mixtape's symlink from profile B"
    );
    assert_eq!(
        fs::read_to_string(cfg_a.join("AGENTS.md")).unwrap(),
        "# My private profile rules\n",
        "global-off must never delete user-authored AGENTS.md"
    );
}

#[test]
fn security_refuses_symlinks_ignores_non_hex_and_never_touches_private_profile_state() {
    let key = Key::new(14, "Laptop");
    let guard = hook_files("guard", "echo guard");
    let mut w = World::with(
        &key,
        &[
            ("AGENTS.md", "# Global rules\n"),
            (&guard[0].0, &guard[0].1),
            (&guard[1].0, &guard[1].1),
        ],
    );
    let h = w.home().to_path_buf();
    let hash = hex64('c');
    let prof = profile_dir(&h, &hash);
    let cfg = prof.join("config");
    fs::create_dir_all(&cfg).unwrap();

    // Populate every private sibling file/folder that Mixtape MUST NEVER touch.
    let private_files = [
        (
            prof.join("antigravity-acp/oauth.json"),
            "{\"token\":\"secret\"}\n",
        ),
        (prof.join("t3-runtime-modes.json"), "{\"mode\":\"fast\"}\n"),
        (prof.join("usage-home/cache.dat"), "usage-private\n"),
        (cfg.join("config.json"), "{\"user\":\"stay\"}\n"),
        (cfg.join("projects/p1.json"), "{\"proj\":1}\n"),
        (cfg.join(".migrated"), "1\n"),
    ];
    for (p, content) in &private_files {
        write(p, content);
    }

    // Create a symlinked profile (`<hash2>/config -> decoy`) and a non-64-hex dir.
    let decoy = w.root.join("decoy-config");
    fs::create_dir_all(&decoy).unwrap();
    let sym_hash = hex64('d');
    fs::create_dir_all(profile_dir(&h, &sym_hash)).unwrap();
    symlink(&decoy, profile_dir(&h, &sym_hash).join("config")).unwrap();
    let bad_dir = h
        .join(T3_ANTIGRAVITY_PROVIDERS_REL)
        .join("not-a-sha256/config");
    fs::create_dir_all(&bad_dir).unwrap();

    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);

    // Real profile synced cleanly.
    assert!(exists(&cfg.join("hooks.json")));
    assert!(exists(&cfg.join("AGENTS.md")));

    // Symlinked decoy and non-hex dir were completely ignored.
    assert!(!exists(&decoy.join("hooks.json")));
    assert!(!exists(&decoy.join("AGENTS.md")));
    assert!(!exists(&bad_dir.join("hooks.json")));
    assert!(!exists(&bad_dir.join("AGENTS.md")));

    // Root `<hash>/AGENTS.md` was NEVER created, and every private file is byte-for-byte intact.
    assert!(!exists(&prof.join("AGENTS.md")));
    for (p, content) in &private_files {
        assert_eq!(
            fs::read_to_string(p).unwrap(),
            *content,
            "private file {} must never be modified",
            p.display()
        );
    }

    // Defense-in-depth in apply.rs: refuses direct actions targeting private files or symlinked ancestors.
    let mut bad_plan = Plan::default();
    bad_plan.actions.push(Action::WriteFile {
        path: prof.join("antigravity-acp/oauth.json"),
        was: Some(b"{\"token\":\"secret\"}\n".to_vec()),
        bytes: b"pwned\n".to_vec(),
        why: "test",
        keep: false,
        reformats: false,
        replaces: Vec::new(),
        detail: String::new(),
        mode: Some(0o600),
    });
    bad_plan.actions.push(Action::WriteFile {
        path: prof.join("AGENTS.md"),
        was: None,
        bytes: b"pwned\n".to_vec(),
        why: "test",
        keep: false,
        reformats: false,
        replaces: Vec::new(),
        detail: String::new(),
        mode: None,
    });
    bad_plan.actions.push(Action::WriteFile {
        path: profile_dir(&h, &sym_hash).join("config/hooks.json"),
        was: None,
        bytes: b"{}\n".to_vec(),
        why: "test",
        keep: false,
        reformats: false,
        replaces: Vec::new(),
        detail: String::new(),
        mode: Some(0o600),
    });
    let keeper = Keeper::new(&w.paths.replaced, &h, 0);
    let applied = apply(&bad_plan, &h, &keeper);
    assert_eq!(
        applied.done.len(),
        0,
        "apply must refuse all 3 unsafe actions"
    );
    assert_eq!(applied.failed.len(), 3, "{:?}", applied.failed);
    assert!(!exists(&decoy.join("hooks.json")));
    assert!(!exists(&prof.join("AGENTS.md")));
}

#[test]
fn skips_symlinks_to_global_conflicts_on_foreign_symlinks_and_handles_mcp_config_gracefully() {
    let key = Key::new(15, "Laptop");
    let guard = hook_files("guard", "echo guard");
    let mcp = "version = 1\n[servers.notes]\nkind = \"local\"\ncommand = \"notes-mcp\"\n";
    let mut w = World::with(
        &key,
        &[
            ("AGENTS.md", "# Global rules\n"),
            ("mcp.toml", mcp),
            (&guard[0].0, &guard[0].1),
            (&guard[1].0, &guard[1].1),
        ],
    );
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".gemini/config")).unwrap();

    // First sync so `~/.gemini/config/{AGENTS.md,hooks.json,mcp_config.json}` exist.
    let seed = w.apply(1, &key);
    assert!(!seed.failed, "{:?}", seed.problems);
    assert_clean(&seed.problems);

    let (hash_linked, hash_regular, hash_absent, hash_foreign) =
        (hex64('1'), hex64('2'), hex64('3'), hex64('4'));
    let cfg_linked = profile_dir(&h, &hash_linked).join("config");
    let cfg_regular = profile_dir(&h, &hash_regular).join("config");
    let cfg_absent = profile_dir(&h, &hash_absent).join("config");
    let cfg_foreign = profile_dir(&h, &hash_foreign).join("config");
    for d in [&cfg_linked, &cfg_regular, &cfg_absent, &cfg_foreign] {
        fs::create_dir_all(d).unwrap();
    }

    // Profile 1: symlinks hooks.json, AGENTS.md, and mcp_config.json to ~/.gemini/config/...
    for name in ["hooks.json", "AGENTS.md", "mcp_config.json"] {
        symlink(h.join(".gemini/config").join(name), cfg_linked.join(name)).unwrap();
    }
    // Profile 2: regular mcp_config.json with a user server -> reconciled non-destructively.
    fs::write(
        cfg_regular.join("mcp_config.json"),
        "{\n  \"mcpServers\": {\n    \"mine\": {\"command\": \"my-mcp\"}\n  }\n}\n",
    )
    .unwrap();
    // Profile 4: foreign symlinks -> emit standard conflicts, never write through them.
    let foreign_hooks = w.root.join("foreign-hooks.json");
    let foreign_mcp = w.root.join("foreign-mcp.json");
    for (src, name) in [
        (&foreign_hooks, "hooks.json"),
        (&foreign_mcp, "mcp_config.json"),
    ] {
        fs::write(src, "{\"untouched\":true}\n").unwrap();
        symlink(src, cfg_foreign.join(name)).unwrap();
    }

    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);

    // Profile 1: skipped silently with zero conflicts.
    assert!(
        !pass.problems.iter().any(|p| p.contains(&hash_linked)),
        "symlinks to ~/.gemini/config/ must skip silently: {:?}",
        pass.problems
    );
    assert_eq!(
        link(&cfg_linked.join("hooks.json")),
        h.join(".gemini/config/hooks.json")
    );
    assert_eq!(
        link(&cfg_linked.join("mcp_config.json")),
        h.join(".gemini/config/mcp_config.json")
    );

    // Profile 2: regular mcp_config.json reconciled while preserving user server `mine`.
    let reg_mcp: Value =
        serde_json::from_slice(&fs::read(cfg_regular.join("mcp_config.json")).unwrap()).unwrap();
    assert!(reg_mcp["mcpServers"].get("mine").is_some(), "{reg_mcp}");
    assert!(reg_mcp["mcpServers"].get("notes").is_some(), "{reg_mcp}");

    // Profile 3: absent mcp_config.json left absent so T3 can symlink it on next launch.
    assert!(!exists(&cfg_absent.join("mcp_config.json")));

    // Profile 4: foreign symlinks emitted conflicts and targets were NOT modified.
    for (name, src) in [
        ("hooks.json", &foreign_hooks),
        ("mcp_config.json", &foreign_mcp),
    ] {
        assert!(
            pass.problems.iter().any(|p| {
                p.contains(&format!("{hash_foreign}/config/{name}")) && p.contains("is a link")
            }),
            "expected link conflict for {name}: {:?}",
            pass.problems
        );
        assert_eq!(fs::read_to_string(src).unwrap(), "{\"untouched\":true}\n");
    }
}

#[test]
fn report_deduplicates_hooks_managed_and_surfaces_t3_profile_outside_hooks() {
    let key = Key::new(16, "Laptop");
    let guard = hook_files("guard", "echo guard");
    let lint = hook_files("lint", "echo lint");
    let mut w = World::with(
        &key,
        &[
            ("AGENTS.md", "# Global rules\n"),
            (&guard[0].0, &guard[0].1),
            (&guard[1].0, &guard[1].1),
            (&lint[0].0, &lint[0].1),
            (&lint[1].0, &lint[1].1),
        ],
    );
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".gemini/config")).unwrap();

    let hash_a = hex64('a');
    let hash_b = hex64('b');
    let cfg_a = profile_dir(&h, &hash_a).join("config");
    let cfg_b = profile_dir(&h, &hash_b).join("config");
    fs::create_dir_all(&cfg_a).unwrap();
    fs::create_dir_all(&cfg_b).unwrap();

    // Standalone has 1 user hook; profile A has 1 user hook; profile B symlinks to standalone.
    fs::write(
        h.join(".gemini/config/hooks.json"),
        "{\n  \"standalone-hook\": {\n    \"pre_run_command\": [{\"command\": \"echo standalone\"}]\n  }\n}\n",
    )
    .unwrap();
    fs::write(
        cfg_a.join("hooks.json"),
        "{\n  \"profile-a-hook\": {\n    \"pre_run_command\": [{\"command\": \"echo profile-a\"}]\n  }\n}\n",
    )
    .unwrap();
    symlink(
        h.join(".gemini/config/hooks.json"),
        cfg_b.join("hooks.json"),
    )
    .unwrap();

    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);

    let reports = report::harnesses(&h, &w.paths.sources, &McpNotes::default());
    let ag = reports
        .iter()
        .find(|r| r.kind == HarnessKind::Antigravity)
        .expect("antigravity report");
    assert!(ag.present);
    // Both standalone and profile A hold `mixtape:guard` and `mixtape:lint`: unique count is 2, not 4!
    assert_eq!(ag.hooks_managed, 2, "must not double-count managed hooks");

    // Outside hooks include standalone-hook AND profile-a-hook, with zero duplication from symlinked profile B.
    let commands: Vec<&str> = ag
        .hooks_outside
        .iter()
        .map(|h| h.command.as_str())
        .collect();
    assert!(
        commands.contains(&"echo standalone"),
        "{:?}",
        ag.hooks_outside
    );
    assert!(
        commands.contains(&"echo profile-a"),
        "{:?}",
        ag.hooks_outside
    );
    assert_eq!(
        commands.iter().filter(|&&c| c == "echo standalone").count(),
        1,
        "symlinked profile B must not duplicate standalone hooks: {:?}",
        ag.hooks_outside
    );
    let profile_hook = ag
        .hooks_outside
        .iter()
        .find(|h| h.command == "echo profile-a")
        .unwrap();
    assert!(
        profile_hook
            .config
            .ends_with(&format!("{hash_a}/config/hooks.json")),
        "{}",
        profile_hook.config
    );
}
