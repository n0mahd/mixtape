//! Setting up a new hub on this machine: what is in place (Tailscale, `mixtape-hub`, its
//! config and service), the command that installs it, and the one-time link that creates
//! the owner's first passkey. The link is opened in the system browser straight from here;
//! the window never sees it (it works once, for anyone who has it).

use std::path::Path;
use std::time::Duration;

use serde::{Deserialize, Serialize};

use crate::pairing::hub_origin;
use crate::process;
use crate::services::ServiceState;

/// The README's one-line installer; the hub's address goes after `--`.
const GET_SH: &str = "curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh | sh -s --";

/// The port the README suggests.
const DEFAULT_PORT: u16 = 7443;

/// What the "Set up a new hub" steps show.
#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct HubSetup {
    /// The hub runs on Linux with systemd only.
    pub os_supported: bool,
    pub tailscale_installed: bool,
    pub tailscale_running: bool,
    /// This machine's Tailscale name (`box.tailnet.ts.net`), when it is up.
    pub tailscale_name: Option<String>,
    /// `https://<tailscale name>:7443`, or the configured address.
    pub suggested_url: Option<String>,
    pub hub_installed: bool,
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

/// `public_url` from a hub.toml, when it is a plain origin.
#[must_use]
pub fn read_public_url(text: &str) -> Option<String> {
    toml::from_str::<HubToml>(text)
        .ok()?
        .public_url
        .and_then(|u| hub_origin(&u).ok())
}

/// Looks at this machine.
#[must_use]
pub fn check(home: &Path) -> HubSetup {
    let os_supported = cfg!(target_os = "linux");
    let tailscale = process::find_on_path("tailscale");
    let (tailscale_running, tailscale_name) = tailscale.as_ref().map_or((false, None), |t| {
        let out = process::run(t, &["status", "--json"], Duration::from_secs(5), &[]);
        read_tailscale(&out.text)
    });
    let hub_url = std::fs::read_to_string(home.join(".config/mixtape/hub.toml"))
        .ok()
        .and_then(|t| read_public_url(&t));
    let suggested_url = hub_url.clone().or_else(|| {
        tailscale_name
            .as_ref()
            .map(|n| format!("https://{n}:{DEFAULT_PORT}"))
    });
    let hub_service = if !os_supported {
        ServiceState::Unknown
    } else if home
        .join(".config/systemd/user/mixtape-hub.service")
        .exists()
    {
        process::output("systemctl", &["--user", "is-active", "mixtape-hub.service"])
            .map_or(ServiceState::Unknown, |w| ServiceState::from_systemctl(&w))
    } else {
        ServiceState::Missing
    };
    HubSetup {
        os_supported,
        tailscale_installed: tailscale.is_some(),
        tailscale_running,
        tailscale_name,
        install_command: install_command(suggested_url.as_deref()),
        suggested_url,
        hub_installed: process::find_tool(home, "mixtape-hub").is_some()
            || process::find_tool(home, "mxtp").is_some(),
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

/// The one-time passkey link `mixtape-hub setup` prints, when it is on the hub's own
/// address: `<origin>/setup/<hex>`.
#[must_use]
pub fn setup_link(output: &str, origin: &str) -> Option<String> {
    let prefix = format!("{origin}/setup/");
    output.split_whitespace().find_map(|word| {
        let token = word.strip_prefix(&prefix)?;
        (!token.is_empty() && token.chars().all(|c| c.is_ascii_hexdigit())).then(|| word.to_owned())
    })
}

/// Runs `mixtape-hub setup` and returns the link to open, never its output.
///
/// # Errors
/// The hub isn't installed or configured, or printed no link for its own address.
pub fn first_run_link(home: &Path) -> Result<String, String> {
    let (hub, args): (PathBuf, &[&str]) = if let Some(h) = process::find_tool(home, "mixtape-hub") {
        (h, &["setup"])
    } else if let Some(m) = process::find_tool(home, "mxtp") {
        (m, &["hub", "setup"])
    } else {
        return Err("mxtp (mixtape-hub) isn't installed yet. Run the install command first.".to_owned());
    };
    let origin = std::fs::read_to_string(home.join(".config/mixtape/hub.toml"))
        .ok()
        .and_then(|t| read_public_url(&t))
        .ok_or(
            "The hub has no public_url in ~/.config/mixtape/hub.toml, so it can't make passkeys.",
        )?;
    let out = process::run(&hub, args, Duration::from_secs(30), &[]);
    if !out.ok {
        return Err(
            "mixtape-hub setup didn't make a link. Run it in a terminal to see why.".to_owned(),
        );
    }
    setup_link(&out.text, &origin)
        .ok_or_else(|| "mixtape-hub setup printed no link for the hub's address.".to_owned())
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
        assert_eq!(read_public_url("knowledge = \"~/K\""), None);
        assert_eq!(read_public_url("public_url = \"http://x\""), None);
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
}
