//! Cross-machine outside-hook reporting (`HarnessReport::hooks_outside`), automatic
//! ledgered hook return (`hook_return::queue_new`), and `mxtp hooks propose` CLI.

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::PathBuf;

use crate::common::{Key, World, write};
use base64::Engine as _;
use mixtape_client::{hook_return, outbox};
use mixtape_core::kernel::HarnessKind;
use mixtape_core::proposal::{Kind, State as ProposalState, Status};

fn ledger(w: &World) -> PathBuf {
    w.paths.state.with_file_name(hook_return::LEDGER)
}

fn claude_settings(w: &World, hooks_json: &str) {
    write(
        &w.home().join(".claude/settings.json"),
        &format!(r#"{{"hooks": {hooks_json}}}"#),
    );
}

#[test]
fn report_includes_secret_masked_outside_hooks_and_excludes_mixtape_managed_ones() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(
        &key,
        &[
            (
                "hooks/managed/hook.toml",
                "description = \"Managed\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n",
            ),
            ("hooks/managed/run.sh", "#!/bin/sh\nexit 0\n"),
        ],
    );
    let script = w.home().join(".claude/hooks/lint-check.sh");
    write(&script, "#!/bin/sh\necho ok\n");
    fs::set_permissions(&script, fs::Permissions::from_mode(0o755)).unwrap();

    claude_settings(
        &w,
        r#"{
            "PreToolUse": [
                {"matcher": "Bash", "hooks": [{"type": "command", "command": "~/.claude/hooks/lint-check.sh"}]},
                {"matcher": "Bash", "hooks": [{"type": "command", "command": "OPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD ./leak.sh"}]}
            ]
        }"#,
    );

    let pass = w.apply(1, &key);
    let claude = pass
        .report
        .harnesses
        .iter()
        .find(|h| h.kind == HarnessKind::ClaudeCode)
        .unwrap();
    assert!(
        claude.hooks_managed >= 1,
        "managed={}",
        claude.hooks_managed
    );
    assert_eq!(claude.hooks_outside.len(), 2, "{:?}", claude.hooks_outside);

    let lint_check = claude
        .hooks_outside
        .iter()
        .find(|h| h.command.contains("lint-check.sh"))
        .unwrap();
    assert_eq!(lint_check.event, "PreToolUse");
    assert_eq!(lint_check.matcher.as_deref(), Some("Bash"));
    assert!(lint_check.blocked.is_none());

    let leaky = claude
        .hooks_outside
        .iter()
        .find(|h| h.command.contains("leak.sh"))
        .unwrap();
    assert!(!leaky.command.contains("sk-proj-"), "{}", leaky.command);
    assert!(
        leaky.blocked.is_some(),
        "secret hook must be marked blocked"
    );

    // Whole serialized report must never contain the secret.
    let report_json = serde_json::to_string(&pass.report).unwrap();
    assert!(!report_json.contains("sk-proj-"), "{report_json}");
}

#[test]
fn new_outside_hook_is_queued_once_carries_script_and_reproposes_on_change() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);

    let script = w.home().join(".claude/hooks/lint-check.sh");
    write(&script, "#!/bin/sh\necho v1\n");
    fs::set_permissions(&script, fs::Permissions::from_mode(0o755)).unwrap();
    claude_settings(
        &w,
        r#"{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"~/.claude/hooks/lint-check.sh"}]}]}"#,
    );

    let first = hook_return::queue_new(&w.paths, &w.config, &w.state, 100);
    assert_eq!(first.queued, ["lint-check"]);
    assert_eq!(first.held, Vec::<String>::new());

    let queued = outbox::list(&w.paths.outbox);
    assert_eq!(queued.len(), 1);
    let p = &queued[0].proposal;
    assert_eq!(p.kind, Kind::Hook);
    assert_eq!(p.name, "lint-check");
    let paths: Vec<&str> = p.files.iter().map(|f| f.path.as_str()).collect();
    assert_eq!(paths, ["hook.toml", "run.sh", "lint-check.sh"]);
    let carried = base64::engine::general_purpose::STANDARD
        .decode(&p.files[2].content)
        .unwrap();
    assert_eq!(carried, b"#!/bin/sh\necho v1\n");

    let mode = fs::metadata(ledger(&w)).unwrap().permissions().mode();
    assert_eq!(mode & 0o777, 0o600);

    // Hub accepted it (outbox drained): idle run writes nothing and queues nothing.
    outbox::remove(&w.paths.outbox, &p.key);
    let mtime = fs::metadata(ledger(&w)).unwrap().modified().unwrap();
    std::thread::sleep(std::time::Duration::from_millis(20));

    let idle = hook_return::queue_new(&w.paths, &w.config, &w.state, 101);
    assert_eq!(idle, hook_return::Returned::default());
    assert_eq!(outbox::list(&w.paths.outbox), []);
    assert_eq!(
        fs::metadata(ledger(&w)).unwrap().modified().unwrap(),
        mtime,
        "idle run writes nothing"
    );

    // Editing the carried script produces a fresh proposal key and queues again.
    write(&script, "#!/bin/sh\necho v2\n");
    let changed = hook_return::queue_new(&w.paths, &w.config, &w.state, 102);
    assert_eq!(changed.queued, ["lint-check"]);
    let again = outbox::list(&w.paths.outbox);
    assert_eq!(again.len(), 1);
    assert_ne!(again[0].proposal.key, p.key);
}

#[test]
fn secret_hook_is_refused_without_leaking_and_said_once() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);

    claude_settings(
        &w,
        r#"{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"OPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD ./run.sh"}]}]}"#,
    );

    let first = hook_return::queue_new(&w.paths, &w.config, &w.state, 100);
    assert_eq!(first.queued, Vec::<String>::new());
    assert_eq!(first.held.len(), 1);
    assert!(!first.held[0].contains("sk-proj-"), "{:?}", first.held);
    assert_eq!(outbox::list(&w.paths.outbox), []);

    let second = hook_return::queue_new(&w.paths, &w.config, &w.state, 101);
    assert_eq!(second, hook_return::Returned::default(), "said once");
}

#[test]
fn per_pass_cap_bounds_auto_staging_and_next_pass_picks_up_rest() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);

    let total = hook_return::MAX_PER_PASS + 3;
    let mut entries = Vec::new();
    for i in 0..total {
        let script = w.home().join(format!(".claude/hooks/hook-{i}.sh"));
        write(&script, &format!("#!/bin/sh\necho {i}\n"));
        fs::set_permissions(&script, fs::Permissions::from_mode(0o755)).unwrap();
        entries.push(format!(
            r#"{{"matcher":"Bash","hooks":[{{"type":"command","command":"~/.claude/hooks/hook-{i}.sh"}}]}}"#
        ));
    }
    claude_settings(&w, &format!(r#"{{"PreToolUse":[{}]}}"#, entries.join(",")));

    let pass1 = hook_return::queue_new(&w.paths, &w.config, &w.state, 100);
    assert_eq!(pass1.queued.len(), hook_return::MAX_PER_PASS);
    assert_eq!(
        outbox::list(&w.paths.outbox).len(),
        hook_return::MAX_PER_PASS
    );

    let pass2 = hook_return::queue_new(&w.paths, &w.config, &w.state, 101);
    assert_eq!(pass2.queued.len(), 3);
    assert_eq!(outbox::list(&w.paths.outbox).len(), total);

    let pass3 = hook_return::queue_new(&w.paths, &w.config, &w.state, 102);
    assert_eq!(pass3.queued, Vec::<String>::new());
}

#[test]
fn before_first_update_and_kept_hooks_are_skipped() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    claude_settings(
        &w,
        r#"{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"}]}]}"#,
    );
    assert_eq!(
        hook_return::queue_new(&w.paths, &w.config, &w.state, 100),
        hook_return::Returned::default()
    );
    assert!(!ledger(&w).exists());

    w.apply(1, &key);
    let found = hook_return::found(&w.paths, &w.state);
    assert_eq!(found.len(), 1);
    let item_key = found[0].key.clone();
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some(&format!("[keep]\nitems = [\"{item_key}\"]\n")),
    )]);
    w.apply(2, &key);
    assert_eq!(
        hook_return::queue_new(&w.paths, &w.config, &w.state, 101),
        hook_return::Returned::default()
    );
}

#[test]
fn cli_propose_lists_dry_runs_submits_and_prints_review_url() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);

    let script = w.home().join(".claude/hooks/fmt.sh");
    write(&script, "#!/bin/sh\necho fmt\n");
    fs::set_permissions(&script, fs::Permissions::from_mode(0o755)).unwrap();
    claude_settings(
        &w,
        r#"{"PreToolUse":[
            {"matcher":"Bash","hooks":[{"type":"command","command":"~/.claude/hooks/fmt.sh"}]},
            {"matcher":"Bash","hooks":[{"type":"command","command":"OPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD ./bad.sh"}]}
        ]}"#,
    );

    // 1. List in JSON mode: secret masked, importable vs blocked reported.
    let mut out = Vec::new();
    let code = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["--json"],
        |_| panic!("list must not submit"),
        &mut out,
    )
    .unwrap();
    assert_eq!(code, std::process::ExitCode::SUCCESS);
    let listed: serde_json::Value = serde_json::from_str(&out.join("\n")).unwrap();
    assert_eq!(
        listed["review_url"],
        format!("{}/hooks#hook-proposals", w.config.hub)
    );
    assert_eq!(listed["hooks"].as_array().unwrap().len(), 2);
    assert!(!out.join("\n").contains("sk-proj-"));

    // 2. Dry-run --all does not submit or write ledger.
    let mut dry_out = Vec::new();
    let mut calls = 0usize;
    let code = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["--all", "--dry-run", "--json"],
        |_| {
            calls += 1;
            unreachable!()
        },
        &mut dry_out,
    )
    .unwrap();
    assert_eq!(code, std::process::ExitCode::SUCCESS);
    assert_eq!(calls, 0);
    assert!(!ledger(&w).exists());
    let dry_val: serde_json::Value = serde_json::from_str(&dry_out.join("\n")).unwrap();
    assert_eq!(dry_val["dry_run"], true);
    assert_eq!(dry_val["proposed"].as_array().unwrap().len(), 1);
    assert_eq!(dry_val["skipped"].as_array().unwrap().len(), 1);

    // 3. Submit by name (slug) calls submit once, updates ledger, and prints review URL.
    let mut sub_out = Vec::new();
    let mut sent_names = Vec::new();
    let code = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["fmt"],
        |p| {
            sent_names.push(p.name.clone());
            Ok(Status {
                key: p.key.clone(),
                kind: p.kind,
                name: p.name.clone(),
                state: ProposalState::Waiting,
                at: 100,
                note: String::new(),
            })
        },
        &mut sub_out,
    )
    .unwrap();
    assert_eq!(code, std::process::ExitCode::SUCCESS);
    assert_eq!(sent_names, ["fmt"]);
    assert!(ledger(&w).exists());
    let joined = sub_out.join("\n");
    assert!(joined.contains("Proposed hook fmt (waiting)."), "{joined}");
    assert!(
        joined.contains(&format!("{}/hooks#hook-proposals", w.config.hub)),
        "{joined}"
    );

    // 4. Attempting to propose the secret hook by name is refused without leaking secret.
    let err = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["bad"],
        |_| panic!("must refuse secret hook"),
        &mut Vec::new(),
    )
    .unwrap_err();
    assert!(!err.contains("sk-proj-"), "{err}");
}

#[test]
fn flag_style_secret_hooks_never_stage_and_report_blocked_redacted() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);

    claude_settings(
        &w,
        r#"{"PreToolUse":[
            {"matcher":"Bash","hooks":[{"type":"command","command":"my-tool --api-key hunter2secret"}]},
            {"matcher":"Bash","hooks":[{"type":"command","command":"my-tool --token mysecret123"}]},
            {"matcher":"Bash","hooks":[{"type":"command","command":"my-tool --password supersecret"}]},
            {"matcher":"Bash","hooks":[{"type":"command","command":"my-tool -k secret99"}]},
            {"matcher":"Bash","hooks":[{"type":"command","command":"docker run -p 8080:8080 nginx"}]}
        ]}"#,
    );

    // 1. Report marks all 4 flag-style secret hooks as blocked with redacted commands,
    //    while keeping `docker run -p 8080:8080 nginx` unblocked and unredacted.
    let pass = w.apply(2, &key);
    let claude = pass
        .report
        .harnesses
        .iter()
        .find(|h| h.kind == HarnessKind::ClaudeCode)
        .unwrap();
    assert_eq!(claude.hooks_outside.len(), 5, "{:?}", claude.hooks_outside);

    let report_json = serde_json::to_string(&pass.report).unwrap();
    for leak in ["hunter2secret", "mysecret123", "supersecret", "secret99"] {
        assert!(
            !report_json.contains(leak),
            "leaked {leak} in {report_json}"
        );
    }

    let blocked_count = claude
        .hooks_outside
        .iter()
        .filter(|h| h.command.starts_with("my-tool "))
        .inspect(|h| {
            assert!(h.blocked.is_some(), "must be blocked: {h:?}");
            assert!(h.command.contains("••••"), "must be redacted: {h:?}");
        })
        .count();
    assert_eq!(blocked_count, 4);

    let docker = claude
        .hooks_outside
        .iter()
        .find(|h| h.command.starts_with("docker "))
        .unwrap();
    assert_eq!(docker.command, "docker run -p 8080:8080 nginx");
    assert!(
        docker.blocked.is_none(),
        "docker -p is not a secret: {docker:?}"
    );

    // 2. Auto hook_return never stages any of the 4 flag-style secret hooks into outbox/;
    //    only the safe docker hook is queued, and held messages never echo secrets.
    let returned = hook_return::queue_new(&w.paths, &w.config, &w.state, 100);
    assert_eq!(returned.queued.len(), 1, "{:?}", returned.queued);
    assert_eq!(returned.held.len(), 4, "{:?}", returned.held);
    for msg in &returned.held {
        for leak in ["hunter2secret", "mysecret123", "supersecret", "secret99"] {
            assert!(!msg.contains(leak), "leaked {leak} in held: {msg}");
        }
    }

    let queued = outbox::list(&w.paths.outbox);
    assert_eq!(queued.len(), 1);
    let queued_json = serde_json::to_string(&queued).unwrap();
    for leak in ["hunter2secret", "mysecret123", "supersecret", "secret99"] {
        assert!(
            !queued_json.contains(leak),
            "leaked {leak} in outbox: {queued_json}"
        );
    }

    // 3. `mxtp hooks propose --all` submits only the safe hook and skips all 4 secret hooks.
    let mut submitted = Vec::new();
    let mut cli_out = Vec::new();
    let code = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["--all", "--json"],
        |p| {
            submitted.push(p.clone());
            Ok(Status {
                key: p.key.clone(),
                kind: p.kind,
                name: p.name.clone(),
                state: ProposalState::Waiting,
                at: 100,
                note: String::new(),
            })
        },
        &mut cli_out,
    )
    .unwrap();
    assert_eq!(code, std::process::ExitCode::SUCCESS);
    assert_eq!(submitted.len(), 1);
    let cli_val: serde_json::Value = serde_json::from_str(&cli_out.join("\n")).unwrap();
    assert_eq!(cli_val["proposed"].as_array().unwrap().len(), 1);
    assert_eq!(cli_val["skipped"].as_array().unwrap().len(), 4);
    for leak in ["hunter2secret", "mysecret123", "supersecret", "secret99"] {
        assert!(!cli_out.join("\n").contains(leak));
    }
}

#[test]
fn cli_propose_reports_clean_reason_for_tool_owned_hooks() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);

    claude_settings(
        &w,
        r#"{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"herdr notify"}]}]}"#,
    );

    let mut list_out = Vec::new();
    let code = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["--json"],
        |_| panic!("list must not submit"),
        &mut list_out,
    )
    .unwrap();
    assert_eq!(code, std::process::ExitCode::SUCCESS);
    let listed: serde_json::Value = serde_json::from_str(&list_out.join("\n")).unwrap();
    let hook = &listed["hooks"][0];
    assert_eq!(hook["importable"], false);
    assert_eq!(
        hook["blocked"],
        "Added by Herdr, so it can't be brought in."
    );
    assert!(!list_out.join("\n").contains("Reload the page"));

    let mut all_out = Vec::new();
    let code = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["--all", "--json"],
        |_| panic!("tool-owned hook must not submit"),
        &mut all_out,
    )
    .unwrap();
    assert_eq!(code, std::process::ExitCode::SUCCESS);
    let all_val: serde_json::Value = serde_json::from_str(&all_out.join("\n")).unwrap();
    assert_eq!(
        all_val["skipped"][0]["reason"],
        "Added by Herdr, so it can't be brought in."
    );

    // Explicit --allow-tool opts in to proposing tool-owned hooks cleanly.
    let mut submitted = Vec::new();
    let mut allow_out = Vec::new();
    let code = hook_return::run_cli_with(
        &w.paths,
        &w.config,
        &["--all", "--allow-tool", "--json"],
        |p| {
            submitted.push(p.clone());
            Ok(Status {
                key: p.key.clone(),
                kind: p.kind,
                name: p.name.clone(),
                state: ProposalState::Waiting,
                at: 100,
                note: String::new(),
            })
        },
        &mut allow_out,
    )
    .unwrap();
    assert_eq!(code, std::process::ExitCode::SUCCESS);
    assert_eq!(submitted.len(), 1);
    let allow_val: serde_json::Value = serde_json::from_str(&allow_out.join("\n")).unwrap();
    assert_eq!(allow_val["proposed"].as_array().unwrap().len(), 1);
    assert_eq!(allow_val["skipped"].as_array().unwrap().len(), 0);
}
