//! Zero-TOML standalone hub initialization (`mxtp hub init`).
//!
//! Creates a starter knowledge git repository (on `main`, with `AGENTS.md`, `skills/`,
//! `memory/`, `hooks/`, `agents/`, and an initial commit) when missing, validates the
//! generated `hub.toml` using the exact same [`crate::validate_config`] logic as `mxtp hub`,
//! and writes it atomically (`0600`).

use std::fmt::Write as _;
use std::net::SocketAddr;
use std::os::unix::fs::DirBuilderExt as _;
use std::path::{Path, PathBuf};

use crate::tunnel::read_token_file;
use crate::{Config, DEFAULT_PASSKEY_BIND, expand, validate_config};

pub const USAGE: &str = "usage: mxtp hub init (--public-url <url> | --local) [options]

Options:
  --public-url <url>                      Public HTTPS origin for passkeys (e.g. https://hub.example.com)
  --local                                 Local-only testing mode (sets public_url = http://localhost:<port>)
  --bind <addr>                           TCP listen address (default: 127.0.0.1:7443)
  --knowledge <path>                      Knowledge git repo path (default: ~/Knowledge; initialized if missing)
  --config <path>                         Output hub.toml path (default: ~/.config/mixtape/hub.toml)
  --state-dir <path>                      Optional state directory override
  --force                                 Overwrite an existing hub.toml

Optional stable-hostname outbound tunnel (choose at most one):
  --tunnel-cloudflare-token-file <path>   Named Cloudflare Tunnel token file (mode 0600)
  --tunnel-cloudflare-token-env <var>     Named Cloudflare Tunnel token env var name
  --relay-url <url>                       Mixtape relay URL (e.g. https://relay.example.com)
  --relay-subdomain <slug>                Assigned stable subdomain slug on the relay
  --relay-token-file <path>               Relay bearer token file (mode 0600)";

/// Summary returned by [`run_init`] describing what was created or reused.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InitReport {
    pub config_path: PathBuf,
    pub knowledge_path: PathBuf,
    pub knowledge_created: bool,
    pub public_url: String,
    pub bind: SocketAddr,
    pub token_file_reminder: Option<PathBuf>,
}

#[derive(Debug)]
enum InitTunnel {
    CloudflareFile(String),
    CloudflareEnv(String),
    Relay {
        relay_url: String,
        subdomain: String,
        token_file: String,
    },
}

#[derive(Debug)]
struct InitOptions {
    public_url: Option<String>,
    local: bool,
    bind: String,
    knowledge: String,
    config: Option<String>,
    state_dir: Option<String>,
    force: bool,
    tunnel: Option<InitTunnel>,
}

#[derive(Default)]
struct RawTunnelFlags {
    cf_token_file: Option<String>,
    cf_token_env: Option<String>,
    relay_url: Option<String>,
    relay_subdomain: Option<String>,
    relay_token_file: Option<String>,
}

fn resolve_tunnel(flags: RawTunnelFlags) -> Result<Option<InitTunnel>, String> {
    let has_cf = flags.cf_token_file.is_some() || flags.cf_token_env.is_some();
    let has_relay = flags.relay_url.is_some()
        || flags.relay_subdomain.is_some()
        || flags.relay_token_file.is_some();
    if has_cf && has_relay {
        return Err(
            "cannot configure both Cloudflare and Relay tunnels at the same time".to_owned(),
        );
    }
    if has_cf {
        return match (flags.cf_token_file, flags.cf_token_env) {
            (Some(file), None) => Ok(Some(InitTunnel::CloudflareFile(file))),
            (None, Some(var)) => Ok(Some(InitTunnel::CloudflareEnv(var))),
            (Some(_), Some(_)) => Err(
                "specify either --tunnel-cloudflare-token-file or --tunnel-cloudflare-token-env, not both"
                    .to_owned(),
            ),
            (None, None) => Ok(None),
        };
    }
    if has_relay {
        return match (
            flags.relay_url,
            flags.relay_subdomain,
            flags.relay_token_file,
        ) {
            (Some(url), Some(subdomain), Some(token_file)) => Ok(Some(InitTunnel::Relay {
                relay_url: url,
                subdomain,
                token_file,
            })),
            _ => Err(
                "relay tunnel requires all three of --relay-url, --relay-subdomain, and --relay-token-file"
                    .to_owned(),
            ),
        };
    }
    Ok(None)
}

fn next_arg<'a>(args: &'a [String], i: &mut usize, msg: &str) -> Result<&'a String, String> {
    *i += 1;
    args.get(*i).ok_or_else(|| msg.to_owned())
}

fn parse_args(args: &[String]) -> Result<InitOptions, String> {
    let mut public_url: Option<String> = None;
    let mut local = false;
    let mut bind = DEFAULT_PASSKEY_BIND.to_owned();
    let mut knowledge = "~/Knowledge".to_owned();
    let mut config: Option<String> = None;
    let mut state_dir: Option<String> = None;
    let mut force = false;
    let mut tflags = RawTunnelFlags::default();

    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "--public-url" => {
                public_url = Some(next_arg(args, &mut i, "--public-url requires a URL")?.clone());
            }
            "--local" => local = true,
            "--bind" => {
                bind.clone_from(next_arg(
                    args,
                    &mut i,
                    "--bind requires an IP:port address",
                )?);
            }
            "--knowledge" => {
                knowledge.clone_from(next_arg(
                    args,
                    &mut i,
                    "--knowledge requires a directory path",
                )?);
            }
            "--config" => {
                config = Some(next_arg(args, &mut i, "--config requires a file path")?.clone());
            }
            "--state-dir" => {
                state_dir =
                    Some(next_arg(args, &mut i, "--state-dir requires a directory path")?.clone());
            }
            "--force" => force = true,
            "--tunnel-cloudflare-token-file" => {
                tflags.cf_token_file = Some(
                    next_arg(
                        args,
                        &mut i,
                        "--tunnel-cloudflare-token-file requires a path",
                    )?
                    .clone(),
                );
            }
            "--tunnel-cloudflare-token-env" => {
                tflags.cf_token_env = Some(
                    next_arg(
                        args,
                        &mut i,
                        "--tunnel-cloudflare-token-env requires an env var name",
                    )?
                    .clone(),
                );
            }
            "--relay-url" => {
                tflags.relay_url =
                    Some(next_arg(args, &mut i, "--relay-url requires a URL")?.clone());
            }
            "--relay-subdomain" => {
                tflags.relay_subdomain =
                    Some(next_arg(args, &mut i, "--relay-subdomain requires a slug")?.clone());
            }
            "--relay-token-file" => {
                tflags.relay_token_file =
                    Some(next_arg(args, &mut i, "--relay-token-file requires a path")?.clone());
            }
            other => return Err(format!("unknown option {other:?}\n{USAGE}")),
        }
        i += 1;
    }

    if local && public_url.is_some() {
        return Err("cannot combine --local and --public-url".to_owned());
    }
    if !local && public_url.is_none() {
        return Err(format!(
            "specify --public-url <https://...> or --local\n{USAGE}"
        ));
    }

    Ok(InitOptions {
        public_url,
        local,
        bind,
        knowledge,
        config,
        state_dir,
        force,
        tunnel: resolve_tunnel(tflags)?,
    })
}

fn toml_string(value: &str) -> String {
    toml::Value::String(value.to_owned()).to_string()
}

fn render_toml(
    bind: SocketAddr,
    knowledge: &str,
    public_url: &str,
    state_dir: Option<&str>,
    tunnel: Option<&InitTunnel>,
) -> String {
    let mut out = String::new();
    let _ = writeln!(out, "# Generated by `mxtp hub init`");
    let _ = writeln!(out, "auth = \"passkey\"");
    let _ = writeln!(out, "bind = {}", toml_string(&bind.to_string()));
    let _ = writeln!(out, "knowledge = {}", toml_string(knowledge));
    let _ = writeln!(out, "public_url = {}", toml_string(public_url));
    if let Some(sd) = state_dir {
        let _ = writeln!(out, "state_dir = {}", toml_string(sd));
    }
    if let Some(t) = tunnel {
        out.push('\n');
        let _ = writeln!(out, "[tunnel]");
        match t {
            InitTunnel::CloudflareFile(file) => {
                let _ = writeln!(out, "provider = \"cloudflare\"");
                let _ = writeln!(out, "token_file = {}", toml_string(file));
            }
            InitTunnel::CloudflareEnv(var) => {
                let _ = writeln!(out, "provider = \"cloudflare\"");
                let _ = writeln!(out, "token_env = {}", toml_string(var));
            }
            InitTunnel::Relay {
                relay_url,
                subdomain,
                token_file,
            } => {
                let _ = writeln!(out, "provider = \"relay\"");
                let _ = writeln!(out, "relay_url = {}", toml_string(relay_url));
                let _ = writeln!(out, "subdomain = {}", toml_string(subdomain));
                let _ = writeln!(out, "token_file = {}", toml_string(token_file));
            }
        }
    }
    out
}

/// Executes `mxtp hub init` without touching process exit, returning an [`InitReport`].
///
/// # Errors
/// Invalid flags, config validation error, existing config without `--force`, bad token
/// file permissions, or I/O/git error.
pub fn run_init(home: &Path, args: &[String]) -> Result<InitReport, String> {
    let opts = parse_args(args)?;
    let bind: SocketAddr = opts.bind.parse().map_err(|_| {
        format!(
            "--bind {:?} isn't a valid IP:port address (such as {DEFAULT_PASSKEY_BIND})",
            opts.bind
        )
    })?;
    let public_url = if opts.local {
        format!("http://localhost:{}", bind.port())
    } else if let Some(url) = opts.public_url {
        url
    } else {
        return Err(format!(
            "specify --public-url <https://...> or --local\n{USAGE}"
        ));
    };

    let config_path = opts
        .config
        .as_deref()
        .map_or_else(|| crate::config_path(home), |p| expand(home, p));
    if config_path.symlink_metadata().is_ok() && !opts.force {
        return Err(format!(
            "{} already exists (pass --force to overwrite)",
            config_path.display()
        ));
    }

    // Build and validate the exact TOML through `Config` + `validate_config` BEFORE
    // touching disk so invalid inputs never create partial directories or files.
    let toml_text = render_toml(
        bind,
        &opts.knowledge,
        &public_url,
        opts.state_dir.as_deref(),
        opts.tunnel.as_ref(),
    );
    let parsed: Config =
        toml::from_str(&toml_text).map_err(|e| format!("generated config isn't valid: {e}"))?;
    validate_config(&parsed)?;

    // If a tunnel token_file already exists on disk (including a dangling symlink), verify
    // it now; if it doesn't exist yet, remind the operator to create it mode 0600 before
    // starting.
    let mut token_file_reminder = None;
    if let Some(
        InitTunnel::CloudflareFile(raw_path)
        | InitTunnel::Relay {
            token_file: raw_path,
            ..
        },
    ) = &opts.tunnel
    {
        let resolved = expand(home, raw_path);
        match resolved.symlink_metadata() {
            Ok(_) => {
                let _ = read_token_file(&resolved)?;
            }
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                token_file_reminder = Some(resolved);
            }
            Err(e) => {
                return Err(format!(
                    "can't inspect tunnel token file {}: {e}",
                    resolved.display()
                ));
            }
        }
    }

    let knowledge_path = expand(home, &opts.knowledge);
    let knowledge_created = if knowledge_path.join(".git").exists() {
        mixtape_git::Repo::open(&knowledge_path).map_err(|e| {
            format!(
                "existing {} isn't a usable git repo: {e}",
                knowledge_path.display()
            )
        })?;
        false
    } else if !knowledge_path.exists() || is_empty_dir(&knowledge_path)? {
        mixtape_git::Repo::init_starter(&knowledge_path)
            .map_err(|e| format!("can't initialize {}: {e}", knowledge_path.display()))?;
        true
    } else {
        return Err(format!(
            "{} exists and is not a git repository; pass a different --knowledge path or run `git init` there first",
            knowledge_path.display()
        ));
    };

    if let Some(parent) = config_path.parent() {
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(parent)
            .map_err(|e| format!("can't create {}: {e}", parent.display()))?;
    }
    mixtape_fs::atomic::write_private(&config_path, toml_text.as_bytes())
        .map_err(|e| format!("can't write {}: {e}", config_path.display()))?;

    Ok(InitReport {
        config_path,
        knowledge_path,
        knowledge_created,
        public_url,
        bind,
        token_file_reminder,
    })
}

fn is_empty_dir(path: &Path) -> Result<bool, String> {
    if !path.is_dir() {
        return Ok(false);
    }
    let mut entries =
        std::fs::read_dir(path).map_err(|e| format!("can't inspect {}: {e}", path.display()))?;
    Ok(entries.next().is_none())
}

/// CLI entrypoint for `mxtp hub init`.
pub fn run_cli(home: &Path, args: &[String]) {
    if matches!(
        args.first().map(String::as_str),
        Some("-h" | "--help" | "help")
    ) {
        println!("{USAGE}");
        return;
    }
    let report = run_init(home, args).unwrap_or_else(|e| crate::fail(e));
    if report.knowledge_created {
        println!(
            "Initialized starter knowledge repository at {} (branch main).",
            report.knowledge_path.display()
        );
    } else {
        println!(
            "Using existing knowledge repository at {}.",
            report.knowledge_path.display()
        );
    }
    println!(
        "Wrote {} (mode 0600, auth = \"passkey\", bind = {}, public_url = {}).",
        report.config_path.display(),
        report.bind,
        report.public_url
    );
    if let Some(tok) = report.token_file_reminder {
        println!(
            "\nNote: create your tunnel token file before starting the hub:\n\n  install -m 600 /dev/null {}\n  # then write your tunnel token into it",
            tok.display()
        );
    }
    println!(
        "\nNext step:\n\n  mxtp hub\n\nOn first start with no passkey yet, `mxtp hub` prints a one-time 15-minute setup link for {}.",
        report.public_url
    );
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Regression test (Finding #9): TOML escaping handles control characters safely and
    /// `--force` refuses overwriting a dangling symlink.
    #[test]
    fn toml_escaping_handles_control_chars_and_refuses_dangling_symlink() {
        let escaped = toml_string("a\x08b\x0cc\"d\\e");
        let parsed: toml::Value = toml::from_str(&format!("v = {escaped}")).unwrap();
        assert_eq!(parsed["v"].as_str(), Some("a\x08b\x0cc\"d\\e"));

        let tmp = tempfile::tempdir().unwrap();
        let dangling = tmp.path().join("hub.toml");
        std::os::unix::fs::symlink(tmp.path().join("does-not-exist"), &dangling).unwrap();
        assert!(!dangling.exists());
        assert!(dangling.symlink_metadata().is_ok());

        let args: Vec<String> = [
            "--local",
            "--config",
            dangling.to_str().unwrap(),
            "--knowledge",
            tmp.path().join("Knowledge").to_str().unwrap(),
        ]
        .into_iter()
        .map(str::to_owned)
        .collect();
        let err = run_init(tmp.path(), &args).unwrap_err();
        assert!(err.contains("--force"), "{err}");
    }

    #[test]
    fn run_init_preserves_existing_parent_dir_permissions() {
        use std::os::unix::fs::PermissionsExt as _;

        let tmp = tempfile::tempdir().unwrap();
        let parent = tmp.path().join("existing-parent");
        std::fs::create_dir(&parent).unwrap();
        std::fs::set_permissions(&parent, std::fs::Permissions::from_mode(0o755)).unwrap();
        let config_path = parent.join("hub.toml");
        let knowledge_path = tmp.path().join("Knowledge");

        let args: Vec<String> = [
            "--local",
            "--config",
            config_path.to_str().unwrap(),
            "--knowledge",
            knowledge_path.to_str().unwrap(),
        ]
        .into_iter()
        .map(str::to_owned)
        .collect();

        let report = run_init(tmp.path(), &args).unwrap();
        assert_eq!(report.config_path, config_path);
        assert_eq!(
            std::fs::metadata(&parent).unwrap().permissions().mode() & 0o777,
            0o755,
            "existing parent directory mode must not be narrowed by run_init"
        );
        assert_eq!(
            std::fs::metadata(&config_path)
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o600,
            "hub.toml must remain mode 0600"
        );
    }
}
