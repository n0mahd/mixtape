//! `mixtaped cookies doctor`: what cookie sync can see and reach on this machine. The
//! browsers and profiles found, each store's schema version and how its values are kept
//! (`plain`, `v10`, `v11 keyring`, `keychain`) and how many decrypt; this machine's
//! consent; the hub's role for it; and whether a browser answers on the CDP port. Counts
//! only: never a cookie's name or value.

use crate::config::{Config, Paths};

use super::discover::{self, Os};
use super::{Engine, chromium};

fn on_off(b: bool) -> &'static str {
    if b { "on" } else { "off" }
}

/// The doctor's lines.
#[must_use]
pub fn report(paths: &Paths, config: Option<&Config>, os: Os) -> Vec<String> {
    let mut out = Vec::new();
    let local = config.map_or_default(|c| c.cookies.clone());
    out.push(format!(
        "This machine's source consent ([cookies] in client.toml): {} (sinks are controlled from the hub; CDP port {}).",
        on_off(local.source),
        local.cdp_port
    ));
    match config {
        None => out.push("Not paired with a hub, so its role isn't known.".to_owned()),
        Some(c) => match crate::http::cookie_policy(&c.hub, &c.token, None) {
            Ok(Some(p)) if !p.enabled => {
                out.push("The hub has cookie sync off.".to_owned());
            }
            Ok(Some(p)) => out.push(format!(
                "The hub's role for this machine: {}{}.",
                p.role.slug(),
                p.browser
                    .map_or_default(|b| format!(", reading {}", b.name()))
            )),
            Ok(None) => {}
            Err(e) => out.push(format!(
                "The hub couldn't be asked for this machine's role: {e}"
            )),
        },
    }
    let profiles = discover::all(&paths.home, os);
    if profiles.is_empty() {
        out.push("No browser with a cookie store was found.".to_owned());
    }
    let mut engine = Engine::new(os);
    for p in &profiles {
        let shown = crate::display(&paths.home, &p.db);
        let keys = engine.keys_for(p.browser);
        match super::read_profile(p, keys) {
            Ok(h) => {
                let undecryptable = if h.undecryptable > 0 {
                    format!(", {} can't be decrypted here", h.undecryptable)
                } else {
                    String::new()
                };
                out.push(format!(
                    "{} ({shown}): schema {}, {} cookies ({}){undecryptable}.",
                    p.spec(),
                    h.schema,
                    h.cookies.len(),
                    chromium::kinds_label(&h.kinds, os)
                ));
                if let Some(issue) = h.keyring_issue {
                    out.push(format!("  hint: {}.", super::keyring::hint(issue)));
                }
            }
            Err(e) => out.push(format!("{} ({shown}): can't be read: {e}.", p.spec())),
        }
    }
    if local.source {
        match discover::select(&paths.home, os, &local.browsers, None) {
            Ok(sel) if !sel.is_empty() => out.push(format!(
                "A source reads: {}.",
                sel.iter()
                    .map(discover::Profile::spec)
                    .collect::<Vec<_>>()
                    .join(", ")
            )),
            Ok(_) => {}
            Err(e) => out.push(format!("[cookies] browsers: {e}.")),
        }
    }
    match super::cdp::version(local.cdp_port) {
        Ok(v) => out.push(format!(
            "CDP on 127.0.0.1:{}: {} answers.",
            local.cdp_port, v.browser
        )),
        Err(e) => out.push(format!(
            "CDP on 127.0.0.1:{}: {e}. Run `mxtp cookies launch` (or start Chromium with --remote-debugging-port={} and a separate --user-data-dir).",
            local.cdp_port, local.cdp_port
        )),
    }
    let sink = super::sink_state::SinkState::load(&super::sink_state::path(paths));
    if !sink.injected.is_empty() || sink.applied_gen > 0 {
        out.push(format!(
            "Injected here: {} cookies (generation {}).",
            sink.injected.len(),
            sink.applied_gen
        ));
    }
    out
}
