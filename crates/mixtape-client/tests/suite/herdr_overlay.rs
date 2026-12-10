//! End-to-end integration tests for Herdr Desktop Overlay (`mixtape_client::herdr_overlay`):
//! - Live shared overlay daemon (`serve_with_session`) publishing `0600` `overlay-session.json`
//!   and answering authenticated `/__mixtape__/api/*` calls with zero T3 Code presence
//! - Install / status / disable lifecycle + Mixtape Look `Files | Changes | Mixtape` panel sync
//! - Shared-daemon coexistence with `mxtp t3-overlay` without touching `keys.json` or
//!   `~/.t3/userdata/desktop-settings.json`.

use std::cell::Cell;
use std::fs;
use std::process::ExitCode;
use std::sync::Arc;

use mixtape_client::config::{Paths, T3Config};
use mixtape_client::herdr_overlay::{
    HERDR_OVERLAY_FILES, HERDR_OVERLAY_MOD_NAME, HerdrOverlayStatus, collect_status_with_env,
    disable_with, enable_with, run_cli,
};
use mixtape_client::t3_overlay::onboarding::{
    T3_DESKTOP_SETTINGS_REL, configure_t3_desktop, disable_t3_overlay_with,
};
use mixtape_client::t3_overlay::{
    OverlayIdentity, OverlayState, UpstreamOrigin, serve_with_session, session,
};
use mixtape_client::themes::{
    ApplyOptions, HERDR_LAYOUT_JSON, ThemeApp, ThemeEnv, apply_app, render_herdr_layout_json,
};
use serde_json::Value;

fn write_paired_config(paths: &Paths, extra: &str) {
    fs::create_dir_all(paths.config.parent().unwrap()).unwrap();
    fs::write(
        &paths.config,
        format!(
            "hub = \"https://hub.example.ts.net\"\nclient_id = \"c1\"\ntoken = \"tok\"\nmachine = \"workbox\"\n{extra}"
        ),
    )
    .unwrap();
}

#[tokio::test]
async fn herdr_overlay_discovers_live_shared_session_and_queries_loopback_api_without_t3() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let env = ThemeEnv::isolated(tmp.path());
    write_paired_config(&paths, "");

    // Enable Herdr overlay mod (using no-op service hook; we start the real loopback server below).
    let en = enable_with(&paths, &env, None, |_, _| Ok(())).unwrap();
    assert_eq!(en.files_written.len(), HERDR_OVERLAY_FILES.len());
    assert!(!tmp.path().join(".t3").exists());
    assert!(!env.herdr_app_home.join("keys.json").exists());

    // Start the real shared overlay server with NO T3 Code (`server-runtime.json` absent).
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let upstream = UpstreamOrigin::from_home(&paths.home, port);
    let state =
        Arc::new(OverlayState::with_parts(paths.clone(), identity, upstream, port).unwrap());
    let (tx, rx) = tokio::sync::oneshot::channel::<()>();
    let srv_state = Arc::clone(&state);
    let server = tokio::spawn(async move {
        let _ = serve_with_session(listener, srv_state, async {
            let _ = rx.await;
        })
        .await;
    });

    // Wait briefly for `overlay-session.json` to be published.
    let mut found = None;
    for _ in 0..40 {
        if let Ok(s) = session::read_session(&paths) {
            found = Some(s);
            break;
        }
        tokio::time::sleep(std::time::Duration::from_millis(25)).await;
    }
    let discovered = found.expect("overlay-session.json should be published by shared daemon");
    assert_eq!(discovered.port, port);
    assert_eq!(
        discovered.base_url,
        format!("http://127.0.0.1:{port}/__mixtape__/api")
    );

    // Status reports session_present + listening + enabled.
    let status = collect_status_with_env(&paths, &env);
    assert!(status.herdr_detected);
    assert!(status.enabled);
    assert!(status.mod_installed);
    assert!(status.session_present);

    // Query `/__mixtape__/api/status` directly as Herdr QuickJS `fetch()` does (no Origin header,
    // authenticated solely by the 0600 overlay-session.json ephemeral Bearer token).
    let client = reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();
    let resp = client
        .get(format!("{}/status", discovered.base_url))
        .header("Authorization", format!("Bearer {}", discovered.token))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), reqwest::StatusCode::OK);
    let body: Value = resp.json().await.unwrap();
    assert_eq!(body["machine"], "workbox");
    assert_eq!(body["hub_url"], "https://hub.example.ts.net");

    // Unauthenticated call is rejected with 401.
    let unauth = client
        .get(format!("{}/status", discovered.base_url))
        .send()
        .await
        .unwrap();
    assert_eq!(unauth.status(), reqwest::StatusCode::UNAUTHORIZED);

    // Shut down gracefully and verify session file is removed cleanly.
    let _ = tx.send(());
    server.await.unwrap();
    assert!(session::read_session(&paths).is_err());
}

#[test]
fn herdr_overlay_cli_status_json_and_look_coexistence_work_end_to_end() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let env = ThemeEnv::isolated(tmp.path());
    write_paired_config(&paths, "");

    // Read-only CLI status works before anything is installed and creates nothing.
    assert_eq!(run_cli(&paths, &["status"]).unwrap(), ExitCode::SUCCESS);
    assert_eq!(
        run_cli(&paths, &["status", "--json"]).unwrap(),
        ExitCode::SUCCESS
    );
    assert!(run_cli(&paths, &["status", "--bogus"]).is_err());
    assert!(run_cli(&paths, &["disable", "--bogus"]).is_err());
    assert!(!env.herdr_app_home.exists());

    // Apply Mixtape Look first, then enable Herdr Overlay -> layout upgrades to exact HERDR_LAYOUT_JSON.
    apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap();
    assert_eq!(
        fs::read_to_string(env.herdr_app_home.join("layouts/mixtape.json")).unwrap(),
        render_herdr_layout_json(false)
    );

    enable_with(&paths, &env, None, |_, _| Ok(())).unwrap();
    assert_eq!(
        fs::read_to_string(env.herdr_app_home.join("layouts/mixtape.json")).unwrap(),
        HERDR_LAYOUT_JSON
    );
    let st: HerdrOverlayStatus = collect_status_with_env(&paths, &env);
    assert!(st.enabled && st.mod_installed && st.look_integrated);
    let mod_dir = env.herdr_app_home.join("mods").join(HERDR_OVERLAY_MOD_NAME);
    assert!(mod_dir.join("main.js").is_file());
    assert!(mod_dir.join("overlay-core.js").is_file());
    assert!(mod_dir.join("mod.json").is_file());
    assert!(mod_dir.join("mark.svg").is_file());

    // Verify JSON round-trip matches Desktop's expected schema keys.
    let val: Value = serde_json::to_value(&st).unwrap();
    for key in [
        "herdr_detected",
        "enabled",
        "mod_installed",
        "service",
        "service_installed",
        "listening",
        "session_present",
        "port",
        "url",
        "look_integrated",
    ] {
        assert!(val.get(key).is_some(), "missing JSON key {key}");
    }

    // Coexistence: enable T3 too, disable T3 -> keeps shared service; disable Herdr -> stops it.
    T3Config::update(&paths.config, |c| {
        c.overlay = true;
    })
    .unwrap();
    let id = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    configure_t3_desktop(tmp.path(), 47391, id.public_key_b64url()).unwrap();

    let stops = Cell::new(0usize);
    let t3_out = disable_t3_overlay_with(&paths, |_| {
        stops.set(stops.get() + 1);
        Ok(())
    })
    .unwrap();
    assert!(t3_out.kept_shared_service);
    assert_eq!(stops.get(), 0);
    // T3's desktop-settings.json was cleaned while Herdr mod stayed intact.
    let t3_settings: Value = serde_json::from_str(
        &fs::read_to_string(tmp.path().join(T3_DESKTOP_SETTINGS_REL)).unwrap(),
    )
    .unwrap();
    assert!(t3_settings.get("customFrontend").is_none());
    assert!(mod_dir.join("main.js").is_file());

    let herdr_out = disable_with(&paths, &env, |_| {
        stops.set(stops.get() + 1);
        Ok(())
    })
    .unwrap();
    assert!(!herdr_out.kept_shared_service);
    assert_eq!(stops.get(), 1);
    assert!(herdr_out.look_updated);
    assert!(!mod_dir.exists());
    assert_eq!(
        fs::read_to_string(env.herdr_app_home.join("layouts/mixtape.json")).unwrap(),
        render_herdr_layout_json(false)
    );
}
