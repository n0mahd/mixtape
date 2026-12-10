//! Onboarding, lifecycle, and status commands for the T3 Code Mixtape overlay:
//! `mxtp t3-overlay enable [--configure-t3-desktop] [--port <port>]`,
//! `mxtp t3-overlay disable`, and `mxtp t3-overlay status [--json]`.
//!
//! Keeps default `mxtp t3-overlay [--port <port>]` (and `mxtp t3-overlay serve [--port <port>]`)
//! 100% backwards-compatible.

use std::net::{SocketAddr, TcpStream};
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode};
use std::time::Duration;

use serde_json::{Map, Value, json};

pub use mixtape_core::status::{
    OverlayServiceStatus as ServiceStatus, T3OverlayStatus as OverlayStatus,
};

use crate::config::{DEFAULT_T3_OVERLAY_PORT, Paths, T3Config};
use crate::fsx;

use super::OverlayIdentity;

/// Home-relative directory whose presence indicates T3 Code is set up for this login.
pub const T3_USERDATA_REL: &str = ".t3/userdata";
/// Home-relative path to T3 Code Desktop's settings file.
pub const T3_DESKTOP_SETTINGS_REL: &str = ".t3/userdata/desktop-settings.json";
/// One-time backup written before Mixtape first modifies `desktop-settings.json`.
pub const T3_DESKTOP_SETTINGS_BACKUP_REL: &str =
    ".t3/userdata/desktop-settings.json.mixtape-backup";

/// Linux systemd user unit name (matching PR #43's `mxtp*` naming).
pub const SYSTEMD_UNIT_NAME: &str = "mxtp-t3-overlay.service";
/// macOS launchd agent label (matching PR #43's `dev.mxtp.*` naming).
pub const LAUNCHD_LABEL: &str = "dev.mxtp.t3-overlay";
/// macOS launchd plist filename under `~/Library/LaunchAgents/`.
pub const LAUNCHD_PLIST_NAME: &str = "dev.mxtp.t3-overlay.plist";

const T3_OVERLAY_USAGE: &str = "\
usage:
  mxtp t3-overlay [serve] [--port 47391]          run the loopback Mixtape overlay proxy in the foreground
  mxtp t3-overlay enable [--configure-t3-desktop] [--port 47391]
                                                  enable [t3] overlay in client.toml, install and start
                                                  the background service, and optionally configure T3 Code Desktop
  mxtp t3-overlay disable                         stop and remove the background service, disable [t3] overlay,
                                                  and remove Mixtape's customFrontend from T3 Code Desktop
  mxtp t3-overlay status [--json]                 show T3 Code detection, service, URL, fingerprint, and Desktop state";

/// Outcome of configuring `~/.t3/userdata/desktop-settings.json`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ConfigureDesktopOutcome {
    AlreadyConfigured,
    Updated { backup_created: bool },
}

/// Outcome of cleaning Mixtape's `customFrontend` from `~/.t3/userdata/desktop-settings.json`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum UnconfigureDesktopOutcome {
    NotPresent,
    NotConfigured,
    Removed,
    PreservedOther(String),
}

/// Dispatches `mxtp t3-overlay <args>`.
///
/// # Errors
/// If arguments are invalid or an operation fails.
pub fn run_cli(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    match args {
        ["-h" | "--help" | "help"] => {
            println!("{T3_OVERLAY_USAGE}");
            Ok(ExitCode::SUCCESS)
        }
        ["enable", rest @ ..] => run_enable(paths, rest),
        ["disable"] => run_disable(paths),
        ["disable", ..] => Err("usage: mxtp t3-overlay disable".to_owned()),
        ["status", rest @ ..] => run_status(paths, rest),
        ["serve", rest @ ..] | rest => run_serve(paths, rest),
    }
}

fn run_serve(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let default_port =
        T3Config::load(&paths.config).map_or(DEFAULT_T3_OVERLAY_PORT, |c| c.overlay_port);
    let port = match args {
        [] => default_port,
        ["--port", p] => parse_overlay_port(p)?,
        [flag] if flag.starts_with("--port=") => {
            parse_overlay_port(flag.trim_start_matches("--port="))?
        }
        _ => return Err(T3_OVERLAY_USAGE.to_owned()),
    };
    super::run(paths, port)?;
    Ok(ExitCode::SUCCESS)
}

fn run_enable(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let mut configure_desktop = false;
    let mut explicit_port: Option<u16> = None;
    let mut i = 0;
    while i < args.len() {
        match args[i] {
            "--configure-t3-desktop" => {
                configure_desktop = true;
                i += 1;
            }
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
                    "unknown option {other:?} for `mxtp t3-overlay enable`\n{T3_OVERLAY_USAGE}"
                ));
            }
        }
    }

    match std::fs::symlink_metadata(&paths.config) {
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return Err(
                "Pair this machine with Mixtape first (mxtp pair) before turning on the T3 Code overlay."
                    .to_owned(),
            );
        }
        Err(e) => {
            return Err(format!("can't inspect {}: {e}", paths.config.display()));
        }
    }

    let t3_cfg = T3Config::update(&paths.config, |c| {
        c.overlay = true;
        if let Some(p) = explicit_port {
            c.overlay_port = p;
        }
    })?;
    let port = t3_cfg.overlay_port;
    let url = overlay_url(port);

    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key)?;
    let fingerprint = identity.fingerprint().to_owned();
    let public_key = identity.public_key_b64url().to_owned();

    install_and_start_service(&paths.home)?;

    let desktop_outcome = if configure_desktop {
        Some(configure_t3_desktop(&paths.home, port, &public_key)?)
    } else {
        None
    };

    println!("Enabled T3 Code Mixtape overlay.");
    println!("Listening URL: {url}");
    println!("Frontend fingerprint: {fingerprint}");
    if !paths.home.join(".local/bin/mxtp").exists() {
        println!(
            "Note: ~/.local/bin/mxtp was not found; install mxtp there so the background service can launch it."
        );
    }
    match desktop_outcome {
        Some(ConfigureDesktopOutcome::AlreadyConfigured) => {
            println!("T3 Code Desktop is already configured for this overlay.");
            println!("Reload T3 Code to see the Mixtape pill.");
        }
        Some(ConfigureDesktopOutcome::Updated { backup_created }) => {
            if backup_created {
                println!(
                    "Saved backup to ~/{T3_DESKTOP_SETTINGS_BACKUP_REL} and configured ~/{T3_DESKTOP_SETTINGS_REL}."
                );
            } else {
                println!("Configured ~/{T3_DESKTOP_SETTINGS_REL}.");
            }
            println!("Reload T3 Code to see the Mixtape pill.");
        }
        None => {
            println!(
                "In T3 Code, open View → Use Custom Frontend…, paste {url}, compare the fingerprint above, and choose Trust and Use (or re-run with --configure-t3-desktop)."
            );
        }
    }
    Ok(ExitCode::SUCCESS)
}

fn run_disable(paths: &Paths) -> Result<ExitCode, String> {
    let outcome = disable_t3_overlay_with(paths, stop_and_remove_service)?;

    if outcome.kept_shared_service {
        println!(
            "Disabled T3 Code Mixtape overlay. Kept the shared local overlay service running because Herdr Desktop overlay is still enabled."
        );
    } else {
        println!("Disabled T3 Code Mixtape overlay and stopped its background service.");
    }
    match outcome.desktop_outcome {
        UnconfigureDesktopOutcome::Removed => {
            println!("Removed Mixtape's customFrontend entry from ~/{T3_DESKTOP_SETTINGS_REL}.");
            println!("Reload T3 Code to return to the stock frontend.");
        }
        UnconfigureDesktopOutcome::PreservedOther(other) => {
            println!(
                "Left customFrontend in ~/{T3_DESKTOP_SETTINGS_REL} untouched because it points to another server ({other})."
            );
        }
        UnconfigureDesktopOutcome::NotPresent | UnconfigureDesktopOutcome::NotConfigured => {}
    }
    Ok(ExitCode::SUCCESS)
}

/// Outcome of disabling T3 Code overlay (exported for coexistence tests).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DisableT3Outcome {
    pub kept_shared_service: bool,
    pub desktop_outcome: UnconfigureDesktopOutcome,
}

/// Disables T3 Code overlay while keeping the shared local overlay service running if Herdr
/// Desktop overlay is still enabled.
///
/// # Errors
/// If updating `client.toml`, unconfiguring T3 desktop settings, or stopping the service fails.
pub fn disable_t3_overlay_with<F>(
    paths: &Paths,
    stop_service: F,
) -> Result<DisableT3Outcome, String>
where
    F: FnOnce(&Path) -> Result<(), String>,
{
    let current_cfg = T3Config::load(&paths.config).unwrap_or_default();
    let existing_pub = OverlayIdentity::load_existing_public(&paths.t3_overlay_key)
        .ok()
        .flatten()
        .map(|(pk, _)| pk);

    let kept_shared_service = crate::herdr_overlay::is_enabled(paths);
    if !kept_shared_service {
        stop_service(&paths.home)?;
    }

    T3Config::update(&paths.config, |c| {
        c.overlay = false;
    })?;

    let desktop_outcome = unconfigure_t3_desktop(
        &paths.home,
        current_cfg.overlay_port,
        existing_pub.as_deref(),
    )?;

    Ok(DisableT3Outcome {
        kept_shared_service,
        desktop_outcome,
    })
}

fn run_status(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let as_json = match args {
        [] => false,
        ["--json"] => true,
        _ => return Err("usage: mxtp t3-overlay status [--json]".to_owned()),
    };
    let status = collect_status(paths);
    if as_json {
        let rendered = serde_json::to_string_pretty(&status).map_err(|e| e.to_string())?;
        println!("{rendered}");
    } else {
        println!(
            "T3 Code detected: {}",
            if status.t3_detected {
                "yes (~/.t3/userdata)"
            } else {
                "no"
            }
        );
        println!(
            "Overlay enabled: {}",
            if status.enabled {
                "yes (client.toml)"
            } else {
                "no"
            }
        );
        println!(
            "Service: {}{}",
            status.service.as_str(),
            if status.listening { " (listening)" } else { "" }
        );
        println!("Listening URL: {}", status.url);
        println!(
            "Fingerprint: {}",
            status.fingerprint.as_deref().unwrap_or("not generated yet")
        );
        println!(
            "T3 Code Desktop configured: {}",
            if status.desktop_configured {
                "yes"
            } else {
                "no"
            }
        );
    }
    Ok(ExitCode::SUCCESS)
}

/// Parses a validated non-zero TCP port.
///
/// # Errors
/// If `raw` is not an integer in `1..=65535`.
pub fn parse_overlay_port(raw: &str) -> Result<u16, String> {
    raw.parse::<u16>()
        .ok()
        .filter(|&p| p > 0)
        .ok_or_else(|| format!("invalid --port {raw:?}: expected a port between 1 and 65535"))
}

/// Loopback overlay URL for `port`.
#[must_use]
pub fn overlay_url(port: u16) -> String {
    format!("http://127.0.0.1:{port}")
}

/// Whether T3 Code Desktop's userdata folder (`~/.t3/userdata`) exists for `home`.
#[must_use]
pub fn is_t3_detected(home: &Path) -> bool {
    home.join(T3_USERDATA_REL).is_dir()
}

/// Gathers read-only status for `mxtp t3-overlay status [--json]`.
#[must_use]
pub fn collect_status(paths: &Paths) -> OverlayStatus {
    let t3_cfg = T3Config::load(&paths.config).unwrap_or_default();
    let port = t3_cfg.overlay_port;
    let url = overlay_url(port);
    let key_info = OverlayIdentity::load_existing_public(&paths.t3_overlay_key)
        .ok()
        .flatten();
    let public_key = key_info.as_ref().map(|(pk, _)| pk.as_str());
    let fingerprint = key_info.as_ref().map(|(_, fp)| fp.clone());
    let (service_installed, service) = probe_service(&paths.home);
    let listening = is_loopback_listening(port);
    let desktop_configured = is_t3_desktop_configured(&paths.home, port, public_key);

    OverlayStatus {
        t3_detected: is_t3_detected(&paths.home),
        enabled: t3_cfg.overlay,
        service,
        service_installed,
        listening,
        port,
        url,
        fingerprint,
        desktop_configured,
    }
}

pub(crate) fn is_loopback_listening(port: u16) -> bool {
    let addr = SocketAddr::from(([127, 0, 0, 1], port));
    TcpStream::connect_timeout(&addr, Duration::from_millis(150)).is_ok()
}

// ---------------------------------------------------------------- desktop-settings.json

fn reject_symlink_dir(path: &Path) -> Result<(), String> {
    match std::fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.file_type().is_symlink() {
                return Err(format!(
                    "{} is a symlink; refusing to modify T3 Code Desktop settings",
                    path.display()
                ));
            }
            if !meta.file_type().is_dir() {
                return Err(format!(
                    "{} is not a directory; refusing to modify T3 Code Desktop settings",
                    path.display()
                ));
            }
            Ok(())
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(format!("couldn't inspect {}: {e}", path.display())),
    }
}

fn reject_symlink_file(path: &Path) -> Result<bool, String> {
    match std::fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.file_type().is_symlink() {
                return Err(format!(
                    "{} is a symlink; refusing to modify it",
                    path.display()
                ));
            }
            if !meta.file_type().is_file() {
                return Err(format!(
                    "{} is not a regular file; refusing to modify it",
                    path.display()
                ));
            }
            Ok(true)
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(false),
        Err(e) => Err(format!("couldn't inspect {}: {e}", path.display())),
    }
}

/// Atomically sets ONLY `"customFrontend"` in `~/.t3/userdata/desktop-settings.json`,
/// creating `{}` if missing, refusing symlinks, creating a one-time `.mixtape-backup`
/// before first edit, and preserving all other keys verbatim.
///
/// # Errors
/// If any target path is a symlink or non-regular file, if existing JSON is malformed or not
/// an object, or if writing fails.
pub fn configure_t3_desktop(
    home: &Path,
    port: u16,
    public_key_b64url: &str,
) -> Result<ConfigureDesktopOutcome, String> {
    let t3_dir = home.join(".t3");
    let userdata_dir = home.join(T3_USERDATA_REL);
    let settings_path = home.join(T3_DESKTOP_SETTINGS_REL);
    let backup_path = home.join(T3_DESKTOP_SETTINGS_BACKUP_REL);

    reject_symlink_dir(&t3_dir)?;
    reject_symlink_dir(&userdata_dir)?;
    let existed = reject_symlink_file(&settings_path)?;

    let desired_cf = json!({
        "server": overlay_url(port),
        "publicKey": public_key_b64url,
    });

    let (mut map, original_bytes) = if existed {
        let bytes = std::fs::read(&settings_path)
            .map_err(|e| format!("couldn't read {}: {e}", settings_path.display()))?;
        let value: Value = serde_json::from_slice(&bytes)
            .map_err(|e| format!("{} isn't valid JSON: {e}", settings_path.display()))?;
        let obj = value.as_object().cloned().ok_or_else(|| {
            format!(
                "{} must contain a top-level JSON object",
                settings_path.display()
            )
        })?;
        if obj.get("customFrontend") == Some(&desired_cf) {
            return Ok(ConfigureDesktopOutcome::AlreadyConfigured);
        }
        (obj, Some(bytes))
    } else {
        std::fs::create_dir_all(&userdata_dir)
            .map_err(|e| format!("couldn't create {}: {e}", userdata_dir.display()))?;
        (Map::new(), None)
    };

    let mut backup_created = false;
    if let Some(orig) = original_bytes {
        let backup_exists = reject_symlink_file(&backup_path)?;
        if !backup_exists {
            fsx::write_atomic(&backup_path, &orig, None)
                .map_err(|e| format!("couldn't write backup {}: {e}", backup_path.display()))?;
            backup_created = true;
        }
    }

    map.insert("customFrontend".to_owned(), desired_cf);
    let mut rendered = serde_json::to_vec_pretty(&Value::Object(map)).map_err(|e| e.to_string())?;
    rendered.push(b'\n');

    // Re-check immediately before atomic rename so a symlink cannot slip in.
    let _ = reject_symlink_file(&settings_path)?;
    fsx::write_atomic(&settings_path, &rendered, None)
        .map_err(|e| format!("couldn't write {}: {e}", settings_path.display()))?;

    Ok(ConfigureDesktopOutcome::Updated { backup_created })
}

/// Returns whether a `"customFrontend"` value points at Mixtape's loopback overlay.
fn custom_frontend_matches_mixtape(
    cf: &Value,
    port: u16,
    overlay_public_key: Option<&str>,
) -> bool {
    let Some(obj) = cf.as_object() else {
        return false;
    };
    let Some(server) = obj.get("server").and_then(Value::as_str) else {
        return false;
    };
    let normalized = server.trim_end_matches('/');
    if normalized == overlay_url(port) {
        return true;
    }
    // Also match if the user changed `overlay_port` after configuring, provided it is still
    // a loopback 127.0.0.1 URL carrying Mixtape's exact ML-DSA-44 public key.
    if normalized.starts_with("http://127.0.0.1:")
        && let Some(our_pk) = overlay_public_key
        && obj.get("publicKey").and_then(Value::as_str) == Some(our_pk)
    {
        return true;
    }
    false
}

/// Removes ONLY `"customFrontend"` from `~/.t3/userdata/desktop-settings.json` when its
/// `"server"` matches Mixtape's loopback overlay URL, leaving every other setting and any
/// third-party custom frontend untouched.
///
/// # Errors
/// If the target file or parent directory is a symlink, or if `desktop-settings.json` is
/// malformed JSON or cannot be written.
pub fn unconfigure_t3_desktop(
    home: &Path,
    port: u16,
    overlay_public_key: Option<&str>,
) -> Result<UnconfigureDesktopOutcome, String> {
    let t3_dir = home.join(".t3");
    let userdata_dir = home.join(T3_USERDATA_REL);
    let settings_path = home.join(T3_DESKTOP_SETTINGS_REL);

    reject_symlink_dir(&t3_dir)?;
    reject_symlink_dir(&userdata_dir)?;
    if !reject_symlink_file(&settings_path)? {
        return Ok(UnconfigureDesktopOutcome::NotPresent);
    }

    let bytes = std::fs::read(&settings_path)
        .map_err(|e| format!("couldn't read {}: {e}", settings_path.display()))?;
    let value: Value = serde_json::from_slice(&bytes)
        .map_err(|e| format!("{} isn't valid JSON: {e}", settings_path.display()))?;
    let mut map = value.as_object().cloned().ok_or_else(|| {
        format!(
            "{} must contain a top-level JSON object",
            settings_path.display()
        )
    })?;

    let Some(cf) = map.get("customFrontend") else {
        return Ok(UnconfigureDesktopOutcome::NotConfigured);
    };

    if !custom_frontend_matches_mixtape(cf, port, overlay_public_key) {
        let other = cf
            .get("server")
            .and_then(Value::as_str)
            .unwrap_or("unknown")
            .to_owned();
        return Ok(UnconfigureDesktopOutcome::PreservedOther(other));
    }

    map.remove("customFrontend");
    let mut rendered = serde_json::to_vec_pretty(&Value::Object(map)).map_err(|e| e.to_string())?;
    rendered.push(b'\n');

    let _ = reject_symlink_file(&settings_path)?;
    fsx::write_atomic(&settings_path, &rendered, None)
        .map_err(|e| format!("couldn't write {}: {e}", settings_path.display()))?;
    Ok(UnconfigureDesktopOutcome::Removed)
}

/// Read-only check for whether `~/.t3/userdata/desktop-settings.json` currently points
/// T3 Code Desktop at Mixtape's overlay URL (and public key when present).
#[must_use]
pub fn is_t3_desktop_configured(home: &Path, port: u16, overlay_public_key: Option<&str>) -> bool {
    let settings_path = home.join(T3_DESKTOP_SETTINGS_REL);
    let Ok(meta) = std::fs::symlink_metadata(&settings_path) else {
        return false;
    };
    if meta.file_type().is_symlink() || !meta.file_type().is_file() {
        return false;
    }
    let Ok(bytes) = std::fs::read(&settings_path) else {
        return false;
    };
    let Ok(value) = serde_json::from_slice::<Value>(&bytes) else {
        return false;
    };
    let Some(cf) = value.as_object().and_then(|m| m.get("customFrontend")) else {
        return false;
    };
    let Some(obj) = cf.as_object() else {
        return false;
    };
    let Some(server) = obj.get("server").and_then(Value::as_str) else {
        return false;
    };
    if server.trim_end_matches('/') != overlay_url(port) {
        return false;
    }
    match overlay_public_key {
        Some(pk) => obj.get("publicKey").and_then(Value::as_str) == Some(pk),
        None => false,
    }
}

// ---------------------------------------------------------------- user services

/// Renders the Linux systemd user unit (`~/.config/systemd/user/mxtp-t3-overlay.service`).
#[must_use]
pub fn render_systemd_unit() -> String {
    "\
# Mixtape T3 Code overlay proxy (managed by `mxtp t3-overlay enable|disable`).
# Runs on loopback (127.0.0.1) and reads its port from ~/.config/mixtape/client.toml.
[Unit]
Description=Mixtape T3 Code overlay proxy

[Service]
Type=simple
ExecStart=\"%h/.local/bin/mxtp\" t3-overlay
Restart=on-failure
RestartSec=3
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
LockPersonality=yes
RestrictRealtime=yes
ProtectKernelTunables=yes
SystemCallArchitectures=native

[Install]
WantedBy=default.target
"
    .to_owned()
}

/// Renders the macOS launchd agent plist (`~/Library/LaunchAgents/dev.mxtp.t3-overlay.plist`).
///
/// # Errors
/// If `home` is not valid UTF-8 or contains ASCII control characters.
pub fn render_launchd_plist(home: &Path) -> Result<String, String> {
    let raw = home
        .to_str()
        .ok_or_else(|| format!("{} isn't valid UTF-8", home.display()))?;
    if raw.chars().any(char::is_control) {
        return Err(format!("{} contains control characters", home.display()));
    }
    let home_xml = xml_escape(raw.trim_end_matches('/'));
    Ok(format!(
        "\
<?xml version=\"1.0\" encoding=\"UTF-8\"?>
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">
<!-- Mixtape T3 Code overlay proxy (managed by `mxtp t3-overlay enable|disable`). -->
<plist version=\"1.0\">
<dict>
  <key>Label</key>
  <string>{LAUNCHD_LABEL}</string>
  <key>ProgramArguments</key>
  <array>
    <string>{home_xml}/.local/bin/mxtp</string>
    <string>t3-overlay</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>{home_xml}</string>
    <key>PATH</key>
    <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>5</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>{home_xml}/Library/Logs/mxtp-t3-overlay.log</string>
  <key>StandardErrorPath</key>
  <string>{home_xml}/Library/Logs/mxtp-t3-overlay.log</string>
</dict>
</plist>
"
    ))
}

fn xml_escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for ch in s.chars() {
        match ch {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&apos;"),
            c => out.push(c),
        }
    }
    out
}

/// Path to the Linux systemd user unit file for `home`.
///
/// Only consults `XDG_CONFIG_HOME` when `home` matches the process's `$HOME` so isolated
/// test homes (`Paths::new(tmp)`) never leak into the user's real config directory.
#[must_use]
pub fn systemd_unit_path(home: &Path) -> PathBuf {
    let config_root = if std::env::var_os("HOME").is_some_and(|h| Path::new(&h) == home) {
        std::env::var_os("XDG_CONFIG_HOME")
            .map(PathBuf::from)
            .filter(|p| p.is_absolute())
            .unwrap_or_else(|| home.join(".config"))
    } else {
        home.join(".config")
    };
    config_root.join("systemd/user").join(SYSTEMD_UNIT_NAME)
}

/// Path to the macOS launchd plist file for `home`.
#[must_use]
pub fn launchd_plist_path(home: &Path) -> PathBuf {
    home.join("Library/LaunchAgents").join(LAUNCHD_PLIST_NAME)
}

fn run_cmd(program: &str, args: &[&str]) -> Result<String, String> {
    let out = Command::new(program)
        .args(args)
        .output()
        .map_err(|e| format!("couldn't run `{program} {}`: {e}", args.join(" ")))?;
    let stdout = String::from_utf8_lossy(&out.stdout).trim().to_owned();
    let stderr = String::from_utf8_lossy(&out.stderr).trim().to_owned();
    if out.status.success() {
        Ok(stdout)
    } else {
        let detail = if stderr.is_empty() { stdout } else { stderr };
        Err(format!("`{program} {}` failed: {detail}", args.join(" ")))
    }
}

fn current_uid() -> Result<String, String> {
    let uid = run_cmd("id", &["-u"])?;
    if uid.is_empty() || !uid.bytes().all(|b| b.is_ascii_digit()) {
        return Err(format!("unexpected uid from `id -u`: {uid:?}"));
    }
    Ok(uid)
}

const FOREGROUND_FALLBACK_HINT: &str = "If no user service manager is available in this session, run `mxtp t3-overlay` directly in the foreground.";

fn with_foreground_hint(mut err: String) -> String {
    err.push_str(". ");
    err.push_str(FOREGROUND_FALLBACK_HINT);
    err
}

/// Ensures the shared local overlay service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`)
/// is installed and active. When `restart_if_active` is `false` and the service is already
/// installed and active, leaves the running daemon undisturbed.
///
/// # Errors
/// If writing the service definition or invoking the user service manager fails.
pub(crate) fn ensure_shared_service_running(
    home: &Path,
    restart_if_active: bool,
) -> Result<(), String> {
    if !restart_if_active && matches!(probe_service(home), (true, ServiceStatus::Active)) {
        return Ok(());
    }
    install_and_start_service(home)
}

fn install_and_start_service(home: &Path) -> Result<(), String> {
    if cfg!(target_os = "macos") {
        let plist_path = launchd_plist_path(home);
        let plist = render_launchd_plist(home)?;
        if let Some(dir) = plist_path.parent() {
            std::fs::create_dir_all(dir)
                .map_err(|e| format!("couldn't create {}: {e}", dir.display()))?;
        }
        let logs_dir = home.join("Library/Logs");
        let _ = std::fs::create_dir_all(&logs_dir);
        let _ = reject_symlink_file(&plist_path)?;
        fsx::write_atomic(&plist_path, plist.as_bytes(), Some(0o644))
            .map_err(|e| format!("couldn't write {}: {e}", plist_path.display()))?;

        let uid = current_uid().map_err(with_foreground_hint)?;
        let plist_str = plist_path
            .to_str()
            .ok_or_else(|| format!("{} isn't valid UTF-8", plist_path.display()))?;
        for domain in ["gui", "user"] {
            let target = format!("{domain}/{uid}/{LAUNCHD_LABEL}");
            let _ = run_cmd("launchctl", &["bootout", &target]);
        }
        let gui = format!("gui/{uid}");
        let user = format!("user/{uid}");
        let bootstrapped_domain = if run_cmd("launchctl", &["bootstrap", &gui, plist_str]).is_ok() {
            gui
        } else {
            run_cmd("launchctl", &["bootstrap", &user, plist_str]).map_err(with_foreground_hint)?;
            user
        };
        let target = format!("{bootstrapped_domain}/{LAUNCHD_LABEL}");
        let _ = run_cmd("launchctl", &["kickstart", "-k", &target]);
        Ok(())
    } else {
        let unit_path = systemd_unit_path(home);
        let was_active = run_cmd("systemctl", &["--user", "is-active", SYSTEMD_UNIT_NAME])
            .is_ok_and(|s| matches!(s.as_str(), "active" | "activating" | "reloading"));

        if let Some(dir) = unit_path.parent() {
            std::fs::create_dir_all(dir)
                .map_err(|e| format!("couldn't create {}: {e}", dir.display()))?;
        }
        let _ = reject_symlink_file(&unit_path)?;
        fsx::write_atomic(&unit_path, render_systemd_unit().as_bytes(), Some(0o644))
            .map_err(|e| format!("couldn't write {}: {e}", unit_path.display()))?;

        run_cmd("systemctl", &["--user", "daemon-reload"]).map_err(with_foreground_hint)?;
        run_cmd(
            "systemctl",
            &["--user", "enable", "--now", SYSTEMD_UNIT_NAME],
        )
        .map_err(with_foreground_hint)?;
        if was_active {
            run_cmd("systemctl", &["--user", "restart", SYSTEMD_UNIT_NAME])
                .map_err(with_foreground_hint)?;
        }
        Ok(())
    }
}

pub(crate) fn stop_and_remove_service(home: &Path) -> Result<(), String> {
    if cfg!(target_os = "macos") {
        if let Ok(uid) = current_uid() {
            for domain in ["gui", "user"] {
                let target = format!("{domain}/{uid}/{LAUNCHD_LABEL}");
                let _ = run_cmd("launchctl", &["bootout", &target]);
            }
        }
        let plist_path = launchd_plist_path(home);
        if reject_symlink_file(&plist_path)? {
            std::fs::remove_file(&plist_path)
                .map_err(|e| format!("couldn't remove {}: {e}", plist_path.display()))?;
        }
        Ok(())
    } else {
        let _ = run_cmd(
            "systemctl",
            &["--user", "disable", "--now", SYSTEMD_UNIT_NAME],
        );
        let unit_path = systemd_unit_path(home);
        if reject_symlink_file(&unit_path)? {
            std::fs::remove_file(&unit_path)
                .map_err(|e| format!("couldn't remove {}: {e}", unit_path.display()))?;
        }
        let _ = run_cmd("systemctl", &["--user", "daemon-reload"]);
        Ok(())
    }
}

pub(crate) fn probe_service(home: &Path) -> (bool, ServiceStatus) {
    if cfg!(target_os = "macos") {
        let installed = launchd_plist_path(home).exists();
        if !installed {
            return (false, ServiceStatus::Stopped);
        }
        let Ok(uid) = current_uid() else {
            return (true, ServiceStatus::Stopped);
        };
        for domain in ["gui", "user"] {
            let target = format!("{domain}/{uid}/{LAUNCHD_LABEL}");
            if let Ok(out) = run_cmd("launchctl", &["print", &target])
                && out.contains("state = running")
            {
                return (true, ServiceStatus::Active);
            }
        }
        (true, ServiceStatus::Stopped)
    } else {
        let installed = systemd_unit_path(home).exists();
        if !installed {
            return (false, ServiceStatus::Stopped);
        }
        let active =
            run_cmd("systemctl", &["--user", "is-active", SYSTEMD_UNIT_NAME]).is_ok_and(|s| {
                matches!(
                    s.as_str(),
                    "active" | "activating" | "reloading" | "refreshing"
                )
            });
        (
            true,
            if active {
                ServiceStatus::Active
            } else {
                ServiceStatus::Stopped
            },
        )
    }
}

/// Outcome of attempting to restart the `mxtp-t3-overlay` user service after a self-update.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ServiceRestartOutcome {
    /// The service was already active and was asked to restart onto the new binary.
    Restarted,
    /// The service is not installed or not currently active; nothing was started.
    NotActive,
    /// The service manager was unavailable or returned a non-fatal error.
    Unavailable,
}

fn run_cmd_raw(program: &str, args: &[&str]) -> std::io::Result<(Option<i32>, String, String)> {
    let out = Command::new(program).args(args).output()?;
    let stdout = String::from_utf8_lossy(&out.stdout).trim().to_owned();
    let stderr = String::from_utf8_lossy(&out.stderr).trim().to_owned();
    Ok((out.status.code(), stdout, stderr))
}

/// Best-effort, non-fatal restart of the `mxtp-t3-overlay` background service ONLY when its
/// user service unit/plist is installed under `home` and the service is already active (never
/// starts a disabled or stopped service, and never spawns `systemctl`/`launchctl` when no
/// unit/plist exists under `home`).
///
/// Called by `self_update` once `~/.local/lib/mixtape/current` has been atomically swapped and
/// verified so a long-running overlay proxy reloads into the newly installed `mxtp` build.
#[must_use]
pub fn restart_overlay_service_if_active(home: &Path) -> ServiceRestartOutcome {
    restart_overlay_service_if_active_with(home, run_cmd_raw)
}

fn restart_overlay_service_if_active_with<F>(home: &Path, run: F) -> ServiceRestartOutcome
where
    F: FnMut(&str, &[&str]) -> std::io::Result<(Option<i32>, String, String)>,
{
    if cfg!(target_os = "macos") {
        if !launchd_plist_path(home).exists() {
            return ServiceRestartOutcome::NotActive;
        }
        restart_launchd_with(run)
    } else {
        if !systemd_unit_path(home).exists() {
            return ServiceRestartOutcome::NotActive;
        }
        restart_systemd_with(run)
    }
}

fn restart_systemd_with<F>(mut run: F) -> ServiceRestartOutcome
where
    F: FnMut(&str, &[&str]) -> std::io::Result<(Option<i32>, String, String)>,
{
    match run(
        "systemctl",
        &["--user", "is-active", "--quiet", SYSTEMD_UNIT_NAME],
    ) {
        Ok((Some(0), _, _)) => {}
        // systemd exit codes: 3 = inactive/dead/activating, 4 = unit not found.
        Ok((Some(3 | 4), _, _)) => return ServiceRestartOutcome::NotActive,
        // Missing `systemctl` or unreachable user bus (e.g. exit 1 in containers/headless).
        Ok(_) | Err(_) => return ServiceRestartOutcome::Unavailable,
    }

    match run(
        "systemctl",
        &["--user", "try-restart", "--no-block", SYSTEMD_UNIT_NAME],
    ) {
        Ok((Some(0), _, _)) => ServiceRestartOutcome::Restarted,
        Ok((code, stdout, stderr)) => {
            let detail = if stderr.is_empty() { stdout } else { stderr };
            eprintln!(
                "mxtp: couldn't restart {SYSTEMD_UNIT_NAME} after self-update (exit {code:?}): {detail}"
            );
            ServiceRestartOutcome::Unavailable
        }
        Err(e) => {
            eprintln!("mxtp: couldn't restart {SYSTEMD_UNIT_NAME} after self-update: {e}");
            ServiceRestartOutcome::Unavailable
        }
    }
}

fn restart_launchd_with<F>(mut run: F) -> ServiceRestartOutcome
where
    F: FnMut(&str, &[&str]) -> std::io::Result<(Option<i32>, String, String)>,
{
    let uid = match run("id", &["-u"]) {
        Ok((Some(0), out, _)) if !out.is_empty() && out.bytes().all(|b| b.is_ascii_digit()) => out,
        _ => return ServiceRestartOutcome::Unavailable,
    };

    let mut saw_launchctl = false;
    for domain in ["gui", "user"] {
        let target = format!("{domain}/{uid}/{LAUNCHD_LABEL}");
        match run("launchctl", &["print", &target]) {
            Ok((Some(0), out, _)) => {
                saw_launchctl = true;
                if out.contains("state = running") {
                    return match run("launchctl", &["kickstart", "-k", &target]) {
                        Ok((Some(0), _, _)) => ServiceRestartOutcome::Restarted,
                        Ok((code, stdout, stderr)) => {
                            let detail = if stderr.is_empty() { stdout } else { stderr };
                            eprintln!(
                                "mxtp: couldn't restart {LAUNCHD_LABEL} after self-update (exit {code:?}): {detail}"
                            );
                            ServiceRestartOutcome::Unavailable
                        }
                        Err(e) => {
                            eprintln!(
                                "mxtp: couldn't restart {LAUNCHD_LABEL} after self-update: {e}"
                            );
                            ServiceRestartOutcome::Unavailable
                        }
                    };
                }
            }
            Ok(_) => {
                saw_launchctl = true;
            }
            Err(_) => return ServiceRestartOutcome::Unavailable,
        }
    }

    if saw_launchctl {
        ServiceRestartOutcome::NotActive
    } else {
        ServiceRestartOutcome::Unavailable
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn desktop_settings_configure_creates_missing_file_and_is_idempotent() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let pk = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";

        let out = configure_t3_desktop(home, 47391, pk).unwrap();
        assert_eq!(
            out,
            ConfigureDesktopOutcome::Updated {
                backup_created: false
            }
        );

        let settings_path = home.join(T3_DESKTOP_SETTINGS_REL);
        let backup_path = home.join(T3_DESKTOP_SETTINGS_BACKUP_REL);
        assert!(settings_path.is_file());
        assert!(!backup_path.exists());

        let parsed: Value =
            serde_json::from_slice(&std::fs::read(&settings_path).unwrap()).unwrap();
        assert_eq!(
            parsed,
            json!({
                "customFrontend": {
                    "server": "http://127.0.0.1:47391",
                    "publicKey": pk
                }
            })
        );
        assert!(is_t3_desktop_configured(home, 47391, Some(pk)));
        assert!(!is_t3_desktop_configured(home, 47391, Some("other-key")));
        assert!(!is_t3_desktop_configured(home, 48000, Some(pk)));

        // Second call is a no-op.
        let again = configure_t3_desktop(home, 47391, pk).unwrap();
        assert_eq!(again, ConfigureDesktopOutcome::AlreadyConfigured);
    }

    #[test]
    fn desktop_settings_configure_preserves_all_other_keys_and_writes_one_time_backup() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let settings_path = home.join(T3_DESKTOP_SETTINGS_REL);
        let backup_path = home.join(T3_DESKTOP_SETTINGS_BACKUP_REL);
        std::fs::create_dir_all(settings_path.parent().unwrap()).unwrap();
        let original = r#"{
  "theme": "mixtape-dark",
  "windowBounds": { "width": 1440, "height": 900 },
  "autoUpdate": true
}
"#;
        std::fs::write(&settings_path, original).unwrap();

        let pk1 = "KEY_ONE_B64URL";
        let out = configure_t3_desktop(home, 47391, pk1).unwrap();
        assert_eq!(
            out,
            ConfigureDesktopOutcome::Updated {
                backup_created: true
            }
        );
        assert_eq!(std::fs::read_to_string(&backup_path).unwrap(), original);

        let parsed: Value =
            serde_json::from_slice(&std::fs::read(&settings_path).unwrap()).unwrap();
        assert_eq!(parsed["theme"], "mixtape-dark");
        assert_eq!(parsed["windowBounds"]["width"], 1440);
        assert_eq!(parsed["autoUpdate"], true);
        assert_eq!(
            parsed["customFrontend"],
            json!({
                "server": "http://127.0.0.1:47391",
                "publicKey": pk1
            })
        );

        // Re-configuring on a new port does NOT overwrite the one-time backup.
        let out2 = configure_t3_desktop(home, 48000, pk1).unwrap();
        assert_eq!(
            out2,
            ConfigureDesktopOutcome::Updated {
                backup_created: false
            }
        );
        assert_eq!(std::fs::read_to_string(&backup_path).unwrap(), original);
        let parsed2: Value =
            serde_json::from_slice(&std::fs::read(&settings_path).unwrap()).unwrap();
        assert_eq!(
            parsed2["customFrontend"]["server"],
            "http://127.0.0.1:48000"
        );
        assert_eq!(parsed2["theme"], "mixtape-dark");
    }

    #[test]
    fn desktop_settings_refuses_symlinks_for_file_and_parent_dir() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let userdata = home.join(T3_USERDATA_REL);
        std::fs::create_dir_all(&userdata).unwrap();

        let outside = tmp.path().join("outside.json");
        std::fs::write(&outside, "{}\n").unwrap();
        let link = home.join(T3_DESKTOP_SETTINGS_REL);
        std::os::unix::fs::symlink(&outside, &link).unwrap();

        let err = configure_t3_desktop(home, 47391, "pk").unwrap_err();
        assert!(err.contains("symlink"), "{err}");
        let err = unconfigure_t3_desktop(home, 47391, Some("pk")).unwrap_err();
        assert!(err.contains("symlink"), "{err}");
        assert!(!is_t3_desktop_configured(home, 47391, Some("pk")));

        // Symlinked userdata dir is also refused.
        let tmp2 = tempfile::tempdir().unwrap();
        let home2 = tmp2.path().join("home");
        std::fs::create_dir_all(home2.join(".t3")).unwrap();
        let real_dir = tmp2.path().join("real-userdata");
        std::fs::create_dir_all(&real_dir).unwrap();
        std::os::unix::fs::symlink(&real_dir, home2.join(T3_USERDATA_REL)).unwrap();

        let err = configure_t3_desktop(&home2, 47391, "pk").unwrap_err();
        assert!(err.contains("symlink"), "{err}");
    }

    #[test]
    fn desktop_settings_disable_removes_mixtape_but_preserves_third_party_frontend() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let settings_path = home.join(T3_DESKTOP_SETTINGS_REL);
        std::fs::create_dir_all(settings_path.parent().unwrap()).unwrap();

        // Case 1: Mixtape's customFrontend is removed while other settings stay verbatim.
        std::fs::write(
            &settings_path,
            r#"{
  "theme": "mixtape-light",
  "customFrontend": {
    "server": "http://127.0.0.1:47391",
    "publicKey": "MIXTAPE_PK"
  },
  "fontSize": 14
}
"#,
        )
        .unwrap();
        let removed = unconfigure_t3_desktop(home, 47391, Some("MIXTAPE_PK")).unwrap();
        assert_eq!(removed, UnconfigureDesktopOutcome::Removed);
        let after: Value = serde_json::from_slice(&std::fs::read(&settings_path).unwrap()).unwrap();
        assert!(after.get("customFrontend").is_none());
        assert_eq!(after["theme"], "mixtape-light");
        assert_eq!(after["fontSize"], 14);

        // Case 2: Third-party customFrontend is NEVER touched.
        let third_party = r#"{
  "theme": "mixtape-light",
  "customFrontend": {
    "server": "http://127.0.0.1:5173",
    "publicKey": "OTHER_DEV_FRONTEND_PK"
  }
}
"#;
        std::fs::write(&settings_path, third_party).unwrap();
        let kept = unconfigure_t3_desktop(home, 47391, Some("MIXTAPE_PK")).unwrap();
        assert_eq!(
            kept,
            UnconfigureDesktopOutcome::PreservedOther("http://127.0.0.1:5173".to_owned())
        );
        assert_eq!(
            std::fs::read_to_string(&settings_path).unwrap(),
            third_party
        );
    }

    #[test]
    fn systemd_unit_and_launchd_plist_render_with_mxtp_naming() {
        let unit = render_systemd_unit();
        assert!(unit.contains("ExecStart=\"%h/.local/bin/mxtp\" t3-overlay"));
        assert!(unit.contains("Restart=on-failure"));
        assert!(!unit.contains("Restart=always"));
        assert!(unit.contains("ProtectSystem=strict"));
        assert!(unit.contains("NoNewPrivileges=yes"));
        assert!(unit.contains("WantedBy=default.target"));
        assert!(!unit.contains("mixtaped"));

        let plist = render_launchd_plist(Path::new("/Users/alice")).unwrap();
        assert!(plist.contains("<string>dev.mxtp.t3-overlay</string>"));
        assert!(plist.contains("<string>/Users/alice/.local/bin/mxtp</string>"));
        assert!(plist.contains("<string>t3-overlay</string>"));
        assert!(plist.contains("<key>KeepAlive</key>"));
        assert!(!plist.contains("mixtapeai"));

        // XML special characters in home path are safely escaped.
        let escaped = render_launchd_plist(Path::new("/Users/a&b<c>")).unwrap();
        assert!(escaped.contains("/Users/a&amp;b&lt;c&gt;/.local/bin/mxtp"));
    }

    #[test]
    fn enable_refuses_unpaired_machine_without_creating_client_toml() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let err = run_cli(&paths, &["enable"]).unwrap_err();
        assert_eq!(
            err,
            "Pair this machine with Mixtape first (mxtp pair) before turning on the T3 Code overlay."
        );
        assert!(!paths.config.exists());
    }

    #[test]
    fn systemd_unit_path_stays_isolated_for_non_process_home() {
        let tmp = tempfile::tempdir().unwrap();
        let unit = systemd_unit_path(tmp.path());
        assert_eq!(
            unit,
            tmp.path()
                .join(".config/systemd/user")
                .join(SYSTEMD_UNIT_NAME)
        );
    }

    #[test]
    fn overlay_status_serializes_cleanly_for_desktop_json_contract() {
        let status = OverlayStatus {
            t3_detected: true,
            enabled: true,
            service: ServiceStatus::Active,
            service_installed: true,
            listening: true,
            port: DEFAULT_T3_OVERLAY_PORT,
            url: "http://127.0.0.1:47391".to_owned(),
            fingerprint: Some("abcd 1234 ef56 7890 abcd 1234".to_owned()),
            desktop_configured: true,
        };
        let json_str = serde_json::to_string(&status).unwrap();
        let roundtrip: OverlayStatus = serde_json::from_str(&json_str).unwrap();
        assert_eq!(roundtrip, status);
        assert!(json_str.contains("\"service\":\"active\""), "{json_str}");
        assert!(json_str.contains("\"t3_detected\":true"), "{json_str}");
        assert!(
            json_str.contains("\"desktop_configured\":true"),
            "{json_str}"
        );
    }

    #[test]
    fn collect_status_is_read_only_and_detects_t3_and_desktop_config() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());

        // Nothing present yet: status does not create a key or client.toml.
        let s0 = collect_status(&paths);
        assert!(!s0.t3_detected);
        assert!(!s0.enabled);
        assert!(s0.fingerprint.is_none());
        assert!(!s0.desktop_configured);
        assert!(!paths.t3_overlay_key.exists());
        assert!(!paths.config.exists());

        // Create ~/.t3/userdata, enable in client.toml, create key, configure desktop settings.
        std::fs::create_dir_all(tmp.path().join(T3_USERDATA_REL)).unwrap();
        T3Config::update(&paths.config, |c| {
            c.overlay = true;
            c.overlay_port = 48999;
        })
        .unwrap();
        let id = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
        configure_t3_desktop(tmp.path(), 48999, id.public_key_b64url()).unwrap();

        let s1 = collect_status(&paths);
        assert!(s1.t3_detected);
        assert!(s1.enabled);
        assert_eq!(s1.port, 48999);
        assert_eq!(s1.url, "http://127.0.0.1:48999");
        assert_eq!(s1.fingerprint.as_deref(), Some(id.fingerprint()));
        assert!(s1.desktop_configured);
    }

    #[test]
    fn restart_systemd_restarts_only_when_active_and_ignores_errors() {
        // Active unit -> issues `try-restart --no-block` and returns Restarted.
        let mut calls: Vec<(String, Vec<String>)> = Vec::new();
        let out = restart_systemd_with(|prog, args| {
            calls.push((
                prog.to_owned(),
                args.iter().map(|s| (*s).to_owned()).collect(),
            ));
            Ok((Some(0), String::new(), String::new()))
        });
        assert_eq!(out, ServiceRestartOutcome::Restarted);
        assert_eq!(
            calls,
            vec![
                (
                    "systemctl".to_owned(),
                    vec![
                        "--user".to_owned(),
                        "is-active".to_owned(),
                        "--quiet".to_owned(),
                        SYSTEMD_UNIT_NAME.to_owned(),
                    ],
                ),
                (
                    "systemctl".to_owned(),
                    vec![
                        "--user".to_owned(),
                        "try-restart".to_owned(),
                        "--no-block".to_owned(),
                        SYSTEMD_UNIT_NAME.to_owned(),
                    ],
                ),
            ]
        );

        // Inactive (exit 3) or missing unit (exit 4) -> never calls try-restart.
        for exit_code in [3, 4] {
            let mut inactive_calls = Vec::new();
            let out = restart_systemd_with(|prog, args| {
                inactive_calls.push((prog.to_owned(), args.join(" ")));
                Ok((Some(exit_code), String::new(), String::new()))
            });
            assert_eq!(out, ServiceRestartOutcome::NotActive);
            assert_eq!(inactive_calls.len(), 1);
        }

        // No user D-Bus (exit 1) or missing systemctl binary -> Unavailable, never panics.
        let out = restart_systemd_with(|_, _| {
            Ok((
                Some(1),
                String::new(),
                "Failed to connect to user scope bus".to_owned(),
            ))
        });
        assert_eq!(out, ServiceRestartOutcome::Unavailable);

        let out = restart_systemd_with(|_, _| {
            Err(std::io::Error::new(
                std::io::ErrorKind::NotFound,
                "systemctl not found",
            ))
        });
        assert_eq!(out, ServiceRestartOutcome::Unavailable);

        // Active, but try-restart fails -> non-fatal Unavailable.
        let mut step = 0;
        let out = restart_systemd_with(|_, _| {
            step += 1;
            if step == 1 {
                Ok((Some(0), String::new(), String::new()))
            } else {
                Ok((Some(1), String::new(), "bus closed".to_owned()))
            }
        });
        assert_eq!(out, ServiceRestartOutcome::Unavailable);
    }

    #[test]
    fn restart_launchd_kickstarts_only_when_running_and_ignores_errors() {
        // Loaded and running under gui/<uid> -> kickstarts -k and returns Restarted.
        let mut calls: Vec<(String, Vec<String>)> = Vec::new();
        let out = restart_launchd_with(|prog, args| {
            calls.push((
                prog.to_owned(),
                args.iter().map(|s| (*s).to_owned()).collect(),
            ));
            match prog {
                "id" => Ok((Some(0), "501".to_owned(), String::new())),
                "launchctl" if args[0] == "print" => Ok((
                    Some(0),
                    "gui/501/dev.mxtp.t3-overlay = {\n\tstate = running\n}".to_owned(),
                    String::new(),
                )),
                "launchctl" if args[0] == "kickstart" => {
                    Ok((Some(0), String::new(), String::new()))
                }
                _ => unreachable!("unexpected command: {prog} {args:?}"),
            }
        });
        assert_eq!(out, ServiceRestartOutcome::Restarted);
        assert_eq!(
            calls,
            vec![
                ("id".to_owned(), vec!["-u".to_owned()]),
                (
                    "launchctl".to_owned(),
                    vec!["print".to_owned(), format!("gui/501/{LAUNCHD_LABEL}"),],
                ),
                (
                    "launchctl".to_owned(),
                    vec![
                        "kickstart".to_owned(),
                        "-k".to_owned(),
                        format!("gui/501/{LAUNCHD_LABEL}"),
                    ],
                ),
            ]
        );

        // Loaded but not running / not loaded -> never calls kickstart.
        let mut called_kickstart = false;
        let out = restart_launchd_with(|prog, args| match prog {
            "id" => Ok((Some(0), "501".to_owned(), String::new())),
            "launchctl" if args[0] == "print" => Ok((
                Some(113),
                String::new(),
                "Could not find service".to_owned(),
            )),
            "launchctl" if args[0] == "kickstart" => {
                called_kickstart = true;
                Ok((Some(0), String::new(), String::new()))
            }
            _ => unreachable!(),
        });
        assert_eq!(out, ServiceRestartOutcome::NotActive);
        assert!(!called_kickstart);

        // Missing launchctl -> Unavailable, non-fatal.
        let out = restart_launchd_with(|prog, _| match prog {
            "id" => Ok((Some(0), "501".to_owned(), String::new())),
            _ => Err(std::io::Error::new(
                std::io::ErrorKind::NotFound,
                "launchctl not found",
            )),
        });
        assert_eq!(out, ServiceRestartOutcome::Unavailable);
    }

    #[test]
    fn restart_overlay_service_skips_service_manager_when_unit_or_plist_missing() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();

        // No systemd unit / launchd plist under `home` -> never invokes service manager at all.
        let out = restart_overlay_service_if_active_with(home, |prog, args| {
            panic!(
                "must not spawn `{prog} {}` when service file is absent",
                args.join(" ")
            );
        });
        assert_eq!(out, ServiceRestartOutcome::NotActive);

        // Once the platform service definition exists under `home`, the runner IS invoked.
        let service_file = if cfg!(target_os = "macos") {
            launchd_plist_path(home)
        } else {
            systemd_unit_path(home)
        };
        std::fs::create_dir_all(service_file.parent().unwrap()).unwrap();
        std::fs::write(&service_file, b"unit").unwrap();

        let mut called = 0usize;
        let out = restart_overlay_service_if_active_with(home, |prog, args| {
            called += 1;
            match prog {
                "id" => Ok((Some(0), "501".to_owned(), String::new())),
                "launchctl" if args.first() == Some(&"print") => Ok((
                    Some(0),
                    "gui/501/dev.mxtp.t3-overlay = {\n\tstate = running\n}".to_owned(),
                    String::new(),
                )),
                _ => Ok((Some(0), String::new(), String::new())),
            }
        });
        assert_eq!(out, ServiceRestartOutcome::Restarted);
        assert!(
            called >= 2,
            "expected service-manager check + restart, got {called}"
        );
    }
}
