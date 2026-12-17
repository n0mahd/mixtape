//! mixtape-hub: the composition root for the hub.
//!
//! Reads its config (default `~/.config/mixtape/hub.toml`, or the path in `MIXTAPE_HUB_CONFIG`),
//! then serves the UI in either:
//! - `auth = "tailscale"` (default): a Unix socket readable only by this user, fronted by
//!   `tailscale serve`; the login counts only on connections from tailscaled's user (`serve_uid`).
//! - `auth = "passkey"`: standalone fail-closed passkey-only mode on a TCP address (`bind`,
//!   default `127.0.0.1:7443`) and/or a Unix socket (`socket`), with zero Tailscale dependency.

use std::net::SocketAddr;
use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
use std::path::{Path, PathBuf};

use mixtape_fs::{Sources, discover_projects};
use mixtape_tailscale::{Peer, Serve};
use mixtape_web::{Access, AppState};
use serde::Deserialize;
use tokio::net::{TcpListener, UnixListener};

pub mod init;
mod keystore_cmd;
pub mod relay;
pub mod tunnel;
pub mod tunnel_ws;

/// Default TCP address in `auth = "passkey"` mode when neither `bind` nor `socket` is set.
/// Always loopback so the hub never silently exposes itself on `0.0.0.0`.
pub(crate) const DEFAULT_PASSKEY_BIND: &str = "127.0.0.1:7443";

/// How the hub authenticates browser requests.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "lowercase")]
enum AuthMode {
    /// Behind `tailscale serve` on a Unix socket with `SO_PEERCRED` + `allowed_logins`.
    #[default]
    Tailscale,
    /// Standalone passkey-only mode (no Tailscale): fail-closed browser sessions and
    /// bearer-authenticated APIs over TCP (`bind`) and/or Unix socket (`socket`).
    Passkey,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct Config {
    /// Authentication mode: `"tailscale"` (default) or `"passkey"`.
    #[serde(default)]
    auth: AuthMode,
    /// TCP listen address in `auth = "passkey"` mode, such as `"127.0.0.1:7443"`.
    /// Defaults to `"127.0.0.1:7443"` in passkey mode when `socket` is also unset.
    bind: Option<String>,
    /// The socket to listen on. Default in Tailscale mode: `$XDG_RUNTIME_DIR/mixtape/hub.sock`.
    /// Optional in `auth = "passkey"` mode (usable alongside or instead of `bind`).
    socket: Option<String>,
    /// Name shown in the UI. Default: this machine's hostname.
    hub_name: Option<String>,
    /// Tailscale logins allowed in, such as `user@github`. Required in `auth = "tailscale"`
    /// mode; must be omitted or empty in `auth = "passkey"` mode.
    #[serde(default)]
    allowed_logins: Vec<String>,
    /// The user id tailscaled runs as. The hub believes the login `tailscale serve` sends
    /// only on connections from it, so other processes can't claim one. Default 0 (root).
    serve_uid: Option<u32>,
    knowledge: String,
    public_skills: Option<String>,
    /// Folder whose git repos with agent files count as projects.
    projects_dir: Option<String>,
    /// The user's other machines, shown as not paired until they pair (phase 3).
    #[serde(default)]
    machines: Vec<String>,
    /// The address people open, such as `https://hub.example.ts.net:7443` or
    /// `https://hub.example.com`. Passkeys are tied to it; required in `auth = "passkey"`
    /// mode, and without it Tailscale mode stays read-only.
    public_url: Option<String>,
    /// Passkeys and settings. Default: as systemd's `StateDirectory=` (`default_state_dir`).
    state_dir: Option<String>,
    /// Minutes after start during which the first passkey can be made from the browser by
    /// an allowed Tailscale login, while none exists. Default 30; 0 turns it off. Ignored
    /// in `auth = "passkey"` mode (which always requires a one-time setup link).
    first_run_minutes: Option<u64>,
    /// Where the public artifact listener listens, such as `127.0.0.1:8787` (decision
    /// 0111). It serves public artifacts and share links only, never the hub; put a proxy
    /// in front of it. Unset: no public artifacts, share links or domains.
    artifact_bind: Option<String>,
    /// The share links' address, such as `https://share.example.org`.
    artifact_public_url: Option<String>,
    /// How much the artifact store may hold, in megabytes. Default 5120.
    artifact_quota_mb: Option<u64>,
    /// The DNS server domain checks ask, such as `9.9.9.9:53`. Default: the first
    /// `nameserver` in `/etc/resolv.conf`.
    artifact_dns_resolver: Option<String>,
    /// Optional stable-hostname outbound tunnel (`provider = "cloudflare"` or `"relay"`),
    /// usable only with `auth = "passkey"` and a TCP `bind` listener.
    #[serde(default)]
    tunnel: Option<tunnel::TunnelConfig>,
}

/// Validated listener configuration derived from [`Config`].
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum ListenPlan {
    TailscaleSocket {
        serve_uid: u32,
    },
    Passkey {
        tcp: Option<SocketAddr>,
        socket: Option<String>,
    },
}

/// Validates `public_url` for WebAuthn passkey compatibility: requires a stable domain
/// over `https://` (or `http://localhost:<port>` for local testing), rejecting bare IPs
/// and ephemeral random-hostname quick tunnels.
pub(crate) fn validate_public_url(raw: &str) -> Result<(), String> {
    let url = mixtape_signer::Url::parse(raw)
        .map_err(|e| format!("public_url {raw:?} isn't a valid URL: {e}"))?;
    let host = url
        .host_str()
        .ok_or_else(|| format!("public_url {raw:?} has no host"))?;
    if host
        .trim_matches(['[', ']'])
        .parse::<std::net::IpAddr>()
        .is_ok()
    {
        return Err(
            "public_url must use a domain name, not an IP address (WebAuthn passkeys require a domain; use http://localhost:<port> for local testing)"
                .to_owned(),
        );
    }
    if tunnel_ws::is_ephemeral_tunnel_host(host) {
        return Err(format!(
            "public_url host {host:?} is an ephemeral tunnel domain that changes on restart; WebAuthn passkeys are cryptographically bound to the hostname (rp_id) and would break. Use a stable domain (a named Cloudflare Tunnel, `mxtp relay`, or your own reverse proxy)"
        ));
    }
    let local = url.scheme() == "http" && host == "localhost";
    if url.scheme() != "https" && !local {
        return Err(
            "public_url must be https://... (or http://localhost:<port> for local testing)"
                .to_owned(),
        );
    }
    Ok(())
}

/// Validates mode-specific config invariants before opening state or binding sockets.
pub(crate) fn validate_config(config: &Config) -> Result<ListenPlan, String> {
    match config.auth {
        AuthMode::Tailscale => {
            if config.allowed_logins.is_empty() {
                return Err("allowed_logins is empty, so nobody could get in".to_owned());
            }
            if config.bind.is_some() {
                return Err(
                    "bind can only be used with auth = \"passkey\" (Tailscale mode listens on a Unix socket so tailscaled's peer UID can be checked)"
                        .to_owned(),
                );
            }
            if config.tunnel.is_some() {
                return Err(
                    "[tunnel] can only be used with auth = \"passkey\" (Tailscale mode uses `tailscale serve`)"
                        .to_owned(),
                );
            }
            Ok(ListenPlan::TailscaleSocket {
                serve_uid: config.serve_uid.unwrap_or(Serve::DEFAULT_UID),
            })
        }
        AuthMode::Passkey => {
            if !config.allowed_logins.is_empty() {
                return Err(
                    "allowed_logins cannot be set when auth = \"passkey\" (Tailscale headers are ignored in passkey mode; remove allowed_logins or set auth = \"tailscale\")"
                        .to_owned(),
                );
            }
            if config.serve_uid.is_some() {
                return Err(
                    "serve_uid cannot be set when auth = \"passkey\" (Tailscale peer checks are not used in passkey mode)"
                        .to_owned(),
                );
            }
            let Some(public_url) = config.public_url.as_deref() else {
                return Err(
                    "public_url must be set when auth = \"passkey\" (use https://... or http://localhost:<port> for local testing)"
                        .to_owned(),
                );
            };
            validate_public_url(public_url)?;
            let tcp = match (config.bind.as_deref(), config.socket.as_deref()) {
                (Some(b), _) => Some(b.parse::<SocketAddr>().map_err(|_| {
                    format!("bind {b:?} isn't a valid IP:port address (such as \"{DEFAULT_PASSKEY_BIND}\")")
                })?),
                (None, None) => Some(
                    DEFAULT_PASSKEY_BIND
                        .parse::<SocketAddr>()
                        .expect("default bind is a valid socket address"),
                ),
                (None, Some(_)) => None,
            };
            if let Some(t) = &config.tunnel {
                if tcp.is_none() {
                    return Err(
                        "[tunnel] requires a TCP bind address (set bind = \"127.0.0.1:7443\" instead of socket-only)"
                            .to_owned(),
                    );
                }
                tunnel::validate_tunnel_config(t)?;
            }
            Ok(ListenPlan::Passkey {
                tcp,
                socket: config.socket.clone(),
            })
        }
    }
}

/// The first `nameserver` in `/etc/resolv.conf`, on port 53.
fn system_resolver() -> Option<std::net::SocketAddr> {
    let text = std::fs::read_to_string("/etc/resolv.conf").ok()?;
    resolver_from(&text)
}

fn resolver_from(text: &str) -> Option<std::net::SocketAddr> {
    text.lines().find_map(|l| {
        let mut words = l.split_whitespace();
        (words.next() == Some("nameserver"))
            .then(|| words.next())
            .flatten()
            .and_then(|ip| ip.split('%').next()?.parse::<std::net::IpAddr>().ok())
            .map(|ip| std::net::SocketAddr::new(ip, 53))
    })
}

/// The artifact store under the state folder, when the hub can write, and how its public
/// side is set up.
fn artifacts(
    home: &Path,
    config: &Config,
    can_write: bool,
) -> Option<(
    std::sync::Arc<mixtape_fs::artifacts::FsArtifactStore>,
    mixtape_web::ArtifactConfig,
)> {
    if !can_write {
        return None;
    }
    let mut key = [0u8; 32];
    getrandom::fill(&mut key).unwrap_or_else(|e| fail(format!("no randomness: {e}")));
    let quota = config
        .artifact_quota_mb
        .map_or(mixtape_core::artifacts::limits::DEFAULT_QUOTA_BYTES, |mb| {
            mb.saturating_mul(1 << 20)
        });
    let store = mixtape_fs::artifacts::FsArtifactStore::open(
        &state_dir(home, config).join("artifacts"),
        quota,
        key,
    )
    .map_err(|e| tracing::warn!("Artifacts is off: the store can't open: {e}"))
    .ok()?;
    let dns_resolver = match config.artifact_dns_resolver.as_deref() {
        Some(r) => Some(
            r.parse::<std::net::SocketAddr>()
                .or_else(|_| {
                    r.parse::<std::net::IpAddr>()
                        .map(|ip| std::net::SocketAddr::new(ip, 53))
                })
                .unwrap_or_else(|_| fail(format!("artifact_dns_resolver {r:?} isn't an address"))),
        ),
        None => system_resolver(),
    };
    Some((
        std::sync::Arc::new(store),
        mixtape_web::ArtifactConfig {
            public_url: config.artifact_public_url.clone(),
            bind: config.artifact_bind.clone(),
            dns_resolver,
        },
    ))
}

pub(crate) fn expand(home: &Path, p: &str) -> PathBuf {
    p.strip_prefix("~/")
        .map_or_else(|| PathBuf::from(p), |rest| home.join(rest))
}

fn hostname() -> String {
    mixtape_fs::machine_hostname()
}

pub(crate) fn fail(msg: impl std::fmt::Display) -> ! {
    eprintln!("mixtape-hub: {msg}");
    std::process::exit(1);
}

pub(crate) fn config_path(home: &Path) -> PathBuf {
    std::env::var_os("MIXTAPE_HUB_CONFIG")
        .map_or_else(|| home.join(".config/mixtape/hub.toml"), PathBuf::from)
}

fn load_config(home: &Path) -> Config {
    let config_path = config_path(home);
    let text = std::fs::read_to_string(&config_path)
        .unwrap_or_else(|e| fail(format!("can't read {}: {e}", config_path.display())));
    toml::from_str(&text)
        .unwrap_or_else(|e| fail(format!("{} isn't valid: {e}", config_path.display())))
}

fn state_dir(home: &Path, config: &Config) -> PathBuf {
    config.state_dir.as_deref().map_or_else(
        || {
            default_state_dir(
                home,
                std::env::var_os("STATE_DIRECTORY"),
                std::env::var_os("XDG_STATE_HOME"),
            )
        },
        |d| expand(home, d),
    )
}

/// How the MCP servers the hub runs are walled off: bubblewrap from `/usr/bin` or `/bin`
/// (or `MIXTAPE_HUB_BWRAP`; root's alone either way), checked once now, and what they never
/// see besides the hub's home and state folder (its config, the knowledge and public
/// skills checkouts, the projects folder and its runtime folder; the project repos are
/// added once found).
fn hub_walls(home: &Path, config: &Config) -> mixtape_gateway::sandbox::Walls {
    let chosen = std::env::var_os("MIXTAPE_HUB_BWRAP").map(PathBuf::from);
    let isolation = mixtape_gateway::sandbox::Isolation::detect(chosen.as_deref());
    if isolation.refusal().is_none() {
        tracing::info!("{}", isolation.describe());
    } else {
        tracing::warn!("{}", isolation.describe());
    }
    let file = config_path(home);
    let mut hidden = vec![file.clone()];
    hidden.extend(file.parent().map(Path::to_path_buf));
    hidden.push(expand(home, &config.knowledge));
    hidden.extend(config.public_skills.as_deref().map(|p| expand(home, p)));
    hidden.extend(config.projects_dir.as_deref().map(|p| expand(home, p)));
    hidden.push(state_dir(home, config));
    hidden.extend(std::env::var_os("XDG_RUNTIME_DIR").map(PathBuf::from));
    mixtape_gateway::sandbox::Walls { isolation, hidden }
}

/// The state folder as systemd's `StateDirectory=mixtape-hub` makes it for a user service,
/// so `mixtape-hub setup` from a shell and the service agree: `$STATE_DIRECTORY` (the first
/// one, if systemd lists several) when set, else `$XDG_STATE_HOME/mixtape-hub`, else
/// `~/.local/state/mixtape-hub`. Relative values are ignored, as the XDG spec says.
fn default_state_dir(
    home: &Path,
    state_directory: Option<std::ffi::OsString>,
    xdg_state_home: Option<std::ffi::OsString>,
) -> PathBuf {
    let absolute = |p: PathBuf| p.is_absolute().then_some(p);
    state_directory
        .and_then(|v| {
            v.to_str()
                .and_then(|s| s.split(':').next())
                .map(PathBuf::from)
        })
        .and_then(absolute)
        .or_else(|| {
            xdg_state_home
                .map(PathBuf::from)
                .and_then(absolute)
                .map(|x| x.join("mixtape-hub"))
        })
        .unwrap_or_else(|| home.join(".local/state/mixtape-hub"))
}

const USAGE: &str = "usage: mxtp hub [serve]                    serve the hub (Tailscale or standalone passkey mode)
       mxtp hub init [options]             initialize hub.toml and starter ~/Knowledge (zero-TOML setup)
       mxtp hub setup                      print a one-time link (and QR code) to add a passkey
       mxtp hub pair-local [--config <path>] [--force]
                                           pair this machine with its own running local hub over HTTP
       mxtp hub pair-code                  print a one-time pairing code and command for another machine
       mxtp hub token <name>               create a CLI token for managing machines remotely
       mxtp relay [options]                run the self-hostable reverse-tunnel relay server

Auth modes in hub.toml:
  auth = \"tailscale\"  (default) Unix socket behind `tailscale serve` with `allowed_logins`
  auth = \"passkey\"    Standalone TCP/socket listener with fail-closed passkey auth (no Tailscale)";

/// Metadata loaded from `hub.toml` and `<state_dir>` for `mxtp hub pair-local`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct LocalPairContext {
    pub origin: String,
    pub hub_name: String,
    pub state_dir: PathBuf,
    pub has_owner_keys: bool,
}

/// Upper bound on `hub.toml` read by [`load_local_pair_context`].
const MAX_LOCAL_CONFIG_BYTES: u64 = 256 * 1024;
/// Upper bound on JSON state files (`passkeys.json`, `clients.json`, `gateway-tokens.json`)
/// read by local-pairing helpers.
const MAX_LOCAL_STATE_JSON_BYTES: u64 = 4 * 1024 * 1024;

/// Loads `hub.toml` (from `config_override`, `MIXTAPE_HUB_CONFIG`, or `~/.config/mixtape/hub.toml`)
/// and inspects `<state_dir>/passkeys.json` read-only for `mxtp hub pair-local`.
///
/// Refuses symlinks (on parent directory or file), non-regular files, and oversized files.
///
/// # Errors
/// If the config or passkeys file cannot be safely read or parsed, or `public_url` is unset
/// or invalid.
pub fn load_local_pair_context(
    home: &Path,
    config_override: Option<&Path>,
) -> Result<LocalPairContext, String> {
    let path = config_override.map_or_else(|| config_path(home), Path::to_path_buf);
    let raw = mixtape_fs::safe_path::read_bounded_regular(&path, MAX_LOCAL_CONFIG_BYTES)
        .map_err(|e| format!("can't read {}: {e}", path.display()))?;
    let text =
        String::from_utf8(raw).map_err(|e| format!("{} isn't valid UTF-8: {e}", path.display()))?;
    let config: Config =
        toml::from_str(&text).map_err(|e| format!("{} isn't valid: {e}", path.display()))?;
    let raw_url = config.public_url.as_deref().ok_or_else(|| {
        "public_url isn't set in hub.toml, so machines can't pair with this hub".to_owned()
    })?;
    let parsed = mixtape_signer::Url::parse(raw_url)
        .map_err(|e| format!("public_url isn't a valid address: {e}"))?;
    let origin = parsed.origin().ascii_serialization();
    let hub_name = config.hub_name.clone().unwrap_or_else(hostname);
    let state = state_dir(home, &config);
    let passkeys_path = state.join("passkeys.json");
    let has_owner_keys = match mixtape_fs::safe_path::read_bounded_regular(
        &passkeys_path,
        MAX_LOCAL_STATE_JSON_BYTES,
    ) {
        Ok(bytes) => mixtape_signer::store_has_keys(&bytes)
            .map_err(|e| format!("{} isn't valid: {e}", passkeys_path.display()))?,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => false,
        Err(e) => return Err(format!("can't read {}: {e}", passkeys_path.display())),
    };
    Ok(LocalPairContext {
        origin,
        hub_name,
        state_dir: state,
        has_owner_keys,
    })
}

/// Read-only check of whether `client_id` is still an active (non-revoked) paired client in
/// `<state_dir>/clients.json` AND has an active (non-revoked) gateway token in
/// `<state_dir>/gateway-tokens.json`. Never writes to either file, and fails closed on
/// missing files, symlinks, non-regular files, oversized files, or corrupt JSON.
#[must_use]
pub fn client_is_active(state_dir: &Path, client_id: &str) -> bool {
    let clients_path = state_dir.join("clients.json");
    let Ok(clients_bytes) =
        mixtape_fs::safe_path::read_bounded_regular(&clients_path, MAX_LOCAL_STATE_JSON_BYTES)
    else {
        return false;
    };
    let Ok(clients) = serde_json::from_slice::<Vec<mixtape_web::clients::Client>>(&clients_bytes)
    else {
        return false;
    };
    if !clients.iter().any(|c| c.id == client_id) {
        return false;
    }
    let gw_path = state_dir.join("gateway-tokens.json");
    let Ok(gw_bytes) =
        mixtape_fs::safe_path::read_bounded_regular(&gw_path, MAX_LOCAL_STATE_JSON_BYTES)
    else {
        return false;
    };
    let Ok(records) = serde_json::from_slice::<Vec<mixtape_gateway::tokens::Record>>(&gw_bytes)
    else {
        return false;
    };
    let mut found_active = false;
    for rec in &records {
        if rec.client == client_id {
            if !rec.active() {
                return false;
            }
            found_active = true;
        }
    }
    found_active
}

/// Issues a single-use pairing code in `<state_dir>/pairing-codes.json` without requiring
/// `dist/` client builds, for `mxtp hub pair-local`.
///
/// # Errors
/// If `pairing-codes.json` cannot be written.
pub fn issue_local_pairing_code(state_dir: &Path) -> Result<String, String> {
    mixtape_signer::setup::issue_pairing(state_dir, mixtape_web::install::PAIRING_TTL)
        .map_err(|e| format!("can't write the pairing code: {e}"))
}

/// The hub's public origin from `public_url`.
fn public_origin(config: &Config) -> String {
    let Some(url) = config.public_url.as_deref() else {
        fail("public_url isn't set in the config, so machines can't pair with this hub");
    };
    mixtape_signer::Url::parse(url)
        .unwrap_or_else(|e| fail(format!("public_url isn't a valid address: {e}")))
        .origin()
        .ascii_serialization()
}

/// The hub's origin, a fresh pairing code, and whether `dist/` holds client builds.
fn pairing(home: &Path, config: &Config) -> (String, String, bool) {
    let origin = public_origin(config);
    let state = state_dir(home, config);
    let has_builds = mixtape_web::install::has_builds(&state);
    let code = mixtape_signer::setup::issue_pairing(&state, mixtape_web::install::PAIRING_TTL)
        .unwrap_or_else(|e| fail(format!("can't write the pairing code: {e}")));
    (origin, code, has_builds)
}

/// `mixtape-hub token <name>`: creates a revocable CLI token for another workstation.
fn create_token(home: &Path, config: &Config, name: &str) {
    let origin = public_origin(config);
    let tokens = mixtape_web::tokens::CliTokens::open(&state_dir(home, config));
    let (record, raw) = tokens.create(name).unwrap_or_else(|e| fail(e));
    println!(
        "Created CLI token \"{}\" (shown once; revoke anytime in Settings → CLI tokens).\n\nRun on that machine, and paste the token when it asks (it stays out of shell history):\n\n  mxtp login {origin}\n\nToken:\n\n  {raw}",
        record.name
    );
}

/// `mixtape-hub pair-code`: a one-time pairing code and command, for copying by hand.
fn pair_code(home: &Path, config: &Config) {
    let (origin, code, has_builds) = pairing(home, config);
    if has_builds {
        let cmd = mixtape_web::install::install_command(&origin, &code);
        println!(
            "On the machine, as the account Mixtape should manage (works once, for 15 minutes):\n\n  {cmd}\n\nOr from another computer:\n\n  ssh you@machine '{cmd}'\n\nOr, from a computer where mxtp has a CLI token (`mixtape-hub token <name>`):\n\n  mxtp machines add you@machine"
        );
    } else {
        println!(
            "Pairing code (works once, for 15 minutes):\n\n  Hub:  {origin}\n  Code: {code}\n\nPaste these into Mixtape Desktop, or run on a machine where mxtp is already installed:\n\n  mxtp pair {origin} {code}\n\nNote: {} (Only needed for `curl {origin}/install | sh`.)",
            mixtape_web::install::NO_BUILDS
        );
    }
}

/// `mixtape-hub setup`: a one-time link to add a passkey, for first setup or lost passkeys.
/// Whoever can run this on the hub already controls it.
fn setup(home: &Path, config: &Config) {
    let Some(url) = config.public_url.as_deref() else {
        fail("public_url isn't set in the config, so Mixtape is read-only and has no passkeys");
    };
    let ttl = std::time::Duration::from_mins(15);
    let token = mixtape_signer::setup::issue(&state_dir(home, config), ttl)
        .unwrap_or_else(|e| fail(format!("can't write the setup link: {e}")));
    let link = format!("{}/setup/{token}", url.trim_end_matches('/'));
    println!("Open this link to add a passkey (works once, for 15 minutes):\n\n  {link}\n");
    if let Ok(code) = qrcode::QrCode::new(link.as_bytes()) {
        let qr = code
            .render::<qrcode::render::unicode::Dense1x2>()
            .dark_color(qrcode::render::unicode::Dense1x2::Light)
            .light_color(qrcode::render::unicode::Dense1x2::Dark)
            .quiet_zone(true)
            .build();
        println!("Or scan it with your phone:\n\n{qr}");
    }
}

/// Runs a subcommand, if one was given. Returns false to serve the hub.
fn subcommand(home: &Path, args: &[String]) -> bool {
    match args.first().map(String::as_str) {
        None | Some("serve") => return false,
        Some("init") => init::run_cli(home, &args[1..]),
        Some("setup") => setup(home, &load_config(home)),
        Some("pair-code") => pair_code(home, &load_config(home)),
        Some("token") => {
            let [_, name] = args else {
                fail(format!("token takes a name, such as workstation\n{USAGE}"));
            };
            create_token(home, &load_config(home), name);
        }
        Some("keystore") => {
            keystore_cmd::run(&state_dir(home, &load_config(home)), &args[1..])
                .unwrap_or_else(|e| fail(e));
        }
        // The hub runs no SSH (decision "Remove SSH from the hub"); say where the command went.
        Some("add-machine") => fail(
            "the hub no longer installs over SSH. From your own computer run `mxtp machines add you@host` (after `mxtp login`), or `mxtp hub pair-code` for the command to run on the machine",
        ),
        Some("-h" | "--help" | "help") => println!("{USAGE}\n{}", keystore_cmd::USAGE),
        Some(other) => fail(format!(
            "unknown command {other:?}\n{USAGE}\n{}",
            keystore_cmd::USAGE
        )),
    }
    true
}

/// Logs to stderr at `info`, or as `RUST_LOG` says: `warn`, `mixtape_web=debug`, or
/// `info,mixtape_gateway=trace` (a level for everything and one per crate). A directive
/// that doesn't parse is ignored rather than stopping the hub.
pub(crate) fn init_logging() {
    use tracing_subscriber::layer::SubscriberExt as _;
    use tracing_subscriber::util::SubscriberInitExt as _;
    let filter = std::env::var("RUST_LOG")
        .ok()
        .and_then(|v| log_filter(&v))
        .unwrap_or_else(|| {
            tracing_subscriber::filter::Targets::new()
                .with_default(tracing_subscriber::filter::LevelFilter::INFO)
        });
    tracing_subscriber::registry()
        .with(tracing_subscriber::fmt::layer())
        .with(filter)
        .init();
}

/// `RUST_LOG` as per-target levels; `None` when it is empty or doesn't parse.
fn log_filter(value: &str) -> Option<tracing_subscriber::filter::Targets> {
    let value = value.trim();
    if value.is_empty() {
        return None;
    }
    value.parse().ok()
}

/// Runs the hub CLI or server with `args` (excluding `argv[0]` and any leading `hub`).
pub fn run(args: &[String]) {
    let home = PathBuf::from(std::env::var_os("HOME").unwrap_or_else(|| fail("HOME is not set")));
    if subcommand(&home, args) {
        return;
    }
    let rt = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(4)
        .enable_all()
        .build()
        .unwrap_or_else(|e| fail(format!("can't start async runtime: {e}")));
    let restart_exe = rt.block_on(run_async(&home));
    // Drain and drop the runtime (and all bound sockets/tasks) before re-execing in place.
    rt.shutdown_timeout(std::time::Duration::from_secs(2));
    if let Some(exec_path) = restart_exe {
        exec_updated_binary(&exec_path);
    }
}

/// Replaces this running process in place with the newly installed Hub binary, preserving
/// PID (so systemd `Restart=on-failure` keeps tracking the service), command-line arguments,
/// and environment variables without any `unsafe` code.
///
/// If `exec` fails, exits non-zero (`1`) so systemd restarts the unit cleanly.
fn exec_updated_binary(exec_path: &Path) -> ! {
    use std::os::unix::process::CommandExt as _;
    let args: Vec<std::ffi::OsString> = std::env::args_os().skip(1).collect();
    tracing::info!(
        "re-executing updated hub binary {} with {} arg(s)",
        exec_path.display(),
        args.len()
    );
    let err = std::process::Command::new(exec_path).args(&args).exec();
    tracing::error!(
        "failed to re-exec updated hub binary {}: {err}",
        exec_path.display()
    );
    eprintln!(
        "mixtape-hub: failed to re-exec updated binary {}: {err}",
        exec_path.display()
    );
    std::process::exit(1);
}

/// Runs the self-hostable reverse-tunnel relay server (`mxtp relay`).
pub fn run_relay(args: &[String]) {
    relay::run(args);
}

/// Upgrades a legacy X25519 hub keystore (and its cookie vault at
/// `<state_dir>/cookies/vault`, if present) to hybrid post-quantum (`ML-KEM-768 + X25519`)
/// on hub startup.
///
/// Fast, idempotent no-op with zero writes when the keystore is already pure post-quantum
/// or has no identity file yet. Returns `Ok(true)` if an upgrade (or resume of an
/// interrupted upgrade) completed, or `Ok(false)` if no upgrade was needed.
///
/// # Errors
/// If the keystore cannot be opened, inspected, or atomically upgraded. Existing keys and
/// secrets remain intact and decryptable on failure.
pub fn upgrade_keystore_on_startup(
    state_dir: &Path,
) -> Result<bool, mixtape_keystore::KeystoreError> {
    let identity_path = state_dir.join("keystore").join("identity.txt");
    match std::fs::symlink_metadata(&identity_path) {
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(false),
        Err(e) => return Err(e.into()),
    }
    let keystore = mixtape_keystore::Keystore::open(state_dir)?;
    if keystore.is_post_quantum()? {
        return Ok(false);
    }
    let upgraded = keystore.upgrade_to_post_quantum()?;
    if upgraded {
        tracing::info!("upgraded hub keystore to hybrid post-quantum (ML-KEM-768 + X25519)");
    }
    Ok(upgraded)
}

fn announce_startup_auth(
    auth: AuthMode,
    writer: Option<&mixtape_web::Writer>,
    state_path: &Path,
    first_run: std::time::Duration,
) {
    match (auth, writer) {
        (AuthMode::Passkey, Some(w)) if !w.signer.has_keys() => {
            let ttl = std::time::Duration::from_mins(15);
            let token = mixtape_signer::setup::issue(state_path, ttl)
                .unwrap_or_else(|e| fail(format!("can't mint the first-run setup link: {e}")));
            let link = format!("{}/setup/{token}", w.origin().trim_end_matches('/'));
            eprintln!("\nOpen this one-time link to register your first passkey: {link}");
            eprintln!(
                "(Works once, for 15 minutes. Run `mxtp hub setup` anytime for a new link.)\n"
            );
            tracing::warn!(
                "no passkey yet: minted a one-time 15-minute setup link (run `mxtp hub setup` for a new one)"
            );
        }
        (AuthMode::Passkey, None) => fail("public_url must be set when auth = \"passkey\""),
        (AuthMode::Tailscale, None) => {
            tracing::info!("no public_url in the config, so Mixtape is read-only");
        }
        (AuthMode::Tailscale, Some(w)) if w.first_run_open() => tracing::warn!(
            "no passkey yet: open {}/signin within {} minutes to create one, or run `mxtp hub setup` for a link",
            w.origin(),
            first_run.as_secs() / 60
        ),
        (AuthMode::Tailscale, Some(w)) if !w.signer.has_keys() => {
            tracing::warn!("no passkey yet: run `mxtp hub setup` for a link to create one");
        }
        (AuthMode::Passkey | AuthMode::Tailscale, Some(_)) => {}
    }
}

/// Maximum time graceful HTTP shutdown waits for active keep-alive or in-flight
/// connections to drain after shutdown/restart is signaled so a stalled socket can never
/// hang in-place `exec_updated_binary` indefinitely.
const SHUTDOWN_DRAIN_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(8);

/// Drives `server` until it exits on its own or until `shutdown_started` becomes `true`,
/// allowing at most `drain_timeout` for in-flight/keep-alive connections to close once
/// shutdown begins.
async fn drive_with_bounded_drain<F>(
    server: F,
    mut shutdown_started: tokio::sync::watch::Receiver<bool>,
    drain_timeout: std::time::Duration,
) -> std::io::Result<()>
where
    F: std::future::IntoFuture<Output = std::io::Result<()>>,
{
    let server = server.into_future();
    tokio::pin!(server);
    let stopped = tokio::select! {
        res = &mut server => return res,
        () = async {
            let _ = shutdown_started.wait_for(|v| *v).await;
        } => true,
    };
    if stopped {
        if let Ok(res) = tokio::time::timeout(drain_timeout, &mut server).await {
            return res;
        }
        tracing::warn!(
            "graceful shutdown drain timed out after {}s; proceeding with shutdown",
            drain_timeout.as_secs()
        );
    }
    Ok(())
}

async fn serve_tailscale(
    home: &Path,
    state: AppState,
    allowed_logins: Vec<String>,
    socket: Option<&str>,
    serve_uid: u32,
    restart_rx: tokio::sync::watch::Receiver<Option<PathBuf>>,
) {
    let events = state.clone();
    let serve = Serve::new(serve_uid);
    let app = mixtape_web::router(state, Access::new(allowed_logins, serve));
    let listener = bind_socket(home, socket, serve.uid());
    let (stop_tx, stop_rx) = tokio::sync::watch::channel(false);
    let mut srv_rx = stop_rx.clone();
    let stop_task = tokio::spawn(async move {
        shutdown_signal(events, restart_rx).await;
        let _ = stop_tx.send(true);
    });
    let srv = axum::serve(listener, app.into_make_service_with_connect_info::<Peer>())
        .with_graceful_shutdown(async move {
            let _ = srv_rx.wait_for(|v| *v).await;
        });
    drive_with_bounded_drain(srv, stop_rx, SHUTDOWN_DRAIN_TIMEOUT)
        .await
        .unwrap_or_else(|e| fail(e));
    stop_task.abort();
}

async fn serve_passkey(
    home: &Path,
    state: AppState,
    tcp: Option<SocketAddr>,
    socket: Option<String>,
    prepared_tunnel: Option<tunnel::PreparedTunnel>,
    restart_rx: tokio::sync::watch::Receiver<Option<PathBuf>>,
) {
    let events = state.clone();
    let app = mixtape_web::router(state, Access::passkey_only());
    let (tcp_listener, bound_tcp) = match tcp {
        Some(addr) => {
            if !addr.ip().is_loopback() {
                tracing::warn!(
                    "hub is listening on non-loopback address {addr}: put a TLS reverse proxy (Caddy, nginx, Cloudflare Tunnel) in front of it, or bind 127.0.0.1 so only the proxy reaches the hub"
                );
            }
            let listener = TcpListener::bind(addr)
                .await
                .unwrap_or_else(|e| fail(format!("can't listen on {addr}: {e}")));
            let bound = listener.local_addr().unwrap_or(addr);
            tracing::info!("listening on {bound} (passkey-only mode)");
            (Some(listener), Some(bound))
        }
        None => (None, None),
    };
    let unix_listener = socket
        .as_deref()
        .map(|path| bind_passkey_socket(home, path));

    let (stop_tx, stop_rx) = tokio::sync::watch::channel(false);
    let tunnel_handle = match (prepared_tunnel, bound_tcp) {
        (Some(t), Some(local_addr)) => {
            Some(t.spawn(tunnel::normalize_local_addr(local_addr), stop_rx.clone()))
        }
        (Some(_), None) => fail("[tunnel] requires a TCP bind listener"),
        (None, _) => None,
    };

    let stop_task = tokio::spawn(async move {
        shutdown_signal(events, restart_rx).await;
        let _ = stop_tx.send(true);
    });

    let drain_rx = stop_rx.clone();
    match (tcp_listener, unix_listener) {
        (Some(tcp_l), Some(unix_l)) => {
            let mut rx_tcp = stop_rx.clone();
            let mut rx_unix = stop_rx;
            let tcp_srv = axum::serve(tcp_l, app.clone()).with_graceful_shutdown(async move {
                let _ = rx_tcp.wait_for(|v| *v).await;
            });
            let unix_srv = axum::serve(unix_l, app).with_graceful_shutdown(async move {
                let _ = rx_unix.wait_for(|v| *v).await;
            });
            drive_with_bounded_drain(
                async move {
                    tokio::try_join!(tcp_srv, unix_srv)?;
                    Ok(())
                },
                drain_rx,
                SHUTDOWN_DRAIN_TIMEOUT,
            )
            .await
            .unwrap_or_else(|e| fail(e));
        }
        (Some(tcp_l), None) => {
            let mut rx = stop_rx;
            let tcp_srv = axum::serve(tcp_l, app).with_graceful_shutdown(async move {
                let _ = rx.wait_for(|v| *v).await;
            });
            drive_with_bounded_drain(tcp_srv, drain_rx, SHUTDOWN_DRAIN_TIMEOUT)
                .await
                .unwrap_or_else(|e| fail(e));
        }
        (None, Some(unix_l)) => {
            let mut rx = stop_rx;
            let unix_srv = axum::serve(unix_l, app).with_graceful_shutdown(async move {
                let _ = rx.wait_for(|v| *v).await;
            });
            drive_with_bounded_drain(unix_srv, drain_rx, SHUTDOWN_DRAIN_TIMEOUT)
                .await
                .unwrap_or_else(|e| fail(e));
        }
        (None, None) => fail("passkey mode requires a TCP bind or Unix socket"),
    }
    if let Some(handle) = tunnel_handle {
        let _ = tokio::time::timeout(std::time::Duration::from_secs(3), handle).await;
    }
    stop_task.abort();
}

// Four workers serve the hub's pages and streams; blocking work (git, packs, the scanner)
// runs on tokio's separate blocking pool, which is not capped by this.
async fn run_async(home: &Path) -> Option<PathBuf> {
    init_logging();
    let config = load_config(home);
    let listen_plan = validate_config(&config).unwrap_or_else(|e| fail(e));
    let prepared_tunnel = config
        .tunnel
        .as_ref()
        .map(|t| tunnel::PreparedTunnel::prepare(home, t).unwrap_or_else(|e| fail(e)));

    let mut walls = hub_walls(home, &config);
    let projects = config.projects_dir.as_deref().map_or_else(Vec::new, |dir| {
        let (projects, problems) = discover_projects(&expand(home, dir));
        for p in problems {
            tracing::warn!("{}: {}", p.path, p.message);
        }
        projects
    });
    tracing::info!("{} projects registered", projects.len());
    let sources = Sources {
        knowledge: expand(home, &config.knowledge),
        public_skills: config.public_skills.as_deref().map(|p| expand(home, p)),
        projects,
        home: home.to_path_buf(),
    };
    let hub_name = config.hub_name.clone().unwrap_or_else(hostname);
    let first_run = if config.auth == AuthMode::Passkey {
        if config.first_run_minutes.is_some_and(|m| m > 0) {
            tracing::warn!(
                "first_run_minutes is ignored when auth = \"passkey\": passkey mode requires a one-time setup link"
            );
        }
        std::time::Duration::ZERO
    } else {
        std::time::Duration::from_mins(config.first_run_minutes.unwrap_or(30))
    };
    let state_path = state_dir(home, &config);
    let writer = config.public_url.as_deref().map(|url| {
        mixtape_web::Writer::open(url, &state_path, first_run)
            .unwrap_or_else(|e| fail(format!("can't set up passkeys: {e}")))
    });
    if writer.is_some() {
        upgrade_keystore_on_startup(&state_path)
            .unwrap_or_else(|e| fail(format!("can't upgrade keystore to post-quantum: {e}")));
    }
    announce_startup_auth(config.auth, writer.as_ref(), &state_path, first_run);

    let xdg_state = std::env::var_os("XDG_STATE_HOME").map(PathBuf::from);
    let skills_lock = mixtape_fs::lock::global_lock_path(home, xdg_state.as_deref());
    walls
        .hidden
        .extend(sources.projects.iter().map(|p| p.root.clone()));
    let artifacts = artifacts(home, &config, writer.is_some());
    let bind_from_file = config.artifact_bind.is_some();
    let public_url_from_file = config.artifact_public_url.is_some();
    let public_listener = std::sync::Arc::new(PublicListenerManager::default());
    let (restart_tx, restart_rx) = tokio::sync::watch::channel(None::<PathBuf>);
    let mut state = AppState::new(sources, &hub_name, config.machines.clone(), writer)
        .with_skills_lock(skills_lock)
        .with_hub_walls(walls)
        .with_restart_sender(restart_tx);
    if let Some((store, artifact_config)) = artifacts {
        state = state
            .with_artifacts(store, artifact_config)
            .with_artifact_file_locks(bind_from_file, public_url_from_file)
            .with_public_listener_control(std::sync::Arc::clone(&public_listener)
                as std::sync::Arc<dyn mixtape_web::PublicListenerControl>);
    }
    let _artifact_upkeep = state.spawn_artifact_upkeep();
    spawn_public_artifacts(&state, &public_listener, bind_from_file).await;

    state.load_gateway().await;
    let _auto_update = state.spawn_auto_update_loop(mixtape_web::DEFAULT_AUTO_UPDATE_INTERVAL);
    let _hub_update = state.spawn_hub_update_loop();
    let _background_sync = state.spawn_background_sync();

    match listen_plan {
        ListenPlan::TailscaleSocket { serve_uid } => {
            serve_tailscale(
                home,
                state,
                config.allowed_logins,
                config.socket.as_deref(),
                serve_uid,
                restart_rx.clone(),
            )
            .await;
        }
        ListenPlan::Passkey { tcp, socket } => {
            serve_passkey(
                home,
                state,
                tcp,
                socket,
                prepared_tunnel,
                restart_rx.clone(),
            )
            .await;
        }
    }
    restart_rx.borrow().clone()
}

/// Manages the live isolated public artifact TCP listener (`public_router`), supporting
/// zero-restart start, bind-before-stop rebind, and graceful stop.
#[derive(Debug, Default)]
struct PublicListenerManager {
    running: tokio::sync::Mutex<Option<RunningPublicListener>>,
}

struct RunningPublicListener {
    addr: SocketAddr,
    stop: tokio::sync::watch::Sender<bool>,
    task: tokio::task::JoinHandle<()>,
}

impl std::fmt::Debug for RunningPublicListener {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RunningPublicListener")
            .field("addr", &self.addr)
            .finish_non_exhaustive()
    }
}

impl PublicListenerManager {
    async fn apply_bind(&self, state: AppState, bind: Option<SocketAddr>) -> Result<(), String> {
        let mut guard = self.running.lock().await;
        let Some(addr) = bind else {
            if let Some(prev) = guard.take() {
                Self::stop_running(prev).await;
            }
            return Ok(());
        };
        if guard
            .as_ref()
            .is_some_and(|r| r.addr == addr && !r.task.is_finished())
        {
            return Ok(());
        }
        if !addr.ip().is_loopback() {
            tracing::warn!(
                "the public artifact listener is on {addr}, not loopback: anything that reaches it sees public artifacts and share links. Prefer 127.0.0.1 behind a proxy."
            );
        }
        // Bind the new listener FIRST before shutting down any existing one, so a bind error
        // (such as port already in use) leaves the currently working listener running.
        let listener = TcpListener::bind(addr)
            .await
            .map_err(|e| format!("Could not bind the public artifact listener on {addr}: {e}"))?;
        let bound = listener.local_addr().unwrap_or(addr);
        let (stop_tx, mut stop_rx) = tokio::sync::watch::channel(false);
        let public = mixtape_web::public_router(state);
        tracing::info!("public artifact listener on {bound}");
        let task = tokio::spawn(async move {
            let srv = axum::serve(listener, public).with_graceful_shutdown(async move {
                let _ = stop_rx.wait_for(|v| *v).await;
            });
            if let Err(e) = srv.await {
                tracing::error!("the public artifact listener stopped: {e}");
            }
        });
        let prev = guard.replace(RunningPublicListener {
            addr: bound,
            stop: stop_tx,
            task,
        });
        if let Some(prev) = prev {
            Self::stop_running(prev).await;
        }
        Ok(())
    }

    async fn stop_running(prev: RunningPublicListener) {
        let _ = prev.stop.send(true);
        let abort_handle = prev.task.abort_handle();
        if tokio::time::timeout(std::time::Duration::from_secs(2), prev.task)
            .await
            .is_err()
        {
            abort_handle.abort();
        }
        tracing::info!("public artifact listener stopped ({})", prev.addr);
    }
}

impl mixtape_web::PublicListenerControl for PublicListenerManager {
    fn apply(
        &self,
        state: AppState,
        bind: Option<SocketAddr>,
    ) -> std::pin::Pin<Box<dyn std::future::Future<Output = Result<(), String>> + Send + '_>> {
        Box::pin(self.apply_bind(state, bind))
    }
}

/// Starts the initial public artifact listener if configured in `hub.toml` or persisted
/// UI settings (`public.json`).
async fn spawn_public_artifacts(
    state: &AppState,
    manager: &PublicListenerManager,
    bind_from_file: bool,
) {
    let Some(bind) = state.artifact_bind() else {
        return;
    };
    let addr: SocketAddr = match bind.parse() {
        Ok(a) => a,
        Err(_) if bind_from_file => fail(format!("artifact_bind {bind:?} isn't an address")),
        Err(_) => {
            tracing::warn!(
                "ignoring invalid persisted artifact bind {bind:?}; reconfigure it in Settings → Artifacts"
            );
            state.clear_artifact_bind();
            return;
        }
    };
    if let Err(e) = manager.apply_bind(state.clone(), Some(addr)).await {
        if bind_from_file {
            fail(e);
        }
        tracing::warn!(
            "{e}; public artifact listener left off (change its port in Settings → Artifacts)"
        );
        state.clear_artifact_bind();
    }
}

async fn shutdown_signal(
    events: AppState,
    mut restart_rx: tokio::sync::watch::Receiver<Option<PathBuf>>,
) {
    // systemd stops services with SIGTERM; Ctrl-C covers running by hand; a Hub self-update
    // sends `Some(exec_path)` on `restart_rx` after returning HTTP 200 JSON to the browser.
    let mut term = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
        .unwrap_or_else(|e| fail(format!("can't watch for SIGTERM: {e}")));
    tokio::select! {
        _ = tokio::signal::ctrl_c() => {}
        _ = term.recv() => {}
        _ = restart_rx.wait_for(Option::is_some) => {}
    }
    // Machines' wake streams never finish on their own; end them so the shutdown
    // doesn't wait on them.
    events.stop_events();
    events.stop_public_listener().await;
}

fn bind_passkey_socket(home: &Path, configured: &str) -> UnixListener {
    let socket = expand(home, configured);
    if let Some(dir) = socket.parent() {
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(dir)
            .unwrap_or_else(|e| fail(format!("can't create {}: {e}", dir.display())));
    }
    match std::fs::remove_file(&socket) {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => fail(format!("can't replace {}: {e}", socket.display())),
    }
    let listener = UnixListener::bind(&socket)
        .unwrap_or_else(|e| fail(format!("can't listen on {}: {e}", socket.display())));
    std::fs::set_permissions(&socket, std::fs::Permissions::from_mode(0o600))
        .unwrap_or_else(|e| fail(format!("can't restrict {}: {e}", socket.display())));
    tracing::info!("listening on {} (passkey-only mode)", socket.display());
    listener
}

fn bind_socket(home: &Path, configured: Option<&str>, serve_uid: u32) -> UnixListener {
    let socket = configured.map_or_else(
        || {
            let runtime = std::env::var_os("XDG_RUNTIME_DIR")
                .unwrap_or_else(|| fail("XDG_RUNTIME_DIR is not set; give `socket` in the config"));
            PathBuf::from(runtime).join("mixtape/hub.sock")
        },
        |s| expand(home, s),
    );
    if let Some(dir) = socket.parent() {
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(dir)
            .unwrap_or_else(|e| fail(format!("can't create {}: {e}", dir.display())));
    }
    match std::fs::remove_file(&socket) {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => fail(format!("can't replace {}: {e}", socket.display())),
    }
    let listener = UnixListener::bind(&socket)
        .unwrap_or_else(|e| fail(format!("can't listen on {}: {e}", socket.display())));
    std::fs::set_permissions(&socket, std::fs::Permissions::from_mode(0o600))
        .unwrap_or_else(|e| fail(format!("can't restrict {}: {e}", socket.display())));
    match serve_uid_check(serve_uid, check_private(&socket)) {
        Ok(Some(warning)) => tracing::warn!("{warning}"),
        Ok(None) => {}
        Err(e) => {
            let _ = std::fs::remove_file(&socket);
            fail(e);
        }
    }
    tracing::info!("listening on {}", socket.display());
    listener
}

/// The socket and its folder admit only this hub's user and root, so `serve_uid` can only
/// be one of those: root (tailscaled as the Tailscale packages run it) or the hub's own
/// user (tailscaled in userspace mode as the same user, which the check can't tell apart
/// from any other process of that user, hence the warning).
fn serve_uid_check(serve_uid: u32, own_uid: u32) -> Result<Option<String>, String> {
    if serve_uid == own_uid {
        Ok(Some(format!(
            "serve_uid is this hub's own user id ({own_uid}), so any process running as this user can claim a Tailscale login"
        )))
    } else if serve_uid == Serve::DEFAULT_UID {
        Ok(None)
    } else {
        Err(format!(
            "serve_uid = {serve_uid} can't work: only root (0) and this hub's own user ({own_uid}) can open the hub's socket, so tailscaled must run as one of them. Set serve_uid to 0, or leave it out."
        ))
    }
}

/// Refuses to serve if the socket's folder could let another user in: it must belong to
/// the same user as the socket and allow nobody else. Returns the hub's user id.
fn check_private(socket: &Path) -> u32 {
    use std::os::unix::fs::MetadataExt;
    let Some(dir) = socket.parent() else {
        fail(format!("{} has no folder", socket.display()));
    };
    let (Ok(sock), Ok(folder)) = (std::fs::metadata(socket), std::fs::metadata(dir)) else {
        fail(format!("can't inspect {}", dir.display()));
    };
    if folder.uid() != sock.uid() || folder.mode() & 0o077 != 0 {
        fail(format!(
            "{} must belong to this user and be closed to others (chmod 700)",
            dir.display()
        ));
    }
    sock.uid()
}

#[cfg(test)]
mod tests {
    #[test]
    fn the_resolver_is_the_first_nameserver() {
        let text =
            "# generated\nsearch example.org\nnameserver 100.100.100.100\nnameserver 9.9.9.9\n";
        assert_eq!(
            super::resolver_from(text),
            Some("100.100.100.100:53".parse().unwrap())
        );
        assert_eq!(
            super::resolver_from("nameserver fe80::1%eth0\n"),
            Some("[fe80::1]:53".parse().unwrap())
        );
        assert_eq!(super::resolver_from("search x\n"), None);
    }

    use super::*;

    /// `RUST_LOG` still works without `EnvFilter`: a level, a level per crate, or both.
    #[test]
    fn rust_log_sets_levels_per_crate() {
        use tracing::Level;
        let f = log_filter("warn").unwrap();
        assert!(f.would_enable("mixtape_web", &Level::WARN));
        assert!(!f.would_enable("mixtape_web", &Level::INFO));
        let f = log_filter("info,mixtape_gateway=trace").unwrap();
        assert!(f.would_enable("mixtape_gateway::stdio", &Level::TRACE));
        assert!(f.would_enable("mixtape_web", &Level::INFO));
        assert!(!f.would_enable("mixtape_web", &Level::DEBUG));
        let f = log_filter("mixtape_web=debug").unwrap();
        assert!(f.would_enable("mixtape_web::edit", &Level::DEBUG));
        assert!(!f.would_enable("hyper", &Level::ERROR));
        // Empty or unreadable: the caller falls back to info.
        assert!(log_filter("  ").is_none());
        assert!(log_filter("mixtape_web=loud").is_none());
    }

    /// Only root and the hub's own user can open the socket, so any other `serve_uid` is
    /// refused at start instead of locking every request out.
    #[test]
    fn serve_uid_must_be_root_or_the_hubs_own_user() {
        assert_eq!(serve_uid_check(0, 1000), Ok(None));
        assert!(
            serve_uid_check(1000, 1000)
                .unwrap()
                .unwrap()
                .contains("own user id")
        );
        let refused = serve_uid_check(1001, 1000).unwrap_err();
        assert!(
            refused.contains("only root (0) and this hub's own user (1000)"),
            "{refused}"
        );
        assert!(serve_uid_check(65534, 1000).is_err());
    }

    /// `mixtape-hub setup` from a shell and the service must use one folder, or the setup
    /// link is written where the service never looks.
    #[test]
    fn the_state_folder_is_where_systemd_puts_it() {
        let home = Path::new("/home/u");
        let dir = |state: Option<&str>, xdg: Option<&str>| {
            default_state_dir(home, state.map(Into::into), xdg.map(Into::into))
        };
        assert_eq!(dir(None, None), home.join(".local/state/mixtape-hub"));
        assert_eq!(
            dir(None, Some("/var/xdg")),
            PathBuf::from("/var/xdg/mixtape-hub")
        );
        assert_eq!(
            dir(Some("/run/state/mixtape-hub"), Some("/var/xdg")),
            PathBuf::from("/run/state/mixtape-hub"),
            "the service's own variable wins"
        );
        assert_eq!(
            dir(Some("/a/mixtape-hub:/b/other"), None),
            PathBuf::from("/a/mixtape-hub"),
            "systemd lists several with colons"
        );
        assert_eq!(
            dir(Some("relative"), Some("also-relative")),
            home.join(".local/state/mixtape-hub"),
            "relative values are ignored"
        );
    }

    #[test]
    fn tailscale_config_stays_backwards_compatible() {
        let cfg: Config = toml::from_str(
            r#"
            allowed_logins = ["owner@github"]
            knowledge = "~/Knowledge"
            public_url = "https://hub.example.ts.net:7443"
            "#,
        )
        .unwrap();
        assert_eq!(cfg.auth, AuthMode::Tailscale);
        assert_eq!(
            validate_config(&cfg),
            Ok(ListenPlan::TailscaleSocket {
                serve_uid: Serve::DEFAULT_UID
            })
        );

        let empty_logins: Config = toml::from_str(
            r#"
            knowledge = "~/Knowledge"
            "#,
        )
        .unwrap();
        assert!(validate_config(&empty_logins).is_err());

        let tailscale_with_bind: Config = toml::from_str(
            r#"
            allowed_logins = ["owner@github"]
            knowledge = "~/Knowledge"
            bind = "127.0.0.1:7443"
            "#,
        )
        .unwrap();
        assert!(validate_config(&tailscale_with_bind).is_err());
    }

    #[test]
    fn passkey_config_defaults_and_listener_options() {
        // Default bind when neither bind nor socket is set is 127.0.0.1:7443 (never 0.0.0.0).
        let minimal: Config = toml::from_str(
            r#"
            auth = "passkey"
            knowledge = "~/Knowledge"
            public_url = "https://hub.example.com"
            "#,
        )
        .unwrap();
        assert_eq!(minimal.auth, AuthMode::Passkey);
        assert_eq!(
            validate_config(&minimal),
            Ok(ListenPlan::Passkey {
                tcp: Some("127.0.0.1:7443".parse().unwrap()),
                socket: None,
            })
        );

        let custom_bind: Config = toml::from_str(
            r#"
            auth = "passkey"
            bind = "127.0.0.1:8443"
            knowledge = "~/Knowledge"
            public_url = "http://localhost:8443"
            "#,
        )
        .unwrap();
        assert_eq!(
            validate_config(&custom_bind),
            Ok(ListenPlan::Passkey {
                tcp: Some("127.0.0.1:8443".parse().unwrap()),
                socket: None,
            })
        );

        let socket_only: Config = toml::from_str(
            r#"
            auth = "passkey"
            socket = "/tmp/mixtape-passkey.sock"
            knowledge = "~/Knowledge"
            public_url = "https://hub.example.com"
            "#,
        )
        .unwrap();
        assert_eq!(
            validate_config(&socket_only),
            Ok(ListenPlan::Passkey {
                tcp: None,
                socket: Some("/tmp/mixtape-passkey.sock".to_owned()),
            })
        );

        let both: Config = toml::from_str(
            r#"
            auth = "passkey"
            bind = "127.0.0.1:7443"
            socket = "/tmp/mixtape-passkey.sock"
            knowledge = "~/Knowledge"
            public_url = "https://hub.example.com"
            "#,
        )
        .unwrap();
        assert_eq!(
            validate_config(&both),
            Ok(ListenPlan::Passkey {
                tcp: Some("127.0.0.1:7443".parse().unwrap()),
                socket: Some("/tmp/mixtape-passkey.sock".to_owned()),
            })
        );
    }

    #[test]
    fn passkey_config_rejects_ambiguous_or_missing_settings() {
        let with_logins: Config = toml::from_str(
            r#"
            auth = "passkey"
            allowed_logins = ["owner@github"]
            knowledge = "~/Knowledge"
            public_url = "https://hub.example.com"
            "#,
        )
        .unwrap();
        let err = validate_config(&with_logins).unwrap_err();
        assert!(err.contains("allowed_logins"), "{err}");

        let with_serve_uid: Config = toml::from_str(
            r#"
            auth = "passkey"
            serve_uid = 0
            knowledge = "~/Knowledge"
            public_url = "https://hub.example.com"
            "#,
        )
        .unwrap();
        let err = validate_config(&with_serve_uid).unwrap_err();
        assert!(err.contains("serve_uid"), "{err}");

        let no_url: Config = toml::from_str(
            r#"
            auth = "passkey"
            knowledge = "~/Knowledge"
            "#,
        )
        .unwrap();
        let err = validate_config(&no_url).unwrap_err();
        assert!(err.contains("public_url"), "{err}");

        let bad_bind: Config = toml::from_str(
            r#"
            auth = "passkey"
            bind = "not-an-addr"
            knowledge = "~/Knowledge"
            public_url = "https://hub.example.com"
            "#,
        )
        .unwrap();
        assert!(validate_config(&bad_bind).is_err());
    }

    #[tokio::test]
    async fn public_listener_manager_binds_before_stop_and_stops_cleanly() {
        let tmp = tempfile::tempdir().unwrap();
        let knowledge = tmp.path().join("Knowledge");
        std::fs::create_dir_all(&knowledge).unwrap();
        let sources = Sources {
            home: tmp.path().to_path_buf(),
            knowledge,
            public_skills: None,
            projects: Vec::new(),
        };
        let state = AppState::new(sources, "hub", Vec::new(), None);
        let mgr = PublicListenerManager::default();

        // Pick two free ephemeral loopback ports, then release them so the manager can bind.
        let p1 = {
            let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
            l.local_addr().unwrap()
        };
        let p2 = {
            let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
            l.local_addr().unwrap()
        };
        // Hold a third port occupied to force a bind failure on rebind.
        let blocker = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let blocked_addr = blocker.local_addr().unwrap();

        mgr.apply_bind(state.clone(), Some(p1)).await.unwrap();
        assert!(tokio::net::TcpStream::connect(p1).await.is_ok());

        // Rebind to the occupied port must fail AND keep p1 alive.
        let err = mgr
            .apply_bind(state.clone(), Some(blocked_addr))
            .await
            .unwrap_err();
        assert!(err.contains(&blocked_addr.to_string()), "{err}");
        assert!(
            tokio::net::TcpStream::connect(p1).await.is_ok(),
            "previous listener must remain running after a failed rebind"
        );

        // Rebind to p2 succeeds and stops p1.
        mgr.apply_bind(state.clone(), Some(p2)).await.unwrap();
        assert!(tokio::net::TcpStream::connect(p2).await.is_ok());
        assert!(
            tokio::net::TcpStream::connect(p1).await.is_err(),
            "old listener port should be closed after rebind"
        );

        // Stopping frees p2.
        mgr.apply_bind(state, None).await.unwrap();
        assert!(
            tokio::net::TcpStream::connect(p2).await.is_err(),
            "listener port should be closed after stop"
        );
        drop(blocker);
    }

    fn write_sample_client(state_dir: &Path, client_id: &str) {
        let clients = serde_json::json!([{
            "id": client_id,
            "machine": "workstation",
            "user": "owner",
            "token_hash": "0".repeat(64),
            "paired": 1000,
            "last_seen": null,
            "report": null
        }]);
        std::fs::write(
            state_dir.join("clients.json"),
            serde_json::to_vec(&clients).unwrap(),
        )
        .unwrap();
    }

    fn write_sample_gateway_token(state_dir: &Path, client_id: &str, revoked: Option<u64>) {
        let token_hash = if revoked.is_some() {
            serde_json::Value::Null
        } else {
            serde_json::Value::String("a".repeat(64))
        };
        let records = serde_json::json!([{
            "client": client_id,
            "machine": "workstation",
            "user": "owner",
            "token_hash": token_hash,
            "issued": 1000,
            "last_used": null,
            "revoked": revoked
        }]);
        std::fs::write(
            state_dir.join("gateway-tokens.json"),
            serde_json::to_vec(&records).unwrap(),
        )
        .unwrap();
    }

    #[test]
    fn load_local_pair_context_refuses_symlinks_and_oversized_files() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let state = home.join("state");
        std::fs::create_dir_all(&state).unwrap();

        let real_cfg = home.join("real-hub.toml");
        std::fs::write(
            &real_cfg,
            format!(
                "auth = \"passkey\"\nknowledge = \"~/Knowledge\"\npublic_url = \"http://localhost:7443\"\nstate_dir = \"{}\"\n",
                state.display()
            ),
        )
        .unwrap();

        // Symlink hub.toml must be refused.
        let link_cfg = home.join("link-hub.toml");
        symlink(&real_cfg, &link_cfg).unwrap();
        let err = load_local_pair_context(home, Some(&link_cfg)).unwrap_err();
        assert!(err.contains("symlink"), "{err}");

        // Regular hub.toml with missing passkeys.json succeeds with has_owner_keys = false.
        let ctx = load_local_pair_context(home, Some(&real_cfg)).unwrap();
        assert!(!ctx.has_owner_keys);
        assert_eq!(ctx.origin, "http://localhost:7443");

        // Symlink passkeys.json must be refused.
        let real_pk = home.join("other-passkeys.json");
        std::fs::write(&real_pk, "{}").unwrap();
        symlink(&real_pk, state.join("passkeys.json")).unwrap();
        let err = load_local_pair_context(home, Some(&real_cfg)).unwrap_err();
        assert!(err.contains("symlink"), "{err}");

        // Symlink state_dir must also be refused.
        std::fs::remove_file(state.join("passkeys.json")).unwrap();
        let link_state = home.join("link-state");
        symlink(&state, &link_state).unwrap();
        let cfg_link_state = home.join("link-state-hub.toml");
        std::fs::write(
            &cfg_link_state,
            format!(
                "auth = \"passkey\"\nknowledge = \"~/Knowledge\"\npublic_url = \"http://localhost:7443\"\nstate_dir = \"{}\"\n",
                link_state.display()
            ),
        )
        .unwrap();
        let err = load_local_pair_context(home, Some(&cfg_link_state)).unwrap_err();
        assert!(err.contains("symlink"), "{err}");
    }

    #[test]
    fn client_is_active_fails_closed_on_symlinks_corrupt_revoked_and_missing_gateway_tokens() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        std::fs::create_dir_all(&state).unwrap();

        // Valid active client + active gateway token -> true.
        write_sample_client(&state, "c1");
        write_sample_gateway_token(&state, "c1", None);
        assert!(client_is_active(&state, "c1"));

        // Unpaired / revoked client (not present in clients.json) -> false.
        assert!(!client_is_active(&state, "c-revoked"));

        // Missing gateway-tokens.json -> false (fail closed).
        std::fs::remove_file(state.join("gateway-tokens.json")).unwrap();
        assert!(!client_is_active(&state, "c1"));

        // Corrupt gateway-tokens.json -> false.
        std::fs::write(state.join("gateway-tokens.json"), b"{not valid json").unwrap();
        assert!(!client_is_active(&state, "c1"));

        // Missing matching record in gateway-tokens.json -> false.
        write_sample_gateway_token(&state, "other-client", None);
        assert!(!client_is_active(&state, "c1"));

        // Revoked record in gateway-tokens.json -> false.
        write_sample_gateway_token(&state, "c1", Some(2000));
        assert!(!client_is_active(&state, "c1"));

        // Symlink gateway-tokens.json -> false.
        let real_gw = tmp.path().join("real-gw.json");
        std::fs::remove_file(state.join("gateway-tokens.json")).unwrap();
        write_sample_gateway_token(tmp.path(), "c1", None);
        std::fs::rename(tmp.path().join("gateway-tokens.json"), &real_gw).unwrap();
        symlink(&real_gw, state.join("gateway-tokens.json")).unwrap();
        assert!(!client_is_active(&state, "c1"));

        // Restore valid gateway-tokens.json, then replace clients.json with a symlink -> false.
        std::fs::remove_file(state.join("gateway-tokens.json")).unwrap();
        write_sample_gateway_token(&state, "c1", None);
        assert!(client_is_active(&state, "c1"));

        let real_clients = tmp.path().join("real-clients.json");
        std::fs::rename(state.join("clients.json"), &real_clients).unwrap();
        symlink(&real_clients, state.join("clients.json")).unwrap();
        assert!(!client_is_active(&state, "c1"));

        // Symlink state_dir itself -> false.
        std::fs::remove_file(state.join("clients.json")).unwrap();
        std::fs::rename(&real_clients, state.join("clients.json")).unwrap();
        assert!(client_is_active(&state, "c1"));
        let link_state = tmp.path().join("link-state");
        symlink(&state, &link_state).unwrap();
        assert!(!client_is_active(&link_state, "c1"));
    }

    #[tokio::test]
    async fn drive_with_bounded_drain_does_not_hang_on_stalled_connection() {
        use tokio::io::AsyncWriteExt as _;

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let app = axum::Router::new().route(
            "/hang",
            axum::routing::get(|| async {
                std::future::pending::<()>().await;
                "never"
            }),
        );

        let (stop_tx, stop_rx) = tokio::sync::watch::channel(false);
        let mut srv_rx = stop_rx.clone();
        let srv = axum::serve(listener, app).with_graceful_shutdown(async move {
            let _ = srv_rx.wait_for(|v| *v).await;
        });

        let server_task = tokio::spawn(drive_with_bounded_drain(
            srv,
            stop_rx,
            std::time::Duration::from_millis(150),
        ));

        // Open a connection and start an in-flight request that never completes.
        let mut stream = tokio::net::TcpStream::connect(addr).await.unwrap();
        stream
            .write_all(b"GET /hang HTTP/1.1\r\nHost: localhost\r\n\r\n")
            .await
            .unwrap();
        tokio::time::sleep(std::time::Duration::from_millis(30)).await;

        // Signal graceful shutdown; drain must finish within the bounded timeout instead of hanging.
        let _ = stop_tx.send(true);
        let res = tokio::time::timeout(std::time::Duration::from_secs(2), server_task)
            .await
            .expect("bounded drain must finish instead of hanging")
            .unwrap();
        assert!(res.is_ok(), "unexpected server error: {res:?}");
        drop(stream);
    }
}
