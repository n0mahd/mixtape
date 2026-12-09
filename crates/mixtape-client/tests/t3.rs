//! End-to-end integration tests for zero-fork T3 Code sync:
//! - Built-in Mixtape Light & Mixtape Dark themes (`~/.t3/userdata/themes/`)
//! - Optional store-backed `t3/themes/*.json` (including overriding built-ins) and
//!   `t3/keybindings.json` (never touching local keybindings when absent)
//! - T3 Code `mcpServers` in `~/.t3/userdata/settings.json` (`{ enabled, transport }`,
//!   zero foreign keys, preserving unrelated settings, fingerprint-based ownership)
//! - Machines without `~/.t3` receive zero `.t3` files/folders.

mod common;

use std::fs;
use std::os::unix::fs::PermissionsExt as _;

use common::{Key, World, exists, link, snapshot, write};
use mixtape_client::builtin_t3;
use mixtape_client::plan::T3_RECORD;
use mixtape_core::kernel::HarnessKind;
use serde_json::Value;

const CUSTOM_THEME: &str = r##"{
  "name": "Custom Studio",
  "appearance": "dark",
  "canvas": "#101014",
  "accent": "#3EC6E0",
  "colors": {
    "text": "#EDEAE4"
  }
}
"##;

const OVERRIDE_DARK: &str = r##"{
  "name": "Mixtape Dark (Owner)",
  "appearance": "dark",
  "canvas": "#09090B",
  "accent": "#FFB800",
  "colors": {
    "text": "#FFF4DC"
  }
}
"##;

const KEYBINDINGS: &str = r#"[
  {
    "key": "mod+shift+p",
    "command": "commandPalette.open"
  }
]
"#;

#[test]
fn machine_without_t3_gets_zero_t3_files() {
    let key = Key::new(1, "Laptop");
    let mcp = concat!(
        "version = 1\n",
        "[servers.notes]\n",
        "kind = \"local\"\n",
        "command = \"notes-mcp\"\n",
    );
    let mut w = World::with(
        &key,
        &[
            ("mcp.toml", mcp),
            ("t3/themes/custom.json", CUSTOM_THEME),
            ("t3/keybindings.json", KEYBINDINGS),
        ],
    );
    let h = w.home().to_path_buf();
    assert!(!exists(&h.join(".t3")));

    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(!exists(&h.join(".t3")), "must not create ~/.t3");
    assert!(
        !exists(&w.paths.builtin_t3_themes),
        "must not write builtin-t3-themes when ~/.t3 is absent"
    );
    assert!(
        !exists(&h.join(T3_RECORD)),
        "must not write t3-mcp.json when ~/.t3 is absent"
    );
}

fn assert_clean(problems: &[String]) {
    let other: Vec<&String> = problems
        .iter()
        .filter(|p| !p.contains("skill alpha is in both"))
        .collect();
    assert!(other.is_empty(), "{other:?}");
}

#[test]
fn t3_builtin_themes_custom_themes_overrides_and_malformed_handling() {
    let key = Key::new(2, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".t3")).unwrap();

    // First pass installs both built-in themes and is idle on second pass.
    let pass = w.apply(1, &key);
    assert_clean(&pass.problems);
    let themes_dir = h.join(".t3/userdata/themes");
    assert_eq!(
        link(&themes_dir.join("mixtape-light.json")),
        builtin_t3::file(&w.paths.builtin_t3_themes, builtin_t3::LIGHT_SLUG)
    );
    assert_eq!(
        link(&themes_dir.join("mixtape-dark.json")),
        builtin_t3::file(&w.paths.builtin_t3_themes, builtin_t3::DARK_SLUG)
    );
    assert_eq!(
        fs::read_to_string(themes_dir.join("mixtape-light.json")).unwrap(),
        builtin_t3::LIGHT_JSON
    );
    assert_eq!(
        fs::read_to_string(themes_dir.join("mixtape-dark.json")).unwrap(),
        builtin_t3::DARK_JSON
    );
    assert_eq!(
        fs::metadata(builtin_t3::file(
            &w.paths.builtin_t3_themes,
            builtin_t3::DARK_SLUG
        ))
        .unwrap()
        .permissions()
        .mode()
            & 0o777,
        0o444
    );

    let before = snapshot(&h);
    let idle = w.apply(1, &key);
    assert!(idle.lines.is_empty(), "{:?}", idle.lines);
    assert_eq!(snapshot(&h), before, "an idle pass writes nothing");

    // User's own hand-made theme stays untouched.
    write(&themes_dir.join("my-local.json"), CUSTOM_THEME);

    // Knowledge adds custom theme, overrides mixtape-dark, and includes a malformed theme.
    w.change_knowledge(&[
        ("t3/themes/custom.json", Some(CUSTOM_THEME)),
        ("t3/themes/mixtape-dark.json", Some(OVERRIDE_DARK)),
        ("t3/themes/broken.json", Some("{not valid json")),
        ("t3/themes/Bad_Name.json", Some(CUSTOM_THEME)),
    ]);
    let pass2 = w.apply(2, &key);
    assert_eq!(
        link(&themes_dir.join("custom.json")),
        w.copy("knowledge/t3/themes/custom.json")
    );
    assert_eq!(
        link(&themes_dir.join("mixtape-dark.json")),
        w.copy("knowledge/t3/themes/mixtape-dark.json"),
        "owner's knowledge override wins over built-in"
    );
    assert_eq!(
        link(&themes_dir.join("mixtape-light.json")),
        builtin_t3::file(&w.paths.builtin_t3_themes, builtin_t3::LIGHT_SLUG),
        "non-overridden built-in stays linked"
    );
    assert!(!exists(&themes_dir.join("broken.json")));
    assert!(!exists(&themes_dir.join("Bad_Name.json")));
    assert!(
        themes_dir.join("my-local.json").is_file()
            && !fs::symlink_metadata(themes_dir.join("my-local.json"))
                .unwrap()
                .file_type()
                .is_symlink(),
        "user's own theme file is untouched"
    );
    assert!(
        pass2
            .problems
            .iter()
            .any(|p| p.contains("T3 Code theme broken.json skipped")),
        "{:?}",
        pass2.problems
    );
    assert!(
        pass2
            .problems
            .iter()
            .any(|p| p.contains("T3 Code theme Bad_Name.json skipped")),
        "{:?}",
        pass2.problems
    );

    // Removing the custom theme from Knowledge cleanly removes only its managed symlink.
    w.change_knowledge(&[
        ("t3/themes/custom.json", None),
        ("t3/themes/broken.json", None),
        ("t3/themes/Bad_Name.json", None),
    ]);
    let pass3 = w.apply(3, &key);
    assert_clean(&pass3.problems);
    assert!(!exists(&themes_dir.join("custom.json")));
    assert!(themes_dir.join("my-local.json").is_file());
}

#[test]
fn t3_optional_keybindings_respects_local_files_and_validates_store_json() {
    let key = Key::new(3, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let local_kb = h.join(".t3/userdata/keybindings.json");
    let local_content = r#"[{"key":"mod+b","command":"sidebar.toggle"}]"#;
    write(&local_kb, local_content);

    // Absent from Knowledge: local keybindings.json is NEVER touched.
    let pass = w.apply(1, &key);
    assert_clean(&pass.problems);
    assert_eq!(fs::read_to_string(&local_kb).unwrap(), local_content);
    assert!(
        !fs::symlink_metadata(&local_kb)
            .unwrap()
            .file_type()
            .is_symlink()
    );

    // Malformed t3/keybindings.json reports a problem and leaves local file untouched.
    w.change_knowledge(&[("t3/keybindings.json", Some("{\"not\": \"an array\"}"))]);
    let pass2 = w.apply(2, &key);
    assert!(
        pass2
            .problems
            .iter()
            .any(|p| p.contains("T3 Code keybindings.json skipped")),
        "{:?}",
        pass2.problems
    );
    assert_eq!(fs::read_to_string(&local_kb).unwrap(), local_content);

    // Valid t3/keybindings.json does NOT silently clobber a divergent local file.
    w.change_knowledge(&[("t3/keybindings.json", Some(KEYBINDINGS))]);
    let pass3 = w.apply(3, &key);
    assert!(
        pass3
            .problems
            .iter()
            .any(|p| p.contains(".t3/userdata/keybindings.json") && p.contains("left it alone")),
        "{:?}",
        pass3.problems
    );
    assert_eq!(fs::read_to_string(&local_kb).unwrap(), local_content);

    // Once removed locally, Mixtape links t3/keybindings.json cleanly.
    fs::remove_file(&local_kb).unwrap();
    let pass4 = w.apply(4, &key);
    assert_clean(&pass4.problems);
    assert_eq!(link(&local_kb), w.copy("knowledge/t3/keybindings.json"));

    // Removing t3/keybindings.json from Knowledge cleans up Mixtape's symlink.
    w.change_knowledge(&[("t3/keybindings.json", None)]);
    let pass5 = w.apply(5, &key);
    assert_clean(&pass5.problems);
    assert!(!exists(&local_kb));
}

const EXISTING_T3_SETTINGS: &str = r#"{
  "defaultTheme": "mixtape-dark",
  "favorites": ["/home/u/Projects/app"],
  "linkedEnvironmentsEnabled": true,
  "providerInstances": [
    { "id": "claude-default", "provider": "claudeAgent", "token": "local-only" }
  ],
  "mcpServers": {
    "hand-made": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "custom-mcp",
        "args": [],
        "env": []
      }
    }
  }
}
"#;

const UNIFIED_MCP_TOML: &str = concat!(
    "version = 1\n",
    "gateway_mode = \"unified\"\n",
    "[servers.notes]\n",
    "kind = \"local\"\n",
    "command = \"notes-mcp\"\n",
    "args = [\"--root\", \"~/notes\"]\n",
    "env = { Z_VAR = \"2\", A_VAR = \"1\" }\n",
    "[servers.linear]\n",
    "kind = \"remote\"\n",
    "url = \"https://mcp.example.invalid/linear\"\n",
    "key = \"linear\"\n",
);

#[test]
fn t3_mcp_sync_preserves_settings_adds_zero_foreign_keys_and_handles_unified_proxy() {
    let key = Key::new(4, "Laptop");
    let mut w = World::with(&key, &[("mcp.toml", UNIFIED_MCP_TOML)]);
    let h = w.home().to_path_buf();

    // Install fake ~/.local/bin/mxtp and gateway token files so unified proxy entries render.
    let mxtp_bin = h.join(".local/bin/mxtp");
    write(&mxtp_bin, "#!/bin/sh\n");
    fs::set_permissions(&mxtp_bin, fs::Permissions::from_mode(0o755)).unwrap();
    let dummy_token = format!("atg_{}", "0".repeat(64));
    mixtape_client::gateway::store(&h, &dummy_token).unwrap();

    let settings = h.join(".t3/userdata/settings.json");
    write(&settings, EXISTING_T3_SETTINGS);

    let pass = w.apply(1, &key);
    assert_clean(&pass.problems);

    let raw = fs::read_to_string(&settings).unwrap();
    let v: Value = serde_json::from_str(&raw).unwrap();
    assert!(v.get("mixtape:mcpServers").is_none(), "{raw}");
    assert_eq!(v["defaultTheme"], "mixtape-dark");
    assert_eq!(v["favorites"], serde_json::json!(["/home/u/Projects/app"]));
    assert_eq!(v["linkedEnvironmentsEnabled"], true);
    assert_eq!(v["providerInstances"][0]["token"], "local-only");
    assert_eq!(
        v["mcpServers"]["hand-made"]["transport"]["command"],
        "custom-mcp"
    );
    assert_eq!(
        v["mcpServers"]["mixtape"]["transport"],
        serde_json::json!({
            "type": "stdio",
            "command": mxtp_bin.to_string_lossy(),
            "args": ["mcp-proxy", "mixtape"],
            "env": []
        })
    );
    assert_eq!(
        v["mcpServers"]["mixtape-gateway"]["transport"]["args"],
        serde_json::json!(["mcp-proxy", "all"])
    );
    assert_eq!(
        v["mcpServers"]["notes"]["transport"],
        serde_json::json!({
            "type": "stdio",
            "command": "notes-mcp",
            "args": ["--root", format!("{}/notes", h.display())],
            "env": [
                { "key": "A_VAR", "value": "1" },
                { "key": "Z_VAR", "value": "2" }
            ]
        })
    );
    assert!(h.join(T3_RECORD).is_file());
    let t3_report = pass
        .report
        .harnesses
        .iter()
        .find(|r| r.kind == HarnessKind::T3)
        .expect("T3 report row");
    assert!(t3_report.present);
    assert_eq!(
        t3_report.mcp_servers,
        vec!["mixtape", "mixtape-gateway", "notes"]
    );
    assert_eq!(t3_report.mcp_from_mixtape, 3);

    // Outside scan skips Mixtape-managed entries and detects only `hand-made`.
    let t3_outside: Vec<String> = mixtape_fs::mcp::scan_outside(&h)
        .into_iter()
        .filter(|o| o.kind == HarnessKind::T3)
        .map(|o| o.found.name)
        .collect();
    assert_eq!(t3_outside, vec!["hand-made"]);

    // Second pass is completely idle.
    let before = snapshot(&h);
    let idle = w.apply(1, &key);
    assert!(idle.lines.is_empty(), "{:?}", idle.lines);
    assert_eq!(snapshot(&h), before);

    // Removing `notes` from mcp.toml removes only `notes` from settings.json.
    let without_notes = concat!(
        "version = 1\n",
        "gateway_mode = \"unified\"\n",
        "[servers.linear]\n",
        "kind = \"remote\"\n",
        "url = \"https://mcp.example.invalid/linear\"\n",
        "key = \"linear\"\n",
    );
    w.change_knowledge(&[("mcp.toml", Some(without_notes))]);
    let pass2 = w.apply(2, &key);
    assert_clean(&pass2.problems);
    let v2: Value = serde_json::from_str(&fs::read_to_string(&settings).unwrap()).unwrap();
    assert!(v2["mcpServers"].get("notes").is_none());
    assert!(v2["mcpServers"].get("hand-made").is_some());
    assert!(v2["mcpServers"].get("mixtape").is_some());
    assert!(v2["mcpServers"].get("mixtape-gateway").is_some());
}
