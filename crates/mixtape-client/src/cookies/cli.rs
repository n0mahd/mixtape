//! `mxtp cookies …` on this machine, with no CLI token: this machine's consent in
//! `client.toml` (`enable`, `disable`), what it holds (`status`, `doctor`), launching a
//! dedicated Chromium browser for sink injection (`launch`), and one sync now (`sync`).
//! The hub's own cookie commands (`list`, `revoke`, `off`, `revoke-all`) go through the
//! CLI token (`crate::cli`).

use std::process::ExitCode;

use mixtape_core::cookies::Browser;
use serde_json::json;

use crate::config::{Config, Paths};

use super::discover::Os;
use super::sink_state::{self, SinkState};

/// The verbs handled here; the rest go to the hub.
pub const LOCAL: &[&str] = &[
    "enable", "disable", "status", "doctor", "sync", "launch", "discover",
];

/// Whether `args` (after `cookies`) is a local command.
#[must_use]
pub fn is_local(args: &[&str]) -> bool {
    args.first().is_none_or(|v| LOCAL.contains(v))
}

fn value<'a>(args: &'a [&str], flag: &str) -> Result<Option<&'a str>, String> {
    let mut found = None;
    for (i, a) in args.iter().enumerate() {
        if let Some(v) = a.strip_prefix(flag).and_then(|r| r.strip_prefix('=')) {
            found = Some(v);
        } else if *a == flag {
            found = Some(
                *args
                    .get(i + 1)
                    .ok_or_else(|| format!("{flag} needs a value"))?,
            );
        }
    }
    Ok(found)
}

fn values<'a>(args: &'a [&str], flag: &str) -> Vec<&'a str> {
    let mut out = Vec::new();
    for (i, a) in args.iter().enumerate() {
        if let Some(v) = a.strip_prefix(flag).and_then(|r| r.strip_prefix('=')) {
            out.push(v);
        } else if *a == flag
            && let Some(v) = args.get(i + 1)
        {
            out.push(*v);
        }
    }
    out
}

/// Every word starting `--` is one of `allowed`.
fn only(args: &[&str], allowed: &[&str]) -> Result<(), String> {
    for a in args.iter().filter(|a| a.starts_with("--")) {
        let name = a.split('=').next().unwrap_or(a);
        if !allowed.contains(&name) {
            return Err(format!("{name} isn't an option here"));
        }
    }
    Ok(())
}

/// Runs `mxtp cookies <args>` for a local verb.
///
/// # Errors
/// The arguments don't make a command, or `client.toml` can't be read or written.
pub fn run(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let verb = args.first().copied().unwrap_or("status");
    let rest = args.get(1..).unwrap_or_default();
    match verb {
        "enable" => enable(paths, rest),
        "disable" => disable(paths, rest),
        "status" => status(paths, rest),
        "doctor" => {
            only(rest, &[])?;
            let config = Config::load(&paths.config).ok();
            for line in super::doctor::report(paths, config.as_ref(), Os::here()) {
                println!("{line}");
            }
            Ok(ExitCode::SUCCESS)
        }
        "sync" => {
            only(rest, &["--force"])?;
            let config = Config::load(&paths.config)?;
            let t = if rest.contains(&"--force") {
                super::tick_force(paths, &config, &mut super::Engine::default(), true)
            } else {
                super::tick_explicit(paths, &config, &mut super::Engine::default())
            };
            for l in &t.lines {
                println!("{l}");
            }
            if t.lines.is_empty() && t.problems.is_empty() {
                println!("Cookies: nothing to send or inject.");
            }
            for p in &t.problems {
                eprintln!("problem: {p}");
            }
            Ok(if t.problems.is_empty() {
                ExitCode::SUCCESS
            } else {
                ExitCode::FAILURE
            })
        }
        "launch" => launch(paths, rest),
        "discover" => discover_cmd(paths, rest),
        other => Err(format!("unknown: mxtp cookies {other}")),
    }
}

fn enable(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    only(args, &["--source", "--sink", "--browser", "--cdp-port"])?;
    let source = args.contains(&"--source");
    let sink = args.contains(&"--sink");
    if !source && !sink {
        return Err(
            "say --source (read this machine's browser) or --sink (set sink CDP port; sinks are controlled from the hub)".to_owned(),
        );
    }
    let browsers: Vec<String> = values(args, "--browser")
        .into_iter()
        .map(str::to_owned)
        .collect();
    for b in &browsers {
        let slug = b.split(':').next().unwrap_or_default().to_ascii_lowercase();
        if Browser::from_slug(&slug).is_none() {
            return Err(format!("{b:?} isn't a browser mxtp knows"));
        }
    }
    let port = value(args, "--cdp-port")?
        .map(|p| {
            p.parse::<u16>()
                .ok()
                .filter(|p| *p > 0)
                .ok_or_else(|| format!("--cdp-port takes a port number, not {p:?}"))
        })
        .transpose()?;
    let c = Config::update_cookies(&paths.config, |c| {
        c.source |= source;
        c.sink |= sink;
        if !browsers.is_empty() {
            c.browsers.clone_from(&browsers);
        }
        if let Some(p) = port {
            c.cdp_port = p;
        }
    })?;
    let os = Os::here();
    let source_status = if source {
        if os == Os::MacOs {
            println!(
                "Checking browser keyring (if macOS asks for Keychain access to Safe Storage, choose Allow — not Always Allow)..."
            );
        }
        Some(super::probe_source(paths, &c, os))
    } else {
        None
    };
    if let Ok(updated) = Config::load(&paths.config) {
        super::report_consent(paths, &updated, source_status);
    }
    if source {
        println!(
            "This machine may now send its browser's cookies to the hub, once the owner makes it a source there; only cookies the owner's policy keeps leave it."
        );
        if let Some(st) = source_status {
            if st.no_browsers {
                println!(
                    "Note: no supported browser cookie store was found yet. Run `mxtp cookies doctor` after signing into a browser."
                );
            } else if st.undecryptable > 0 {
                if let Some(issue) = st.keyring_issue {
                    println!(
                        "Note: {} cookies couldn't be decrypted yet ({}).",
                        st.undecryptable,
                        super::keyring::hint(issue)
                    );
                } else {
                    println!(
                        "Note: {} cookies couldn't be decrypted yet. Run `mxtp cookies doctor` for details.",
                        st.undecryptable
                    );
                }
            }
        }
    }
    if sink {
        println!(
            "Sinks are controlled from the hub (set this machine's role to Sink or Both there). Saved CDP port {}; run `mxtp cookies launch` to open a synced Chromium browser.",
            c.cdp_port
        );
    }
    Ok(ExitCode::SUCCESS)
}

fn disable(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    only(args, &["--source", "--sink"])?;
    let (mut source, mut sink) = (args.contains(&"--source"), args.contains(&"--sink"));
    if !source && !sink {
        (source, sink) = (true, true);
    }
    let before = Config::load(&paths.config)?;
    let mut code = ExitCode::SUCCESS;
    if sink {
        match super::remove_injected(paths, before.cookies.cdp_port) {
            Ok(0) => {}
            Ok(n) => println!("Removed the {n} cookies mxtp injected into the browser."),
            Err(e) => {
                let n = SinkState::load(&sink_state::path(paths)).injected.len();
                eprintln!(
                    "problem: the {n} cookies mxtp injected stay in the browser for now ({e}). Start it with --remote-debugging-port={} and run `mxtp cookies disable --sink` again to remove them.",
                    before.cookies.cdp_port
                );
                code = ExitCode::FAILURE;
            }
        }
    }
    let after = Config::update_cookies(&paths.config, |c| {
        if source {
            c.source = false;
        }
        if sink {
            c.sink = false;
        }
    })?;
    super::report_consent(
        paths,
        &Config {
            cookies: after.clone(),
            ..before
        },
        None,
    );
    println!(
        "This machine's source consent: {} (sinks are controlled from the hub).",
        if after.source { "on" } else { "off" }
    );
    Ok(code)
}

fn status(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    only(args, &["--json"])?;
    let config = Config::load(&paths.config)?;
    let c = &config.cookies;
    let sink = SinkState::load(&sink_state::path(paths));
    let hub = crate::http::cookie_policy(&config.hub, &config.token, None);
    if args.contains(&"--json") {
        let hub_json = match &hub {
            Ok(Some(p)) => json!({ "enabled": p.enabled, "role": p.role, "browser": p.browser,
                                   "policy_version": p.policy.version }),
            Ok(None) => json!(null),
            Err(e) => json!({ "error": e }),
        };
        let v = json!({
            "consent": { "source": c.source, "sink": c.sink },
            "cdp_port": c.cdp_port,
            "browsers": c.browsers,
            "sink": { "applied_gen": sink.applied_gen, "injected": sink.injected.len(),
                      "injected_at": sink.injected_at },
            "hub": hub_json,
        });
        println!(
            "{}",
            serde_json::to_string_pretty(&v).map_err(|e| e.to_string())?
        );
        return Ok(ExitCode::SUCCESS);
    }
    println!(
        "This machine: source consent {}, sink controlled by hub (CDP port {}).",
        if c.source { "on" } else { "off" },
        c.cdp_port
    );
    if !c.browsers.is_empty() {
        println!("Reads: {}", c.browsers.join(", "));
    }
    match hub {
        Ok(Some(p)) if !p.enabled => println!("The hub: cookie sync off."),
        Ok(Some(p)) => println!("The hub: this machine's role is {}.", p.role.slug()),
        Ok(None) => {}
        Err(e) => println!("The hub couldn't be asked: {e}"),
    }
    if !sink.injected.is_empty() || sink.applied_gen > 0 {
        println!(
            "Injected: {} cookies, generation {}.",
            sink.injected.len(),
            sink.applied_gen
        );
    }
    Ok(ExitCode::SUCCESS)
}

fn launch(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    only(args, &["--browser", "--port", "--url"])?;
    let config = Config::load(&paths.config).ok();
    let local = config.as_ref().map_or_default(|c| c.cookies.clone());
    let preferred = value(args, "--browser")?
        .map(|raw| {
            let slug = raw.to_ascii_lowercase();
            Browser::from_slug(&slug).ok_or_else(|| format!("{raw:?} isn't a browser mxtp knows"))
        })
        .transpose()?;
    let port = match value(args, "--port")? {
        Some(p) => p
            .parse::<u16>()
            .ok()
            .filter(|p| *p > 0)
            .ok_or_else(|| format!("--port takes a port number, not {p:?}"))?,
        None => local.cdp_port,
    };
    let url = value(args, "--url")?;
    let opened = super::launch::open(paths, port, Os::here(), preferred, &local.browsers, url)?;
    if opened.already_running {
        println!(
            "Already running: {} on 127.0.0.1:{}.",
            opened.browser, opened.port
        );
    } else {
        println!(
            "Opened {} on 127.0.0.1:{} (profile {}).",
            opened.browser,
            opened.port,
            crate::display(&paths.home, &opened.profile_dir)
        );
    }
    if let Some(mut cfg) = config {
        cfg.cookies.cdp_port = opened.port;
        let t = if opened.already_running {
            super::tick(paths, &cfg, &mut super::Engine::default())
        } else {
            super::tick_force(paths, &cfg, &mut super::Engine::default(), false)
        };
        for l in &t.lines {
            println!("{l}");
        }
        for p in &t.problems {
            eprintln!("problem: {p}");
        }
    }
    Ok(ExitCode::SUCCESS)
}

/// Zero-decryption local browser cookie domain discovery (`mxtp cookies discover [--json]`).
/// Reads ONLY distinct normalized hostnames from local browser stores (never decrypts cookies,
/// never touches OS keychains, and excludes sensitive/blocklisted domains). If this machine is
/// paired with a hub, also annotates whether each domain is already on Mixtape's allowlist.
fn discover_cmd(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    only(args, &["--json"])?;
    let json_out = args.contains(&"--json");
    let config = Config::load(&paths.config).ok();
    let policy = config.as_ref().and_then(|cfg| {
        crate::http::cookie_policy(&cfg.hub, &cfg.token, None)
            .ok()
            .flatten()
    });

    let mut blocked: Vec<String> = Vec::new();
    let mut hard_hosts: Vec<String> = Vec::new();
    if let Some(cfg) = &config
        && let Some(h) = super::hub_host(&cfg.hub)
    {
        blocked.push(h.clone());
        hard_hosts.push(h);
    }
    if let Some(p) = &policy {
        for h in &p.hard_block_hosts {
            blocked.push(h.clone());
            hard_hosts.push(h.clone());
        }
        for r in &p.policy.rules {
            if r.verdict == mixtape_core::cookies::Verdict::Revoke {
                blocked.push(r.pattern.clone());
            }
        }
    }
    blocked.sort();
    blocked.dedup();
    hard_hosts.sort();
    hard_hosts.dedup();

    let blocked_refs: Vec<&str> = blocked.iter().map(String::as_str).collect();
    let hard_refs: Vec<&str> = hard_hosts.iter().map(String::as_str).collect();
    let found = super::discover::discover_domains(&paths.home, Os::here(), &blocked_refs);

    let rows: Vec<serde_json::Value> = found
        .iter()
        .map(|d| {
            let in_allowlist = policy.as_ref().map(|p| {
                p.policy.domain_status(&d.domain, &hard_refs) == mixtape_core::cookies::Status::Kept
            });
            let browsers: Vec<&str> = d.browsers.iter().map(|b| b.slug()).collect();
            json!({
                "domain": d.domain,
                "browsers": browsers,
                "in_allowlist": in_allowlist,
            })
        })
        .collect();

    if json_out {
        let out = json!({
            "hub_checked": policy.is_some(),
            "zero_decryption": true,
            "domains": rows,
        });
        println!(
            "{}",
            serde_json::to_string_pretty(&out).map_err(|e| e.to_string())?
        );
        return Ok(ExitCode::SUCCESS);
    }

    if found.is_empty() {
        println!("No non-sensitive browser cookie domains found (read-only, zero decryption).");
        return Ok(ExitCode::SUCCESS);
    }
    println!(
        "Discovered {} site {} in local browsers (read-only, zero decryption):",
        found.len(),
        if found.len() == 1 {
            "domain"
        } else {
            "domains"
        }
    );
    for (d, row) in found.iter().zip(&rows) {
        let browsers: Vec<&str> = d.browsers.iter().map(|b| b.name()).collect();
        let status = match row["in_allowlist"].as_bool() {
            Some(true) => "  [in allowlist]",
            Some(false) | None => "",
        };
        println!("  {}  ({}){status}", d.domain, browsers.join(", "));
    }
    if let Some(cfg) = &config {
        println!(
            "Add sites to your allowlist on {}/cookies.",
            cfg.hub.trim_end_matches('/')
        );
    }
    Ok(ExitCode::SUCCESS)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn consent_is_given_and_withdrawn_in_client_toml() {
        let home = tempfile::tempdir().unwrap();
        let paths = Paths::new(home.path());
        Config {
            // Nothing listens there: telling the hub fails fast and is best effort.
            hub: "http://127.0.0.1:1".into(),
            client_id: "c".into(),
            token: "t".into(),
            machine: "m".into(),
            adopt: Vec::new(),
            project_roots: Vec::new(),
            memory_store: None,
            cookies: crate::config::CookiesConfig::default(),
            artifacts: crate::config::ArtifactsConfig::default(),
            board_remote_actions: false,
        }
        .save(&paths.config)
        .unwrap();
        assert!(run(&paths, &["enable"]).is_err());
        assert!(run(&paths, &["enable", "--source", "--browser", "netscape"]).is_err());
        let _ = run(&paths, &["enable", "--source", "--browser", "firefox:work"]).unwrap();
        let _ = run(&paths, &["enable", "--sink", "--cdp-port=9333"]).unwrap();
        let c = Config::load(&paths.config).unwrap().cookies;
        assert!(c.source && c.sink);
        assert_eq!(c.cdp_port, 9333);
        assert_eq!(c.browsers, ["firefox:work"]);
        let _ = run(&paths, &["disable", "--source"]).unwrap();
        let c = Config::load(&paths.config).unwrap().cookies;
        assert!(!c.source && c.sink);
        let _ = run(&paths, &["disable"]).unwrap();
        let c = Config::load(&paths.config).unwrap().cookies;
        assert!(!c.active());
        assert_eq!(
            run(&paths, &["sync"]).unwrap(),
            ExitCode::FAILURE,
            "sync reports failure when hub is unreachable even without local consent"
        );
        assert_eq!(
            run(&paths, &["sync", "--force"]).unwrap(),
            ExitCode::FAILURE,
            "sync --force is accepted and fails cleanly when hub is unreachable"
        );
        assert!(run(&paths, &["sync", "--unknown"]).is_err());
        assert!(
            is_local(&["status"])
                && is_local(&[])
                && is_local(&["discover"])
                && !is_local(&["list"])
        );
        assert_eq!(run(&paths, &["discover"]).unwrap(), ExitCode::SUCCESS);
        assert_eq!(
            run(&paths, &["discover", "--json"]).unwrap(),
            ExitCode::SUCCESS
        );
        assert!(run(&paths, &["discover", "--unknown"]).is_err());
    }
}
