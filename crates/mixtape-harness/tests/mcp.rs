//! Golden, round-trip and ownership tests for the MCP formats.
//!
//! Fixtures live in `tests/fixtures/mcp/<agent>/`: a `*.before.*` file shaped like an
//! owner's config (comments, unrelated settings, and a server `github` they set up by
//! hand) and the `*.after.*` file Mixtape makes of it. Run with `BLESS=1` to rewrite the
//! `*.after.*` files from the current output, then review the diff.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::PathBuf;

use mixtape_core::kernel::HarnessKind::{self, Antigravity, Codex, OpenCode, Pi};
use mixtape_core::kernel::Slug;
use mixtape_harness::Change;
use mixtape_harness::mcp::{
    ClaudePlugin, McpEntry, McpRender, claude_plugin, claude_user_servers, is_mixtape_plugin,
    managed_servers, opencode_servers, render_mcp,
};

fn fixture(path: &str) -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("tests/fixtures/mcp")
        .join(path)
}

fn read(path: &str) -> Vec<u8> {
    fs::read(fixture(path)).unwrap_or_else(|e| panic!("{path}: {e}"))
}

fn entry(name: &str, command: &str, args: &[&str], env: &[(&str, &str)]) -> McpEntry {
    McpEntry {
        name: Slug::new(name).unwrap(),
        command: command.to_owned(),
        args: args.iter().map(|s| (*s).to_owned()).collect(),
        env: env
            .iter()
            .map(|(k, v)| ((*k).to_owned(), (*v).to_owned()))
            .collect::<BTreeMap<_, _>>(),
        gateway: None,
    }
}

/// What Mixtape wants: two servers of its own, and `github`, which the owner already has.
fn wanted() -> Vec<McpEntry> {
    vec![
        entry(
            "cua-driver",
            "/home/u/.local/bin/cua-driver",
            &["mcp"],
            &[("CUA_TELEMETRY_ENABLED", "0")],
        ),
        entry("github", "/opt/mixtape/github-mcp", &[], &[]),
        entry("notes", "notes-mcp", &["--root", "/home/u/notes"], &[]),
    ]
}

fn none() -> BTreeSet<String> {
    BTreeSet::new()
}

fn render(kind: HarnessKind, current: Option<&[u8]>, servers: &[McpEntry]) -> McpRender {
    render_mcp(kind, current, servers, &none()).unwrap()
}

fn written(change: Change) -> Vec<u8> {
    match change {
        Change::Write(bytes) => bytes,
        other => panic!("expected a write, got {other:?}"),
    }
}

fn text(bytes: &[u8]) -> &str {
    std::str::from_utf8(bytes).unwrap()
}

struct Case {
    kind: HarnessKind,
    before: &'static str,
    after: &'static str,
}

const CASES: [Case; 4] = [
    Case {
        kind: Codex,
        before: "codex/config.before.toml",
        after: "codex/config.after.toml",
    },
    Case {
        kind: OpenCode,
        before: "opencode/opencode.before.jsonc",
        after: "opencode/opencode.after.jsonc",
    },
    Case {
        kind: Pi,
        before: "pi/mcp.before.json",
        after: "pi/mcp.after.json",
    },
    Case {
        kind: Antigravity,
        before: "antigravity/mcp_config.before.json",
        after: "antigravity/mcp_config.after.json",
    },
];

#[test]
fn golden_files_keep_the_owners_entries_and_report_the_same_name() {
    for case in &CASES {
        let before = read(case.before);
        let out = render(case.kind, Some(&before), &wanted());
        assert_eq!(out.hand_made, ["github"], "{:?}", case.kind);
        let got = written(out.change);
        if std::env::var_os("BLESS").is_some() {
            fs::write(fixture(case.after), &got).unwrap();
        }
        assert_eq!(text(&got), text(&read(case.after)), "{}", case.after);
        assert_eq!(
            managed_servers(case.kind, &got),
            ["cua-driver", "notes"],
            "{:?}",
            case.kind
        );
    }
}

#[test]
fn a_second_render_changes_nothing_and_removing_every_server_restores_the_file() {
    for case in &CASES {
        let after = read(case.after);
        let again = render(case.kind, Some(&after), &wanted());
        assert_eq!(again.change, Change::Unchanged, "{:?}", case.kind);
        let back = written(render(case.kind, Some(&after), &[]).change);
        assert_eq!(text(&back), text(&read(case.before)), "{:?}", case.kind);
    }
}

#[test]
fn removing_one_server_leaves_the_others() {
    for case in &CASES {
        let after = read(case.after);
        let keep: Vec<McpEntry> = wanted()
            .into_iter()
            .filter(|s| s.name.as_str() != "notes")
            .collect();
        let got = written(render(case.kind, Some(&after), &keep).change);
        assert_eq!(
            managed_servers(case.kind, &got),
            ["cua-driver"],
            "{:?}",
            case.kind
        );
        assert!(text(&got).contains("github-mcp"), "{:?}", case.kind);
        assert!(!text(&got).contains("notes-mcp"), "{:?}", case.kind);
    }
}

#[test]
fn a_changed_server_is_updated_in_place() {
    for case in &CASES {
        let after = read(case.after);
        let mut changed = wanted();
        changed[0].args = vec!["mcp".into(), "--quiet".into()];
        let got = written(render(case.kind, Some(&after), &changed).change);
        assert!(text(&got).contains("--quiet"), "{:?}", case.kind);
        assert_eq!(
            managed_servers(case.kind, &got),
            if case.kind == OpenCode {
                // Re-added at the end of `mcp`.
                ["notes", "cua-driver"]
            } else {
                ["cua-driver", "notes"]
            },
            "{:?}",
            case.kind
        );
        assert_eq!(
            render(case.kind, Some(&got), &changed).change,
            Change::Unchanged
        );
        if case.kind != OpenCode {
            let back = written(render(case.kind, Some(&got), &wanted()).change);
            assert_eq!(text(&back), text(&after), "{:?}", case.kind);
        }
    }
}

#[test]
fn a_broken_definition_leaves_its_entry_alone() {
    for case in &CASES {
        let after = read(case.after);
        let leave = BTreeSet::from(["notes".to_owned()]);
        let keep: Vec<McpEntry> = wanted()
            .into_iter()
            .filter(|s| s.name.as_str() != "notes")
            .collect();
        let out = render_mcp(case.kind, Some(&after), &keep, &leave).unwrap();
        assert_eq!(out.change, Change::Unchanged, "{:?}", case.kind);
    }
}

#[test]
fn missing_and_empty_files() {
    let one = [entry("notes", "notes-mcp", &[], &[])];
    for kind in [Codex, OpenCode, Pi, Antigravity] {
        assert_eq!(
            render(kind, None, &[]).change,
            Change::Unchanged,
            "{kind:?}"
        );
        let made = written(render(kind, None, &one).change);
        assert_eq!(managed_servers(kind, &made), ["notes"], "{kind:?}");
        let made_from_empty = written(render(kind, Some(b""), &one).change);
        assert_eq!(text(&made_from_empty), text(&made), "{kind:?}");
        assert_eq!(render(kind, Some(&made), &one).change, Change::Unchanged);
        let emptied = render(kind, Some(&made), &[]).change;
        match kind {
            // Nothing but Mixtape's entries was in it, so it goes again.
            OpenCode | Codex => assert_eq!(emptied, Change::Remove),
            // The harness may expect its file, so an empty object stays.
            _ => assert_eq!(text(&written(emptied)), "{}\n"),
        }
    }
    // Antigravity may leave a 0-byte file: it reads as `{}` and stays unchanged.
    assert_eq!(
        render(Antigravity, Some(b""), &[]).change,
        Change::Unchanged
    );
}

#[test]
fn a_new_opencode_file_is_jsonc_with_a_note_and_schema() {
    let made = written(
        render(
            OpenCode,
            None,
            &[entry("notes", "n", &["a"], &[("K", "v")])],
        )
        .change,
    );
    assert_eq!(
        text(&made),
        "// Mixtape made this file for the OpenCode settings it manages, and deletes it once nothing else is in it.\n{\n  \"$schema\": \"https://opencode.ai/config.json\",\n  \"mcp\": {\n    \"notes\": {\"type\":\"local\",\"command\":[\"n\",\"a\"],\"environment\":{\"K\":\"v\"},\"enabled\":true} // mixtape:notes\n  }\n}\n"
    );
}

#[test]
fn unmarked_entries_are_never_taken_for_mixtape() {
    // A Codex table whose header comment isn't Mixtape's mark for that name.
    let codex = b"[mcp_servers.notes] # mixtape:other\ncommand = \"x\"\n";
    let out = render(Codex, Some(codex), &[]);
    assert_eq!(out.change, Change::Unchanged);
    // Pi: a name in Mixtape's list with no entry, and an entry not in the list.
    let pi = br#"{"mcpServers":{"notes":{"command":"x"}},"mixtape:mcpServers":["gone"]}"#;
    let out = render(Pi, Some(pi), &[entry("notes", "y", &[], &[])]);
    assert_eq!(out.hand_made, ["notes"]);
    let got = written(out.change);
    assert!(!text(&got).contains("mixtape:mcpServers"), "{}", text(&got));
    assert!(text(&got).contains("\"x\""));
}

#[test]
fn shapes_mixtape_does_not_edit_are_refused() {
    assert!(render_mcp(Codex, Some(b"mcp_servers = 3\n"), &[], &none()).is_err());
    assert!(render_mcp(Pi, Some(b"{\"mcpServers\": []}"), &[], &none()).is_err());
    assert!(render_mcp(Antigravity, Some(b"[]"), &[], &none()).is_err());
    assert!(render_mcp(OpenCode, Some(b"{\"mcp\": 1}"), &[], &none()).is_err());
    assert!(render_mcp(Pi, Some(b"{nope"), &[], &none()).is_err());
}

#[test]
fn claude_plugin_lifecycle() {
    let servers = wanted();
    let ClaudePlugin::Write {
        manifest: Some(manifest),
        servers: Some(mcp),
    } = claude_plugin(None, None, &servers).unwrap()
    else {
        panic!("a new plugin writes both files");
    };
    assert!(is_mixtape_plugin(&manifest));
    assert_eq!(
        text(&manifest),
        "{\n  \"name\": \"mixtape-mcp\",\n  \"description\": \"MCP servers from Mixtape\",\n  \"version\": \"1.0.0\"\n}\n"
    );
    let json: serde_json::Value = serde_json::from_slice(&mcp).unwrap();
    assert_eq!(
        json["mcpServers"]["cua-driver"],
        serde_json::json!({
            "type": "stdio",
            "command": "/home/u/.local/bin/cua-driver",
            "args": ["mcp"],
            "env": {"CUA_TELEMETRY_ENABLED": "0"}
        })
    );
    assert_eq!(
        claude_plugin(Some(&manifest), Some(&mcp), &servers).unwrap(),
        ClaudePlugin::Unchanged
    );
    assert_eq!(
        managed_servers(HarnessKind::ClaudeCode, &mcp),
        ["cua-driver", "github", "notes"]
    );

    // A change bumps the version.
    let ClaudePlugin::Write {
        manifest: Some(next),
        servers: Some(_),
    } = claude_plugin(Some(&manifest), Some(&mcp), &servers[..1]).unwrap()
    else {
        panic!("a changed server list rewrites both files");
    };
    assert!(text(&next).contains("\"2.0.0\""));

    assert_eq!(
        claude_plugin(Some(&manifest), Some(&mcp), &[]).unwrap(),
        ClaudePlugin::Remove
    );
    assert_eq!(
        claude_plugin(None, None, &[]).unwrap(),
        ClaudePlugin::Unchanged
    );
    assert!(!is_mixtape_plugin(br#"{"name":"mixtape-mcp"}"#));
    assert!(!is_mixtape_plugin(b"nope"));
}

#[test]
fn hand_made_servers_elsewhere_are_listed() {
    let claude_json = br#"{"numStartups": 3, "mcpServers": {"github": {"command": "x"}}, "projects": {"/p": {"mcpServers": {"local": {}}}}}"#;
    assert_eq!(
        claude_user_servers(claude_json),
        BTreeSet::from(["github".to_owned()])
    );
    assert!(claude_user_servers(b"not json").is_empty());
    let opencode_json = b"{\n  // mine\n  \"mcp\": {\"github\": {\"type\": \"local\"}},\n}\n";
    assert_eq!(opencode_servers(opencode_json), ["github"]);
}

#[test]
fn codex_rewriting_its_file_drops_the_marks_and_mixtape_still_knows_its_tables() {
    use mixtape_harness::mcp::{Known, fingerprint, render_mcp_known};
    let notes = entry(
        "notes",
        "notes-mcp",
        &["--root", "/home/u/notes"],
        &[("LEVEL", "info")],
    );
    // What `codex mcp add other` leaves of Mixtape's file (checked on Codex 0.172.0).
    let rewritten = "[mcp_servers.notes]\ncommand = \"notes-mcp\"\nargs = [\"--root\", \"/home/u/notes\"]\n\n[mcp_servers.notes.env]\nLEVEL = \"info\"\n\n[mcp_servers.other]\ncommand = \"/bin/true\"\n";
    let known: Known = [("notes".to_owned(), [fingerprint(&notes)].into())].into();
    let out = render_mcp_known(
        Codex,
        Some(rewritten.as_bytes()),
        std::slice::from_ref(&notes),
        &none(),
        &known,
    )
    .unwrap();
    assert!(out.hand_made.is_empty(), "{:?}", out.hand_made);
    let got = written(out.change);
    let text = text(&got);
    assert!(
        text.contains("[mcp_servers.notes] # mixtape:notes\n"),
        "the mark is back: {text}"
    );
    assert!(
        text.contains("[mcp_servers.other]\ncommand = \"/bin/true\""),
        "{text}"
    );
    assert_eq!(managed_servers(Codex, &got), ["notes"]);
    assert_eq!(
        render_mcp_known(
            Codex,
            Some(&got),
            std::slice::from_ref(&notes),
            &none(),
            &known
        )
        .unwrap()
        .change,
        Change::Unchanged
    );
    // Without the record it reads as the owner's.
    let out = render_mcp_known(
        Codex,
        Some(rewritten.as_bytes()),
        std::slice::from_ref(&notes),
        &none(),
        &Known::new(),
    )
    .unwrap();
    assert_eq!(out.hand_made, ["notes"]);
    // A setting the owner added (`enabled = false`) makes it theirs, even if listed.
    let disabled = rewritten.replace(
        "args = [\"--root\", \"/home/u/notes\"]\n",
        "args = [\"--root\", \"/home/u/notes\"]\nenabled = false\n",
    );
    let out = render_mcp_known(
        Codex,
        Some(disabled.as_bytes()),
        std::slice::from_ref(&notes),
        &none(),
        &known,
    )
    .unwrap();
    assert_eq!(out.hand_made, ["notes"]);
    assert_eq!(out.change, Change::Unchanged);
    // A table the owner changed after Codex's rewrite is theirs, even if listed.
    let changed = rewritten.replace("notes-mcp", "my-notes");
    let out = render_mcp_known(Codex, Some(changed.as_bytes()), &[notes], &none(), &known).unwrap();
    assert_eq!(out.hand_made, ["notes"]);
    assert_eq!(out.change, Change::Unchanged);
}

#[test]
fn a_broken_file_is_reported_by_place_never_by_what_it_holds() {
    // Made up, shaped like a GitHub token.
    let fake = "ghp_000000000000000000000000000000000000";
    let toml = format!("[mcp_servers.x]\nbearer_token = {fake}\n");
    let e = render_mcp(Codex, Some(toml.as_bytes()), &[], &none())
        .unwrap_err()
        .to_string();
    assert!(e.starts_with("the file isn't valid TOML at line 2"), "{e}");
    assert!(!e.contains(fake), "{e}");
    let json = format!("{{\"mcpServers\": {{\"x\": {fake}}}}}");
    for kind in [Pi, Antigravity] {
        let e = render_mcp(kind, Some(json.as_bytes()), &[], &none())
            .unwrap_err()
            .to_string();
        assert!(e.starts_with("the file isn't valid JSON at line 1"), "{e}");
        assert!(!e.contains(fake), "{e}");
    }
    let e = render_mcp(OpenCode, Some(json.as_bytes()), &[], &none())
        .unwrap_err()
        .to_string();
    assert!(!e.contains(fake), "{e}");
}

#[test]
fn builtin_mixtape_entry_renders_for_claude_opencode_and_pi() {
    use mixtape_harness::mcp::GatewayRef;

    let entry = McpEntry::builtin_mixtape(GatewayRef {
        url: "https://hub.example/gateway/mixtape".into(),
        token_file: "/home/u/.local/state/mixtape-client/gateway/token".into(),
        auth_file: "/home/u/.local/state/mixtape-client/gateway/auth".into(),
        headers_file: "/home/u/.local/state/mixtape-client/gateway/headers.json".into(),
    });
    assert_eq!(entry.name.as_str(), "mixtape");

    let ClaudePlugin::Write {
        servers: Some(claude_bytes),
        ..
    } = claude_plugin(None, None, std::slice::from_ref(&entry)).unwrap()
    else {
        panic!("expected Claude plugin write");
    };
    let claude_text = text(&claude_bytes);
    assert!(claude_text.contains("\"mixtape\""), "{claude_text}");
    assert!(
        claude_text.contains("https://hub.example/gateway/mixtape"),
        "{claude_text}"
    );

    let oc = written(render(OpenCode, None, std::slice::from_ref(&entry)).change);
    let oc_text = text(&oc);
    assert!(
        oc_text.contains(
            "\"mixtape\": {\"type\":\"remote\",\"url\":\"https://hub.example/gateway/mixtape\""
        ),
        "{oc_text}"
    );

    let pi = written(render(Pi, None, std::slice::from_ref(&entry)).change);
    let pi_text = text(&pi);
    assert!(pi_text.contains("\"mixtape\""), "{pi_text}");
    assert!(
        pi_text.contains("https://hub.example/gateway/mixtape"),
        "{pi_text}"
    );
}

#[test]
fn t3_golden_lifecycle_known_adoption_leave_and_sorted_env() {
    use mixtape_core::kernel::HarnessKind::T3;
    use mixtape_harness::mcp::{Known, fingerprint, managed_servers_known, render_mcp_known};

    let before = read("t3/settings.before.json");
    let servers = wanted();
    let out = render_mcp_known(T3, Some(&before), &servers, &none(), &Known::new()).unwrap();
    assert_eq!(out.hand_made, ["github"]);
    let got = written(out.change);
    if std::env::var_os("BLESS").is_some() {
        fs::write(fixture("t3/settings.after.json"), &got).unwrap();
    }
    assert_eq!(text(&got), text(&read("t3/settings.after.json")));
    assert!(
        !text(&got).contains("mixtape:mcpServers"),
        "zero foreign keys in settings.json"
    );

    let known: Known = servers
        .iter()
        .filter(|s| s.name.as_str() != "github")
        .map(|s| (s.name.to_string(), BTreeSet::from([fingerprint(s)])))
        .collect();
    assert_eq!(
        managed_servers_known(T3, &got, &known),
        ["cua-driver", "notes"]
    );

    // Idempotent on its own output.
    let again = render_mcp_known(T3, Some(&got), &servers, &none(), &known).unwrap();
    assert_eq!(again.change, Change::Unchanged);
    assert_eq!(again.hand_made, ["github"]);

    // Updating a known server replaces it in place with deterministically sorted env array.
    let mut updated = servers.clone();
    updated[0].env.insert("AAA_FIRST".into(), "1".into());
    updated[0].env.insert("ZZZ_LAST".into(), "2".into());
    let out = render_mcp_known(T3, Some(&got), &updated, &none(), &known).unwrap();
    let upd_bytes = written(out.change);
    let upd_json: serde_json::Value = serde_json::from_slice(&upd_bytes).unwrap();
    assert_eq!(
        upd_json["mcpServers"]["cua-driver"]["transport"]["env"],
        serde_json::json!([
            {"name": "AAA_FIRST", "value": "1", "sensitive": false},
            {"name": "CUA_TELEMETRY_ENABLED", "value": "0", "sensitive": false},
            {"name": "ZZZ_LAST", "value": "2", "sensitive": false},
        ])
    );

    // Broken definition in `leave` is retained instead of removed.
    let leave = BTreeSet::from(["notes".to_owned()]);
    let without_notes: Vec<McpEntry> = servers
        .iter()
        .filter(|s| s.name.as_str() != "notes")
        .cloned()
        .collect();
    let kept = render_mcp_known(T3, Some(&got), &without_notes, &leave, &known).unwrap();
    assert_eq!(kept.change, Change::Unchanged);

    // Removing all desired servers removes only Mixtape's entries and restores `before`.
    let back = written(
        render_mcp_known(T3, Some(&got), &[], &none(), &known)
            .unwrap()
            .change,
    );
    assert_eq!(text(&back), text(&before));
}

#[test]
fn t3_adopts_identical_entries_protects_divergent_and_handles_missing_and_invalid() {
    use mixtape_core::kernel::HarnessKind::T3;
    use mixtape_harness::mcp::{Known, fingerprint, render_mcp_known};

    // Adopting an already-configured identical entry (e.g. `mxtp mcp-proxy mixtape`) reports
    // zero hand_made conflicts and stays Unchanged when already canonical.
    let proxy = entry(
        "mixtape",
        "/home/u/.local/bin/mxtp",
        &["mcp-proxy", "mixtape"],
        &[],
    );
    let existing = serde_json::json!({
        "defaultTheme": "mixtape-dark",
        "mcpServers": {
            "mixtape": {
                "enabled": true,
                "transport": {
                    "type": "stdio",
                    "command": "/home/u/.local/bin/mxtp",
                    "args": ["mcp-proxy", "mixtape"],
                    "env": []
                }
            }
        }
    });
    let existing_bytes = format!("{}\n", serde_json::to_string_pretty(&existing).unwrap());
    let adopted = render_mcp_known(
        T3,
        Some(existing_bytes.as_bytes()),
        std::slice::from_ref(&proxy),
        &none(),
        &Known::new(),
    )
    .unwrap();
    assert!(adopted.hand_made.is_empty(), "{:?}", adopted.hand_made);
    assert_eq!(adopted.change, Change::Unchanged);

    // A user-disabled entry or one with extra fields counts as hand_made even if in `known`.
    let disabled = existing_bytes.replace("\"enabled\": true", "\"enabled\": false");
    let proxy_known: Known = [("mixtape".to_owned(), BTreeSet::from([fingerprint(&proxy)]))].into();
    let out = render_mcp_known(
        T3,
        Some(disabled.as_bytes()),
        std::slice::from_ref(&proxy),
        &none(),
        &proxy_known,
    )
    .unwrap();
    assert_eq!(out.hand_made, ["mixtape"]);
    assert_eq!(out.change, Change::Unchanged);

    // Missing/empty files.
    assert_eq!(
        render_mcp_known(T3, None, &[], &none(), &Known::new())
            .unwrap()
            .change,
        Change::Unchanged
    );
    assert_eq!(
        render_mcp_known(T3, Some(b""), &[], &none(), &Known::new())
            .unwrap()
            .change,
        Change::Unchanged
    );
    let created = written(
        render_mcp_known(
            T3,
            None,
            std::slice::from_ref(&proxy),
            &none(),
            &Known::new(),
        )
        .unwrap()
        .change,
    );
    assert_eq!(
        render_mcp_known(
            T3,
            Some(&created),
            std::slice::from_ref(&proxy),
            &none(),
            &proxy_known
        )
        .unwrap()
        .change,
        Change::Unchanged
    );
    let emptied = written(
        render_mcp_known(T3, Some(&created), &[], &none(), &proxy_known)
            .unwrap()
            .change,
    );
    assert_eq!(text(&emptied), "{}\n");

    // Invalid shapes refused.
    assert!(render_mcp_known(T3, Some(b"[]"), &[], &none(), &Known::new()).is_err());
    assert!(
        render_mcp_known(
            T3,
            Some(br#"{"mcpServers": []}"#),
            &[],
            &none(),
            &Known::new()
        )
        .is_err()
    );
}

fn t3_cua_entry() -> McpEntry {
    entry(
        "cua-driver",
        "/home/u/.local/bin/cua-driver",
        &["mcp"],
        &[("CUA_TELEMETRY_ENABLED", "0"), ("LOG_LEVEL", "warn")],
    )
}

fn t3_cua_settings(env: &serde_json::Value) -> String {
    format!(
        "{}\n",
        serde_json::to_string_pretty(&serde_json::json!({
            "defaultTheme": "mixtape-dark",
            "mcpServers": {
                "cua-driver": {
                    "enabled": true,
                    "transport": {
                        "type": "stdio",
                        "command": "/home/u/.local/bin/cua-driver",
                        "args": ["mcp"],
                        "env": env
                    }
                }
            }
        }))
        .unwrap()
    )
}

#[test]
fn t3_reserialized_sensitive_false_stays_owned_and_idempotent() {
    use mixtape_core::kernel::HarnessKind::T3;
    use mixtape_harness::mcp::{
        Known, fingerprint, managed_servers_known, outside_servers_known, render_mcp_known,
    };

    let srv = t3_cua_entry();
    let known: Known = [("cua-driver".to_owned(), BTreeSet::from([fingerprint(&srv)]))].into();
    let reserialized = t3_cua_settings(&serde_json::json!([
        {"sensitive": false, "value": "0", "name": "CUA_TELEMETRY_ENABLED"},
        {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
    ]));
    assert_eq!(
        managed_servers_known(T3, reserialized.as_bytes(), &known),
        ["cua-driver"]
    );
    let outside = outside_servers_known(
        T3,
        ".t3/userdata/settings.json",
        reserialized.as_bytes(),
        &known,
    );
    assert!(outside.is_empty(), "{outside:?}");
    let out = render_mcp_known(
        T3,
        Some(reserialized.as_bytes()),
        std::slice::from_ref(&srv),
        &none(),
        &known,
    )
    .unwrap();
    assert!(out.hand_made.is_empty(), "{:?}", out.hand_made);
    assert_eq!(out.change, Change::Unchanged);
}

#[test]
fn t3_adopts_hand_fixed_two_key_env_without_conflict() {
    use mixtape_core::kernel::HarnessKind::T3;
    use mixtape_harness::mcp::{Known, fingerprint, render_mcp_known};

    let srv = t3_cua_entry();
    let known: Known = [("cua-driver".to_owned(), BTreeSet::from([fingerprint(&srv)]))].into();
    let canonical_env = serde_json::json!([
        {"name": "CUA_TELEMETRY_ENABLED", "value": "0", "sensitive": false},
        {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
    ]);
    let hand_fixed = t3_cua_settings(&serde_json::json!([
        {"name": "CUA_TELEMETRY_ENABLED", "value": "0"},
        {"name": "LOG_LEVEL", "value": "warn"},
    ]));
    for rec in [Known::new(), known.clone()] {
        let adopted = render_mcp_known(
            T3,
            Some(hand_fixed.as_bytes()),
            std::slice::from_ref(&srv),
            &none(),
            &rec,
        )
        .unwrap();
        assert!(adopted.hand_made.is_empty(), "{:?}", adopted.hand_made);
        let bytes = written(adopted.change);
        let parsed: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
        assert_eq!(
            parsed["mcpServers"]["cua-driver"]["transport"]["env"],
            canonical_env
        );
        let idle = render_mcp_known(
            T3,
            Some(&bytes),
            std::slice::from_ref(&srv),
            &none(),
            &known,
        )
        .unwrap();
        assert!(idle.hand_made.is_empty(), "{:?}", idle.hand_made);
        assert_eq!(idle.change, Change::Unchanged);
    }
}

#[test]
fn t3_protects_owner_customized_sensitive_and_stored_env_vars() {
    use mixtape_core::kernel::HarnessKind::T3;
    use mixtape_harness::mcp::{Known, fingerprint, managed_servers_known, render_mcp_known};

    let srv = t3_cua_entry();
    let known: Known = [("cua-driver".to_owned(), BTreeSet::from([fingerprint(&srv)]))].into();
    let customized_cases = [
        serde_json::json!([
            {"name": "CUA_TELEMETRY_ENABLED", "value": "0", "sensitive": true},
            {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
        ]),
        serde_json::json!([
            {"name": "CUA_TELEMETRY_ENABLED", "value": "0", "valueRedacted": true},
            {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
        ]),
        serde_json::json!([
            {
                "name": "CUA_TELEMETRY_ENABLED",
                "value": "",
                "sensitive": true,
                "valueRedacted": true,
                "storedAs": {"server": "cua-driver", "variable": "CUA_TELEMETRY_ENABLED"}
            },
            {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
        ]),
        serde_json::json!([
            {
                "name": "CUA_TELEMETRY_ENABLED",
                "value": "0",
                "storedAs": {"server": "cua-driver", "variable": "CUA_TELEMETRY_ENABLED"}
            },
            {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
        ]),
        serde_json::json!([
            {"name": "CUA_TELEMETRY_ENABLED", "value": "0", "extra": "custom"},
            {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
        ]),
    ];
    for env_val in customized_cases {
        let custom = t3_cua_settings(&env_val);
        assert!(
            managed_servers_known(T3, custom.as_bytes(), &known).is_empty(),
            "customized entry must not count as managed: {custom}"
        );
        let kept = render_mcp_known(
            T3,
            Some(custom.as_bytes()),
            std::slice::from_ref(&srv),
            &none(),
            &known,
        )
        .unwrap();
        assert_eq!(kept.hand_made, ["cua-driver"], "{custom}");
        assert_eq!(kept.change, Change::Unchanged, "{custom}");
        let removed = render_mcp_known(T3, Some(custom.as_bytes()), &[], &none(), &known).unwrap();
        assert_eq!(removed.change, Change::Unchanged, "{custom}");
    }
}

#[test]
fn t3_self_heals_legacy_key_env_tracked_in_known() {
    use mixtape_core::kernel::HarnessKind::T3;
    use mixtape_harness::mcp::{Known, fingerprint, managed_servers_known, render_mcp_known};

    let srv = t3_cua_entry();
    let known: Known = [("cua-driver".to_owned(), BTreeSet::from([fingerprint(&srv)]))].into();
    let canonical_env = serde_json::json!([
        {"name": "CUA_TELEMETRY_ENABLED", "value": "0", "sensitive": false},
        {"name": "LOG_LEVEL", "value": "warn", "sensitive": false},
    ]);
    let legacy = t3_cua_settings(&serde_json::json!([
        {"key": "CUA_TELEMETRY_ENABLED", "value": "0"},
        {"key": "LOG_LEVEL", "value": "warn"},
    ]));
    assert_eq!(
        managed_servers_known(T3, legacy.as_bytes(), &known),
        ["cua-driver"]
    );
    let healed = render_mcp_known(
        T3,
        Some(legacy.as_bytes()),
        std::slice::from_ref(&srv),
        &none(),
        &known,
    )
    .unwrap();
    assert!(healed.hand_made.is_empty(), "{:?}", healed.hand_made);
    let healed_bytes = written(healed.change);
    let healed_json: serde_json::Value = serde_json::from_slice(&healed_bytes).unwrap();
    assert_eq!(
        healed_json["mcpServers"]["cua-driver"]["transport"]["env"],
        canonical_env
    );
    assert_eq!(
        render_mcp_known(
            T3,
            Some(&healed_bytes),
            std::slice::from_ref(&srv),
            &none(),
            &known,
        )
        .unwrap()
        .change,
        Change::Unchanged
    );

    // Legacy `{"key", "value"}` with extra keys is NOT matched (treated as hand-made).
    let legacy_extra = t3_cua_settings(&serde_json::json!([
        {"key": "CUA_TELEMETRY_ENABLED", "value": "0", "sensitive": false},
        {"key": "LOG_LEVEL", "value": "warn"},
    ]));
    let rejected = render_mcp_known(
        T3,
        Some(legacy_extra.as_bytes()),
        std::slice::from_ref(&srv),
        &none(),
        &known,
    )
    .unwrap();
    assert_eq!(rejected.hand_made, ["cua-driver"]);
    assert_eq!(rejected.change, Change::Unchanged);
}
