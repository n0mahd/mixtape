//! `mixtaped cookies …` on this machine, with no CLI token: this machine's consent in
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
pub const LOCAL: &[&str] = &["enable", "disable", "status", "doctor", "sync", "launch"];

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

/// Runs `mixtaped cookies <args>` for a local verb.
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
            only(rest, &[])?;
            let config = Config::load(&paths.config)?;
            if !config.cookies.active() {
                return Err(
                    "cookie sync is off on this machine; run `mixtaped cookies enable --source` or `--sink` first".to_owned(),
                );
            }
            let t = super::tick(paths, &config, &mut super::Engine::default());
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
        other => Err(format!("unknown: mixtaped cookies {other}")),
    }
}

fn enable(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    only(args, &["--source", "--sink", "--browser", "--cdp-port"])?;
    let source = args.contains(&"--source");
    let sink = args.contains(&"--sink");
    if !source && !sink {
        return Err(
            "say --source (read this machine's browser) or --sink (inject into it)".to_owned(),
        );
    }
    let browsers: Vec<String> = values(args, "--browser")
        .into_iter()
        .map(str::to_owned)
        .collect();
    for b in &browsers {
        let slug = b.split(':').next().unwrap_or_default().to_ascii_lowercase();
        if Browser::from_slug(&slug).is_none() {
            return Err(format!("{b:?} isn't a browser mixtaped knows"));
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
                    "Note: no supported browser cookie store was found yet. Run `mixtaped cookies doctor` after signing into a browser."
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
                        "Note: {} cookies couldn't be decrypted yet. Run `mixtaped cookies doctor` for details.",
                        st.undecryptable
                    );
                }
            }
        }
    }
    if sink {
        println!(
            "This machine may now have kept cookies injected into its browser, once the owner makes it a sink there. Run `mixtaped cookies launch` to open a synced Chromium browser on port {}.",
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
            Ok(n) => println!("Removed the {n} cookies mixtaped injected into the browser."),
            Err(e) => {
                let n = SinkState::load(&sink_state::path(paths)).injected.len();
                eprintln!(
                    "problem: the {n} cookies mixtaped injected stay in the browser for now ({e}). Start it with --remote-debugging-port={} and run `mixtaped cookies disable --sink` again to remove them.",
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
        "Cookie sync on this machine: source {}, sink {}.",
        if after.source { "on" } else { "off" },
        if after.sink { "on" } else { "off" }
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
        "This machine: source {}, sink {} (CDP port {}).",
        if c.source { "on" } else { "off" },
        if c.sink { "on" } else { "off" },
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
            Browser::from_slug(&slug)
                .ok_or_else(|| format!("{raw:?} isn't a browser mixtaped knows"))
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
    if let Some(mut cfg) = config
        && cfg.cookies.sink
    {
        cfg.cookies.cdp_port = opened.port;
        let t = super::tick(paths, &cfg, &mut super::Engine::default());
        for l in &t.lines {
            println!("{l}");
        }
        for p in &t.problems {
            eprintln!("problem: {p}");
        }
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
        assert!(
            run(&paths, &["sync"]).is_err(),
            "nothing to sync with consent off"
        );
        assert!(is_local(&["status"]) && is_local(&[]) && !is_local(&["list"]));
    }
}
