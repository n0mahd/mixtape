//! Zero-fork Herdr Desktop Mixtape Overlay (`mxtp herdr-overlay`).
//!
//! Installs the standalone GPUI mod under `~/.config/herdr-app/mods/mixtape-overlay/`
//! (reusing `crates/mixtape-client/assets/overlay-core.js` as a single source of truth)
//! and shares the existing local loopback overlay service (`mxtp-t3-overlay.service` /
//! `dev.mxtp.t3-overlay.plist`) without touching `~/.config/herdr-app/keys.json` or
//! `~/.t3/userdata/desktop-settings.json`.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use mixtape_core::status::OverlayServiceStatus as ServiceStatus;
use serde::{Deserialize, Serialize};

use crate::config::{Paths, T3Config};
use crate::fsx;
use crate::t3_overlay::onboarding::{
    ensure_shared_service_running, is_loopback_listening, overlay_url, parse_overlay_port,
    probe_service, stop_and_remove_service,
};
use crate::t3_overlay::{OverlayIdentity, session};
use crate::themes::{
    ThemeEnv, herdr_look_has_mixtape_panel, is_herdr_detected, is_regular_non_symlink_file,
    reject_symlinks_along, safety_anchor, sync_herdr_look_mixtape_panel,
};

/// Installed mod directory name under `<herdr_app_home>/mods/`.
pub const HERDR_OVERLAY_MOD_NAME: &str = "mixtape-overlay";

/// This build's `mods/mixtape-overlay/mod.json`.
pub const HERDR_OVERLAY_MOD_JSON: &str = include_str!("../assets/herdr-overlay/mod.json");

/// This build's `mods/mixtape-overlay/main.js`.
pub const HERDR_OVERLAY_MAIN_JS: &str = include_str!("../assets/herdr-overlay/main.js");

/// Single source of truth shared with T3 Code's `/__mixtape__/overlay-core.js`.
pub const HERDR_OVERLAY_CORE_JS: &str = include_str!("../assets/overlay-core.js");

/// Cassette mark reused from Mixtape Look so the standalone mod works on every layout.
pub const HERDR_OVERLAY_MARK_SVG: &str = include_str!("../assets/herdr-look/mods/mixtape/mark.svg");

/// All managed files inside `<herdr_app_home>/mods/mixtape-overlay/`.
pub const HERDR_OVERLAY_FILES: [(&str, &str); 4] = [
    ("mod.json", HERDR_OVERLAY_MOD_JSON),
    ("main.js", HERDR_OVERLAY_MAIN_JS),
    ("overlay-core.js", HERDR_OVERLAY_CORE_JS),
    ("mark.svg", HERDR_OVERLAY_MARK_SVG),
];

const HERDR_OVERLAY_USAGE: &str = "\
usage:
  mxtp herdr-overlay enable [--port 47391]        install mods/mixtape-overlay/ for Herdr Desktop and
                                                  ensure the shared local overlay service is running
  mxtp herdr-overlay disable                      remove mods/mixtape-overlay/ and stop the shared overlay
                                                  service if T3 Code overlay is not using it
  mxtp herdr-overlay status [--json]              show Herdr Desktop detection, mod, session, and service state";

/// Read-only status snapshot emitted by `mxtp herdr-overlay status --json`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[allow(clippy::struct_excessive_bools)]
pub struct HerdrOverlayStatus {
    pub herdr_detected: bool,
    pub enabled: bool,
    pub mod_installed: bool,
    pub service: ServiceStatus,
    pub service_installed: bool,
    pub listening: bool,
    pub session_present: bool,
    pub port: u16,
    pub url: String,
    pub look_integrated: bool,
}

/// Outcome of enabling Herdr Desktop overlay.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct EnableHerdrOutcome {
    pub port: u16,
    pub url: String,
    pub files_written: Vec<PathBuf>,
    pub look_updated: bool,
}

/// Outcome of disabling Herdr Desktop overlay.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DisableHerdrOutcome {
    pub files_removed: Vec<PathBuf>,
    pub look_updated: bool,
    pub kept_shared_service: bool,
}

/// Dispatches `mxtp herdr-overlay <args>`.
///
/// # Errors
/// If arguments are invalid or an operation fails.
pub fn run_cli(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let env = ThemeEnv::from_paths(paths);
    match args {
        ["-h" | "--help" | "help"] | [] => {
            println!("{HERDR_OVERLAY_USAGE}");
            Ok(ExitCode::SUCCESS)
        }
        ["enable", rest @ ..] => run_enable(paths, &env, rest),
        ["disable"] => run_disable(paths, &env),
        ["disable", ..] => Err("usage: mxtp herdr-overlay disable".to_owned()),
        ["status", rest @ ..] => run_status(paths, &env, rest),
        _ => Err(HERDR_OVERLAY_USAGE.to_owned()),
    }
}

fn run_enable(paths: &Paths, env: &ThemeEnv, args: &[&str]) -> Result<ExitCode, String> {
    let mut explicit_port: Option<u16> = None;
    let mut i = 0;
    while i < args.len() {
        match args[i] {
            "--port" => {
                let raw = args.get(i + 1).ok_or_else(|| {
                    "--port requires a port number between 1 and 65535".to_owned()
                })?;
                explicit_port = Some(parse_overlay_port(raw)?);
                i += 2;
            }
            flag if flag.starts_with("--port=") => {
                explicit_port = Some(parse_overlay_port(flag.trim_start_matches("--port="))?);
                i += 1;
            }
            other => {
                return Err(format!(
                    "unknown option {other:?} for `mxtp herdr-overlay enable`\n{HERDR_OVERLAY_USAGE}"
                ));
            }
        }
    }

    let outcome = enable_with(paths, env, explicit_port, ensure_shared_service_running)?;
    println!(
        "Enabled Herdr Desktop Mixtape overlay ({} files).",
        outcome.files_written.len()
    );
    println!("Overlay API: {}", outcome.url);
    if outcome.look_updated {
        println!("Added the Mixtape panel tab to Mixtape Look (Files | Changes | Mixtape).");
    }
    println!(
        "Open Mixtape from Herdr's Command Palette (\"Mixtape\") or run `herdr-app do mod.open --name mixtape-overlay`."
    );
    if !paths.home.join(".local/bin/mxtp").exists() {
        println!(
            "Note: ~/.local/bin/mxtp was not found; install mxtp there so the background service can launch it."
        );
    }
    Ok(ExitCode::SUCCESS)
}

fn run_disable(paths: &Paths, env: &ThemeEnv) -> Result<ExitCode, String> {
    let outcome = disable_with(paths, env, stop_and_remove_service)?;
    if outcome.kept_shared_service {
        println!(
            "Disabled Herdr Desktop Mixtape overlay ({} files removed). Kept the shared local overlay service running because T3 Code overlay is still enabled.",
            outcome.files_removed.len()
        );
    } else {
        println!(
            "Disabled Herdr Desktop Mixtape overlay ({} files removed) and stopped the shared local overlay service.",
            outcome.files_removed.len()
        );
    }
    Ok(ExitCode::SUCCESS)
}

fn run_status(paths: &Paths, env: &ThemeEnv, args: &[&str]) -> Result<ExitCode, String> {
    let as_json = match args {
        [] => false,
        ["--json"] => true,
        _ => return Err("usage: mxtp herdr-overlay status [--json]".to_owned()),
    };
    let status = collect_status_with_env(paths, env);
    if as_json {
        let rendered = serde_json::to_string_pretty(&status).map_err(|e| e.to_string())?;
        println!("{rendered}");
    } else {
        println!(
            "Herdr Desktop detected: {}",
            if status.herdr_detected { "yes" } else { "no" }
        );
        println!(
            "Overlay mod installed: {}",
            if status.mod_installed {
                "yes (mods/mixtape-overlay)"
            } else {
                "no"
            }
        );
        println!(
            "Service: {}{}",
            status.service.as_str(),
            if status.listening { " (listening)" } else { "" }
        );
        println!(
            "Session file: {}",
            if status.session_present {
                "present"
            } else {
                "absent"
            }
        );
        println!(
            "Mixtape Look panel: {}",
            if status.look_integrated {
                "wired (Files | Changes | Mixtape)"
            } else {
                "not active"
            }
        );
        println!("Overlay API: {}", status.url);
    }
    Ok(ExitCode::SUCCESS)
}

fn mod_dir(env: &ThemeEnv) -> PathBuf {
    env.herdr_app_home.join("mods").join(HERDR_OVERLAY_MOD_NAME)
}

/// Read-only symlink-safe check for whether all `mods/mixtape-overlay/` files are installed.
#[must_use]
pub fn is_mod_installed(env: &ThemeEnv) -> bool {
    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let dir = mod_dir(env);
    HERDR_OVERLAY_FILES
        .iter()
        .all(|(name, _)| is_regular_non_symlink_file(anchor, &dir.join(name)))
}

/// Whether Herdr Desktop overlay is currently enabled for `paths`.
#[must_use]
pub fn is_enabled(paths: &Paths) -> bool {
    is_mod_installed(&ThemeEnv::from_paths(paths))
}

/// Gathers read-only Herdr Desktop overlay status for `paths`. Never creates files or directories.
#[must_use]
pub fn collect_status(paths: &Paths) -> HerdrOverlayStatus {
    collect_status_with_env(paths, &ThemeEnv::from_paths(paths))
}

/// Gathers read-only Herdr Desktop overlay status using an explicit [`ThemeEnv`].
#[must_use]
pub fn collect_status_with_env(paths: &Paths, env: &ThemeEnv) -> HerdrOverlayStatus {
    let t3_cfg = T3Config::load(&paths.config).unwrap_or_default();
    let port = t3_cfg.overlay_port;
    let url = overlay_url(port);
    let mod_installed = is_mod_installed(env);
    let (service_installed, service) = probe_service(&paths.home);
    let listening = is_loopback_listening(port);
    let session_present = session::read_session(paths).is_ok();
    let look_integrated = herdr_look_has_mixtape_panel(env);

    HerdrOverlayStatus {
        herdr_detected: is_herdr_detected(env),
        enabled: mod_installed,
        mod_installed,
        service,
        service_installed,
        listening,
        session_present,
        port,
        url,
        look_integrated,
    }
}

/// Installs `mods/mixtape-overlay/`, updates Mixtape Look if present, and starts the shared
/// local overlay service without modifying `~/.t3/userdata/desktop-settings.json` or
/// `~/.config/herdr-app/keys.json`.
///
/// # Errors
/// If this machine is unpaired, any path component is a symlink/non-regular file, or the
/// overlay identity/service cannot be initialized.
pub fn enable_with<F>(
    paths: &Paths,
    env: &ThemeEnv,
    explicit_port: Option<u16>,
    ensure_service: F,
) -> Result<EnableHerdrOutcome, String>
where
    F: FnOnce(&Path, bool) -> Result<(), String>,
{
    match fs::symlink_metadata(&paths.config) {
        Ok(_) => {}
        Err(e) if e.kind() == io::ErrorKind::NotFound => {
            return Err(
                "Pair this machine with Mixtape first (mxtp pair) before turning on the Herdr Desktop overlay."
                    .to_owned(),
            );
        }
        Err(e) => {
            return Err(format!("can't inspect {}: {e}", paths.config.display()));
        }
    }

    let prev_cfg = T3Config::load(&paths.config)?;
    let port_changed = explicit_port.is_some_and(|p| p != prev_cfg.overlay_port);
    let port = if let Some(p) = explicit_port {
        let updated = T3Config::update(&paths.config, |c| {
            c.overlay_port = p;
        })?;
        updated.overlay_port
    } else {
        prev_cfg.overlay_port
    };

    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let mods_dir = env.herdr_app_home.join("mods");
    let target_dir = mod_dir(env);

    // Pre-flight symlink checks on every directory and managed file before touching disk.
    for dir in [&env.herdr_app_home, &mods_dir, &target_dir] {
        let _ = reject_symlinks_along(anchor, dir, true)?;
    }
    for (name, _) in HERDR_OVERLAY_FILES {
        let _ = reject_symlinks_along(anchor, &target_dir.join(name), false)?;
    }

    fs::create_dir_all(&target_dir)
        .map_err(|e| format!("couldn't create {}: {e}", target_dir.display()))?;

    let mut files_written = Vec::with_capacity(HERDR_OVERLAY_FILES.len());
    for (name, content) in HERDR_OVERLAY_FILES {
        let dest = target_dir.join(name);
        let _ = reject_symlinks_along(anchor, &dest, false)?;
        fsx::write_atomic(&dest, content.as_bytes(), Some(0o644))
            .map_err(|e| format!("couldn't write {}: {e}", dest.display()))?;
        files_written.push(dest);
    }

    let look_updated = sync_herdr_look_mixtape_panel(env, true)?;

    // Ensure the persistent ML-DSA-44 keypair exists before starting the shared service.
    let _identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key)?;
    ensure_service(&paths.home, port_changed)?;

    Ok(EnableHerdrOutcome {
        port,
        url: overlay_url(port),
        files_written,
        look_updated,
    })
}

/// Removes `mods/mixtape-overlay/`, updates Mixtape Look if present, and stops the shared
/// local overlay service ONLY if T3 Code overlay is not enabled.
///
/// # Errors
/// If any target path component is a symlink/non-regular file or removal fails.
pub fn disable_with<F>(
    paths: &Paths,
    env: &ThemeEnv,
    stop_service: F,
) -> Result<DisableHerdrOutcome, String>
where
    F: FnOnce(&Path) -> Result<(), String>,
{
    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let mods_dir = env.herdr_app_home.join("mods");
    let target_dir = mod_dir(env);

    for dir in [&env.herdr_app_home, &mods_dir, &target_dir] {
        let _ = reject_symlinks_along(anchor, dir, true)?;
    }

    let mut managed: Vec<PathBuf> = HERDR_OVERLAY_FILES
        .iter()
        .map(|(name, _)| target_dir.join(name))
        .collect();
    // Herdr 0.1.21 auto-generates these editor-typing files inside loaded mod folders.
    managed.push(target_dir.join("gpui-kit.d.ts"));
    managed.push(target_dir.join("jsconfig.json"));

    for path in &managed {
        let _ = reject_symlinks_along(anchor, path, false)?;
    }

    // Update Mixtape Look FIRST so a live Herdr never sees a layout referencing a deleted mod.
    let look_updated = sync_herdr_look_mixtape_panel(env, false)?;

    let mut files_removed = Vec::new();
    for path in managed {
        if reject_symlinks_along(anchor, &path, false)? {
            fs::remove_file(&path)
                .map_err(|e| format!("couldn't remove {}: {e}", path.display()))?;
            files_removed.push(path);
        }
    }

    if reject_symlinks_along(anchor, &target_dir, true)? {
        match fs::remove_dir(&target_dir) {
            Ok(()) => {}
            Err(e)
                if matches!(
                    e.kind(),
                    io::ErrorKind::NotFound | io::ErrorKind::DirectoryNotEmpty
                ) => {}
            Err(e) => {
                return Err(format!("couldn't remove {}: {e}", target_dir.display()));
            }
        }
    }

    let kept_shared_service = T3Config::load(&paths.config).is_ok_and(|c| c.overlay);
    if !kept_shared_service {
        stop_service(&paths.home)?;
    }

    Ok(DisableHerdrOutcome {
        files_removed,
        look_updated,
        kept_shared_service,
    })
}

#[cfg(test)]
mod tests {
    use std::cell::Cell;
    use std::os::unix::fs::symlink;

    use serde_json::Value;

    use super::*;
    use crate::t3_overlay::onboarding::{
        T3_DESKTOP_SETTINGS_REL, configure_t3_desktop, disable_t3_overlay_with,
    };
    use crate::themes::{ApplyOptions, ThemeApp, apply_app};

    fn write_paired_config(paths: &Paths, extra: &str) {
        fs::create_dir_all(paths.config.parent().unwrap()).unwrap();
        let body = format!(
            "hub = \"https://hub.example.ts.net\"\nclient_id = \"c1\"\ntoken = \"tok\"\nmachine = \"devbox\"\n{extra}"
        );
        fs::write(&paths.config, body).unwrap();
    }

    #[test]
    fn mod_manifest_matches_verified_herdr_schema_and_reuses_single_overlay_core() {
        let parsed: Value = serde_json::from_str(HERDR_OVERLAY_MOD_JSON).unwrap();
        let obj = parsed.as_object().unwrap();
        assert_eq!(obj.get("place").and_then(Value::as_str), Some("none"));
        assert_eq!(obj.get("size").and_then(Value::as_u64), Some(380));
        assert_eq!(obj.get("focusable").and_then(Value::as_bool), Some(true));
        // Verified R-08 rule: no `"entry"` key in mod.json (Herdr always uses main.js).
        assert!(obj.get("entry").is_none());
        let overlay = obj.get("overlay").and_then(Value::as_object).unwrap();
        assert_eq!(overlay.get("width").and_then(Value::as_u64), Some(520));
        assert_eq!(overlay.get("height").and_then(Value::as_u64), Some(720));

        let palette = obj.get("palette").and_then(Value::as_array).unwrap();
        assert_eq!(palette.len(), 1);
        assert_eq!(palette[0]["command"], "mod.open");
        assert_eq!(palette[0]["args"]["name"], HERDR_OVERLAY_MOD_NAME);

        // Single source of truth: overlay-core.js embedded here is byte-for-byte identical
        // to the one served by T3 overlay proxy.
        assert_eq!(
            HERDR_OVERLAY_CORE_JS,
            include_str!("../assets/overlay-core.js")
        );

        // Multi-color cassette mark must render via GPUI `image()` rather than monochrome `svg()`.
        assert!(
            !HERDR_OVERLAY_MAIN_JS.contains("svg(\"mods/mixtape-overlay/mark.svg\")"),
            "main.js must not render multi-color mark.svg with monochrome svg()"
        );
        assert!(
            HERDR_OVERLAY_MAIN_JS.contains("image(\"mods/mixtape-overlay/mark.svg\")"),
            "main.js must render mark.svg with image()"
        );
    }

    #[test]
    fn enable_status_disable_lifecycle_never_touches_keys_json_or_t3_desktop_settings() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let env = ThemeEnv::isolated(tmp.path());
        write_paired_config(&paths, "");

        let started = Cell::new(0usize);
        let stopped = Cell::new(0usize);

        let enable_out = enable_with(&paths, &env, None, |_home, restart| {
            assert!(!restart);
            started.set(started.get() + 1);
            Ok(())
        })
        .unwrap();
        assert_eq!(started.get(), 1);
        assert_eq!(enable_out.files_written.len(), 4);
        assert!(!enable_out.look_updated);

        // Never creates or edits keys.json, desktop-settings.json, or [t3].overlay!
        assert!(!env.herdr_app_home.join("keys.json").exists());
        assert!(!tmp.path().join(T3_DESKTOP_SETTINGS_REL).exists());
        assert!(!T3Config::load(&paths.config).unwrap().overlay);

        let st = collect_status_with_env(&paths, &env);
        assert!(st.herdr_detected);
        assert!(st.enabled);
        assert!(st.mod_installed);
        assert!(!st.look_integrated);

        // Simulate Herdr auto-generating editor-typing files inside the mod directory.
        let dir = mod_dir(&env);
        fs::write(dir.join("gpui-kit.d.ts"), "// types").unwrap();
        fs::write(dir.join("jsconfig.json"), "{}").unwrap();

        let disable_out = disable_with(&paths, &env, |_home| {
            stopped.set(stopped.get() + 1);
            Ok(())
        })
        .unwrap();
        assert_eq!(stopped.get(), 1);
        assert!(!disable_out.kept_shared_service);
        assert_eq!(disable_out.files_removed.len(), 6);
        assert!(!dir.exists());

        let st_after = collect_status_with_env(&paths, &env);
        assert!(!st_after.enabled);
        assert!(!st_after.mod_installed);
    }

    #[test]
    fn shared_daemon_coexistence_with_t3_overlay_in_both_disable_orders() {
        // Order A: T3 + Herdr enabled -> disable T3 keeps service -> disable Herdr stops service.
        let tmp_a = tempfile::tempdir().unwrap();
        let paths_a = Paths::new(tmp_a.path());
        let env_a = ThemeEnv::isolated(tmp_a.path());
        write_paired_config(&paths_a, "\n[t3]\noverlay = true\n");
        let id = OverlayIdentity::load_or_create(&paths_a.t3_overlay_key).unwrap();
        configure_t3_desktop(tmp_a.path(), 47391, id.public_key_b64url()).unwrap();
        enable_with(&paths_a, &env_a, None, |_, _| Ok(())).unwrap();

        let t3_stopped = Cell::new(0usize);
        let t3_dis = disable_t3_overlay_with(&paths_a, |_| {
            t3_stopped.set(t3_stopped.get() + 1);
            Ok(())
        })
        .unwrap();
        assert!(t3_dis.kept_shared_service);
        assert_eq!(
            t3_stopped.get(),
            0,
            "t3-overlay disable must keep shared service while Herdr overlay is enabled"
        );
        assert!(!T3Config::load(&paths_a.config).unwrap().overlay);

        let herdr_stopped = Cell::new(0usize);
        let herdr_dis = disable_with(&paths_a, &env_a, |_| {
            herdr_stopped.set(herdr_stopped.get() + 1);
            Ok(())
        })
        .unwrap();
        assert!(!herdr_dis.kept_shared_service);
        assert_eq!(
            herdr_stopped.get(),
            1,
            "disabling last active overlay must stop shared service"
        );

        // Order B: T3 + Herdr enabled -> disable Herdr keeps service -> disable T3 stops service.
        let tmp_b = tempfile::tempdir().unwrap();
        let paths_b = Paths::new(tmp_b.path());
        let env_b = ThemeEnv::isolated(tmp_b.path());
        write_paired_config(&paths_b, "\n[t3]\noverlay = true\n");
        enable_with(&paths_b, &env_b, None, |_, _| Ok(())).unwrap();

        let herdr_stopped_b = Cell::new(0usize);
        let herdr_dis_b = disable_with(&paths_b, &env_b, |_| {
            herdr_stopped_b.set(herdr_stopped_b.get() + 1);
            Ok(())
        })
        .unwrap();
        assert!(herdr_dis_b.kept_shared_service);
        assert_eq!(
            herdr_stopped_b.get(),
            0,
            "herdr-overlay disable must keep shared service while T3 overlay is enabled"
        );

        let t3_stopped_b = Cell::new(0usize);
        let t3_dis_b = disable_t3_overlay_with(&paths_b, |_| {
            t3_stopped_b.set(t3_stopped_b.get() + 1);
            Ok(())
        })
        .unwrap();
        assert!(!t3_dis_b.kept_shared_service);
        assert_eq!(
            t3_stopped_b.get(),
            1,
            "disabling last active overlay (T3) must stop shared service"
        );
    }

    #[test]
    fn mixtape_look_panel_syncs_in_both_orders_without_dangling_mod_refs() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let env = ThemeEnv::isolated(tmp.path());
        write_paired_config(&paths, "");

        // 1. Apply Mixtape Look before Herdr Overlay -> layout omits dangling mixtape-overlay child.
        apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap();
        assert!(!herdr_look_has_mixtape_panel(&env));

        // 2. Enable Herdr Overlay -> automatically wires mixtape panel into layouts/mixtape.json.
        let en = enable_with(&paths, &env, None, |_, _| Ok(())).unwrap();
        assert!(en.look_updated);
        assert!(herdr_look_has_mixtape_panel(&env));
        assert!(collect_status_with_env(&paths, &env).look_integrated);

        // 3. Re-applying Mixtape Look keeps the mixtape panel wired while overlay is installed.
        apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap();
        assert!(herdr_look_has_mixtape_panel(&env));

        // 4. Disable Herdr Overlay -> cleanly strips mixtape panel from layouts/mixtape.json.
        let dis = disable_with(&paths, &env, |_| Ok(())).unwrap();
        assert!(dis.look_updated);
        assert!(!herdr_look_has_mixtape_panel(&env));
    }

    #[test]
    fn refuses_symlinks_along_mod_directory_and_target_files() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let env = ThemeEnv::isolated(tmp.path());
        write_paired_config(&paths, "");

        let outside = tmp.path().join("outside");
        fs::create_dir_all(&outside).unwrap();
        fs::create_dir_all(env.herdr_app_home.join("mods")).unwrap();
        symlink(&outside, mod_dir(&env)).unwrap();

        let err = enable_with(&paths, &env, None, |_, _| Ok(())).unwrap_err();
        assert!(err.contains("symlink"), "{err}");
        assert!(!outside.join("main.js").exists());
    }
}
