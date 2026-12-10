//! Setting up a new hub on this macOS or Linux machine: checking what is in place
//! (Tailscale, `mxtp`, its config and service), running the guided zero-terminal Hub wizard
//! (`mxtp hub init ...` -> systemd user service on Linux / launchd agent on macOS ->
//! `mxtp hub setup`), and opening the one-time setup link directly inside Mixtape Desktop
//! (the `"main"` webview never sees the one-time setup token).

use std::fmt;
use std::fs::{self, OpenOptions};
use std::io::Write as _;
#[cfg(unix)]
use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
#[cfg(any(target_os = "linux", target_os = "macos"))]
use std::process::{Command, Stdio};
use std::time::Duration;
#[cfg(any(target_os = "linux", target_os = "macos"))]
use std::time::Instant;

use serde::{Deserialize, Deserializer, Serialize};
use zeroize::Zeroizing;

use crate::pairing::hub_origin;
use crate::process;
use crate::services::ServiceState;

/// The README's one-line installer; the hub's address goes after `--`.
const GET_SH: &str = "curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh | sh -s --";

/// The default hub port.
pub const DEFAULT_PORT: u16 = 7443;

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
    let parent = path
        .parent()
        .ok_or_else(|| "Invalid token file path.".to_owned())?;
    let mut builder = fs::DirBuilder::new();
    builder.recursive(true);
    #[cfg(unix)]
    builder.mode(0o700);
    builder
        .create(parent)
        .map_err(|e| format!("Couldn't create {}: {e}", parent.display()))?;
    let parent_meta = fs::symlink_metadata(parent)
        .map_err(|e| format!("Couldn't inspect {}: {e}", parent.display()))?;
    if parent_meta.file_type().is_symlink() || !parent_meta.is_dir() {
        return Err(format!(
            "Refusing to write token inside symlink or non-directory {}.",
            parent.display()
        ));
    }
    if let Ok(meta) = fs::symlink_metadata(path)
        && (meta.file_type().is_symlink() || meta.is_dir())
    {
        return Err(format!(
            "Refusing to overwrite symlink or directory {}.",
            path.display()
        ));
    }
    let mut rnd = [0_u8; 8];
    let _ = getrandom::fill(&mut rnd);
    let tmp = parent.join(format!(
        ".cf-token.tmp-{}-{:016x}",
        std::process::id(),
        u64::from_ne_bytes(rnd)
    ));
    let mut opts = OpenOptions::new();
    opts.create_new(true).write(true);
    #[cfg(unix)]
    opts.mode(0o600);
    let mut file = opts
        .open(&tmp)
        .map_err(|e| format!("Couldn't create token file: {e}"))?;
    if let Err(e) = file
        .write_all(token.trim().as_bytes())
        .and_then(|()| file.write_all(b"\n"))
        .and_then(|()| file.sync_all())
    {
        drop(file);
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't write tunnel token: {e}"));
    }
    #[cfg(unix)]
    if let Err(e) = file.set_permissions(fs::Permissions::from_mode(0o600)) {
        drop(file);
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't secure tunnel token permissions: {e}"));
    }
    drop(file);
    if let Err(e) = fs::rename(&tmp, path) {
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't save tunnel token: {e}"));
    }
    Ok(())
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
    let origin = fs::read_to_string(home.join(".config/mixtape/hub.toml"))
        .ok()
        .and_then(|t| read_public_url(&t))
        .ok_or(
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
    let bind_addr = format!("127.0.0.1:{DEFAULT_PORT}");
    while Instant::now() < deadline {
        if std::net::TcpStream::connect(&bind_addr).is_ok() {
            break;
        }
        std::thread::sleep(Duration::from_millis(150));
    }

    if let Some(port) = plan.tailscale_port
        && let Some(ts) = find_tailscale()
    {
        let https_arg = format!("--https={port}");
        let upstream = format!("http://127.0.0.1:{DEFAULT_PORT}");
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
        use std::os::unix::fs::symlink;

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
        use std::os::unix::fs::symlink;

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
}
