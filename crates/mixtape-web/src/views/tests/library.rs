//! Home tiles, skills, instructions, and hooks view unit tests.

use std::collections::BTreeSet;

use mixtape_core::catalog::{
    Catalog, HookDef, HookEvent, HookManifest, InstructionFile, Skill, SkillHome,
};
use mixtape_core::distribution::{FoundHook, HarnessView, ProjectHarness, ProjectView};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_fs::outside::{HookOwner, Outside, OutsideHook};
use mixtape_harness::readers::FileFacts;

use crate::views::overview::tiles;
use crate::views::{
    BuiltinSkillRow, Page, Risk, SkillRow, SkillSection, SkillsList, Snapshot, ViewScope,
    annotate_skill_skips, default_copy_slug, hooks, instruction_detail, instructions, plural,
    rewrite_frontmatter_name, skills_library,
};

#[test]
fn skipped_required_skill_is_not_counted_as_needing_attention() {
    let mut client: crate::clients::Client = serde_json::from_value(serde_json::json!({
        "id": "c1", "machine": "hub-box", "user": "me", "token_hash": "x", "paired": 0,
        "last_seen": crate::clients::now(),
        "report": { "release": 1, "at": 0, "failed": false, "problems": [], "harnesses": [] }
    }))
    .unwrap();
    client.report.as_mut().unwrap().problem_items.push(
        mixtape_core::distribution::ReportedProblem {
            kind: mixtape_core::distribution::ProblemKind::SkillSkipped {
                name: "apple-release".to_owned(),
            },
            text: "skill apple-release skipped here: requires xcodebuild".to_owned(),
        },
    );
    let row = SkillRow {
        name: "apple-release".to_owned(),
        description: String::new(),
        href: None,
        home: "private".to_owned(),
        scope_label: String::new(),
        flag: "Not in Claude Code, Codex".to_owned(),
        risk: Risk::default(),
        marks: Vec::new(),
        all: false,
        missing: Vec::new(),
        agents: Vec::new(),
        path: String::new(),
        files: 0,
        also_global: false,
        source: None,
        github_url: None,
        conflict: false,
        reasons: vec!["Not in Claude Code, Codex".to_owned()],
        requires: vec!["xcodebuild".to_owned()],
        skipped_machines: Vec::new(),
    };
    let mut list = SkillsList {
        sections: vec![SkillSection {
            id: "global".to_owned(),
            num: "I".to_owned(),
            title: "Global".to_owned(),
            rows: vec![row],
            notice: None,
            groups: Vec::new(),
        }],
        builtins: Vec::new(),
        total: 1,
        q: String::new(),
        attention: true,
        attention_count: 1,
        select: false,
        agents: Vec::new(),
        destinations: Vec::new(),
        back: String::new(),
        back_enc: String::new(),
        attention_href: String::new(),
        select_href: String::new(),
        new_href: String::new(),
        drawer_query: String::new(),
    };
    annotate_skill_skips(&mut list, &[client], "hub-box");
    assert_eq!(list.attention_count, 0);
    assert!(list.sections[0].rows.is_empty());
}

#[test]
fn copy_slug_and_frontmatter_name_rewrite_stay_valid() {
    assert_eq!(default_copy_slug("pdf-tools"), "pdf-tools-copy");
    let long = "a".repeat(64);
    let slug = default_copy_slug(&long);
    assert!(slug.len() <= 64);
    assert!(slug.ends_with("-copy"));
    assert!(Slug::new(&slug).is_ok());

    let doc = "---\nname: old-name\ndescription: \"Keep me\"\n---\n\n# Body\nname: untouched\n";
    let updated = rewrite_frontmatter_name(doc, "new-name");
    assert!(updated.starts_with("---\nname: new-name\ndescription: \"Keep me\"\n---\n"));
    assert!(updated.contains("\nname: untouched\n"));
    assert_eq!(
        rewrite_frontmatter_name("# No frontmatter\n", "x"),
        "# No frontmatter\n"
    );
}

#[test]
fn home_tile_subtitles_read_naturally_for_zero_one_and_many() {
    let mut cat = Catalog::default();
    cat.instructions.push(InstructionFile {
        scope: Scope::Global,
        file_name: "AGENTS.md".to_owned(),
        path: "~/Knowledge/AGENTS.md".to_owned(),
        body: Untrusted::new(Markdown("# Global".to_owned())),
        flags: Vec::new(),
    });
    let snap = Snapshot {
        catalog: std::sync::Arc::new(cat),
        harnesses: Vec::new(),
        projects: Vec::new(),
        library: crate::library::Index::default(),
        outside: Outside::default(),
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    let list = tiles(&snap);
    let detail = |label: &str| {
        list.iter()
            .find(|t| t.label == label)
            .unwrap()
            .detail
            .as_str()
    };
    assert_eq!(detail("Skills"), "None yet");
    assert_eq!(detail("Instructions"), "Global only");
    assert_eq!(detail("Memory"), "None yet");
    assert_eq!(detail("Hooks"), "None yet");
    assert_eq!(detail("MCP servers"), "None configured yet");

    let mut cat2 = Catalog::default();
    let proj = Slug::new("shop").unwrap();
    cat2.instructions.push(InstructionFile {
        scope: Scope::Global,
        file_name: "AGENTS.md".to_owned(),
        path: "~/Knowledge/AGENTS.md".to_owned(),
        body: Untrusted::new(Markdown("# Global".to_owned())),
        flags: Vec::new(),
    });
    cat2.instructions.push(InstructionFile {
        scope: Scope::Project(proj),
        file_name: "AGENTS.md".to_owned(),
        path: "~/shop/AGENTS.md".to_owned(),
        body: Untrusted::new(Markdown("# Shop".to_owned())),
        flags: Vec::new(),
    });
    cat2.mcp_servers.push(mixtape_core::catalog::LocalServer {
        name: Slug::new("fs").unwrap(),
        description: None,
        command: "npx".to_owned(),
        args: Vec::new(),
        env: std::collections::BTreeMap::new(),
        harnesses: None,
        requires: Vec::new(),
        machines: None,
    });
    cat2.mcp_gateway.push(mixtape_core::catalog::GatewayServer {
        name: Slug::new("gh").unwrap(),
        description: None,
        kind: mixtape_core::catalog::mcp_gateway::GatewayKind::Remote {
            url: "https://example.test/mcp".to_owned(),
            key: None,
            header: mixtape_core::catalog::mcp_gateway::KeyHeader::Bearer,
            oauth: None,
        },
        tools: None,
        harnesses: None,
        machines: None,
        approve_tools: std::collections::BTreeSet::new(),
        approve_destructive: false,
    });
    let snap2 = Snapshot {
        catalog: std::sync::Arc::new(cat2),
        harnesses: Vec::new(),
        projects: Vec::new(),
        library: crate::library::Index::default(),
        outside: Outside::default(),
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    let list2 = tiles(&snap2);
    let detail2 = |label: &str| {
        list2
            .iter()
            .find(|t| t.label == label)
            .unwrap()
            .detail
            .as_str()
    };
    assert_eq!(detail2("Instructions"), "Global + 1 project");
    assert_eq!(detail2("MCP servers"), "1 through the hub · 1 local");
}

#[test]
#[allow(clippy::too_many_lines)]
fn home_hooks_tile_matches_hooks_page_outside_count() {
    let mut cat = Catalog::default();
    for name in ["guard", "notify"] {
        cat.hooks.push(HookDef {
            name: Slug::new(name).unwrap(),
            scope: Scope::Global,
            manifest: HookManifest {
                description: String::new(),
                event: HookEvent::PreToolUse,
                matcher: None,
                run: "run.sh".to_owned(),
                timeout: None,
                harnesses: None,
                replaces: None,
                machines: None,
                enabled: true,
            },
            path: format!("~/Knowledge/hooks/{name}/hook.toml"),
            script_present: true,
            script_line: None,
            script_preview: None,
            flags: Vec::new(),
        });
    }
    // Harness config holds Mixtape's own 2 managed hooks (must NEVER count as outside),
    // plus 1 kept hook (also excluded), plus 1 visible outside hook.
    let harness = HarnessView {
        kind: HarnessKind::ClaudeCode,
        present: true,
        skill_dirs: Vec::new(),
        instructions: Vec::new(),
        hook_config: Some("~/.claude/settings.json".to_owned()),
        hooks: vec![
            FoundHook {
                event: "PreToolUse".to_owned(),
                matcher: None,
                command: "sh run.sh # mixtape:guard".to_owned(),
                timeout: None,
            },
            FoundHook {
                event: "PreToolUse".to_owned(),
                matcher: None,
                command: "sh run.sh # mixtape:notify".to_owned(),
                timeout: None,
            },
            FoundHook {
                event: "Stop".to_owned(),
                matcher: None,
                command: "echo kept".to_owned(),
                timeout: None,
            },
            FoundHook {
                event: "Stop".to_owned(),
                matcher: None,
                command: "echo visible".to_owned(),
                timeout: None,
            },
        ],
    };
    let make_outside = |name: &str, kept: bool| OutsideHook {
        key: format!("hook:~/.claude/settings.json#{name}"),
        kind: HarnessKind::ClaudeCode,
        config: "~/.claude/settings.json".to_owned(),
        event: "Stop".to_owned(),
        matcher: None,
        command: format!("echo {name}"),
        timeout: None,
        owner: HookOwner::Owner,
        mixtape_event: Some(HookEvent::Stop),
        name: name.to_owned(),
        kept,
        carry: mixtape_fs::hook_carry::Carry {
            command: format!("echo {name}"),
            script: None,
            file: None,
            also: Vec::new(),
            machine_only: None,
        },
    };
    let mut outside = Outside::default();
    outside.hooks.push(make_outside("kept", true));
    outside.hooks.push(make_outside("visible", false));
    let snap = Snapshot {
        catalog: std::sync::Arc::new(cat.clone()),
        harnesses: vec![harness.clone()],
        projects: Vec::new(),
        library: crate::library::Index::default(),
        outside,
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    let machine = Ok("hub".to_owned());
    let hooks_page = crate::import::hooks_outside(&snap, &machine);
    let tile = tiles(&snap)
        .into_iter()
        .find(|t| t.label == "Hooks")
        .unwrap();
    assert_eq!(hooks_page.rows.len(), 1);
    assert_eq!(tile.count, cat.hooks.len() + hooks_page.rows.len());
    assert_eq!(tile.detail, "2 in Mixtape · 1 outside");

    // When no unkept outside hooks remain (even though harness config still holds
    // Mixtape's own 2 managed hooks), Home's tile and /hooks both report 0 outside.
    let mut only_kept = Outside::default();
    only_kept.hooks.push(make_outside("kept", true));
    let snap_clean = Snapshot {
        catalog: std::sync::Arc::new(cat.clone()),
        harnesses: vec![harness],
        projects: Vec::new(),
        library: crate::library::Index::default(),
        outside: only_kept,
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    let hooks_page_clean = crate::import::hooks_outside(&snap_clean, &machine);
    let tile_clean = tiles(&snap_clean)
        .into_iter()
        .find(|t| t.label == "Hooks")
        .unwrap();
    assert_eq!(hooks_page_clean.rows.len(), 0);
    assert_eq!(tile_clean.count, 2);
    assert_eq!(tile_clean.detail, "In Mixtape");
}

#[test]
#[allow(clippy::too_many_lines)]
fn all_scope_on_skills_and_instructions_matches_home_tiles_and_labels_scopes() {
    let alpha = Slug::new("alpha").unwrap();
    let beta = Slug::new("beta").unwrap();
    let mut cat = Catalog::default();
    let make_skill = |home: SkillHome, name: &str, desc: &str| Skill {
        home,
        name: Slug::new(name).unwrap(),
        declared_name: None,
        description: desc.to_owned(),
        path: format!("skills/{name}/SKILL.md"),
        body: Untrusted::new(Markdown("# Body".to_owned())),
        files: vec!["SKILL.md".to_owned()],
        executables: Vec::new(),
        skipped: None,
        requires: Vec::new(),
        flags: Vec::new(),
    };
    cat.skills
        .push(make_skill(SkillHome::Private, "global-a", "A"));
    cat.skills.push(make_skill(
        SkillHome::Project(alpha.clone()),
        "alpha-only",
        "",
    ));
    cat.skills.push(make_skill(
        SkillHome::Project(beta.clone()),
        "beta-only",
        "B",
    ));
    for (scope, path) in [
        (Scope::Global, "~/Knowledge/AGENTS.md"),
        (Scope::Project(alpha.clone()), "~/Projects/alpha/AGENTS.md"),
        (Scope::Project(beta.clone()), "~/Projects/beta/AGENTS.md"),
    ] {
        cat.instructions.push(InstructionFile {
            scope,
            file_name: "AGENTS.md".to_owned(),
            path: path.to_owned(),
            body: Untrusted::new(Markdown("# Rules\n".to_owned())),
            flags: Vec::new(),
        });
    }
    let projects = vec![
        ProjectView {
            project: alpha.clone(),
            harnesses: vec![ProjectHarness {
                kind: HarnessKind::ClaudeCode,
                skills: vec!["alpha-only".to_owned()],
                instructions: Some("AGENTS.md".to_owned()),
            }],
        },
        ProjectView {
            project: beta.clone(),
            harnesses: vec![ProjectHarness {
                kind: HarnessKind::ClaudeCode,
                skills: vec!["beta-only".to_owned()],
                instructions: Some("AGENTS.md".to_owned()),
            }],
        },
    ];
    let snap = Snapshot {
        catalog: std::sync::Arc::new(cat),
        harnesses: Vec::new(),
        projects: projects.clone(),
        library: crate::library::Index::default(),
        outside: Outside::default(),
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    // Home tiles point to ?scope=all when projects exist, and counts match All scope.
    let tiles = tiles(&snap);
    let skills_tile = tiles.iter().find(|t| t.label == "Skills").unwrap();
    let instr_tile = tiles.iter().find(|t| t.label == "Instructions").unwrap();
    assert_eq!(skills_tile.href, "/skills?scope=all");
    assert_eq!(skills_tile.count, 3);
    assert_eq!(instr_tile.href, "/instructions?scope=all");
    assert_eq!(instr_tile.count, 3);

    // Skills in All scope: total matches tile, scope badges set, Needs attention matches scope.
    let all_skills = skills_library(&snap, &ViewScope::All, "", false, false);
    assert_eq!(all_skills.total, skills_tile.count);
    assert_eq!(
        all_skills.attention_count, 1,
        "alpha-only has empty description"
    );
    assert_eq!(all_skills.sections.len(), 3);
    assert_eq!(all_skills.sections[0].rows[0].scope_label, "Global");
    assert_eq!(all_skills.sections[1].rows[0].scope_label, "alpha");
    assert_eq!(all_skills.sections[2].rows[0].scope_label, "beta");

    let global_skills = skills_library(&snap, &ViewScope::Global, "", false, false);
    assert_eq!(global_skills.total, 1);
    assert_eq!(
        global_skills.attention_count, 0,
        "Global scope must not count project skill attention items"
    );
    assert_eq!(global_skills.sections[0].rows[0].scope_label, "");

    let alpha_attention =
        skills_library(&snap, &ViewScope::Project(alpha.clone()), "", true, false);
    assert_eq!(alpha_attention.attention_count, 1);
    let visible_attention: usize = alpha_attention
        .sections
        .iter()
        .map(SkillSection::shown)
        .sum();
    assert_eq!(visible_attention, alpha_attention.attention_count);

    // Instructions in All scope: matches Home tile count and labels every AGENTS.md row.
    let mut facts = crate::instructions_manage::InstructionFacts::default();
    for slug in [&alpha, &beta] {
        let mut pf = crate::instructions_manage::ProjectFacts::default();
        pf.present
            .insert("AGENTS.md".to_owned(), FileFacts::default());
        facts.projects.insert(slug.clone(), pf);
    }
    let all_instr = instructions(&snap, &ViewScope::All, &facts);
    assert_eq!(all_instr.files, instr_tile.count);
    assert_eq!(all_instr.sections.len(), 3);
    assert_eq!(all_instr.sections[0].rows[0].scope_label, "Global");
    assert_eq!(all_instr.sections[1].rows[0].scope_label, "alpha");
    assert_eq!(all_instr.sections[2].rows[0].scope_label, "beta");

    // Scope picker offers All when projects exist, and omits All when none exist.
    let with_projects = Page::new_scoped(
        "/skills",
        "Skills",
        "hub",
        &[],
        &[],
        (&projects, 0),
        &ViewScope::All,
        true,
    );
    let values: Vec<&str> = with_projects
        .scopes
        .iter()
        .map(|c| c.value.as_str())
        .collect();
    assert_eq!(values, ["all", "global", "alpha", "beta"]);
    let without_projects = Page::new_scoped(
        "/skills",
        "Skills",
        "hub",
        &[],
        &[],
        (&[], 0),
        &ViewScope::All,
        true,
    );
    let values: Vec<&str> = without_projects
        .scopes
        .iter()
        .map(|c| c.value.as_str())
        .collect();
    assert_eq!(values, ["global"]);
    assert_eq!(plural(1, "file", "files"), "1 file");
    assert_eq!(plural(2, "file", "files"), "2 files");
}

#[test]
fn instruction_detail_splits_installed_and_uninstalled_agents_and_hooks_mask_secrets() {
    let mut cat = Catalog::default();
    cat.instructions.push(InstructionFile {
        scope: Scope::Global,
        file_name: "AGENTS.md".to_owned(),
        path: "~/Knowledge/AGENTS.md".to_owned(),
        body: Untrusted::new(Markdown("# Rules\n".to_owned())),
        flags: Vec::new(),
    });
    cat.hooks.push(HookDef {
        name: Slug::new("guard").unwrap(),
        scope: Scope::Global,
        manifest: HookManifest {
            description: "Guard".to_owned(),
            event: HookEvent::PreToolUse,
            matcher: Some("Bash".to_owned()),
            run: "run.sh".to_owned(),
            timeout: Some(10),
            harnesses: None,
            replaces: None,
            machines: None,
            enabled: true,
        },
        path: "~/Knowledge/hooks/guard/hook.toml".to_owned(),
        script_present: true,
        script_line: None,
        script_preview: Some("#!/bin/sh\nAPI_KEY=secret123456 echo ok".to_owned()),
        flags: Vec::new(),
    });
    let snap = Snapshot {
        catalog: std::sync::Arc::new(cat),
        harnesses: vec![HarnessView {
            kind: HarnessKind::ClaudeCode,
            present: true,
            skill_dirs: Vec::new(),
            instructions: Vec::new(),
            hook_config: None,
            hooks: Vec::new(),
        }],
        projects: Vec::new(),
        library: crate::library::Index::default(),
        outside: Outside::default(),
        delivered: false,
        dismissed_flags: BTreeSet::new(),
    };
    let facts = crate::instructions_manage::InstructionFacts::default();
    let detail = instruction_detail(&snap, "global", "AGENTS.md", &facts).unwrap();
    assert_eq!(detail.place.switches.len(), 1);
    assert_eq!(detail.place.switches[0].name, "Claude");
    assert!(
        detail.place.uninstalled.len() >= 5,
        "uninstalled agents are split out: {:?}",
        detail.place.uninstalled
    );
    assert!(detail.place.uninstalled.iter().all(|a| a.name != "Claude"));

    let hooks = hooks(&snap, &[]);
    assert_eq!(hooks.mixtape.len(), 1);
    assert!(
        hooks.mixtape[0].script_preview.contains("API_KEY=••••"),
        "{}",
        hooks.mixtape[0].script_preview
    );
    assert!(!hooks.mixtape[0].script_preview.contains("secret123456"));
}

#[test]
fn builtin_skills_show_on_fresh_hub_and_yield_to_owner_overrides() {
    let mut catalog = Catalog::default();
    let make_snap = |cat: &Catalog| Snapshot {
        catalog: std::sync::Arc::new(cat.clone()),
        harnesses: Vec::new(),
        projects: Vec::new(),
        library: crate::library::Index::default(),
        outside: Outside::default(),
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    let snap = make_snap(&catalog);
    let list = skills_library(&snap, &ViewScope::Global, "", false, false);
    let names: Vec<&str> = list.builtins.iter().map(|b| b.name).collect();
    assert_eq!(names, vec!["mixtape", "dream"]);

    // Search filters built-in skills by name and description.
    let filtered = skills_library(&snap, &ViewScope::Global, "consolidate", false, false);
    assert_eq!(
        filtered.builtins.iter().map(|b| b.name).collect::<Vec<_>>(),
        vec!["dream"]
    );

    // Needs-attention filter hides built-in skills.
    let attn = skills_library(&snap, &ViewScope::Global, "", true, false);
    assert_eq!(attn.builtins, Vec::<BuiltinSkillRow>::new());

    // Overriding `dream` in Global skills hides the built-in `dream` row while keeping `mixtape`.
    catalog.skills.push(Skill {
        name: Slug::new("dream").unwrap(),
        home: SkillHome::Private,
        description: "Custom dream".to_owned(),
        declared_name: None,
        path: "skills/dream/SKILL.md".to_owned(),
        files: Vec::new(),
        executables: Vec::new(),
        requires: Vec::new(),
        skipped: None,
        body: Untrusted::new(Markdown(String::new())),
        flags: Vec::new(),
    });
    let overridden_snap = make_snap(&catalog);
    let overridden = skills_library(&overridden_snap, &ViewScope::Global, "", false, false);
    assert_eq!(
        overridden
            .builtins
            .iter()
            .map(|b| b.name)
            .collect::<Vec<_>>(),
        vec!["mixtape"]
    );
}
