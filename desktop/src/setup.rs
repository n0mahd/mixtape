//! Setting up a new hub on this macOS or Linux machine: checking what is in place
//! (Tailscale, `mxtp`, its config and service), running the guided zero-terminal Hub wizard
//! (`mxtp hub init ...` -> systemd user service on Linux / launchd agent on macOS ->
//! `mxtp hub setup`), and opening the one-time setup link directly inside Mixtape Desktop
//! (the `"main"` webview never sees the one-time setup token).

use std::fmt;
use std::fs;
use std::net::{Ipv4Addr, SocketAddr, TcpStream};
use std::path::{Component, Path, PathBuf};
#[cfg(any(target_os = "linux", target_os = "macos"))]
use std::process::{Command, Stdio};
use std::time::Duration;
#[cfg(any(target_os = "linux", target_os = "macos"))]
use std::time::Instant;

use serde::{Deserialize, Deserializer, Serialize};
use zeroize::Zeroizing;

use crate::fs_util;
use crate::pairing::hub_origin;
use crate::process;
use crate::services::ServiceState;
use crate::status::{Files, PairingSnapshot};

/// The README's one-line installer; the hub's address goes after `--`.
const GET_SH: &str = "curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh | sh -s --";

/// The default hub port.
pub const DEFAULT_PORT: u16 = 7443;

/// Maximum bytes read from `~/.config/mixtape/hub.toml`.
const MAX_HUB_CONFIG_BYTES: u64 = 64 * 1024;
/// Maximum bytes read from `<state_dir>/passkeys.json`.
const MAX_PASSKEYS_BYTES: u64 = 512 * 1024;
/// Timeout for `mxtp hub pair-local`.
const LOCAL_PAIR_TIMEOUT: Duration = Duration::from_secs(60);
/// Timeout for the best-effort initial `mxtp run --summary` after local pairing.
const LOCAL_FIRST_RUN_TIMEOUT: Duration = Duration::from_secs(60);

/// Non-secret metadata for a local Mixtape Hub parsed from `~/.config/mixtape/hub.toml`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct LocalHubInfo {
    pub origin: String,
    pub config_path: PathBuf,
    pub state_root: PathBuf,
    pub state_dir: PathBuf,
    pub listen_port: u16,
}

/// Reachability mode selected in the guided Hub Setup Wizard (macOS & Linux).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum HubReachMode {
    /// Reachable across your tailnet via `tailscale serve`.
    Tailscale,
    /// Public HTTPS via a named Cloudflare Tunnel (no Tailscale required).
    Cloudflare,
    /// Loopback only (`http://localhost:7443`) on this computer.
    Local,
}

fn deserialize_zeroizing<'de, D>(deserializer: D) -> Result<Zeroizing<String>, D::Error>
where
    D: Deserializer<'de>,
{
    String::deserialize(deserializer).map(Zeroizing::new)
}

/// Request sent from the `"main"` webview to initialize and start a local Hub.
#[derive(Clone, Deserialize)]
pub struct HubInitRequest {
    pub mode: HubReachMode,
    /// Required for `Cloudflare`; optional override for `Tailscale`; ignored for `Local`.
    #[serde(default)]
    pub public_url: String,
    /// Optional Cloudflare Tunnel token (written mode `0600` to `~/.config/mixtape/cloudflare-tunnel.token`,
    /// never passed on the command line or echoed back).
    #[serde(default, deserialize_with = "deserialize_zeroizing")]
    pub cloudflare_token: Zeroizing<String>,
    /// Overwrite an existing `~/.config/mixtape/hub.toml` when requested.
    #[serde(default)]
    pub force: bool,
}

impl fmt::Debug for HubInitRequest {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("HubInitRequest")
            .field("mode", &self.mode)
            .field("public_url", &self.public_url)
            .field(
                "cloudflare_token",
                &if self.cloudflare_token.is_empty() {
                    "<empty>"
                } else {
                    "<redacted>"
                },
            )
            .field("force", &self.force)
            .finish()
    }
}

/// Result returned to the `"main"` webview after initializing and starting the Hub.
/// Deliberately omits the one-time `/setup/<hex>` token; Rust opens that directly in `"hub"`.
#[derive(Clone, Debug, Serialize)]
pub struct HubInitResult {
    pub ok: bool,
    pub hub_url: Option<String>,
    pub mxtp_installed_now: bool,
    pub setup_opened: bool,
    pub notes: Vec<String>,
    pub output: String,
}

/// Internal plan for invoking `mxtp hub init` without any shell interpolation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct HubInitPlan {
    pub mode: HubReachMode,
    pub public_url: String,
    pub args: Vec<String>,
    pub tailscale_port: Option<u16>,
    pub cloudflare_token_path: Option<PathBuf>,
}

/// What the "Set up a new hub" wizard shows.
#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct HubSetup {
    /// The hub runs on macOS and Linux.
    pub os_supported: bool,
    pub tailscale_installed: bool,
    pub tailscale_running: bool,
    /// This machine's Tailscale name (`box.tailnet.ts.net`), when it is up.
    pub tailscale_name: Option<String>,
    /// `https://<tailscale name>:7443`, or the configured address.
    pub suggested_url: Option<String>,
    pub hub_installed: bool,
    pub hub_configured: bool,
    /// `public_url` from `~/.config/mixtape/hub.toml`, when the hub is set up.
    pub hub_url: Option<String>,
    pub hub_service: ServiceState,
    /// The install line for [`Self::suggested_url`], or with a placeholder.
    pub install_command: String,
}

#[derive(Deserialize)]
struct TailscaleStatus {
    #[serde(rename = "BackendState", default)]
    backend_state: String,
    #[serde(rename = "Self")]
    me: Option<TailscaleSelf>,
}

#[derive(Deserialize)]
struct TailscaleSelf {
    #[serde(rename = "DNSName", default)]
    dns_name: String,
}

/// From `tailscale status --json`: whether it is running, and this machine's name.
#[must_use]
pub fn read_tailscale(json: &str) -> (bool, Option<String>) {
    let Ok(s) = serde_json::from_str::<TailscaleStatus>(json) else {
        return (false, None);
    };
    let name =
        s.me.map(|m| m.dns_name.trim_end_matches('.').to_ascii_lowercase())
            .filter(|n| hub_origin(&format!("https://{n}")).is_ok());
    (s.backend_state == "Running", name)
}

#[derive(Deserialize)]
struct HubToml {
    public_url: Option<String>,
    state_dir: Option<String>,
    bind: Option<String>,
}

#[derive(Deserialize)]
struct PasskeyStoreFile {
    #[serde(default)]
    keys: Vec<PasskeyStoreEntry>,
}

#[derive(Deserialize)]
struct PasskeyStoreEntry {
    passkey: serde_json::Value,
}

/// `public_url` from a `hub.toml`, when it is a valid origin (`https://...` or
/// `http://localhost[:port]` / `http://127.0.0.1[:port]`).
#[must_use]
pub fn read_public_url(text: &str) -> Option<String> {
    toml::from_str::<HubToml>(text)
        .ok()?
        .public_url
        .and_then(|u| hub_origin(&u).ok())
}

fn is_non_symlink_dir(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|m| !m.file_type().is_symlink() && m.is_dir())
}

fn is_clean_absolute_path(path: &Path) -> bool {
    path.is_absolute() && !path.components().any(|c| matches!(c, Component::ParentDir))
}

/// Verifies that `target` is lexically contained within `root` (no `..` traversal) and that
/// no existing path component from `root` through `target` (inclusive) is a symlink.
///
/// Does not inspect ancestors above `root`, so OS-managed parent symlinks (such as
/// `/var -> /private/var` on macOS) do not cause false rejections.
fn verify_no_symlinks_between(root: &Path, target: &Path) -> bool {
    if !is_clean_absolute_path(root) || !is_clean_absolute_path(target) {
        return false;
    }
    let Ok(rel) = target.strip_prefix(root) else {
        return false;
    };
    match fs::symlink_metadata(root) {
        Ok(meta) if meta.file_type().is_symlink() => return false,
        Ok(_) => {}
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => return true,
        Err(_) => return false,
    }
    let mut cur = root.to_path_buf();
    for comp in rel.components() {
        match comp {
            Component::CurDir => {}
            Component::Normal(part) => {
                cur.push(part);
                match fs::symlink_metadata(&cur) {
                    Ok(meta) if meta.file_type().is_symlink() => return false,
                    Ok(_) => {}
                    Err(err) if err.kind() == std::io::ErrorKind::NotFound => return true,
                    Err(_) => return false,
                }
            }
            Component::ParentDir | Component::RootDir | Component::Prefix(_) => return false,
        }
    }
    true
}

fn expand_state_dir(home: &Path, raw: &str) -> Option<PathBuf> {
    if !is_clean_absolute_path(home) {
        return None;
    }
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return None;
    }
    let path = if let Some(rest) = trimmed.strip_prefix("~/") {
        home.join(rest)
    } else if trimmed == "~" {
        home.to_path_buf()
    } else if trimmed.starts_with('~') {
        return None;
    } else {
        PathBuf::from(trimmed)
    };
    if !is_clean_absolute_path(&path) || path.strip_prefix(home).is_err() {
        return None;
    }
    Some(path)
}

fn default_hub_state_dir_with(
    home: &Path,
    home_env: Option<&std::ffi::OsStr>,
    state_directory_env: Option<&std::ffi::OsStr>,
    xdg_state_home_env: Option<&std::ffi::OsStr>,
) -> (PathBuf, PathBuf) {
    if home_env.is_some_and(|h| Path::new(h) == home) {
        if let Some(dir) = state_directory_env
            .and_then(|v| {
                v.to_str()
                    .and_then(|s| s.split(':').next())
                    .map(PathBuf::from)
            })
            .filter(|p| is_clean_absolute_path(p))
        {
            return (dir.clone(), dir);
        }
        if let Some(xdg) = xdg_state_home_env
            .map(PathBuf::from)
            .filter(|p| is_clean_absolute_path(p))
        {
            return (xdg.clone(), xdg.join("mixtape-hub"));
        }
    }
    (home.to_path_buf(), home.join(".local/state/mixtape-hub"))
}

fn default_hub_state_dir(home: &Path) -> (PathBuf, PathBuf) {
    let home_env = std::env::var_os("HOME");
    let state_directory_env = std::env::var_os("STATE_DIRECTORY");
    let xdg_state_home_env = std::env::var_os("XDG_STATE_HOME");
    default_hub_state_dir_with(
        home,
        home_env.as_deref(),
        state_directory_env.as_deref(),
        xdg_state_home_env.as_deref(),
    )
}

fn resolve_listen_port(bind: Option<&str>, origin: &str) -> u16 {
    if let Some(raw_bind) = bind
        && let Ok(addr) = raw_bind.trim().parse::<SocketAddr>()
        && addr.port() > 0
    {
        return addr.port();
    }
    if let Ok(url) = tauri::Url::parse(origin)
        && url.scheme() == "http"
        && matches!(url.host_str(), Some("localhost" | "127.0.0.1"))
    {
        return url.port().unwrap_or(DEFAULT_PORT);
    }
    DEFAULT_PORT
}

/// Inspects `~/.config/mixtape/hub.toml` (refusing symlinks, bounded read) and returns the
/// local Hub's validated origin, config path, state directory, and loopback listen port.
#[must_use]
pub fn local_hub_info(home: &Path) -> Option<LocalHubInfo> {
    if !is_clean_absolute_path(home) {
        return None;
    }
    let config_root = home.join(".config");
    let mixtape_dir = config_root.join("mixtape");
    let hub_config = mixtape_dir.join("hub.toml");
    if !verify_no_symlinks_between(home, &hub_config)
        || !is_non_symlink_dir(&config_root)
        || !is_non_symlink_dir(&mixtape_dir)
    {
        return None;
    }
    let bytes = fs_util::read_bounded_regular_file(&hub_config, MAX_HUB_CONFIG_BYTES)?;
    let text = String::from_utf8(bytes).ok()?;
    let parsed = toml::from_str::<HubToml>(&text).ok()?;
    let origin = parsed
        .public_url
        .as_deref()
        .and_then(|u| hub_origin(u).ok())?;
    let (state_root, state_dir) = match parsed.state_dir.as_deref() {
        Some(raw) if !raw.trim().is_empty() => (home.to_path_buf(), expand_state_dir(home, raw)?),
        _ => default_hub_state_dir(home),
    };
    if !verify_no_symlinks_between(&state_root, &state_dir) {
        return None;
    }
    if let Ok(meta) = fs::symlink_metadata(&state_dir)
        && (meta.file_type().is_symlink() || !meta.is_dir())
    {
        return None;
    }
    let listen_port = resolve_listen_port(parsed.bind.as_deref(), &origin);
    Some(LocalHubInfo {
        origin,
        config_path: hub_config,
        state_root,
        state_dir,
        listen_port,
    })
}

/// Checks whether `<state_dir>/passkeys.json` (matching `mixtape-signer`'s `StoreFile`
/// schema) exists as a regular, non-symlink file with at least one enrolled owner passkey,
/// verifying no intermediate symlink exists between `state_root` and `passkeys.json`.
#[must_use]
pub fn local_hub_has_passkey(state_root: &Path, state_dir: &Path) -> bool {
    let path = state_dir.join("passkeys.json");
    if !verify_no_symlinks_between(state_root, &path) || !is_non_symlink_dir(state_dir) {
        return false;
    }
    let Some(bytes) = fs_util::read_bounded_regular_file(&path, MAX_PASSKEYS_BYTES) else {
        return false;
    };
    let Ok(store) = serde_json::from_slice::<PasskeyStoreFile>(&bytes) else {
        return false;
    };
    store.keys.iter().any(|entry| entry.passkey.is_object())
}

/// Checks whether `<state_dir>/delegation.json` exists as a non-empty regular non-symlink
/// file, verifying no intermediate symlink exists between `state_root` and `delegation.json`.
#[must_use]
pub fn local_hub_has_delegation(state_root: &Path, state_dir: &Path) -> bool {
    let path = state_dir.join("delegation.json");
    if !verify_no_symlinks_between(state_root, &path) || !is_non_symlink_dir(state_dir) {
        return false;
    }
    fs_util::is_non_empty_regular_file(&path)
}

/// Returns whether the local loopback TCP port is currently accepting connections.
#[must_use]
pub fn is_local_port_listening(port: u16) -> bool {
    if port == 0 {
        return false;
    }
    let addr = SocketAddr::from((Ipv4Addr::LOCALHOST, port));
    TcpStream::connect_timeout(&addr, Duration::from_millis(250)).is_ok()
}

/// Pairs this machine with its own local Hub via `mxtp hub pair-local`, enables background
/// sync services, and triggers a best-effort initial `mxtp run --summary`.
///
/// Always requires a valid local `hub.toml` AND at least one enrolled owner passkey
/// (`<state_dir>/passkeys.json`) so passkey-first trust is never bypassed.
///
/// # Errors
/// Returns a plain-English error if no local Hub is configured, no passkey is enrolled yet,
/// or `mxtp hub pair-local` fails.
pub fn pair_local_hub(home: &Path, mxtp: &Path) -> Result<(), String> {
    pair_local_hub_with(home, mxtp, true, crate::install::enable_background_sync)
}

/// Pairs this machine with its own local Hub via `mxtp hub pair-local` and enables
/// background sync services without blocking on the best-effort initial `mxtp run --summary`
/// pass. Callers that need to reveal `"hub"` immediately should run
/// [`run_best_effort_initial_sync`] asynchronously afterward.
///
/// # Errors
/// Returns a plain-English error if no local Hub is configured, no passkey is enrolled yet,
/// or `mxtp hub pair-local` fails.
pub fn pair_local_hub_without_first_run(home: &Path, mxtp: &Path) -> Result<(), String> {
    pair_local_hub_with(home, mxtp, false, crate::install::enable_background_sync)
}

/// Runs a best-effort initial `mxtp run --summary` pass after local Hub pairing.
pub fn run_best_effort_initial_sync(mxtp: &Path) {
    let _ = process::run(mxtp, &["run", "--summary"], LOCAL_FIRST_RUN_TIMEOUT, &[]);
}

fn pair_local_hub_with<F>(
    home: &Path,
    mxtp: &Path,
    run_initial_sync: bool,
    enable_bg: F,
) -> Result<(), String>
where
    F: FnOnce(&Path, &Path) -> process::RunOutput,
{
    let info = local_hub_info(home)
        .ok_or_else(|| "No local hub is configured on this machine.".to_owned())?;
    if !local_hub_has_passkey(&info.state_root, &info.state_dir) {
        return Err(
            "Enroll your first passkey on the hub before connecting this machine.".to_owned(),
        );
    }
    let config_arg = info
        .config_path
        .to_str()
        .ok_or_else(|| "The local hub config path isn't valid UTF-8.".to_owned())?;

    let out = process::run(
        mxtp,
        &["hub", "pair-local", "--config", config_arg],
        LOCAL_PAIR_TIMEOUT,
        &[],
    );
    if !out.ok {
        let token = PairingSnapshot::read(&Files::new(home))
            .token()
            .unwrap_or_default()
            .to_owned();
        let cleaned = process::clean(&out.text, &[&token]);
        let trimmed = cleaned.trim();
        if trimmed.contains("unknown command \"pair-local\"")
            || trimmed.contains("unknown command 'pair-local'")
        {
            return Err(
                "This machine's mxtp is too old to connect automatically to the local hub. Update mxtp and try again."
                    .to_owned(),
            );
        }
        return Err(if trimmed.is_empty() {
            "Couldn't connect this machine to the local hub.".to_owned()
        } else {
            trimmed.to_owned()
        });
    }

    let bg = enable_bg(home, mxtp);
    if !bg.ok {
        eprintln!(
            "mixtape: background sync setup note after local hub pair: {}",
            bg.text
        );
    }

    if run_initial_sync {
        // Best-effort initial pass: harmless if Update #1 isn't signed yet (`mxtp wake` applies it).
        run_best_effort_initial_sync(mxtp);
    }
    Ok(())
}

#[cfg(target_os = "macos")]
const TRUSTED_TAILSCALE_PATHS: &[&str] = &[
    "/Applications/Tailscale.app/Contents/MacOS/Tailscale",
    "/opt/homebrew/bin/tailscale",
    "/usr/local/bin/tailscale",
];

#[cfg(target_os = "linux")]
const TRUSTED_TAILSCALE_PATHS: &[&str] = &[
    "/usr/bin/tailscale",
    "/usr/local/bin/tailscale",
    "/bin/tailscale",
    "/usr/sbin/tailscale",
    "/sbin/tailscale",
];

#[cfg(not(any(target_os = "macos", target_os = "linux")))]
const TRUSTED_TAILSCALE_PATHS: &[&str] = &[];

/// Resolves `tailscale` from fixed trusted paths first, falling back to a hardened `$PATH`
/// lookup only when no trusted path matches.
fn find_tailscale_with<P: AsRef<Path>>(
    trusted: &[P],
    path_env: Option<&std::ffi::OsStr>,
) -> Option<PathBuf> {
    for candidate in trusted {
        let p = candidate.as_ref();
        if process::is_safe_executable(p) {
            return Some(p.to_path_buf());
        }
    }
    path_env.and_then(|p| process::find_in_path_var(p, "tailscale"))
}

/// Locates the `tailscale` CLI by checking fixed trusted OS locations first (macOS bundle /
/// Homebrew paths or standard Linux system binary paths), falling back to hardened `$PATH`
/// lookup only if none match.
fn find_tailscale() -> Option<PathBuf> {
    let path_env = std::env::var_os("PATH");
    find_tailscale_with(TRUSTED_TAILSCALE_PATHS, path_env.as_deref())
}

/// Looks at this machine.
#[must_use]
pub fn check(home: &Path) -> HubSetup {
    let os_supported = cfg!(any(target_os = "linux", target_os = "macos"));
    let tailscale = find_tailscale();
    let (tailscale_running, tailscale_name) = tailscale.as_ref().map_or((false, None), |t| {
        let out = process::run(t, &["status", "--json"], Duration::from_secs(5), &[]);
        read_tailscale(&out.text)
    });
    let hub_config = home.join(".config/mixtape/hub.toml");
    let hub_configured = hub_config.exists();
    let hub_url = fs::read_to_string(&hub_config)
        .ok()
        .and_then(|t| read_public_url(&t));
    let suggested_url = hub_url.clone().or_else(|| {
        tailscale_name
            .as_ref()
            .map(|n| format!("https://{n}:{DEFAULT_PORT}"))
    });
    let hub_service = if os_supported {
        crate::services::check_hub(home)
    } else {
        ServiceState::Unknown
    };
    HubSetup {
        os_supported,
        tailscale_installed: tailscale.is_some(),
        tailscale_running,
        tailscale_name,
        install_command: install_command(suggested_url.as_deref()),
        suggested_url,
        hub_installed: process::find_tool(home, "mxtp").is_some(),
        hub_configured,
        hub_url,
        hub_service,
    }
}

/// The README's installer for `url`.
#[must_use]
pub fn install_command(url: Option<&str>) -> String {
    format!(
        "{GET_SH} {}",
        url.unwrap_or("https://<this machine's Tailscale name>:7443")
    )
}

/// Validates a wizard request and produces the exact `mxtp hub init` CLI arguments.
///
/// # Errors
/// Returns a plain-English error if the mode's URL or tunnel settings are invalid.
pub fn build_hub_init_plan(
    home: &Path,
    req: &HubInitRequest,
    detected_tailscale_name: Option<&str>,
) -> Result<HubInitPlan, String> {
    let mut args = vec!["hub".to_owned(), "init".to_owned()];
    let mut tailscale_port = None;
    let mut cloudflare_token_path = None;

    let public_url = match req.mode {
        HubReachMode::Local => {
            args.push("--local".to_owned());
            format!("http://localhost:{DEFAULT_PORT}")
        }
        HubReachMode::Tailscale => {
            let raw = req.public_url.trim();
            let candidate = if raw.is_empty() {
                let name = detected_tailscale_name.ok_or_else(|| {
                    "Tailscale isn't connected on this machine yet. Connect Tailscale, or choose Cloudflare Tunnel or This computer only."
                        .to_owned()
                })?;
                format!("https://{name}:{DEFAULT_PORT}")
            } else {
                raw.to_owned()
            };
            let origin = hub_origin(&candidate)?;
            if !origin.starts_with("https://") {
                return Err("Tailscale hub address must start with https://.".to_owned());
            }
            let port = tauri::Url::parse(&origin)
                .ok()
                .and_then(|u| u.port())
                .unwrap_or(443);
            tailscale_port = Some(port);
            args.push("--public-url".to_owned());
            args.push(origin.clone());
            origin
        }
        HubReachMode::Cloudflare => {
            let raw = req.public_url.trim();
            if raw.is_empty() {
                return Err(
                    "Enter the HTTPS domain for your Cloudflare Tunnel (for example https://hub.example.com)."
                        .to_owned(),
                );
            }
            let origin = hub_origin(raw)?;
            if !origin.starts_with("https://") {
                return Err("Cloudflare Tunnel address must start with https://.".to_owned());
            }
            if origin.contains(".trycloudflare.com") {
                return Err(
                    "Quick trycloudflare.com URLs change on restart and break passkeys. Use a named Cloudflare Tunnel on your own domain."
                        .to_owned(),
                );
            }
            args.push("--public-url".to_owned());
            args.push(origin.clone());
            if !req.cloudflare_token.trim().is_empty() {
                let tok = req.cloudflare_token.trim();
                if tok.chars().any(|c| c.is_control() || c.is_whitespace()) {
                    return Err(
                        "Cloudflare Tunnel token must be a single line with no spaces.".to_owned(),
                    );
                }
                let token_path = home.join(".config/mixtape/cloudflare-tunnel.token");
                args.push("--tunnel-cloudflare-token-file".to_owned());
                args.push(token_path.to_string_lossy().into_owned());
                cloudflare_token_path = Some(token_path);
            }
            origin
        }
    };

    if req.force {
        args.push("--force".to_owned());
    }

    Ok(HubInitPlan {
        mode: req.mode,
        public_url,
        args,
        tailscale_port,
        cloudflare_token_path,
    })
}

/// Writes the Cloudflare Tunnel token atomically with `0600` permissions, refusing symlinks.
///
/// # Errors
/// Returns an error if the config directory or token path is unsafe or cannot be written.
pub fn write_private_token_file(path: &Path, token: &str) -> Result<(), String> {
    let content = Zeroizing::new(format!("{}\n", token.trim()));
    crate::fs_util::write_atomic_file(path, content.as_bytes(), 0o600, Some((0o700, false)))
}

/// The one-time passkey link `mxtp hub setup` prints, when it is on the hub's own
/// address: `<origin>/setup/<hex>`.
#[must_use]
pub fn setup_link(output: &str, origin: &str) -> Option<String> {
    let prefix = format!("{origin}/setup/");
    output.split_whitespace().find_map(|word| {
        let token = word.strip_prefix(&prefix)?;
        (!token.is_empty() && token.chars().all(|c| c.is_ascii_hexdigit())).then(|| word.to_owned())
    })
}

/// Splits a validated `<origin>/setup/<hex>` link into `(origin, "/setup/<hex>")`.
#[must_use]
pub fn split_setup_link(link: &str, origin: &str) -> Option<String> {
    let prefix = format!("{origin}/setup/");
    let token = link.strip_prefix(&prefix)?;
    (!token.is_empty() && token.chars().all(|c| c.is_ascii_hexdigit()))
        .then(|| format!("/setup/{token}"))
}

/// Runs `mxtp hub setup` and returns `(origin, "/setup/<hex>")`, never leaking the token
/// to the `"main"` webview.
///
/// # Errors
/// The hub isn't installed or configured, or printed no link for its own address.
pub fn first_run_setup_path(home: &Path) -> Result<(String, String), String> {
    let mxtp = process::find_tool(home, "mxtp")
        .ok_or("mxtp isn't installed yet. Use the Hub setup wizard to download it first.")?;
    let origin = local_hub_info(home).map(|i| i.origin).ok_or(
        "The hub has no public_url in ~/.config/mixtape/hub.toml, so it can't make passkeys.",
    )?;
    let out = process::run(&mxtp, &["hub", "setup"], Duration::from_secs(30), &[]);
    if !out.ok {
        return Err(
            "mxtp hub setup didn't make a link. Check that the hub is configured and try again."
                .to_owned(),
        );
    }
    let link = setup_link(&out.text, &origin)
        .ok_or_else(|| "mxtp hub setup printed no link for the hub's address.".to_owned())?;
    let path = split_setup_link(&link, &origin)
        .ok_or_else(|| "mxtp hub setup printed an unexpected setup link.".to_owned())?;
    Ok((origin, path))
}

#[cfg(any(target_os = "linux", target_os = "macos"))]
fn start_local_hub_service(
    home: &Path,
    mxtp: &Path,
    listen_port: u16,
) -> Result<Vec<String>, String> {
    let mut notes = Vec::new();
    #[cfg(target_os = "linux")]
    let service_result = crate::install::enable_linux_hub_service(home);
    #[cfg(target_os = "macos")]
    let service_result = crate::install::enable_macos_hub_service(home, mxtp);

    match service_result {
        Ok(msg) => notes.push(msg),
        Err(service_err) => {
            // Fallback for sessions without a user service manager (e.g. containers/minimal WMs):
            // spawn `mxtp hub` detached and reap it on a background thread so no zombies linger.
            let mut child = Command::new(mxtp)
                .arg("hub")
                .stdin(Stdio::null())
                .stdout(Stdio::null())
                .stderr(Stdio::null())
                .spawn()
                .map_err(|e| {
                    format!("Couldn't start the hub ({service_err}; direct start failed: {e}).")
                })?;
            std::thread::spawn(move || {
                let _ = child.wait();
            });
            notes.push(format!(
                "Started the hub directly for this session ({service_err})."
            ));
        }
    }

    // Wait up to 5 seconds for the local hub listener to accept TCP connections.
    let deadline = Instant::now() + Duration::from_secs(5);
    while Instant::now() < deadline {
        if is_local_port_listening(listen_port) {
            break;
        }
        std::thread::sleep(Duration::from_millis(150));
    }

    Ok(notes)
}

/// Ensures the local Hub service is reachable/running, starting it only when neither its
/// local TCP port is listening nor the OS Hub service is active.
///
/// # Errors
/// Returns an error if the local Hub isn't running and cannot be started.
pub fn ensure_local_hub_running(
    home: &Path,
    mxtp: &Path,
    listen_port: u16,
) -> Result<Vec<String>, String> {
    if is_local_port_listening(listen_port)
        || crate::services::check_hub(home) == ServiceState::Active
    {
        return Ok(Vec::new());
    }
    #[cfg(any(target_os = "linux", target_os = "macos"))]
    {
        start_local_hub_service(home, mxtp, listen_port)
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos")))]
    {
        let _ = (home, mxtp, listen_port);
        Err("Local hub services are supported on macOS and Linux only.".to_owned())
    }
}

/// Starts the hub in the background on Linux (`mixtape-hub.service` via systemd) or macOS
/// (`dev.mxtp.hub` via launchd), falling back to a detached reaped `mxtp hub` child when
/// the user service manager isn't available, optionally configures `tailscale serve`, and
/// waits briefly for `127.0.0.1:7443`.
///
/// # Errors
/// Returns an error if neither the OS user service manager nor direct `mxtp hub` startup
/// succeeded.
#[cfg(any(target_os = "linux", target_os = "macos"))]
pub fn start_local_hub(
    home: &Path,
    mxtp: &Path,
    plan: &HubInitPlan,
) -> Result<Vec<String>, String> {
    let listen_port = local_hub_info(home).map_or(DEFAULT_PORT, |i| i.listen_port);
    let mut notes = start_local_hub_service(home, mxtp, listen_port)?;

    if let Some(port) = plan.tailscale_port
        && let Some(ts) = find_tailscale()
    {
        let https_arg = format!("--https={port}");
        let upstream = format!("http://127.0.0.1:{listen_port}");
        let out = process::run(
            &ts,
            &["serve", "--bg", &https_arg, &upstream],
            Duration::from_secs(15),
            &[],
        );
        if out.ok {
            notes.push(format!("Published the hub on Tailscale HTTPS port {port}."));
        } else {
            notes.push(format!(
                "Tailscale Serve needs operator permission. If the hub doesn't load over Tailscale yet, run: tailscale serve --bg --https={port} {upstream}"
            ));
        }
    }

    Ok(notes)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_tailscale_status() {
        let json = r#"{"BackendState":"Running","Self":{"DNSName":"Box.tailnet-1.ts.net.","HostName":"box"}}"#;
        assert_eq!(
            read_tailscale(json),
            (true, Some("box.tailnet-1.ts.net".to_owned()))
        );
        assert_eq!(
            read_tailscale(r#"{"BackendState":"NeedsLogin","Self":{"DNSName":""}}"#),
            (false, None)
        );
        assert_eq!(read_tailscale("not json"), (false, None));
    }

    #[test]
    fn reads_the_hubs_address() {
        assert_eq!(
            read_public_url(
                "public_url = \"https://hub.example.ts.net:7443\"\nknowledge = \"~/K\"\n"
            ),
            Some("https://hub.example.ts.net:7443".to_owned())
        );
        assert_eq!(
            read_public_url("public_url = \"http://localhost:7443\"\n"),
            Some("http://localhost:7443".to_owned())
        );
        assert_eq!(read_public_url("knowledge = \"~/K\""), None);
        assert_eq!(read_public_url("public_url = \"http://x\""), None);
    }

    #[test]
    fn builds_exact_hub_init_plans_for_all_three_modes() {
        let home = Path::new("/home/alice");

        let local = build_hub_init_plan(
            home,
            &HubInitRequest {
                mode: HubReachMode::Local,
                public_url: String::new(),
                cloudflare_token: Zeroizing::new(String::new()),
                force: false,
            },
            None,
        )
        .unwrap();
        assert_eq!(local.public_url, "http://localhost:7443");
        assert_eq!(local.args, vec!["hub", "init", "--local"]);
        assert_eq!(local.tailscale_port, None);

        let ts = build_hub_init_plan(
            home,
            &HubInitRequest {
                mode: HubReachMode::Tailscale,
                public_url: String::new(),
                cloudflare_token: Zeroizing::new(String::new()),
                force: true,
            },
            Some("box.tailnet.ts.net"),
        )
        .unwrap();
        assert_eq!(ts.public_url, "https://box.tailnet.ts.net:7443");
        assert_eq!(
            ts.args,
            vec![
                "hub",
                "init",
                "--public-url",
                "https://box.tailnet.ts.net:7443",
                "--force"
            ]
        );
        assert_eq!(ts.tailscale_port, Some(7443));

        let cf = build_hub_init_plan(
            home,
            &HubInitRequest {
                mode: HubReachMode::Cloudflare,
                public_url: "https://hub.example.com/".to_owned(),
                cloudflare_token: Zeroizing::new("cf-tok-123".to_owned()),
                force: false,
            },
            None,
        )
        .unwrap();
        assert_eq!(cf.public_url, "https://hub.example.com");
        assert_eq!(
            cf.args,
            vec![
                "hub",
                "init",
                "--public-url",
                "https://hub.example.com",
                "--tunnel-cloudflare-token-file",
                "/home/alice/.config/mixtape/cloudflare-tunnel.token",
            ]
        );
        // Secret token never appears in CLI arguments.
        assert!(cf.args.iter().all(|a| !a.contains("cf-tok-123")));

        // Ephemeral trycloudflare.com URLs are rejected.
        assert!(
            build_hub_init_plan(
                home,
                &HubInitRequest {
                    mode: HubReachMode::Cloudflare,
                    public_url: "https://random-words.trycloudflare.com".to_owned(),
                    cloudflare_token: Zeroizing::new(String::new()),
                    force: false,
                },
                None,
            )
            .is_err()
        );
    }

    #[test]
    fn finds_the_setup_link_on_the_hubs_own_address_only() {
        let origin = "https://hub.example.ts.net:7443";
        let out = format!(
            "Open this link to add a passkey (works once, for 15 minutes):\n\n  {origin}/setup/0a1b2c\n\nOr scan it"
        );
        assert_eq!(
            setup_link(&out, origin).as_deref(),
            Some("https://hub.example.ts.net:7443/setup/0a1b2c")
        );
        assert_eq!(
            split_setup_link("https://hub.example.ts.net:7443/setup/0a1b2c", origin).as_deref(),
            Some("/setup/0a1b2c")
        );
        assert_eq!(
            setup_link("https://evil.example/setup/0a1b2c", origin),
            None
        );
        assert_eq!(setup_link(&format!("{origin}/setup/zz"), origin), None);
        assert_eq!(setup_link(&format!("{origin}/setup/"), origin), None);
    }

    #[test]
    fn the_install_line_carries_the_address() {
        assert!(
            install_command(Some("https://box.tailnet.ts.net:7443"))
                .ends_with("get.sh | sh -s -- https://box.tailnet.ts.net:7443")
        );
        assert!(install_command(None).contains("<this machine's Tailscale name>"));
    }

    #[cfg(unix)]
    #[test]
    fn hub_init_request_redacts_token_and_token_file_enforces_0600_and_no_symlink() {
        use std::os::unix::fs::{PermissionsExt as _, symlink};

        let req = HubInitRequest {
            mode: HubReachMode::Cloudflare,
            public_url: "https://hub.example.com".to_owned(),
            cloudflare_token: Zeroizing::new("super-secret-cf-token-xyz".to_owned()),
            force: false,
        };
        let dbg = format!("{req:?}");
        assert!(!dbg.contains("super-secret-cf-token-xyz"), "{dbg}");
        assert!(dbg.contains("<redacted>"), "{dbg}");

        let tmp = tempfile::tempdir().unwrap();
        let tok_path = tmp.path().join("mixtape/cloudflare-tunnel.token");
        write_private_token_file(&tok_path, "secret-token-value").unwrap();
        assert_eq!(
            fs::metadata(&tok_path).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert_eq!(
            fs::read_to_string(&tok_path).unwrap(),
            "secret-token-value\n"
        );

        let outside = tempfile::tempdir().unwrap();
        let sym_parent = tmp.path().join("sym-dir");
        symlink(outside.path(), &sym_parent).unwrap();
        let err = write_private_token_file(&sym_parent.join("tok"), "secret").unwrap_err();
        assert!(err.contains("symlink"), "{err}");
    }

    #[test]
    fn builds_hub_init_plans_for_macos_home_paths_and_reports_os_support() {
        let mac_home = Path::new("/Users/alex");
        let cf = build_hub_init_plan(
            mac_home,
            &HubInitRequest {
                mode: HubReachMode::Cloudflare,
                public_url: "https://mac-hub.example.com".to_owned(),
                cloudflare_token: Zeroizing::new("cf-mac-token-999".to_owned()),
                force: false,
            },
            None,
        )
        .unwrap();
        assert_eq!(cf.public_url, "https://mac-hub.example.com");
        assert_eq!(
            cf.cloudflare_token_path,
            Some(PathBuf::from(
                "/Users/alex/.config/mixtape/cloudflare-tunnel.token"
            ))
        );
        assert!(cf.args.iter().all(|a| !a.contains("cf-mac-token-999")));

        let ts = build_hub_init_plan(
            mac_home,
            &HubInitRequest {
                mode: HubReachMode::Tailscale,
                public_url: String::new(),
                cloudflare_token: Zeroizing::new(String::new()),
                force: false,
            },
            Some("macbook.tailnet.ts.net"),
        )
        .unwrap();
        assert_eq!(ts.public_url, "https://macbook.tailnet.ts.net:7443");
        assert_eq!(ts.tailscale_port, Some(7443));

        let tmp = tempfile::tempdir().unwrap();
        let setup_info = check(tmp.path());
        assert_eq!(
            setup_info.os_supported,
            cfg!(any(target_os = "linux", target_os = "macos"))
        );
        assert_eq!(setup_info.hub_service, ServiceState::Missing);
        assert!(!setup_info.hub_configured);
    }

    #[cfg(unix)]
    #[test]
    fn find_tailscale_prefers_trusted_paths_and_refuses_unsafe_path_entries() {
        use std::os::unix::fs::{PermissionsExt as _, symlink};

        let root = tempfile::tempdir().unwrap();
        let trusted_dir = root.path().join("trusted");
        let cellar_dir = root.path().join("cellar");
        let path_safe_dir = root.path().join("path-safe");
        let path_world_dir = root.path().join("path-world");
        for d in [&trusted_dir, &cellar_dir, &path_safe_dir, &path_world_dir] {
            fs::create_dir(d).unwrap();
            fs::set_permissions(d, fs::Permissions::from_mode(0o755)).unwrap();
        }
        fs::set_permissions(&path_world_dir, fs::Permissions::from_mode(0o777)).unwrap();

        let make_bin = |path: &Path, mode: u32| {
            fs::write(path, b"#!/bin/sh\nexit 0\n").unwrap();
            fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
        };

        let path_safe_bin = path_safe_dir.join("tailscale");
        make_bin(&path_safe_bin, 0o755);
        make_bin(&path_world_dir.join("tailscale"), 0o755);

        // 1. Trusted path (including a Homebrew-style symlink) wins over any $PATH entry.
        let cellar_bin = cellar_dir.join("tailscale");
        make_bin(&cellar_bin, 0o755);
        let trusted_link = trusted_dir.join("tailscale");
        symlink(&cellar_bin, &trusted_link).unwrap();

        let path_with_safe = std::env::join_paths([&path_safe_dir]).unwrap();
        assert_eq!(
            find_tailscale_with(&[trusted_link.as_path()], Some(path_with_safe.as_os_str())),
            Some(trusted_link.clone())
        );

        // 2. World-writable trusted binary is refused and falls back to safe $PATH entry.
        fs::set_permissions(&cellar_bin, fs::Permissions::from_mode(0o777)).unwrap();
        assert_eq!(
            find_tailscale_with(&[trusted_link.as_path()], Some(path_with_safe.as_os_str())),
            Some(path_safe_bin)
        );

        // 3. When no trusted path matches, relative and world-writable $PATH entries are refused.
        let unsafe_path = std::env::join_paths([
            Path::new(""),
            Path::new("."),
            Path::new("relative/tailscale-dir"),
            &path_world_dir,
        ])
        .unwrap();
        let missing = root.path().join("missing/tailscale");
        assert_eq!(
            find_tailscale_with(&[missing.as_path()], Some(unsafe_path.as_os_str())),
            None
        );
    }

    #[cfg(unix)]
    #[test]
    fn local_hub_info_parses_defaults_custom_values_and_refuses_symlinks_and_bad_urls() {
        use std::os::unix::fs::symlink;

        let home = tempfile::tempdir().unwrap();
        assert_eq!(local_hub_info(home.path()), None);

        let cfg_dir = home.path().join(".config/mixtape");
        fs::create_dir_all(&cfg_dir).unwrap();
        let hub_toml = cfg_dir.join("hub.toml");

        // 1. Minimal hub.toml uses standard state dir and default port 7443.
        fs::write(
            &hub_toml,
            "auth = \"passkey\"\npublic_url = \"https://hub.example.com/\"\nknowledge = \"~/Knowledge\"\n",
        )
        .unwrap();
        assert_eq!(
            local_hub_info(home.path()),
            Some(LocalHubInfo {
                origin: "https://hub.example.com".to_owned(),
                config_path: hub_toml.clone(),
                state_root: home.path().to_path_buf(),
                state_dir: home.path().join(".local/state/mixtape-hub"),
                listen_port: DEFAULT_PORT,
            })
        );

        // 2. Custom state_dir inside $HOME (tilde or absolute) and bind port are parsed cleanly.
        fs::write(
            &hub_toml,
            "auth = \"passkey\"\npublic_url = \"http://localhost:8443\"\nbind = \"127.0.0.1:9443\"\nstate_dir = \"~/custom-state\"\n",
        )
        .unwrap();
        assert_eq!(
            local_hub_info(home.path()),
            Some(LocalHubInfo {
                origin: "http://localhost:8443".to_owned(),
                config_path: hub_toml.clone(),
                state_root: home.path().to_path_buf(),
                state_dir: home.path().join("custom-state"),
                listen_port: 9443,
            })
        );
        let abs_in_home = home.path().join(".local/state/mixtape-hub");
        fs::write(
            &hub_toml,
            format!(
                "public_url = \"http://localhost:7443\"\nstate_dir = \"{}\"\n",
                abs_in_home.display()
            ),
        )
        .unwrap();
        assert_eq!(
            local_hub_info(home.path()).map(|i| i.state_dir),
            Some(abs_in_home)
        );

        // 3. Localhost URL port is used when bind is omitted.
        fs::write(&hub_toml, "public_url = \"http://localhost:8123\"\n").unwrap();
        assert_eq!(
            local_hub_info(home.path()).map(|i| i.listen_port),
            Some(8123)
        );

        // 4. Invalid public_url, traversal, or escaped state_dir outside $HOME is rejected.
        fs::write(&hub_toml, "public_url = \"http://evil.example\"\n").unwrap();
        assert_eq!(local_hub_info(home.path()), None);
        for bad_state_dir in [
            "~/../escape",
            "/etc",
            "/tmp/escape",
            &format!("{}-other/state", home.path().display()),
        ] {
            fs::write(
                &hub_toml,
                format!(
                    "public_url = \"http://localhost:7443\"\nstate_dir = \"{bad_state_dir}\"\n"
                ),
            )
            .unwrap();
            assert_eq!(
                local_hub_info(home.path()),
                None,
                "accepted escaped state_dir {bad_state_dir:?}"
            );
        }

        // 5. Symlinked state_dir AND intermediate symlink in state_dir path are rejected.
        let outside = tempfile::tempdir().unwrap();
        let sym_state = home.path().join("sym-state");
        symlink(outside.path(), &sym_state).unwrap();
        fs::write(
            &hub_toml,
            "public_url = \"http://localhost:7443\"\nstate_dir = \"~/sym-state\"\n",
        )
        .unwrap();
        assert_eq!(local_hub_info(home.path()), None);

        let nested_in_sym = outside.path().join("nested/mixtape-hub");
        fs::create_dir_all(&nested_in_sym).unwrap();
        fs::write(
            &hub_toml,
            "public_url = \"http://localhost:7443\"\nstate_dir = \"~/sym-state/nested/mixtape-hub\"\n",
        )
        .unwrap();
        assert_eq!(local_hub_info(home.path()), None);

        // 6. Symlinked hub.toml is rejected.
        let real_cfg = outside.path().join("real-hub.toml");
        fs::write(&real_cfg, "public_url = \"http://localhost:7443\"\n").unwrap();
        fs::remove_file(&hub_toml).unwrap();
        symlink(&real_cfg, &hub_toml).unwrap();
        assert_eq!(local_hub_info(home.path()), None);
    }

    #[test]
    fn default_hub_state_dir_rejects_parent_dir_traversal_in_env_vars() {
        use std::ffi::OsStr;

        let home = Path::new("/home/alice");
        let home_env = Some(OsStr::new("/home/alice"));

        // `..` in STATE_DIRECTORY is rejected and falls back cleanly.
        assert_eq!(
            default_hub_state_dir_with(home, home_env, Some(OsStr::new("/var/lib/../etc")), None,),
            (
                PathBuf::from("/home/alice"),
                PathBuf::from("/home/alice/.local/state/mixtape-hub"),
            )
        );
        // `..` in XDG_STATE_HOME is rejected and falls back cleanly.
        assert_eq!(
            default_hub_state_dir_with(
                home,
                home_env,
                None,
                Some(OsStr::new("/home/alice/.state/../escape")),
            ),
            (
                PathBuf::from("/home/alice"),
                PathBuf::from("/home/alice/.local/state/mixtape-hub"),
            )
        );
        // Clean absolute STATE_DIRECTORY and XDG_STATE_HOME are accepted with their own roots.
        assert_eq!(
            default_hub_state_dir_with(
                home,
                home_env,
                Some(OsStr::new("/var/lib/mixtape-hub:/other")),
                Some(OsStr::new("/home/alice/.xdg-state")),
            ),
            (
                PathBuf::from("/var/lib/mixtape-hub"),
                PathBuf::from("/var/lib/mixtape-hub"),
            )
        );
        assert_eq!(
            default_hub_state_dir_with(
                home,
                home_env,
                None,
                Some(OsStr::new("/home/alice/.xdg-state")),
            ),
            (
                PathBuf::from("/home/alice/.xdg-state"),
                PathBuf::from("/home/alice/.xdg-state/mixtape-hub"),
            )
        );
    }

    #[cfg(unix)]
    #[test]
    fn local_hub_has_passkey_matches_signer_schema_and_refuses_symlinks_and_malformed() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join(".local/state/mixtape-hub");

        // Missing state dir / missing passkeys.json.
        assert!(!local_hub_has_passkey(tmp.path(), &state));
        fs::create_dir_all(&state).unwrap();
        assert!(!local_hub_has_passkey(tmp.path(), &state));

        // Empty passkeys list (real mixtape-signer StoreFile shape).
        let passkeys = state.join("passkeys.json");
        fs::write(
            &passkeys,
            r#"{"user_id":"00000000-0000-4000-8000-000000000001","keys":[]}"#,
        )
        .unwrap();
        assert!(!local_hub_has_passkey(tmp.path(), &state));

        // Malformed JSON or entry lacking a passkey object.
        fs::write(&passkeys, "not json at all").unwrap();
        assert!(!local_hub_has_passkey(tmp.path(), &state));
        fs::write(
            &passkeys,
            r#"{"user_id":"00000000-0000-4000-8000-000000000001","keys":[{"name":"x","passkey":null}]}"#,
        )
        .unwrap();
        assert!(!local_hub_has_passkey(tmp.path(), &state));

        // Real enrolled owner passkey entry (exact mixtape-signer schema).
        fs::write(
            &passkeys,
            r#"{"user_id":"00000000-0000-4000-8000-000000000001","keys":[{"name":"MacBook","added":1764900000,"last_used":null,"added_by":"setup link","announced":true,"sign_count":0,"passkey":{"cred":{"cred_id":"abc"}}}]}"#,
        )
        .unwrap();
        assert!(local_hub_has_passkey(tmp.path(), &state));

        // Symlinked passkeys.json is refused even when target is valid.
        let outside = tempfile::tempdir().unwrap();
        let real_passkeys = outside.path().join("real-passkeys.json");
        fs::copy(&passkeys, &real_passkeys).unwrap();
        fs::remove_file(&passkeys).unwrap();
        symlink(&real_passkeys, &passkeys).unwrap();
        assert!(!local_hub_has_passkey(tmp.path(), &state));

        // Symlinked state_dir is also refused.
        let sym_state = tmp.path().join("sym-state");
        fs::write(
            outside.path().join("passkeys.json"),
            fs::read(&real_passkeys).unwrap(),
        )
        .unwrap();
        symlink(outside.path(), &sym_state).unwrap();
        assert!(!local_hub_has_passkey(tmp.path(), &sym_state));

        // Intermediate symlink between state_root and state_dir is also refused.
        let nested_outside = outside.path().join("inner");
        fs::create_dir_all(&nested_outside).unwrap();
        fs::write(
            nested_outside.join("passkeys.json"),
            fs::read(&real_passkeys).unwrap(),
        )
        .unwrap();
        assert!(!local_hub_has_passkey(tmp.path(), &sym_state.join("inner")));
    }

    #[cfg(unix)]
    #[test]
    fn local_hub_has_delegation_requires_non_empty_regular_file() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join(".local/state/mixtape-hub");
        fs::create_dir_all(&state).unwrap();
        let del = state.join("delegation.json");

        assert!(!local_hub_has_delegation(tmp.path(), &state));
        fs::write(&del, "").unwrap();
        assert!(!local_hub_has_delegation(tmp.path(), &state));
        fs::write(&del, r#"{"delegation":{}}"#).unwrap();
        assert!(local_hub_has_delegation(tmp.path(), &state));

        let outside = tempfile::tempdir().unwrap();
        let real = outside.path().join("delegation.json");
        fs::write(&real, r#"{"delegation":{}}"#).unwrap();
        fs::remove_file(&del).unwrap();
        symlink(&real, &del).unwrap();
        assert!(!local_hub_has_delegation(tmp.path(), &state));

        // Intermediate symlink between root and state_dir is refused.
        let sym_parent = tmp.path().join("sym-parent");
        let nested = outside.path().join("hub");
        fs::create_dir_all(&nested).unwrap();
        fs::write(nested.join("delegation.json"), r#"{"delegation":{}}"#).unwrap();
        symlink(outside.path(), &sym_parent).unwrap();
        assert!(!local_hub_has_delegation(
            tmp.path(),
            &sym_parent.join("hub")
        ));
    }

    #[cfg(unix)]
    #[test]
    fn pair_local_hub_enforces_passkey_first_trust_and_invokes_pair_local() {
        use std::os::unix::fs::PermissionsExt as _;

        let home = tempfile::tempdir().unwrap();
        let fake_mxtp = home.path().join("fake-mxtp");
        let log_file = home.path().join("mxtp.log");
        fs::write(
            &fake_mxtp,
            format!(
                "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '{}'\nexit 0\n",
                log_file.display()
            ),
        )
        .unwrap();
        fs::set_permissions(&fake_mxtp, fs::Permissions::from_mode(0o755)).unwrap();

        // 1. No hub.toml -> fails closed without running mxtp or background sync setup.
        let mut bg_calls = 0_usize;
        let ok_bg = |calls: &mut usize| {
            *calls += 1;
            process::RunOutput {
                ok: true,
                code: Some(0),
                text: "ok".to_owned(),
            }
        };
        let err = pair_local_hub_with(home.path(), &fake_mxtp, true, |_, _| ok_bg(&mut bg_calls))
            .unwrap_err();
        assert_eq!(err, "No local hub is configured on this machine.");
        assert_eq!(bg_calls, 0);
        assert!(!log_file.exists());

        // 2. hub.toml exists, but no passkey enrolled -> fails closed (never bypasses passkey).
        let cfg_dir = home.path().join(".config/mixtape");
        fs::create_dir_all(&cfg_dir).unwrap();
        let hub_toml = cfg_dir.join("hub.toml");
        fs::write(
            &hub_toml,
            "auth = \"passkey\"\npublic_url = \"http://localhost:7443\"\n",
        )
        .unwrap();
        let err = pair_local_hub_with(home.path(), &fake_mxtp, true, |_, _| ok_bg(&mut bg_calls))
            .unwrap_err();
        assert_eq!(
            err,
            "Enroll your first passkey on the hub before connecting this machine."
        );
        assert_eq!(bg_calls, 0);
        assert!(!log_file.exists());

        // 3. Enrolled passkey present -> passes explicit `--config <hub.toml>` to `hub pair-local`,
        //    runs background sync setup, and (when requested) best-effort `run --summary`.
        let state = home.path().join(".local/state/mixtape-hub");
        fs::create_dir_all(&state).unwrap();
        fs::write(
            state.join("passkeys.json"),
            r#"{"user_id":"00000000-0000-4000-8000-000000000001","keys":[{"name":"Laptop","added":1,"last_used":null,"passkey":{"cred":{}}}]}"#,
        )
        .unwrap();
        pair_local_hub_with(home.path(), &fake_mxtp, true, |_, _| ok_bg(&mut bg_calls)).unwrap();
        assert_eq!(bg_calls, 1);
        let logged = fs::read_to_string(&log_file).unwrap();
        let expected_pair_cmd = format!("hub pair-local --config {}", hub_toml.display());
        assert!(logged.contains(&expected_pair_cmd), "{logged}");
        assert!(logged.contains("run --summary"), "{logged}");

        // 3b. When `run_initial_sync` is false (startup auto-heal), skips blocking `run --summary`.
        fs::write(&log_file, "").unwrap();
        pair_local_hub_with(home.path(), &fake_mxtp, false, |_, _| ok_bg(&mut bg_calls)).unwrap();
        assert_eq!(bg_calls, 2);
        let logged_no_sync = fs::read_to_string(&log_file).unwrap();
        assert!(
            logged_no_sync.contains(&expected_pair_cmd),
            "{logged_no_sync}"
        );
        assert!(
            !logged_no_sync.contains("run --summary"),
            "{logged_no_sync}"
        );

        // 4. Older mxtp lacking `pair-local` produces a friendly plain-English error without enabling background sync.
        let old_mxtp = home.path().join("old-mxtp");
        fs::write(
            &old_mxtp,
            "#!/bin/sh\necho 'mixtape-hub: unknown command \"pair-local\"' >&2\nexit 1\n",
        )
        .unwrap();
        fs::set_permissions(&old_mxtp, fs::Permissions::from_mode(0o755)).unwrap();
        let old_err =
            pair_local_hub_with(home.path(), &old_mxtp, true, |_, _| ok_bg(&mut bg_calls))
                .unwrap_err();
        assert!(old_err.contains("too old"), "{old_err}");
        assert_eq!(bg_calls, 2);
    }
}
