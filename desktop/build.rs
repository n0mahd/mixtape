//! Tauri's build step: embeds `tauri.conf.json` and the capabilities, and lists the app's
//! own commands so a capability has to name each one the window may call.

fn main() {
    tauri_build::try_build(tauri_build::Attributes::new().app_manifest(
        tauri_build::AppManifest::new().commands(&[
            "get_status",
            "parse_pair_input",
            "pair_machine",
            "sync_now",
            "cli_status",
            "open_hub",
            "open_hub_path",
            "set_cookie_consent",
            "sync_cookies_now",
            "launch_cookie_browser",
            "hub_setup_checks",
            "open_hub_first_run",
        ]),
    ))
    .expect("tauri build step");
}
