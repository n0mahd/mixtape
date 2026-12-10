//! End-to-end integration tests for `mxtp themes` (Herdr Desktop & T3 Code):
//! - Read-only detection & JSON status (`status --json`) without creating config dirs
//! - Live Herdr Desktop socket notification (`herdr-app do app.theme --name ...`)
//! - Regular-file T3 theme install harmonizing with passive `mxtp run` (`t3-themes.json`)
//! - Modes (`auto`, `light`, `dark`), `--install-only`, key preservation, `remove`, and
//!   symlink refusal at every path component.

use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::process::ExitCode;

use crate::common::{Key, World, snapshot};
use mixtape_client::builtin_t3;
use mixtape_client::config::Paths;
use mixtape_client::themes::{
    ApplyOptions, HERDR_DARK_JSON, HERDR_DARK_SLUG, HERDR_LAYOUT_JSON, HERDR_LIGHT_JSON,
    HERDR_LIGHT_SLUG, HERDR_LOOK_FILES, ThemeApp, ThemeEnv, ThemeMode, ThemesStatus, apply_app,
    collect_status, remove_app, render_herdr_layout_json, run_cli,
};
use serde_json::Value;

#[test]
fn herdr_live_socket_switches_layout_before_applying_themes_and_before_removing() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();
    let mut env = ThemeEnv::isolated(home);

    // Fake `herdr-app` binary that records its invocations and verifies layout files still exist
    // whenever `layout.switch` runs.
    let bin_dir = home.join(".local/bin");
    fs::create_dir_all(&bin_dir).unwrap();
    let log_file = home.join("herdr-calls.log");
    let script = format!(
        "#!/bin/sh\nif [ \"$1\" = \"do\" ] && [ \"$2\" = \"layout.switch\" ]; then\n  test -f \"$HERDR_APP_HOME/layouts/mixtape.json\" || exit 42\nfi\nprintf '%s\\n' \"$*\" >> \"{}\"\n",
        log_file.display()
    );
    let bin_path = bin_dir.join("herdr-app");
    fs::write(&bin_path, script).unwrap();
    fs::set_permissions(&bin_path, fs::Permissions::from_mode(0o755)).unwrap();

    // Custom HERDR_APP_HOME with a live socket placeholder.
    env.herdr_app_home = home.join("custom-herdr-home");
    fs::create_dir_all(&env.herdr_app_home).unwrap();
    fs::write(env.herdr_app_home.join("herdr-app.sock"), "").unwrap();

    let out = apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap();
    assert_eq!(out.files_written.len(), 12);
    assert!(out.settings_updated);
    assert!(out.live_notified);

    let logged = fs::read_to_string(&log_file).unwrap();
    let lines: Vec<&str> = logged.lines().collect();
    assert_eq!(
        lines,
        vec![
            "do layout.switch --name mixtape",
            "do app.theme --name mixtape-light",
            "do app.theme --name mixtape-dark",
        ]
    );
    assert_eq!(
        fs::read_to_string(env.herdr_app_home.join("themes/mixtape-light.json")).unwrap(),
        HERDR_LIGHT_JSON
    );
    assert_eq!(
        fs::read_to_string(env.herdr_app_home.join("themes/mixtape-dark.json")).unwrap(),
        HERDR_DARK_JSON
    );
    // Without mods/mixtape-overlay installed, layouts/mixtape.json omits the mixtape panel
    // child so Herdr never sees a dangling mod reference; when installed it matches verbatim.
    assert_eq!(render_herdr_layout_json(true), HERDR_LAYOUT_JSON);
    let expected_layout = render_herdr_layout_json(false);
    assert_eq!(
        fs::read_to_string(env.herdr_app_home.join("layouts/mixtape.json")).unwrap(),
        expected_layout
    );
    for (rel, expected) in HERDR_LOOK_FILES {
        let want = if rel == "layouts/mixtape.json" {
            expected_layout.as_str()
        } else {
            expected
        };
        assert_eq!(
            fs::read_to_string(env.herdr_app_home.join(rel)).unwrap(),
            want,
            "Look file {rel} content mismatch"
        );
    }
    assert!(
        !env.herdr_app_home.join("themes/mixtape.json").exists(),
        "must NEVER create themes/mixtape.json alongside layouts/mixtape.json"
    );

    // Live remove switches back to `main` BEFORE deleting layouts/mixtape.json (enforced by fake script).
    let state_file = env.herdr_app_home.join("layouts/.state/mixtape.json");
    fs::create_dir_all(state_file.parent().unwrap()).unwrap();
    fs::write(&state_file, "{}\n").unwrap();
    let rem = remove_app(&env, ThemeApp::HerdrDesktop).unwrap();
    assert_eq!(rem.files_removed.len(), 13);
    let logged_after = fs::read_to_string(&log_file).unwrap();
    assert_eq!(
        logged_after.lines().last(),
        Some("do layout.switch --name main")
    );
    assert!(!env.herdr_app_home.join("layouts/mixtape.json").exists());
    assert!(!state_file.exists());
    assert!(!env.herdr_app_home.join("mods/mixtape").exists());
}

#[test]
fn t3_themes_apply_harmonizes_with_passive_sync_and_stays_idle() {
    let key = Key::new(41, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let userdata = h.join(".t3/userdata");
    fs::create_dir_all(&userdata).unwrap();
    fs::write(
        userdata.join("settings.json"),
        "{\n  \"favorites\": [\"/work\"],\n  \"mcpServers\": { \"local\": { \"enabled\": true } }\n}\n",
    )
    .unwrap();

    // First run `mxtp themes apply t3 --mode auto` before any passive sync.
    let env = ThemeEnv::isolated(&h);
    let out = apply_app(
        &env,
        ThemeApp::T3,
        ApplyOptions {
            mode: ThemeMode::Auto,
            install_only: false,
        },
    )
    .unwrap();
    assert_eq!(out.files_written.len(), 1);
    assert_eq!(out.files_written[0], userdata.join("themes/mixtape.json"));
    assert!(out.settings_updated);
    assert!(!userdata.join("themes/mixtape-light.json").exists());
    assert!(!userdata.join("themes/mixtape-dark.json").exists());

    // Passive sync sees the regular file + matching t3-themes.json record and does not conflict!
    let pass1 = w.apply(1, &key);
    let theme_problems: Vec<&String> = pass1
        .problems
        .iter()
        .filter(|p| p.contains("theme") || p.contains(".t3"))
        .collect();
    assert!(theme_problems.is_empty(), "{theme_problems:?}");

    // Second passive sync is completely idle.
    let before = snapshot(&h);
    let idle = w.apply(1, &key);
    assert!(idle.lines.is_empty(), "{:?}", idle.lines);
    assert_eq!(snapshot(&h), before);

    // Verify settings.json still has both Mixtape theme activation and preserved keys.
    let v: Value =
        serde_json::from_str(&fs::read_to_string(userdata.join("settings.json")).unwrap()).unwrap();
    assert_eq!(v["defaultTheme"], builtin_t3::DUAL_SLUG);
    assert_eq!(v["defaultAppearance"], "system");
    assert_eq!(v["favorites"][0], "/work");
    assert_eq!(v["mcpServers"]["local"]["enabled"], true);

    // Removing themes via `remove_app` cleans up mixtape.json and clears Mixtape keys.
    let rem = remove_app(&env, ThemeApp::T3).unwrap();
    assert_eq!(
        rem.files_removed,
        vec![userdata.join("themes/mixtape.json")]
    );
    assert!(rem.settings_updated);
    let st = collect_status(&env);
    assert!(!st.t3.installed);
    assert!(!st.t3.active);
    assert_eq!(st.t3.mode, None);
}

#[test]
fn cli_dispatch_handles_status_apply_remove_and_errors() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());

    assert_eq!(run_cli(&paths, &["status"]).unwrap(), ExitCode::SUCCESS);
    assert_eq!(
        run_cli(&paths, &["status", "--json"]).unwrap(),
        ExitCode::SUCCESS
    );
    assert_eq!(
        run_cli(&paths, &["apply", "herdr-desktop", "--mode=light"]).unwrap(),
        ExitCode::SUCCESS
    );
    assert_eq!(
        run_cli(&paths, &["apply", "t3", "--mode", "dark"]).unwrap(),
        ExitCode::SUCCESS
    );

    let env = ThemeEnv::isolated(tmp.path());
    let status: ThemesStatus = collect_status(&env);
    assert!(status.herdr_desktop.installed && status.herdr_desktop.active);
    assert_eq!(status.herdr_desktop.mode.as_deref(), Some("light"));
    assert!(status.t3.installed && status.t3.active);
    assert_eq!(status.t3.mode.as_deref(), Some("dark"));

    // Verify ThemesStatus JSON serialization matches expected schema keys.
    let json_val: Value = serde_json::to_value(&status).unwrap();
    assert_eq!(json_val["herdr_desktop"]["detected"], true);
    assert_eq!(json_val["herdr_desktop"]["installed"], true);
    assert_eq!(json_val["herdr_desktop"]["active"], true);
    assert_eq!(json_val["herdr_desktop"]["mode"], "light");
    assert_eq!(json_val["t3"]["detected"], true);
    assert_eq!(json_val["t3"]["installed"], true);
    assert_eq!(json_val["t3"]["active"], true);
    assert_eq!(json_val["t3"]["mode"], "dark");

    assert_eq!(
        run_cli(&paths, &["remove", "herdr-desktop"]).unwrap(),
        ExitCode::SUCCESS
    );
    assert_eq!(
        run_cli(&paths, &["remove", "t3"]).unwrap(),
        ExitCode::SUCCESS
    );

    // Invalid arguments fail cleanly.
    assert!(run_cli(&paths, &["apply", "unknown-app"]).is_err());
    assert!(run_cli(&paths, &["apply", "t3", "--mode", "sepia"]).is_err());
    assert!(run_cli(&paths, &["apply"]).is_err());
    assert!(run_cli(&paths, &["remove"]).is_err());
    assert!(run_cli(&paths, &["status", "--bogus"]).is_err());
}

#[test]
fn symlinked_ancestor_directory_is_refused_for_apply_and_remove() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();
    let env = ThemeEnv::isolated(home);
    let decoy = home.join("decoy");
    fs::create_dir_all(&decoy).unwrap();

    // Symlink ~/.config -> decoy: Herdr apply and remove MUST refuse.
    symlink(&decoy, home.join(".config")).unwrap();
    let err = apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap_err();
    assert!(err.contains("symlink"), "{err}");
    let err = remove_app(&env, ThemeApp::HerdrDesktop).unwrap_err();
    assert!(err.contains("symlink"), "{err}");

    // Symlink ~/.t3 -> decoy: T3 apply and remove MUST refuse.
    symlink(&decoy, home.join(".t3")).unwrap();
    let err = apply_app(&env, ThemeApp::T3, ApplyOptions::default()).unwrap_err();
    assert!(err.contains("symlink"), "{err}");
    let err = remove_app(&env, ThemeApp::T3).unwrap_err();
    assert!(err.contains("symlink"), "{err}");

    // Ensure nothing leaked into decoy.
    assert!(fs::read_dir(&decoy).unwrap().next().is_none());
}

#[test]
fn herdr_remove_clears_only_mixtape_half_when_other_half_is_custom() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();
    let env = ThemeEnv::isolated(home);
    fs::create_dir_all(env.herdr_app_home.join("themes")).unwrap();
    let settings = env.herdr_app_home.join("settings.json");
    fs::write(
        &settings,
        format!(
            "{{\n  \"theme\": {{ \"light\": \"{HERDR_LIGHT_SLUG}\", \"dark\": \"nord\" }},\n  \"zoom\": 1.25\n}}\n"
        ),
    )
    .unwrap();
    fs::write(
        env.herdr_app_home
            .join(format!("themes/{HERDR_DARK_SLUG}.json")),
        HERDR_DARK_JSON,
    )
    .unwrap();

    let rem = remove_app(&env, ThemeApp::HerdrDesktop).unwrap();
    assert_eq!(rem.files_removed.len(), 1);
    assert!(rem.settings_updated);
    let v: Value = serde_json::from_str(&fs::read_to_string(&settings).unwrap()).unwrap();
    assert!(v["theme"].get("light").is_none());
    assert_eq!(v["theme"]["dark"], "nord");
    assert_eq!(v["zoom"], 1.25);
}
