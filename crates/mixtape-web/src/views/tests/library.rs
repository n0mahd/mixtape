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
    Page, Risk, SkillRow, SkillSection, SkillsList, Snapshot, ViewScope, annotate_skill_machines,
    default_copy_slug, hooks, hub_receives_skill, instruction_detail, instructions, plural,
    rewrite_frontmatter_name, skill_detail, skill_machines, skills_library,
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
        tool_tag: None,
        display_source: None,
        author: None,
        homepage: None,
        conflict: false,
        reasons: vec!["Not in Claude Code, Codex".to_owned()],
        requires: vec!["xcodebuild".to_owned()],
        machine_meta: None,
        drawer_machines: None,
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
    annotate_skill_machines(
        &mut list,
        &mixtape_core::catalog::Placements::default(),
        &[client],
        "hub-box",
    );
    assert_eq!(list.attention_count, 0);
    assert!(list.sections[0].rows.is_empty());
}

fn test_client(
    id: &str,
    machine: &str,
    skipped: Option<(&str, &str)>,
    has_report: bool,
) -> crate::clients::Client {
    let report = if has_report {
        serde_json::json!({
            "release": 1, "at": 0, "failed": false, "problems": [], "harnesses": []
        })
    } else {
        serde_json::Value::Null
    };
    let mut c: crate::clients::Client = serde_json::from_value(serde_json::json!({
        "id": id, "machine": machine, "user": "me", "token_hash": "x", "paired": 0,
        "last_seen": crate::clients::now(),
        "report": report
    }))
    .unwrap();
    if let (Some(rep), Some((skill, text))) = (c.report.as_mut(), skipped) {
        rep.problem_items
            .push(mixtape_core::distribution::ReportedProblem {
                kind: mixtape_core::distribution::ProblemKind::SkillSkipped {
                    name: skill.to_owned(),
                },
                text: text.to_owned(),
            });
    }
    c
}

#[test]
fn skill_machines_visibility_dedup_and_normal_states() {
    use mixtape_core::catalog::Placement;

    assert!(!skill_machines(&Placement::default(), "code-review", &[], &[], "hub", false).show);

    let one = vec![test_client("c1", "workstation", None, true)];
    assert!(
        !skill_machines(
            &Placement::default(),
            "code-review",
            &[],
            &one,
            "workstation",
            false
        )
        .show
    );

    let one_skipped = vec![test_client(
        "c1",
        "workstation",
        Some((
            "apple-release",
            "skill apple-release skipped here: requires xcodebuild (not installed)",
        )),
        true,
    )];
    let single_exc = skill_machines(
        &Placement::default(),
        "apple-release",
        &["xcodebuild".to_owned()],
        &one_skipped,
        "workstation",
        false,
    );
    assert!(single_exc.show && single_exc.open);
    assert_eq!(single_exc.summary, "Off");
    assert_eq!(
        single_exc.rows[0].subtitle.as_deref(),
        Some("xcodebuild not installed")
    );
    assert_eq!(single_exc.rows[0].next_mode, "on");
    assert_eq!(
        single_exc.helper,
        "Turns on automatically where xcodebuild is installed."
    );
    assert!(single_exc.reset_label.is_none());

    let three = vec![
        test_client("c1", "macbook-air", None, true),
        test_client("c2", "workstation", None, true),
        test_client("c2b", "WORKSTATION", None, true),
        test_client("c3", "studio-mini", None, false),
    ];
    let normal = skill_machines(
        &Placement::default(),
        "code-review",
        &[],
        &three,
        "workstation",
        false,
    );
    assert!(normal.show && !normal.open);
    assert_eq!(normal.summary, "All 3");
    assert_eq!(normal.rows.len(), 3);
    assert!(normal.rows[1].hub);
    assert!(normal.rows[0].subtitle.is_none());
    assert!(normal.rows[1].subtitle.is_none());
    assert_eq!(
        normal.rows[2].subtitle.as_deref(),
        Some("Waiting for first sync")
    );
    assert_eq!(normal.helper, "New machines get this automatically.");
    assert!(
        skill_machines(
            &Placement::default(),
            "code-review",
            &[],
            &three,
            "workstation",
            true
        )
        .open
    );
}

#[test]
fn skill_machines_overrides_path_subtitles_and_reset_copy() {
    use mixtape_core::catalog::{MachineMode, Placement};

    let mixed = vec![
        test_client("c1", "macbook-air", None, true),
        test_client(
            "c2",
            "workstation",
            Some((
                "apple-release",
                "skill apple-release skipped here: requires xcodebuild (not installed)",
            )),
            true,
        ),
        test_client(
            "c3",
            "studio-mini",
            Some((
                "apple-release",
                "skill apple-release skipped here: requires xcodebuild (not installed)",
            )),
            true,
        ),
    ];
    let reqs = vec!["xcodebuild".to_owned()];
    let auto_mixed = skill_machines(
        &Placement::default(),
        "apple-release",
        &reqs,
        &mixed,
        "workstation",
        false,
    );
    assert!(auto_mixed.show && auto_mixed.open && auto_mixed.summary == "1 of 3");
    assert!(!hub_receives_skill(
        &Placement::default(),
        "apple-release",
        &reqs,
        &mixed,
        "workstation"
    ));

    let mut overridden = Placement::default();
    overridden
        .set_machine_mode("workstation", MachineMode::On)
        .unwrap();
    let on_view = skill_machines(
        &overridden,
        "apple-release",
        &reqs,
        &mixed,
        "workstation",
        false,
    );
    assert_eq!(on_view.summary, "2 of 3");
    assert_eq!(
        on_view.rows[1].subtitle.as_deref(),
        Some("On without xcodebuild")
    );
    assert_eq!(on_view.rows[1].next_mode, "auto");
    assert_eq!(on_view.reset_label, Some("Reset to automatic"));
    assert!(hub_receives_skill(
        &overridden,
        "apple-release",
        &reqs,
        &mixed,
        "workstation"
    ));

    let mut off_all = Placement::default();
    for m in ["macbook-air", "workstation", "studio-mini"] {
        off_all.set_machine_mode(m, MachineMode::Off).unwrap();
    }
    let off_view = skill_machines(&off_all, "code-review", &[], &mixed, "workstation", false);
    assert_eq!(off_view.summary, "Off on all");
    assert_eq!(off_view.rows[0].subtitle.as_deref(), Some("Turned off"));
    assert_eq!(off_view.rows[0].next_mode, "auto");
    assert_eq!(off_view.reset_label, Some("Use on all machines"));
    assert!(!hub_receives_skill(
        &off_all,
        "code-review",
        &[],
        &mixed,
        "workstation"
    ));
}

#[test]
fn skill_machines_formats_path_requirements_as_missing() {
    use mixtape_core::catalog::Placement;

    let path_clients = vec![test_client(
        "c1",
        "workstation",
        Some((
            "local-tool",
            "skill local-tool skipped here: requires ~/.config/tool (not installed)",
        )),
        true,
    )];
    let path_view = skill_machines(
        &Placement::default(),
        "local-tool",
        &["~/.config/tool".to_owned()],
        &path_clients,
        "workstation",
        false,
    );
    assert_eq!(
        path_view.rows[0].subtitle.as_deref(),
        Some("Missing ~/.config/tool")
    );
}

fn stub_skill_row(name: &str, requires: Vec<String>) -> SkillRow {
    SkillRow {
        name: name.to_owned(),
        description: String::new(),
        href: Some(format!("/skills/private/{name}")),
        home: "private".to_owned(),
        scope_label: String::new(),
        flag: "Not in Claude Code".to_owned(),
        risk: Risk::default(),
        marks: vec![crate::views::AgentMark {
            icon: "<svg/>",
            label: "Pi".to_owned(),
        }],
        all: false,
        missing: vec![HarnessKind::ClaudeCode],
        agents: Vec::new(),
        path: format!("~/Knowledge/skills/{name}/SKILL.md"),
        files: 0,
        also_global: false,
        source: None,
        github_url: None,
        tool_tag: None,
        display_source: None,
        author: None,
        homepage: None,
        conflict: false,
        reasons: vec!["Not in Claude Code".to_owned()],
        requires,
        machine_meta: None,
        drawer_machines: None,
    }
}

#[test]
fn annotate_skill_machines_clears_stale_marks_and_populates_row_and_drawer_copy() {
    use mixtape_core::catalog::{MachineMode, Placement, Placements};

    let clients = vec![
        test_client("c1", "macbook-air", None, true),
        test_client(
            "c2",
            "workstation",
            Some((
                "apple-release",
                "skill apple-release skipped here: requires xcodebuild (not installed)",
            )),
            true,
        ),
        test_client(
            "c3",
            "studio-mini",
            Some((
                "apple-release",
                "skill apple-release skipped here: requires xcodebuild (not installed)",
            )),
            true,
        ),
    ];
    let mut placements = Placements::default();
    let mut manual_off = Placement::default();
    manual_off
        .set_machine_mode("workstation", MachineMode::Off)
        .unwrap();
    placements.set(
        &SkillHome::Private,
        &Slug::new("code-review").unwrap(),
        manual_off,
    );

    let mut list = SkillsList {
        sections: vec![SkillSection {
            id: "global".to_owned(),
            num: "I".to_owned(),
            title: "Global".to_owned(),
            rows: vec![
                stub_skill_row("apple-release", vec!["xcodebuild".to_owned()]),
                stub_skill_row("code-review", vec![]),
            ],
            notice: None,
            groups: Vec::new(),
        }],
        total: 2,
        q: String::new(),
        attention: false,
        attention_count: 2,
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
    annotate_skill_machines(&mut list, &placements, &clients, "workstation");

    let apple = &list.sections[0].rows[0];
    assert_eq!(apple.marks.len(), 0);
    assert_eq!(apple.flag, "");
    assert_eq!(apple.missing, Vec::<HarnessKind>::new());
    assert_eq!(apple.reasons, Vec::<String>::new());
    let apple_meta = apple.machine_meta.as_ref().unwrap();
    assert_eq!(apple_meta.text, "1 of 3 machines");
    assert_eq!(
        apple_meta.title,
        "On macbook-air; off on workstation, studio-mini"
    );
    let apple_drawer = apple.drawer_machines.as_ref().unwrap();
    assert_eq!(apple_drawer.headline, "On 1 of 3 machines");
    assert_eq!(
        apple_drawer.detail.as_deref(),
        Some("xcodebuild not installed on workstation, studio-mini")
    );
    assert_eq!(
        apple_drawer.manage_href.as_deref(),
        Some("/skills/private/apple-release?open=machines#machines")
    );

    let review = &list.sections[0].rows[1];
    assert_eq!(review.marks.len(), 0);
    assert_eq!(review.flag, "");
    assert_eq!(review.reasons, Vec::<String>::new());
    let review_meta = review.machine_meta.as_ref().unwrap();
    assert_eq!(review_meta.text, "2 of 3 machines");
    assert_eq!(
        review_meta.title,
        "On macbook-air, studio-mini; off on workstation"
    );
    let review_drawer = review.drawer_machines.as_ref().unwrap();
    assert_eq!(review_drawer.headline, "On 2 of 3 machines");
    assert!(review_drawer.detail.is_none());
    assert_eq!(
        review_drawer.manage_href.as_deref(),
        Some("/skills/private/code-review?open=machines#machines")
    );
    assert_eq!(list.attention_count, 0);
}

#[test]
fn machine_mode_on_never_snaps_back_for_plain_or_post_sync_requires_skills() {
    use mixtape_core::catalog::{MachineMode, Placement};

    // Case A: plain skill (requires is empty) with MachineMode::On (e.g. CLI `--on`).
    let plain_clients = vec![
        test_client("c1", "macbook-air", None, true),
        test_client("c2", "workstation", None, true),
    ];
    let mut forced_plain = Placement::default();
    forced_plain
        .set_machine_mode("workstation", MachineMode::On)
        .unwrap();
    let plain_view = skill_machines(
        &forced_plain,
        "deploy",
        &[],
        &plain_clients,
        "workstation",
        false,
    );
    let ws = &plain_view.rows[1];
    assert!(ws.active);
    assert_eq!(ws.next_mode, "off");
    assert_eq!(ws.flip_on_value, "off");
    assert_eq!(ws.flip_off_value, "auto");
    assert!(ws.subtitle.is_none());

    // Case B: requires skill AFTER `mxtp run` with MachineMode::On — zero SkillSkipped problems,
    // only `Report.missing_requires` populated!
    let mut synced_ws = test_client("c2", "workstation", None, true);
    synced_ws
        .report
        .as_mut()
        .unwrap()
        .missing_requires
        .insert("apple-release".to_owned(), vec!["xcodebuild".to_owned()]);
    let post_sync = vec![test_client("c1", "macbook-air", None, true), synced_ws];
    let reqs = vec!["xcodebuild".to_owned()];
    let mut forced_req = Placement::default();
    forced_req
        .set_machine_mode("workstation", MachineMode::On)
        .unwrap();
    let on_view = skill_machines(
        &forced_req,
        "apple-release",
        &reqs,
        &post_sync,
        "workstation",
        false,
    );
    assert!(on_view.rows[1].active);
    assert_eq!(
        on_view.rows[1].subtitle.as_deref(),
        Some("On without xcodebuild")
    );
    assert_eq!(on_view.rows[1].next_mode, "auto");
    assert_eq!(on_view.rows[1].flip_on_value, "auto");
    assert_eq!(on_view.rows[1].flip_off_value, "on");

    // Flipping back to Auto immediately renders OFF with `xcodebuild not installed` (no snap-back!).
    let back_to_auto = skill_machines(
        &Placement::default(),
        "apple-release",
        &reqs,
        &post_sync,
        "workstation",
        false,
    );
    assert!(!back_to_auto.rows[1].active);
    assert_eq!(
        back_to_auto.rows[1].subtitle.as_deref(),
        Some("xcodebuild not installed")
    );
    assert_eq!(back_to_auto.rows[1].next_mode, "on");

    // Once xcodebuild is installed on workstation (`missing_requires` clears), MachineMode::On
    // stops claiming "On without xcodebuild" and flips to `off` cleanly.
    let installed_clients = vec![
        test_client("c1", "macbook-air", None, true),
        test_client("c2", "workstation", None, true),
    ];
    let installed_view = skill_machines(
        &forced_req,
        "apple-release",
        &reqs,
        &installed_clients,
        "workstation",
        false,
    );
    assert!(installed_view.rows[1].active);
    assert!(installed_view.rows[1].subtitle.is_none());
    assert_eq!(installed_view.rows[1].next_mode, "off");
    assert_eq!(installed_view.rows[1].flip_on_value, "off");
    assert_eq!(installed_view.rows[1].flip_off_value, "auto");
}

#[test]
fn project_skill_ignores_same_named_global_skill_skipped_and_single_machine_drawer_copy() {
    use mixtape_core::catalog::{MachineMode, Placement, Placements};

    let mut client = test_client(
        "c1",
        "workstation",
        Some((
            "apple-release",
            "skill apple-release skipped here: requires xcodebuild (not installed)",
        )),
        true,
    );
    client
        .report
        .as_mut()
        .unwrap()
        .missing_requires
        .insert("apple-release".to_owned(), vec!["xcodebuild".to_owned()]);
    let clients = vec![client];

    let mut project_row = stub_skill_row("apple-release", vec!["xcodebuild".to_owned()]);
    project_row.home = "shop".to_owned();
    project_row.href = Some("/skills/shop/apple-release".to_owned());

    let global_missing_row = stub_skill_row("apple-release", vec!["xcodebuild".to_owned()]);
    let global_off_row = stub_skill_row("code-review", vec![]);

    let mut placements = Placements::default();
    let mut off = Placement::default();
    off.set_machine_mode("workstation", MachineMode::Off)
        .unwrap();
    placements.set(&SkillHome::Private, &Slug::new("code-review").unwrap(), off);

    let mut list = SkillsList {
        sections: vec![SkillSection {
            id: "global".to_owned(),
            num: "I".to_owned(),
            title: "Global".to_owned(),
            rows: vec![global_missing_row, global_off_row, project_row],
            notice: None,
            groups: Vec::new(),
        }],
        total: 3,
        q: String::new(),
        attention: false,
        attention_count: 3,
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

    annotate_skill_machines(&mut list, &placements, &clients, "workstation");

    // Single-machine drawer copy says "Off on workstation" / "Turned off on workstation".
    let global_missing = &list.sections[0].rows[0];
    assert_eq!(
        global_missing
            .drawer_machines
            .as_ref()
            .map(|d| d.headline.as_str()),
        Some("Off on workstation")
    );
    let global_off = &list.sections[0].rows[1];
    assert_eq!(
        global_off
            .drawer_machines
            .as_ref()
            .map(|d| d.headline.as_str()),
        Some("Turned off on workstation")
    );

    // Same-named project skill must NOT inherit global SkillSkipped / missing_requires.
    let proj = &list.sections[0].rows[2];
    assert_eq!(proj.marks.len(), 1);
    assert!(proj.machine_meta.is_none());
    assert!(proj.drawer_machines.is_none());
    assert!(hub_receives_skill(
        &Placement::default(),
        "apple-release",
        &[],
        &clients,
        "workstation"
    ));
}

#[test]
fn machine_differs_is_suppressed_when_hub_does_not_receive_skill() {
    let switches = vec![crate::skills_place::Switch {
        id: "claude-code",
        name: "Claude Code",
        icon: "",
        on: true,
        locked: None,
        note: None,
    }];
    let agents = vec![crate::views::AgentState {
        icon: "",
        name: "Claude Code",
        state: "doesn't have it".to_owned(),
        class: "warn",
    }];
    assert_eq!(
        crate::skills_place::machine_differs(&switches, &agents, true, true),
        vec!["missing for Claude Code".to_owned()]
    );
    assert_eq!(
        crate::skills_place::machine_differs(&switches, &agents, true, false),
        Vec::<String>::new()
    );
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
        author: None,
        homepage: None,
        source: None,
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
#[allow(clippy::too_many_lines)]
fn builtin_skills_fold_into_agent_and_tool_skills_and_yield_to_overrides() {
    let mut catalog = Catalog::default();
    let harnesses = vec![
        HarnessView {
            kind: HarnessKind::ClaudeCode,
            present: true,
            skill_dirs: vec![mixtape_core::distribution::SkillDir {
                path: "~/.claude/skills".to_owned(),
                exists: true,
                entries: vec![
                    mixtape_core::distribution::InstalledSkill::BuiltIn {
                        name: Slug::new("mixtape").unwrap(),
                    },
                    mixtape_core::distribution::InstalledSkill::BuiltIn {
                        name: Slug::new("dream").unwrap(),
                    },
                ],
            }],
            instructions: Vec::new(),
            hook_config: None,
            hooks: Vec::new(),
        },
        HarnessView {
            kind: HarnessKind::Codex,
            present: true,
            skill_dirs: vec![mixtape_core::distribution::SkillDir {
                path: "~/.codex/skills".to_owned(),
                exists: true,
                entries: vec![mixtape_core::distribution::InstalledSkill::BuiltIn {
                    name: Slug::new("mixtape").unwrap(),
                }],
            }],
            instructions: Vec::new(),
            hook_config: None,
            hooks: Vec::new(),
        },
    ];
    let make_snap = |cat: &Catalog| Snapshot {
        catalog: std::sync::Arc::new(cat.clone()),
        harnesses: harnesses.clone(),
        projects: Vec::new(),
        library: crate::library::Index::default(),
        outside: Outside::default(),
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    let snap = make_snap(&catalog);
    let out = crate::import::skills_outside(&snap, &ViewScope::Global, "", false, false);
    assert_eq!(out.mixtape_builtins, 2);
    let names: Vec<&str> = out.built_in.iter().map(|b| b.name.as_str()).collect();
    assert_eq!(names, vec!["mixtape", "dream"]);
    assert!(out.built_in.iter().all(|b| b.state == "mixtape"));
    assert!(
        out.built_in
            .iter()
            .all(|b| b.flag == "Installed by Mixtape")
    );
    assert!(out.built_in.iter().all(|b| b.key.is_empty()));
    // Live agent visibility: `mixtape` is in both present agents (`all == true`); `dream` only in Claude.
    assert!(out.built_in[0].all);
    assert_eq!(out.built_in[0].marks.len(), 1);
    assert!(!out.built_in[1].all);
    assert_eq!(out.built_in[1].marks.len(), 1);
    assert_eq!(out.built_in[1].marks[0].label, "Claude has it");

    // When Artifacts is enabled, `mixtape-artifacts` joins `Agent & tool skills`.
    let with_artifacts = crate::import::skills_outside(&snap, &ViewScope::Global, "", false, true);
    assert_eq!(with_artifacts.mixtape_builtins, 3);
    assert_eq!(
        with_artifacts
            .built_in
            .iter()
            .map(|b| b.name.as_str())
            .collect::<Vec<_>>(),
        vec!["mixtape", "dream", "mixtape-artifacts"]
    );

    // Search filters built-in skills by name, description, AND provenance tag.
    let by_desc =
        crate::import::skills_outside(&snap, &ViewScope::Global, "consolidate", false, false);
    assert_eq!(
        by_desc
            .built_in
            .iter()
            .map(|b| b.name.as_str())
            .collect::<Vec<_>>(),
        vec!["dream"]
    );
    let by_tag = crate::import::skills_outside(
        &snap,
        &ViewScope::Global,
        "installed by mixtape",
        false,
        true,
    );
    assert_eq!(by_tag.built_in.len(), 3);

    // Needs-attention filter hides `#built-in` / Mixtape built-ins.
    let attn = crate::import::skills_outside(&snap, &ViewScope::Global, "", true, true);
    assert!(attn.built_in.is_empty());

    // Overriding `dream` in Global skills hides the built-in `dream` row while keeping `mixtape`.
    catalog.skills.push(Skill {
        name: Slug::new("dream").unwrap(),
        home: SkillHome::Private,
        description: "Custom dream".to_owned(),
        declared_name: None,
        author: None,
        homepage: None,
        source: None,
        path: "skills/dream/SKILL.md".to_owned(),
        files: Vec::new(),
        executables: Vec::new(),
        requires: Vec::new(),
        skipped: None,
        body: Untrusted::new(Markdown(String::new())),
        flags: Vec::new(),
    });
    let overridden_snap = make_snap(&catalog);
    let overridden =
        crate::import::skills_outside(&overridden_snap, &ViewScope::Global, "", false, false);
    assert_eq!(overridden.mixtape_builtins, 1);
    assert_eq!(
        overridden
            .built_in
            .iter()
            .map(|b| b.name.as_str())
            .collect::<Vec<_>>(),
        vec!["mixtape"]
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn deterministic_tool_tags_and_agents_lock_fallback() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().join("home");
    let knowledge = home.join("Knowledge");
    std::fs::create_dir_all(knowledge.join("skills")).unwrap();
    let xdg_state = home.join(".local/state");
    let primary_lock = mixtape_fs::lock::global_lock_path(&home, Some(&xdg_state));
    let fallback_lock = mixtape_fs::lock::global_lock_path(&home, None);
    std::fs::create_dir_all(primary_lock.parent().unwrap()).unwrap();
    std::fs::create_dir_all(fallback_lock.parent().unwrap()).unwrap();

    // Primary XDG lock tracks `tracked-gh` and overrides `pkg-skill`.
    std::fs::write(
        &primary_lock,
        r#"{
  "version": 3,
  "skills": {
    "tracked-gh": {
      "source": "acme/primary",
      "sourceType": "github",
      "skillFolderHash": "0123456789abcdef0123456789abcdef01234567"
    },
    "pkg-skill": {
      "source": "primary-pkg",
      "sourceType": "node_modules"
    }
  }
}"#,
    )
    .unwrap();
    // Fallback ~/.agents/.skill-lock.json provides display-only attribution for skills absent
    // from the XDG lock (`fallback-local`, `fallback-wk`, `fallback-gh`), and loses to primary
    // on `pkg-skill`.
    std::fs::write(
        &fallback_lock,
        r#"{
  "version": 3,
  "skills": {
    "pkg-skill": {
      "source": "stale-fallback-pkg",
      "sourceType": "node_modules"
    },
    "fallback-local": {
      "source": "/opt/tools/my-local-tool",
      "sourceType": "local"
    },
    "fallback-wk": {
      "source": "https://skills.example.com/.well-known/skills/wk",
      "sourceType": "well-known"
    },
    "fallback-gh": {
      "source": "acme/fallback-repo",
      "sourceType": "github"
    }
  }
}"#,
    )
    .unwrap();

    let mut catalog = Catalog::default();
    catalog
        .mcp_servers
        .push(mixtape_core::catalog::LocalServer {
            name: Slug::new("cua-driver").unwrap(),
            description: None,
            command: "cua-driver".to_owned(),
            args: Vec::new(),
            env: std::collections::BTreeMap::new(),
            harnesses: None,
            machines: None,
            requires: Vec::new(),
        });
    let mk = |name: &str, requires: &[&str], source: Option<&str>| Skill {
        name: Slug::new(name).unwrap(),
        home: SkillHome::Private,
        description: format!("{name} desc"),
        declared_name: None,
        author: Some("n0mahd".to_owned()),
        homepage: Some("https://mxtp.dev".to_owned()),
        source: source.map(str::to_owned),
        path: format!("~/Knowledge/skills/{name}/SKILL.md"),
        files: Vec::new(),
        executables: Vec::new(),
        requires: requires.iter().map(|s| (*s).to_owned()).collect(),
        skipped: None,
        body: Untrusted::new(Markdown(String::new())),
        flags: Vec::new(),
    };
    catalog.skills.push(mk("cua-driver", &[], None));
    catalog.skills.push(mk(
        "browser",
        &["bash", "git", "curl", "python3", "node", "jq", "ardia"],
        None,
    ));
    catalog.skills.push(mk(
        "generic-only",
        &["sh", "bash", "git", "curl", "python3", "node", "jq"],
        None,
    ));
    catalog
        .skills
        .push(mk("tracked-gh", &[], Some("ignored-because-grouped")));
    catalog.skills.push(mk("pkg-skill", &[], None));
    catalog.skills.push(mk("fallback-local", &[], None));
    catalog.skills.push(mk("fallback-wk", &[], None));
    catalog.skills.push(mk("fallback-gh", &[], None));
    catalog.skills.push(mk("front-src", &[], Some("omarchy")));

    let sources = mixtape_fs::Sources {
        home,
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let library = crate::library::Index::read(&sources, &primary_lock, &catalog, &[], None);
    assert_eq!(
        library.source(&SkillHome::Private, "tracked-gh"),
        Some("acme/primary")
    );
    assert_eq!(
        library.source(&SkillHome::Private, "fallback-gh"),
        None,
        "fallback ~/.agents/.skill-lock.json is display-only and never update-tracked"
    );
    assert_eq!(
        library.display_source(&SkillHome::Private, "fallback-gh"),
        Some("acme/fallback-repo")
    );
    assert_eq!(
        library.display_source(&SkillHome::Private, "pkg-skill"),
        Some("primary-pkg")
    );

    let snap = Snapshot {
        catalog: std::sync::Arc::new(catalog),
        harnesses: Vec::new(),
        projects: Vec::new(),
        library,
        outside: Outside::default(),
        delivered: true,
        dismissed_flags: BTreeSet::new(),
    };
    let list = skills_library(&snap, &ViewScope::Global, "", false, false);
    // Only primary-lock GitHub skills form an update-checkable "From <owner/repo>" group.
    assert_eq!(
        list.sections[0]
            .groups
            .iter()
            .map(|g| g.source.as_str())
            .collect::<Vec<_>>(),
        vec!["acme/primary"]
    );
    let tag_of = |name: &str| {
        list.sections[0]
            .all_rows()
            .find(|r| r.name == name)
            .and_then(|r| r.tool_tag.clone())
    };
    assert_eq!(tag_of("cua-driver").as_deref(), Some("MCP · cua-driver"));
    assert_eq!(tag_of("browser").as_deref(), Some("ardia"));
    assert_eq!(tag_of("generic-only"), None);
    // Already grouped under "From acme/primary", so frontmatter `source` does not duplicate as a tag.
    assert_eq!(tag_of("tracked-gh"), None);
    assert_eq!(tag_of("pkg-skill").as_deref(), Some("primary-pkg"));
    assert_eq!(tag_of("fallback-local").as_deref(), Some("my-local-tool"));
    assert_eq!(tag_of("fallback-wk").as_deref(), Some("skills.example.com"));
    // Fallback-only GitHub skill stays ungrouped (no Check for updates) and gets display attribution.
    assert_eq!(tag_of("fallback-gh").as_deref(), Some("acme/fallback-repo"));
    assert_eq!(tag_of("front-src").as_deref(), Some("omarchy"));

    // Search matches by deterministic tool tag.
    let by_tool = skills_library(&snap, &ViewScope::Global, "ardia", false, false);
    assert_eq!(
        by_tool.sections[0]
            .all_rows()
            .map(|r| r.name.as_str())
            .collect::<Vec<_>>(),
        vec!["browser"]
    );

    // Detail view exposes tool tag, author, and validated https:// homepage.
    let detail = skill_detail(&snap, "private", "browser").unwrap();
    assert_eq!(detail.tool_tag.as_deref(), Some("ardia"));
    assert_eq!(detail.author.as_deref(), Some("n0mahd"));
    assert_eq!(detail.homepage.as_deref(), Some("https://mxtp.dev"));
}
