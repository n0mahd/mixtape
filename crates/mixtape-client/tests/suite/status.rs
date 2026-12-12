use std::path::Path;

use mixtape_client::config::Paths;
use mixtape_client::status::collect;
use mixtape_client::themes::{ApplyOptions, ThemeApp, ThemeEnv, ThemeMode, apply_app};
use mixtape_core::status::{Led, Problem};

fn write(path: &Path, text: &str) {
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    std::fs::write(path, text).unwrap();
}

const CLIENT: &str = r#"
hub = "https://hub.example.ts.net:7443"
client_id = "c-1"
token = "SECRET-MACHINE-TOKEN-1234567890"
machine = "work-laptop"
project_roots = ["~/Projects"]
"#;

#[test]
fn unpaired_home_reports_not_paired_agents_and_writes_nothing() {
    let home = tempfile::tempdir().unwrap();
    std::fs::create_dir_all(home.path().join(".claude")).unwrap();
    std::fs::create_dir_all(home.path().join(".codex")).unwrap();
    std::fs::create_dir_all(home.path().join(".pi")).unwrap(); // `.pi/agent` required

    let status = collect(&Paths::new(home.path()));
    assert!(!status.paired);
    assert!(!status.board_remote_actions);
    assert_eq!(status.led, Led::NotPaired);
    assert_eq!(status.headline, "Not paired");
    assert_eq!(status.problems, Vec::<Problem>::new());
    assert!(
        status
            .mxtp_version
            .as_deref()
            .is_some_and(|v| v.starts_with("mxtp "))
    );
    assert_eq!(status.t3_overlay, None);
    let themes = status.app_themes.as_ref().expect("app_themes present");
    assert!(!themes.herdr_desktop.detected && !themes.t3.detected);
    let ids: Vec<&str> = status.agents.iter().map(|a| a.id.as_str()).collect();
    assert_eq!(ids, ["claude-code", "codex"]);
    assert!(!home.path().join(".config").exists() && !home.path().join(".local").exists());
}

#[test]
fn paired_home_reads_sync_cookies_filters_benign_skips_and_never_leaks_token() {
    let home = tempfile::tempdir().unwrap();
    let paths = Paths::new(home.path());
    write(
        &paths.config,
        &format!(
            "{CLIENT}board_remote_actions = true\n\n[cookies]\nsource = true\nsink = false\ncdp-port = 9333\nbrowsers = [\"chrome\"]\n"
        ),
    );
    write(
        &paths.state,
        r#"{"owner_keys":[],"last_applied":14,"last_digest":"ab","last_hub_ok_at":1764900000}"#,
    );
    write(
        &paths.last_update,
        r#"{"number":14,"at":1764900200,"summary":[],"lines":[],"problems":[
          "MCP server cua-driver isn't set up on this machine: a path it requires is missing",
          "skill apple-release skipped here: requires xcodebuild (not installed)"
        ]}"#,
    );

    let status = collect(&paths);
    assert!(status.paired);
    assert_eq!(status.led, Led::Synced);
    assert_eq!(status.headline, "Synced · Update 14");
    assert_eq!(
        status.hub_url.as_deref(),
        Some("https://hub.example.ts.net:7443")
    );
    assert_eq!(status.hub_host.as_deref(), Some("hub.example.ts.net"));
    assert_eq!(status.client_id.as_deref(), Some("c-1"));
    assert_eq!(status.machine_name.as_deref(), Some("work-laptop"));
    assert_eq!(status.applied_update, Some(14));
    assert_eq!(status.last_ok_at, Some(1_764_900_000));
    assert_eq!(status.last_change_at, Some(1_764_900_200));
    assert_eq!(status.problems, Vec::<Problem>::new());
    assert!(status.cookies.source && !status.cookies.sink && status.cookies.cdp_port == 9333);
    assert_eq!(status.cookies.browsers, vec!["chrome".to_owned()]);
    assert!(status.board_remote_actions);

    let json = serde_json::to_string(&status).unwrap();
    assert!(!json.contains("SECRET-MACHINE-TOKEN") && !json.to_lowercase().contains("token"));
    assert!(json.contains("\"cdp_port\":9333") && !json.contains("\"cdp-port\""));
    assert!(json.contains("\"board_remote_actions\":true"));
}

#[test]
fn faults_contact_errors_and_corrupt_config_without_token_leak() {
    let home = tempfile::tempdir().unwrap();
    let paths = Paths::new(home.path());
    write(&paths.config, CLIENT);
    write(
        &paths.state,
        r#"{"owner_keys":[],"last_applied":9,"last_contact_error":{"at":1764900000,"kind":"dns"}}"#,
    );
    write(
        &paths.last_update,
        r#"{"number":9,"at":1764900300,"summary":[],"lines":[],"problems":[
          "MCP server optional-tool isn't set up on this machine: a path it requires is missing",
          "cua-driver is also set up by hand in Claude Code; remove it there to avoid duplicates",
          "MCP server cua-driver is pinned to this machine, but a path it requires is missing",
          "can't write ~/.codex/config.toml: permission denied"
        ]}"#,
    );
    let status = collect(&paths);
    assert_eq!(status.led, Led::Attention);
    assert_eq!(status.headline, "Attention · Update 9");
    assert_eq!(status.problems.len(), 4, "{:?}", status.problems);
    assert!(status.problems[0].fault && status.problems[0].text == "Can't reach the hub (DNS).");
    assert!(
        status.problems[1].fault
            && status.problems[1]
                .text
                .contains("is pinned to this machine")
    );
    assert!(status.problems[2].fault && status.problems[2].text.starts_with("can't write"));
    assert!(!status.problems[3].fault && status.problems[3].text.contains("also set up by hand"));

    // Corrupt client.toml: reports Attention without ever echoing file contents or token.
    let bad_home = tempfile::tempdir().unwrap();
    let bad_paths = Paths::new(bad_home.path());
    write(
        &bad_paths.config,
        "token = \"SECRET-MACHINE-TOKEN\"\nnot toml at all [",
    );
    let bad = collect(&bad_paths);
    assert!(!bad.paired && bad.led == Led::Attention && bad.headline == "Attention needed");
    assert!(
        bad.read_error
            .as_deref()
            .is_some_and(|e| e.contains("isn't valid"))
    );
    let bad_json = serde_json::to_string(&bad).unwrap();
    assert!(
        !bad_json.contains("SECRET-MACHINE-TOKEN") && !bad_json.to_lowercase().contains("token")
    );
}

#[test]
fn t3_overlay_and_herdr_themes_appear_in_machine_status() {
    let home = tempfile::tempdir().unwrap();
    let paths = Paths::new(home.path());
    write(
        &paths.config,
        &format!("{CLIENT}\n[t3]\noverlay = true\noverlay_port = 47399\n"),
    );
    write(&paths.state, r#"{"owner_keys":[],"last_applied":3}"#);
    std::fs::create_dir_all(home.path().join(".t3/userdata")).unwrap();
    std::fs::create_dir_all(home.path().join(".config/herdr-app")).unwrap();

    let env = ThemeEnv::isolated(home.path());
    let opts = |mode| ApplyOptions {
        mode,
        install_only: false,
    };
    apply_app(&env, ThemeApp::HerdrDesktop, opts(ThemeMode::Dark)).unwrap();
    apply_app(&env, ThemeApp::T3, opts(ThemeMode::Light)).unwrap();

    let status = collect(&paths);
    let overlay = status.t3_overlay.expect("t3 overlay status present");
    assert!(overlay.t3_detected && overlay.enabled && overlay.port == 47399);
    assert_eq!(overlay.url, "http://127.0.0.1:47399");

    let themes = status.app_themes.expect("app_themes present");
    assert!(
        themes.herdr_desktop.detected
            && themes.herdr_desktop.installed
            && themes.herdr_desktop.active
    );
    assert_eq!(themes.herdr_desktop.mode.as_deref(), Some("dark"));
    assert!(themes.t3.detected && themes.t3.installed && themes.t3.active);
    assert_eq!(themes.t3.mode.as_deref(), Some("light"));
}
