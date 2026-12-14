//! Tauri's build step: embeds `tauri.conf.json` and the capabilities, and lists the app's
//! own commands so a capability has to name each one the window may call.

fn main() {
    println!("cargo:rerun-if-env-changed=MIXTAPE_DESKTOP_VERSION");
    tauri_build::try_build(tauri_build::Attributes::new().app_manifest(
        tauri_build::AppManifest::new().commands(&[
            "get_status",
            "take_pending_pair",
            "parse_pair_input",
            "pair_machine",
            "sync_now",
            "cli_status",
            "open_hub",
            "open_hub_path",
            "set_cookie_consent",
            "sync_cookies_now",
            "launch_cookie_browser",
            "set_t3_overlay",
            "set_herdr_overlay",
            "set_board_remote_actions",
            "apply_app_theme",
            "remove_app_theme",
            "connect_local_hub",
            "hub_setup_checks",
            "open_hub_first_run",
            "setup_local_hub",
            "passkey_status",
            "passkey_create",
            "passkey_get",
            "install_linux_passkey_helper",
            "passkey_prompt_info",
            "passkey_prompt_submit",
            "passkey_prompt_cancel",
            "get_update_status",
            "check_for_updates",
            "install_app_update",
            "restart_to_update",
        ]),
    ))
    .expect("tauri build step");
}
