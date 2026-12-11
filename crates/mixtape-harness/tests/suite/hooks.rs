//! Golden, idempotence and removal tests for the hook formats.
//!
//! Fixtures live in `tests/fixtures/<harness>/`. Run with `BLESS=1` to rewrite the
//! `*.after.*` files from the current output, then review the diff.

use mixtape_core::catalog::HookEvent;
use mixtape_core::kernel::Slug;
use mixtape_harness::hooks::{
    ManagedHook, antigravity_hooks, claude_settings, codex_hooks, copilot_hooks, gemini_settings,
    replaced_antigravity_handlers, replaced_gemini_handlers, replaced_handlers,
};
use mixtape_harness::{Change, FormatError};
use serde_json::Value;

use super::common::{assert_golden, read, text as gemini_text, written};

type Format = fn(Option<&[u8]>, &[ManagedHook]) -> Result<Change, FormatError>;

fn hook(name: &str, event: HookEvent, matcher: Option<&str>, timeout: Option<u32>) -> ManagedHook {
    ManagedHook {
        name: Slug::new(name).unwrap(),
        event,
        matcher: matcher.map(str::to_owned),
        script: format!("/opt/mixtape/store/hooks/{name}/run.sh"),
        timeout,
        replaces: None,
    }
}

fn desired() -> Vec<ManagedHook> {
    vec![
        hook(
            "format-on-save",
            HookEvent::PostToolUse,
            Some("Edit|Write"),
            Some(30),
        ),
        hook("guard", HookEvent::PreToolUse, Some("Bash"), Some(20)),
        hook("session-note", HookEvent::SessionStart, None, None),
        hook("prompt-log", HookEvent::UserPrompt, None, Some(5)),
    ]
}

/// Applies `format` and checks the output against the golden file.
fn golden(format: Format, before: &str, after: &str, desired: &[ManagedHook]) -> Vec<u8> {
    let out = written(format(Some(&read(before)), desired).unwrap());
    assert_golden(after, &out);
    out
}

fn json(bytes: &[u8]) -> Value {
    serde_json::from_slice(bytes).unwrap()
}

fn commands(v: &Value) -> Vec<String> {
    let mut out = Vec::new();
    collect(v, &mut out);
    out
}

fn collect(v: &Value, out: &mut Vec<String>) {
    match v {
        Value::Object(m) => {
            for (k, v) in m {
                if k == "command" {
                    out.push(v.as_str().unwrap().to_owned());
                } else {
                    collect(v, out);
                }
            }
        }
        Value::Array(a) => a.iter().for_each(|v| collect(v, out)),
        _ => {}
    }
}

const CLAUDE_USER_COMMANDS: [&str; 4] = [
    "bash ~/.claude/hooks/block-force-push.sh",
    "python3 ~/.claude/hooks/no-worktrees.py",
    "npx prettier --write \"$CLAUDE_FILE_PATHS\"",
    "echo 'remember the style guide'",
];

const GOLDEN_CASES: &[(&str, Format, &str, &str)] = &[
    (
        "claude",
        claude_settings,
        "claude/settings.before.json",
        "claude/settings.after.json",
    ),
    (
        "codex",
        codex_hooks,
        "codex/hooks.before.json",
        "codex/hooks.after.json",
    ),
    (
        "antigravity",
        antigravity_hooks,
        "antigravity/hooks.before.json",
        "antigravity/hooks.after.json",
    ),
    (
        "gemini",
        gemini_settings,
        "gemini/settings.before.json",
        "gemini/settings.after.json",
    ),
    (
        "copilot",
        copilot_hooks,
        "copilot/mixtape.before.json",
        "copilot/mixtape.after.json",
    ),
];

#[test]
fn golden_outputs_match_and_are_idempotent() {
    let want = desired();
    for &(name, format, before, after) in GOLDEN_CASES {
        let out = golden(format, before, after, &want);
        assert_eq!(
            format(Some(&out), &want).unwrap(),
            Change::Unchanged,
            "case {name}: idempotence"
        );
    }
}

#[test]
fn missing_file_is_created_then_removed() {
    let want = desired();
    for (name, format) in [
        ("claude", claude_settings as Format),
        ("gemini", gemini_settings),
        ("copilot", copilot_hooks),
    ] {
        assert_eq!(format(None, &[]).unwrap(), Change::Unchanged, "case {name}");
        let created = written(format(None, &want).unwrap());
        assert_eq!(
            format(Some(&created), &want).unwrap(),
            Change::Unchanged,
            "case {name}: idempotent"
        );
        if name == "gemini" {
            let text = gemini_text(&created);
            assert!(text.starts_with("{\n  \"hooks\": {"), "{text}");
        } else if name == "copilot" {
            assert_eq!(json(&created)["version"], 1);
        }
        assert_eq!(
            format(Some(&created), &[]).unwrap(),
            Change::Remove,
            "case {name}: remove"
        );
    }
}

#[test]
fn formats_refuse_files_they_cannot_read() {
    let want = desired();
    for (name, bytes, is_json_err) in [
        ("claude_truncated", b"{ \"hooks\": ".as_slice(), true),
        ("claude_array_hooks", b"{ \"hooks\": [] }", false),
        ("claude_array_root", b"[]", false),
    ] {
        let err = claude_settings(Some(bytes), &want).unwrap_err();
        if is_json_err {
            assert!(
                matches!(err, FormatError::InvalidJson(_)),
                "case {name}: {err}"
            );
        } else {
            assert!(
                matches!(err, FormatError::UnexpectedShape { .. }),
                "case {name}: {err}"
            );
        }
    }
    for bad in [
        "{\"hooks\": []}",
        "{\"hooks\": {\"BeforeTool\": {}}}",
        "{ nope",
    ] {
        assert!(
            gemini_settings(Some(bad.as_bytes()), &want).is_err(),
            "case gemini {bad}"
        );
    }
}

#[test]
fn claude_keeps_everything_that_isnt_mixtape() {
    let before = json(&read("claude/settings.before.json"));
    let after = json(&read("claude/settings.after.json"));
    for key in [
        "$schema",
        "model",
        "permissions",
        "env",
        "statusLine",
        "theme",
    ] {
        assert_eq!(before[key], after[key], "{key}");
    }
    let keys: Vec<_> = after.as_object().unwrap().keys().collect();
    let before_keys: Vec<_> = before.as_object().unwrap().keys().collect();
    assert_eq!(keys, before_keys, "key order");
    let cmds = commands(&after);
    for user in CLAUDE_USER_COMMANDS {
        assert!(cmds.iter().any(|c| c == user), "{user}");
    }
    assert!(!cmds.iter().any(|c| c.contains("mixtape:stray")));
    assert!(!cmds.iter().any(|c| c.contains("mixtape:old-reminder")));
    assert!(
        after["hooks"].get("Stop").is_none(),
        "emptied event dropped"
    );
}

#[test]
fn claude_removes_a_dropped_hook_and_keeps_user_hooks() {
    let after = read("claude/settings.after.json");
    let fewer: Vec<_> = desired()
        .into_iter()
        .filter(|h| h.name.as_str() != "format-on-save")
        .collect();
    let out = json(&written(claude_settings(Some(&after), &fewer).unwrap()));
    let cmds = commands(&out);
    assert!(!cmds.iter().any(|c| c.contains("mixtape:format-on-save")));
    assert!(cmds.iter().any(|c| c.contains("mixtape:guard")));
    for user in CLAUDE_USER_COMMANDS {
        assert!(cmds.iter().any(|c| c == user), "{user}");
    }
}

#[test]
fn claude_removing_every_mixtape_hook_leaves_only_the_users() {
    let after = read("claude/settings.after.json");
    let out = json(&written(claude_settings(Some(&after), &[]).unwrap()));
    let mut cmds = commands(&out);
    cmds.retain(|c| !c.starts_with('~'));
    cmds.sort();
    let mut user = CLAUDE_USER_COMMANDS.map(str::to_owned).to_vec();
    user.sort();
    assert_eq!(cmds, user);
}

#[test]
fn claude_file_with_only_mixtape_hooks_is_removed() {
    let only = read("claude/settings.only-mixtape.json");
    assert_eq!(claude_settings(Some(&only), &[]).unwrap(), Change::Remove);
}

#[test]
fn claude_moves_a_hook_whose_event_changed() {
    let after = read("claude/settings.after.json");
    let mut moved = desired();
    moved[1].event = HookEvent::PostToolUse;
    let out = json(&written(claude_settings(Some(&after), &moved).unwrap()));
    let pre = commands(&out["hooks"]["PreToolUse"]);
    let post = commands(&out["hooks"]["PostToolUse"]);
    assert!(!pre.iter().any(|c| c.contains("mixtape:guard")));
    assert!(post.iter().any(|c| c.contains("mixtape:guard")));
}

#[test]
fn claude_keeps_a_users_empty_hooks_object() {
    let file = b"{\n  \"hooks\": {}\n}\n";
    assert_eq!(claude_settings(Some(file), &[]).unwrap(), Change::Unchanged);
}

#[test]
fn codex_keeps_user_hooks_and_drops_stale_mixtape_hooks() {
    let cmds = commands(&json(&read("codex/hooks.after.json")));
    assert!(cmds.contains(&"python3 ~/.codex/hooks/pre_tool_use_policy.py".to_owned()));
    assert!(!cmds.iter().any(|c| c.contains("mixtape:old-reminder")));
}

#[test]
fn antigravity_keeps_user_hooks_in_place_and_skips_user_prompt() {
    let v = json(&read("antigravity/hooks.after.json"));
    let keys: Vec<_> = v.as_object().unwrap().keys().map(String::as_str).collect();
    assert_eq!(
        keys,
        [
            "lint-checker",
            "mixtape:format-on-save",
            "safety-gate",
            "mixtape:guard",
            "mixtape:session-note",
        ],
        "user hooks stay in place, updated ones keep their slot, user-prompt is skipped"
    );
    assert_eq!(v["safety-gate"]["enabled"], Value::Bool(false));
}

#[test]
fn antigravity_removes_only_mixtape_hooks() {
    let out = read("antigravity/hooks.after.json");
    let v = json(&written(antigravity_hooks(Some(&out), &[]).unwrap()));
    let keys: Vec<_> = v.as_object().unwrap().keys().map(String::as_str).collect();
    assert_eq!(keys, ["lint-checker", "safety-gate"]);
}

/// A hook brought into Mixtape from a hand-made entry.
fn imported(command: &str) -> ManagedHook {
    ManagedHook {
        replaces: Some(command.to_owned()),
        ..hook(
            "no-worktrees",
            HookEvent::PreToolUse,
            Some("Bash"),
            Some(10),
        )
    }
}

#[test]
fn an_imported_hook_replaces_only_its_identical_hand_made_entry() {
    let before = br#"{
  "model": "x",
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [
        {"type": "command", "command": "python3 ~/.claude/hooks/no-worktrees.py", "timeout": 10},
        {"type": "command", "command": "bash ~/.claude/hooks/other.sh"}
      ]},
      {"matcher": "Edit", "hooks": [
        {"type": "command", "command": "python3 ~/.claude/hooks/no-worktrees.py", "timeout": 10}
      ]},
      {"matcher": "Bash", "hooks": [
        {"type": "command", "command": "python3 ~/.claude/hooks/no-worktrees.py", "timeout": 30}
      ]}
    ]
  }
}"#;
    let hook = imported("python3 ~/.claude/hooks/no-worktrees.py");
    assert_eq!(
        replaced_handlers(Some(before), std::slice::from_ref(&hook)),
        ["no-worktrees"],
        "named before the file is written"
    );
    for format in [claude_settings as Format, codex_hooks] {
        let out = written(format(Some(before), std::slice::from_ref(&hook)).unwrap());
        let v = json(&out);
        let groups = v["hooks"]["PreToolUse"].as_array().unwrap();
        // The identical handler goes; its group keeps the owner's other handler.
        assert_eq!(
            commands(&groups[0]),
            ["bash ~/.claude/hooks/other.sh"],
            "{groups:?}"
        );
        // Another matcher or another timeout isn't the same entry, so it stays.
        assert_eq!(groups[1]["matcher"], "Edit");
        assert_eq!(groups[2]["hooks"][0]["timeout"], 30);
        assert!(commands(&groups[3])[0].ends_with("# mixtape:no-worktrees"));
        assert_eq!(groups.len(), 4);
        assert_eq!(v["model"], "x");
        assert_eq!(
            format(Some(&out), std::slice::from_ref(&hook)).unwrap(),
            Change::Unchanged
        );
        assert_eq!(
            replaced_handlers(Some(&out), std::slice::from_ref(&hook)),
            Vec::<String>::new(),
            "nothing left to remove"
        );
    }
    let plain = ManagedHook {
        replaces: None,
        ..hook.clone()
    };
    assert_eq!(
        replaced_handlers(Some(before), &[plain]),
        Vec::<String>::new()
    );
}

#[test]
fn a_group_emptied_by_an_imported_hook_goes() {
    let before = br#"{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"python3 ~/.claude/hooks/no-worktrees.py","timeout":10}]}]}}"#;
    let brought = imported("python3 ~/.claude/hooks/no-worktrees.py");
    let out = json(&written(claude_settings(Some(before), &[brought]).unwrap()));
    let groups = out["hooks"]["PreToolUse"].as_array().unwrap();
    assert_eq!(groups.len(), 1);
    assert!(commands(&groups[0])[0].ends_with("# mixtape:no-worktrees"));
    // Without `replaces` the hand-made entry stays beside Mixtape's.
    let plain = hook(
        "no-worktrees",
        HookEvent::PreToolUse,
        Some("Bash"),
        Some(10),
    );
    let out = json(&written(claude_settings(Some(before), &[plain]).unwrap()));
    assert_eq!(out["hooks"]["PreToolUse"].as_array().unwrap().len(), 2);
}

// ---------------------------------------------------------------- Gemini CLI

#[test]
fn gemini_settings_keeps_the_owners_comments_and_hooks() {
    let out = read("gemini/settings.after.json");
    let text = gemini_text(&out);
    // The owner's comments and hook stay where they were; the stale Mixtape hook goes.
    assert!(text.contains("// Set up by hand. Gemini CLI keeps these comments when it saves."));
    assert!(text.contains("\"command\": \"$HOME/bin/no-force-push.sh\", // mine"));
    assert!(!text.contains("old-guard"));
    // Gemini's names, tool names and milliseconds.
    assert!(
        text.contains("\"matcher\": \"replace|write_file\""),
        "{text}"
    );
    assert!(text.contains("\"timeout\": 30000"));
    assert!(text.contains("\"BeforeAgent\""));
    // No trailing comma anywhere: Gemini refuses one.
    let strict = mixtape_harness::jsonc::to_value(text).unwrap();
    assert!(strict.get("hooks").is_some());
    assert!(!text.contains(",\n}") && !text.contains(",\n  }") && !text.contains(",\n    ]"));
}

#[test]
fn gemini_removing_restores_the_owners_hooks() {
    let after = read("gemini/settings.after.json");
    let gone = written(gemini_settings(Some(&after), &[]).unwrap());
    let text = gemini_text(&gone);
    assert!(
        text.contains("no-force-push") && !text.contains("mixtape:"),
        "{text}"
    );
    // The owner's own empty list stays; only what Mixtape emptied goes.
    assert!(text.contains("\"AfterAgent\": []"), "{text}");
    assert!(text.contains("// mine"));
}

#[test]
fn gemini_reads_its_own_rewrite_as_unchanged() {
    // Gemini saves the file again in its own layout (`comment-json`, two spaces): the same
    // values in other bytes are still Mixtape's hooks, not new ones.
    let after = read("gemini/settings.after.json");
    let value = mixtape_harness::jsonc::to_value(gemini_text(&after)).unwrap();
    let rewritten = serde_json::to_vec_pretty(&value).unwrap();
    assert_eq!(
        gemini_settings(Some(&rewritten), &desired()).unwrap(),
        Change::Unchanged
    );
}

#[test]
fn gemini_takes_its_handler_out_of_an_owners_group() {
    let text = r#"{
  "hooks": {
    "BeforeTool": [
      {
        "hooks": [
          {"type": "command", "command": "mine.sh"},
          {"type": "command", "command": "/x/run.sh # mixtape:guard"}
        ]
      }
    ]
  }
}
"#;
    let out = written(gemini_settings(Some(text.as_bytes()), &[]).unwrap());
    let out = gemini_text(&out);
    assert!(
        out.contains("mine.sh") && !out.contains("mixtape:"),
        "{out}"
    );
    assert!(mixtape_harness::jsonc::to_value(out).is_ok());
}

#[test]
fn gemini_keeps_hooks_disabled_list() {
    let before = br#"{
  // Owner disabled one hook by name.
  "hooks": {
    "disabled": ["catch-all-debug"]
  }
}
"#;
    let added = written(gemini_settings(Some(before), &desired()).unwrap());
    let added_text = gemini_text(&added);
    assert!(
        added_text.contains("\"disabled\": [\"catch-all-debug\"]"),
        "{added_text}"
    );
    assert!(added_text.contains("# mixtape:guard"), "{added_text}");
    let back = written(gemini_settings(Some(&added), &[]).unwrap());
    assert_eq!(gemini_text(&back), gemini_text(before));
}

// ---------------------------------------------------------------- Copilot CLI

#[test]
fn copilot_hooks_keep_owner_entry_and_drop_only_mixtape() {
    let v = json(&read("copilot/mixtape.after.json"));
    assert_eq!(v["version"], 1);
    // Claude Code's event names and tool names, timeout in seconds.
    assert_eq!(v["hooks"]["PreToolUse"][0]["matcher"], "Bash");
    assert_eq!(v["hooks"]["PreToolUse"][0]["timeoutSec"], 20);
    // Someone's own entry in the file stays.
    assert_eq!(v["hooks"]["sessionStart"][0]["bash"], "echo added by hand");
    assert!(!commands(&v).iter().any(|c| c.contains("old-guard")));

    let kept = written(copilot_hooks(Some(&read("copilot/mixtape.after.json")), &[]).unwrap());
    let v = json(&kept);
    assert_eq!(v["hooks"]["sessionStart"][0]["bash"], "echo added by hand");
    assert!(v["hooks"].get("PreToolUse").is_none());
}

// ---------------------------------------------------------------- Antigravity & Gemini replaces

#[test]
fn antigravity_replaces_golden_is_exact_and_idempotent() {
    let before = read("antigravity/hooks.replaces.before.json");
    let want = vec![
        ManagedHook {
            replaces: Some("python3 ~/.gemini/hooks/guard.py".into()),
            ..hook("guard", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("bash ~/.gemini/hooks/fmt.sh".into()),
            ..hook("fmt", HookEvent::PostToolUse, None, Some(15))
        },
        ManagedHook {
            replaces: Some("./scripts/lint.sh".into()),
            ..hook(
                "lint",
                HookEvent::PostToolUse,
                Some("run_command"),
                Some(10),
            )
        },
    ];
    assert_eq!(
        replaced_antigravity_handlers(Some(&before), &want),
        ["guard", "fmt", "lint"],
        "every replaced hook named before writing"
    );
    let out = golden(
        antigravity_hooks,
        "antigravity/hooks.replaces.before.json",
        "antigravity/hooks.replaces.after.json",
        &want,
    );
    assert_eq!(
        antigravity_hooks(Some(&out), &want).unwrap(),
        Change::Unchanged,
        "idempotent"
    );
    assert_eq!(
        replaced_antigravity_handlers(Some(&out), &want),
        Vec::<String>::new(),
        "nothing left to replace"
    );
}

#[test]
fn antigravity_replaces_skips_unsupported_user_prompt_event() {
    let before = br#"{
  "pre_user_prompt": [
    {
      "command": "python3 ~/.gemini/hooks/prompt.py"
    }
  ]
}
"#;
    let prompt_hook = ManagedHook {
        replaces: Some("python3 ~/.gemini/hooks/prompt.py".into()),
        ..hook("prompt-log", HookEvent::UserPrompt, None, None)
    };
    assert_eq!(
        replaced_antigravity_handlers(Some(before), std::slice::from_ref(&prompt_hook)),
        Vec::<String>::new()
    );
    assert_eq!(
        antigravity_hooks(Some(before), &[prompt_hook]).unwrap(),
        Change::Unchanged
    );
}

#[test]
fn gemini_replaces_golden_keeps_comments_and_is_idempotent() {
    let before = read("gemini/settings.replaces.before.json");
    let want = vec![ManagedHook {
        replaces: Some("$HOME/bin/no-force-push.sh".into()),
        ..hook(
            "no-force-push",
            HookEvent::PreToolUse,
            Some("run_shell_command"),
            Some(5),
        )
    }];
    assert_eq!(
        replaced_gemini_handlers(Some(&before), &want),
        ["no-force-push"],
        "named before writing"
    );
    let out = golden(
        gemini_settings,
        "gemini/settings.replaces.before.json",
        "gemini/settings.replaces.after.json",
        &want,
    );
    let text = gemini_text(&out);
    assert!(text.contains("// Set up by hand. Gemini CLI keeps these comments when it saves."));
    assert!(text.contains("// stays"));
    assert!(mixtape_harness::jsonc::to_value(text).is_ok());
    assert!(!text.contains(",\n}") && !text.contains(",\n  }") && !text.contains(",\n    ]"));
    assert_eq!(
        gemini_settings(Some(&out), &want).unwrap(),
        Change::Unchanged,
        "idempotent"
    );
    assert_eq!(
        replaced_gemini_handlers(Some(&out), &want),
        Vec::<String>::new(),
        "nothing left to replace"
    );
}

#[test]
fn gemini_replaces_matches_claude_tool_name_translated_to_gemini() {
    let before = read("gemini/settings.replaces.before.json");
    let want = vec![ManagedHook {
        replaces: Some("$HOME/bin/no-force-push.sh".into()),
        ..hook(
            "no-force-push",
            HookEvent::PreToolUse,
            Some("Bash"),
            Some(5),
        )
    }];
    assert_eq!(
        replaced_gemini_handlers(Some(&before), &want),
        ["no-force-push"]
    );
    let out = written(gemini_settings(Some(&before), &want).unwrap());
    assert_eq!(out, read("gemini/settings.replaces.after.json"));
}

#[test]
fn gemini_replaces_matches_raw_claude_tool_matchers() {
    let before = br#"{
  "hooks": {
    "BeforeTool": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "$HOME/bin/guard-bash.sh", "timeout": 5000}]
      }
    ],
    "AfterTool": [
      {
        "matcher": "Write",
        "hooks": [{"type": "command", "command": "$HOME/bin/fmt-write.sh", "timeout": 10000}]
      }
    ]
  }
}
"#;
    let want = vec![
        ManagedHook {
            replaces: Some("$HOME/bin/guard-bash.sh".into()),
            ..hook("guard-bash", HookEvent::PreToolUse, Some("Bash"), Some(5))
        },
        ManagedHook {
            replaces: Some("$HOME/bin/fmt-write.sh".into()),
            ..hook("fmt-write", HookEvent::PostToolUse, Some("Write"), Some(10))
        },
    ];
    assert_eq!(
        replaced_gemini_handlers(Some(before), &want),
        ["guard-bash", "fmt-write"]
    );
    let out = written(gemini_settings(Some(before), &want).unwrap());
    let text = gemini_text(&out);
    assert!(!text.contains("$HOME/bin/guard-bash.sh"), "{text}");
    assert!(!text.contains("$HOME/bin/fmt-write.sh"), "{text}");
    assert!(
        text.contains("\"matcher\": \"run_shell_command\""),
        "{text}"
    );
    assert!(text.contains("\"matcher\": \"write_file\""), "{text}");
    assert!(text.contains("# mixtape:guard-bash"), "{text}");
    assert!(text.contains("# mixtape:fmt-write"), "{text}");
    assert_eq!(
        gemini_settings(Some(&out), &want).unwrap(),
        Change::Unchanged
    );
    assert_eq!(
        replaced_gemini_handlers(Some(&out), &want),
        Vec::<String>::new()
    );
}

#[test]
fn gemini_replaces_timeout_edge_cases() {
    let before = format!(
        r#"{{
  "hooks": {{
    "BeforeTool": [
      {{
        "matcher": "run_shell_command",
        "hooks": [
          {{"type": "command", "command": "cmd-zero", "timeout": 0}},
          {{"type": "command", "command": "cmd-subsec", "timeout": 500}},
          {{"type": "command", "command": "cmd-neg", "timeout": -5000}},
          {{"type": "command", "command": "cmd-float", "timeout": 5000.0}},
          {{"type": "command", "command": "cmd-str", "timeout": "5000"}},
          {{"type": "command", "command": "cmd-null", "timeout": null}},
          {{"type": "command", "command": "cmd-max", "timeout": {}}}
        ]
      }}
    ]
  }}
}}
"#,
        u64::MAX
    );

    let mk = |name, cmd, timeout| ManagedHook {
        replaces: Some(str::to_owned(cmd)),
        ..hook(name, HookEvent::PreToolUse, Some("Bash"), timeout)
    };

    // 0 and u64::MAX normalize to None; 500ms rounds up to 1s.
    let valid = vec![
        mk("zero", "cmd-zero", None),
        mk("subsec", "cmd-subsec", Some(1)),
        mk("max", "cmd-max", None),
    ];
    assert_eq!(
        replaced_gemini_handlers(Some(before.as_bytes()), &valid),
        ["zero", "subsec", "max"]
    );

    // 500ms must not match None or 2s.
    let wrong_subsec = vec![
        mk("subsec-none", "cmd-subsec", None),
        mk("subsec-two", "cmd-subsec", Some(2)),
    ];
    assert_eq!(
        replaced_gemini_handlers(Some(before.as_bytes()), &wrong_subsec),
        Vec::<String>::new()
    );

    // Present non-u64 timeouts (-5000, 5000.0, "5000", null) must never match None or Some(5).
    let non_u64 = vec![
        mk("neg-none", "cmd-neg", None),
        mk("float-none", "cmd-float", None),
        mk("float-five", "cmd-float", Some(5)),
        mk("str-none", "cmd-str", None),
        mk("str-five", "cmd-str", Some(5)),
        mk("null-none", "cmd-null", None),
    ];
    assert_eq!(
        replaced_gemini_handlers(Some(before.as_bytes()), &non_u64),
        Vec::<String>::new()
    );

    // Rendering with valid + non-u64 replaces removes only zero, subsec, and max, leaving the
    // non-u64 hand-made entries untouched.
    let mut all = valid;
    all.extend(non_u64);
    let out = written(gemini_settings(Some(before.as_bytes()), &all).unwrap());
    let text = gemini_text(&out);
    for removed in ["cmd-zero", "cmd-subsec", "cmd-max"] {
        assert!(
            !text.contains(removed),
            "{removed} should be removed: {text}"
        );
    }
    for kept in ["cmd-neg", "cmd-float", "cmd-str", "cmd-null"] {
        assert!(text.contains(kept), "{kept} should stay untouched: {text}");
    }
    assert_eq!(
        gemini_settings(Some(&out), &all).unwrap(),
        Change::Unchanged
    );
}

#[test]
fn antigravity_replaces_timeout_edge_cases() {
    let over_u32 = u64::from(u32::MAX) + 1;
    let before = format!(
        r#"{{
  "pre_run_command": [
    {{"command": "ag-zero", "timeout": 0}},
    {{"command": "ag-over", "timeout": {over_u32}}},
    {{"command": "ag-max", "timeoutSec": {}}},
    {{"command": "ag-neg", "timeout": -10}},
    {{"command": "ag-float", "timeout": 10.0}},
    {{"command": "ag-str", "timeout": "10"}},
    {{"command": "ag-null", "timeout": null}},
    {{"command": "ag-sec-neg", "timeoutSec": -5}},
    {{"command": "ag-sec-str", "timeoutSec": "5"}}
  ]
}}
"#,
        u64::MAX
    );

    let want = vec![
        ManagedHook {
            replaces: Some("ag-zero".into()),
            ..hook("ag-zero", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-over".into()),
            ..hook("ag-over", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-max".into()),
            ..hook("ag-max", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-neg".into()),
            ..hook("ag-neg", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-float".into()),
            ..hook("ag-float", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-str".into()),
            ..hook("ag-str", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-null".into()),
            ..hook("ag-null", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-sec-neg".into()),
            ..hook("ag-sec-neg", HookEvent::PreToolUse, None, None)
        },
        ManagedHook {
            replaces: Some("ag-sec-str".into()),
            ..hook("ag-sec-str", HookEvent::PreToolUse, None, None)
        },
    ];

    assert_eq!(
        replaced_antigravity_handlers(Some(before.as_bytes()), &want),
        ["ag-zero", "ag-over", "ag-max"]
    );
    let out = written(antigravity_hooks(Some(before.as_bytes()), &want).unwrap());
    let v = json(&out);
    let remaining: Vec<&str> = v["pre_run_command"]
        .as_array()
        .unwrap()
        .iter()
        .filter_map(|e| e.get("command").and_then(Value::as_str))
        .collect();
    assert_eq!(
        remaining,
        [
            "ag-neg",
            "ag-float",
            "ag-str",
            "ag-null",
            "ag-sec-neg",
            "ag-sec-str"
        ]
    );
    assert_eq!(
        antigravity_hooks(Some(&out), &want).unwrap(),
        Change::Unchanged
    );
}

#[test]
fn antigravity_nested_hooks_replaces_and_malformed_shapes() {
    // Nested `{"hooks": {"pre_run_command": [...]}}` with sibling event and malformed entries.
    let before = br#"{
  "hooks": {
    "pre_run_command": [
      42,
      "not-an-object",
      null,
      {"type": 123, "command": "python3 ~/guard.py"},
      {"type": true, "command": "python3 ~/guard.py"},
      {"command": "python3 ~/guard.py"}
    ],
    "post_write_code": [
      {"command": "echo keep-post"}
    ]
  }
}
"#;
    let guard = ManagedHook {
        replaces: Some("python3 ~/guard.py".into()),
        ..hook("guard", HookEvent::PreToolUse, None, None)
    };
    assert_eq!(
        replaced_antigravity_handlers(Some(before), std::slice::from_ref(&guard)),
        ["guard"]
    );
    let out = written(antigravity_hooks(Some(before), std::slice::from_ref(&guard)).unwrap());
    let v = json(&out);
    // Only the valid entry was replaced; malformed non-object / non-string-type items stay.
    let pre = v["hooks"]["pre_run_command"].as_array().unwrap();
    assert_eq!(pre.len(), 5, "{pre:?}");
    assert_eq!(pre[0], 42);
    assert_eq!(pre[1], "not-an-object");
    assert_eq!(pre[2], Value::Null);
    assert_eq!(pre[3]["type"], 123);
    assert_eq!(pre[4]["type"], true);
    assert_eq!(
        v["hooks"]["post_write_code"][0]["command"],
        "echo keep-post"
    );
    assert!(v.get("mixtape:guard").is_some());
    assert_eq!(
        antigravity_hooks(Some(&out), std::slice::from_ref(&guard)).unwrap(),
        Change::Unchanged
    );

    // When `{"hooks": {"pre_run_command": [...]}}` holds only the replaced entry, the empty
    // event array and wrapper `hooks` object are both dropped cleanly.
    let nested_only = br#"{"hooks":{"pre_run_command":[{"command":"python3 ~/guard.py"}]}}"#;
    let out_only =
        written(antigravity_hooks(Some(nested_only), std::slice::from_ref(&guard)).unwrap());
    let v_only = json(&out_only);
    assert!(v_only.get("hooks").is_none(), "{v_only:?}");
    assert!(v_only.get("mixtape:guard").is_some());

    // Array root is rejected by antigravity_hooks and yields empty replaced_antigravity_handlers.
    assert!(matches!(
        antigravity_hooks(Some(b"[]"), std::slice::from_ref(&guard)),
        Err(FormatError::UnexpectedShape { .. })
    ));
    assert_eq!(
        replaced_antigravity_handlers(Some(b"[]"), &[guard]),
        Vec::<String>::new()
    );
}
