//! Machine view, client problem routing, contact state, and T3 overlay tip tests.

use mixtape_core::distribution::ProblemKind;
use mixtape_core::kernel::HarnessKind;

use super::empty_snapshot;
use crate::views::machines::{paired, report_line};
use crate::views::overview::notes_notice;
use crate::views::{
    ClientMessage, ClientNote, T3OverlayTip, classify_client_message, machines, overview,
    reported_lines, t3_overlay_tip,
};

#[test]
fn a_machine_behind_says_when_it_will_catch_up() {
    let client = |applied: Option<u64>, seen_ago: Option<u64>| {
        let now = crate::clients::now();
        serde_json::from_value::<crate::clients::Client>(serde_json::json!({
            "id": "c1", "machine": "box", "user": "me", "token_hash": "x", "paired": 0,
            "last_seen": seen_ago.map(|s| now - s),
            "report": applied.map(|a| serde_json::json!({
                "release": a, "at": 0, "harnesses": [], "problems": []
            })),
        }))
        .unwrap()
    };
    let soon = "Applies at the next check, within a minute";
    assert_eq!(
        paired(&client(Some(2), Some(30)), Some(3), false).next,
        soon
    );
    assert_eq!(paired(&client(None, Some(30)), Some(3), false).next, soon);
    assert_eq!(paired(&client(Some(3), Some(30)), Some(3), false).next, "");
    assert_eq!(
        paired(&client(None, Some(30)), None, false).next,
        "",
        "no update at all"
    );
    assert_eq!(
        paired(&client(Some(2), Some(3600)), Some(3), false).next,
        "Applies when this machine next checks in",
        "a machine that has gone quiet isn't promised a minute"
    );
    assert_eq!(
        paired(&client(None, None), Some(3), false).next,
        "Applies when this machine next checks in"
    );
}

#[test]
fn a_machine_that_refused_a_delegated_update_waits_for_the_passkey() {
    let client = |problem: &str| {
        let now = crate::clients::now();
        serde_json::from_value::<crate::clients::Client>(serde_json::json!({
            "id": "c1", "machine": "box", "user": "me", "token_hash": "x", "paired": 0,
            "last_seen": now - 30,
            "report": { "release": 7, "at": 0, "harnesses": [], "problems": [problem] },
        }))
        .unwrap()
    };
    let tap = "Needs an update signed with your passkey: Send update in Settings";
    // What mxtp says (crates/mixtape-client/src/pass.rs and scope.rs).
    for refused in [
        "refused update 9: this delegated update goes outside routine sync scope and needs an owner passkey tap: hooks/no-rm/check.sh changes hooks (requires a passkey tap)",
        "refused update 9: the first update on this machine must be signed with an owner passkey, not a delegation",
        "refused update 9: its signature was refused: the delegation has expired",
        "refused update 9: this machine's clock is not synchronized yet, so it can't judge when the delegation expires; waiting for NTP or an owner-signed update",
    ] {
        assert_eq!(
            paired(&client(refused), Some(9), false).next,
            tap,
            "{refused}"
        );
    }
    assert_eq!(
        paired(
            &client("refused update 9: the hub didn't answer"),
            Some(9),
            false
        )
        .next,
        "Applies at the next check, within a minute",
        "a refusal a passkey tap doesn't fix"
    );
    assert_eq!(
        paired(&client("hook guard skipped here: missing"), Some(9), false).next,
        "Applies at the next check, within a minute"
    );
}

#[test]
fn a_harness_row_counts_hooks_subagents_and_mcp_servers() {
    // A report from an older client has no `agents_from_mixtape` or `mcp_from_mixtape`.
    let old = r#"{"kind":"claude-code","present":true,"skills_from_mixtape":1,"skills_outside":0,"broken":0,"instructions":"imports","hooks_managed":1}"#;
    let mut h: mixtape_core::distribution::HarnessReport = serde_json::from_str(old).unwrap();
    assert_eq!(report_line(&h, true).hooks, "1 hook");
    h.agents_from_mixtape = 2;
    assert_eq!(report_line(&h, true).hooks, "1 hook · 2 subagents");
    h.mcp_from_mixtape = 2;
    assert_eq!(report_line(&h, true).hooks, "1 hook · 2 subagents · 2 MCP");
    h.hooks_managed = 0;
    h.mcp_from_mixtape = 0;
    assert_eq!(report_line(&h, true).hooks, "2 subagents");
}

/// A paired client on `machine` whose last report holds `problems`.
fn reporting(machine: &str, problems: &[&str]) -> crate::clients::Client {
    serde_json::from_value(serde_json::json!({
        "id": format!("c-{machine}"), "machine": machine, "user": "me", "token_hash": "x",
        "paired": 0, "last_seen": crate::clients::now(),
        "report": { "release": 4, "at": 0, "harnesses": [], "problems": problems },
    }))
    .unwrap()
}

/// Lines mxtp reports that are not machine-sync faults on Machines, in the words
/// `mixtape-client` writes them (`project::adopt_notes`, `desired::keep_what_runs_here`,
/// `plan`, `plan::mcp`, `defs`).
const NOT_FAULTS: &[&str] = &[
    "1 note in ~/.claude/projects/-home-u-Projects-app/memory isn't in Mixtape yet, so the folder stays; bring it in from the hub's Memory page",
    "2 notes in ~/.claude/projects/-home-u-Projects-shop/memory aren't in Mixtape yet, so the folder stays; bring them in from the hub's Memory page",
    "hook guard skipped here: ~/.claude/hooks/guard.py is not on this machine",
    "hook legacy skipped here: ~/.claude/hooks/legacy.sh can't run here",
    "hook broken skipped: hook.toml can't be read",
    // Skill, instruction, subagent, and MCP config conflicts belong on their own tabs or Home.
    "skill scratch skipped: SKILL.md (external symlink)",
    "/home/u/Projects/app has its own skill deploy, so the global skill of that name isn't linked there",
    "~/.claude/skills/deploy is your own folder or file, so Mixtape didn't link its skill deploy there",
    "~/.claude/skills/cua-driver links to ~/.cua-driver/skills/cua-driver, which Mixtape doesn't manage, so it was left alone",
    "~/.codex/AGENTS.md links to ~/old/AGENTS.md, which Mixtape doesn't manage, so it was left alone",
    "~/.claude/commands/review.md isn't a file Mixtape made, so it was left alone",
    "cua-driver is also set up by hand in Claude Code; remove it there to avoid duplicates",
    "MCP server cua-driver is set up by hand in ~/.gemini/config/mcp_config.json, so Mixtape left it alone; remove it there to let Mixtape manage it",
    "MCP server browser isn't set up on this machine: a path it requires is missing",
    "MCP server docs skipped: `url` is only for servers reached by URL",
    "MCP server local refused: it runs files from a repo, which machines don't run MCP servers from yet; install them on the machine and point to them there",
    "skill apple-release skipped here: requires xcodebuild (not installed)",
];

/// Machine-level sync, trust, or I/O faults to fix on that machine, in the words
/// `mixtape-client` writes them.
const FAULTS: &[&str] = &[
    "refused update 9: its signature was refused: the delegation has expired",
    "refused update 9: this machine's clock is not synchronized yet, so it can't judge when the delegation expires; waiting for NTP or an owner-signed update",
    "this machine's gateway token was revoked on the hub, so its agents can't reach hub and remote MCP servers until it is paired again",
    "can't write /home/u/.config/mixtape/client.toml: Read-only file system (os error 30)",
    "couldn't fetch knowledge: the hub didn't answer",
    "MCP server cua-driver is pinned to this machine, but a path it requires is missing",
];

/// The owner's rule (decision 0089): a Machines card's problem list, in problem red,
/// holds only what has to be fixed on that machine. Notes to bring in and hooks skipped
/// where their script isn't must never reach it; notes go to Home's To review instead.
#[test]
fn machines_page_shows_only_machine_faults_never_imports_or_skipped_hooks() {
    let laptop = reporting("laptop", NOT_FAULTS);
    let snap = empty_snapshot();
    let shown = machines(
        &snap.harnesses,
        "hub",
        &[],
        std::slice::from_ref(&laptop),
        (Some(4), false),
    );
    let card = shown.iter().find(|m| m.name == "laptop").unwrap();
    assert!(
        card.clients[0].problems.is_empty(),
        "not faults on Machines: {:?}",
        card.clients[0].problems
    );
    assert_eq!(card.clients[0].class, "ok", "and the card isn't red");

    let broken = reporting("box", FAULTS);
    let shown = machines(
        &snap.harnesses,
        "hub",
        &[],
        std::slice::from_ref(&broken),
        (Some(4), false),
    );
    let card = shown.iter().find(|m| m.name == "box").unwrap();
    let texts: Vec<&str> = card.clients[0]
        .problems
        .iter()
        .map(|p| p.text.as_str())
        .collect();
    assert_eq!(texts, FAULTS, "every fault shows");
    for f in FAULTS {
        assert_eq!(classify_client_message(f), ClientMessage::Fault, "{f}");
    }

    // Laptop's notes wait on Home, one line for the machine, with Bring in.
    let clients = [laptop, broken, reporting("hub", NOT_FAULTS)];
    let home = overview(
        &snap,
        &[],
        &Err(String::new()),
        false,
        "hub",
        &clients,
        &[],
        &crate::proposal_review::PendingNotes::default(),
    );
    let notes: Vec<(&str, &str, &str)> = home
        .notices
        .iter()
        .map(|n| (n.text.as_str(), n.href.as_str(), n.action))
        .collect();
    assert_eq!(
        notes,
        [(
            "3 notes across 2 projects on laptop aren't in Mixtape yet",
            "/memory#outside",
            "Import"
        )],
        "the hub's own notes come from its own look, not its report"
    );
}

/// The classifier reads meaning out of mxtp's sentences, so a reworded line in
/// `mixtape-client` would silently land on the Machines page in red. Its wording is
/// pinned here, at the source.
#[test]
fn the_wording_the_classifier_reads_is_what_mxtp_writes() {
    let project = include_str!("../../../../mixtape-client/src/project.rs");
    let desired = include_str!("../../../../mixtape-client/src/desired.rs");
    let gateway = include_str!("../../../../mixtape-client/src/gateway.rs");
    let plan = include_str!("../../../../mixtape-client/src/plan.rs");
    let plan_mcp = include_str!("../../../../mixtape-client/src/plan/mcp.rs");
    let defs = include_str!("../../../../mixtape-client/src/defs.rs");
    for (file, text, wording) in [
        (
            "project.rs",
            project,
            "\"1 note in {shown} isn't in Mixtape yet,",
        ),
        (
            "project.rs",
            project,
            "\"{n} notes in {shown} aren't in Mixtape yet,",
        ),
        ("desired.rs", desired, "\"hook {} skipped here: {why}\""),
        ("desired.rs", desired, "\"skill {name} skipped: {why}\""),
        (
            "project.rs",
            project,
            "has its own skill {name}, so the global skill of that name isn't linked there\"",
        ),
        (
            "plan.rs",
            plan,
            "links to {}, which Mixtape doesn't manage, so it was left alone",
        ),
        (
            "defs.rs",
            defs,
            "isn't a file Mixtape made, so it was left alone",
        ),
        (
            "plan/mcp.rs",
            plan_mcp,
            "MCP server {name} is set up by hand in {shown}",
        ),
        (
            "plan/mcp.rs",
            plan_mcp,
            "MCP server {} isn't set up on this machine: a path it requires is missing",
        ),
        (
            "plan/mcp.rs",
            plan_mcp,
            "MCP server {} refused: machines can't run MCP servers from a repo yet",
        ),
        (
            "desired.rs",
            desired,
            "MCP server {name} skipped: {message}",
        ),
        (
            "plan/mcp.rs",
            plan_mcp,
            "is also set up by hand in Claude Code",
        ),
        ("gateway.rs", gateway, FAULTS[2]),
    ] {
        assert!(text.contains(wording), "{file} no longer says {wording}");
    }
}

/// A fault reads in a few words, with the sentence mxtp wrote one click away. The
/// inputs are real reports from the owner's machines (2026-12-05), as an older mxtp
/// sent them (kind `other`) and as a current one does (typed).
#[test]
fn a_fault_is_a_few_words_that_open_to_the_whole_sentence() {
    let shadowed = "/home/me/Projects/shop has its own skill shop-books, so the global skill of that name isn't linked there";
    let refused = "the hub's mxtp build isn't the one your passkey signed (it has SHA-256 2c85a6a3…, not 2ade8c76…), so this machine stays at build 2c85a6a3; put the signed build back in the hub's dist folder, or send an update to sign the new one";
    let cases: [(&str, Option<ProblemKind>, &str); 5] = [
        (
            shadowed,
            None,
            "~/Projects/shop has its own skill shop-books",
        ),
        (
            refused,
            None,
            "The hub's mxtp build isn't the one your passkey signed",
        ),
        (
            refused,
            Some(ProblemKind::BuildRefused),
            "Didn't take the hub's mxtp build",
        ),
        (
            "can't write /home/u/.config/mixtape/client.toml: Read-only file system (os error 30)",
            Some(ProblemKind::WriteFailed),
            "Can't write ~/.config/mixtape/client.toml",
        ),
        (
            "couldn't fetch knowledge: the hub didn't answer",
            None,
            "Couldn't fetch knowledge: the hub didn't answer",
        ),
    ];
    for (text, kind, words) in cases {
        let note = ClientNote::fault(text.to_owned(), kind.as_ref());
        assert_eq!(note.headline, words);
        assert!(note.headline.chars().count() <= 64, "{}", note.headline);
        assert_eq!(note.text, text, "the whole sentence is kept for the drawer");
    }
    let short = ClientNote::fault(
        "couldn't fetch knowledge: the hub didn't answer".to_owned(),
        None,
    );
    assert!(short.whole, "nothing to open when the headline says it all");
    let long = ClientNote::fault(refused.to_owned(), None);
    assert!(!long.whole);
    assert!(long.detail().starts_with("The hub's mxtp build"));
    assert!(long.detail().ends_with("sign the new one."));
}

/// While the hub holds an mxtp build no update names yet, every machine refuses it:
/// that waits on the owner's next Send, so it reads as a calm next step, not a red
/// fault on each card. With no such build on the hub, a refusal is a fault.
#[test]
fn a_refused_build_waits_calmly_while_the_hub_holds_an_unsigned_one() {
    let client: crate::clients::Client = serde_json::from_value(serde_json::json!({
        "id": "c-mac", "machine": "mac", "user": "me", "token_hash": "x",
        "paired": 0, "last_seen": crate::clients::now(),
        "report": { "release": 14, "at": 0, "harnesses": [], "problems": ["refused"],
                    "problem_items": [{"kind": "build-refused", "text": "refused"}],
                    "protocol_version": 2 },
    }))
    .unwrap();
    let waiting = paired(&client, Some(14), true);
    assert!(waiting.problems.is_empty(), "{:?}", waiting.problems);
    assert_eq!(
        waiting.next,
        "Gets the new mxtp build with your next passkey-signed update"
    );
    let fault = paired(&client, Some(14), false);
    assert_eq!(fault.next, "");
    assert_eq!(
        fault.problems[0].headline,
        "Didn't take the hub's mxtp build"
    );
}

/// A current mxtp sends each problem's kind, and the hub routes by it, never by
/// its words: here the words would all read as faults, but only the faults are red.
#[test]
fn typed_problems_are_routed_by_their_kind_not_their_words() {
    let item = |kind: serde_json::Value, text: &str| {
        let mut v = kind;
        v["text"] = text.into();
        v
    };
    let items = [
        item(
            serde_json::json!({"kind": "notes-to-bring-in", "count": 3, "folders": 2}),
            "three notes, worded any way",
        ),
        item(
            serde_json::json!({"kind": "hook-skipped", "name": "guard"}),
            "guard isn't here",
        ),
        item(
            serde_json::json!({"kind": "write-failed"}),
            "can't write ~/.claude/settings.json",
        ),
        item(
            serde_json::json!({"kind": "skill-skipped", "name": "x"}),
            "skill x skipped: SKILL.md (external symlink)",
        ),
        item(
            serde_json::json!({"kind": "hub-unreachable", "cause": "tls"}),
            "couldn't get a gateway token",
        ),
        item(serde_json::json!({"kind": "auth-revoked"}), "revoked"),
        item(
            serde_json::json!({"kind": "something-newer"}),
            "a newer kind",
        ),
    ];
    let texts: Vec<&str> = items.iter().map(|i| i["text"].as_str().unwrap()).collect();
    let laptop: crate::clients::Client = serde_json::from_value(serde_json::json!({
        "id": "c-laptop", "machine": "laptop", "user": "me", "token_hash": "x",
        "paired": 0, "last_seen": crate::clients::now(),
        "report": { "release": 4, "at": 0, "harnesses": [], "problems": texts,
                    "problem_items": items, "protocol_version": 2 },
    }))
    .unwrap();
    let lines = reported_lines(laptop.report.as_ref().unwrap());
    assert_eq!(lines[0].message, ClientMessage::NotesToBringIn(3));
    assert_eq!(lines[1].message, ClientMessage::NotAFault);

    let snap = empty_snapshot();
    let shown = machines(
        &snap.harnesses,
        "hub",
        &[],
        std::slice::from_ref(&laptop),
        (Some(4), false),
    );
    let card = shown.iter().find(|m| m.name == "laptop").unwrap();
    let red: Vec<&str> = card.clients[0]
        .problems
        .iter()
        .map(|p| p.text.as_str())
        .collect();
    assert_eq!(
        red,
        [texts[2], texts[4], texts[5], texts[6]],
        "only faults, an unknown kind among them; a skipped skill is the store's"
    );
    let home = overview(
        &snap,
        &[],
        &Err(String::new()),
        false,
        "hub",
        std::slice::from_ref(&laptop),
        &[],
        &crate::proposal_review::PendingNotes::default(),
    );
    let notes: Vec<&str> = home.notices.iter().map(|n| n.text.as_str()).collect();
    assert_eq!(
        notes,
        ["3 notes across 2 projects on laptop aren't in Mixtape yet"]
    );

    // An older mxtp sends no kinds: its words are read as before.
    let legacy = reporting("laptop", NOT_FAULTS);
    assert!(
        reported_lines(legacy.report.as_ref().unwrap())
            .iter()
            .all(|l| l.kind.is_none() && l.message != ClientMessage::Fault)
    );
}

/// A delegated update refused, by kind: Machines points at Send update whatever the words.
#[test]
fn a_typed_refusal_waits_for_the_passkey() {
    let client = |kind: &str| {
        serde_json::from_value::<crate::clients::Client>(serde_json::json!({
            "id": "c1", "machine": "box", "user": "me", "token_hash": "x", "paired": 0,
            "last_seen": crate::clients::now() - 30,
            "report": { "release": 7, "at": 0, "harnesses": [], "problems": ["no"],
                        "problem_items": [{"kind": kind, "text": "no"}] },
        }))
        .unwrap()
    };
    let tap = "Needs an update signed with your passkey: Send update in Settings";
    assert_eq!(
        paired(&client("delegation-refused"), Some(9), false).next,
        tap
    );
    assert_eq!(paired(&client("clock-untrusted"), Some(9), false).next, tap);
    assert_eq!(
        paired(&client("write-failed"), Some(9), false).next,
        "Applies at the next check, within a minute"
    );
}

/// Machines says only what the hub was told: a quiet machine with nothing wrong on
/// record is asleep or offline, in muted words; one whose last report had only just got
/// through after failing names why; a machine in touch shows as before.
#[test]
fn a_quiet_machine_is_asleep_unless_its_last_report_says_it_was_failing() {
    let now = crate::clients::now();
    let client = |seen_ago: Option<u64>, contact: serde_json::Value| {
        serde_json::from_value::<crate::clients::Client>(serde_json::json!({
            "id": "c1", "machine": "box", "user": "me", "token_hash": "x", "paired": 0,
            "last_seen": seen_ago.map(|s| now - s),
            "client_version": "0.1.0", "protocol_version": 2,
            "report": { "release": 3, "at": 0, "harnesses": [], "problems": [],
                        "last_contact_error": contact },
        }))
        .unwrap()
    };
    let recent = paired(&client(Some(30), serde_json::Value::Null), Some(3), false);
    assert_eq!(recent.status, "Update 3, up to date · seen just now");
    assert_eq!(recent.class, "ok");
    assert_eq!(recent.version, "mxtp 0.1.0");

    let asleep = paired(
        &client(Some(3 * 3600), serde_json::Value::Null),
        Some(3),
        false,
    );
    assert_eq!(
        asleep.status,
        "Update 3, up to date · asleep or offline for 3 h"
    );
    assert_eq!(asleep.class, "muted", "calm, never red");
    assert_eq!(asleep.problems, Vec::new());
    let behind = paired(
        &client(Some(20 * 60), serde_json::Value::Null),
        Some(5),
        false,
    );
    assert_eq!(
        behind.status,
        "Update 3, 2 behind · asleep or offline for 20 min"
    );
    assert_eq!(behind.class, "muted");
    assert_eq!(behind.next, "Applies when this machine next checks in");

    let tls = serde_json::json!({"at": now - 4 * 3600, "kind": "tls"});
    let failing = paired(&client(Some(3 * 3600), tls.clone()), Some(3), false);
    assert_eq!(
        failing.status,
        "Update 3, up to date · can't reach the hub (TLS) · last seen 3 h ago"
    );
    assert_eq!(failing.class, "warn");
    // Back in touch: what it said about the outage no longer colours the line.
    let back = paired(&client(Some(30), tls), Some(3), false);
    assert_eq!(back.class, "ok");

    let never = paired(&client(None, serde_json::Value::Null), Some(3), false);
    assert!(never.status.ends_with("never seen"), "{}", never.status);
}

#[test]
fn each_machine_names_its_mxtp_calmly() {
    let client = |v: serde_json::Value| {
        let mut c = serde_json::json!({
            "id": "c1", "machine": "box", "user": "me", "token_hash": "x", "paired": 0,
            "last_seen": crate::clients::now(), "report": null,
        });
        for (k, val) in v.as_object().unwrap() {
            c[k] = val.clone();
        }
        serde_json::from_value::<crate::clients::Client>(c).unwrap()
    };
    let current = client(serde_json::json!({"client_version": "0.1.0", "protocol_version": 2}));
    assert_eq!(paired(&current, None, false).version, "mxtp 0.1.0");
    let older = client(serde_json::json!({"client_version": "0.0.9"}));
    assert_eq!(paired(&older, None, false).version, "mxtp 0.0.9 (older)");
    assert_eq!(
        paired(&client(serde_json::json!({})), None, false).version,
        "mxtp (older build)"
    );
    let silent = client(serde_json::json!({"last_seen": null}));
    assert_eq!(paired(&silent, None, false).version, "");
}

#[test]
fn notes_to_bring_in_read_as_one_line_per_machine() {
    assert_eq!(
        classify_client_message(NOT_FAULTS[1]),
        ClientMessage::NotesToBringIn(2)
    );
    assert_eq!(
        classify_client_message(NOT_FAULTS[0]),
        ClientMessage::NotesToBringIn(1)
    );
    assert_eq!(
        classify_client_message(NOT_FAULTS[2]),
        ClientMessage::NotAFault
    );
    let text = |n, p| notes_notice("laptop", n, p).map(|n| n.text);
    assert_eq!(text(0, 0), None);
    assert_eq!(
        text(1, 1).as_deref(),
        Some("1 note on laptop isn't in Mixtape yet")
    );
    assert_eq!(
        text(2, 1).as_deref(),
        Some("2 notes on laptop aren't in Mixtape yet")
    );
    assert_eq!(
        text(33, 4).as_deref(),
        Some("33 notes across 4 projects on laptop aren't in Mixtape yet")
    );
}

#[test]
fn hub_machine_header_outside_count_matches_per_agent_rows() {
    use mixtape_core::catalog::SkillHome;
    use mixtape_core::distribution::{HarnessView, InstalledSkill, SkillDir};
    use mixtape_core::kernel::Slug;

    let from = |name: &str| InstalledSkill::FromMixtape {
        home: SkillHome::Private,
        name: Slug::new(name).unwrap(),
    };
    let outside = |name: &str| InstalledSkill::Outside {
        name: name.to_owned(),
        detail: "its own folder".to_owned(),
    };
    let broken = |name: &str| InstalledSkill::Broken {
        name: name.to_owned(),
        target: "~/missing".to_owned(),
    };
    let harnesses = vec![
        HarnessView {
            kind: HarnessKind::ClaudeCode,
            present: true,
            skill_dirs: vec![SkillDir {
                path: "~/.claude/skills".to_owned(),
                exists: true,
                entries: vec![
                    from("synced"),
                    outside("a"),
                    outside("b"),
                    outside("c"),
                    broken("dead"),
                ],
            }],
            instructions: Vec::new(),
            hook_config: None,
            hooks: Vec::new(),
        },
        HarnessView {
            kind: HarnessKind::Codex,
            present: true,
            skill_dirs: vec![SkillDir {
                path: "~/.codex/skills".to_owned(),
                exists: true,
                entries: vec![from("synced"), outside("b"), outside("d")],
            }],
            instructions: Vec::new(),
            hook_config: None,
            hooks: Vec::new(),
        },
    ];
    let machines = machines(&harnesses, "hub", &[], &[], (Some(1), false));
    let hub = &machines[0];
    // Unique outside skills across Claude ({a,b,c}) and Codex ({b,d}) = 4; broken excluded.
    assert_eq!(hub.summary, "2 agents · 4 skills outside Mixtape");
    assert_eq!(hub.harnesses[0].skills, "1 skill from Mixtape");
    assert_eq!(hub.harnesses[0].skills_outside, "3 outside");
    assert_eq!(hub.harnesses[0].skills_broken, "1 broken");
    assert_eq!(hub.harnesses[1].skills_outside, "2 outside");
}

#[test]
fn t3_overlay_tip_lists_only_t3_machines_without_overlay_enabled() {
    use mixtape_core::distribution::{HarnessReport, Report};
    let tmp = tempfile::tempdir().unwrap();
    let store = crate::clients::Clients::open(tmp.path());
    let a = store.pair("alpha", "me", None).unwrap();
    let b = store.pair("beta", "me", None).unwrap();
    let c = store.pair("gamma", "me", None).unwrap();
    let d = store.pair("delta", "me", None).unwrap();

    let report = |t3_present: bool, overlay_enabled: bool| Report {
        release: Some(1),
        at: 100,
        harnesses: vec![HarnessReport {
            kind: HarnessKind::T3,
            present: t3_present,
            skills_from_mixtape: 0,
            skills_outside: 0,
            broken: 0,
            instructions: "none".to_owned(),
            instructions_outside: Vec::new(),
            hooks_managed: 0,
            hooks_outside: Vec::new(),
            agents_from_mixtape: 0,
            subagents_outside: Vec::new(),
            mcp_from_mixtape: 0,
            mcp_servers: Vec::new(),
            mcp_by_hand: Vec::new(),
            mcp_outside: Vec::new(),
        }],
        t3_overlay_enabled: overlay_enabled,
        ..Report::default()
    };

    assert!(t3_overlay_tip(&store.list()).is_none());

    store
        .record(
            &a.id,
            Some(report(false, false)),
            &crate::clients::Build::default(),
        )
        .unwrap();
    assert!(t3_overlay_tip(&store.list()).is_none());

    store
        .record(
            &b.id,
            Some(report(true, false)),
            &crate::clients::Build::default(),
        )
        .unwrap();
    assert_eq!(
        t3_overlay_tip(&store.list()),
        Some(T3OverlayTip {
            machines: "beta".to_owned(),
        })
    );

    store
        .record(
            &c.id,
            Some(report(true, false)),
            &crate::clients::Build::default(),
        )
        .unwrap();
    assert_eq!(
        t3_overlay_tip(&store.list()),
        Some(T3OverlayTip {
            machines: "beta and gamma".to_owned(),
        })
    );

    store
        .record(
            &d.id,
            Some(report(true, false)),
            &crate::clients::Build::default(),
        )
        .unwrap();
    assert_eq!(
        t3_overlay_tip(&store.list()),
        Some(T3OverlayTip {
            machines: "beta, delta, and gamma".to_owned(),
        })
    );

    // Once all T3 machines enable the overlay, the tip disappears.
    for id in [&b.id, &c.id, &d.id] {
        store
            .record(
                id,
                Some(report(true, true)),
                &crate::clients::Build::default(),
            )
            .unwrap();
    }
    assert!(t3_overlay_tip(&store.list()).is_none());
}

#[test]
#[allow(clippy::too_many_lines)]
fn remote_outside_hooks_route_to_hooks_and_home_never_as_machine_faults() {
    use mixtape_core::distribution::{HarnessReport, OutsideHookSummary, Report};
    let tmp = tempfile::tempdir().unwrap();
    let store = crate::clients::Clients::open(tmp.path());
    let laptop = store.pair("laptop", "me", None).unwrap();
    let hub_client = store.pair("hub", "me", None).unwrap();

    let report_with_hooks = Report {
        release: Some(4),
        at: crate::clients::now(),
        harnesses: vec![HarnessReport {
            kind: HarnessKind::ClaudeCode,
            present: true,
            skills_from_mixtape: 1,
            skills_outside: 0,
            broken: 0,
            instructions: "linked".to_owned(),
            instructions_outside: Vec::new(),
            hooks_managed: 0,
            hooks_outside: vec![
                OutsideHookSummary {
                    key: "hook:~/.claude/settings.json#111111111111".to_owned(),
                    event: "PreToolUse".to_owned(),
                    matcher: Some("Bash".to_owned()),
                    command: "~/.claude/hooks/guard.sh".to_owned(),
                    config: "~/.claude/settings.json".to_owned(),
                    name: "guard".to_owned(),
                    timeout: Some(15),
                    tool_owner: None,
                    blocked: None,
                },
                OutsideHookSummary {
                    key: "hook:~/.claude/settings.json#222222222222".to_owned(),
                    event: "PostToolUse".to_owned(),
                    matcher: None,
                    command: "OPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD ./run.sh"
                        .to_owned(),
                    config: "~/.claude/settings.json".to_owned(),
                    name: "leaky".to_owned(),
                    timeout: None,
                    tool_owner: None,
                    blocked: Some("Holds what looks like a secret".to_owned()),
                },
            ],
            agents_from_mixtape: 0,
            subagents_outside: Vec::new(),
            mcp_from_mixtape: 0,
            mcp_servers: Vec::new(),
            mcp_by_hand: Vec::new(),
            mcp_outside: Vec::new(),
        }],
        problems: vec![
            "hook leaky looks like it holds a secret (line 1), so it stays on this machine; move it to an environment variable first"
                .to_owned(),
        ],
        ..Report::default()
    };

    store
        .record(
            &laptop.id,
            Some(report_with_hooks.clone()),
            &crate::clients::Build::default(),
        )
        .unwrap();
    store
        .record(
            &hub_client.id,
            Some(report_with_hooks),
            &crate::clients::Build::default(),
        )
        .unwrap();

    // Secrets are scrubbed even on ingest before clients.json is written.
    let on_disk = std::fs::read_to_string(tmp.path().join("clients.json")).unwrap();
    assert!(!on_disk.contains("sk-proj-"), "{on_disk}");

    let list = store.list();
    let snap = empty_snapshot();

    // /machines must show ZERO red faults for outside hooks.
    let shown = machines(&snap.harnesses, "hub", &[], &list, (Some(4), false));
    let card = shown.iter().find(|m| m.name == "laptop").unwrap();
    assert_eq!(
        card.clients[0].problems,
        Vec::new(),
        "outside hooks must never be red faults on /machines"
    );
    assert_eq!(card.clients[0].class, "ok");

    // /hooks#outside shows only remote machines' outside hooks (not hub's own report).
    let remote = crate::views::remote_outside_hooks("hub", &list, &snap.catalog);
    assert_eq!(remote.len(), 2);
    assert!(remote.iter().all(|r| r.machine == "laptop"));
    assert!(remote.iter().all(|r| !r.command.contains("sk-proj-")));

    // Home -> To review routes remote outside hooks to /hooks#outside.
    let home = overview(
        &snap,
        &["laptop".to_owned()],
        &Err(String::new()),
        false,
        "hub",
        &list,
        &[],
        &crate::proposal_review::PendingNotes::default(),
    );
    assert!(
        home.notices
            .iter()
            .any(|n| n.text == "2 outside hooks on laptop" && n.href == "/hooks#outside"),
        "{:?}",
        home.notices
    );
}
