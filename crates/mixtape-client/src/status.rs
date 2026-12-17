//! Read-only local machine status snapshot for `mxtp status --json` and Mixtape Desktop.
//!
//! Performs zero network I/O and writes nothing on disk. Never includes the machine token
//! or any other secret.

use std::path::Path;

use mixtape_core::status::{
    CookiesConsent, DetectedAgent, MachineStatus, build_problems, compute_led, display_host,
    headline,
};

use crate::config::{Config, Paths, State};
use crate::last::LastUpdate;
use crate::t3_overlay::onboarding;
use crate::themes::{self, ThemeEnv};

/// Every harness or host whose marker exists under `home`, agents first, in Mixtape's order.
#[must_use]
pub fn detect_agents(home: &Path) -> Vec<DetectedAgent> {
    let mut found: Vec<DetectedAgent> = mixtape_harness::layouts()
        .iter()
        .filter(|l| mixtape_fs::is_present(home, l))
        .map(|l| DetectedAgent {
            id: l.kind.id().to_owned(),
            name: l.kind.display_name().to_owned(),
            marker: l.marker.to_owned(),
            host: l.kind.is_host(),
        })
        .collect();
    found.sort_by_key(|a| a.host);
    found
}

/// Collects the authoritative local machine status snapshot for `paths`.
///
/// Works on both unpaired and paired logins, handles corrupt config/state files without
/// leaking their contents, and performs no network requests or writes.
#[must_use]
pub fn collect(paths: &Paths) -> MachineStatus {
    let mut read_error: Option<String> = None;

    let config = match std::fs::read_to_string(&paths.config) {
        Ok(text) => {
            if let Ok(c) = toml::from_str::<Config>(&text) {
                Some(c)
            } else {
                read_error = Some(format!("{} isn't valid", paths.config.display()));
                None
            }
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => None,
        Err(e) => {
            read_error = Some(format!("can't read {}: {e}", paths.config.display()));
            None
        }
    };

    let state = match std::fs::read(&paths.state) {
        Ok(bytes) => {
            if let Ok(s) = serde_json::from_slice::<State>(&bytes) {
                s
            } else {
                read_error.get_or_insert_with(|| format!("{} isn't valid", paths.state.display()));
                State::default()
            }
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => State::default(),
        Err(e) => {
            read_error.get_or_insert_with(|| format!("can't read {}: {e}", paths.state.display()));
            State::default()
        }
    };

    let last = LastUpdate::load(&paths.last_update).unwrap_or_default();

    let paired = config.is_some();
    let hub_url = config
        .as_ref()
        .and_then(|c| crate::release::origin_and_rp(&c.hub).ok().map(|(o, _)| o));
    let hub_host = hub_url.as_deref().map(display_host);
    let client_id = config
        .as_ref()
        .map(|c| c.client_id.clone())
        .filter(|id| !id.is_empty());
    let machine_name = config.as_ref().map(|c| c.machine.clone());

    let problems = build_problems(
        read_error.as_deref(),
        state.last_contact_error,
        &last.problems,
    );
    let led = compute_led(
        paired,
        read_error.is_some(),
        &problems,
        state.last_applied,
        false,
    );
    let headline = headline(led, state.last_applied);

    let cookies = config.as_ref().map_or_default(|c| CookiesConsent {
        source: c.cookies.source,
        sink: c.cookies.sink,
        cdp_port: c.cookies.cdp_port,
        browsers: c.cookies.browsers.clone(),
    });
    let board_remote_actions = config.as_ref().is_some_and(|c| c.board_remote_actions);

    let t3_overlay =
        onboarding::is_t3_detected(&paths.home).then(|| onboarding::collect_status(paths));
    let app_themes = themes::collect_status(&ThemeEnv::from_paths(paths));

    MachineStatus {
        paired,
        led,
        headline,
        hub_url,
        hub_host,
        client_id,
        machine_name,
        applied_update: state.last_applied,
        last_ok_at: state.last_hub_ok_at,
        last_change_at: (last.at > 0).then_some(last.at),
        problems,
        agents: detect_agents(&paths.home),
        mxtp_version: Some(format!("mxtp {}", mixtape_core::version::current_version())),
        cookies,
        board_remote_actions,
        t3_overlay,
        app_themes: Some(app_themes),
        read_error,
    }
}
