//! Pure machine-status DTOs and classification rules shared between `mxtp status --json`
//! and Mixtape Desktop's "This machine" view.
//!
//! No I/O, no secrets: none of these types has a field that can carry a machine token.

use serde::{Deserialize, Serialize};

use crate::distribution::{ContactError, is_benign_requires_skip};

/// Default `DevTools` port for cookie injection (`[cookies].cdp-port`).
pub const DEFAULT_CDP_PORT: u16 = 9223;

/// Default loopback port for `mxtp t3-overlay` (`[t3].overlay_port`).
pub const DEFAULT_T3_OVERLAY_PORT: u16 = 47391;

/// Said when a paired login lacks the background sync timer/LaunchAgent.
pub const NO_TIMER: &str = "Background sync isn't set up, so updates arrive only when you press Sync now. Run the hub's install command in a terminal to add it.";

const fn default_cdp_port() -> u16 {
    DEFAULT_CDP_PORT
}

/// The status light, in the words `documents/design.md` uses beside it.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Led {
    /// Paired and holding the hub's update with no fault.
    Synced,
    /// A pass started here is running.
    Syncing,
    /// Paired, but no update has been applied yet.
    Waiting,
    /// A fault to fix on this machine.
    Attention,
    /// Not paired with a hub.
    #[default]
    NotPaired,
}

impl Led {
    #[must_use]
    pub const fn word(self) -> &'static str {
        match self {
            Self::Synced => "Synced",
            Self::Syncing => "Syncing",
            Self::Waiting => "Waiting",
            Self::Attention => "Attention",
            Self::NotPaired => "Not paired",
        }
    }
}

/// One line of the Attention card. `fault` lines are for the owner to fix here; the rest
/// (notes to bring in, skipped hooks, unmanaged files) are working as meant and are never
/// shown in red (decision 0089).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Problem {
    pub text: String,
    pub fault: bool,
}

/// One harness or host detected on this machine.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DetectedAgent {
    /// The stable id (`claude-code`, `codex`, …).
    pub id: String,
    /// The name shown (`Claude Code`, `Codex`, …).
    pub name: String,
    /// The folder that showed it, relative to the home (`.claude`).
    pub marker: String,
    /// A host that runs other agents (T3 Code, Herdr) rather than an agent.
    pub host: bool,
}

/// Local browser sign-in consent (`snake_case` JSON, never any token or cookie value).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CookiesConsent {
    #[serde(default)]
    pub source: bool,
    #[serde(default)]
    pub sink: bool,
    #[serde(default = "default_cdp_port")]
    pub cdp_port: u16,
    #[serde(default)]
    pub browsers: Vec<String>,
}

impl Default for CookiesConsent {
    fn default() -> Self {
        Self {
            source: false,
            sink: false,
            cdp_port: DEFAULT_CDP_PORT,
            browsers: Vec::new(),
        }
    }
}

/// Whether the user-level background service for `mxtp t3-overlay` is running.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum OverlayServiceStatus {
    Active,
    Stopped,
}

impl OverlayServiceStatus {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Active => "active",
            Self::Stopped => "stopped",
        }
    }
}

/// Status of the zero-fork T3 Code overlay on this machine, returned by
/// `mxtp t3-overlay status --json` and `mxtp status --json` (never holds any secret).
#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct T3OverlayStatus {
    pub t3_detected: bool,
    pub enabled: bool,
    pub service: OverlayServiceStatus,
    #[serde(default)]
    pub service_installed: bool,
    #[serde(default)]
    pub listening: bool,
    pub port: u16,
    pub url: String,
    pub fingerprint: Option<String>,
    pub desktop_configured: bool,
}

/// Status of one external host app's Mixtape themes on this machine, matching
/// `mxtp themes status --json` (read-only, never holds any secret).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppThemeStatus {
    pub detected: bool,
    pub installed: bool,
    pub active: bool,
    #[serde(default)]
    pub mode: Option<String>,
}

/// Combined status of external host apps supported by `mxtp themes` (Herdr Desktop and T3 Code).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppThemesStatus {
    pub herdr_desktop: AppThemeStatus,
    pub t3: AppThemeStatus,
}

/// Canonical machine status snapshot emitted by `mxtp status --json` and consumed by
/// Mixtape Desktop. Never holds any secret or machine token.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct MachineStatus {
    pub paired: bool,
    pub led: Led,
    /// "Synced · Update 14", "Not paired", "Attention · Update 14", …
    pub headline: String,
    /// The hub's origin (`https://host:port`), never a path or query.
    pub hub_url: Option<String>,
    /// The hub's host name alone, for display.
    pub hub_host: Option<String>,
    /// This machine's non-secret paired client id on the hub, if paired.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_id: Option<String>,
    pub machine_name: Option<String>,
    pub applied_update: Option<u64>,
    /// Seconds since the Unix epoch.
    pub last_ok_at: Option<u64>,
    pub last_change_at: Option<u64>,
    #[serde(default)]
    pub problems: Vec<Problem>,
    #[serde(default)]
    pub agents: Vec<DetectedAgent>,
    #[serde(default)]
    pub mxtp_version: Option<String>,
    #[serde(default)]
    pub cookies: CookiesConsent,
    /// Local opt-in consent for Live Work Board remote replies (`board_remote_actions` in `client.toml`).
    #[serde(default)]
    pub board_remote_actions: bool,
    /// Present only when T3 Code (`~/.t3/userdata`) is detected on this machine.
    #[serde(default)]
    pub t3_overlay: Option<T3OverlayStatus>,
    /// Status of Mixtape Light & Dark themes for detected host apps (Herdr Desktop, T3 Code).
    #[serde(default)]
    pub app_themes: Option<AppThemesStatus>,
    /// A file that exists but couldn't be read or parsed (never holds its contents).
    #[serde(default)]
    pub read_error: Option<String>,
}

/// Builds the Attention card's lines: any file read error first, then the contact error,
/// then the last update's problems with faults before notes. Benign `requires`-skipped
/// items are omitted so the Attention card stays hidden when nothing needs action here.
#[must_use]
pub fn build_problems(
    read_error: Option<&str>,
    last_contact_error: Option<ContactError>,
    raw_problems: &[String],
) -> Vec<Problem> {
    let mut out = Vec::new();
    if let Some(e) = last_contact_error {
        out.push(Problem {
            text: format!("Can't reach the hub ({}).", e.kind.label()),
            fault: true,
        });
    }
    let mut lines: Vec<Problem> = raw_problems
        .iter()
        .filter(|t| !is_benign_requires_skip(t))
        .map(|t| Problem {
            text: t.clone(),
            fault: is_fault(t),
        })
        .collect();
    lines.sort_by_key(|p| !p.fault);
    out.extend(lines);
    if let Some(e) = read_error {
        out.insert(
            0,
            Problem {
                text: e.to_owned(),
                fault: true,
            },
        );
    }
    out
}

/// Computes the status light from pairing state, read errors, classified problems,
/// applied update number, and whether a sync pass is currently running.
#[must_use]
pub fn compute_led(
    paired: bool,
    has_read_error: bool,
    problems: &[Problem],
    applied_update: Option<u64>,
    syncing: bool,
) -> Led {
    if !paired && !has_read_error {
        Led::NotPaired
    } else if syncing {
        Led::Syncing
    } else if problems.iter().any(|p| p.fault) {
        Led::Attention
    } else if applied_update.is_none() {
        Led::Waiting
    } else {
        Led::Synced
    }
}

/// "Synced · Update 14", "Not paired", "Attention · Update 14", …
#[must_use]
pub fn headline(led: Led, applied: Option<u64>) -> String {
    match (led, applied) {
        (Led::NotPaired, _) => "Not paired".to_owned(),
        (Led::Waiting, _) => "Paired · waiting for the first update".to_owned(),
        (Led::Attention, None) => "Attention needed".to_owned(),
        (led, Some(n)) => format!("{} · Update {n}", led.word()),
        (led, None) => led.word().to_owned(),
    }
}

/// The tray icon's tooltip: the headline, and the machine and hub when paired.
#[must_use]
pub fn tooltip(headline: &str, machine: Option<&str>, hub_host: Option<&str>) -> String {
    match (machine, hub_host) {
        (Some(m), Some(h)) => format!("Mixtape: {headline}\n{m} on {h}"),
        _ => format!("Mixtape: {headline}"),
    }
}

/// The host of an origin, without scheme or port.
#[must_use]
pub fn display_host(origin: &str) -> String {
    let rest = origin.split_once("://").map_or(origin, |(_, r)| r);
    rest.split(':').next().unwrap_or(rest).to_owned()
}

/// Whether a line from mxtp is a machine-sync fault to fix here (decision 0089).
#[must_use]
pub fn is_fault(text: &str) -> bool {
    let notes = text.contains("in Mixtape yet") && text.contains("bring");
    let hook_skipped = text.starts_with("hook ")
        && (text.contains(" skipped here") || text.contains(" skipped: "));
    let skill_skipped = (text.starts_with("skill ")
        || text.starts_with("command ")
        || text.starts_with("subagent "))
        && (text.contains(" skipped: ")
            || text.contains(" skipped here: ")
            || text.contains(" is in both the knowledge repo and the public skills repo"));
    let shadowed = text.contains(" has its own skill ")
        && text.ends_with("the global skill of that name isn't linked there");
    let unmanaged_link = text.contains(" links to ")
        && text.ends_with(", which Mixtape doesn't manage, so it was left alone");
    let own_folder = text.contains(" is your own folder or file, so Mixtape didn't link ");
    let unmanaged_file = text.ends_with(" isn't a file Mixtape made, so it was left alone");
    let mcp_notice = (text.starts_with("MCP server ")
        && (text.contains(" is set up by hand in ")
            || text.contains(" isn't set up on this machine")
            || text.contains(" skipped: ")
            || text.contains(" refused: ")))
        || text.contains(" is also set up by hand in ");
    !(notes
        || hook_skipped
        || skill_skipped
        || shadowed
        || unmanaged_link
        || own_folder
        || unmanaged_file
        || mcp_notice)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::distribution::NetErrorKind;

    #[test]
    fn tray_labels_and_display_host() {
        assert_eq!(headline(Led::Synced, Some(14)), "Synced · Update 14");
        assert_eq!(headline(Led::NotPaired, Some(14)), "Not paired");
        assert_eq!(headline(Led::Attention, None), "Attention needed");
        assert_eq!(headline(Led::Syncing, None), "Syncing");
        assert_eq!(
            headline(Led::Waiting, None),
            "Paired · waiting for the first update"
        );
        assert_eq!(
            tooltip(
                "Synced · Update 14",
                Some("work-laptop"),
                Some("hub.example.ts.net")
            ),
            "Mixtape: Synced · Update 14\nwork-laptop on hub.example.ts.net"
        );
        assert_eq!(tooltip("Not paired", None, None), "Mixtape: Not paired");
        assert_eq!(
            display_host("https://hub.example.ts.net:7443"),
            "hub.example.ts.net"
        );
    }

    #[test]
    fn problems_filter_benign_skips_classify_faults_and_drive_led() {
        let raw = vec![
            "MCP server optional-tool isn't set up on this machine: a path it requires is missing"
                .to_owned(),
            "skill apple-release skipped here: requires xcodebuild (not installed)".to_owned(),
            "2 notes in ~/.claude/projects/x/memory aren't in Mixtape yet, so the folder stays; bring them in from the hub's Memory page"
                .to_owned(),
            "hook fmt skipped here: cargo isn't installed".to_owned(),
            "cua-driver is also set up by hand in Claude Code; remove it there to avoid duplicates"
                .to_owned(),
            "MCP server cua-driver is pinned to this machine, but a path it requires is missing"
                .to_owned(),
            "can't write ~/.codex/config.toml: permission denied".to_owned(),
        ];
        let contact = Some(ContactError {
            at: 1_764_900_000,
            kind: NetErrorKind::Dns,
        });
        let problems = build_problems(None, contact, &raw);
        assert_eq!(problems.len(), 6, "{problems:?}");
        assert!(problems[0].fault && problems[0].text == "Can't reach the hub (DNS).");
        assert!(problems[1].fault && problems[1].text.contains("is pinned to this machine"));
        assert!(problems[2].fault && problems[2].text.starts_with("can't write"));
        assert!(problems[3..].iter().all(|p| !p.fault));
        assert_eq!(
            compute_led(true, false, &problems, Some(9), false),
            Led::Attention
        );

        let benign_only = build_problems(None, None, &raw[..2]);
        assert_eq!(benign_only, Vec::<Problem>::new());
        assert_eq!(
            compute_led(true, false, &benign_only, Some(8), false),
            Led::Synced
        );

        let notes_only = build_problems(None, None, &raw[2..5]);
        assert!(notes_only.iter().all(|p| !p.fault));
        assert_eq!(
            compute_led(true, false, &notes_only, Some(5), false),
            Led::Synced
        );

        let broken = build_problems(Some("client.toml isn't valid"), None, &[]);
        assert_eq!(
            compute_led(false, true, &broken, None, false),
            Led::Attention
        );
    }

    #[test]
    fn machine_status_round_trips_json_without_any_token_field() {
        let status = MachineStatus {
            paired: true,
            led: Led::Synced,
            headline: "Synced · Update 14".to_owned(),
            hub_url: Some("https://hub.example.ts.net:7443".to_owned()),
            hub_host: Some("hub.example.ts.net".to_owned()),
            client_id: Some("c-1".to_owned()),
            machine_name: Some("work-laptop".to_owned()),
            applied_update: Some(14),
            last_ok_at: Some(1_764_900_000),
            last_change_at: Some(1_764_900_100),
            mxtp_version: Some("mxtp 0.1.0".to_owned()),
            cookies: CookiesConsent {
                source: true,
                sink: false,
                cdp_port: 9333,
                browsers: vec!["chrome".to_owned()],
            },
            board_remote_actions: true,
            app_themes: Some(AppThemesStatus::default()),
            ..MachineStatus::default()
        };
        let json = serde_json::to_string(&status).unwrap();
        assert!(!json.to_lowercase().contains("token"), "{json}");
        assert!(json.contains("\"cdp_port\":9333"), "{json}");
        assert!(json.contains("\"board_remote_actions\":true"), "{json}");
        assert_eq!(
            serde_json::from_str::<MachineStatus>(&json).unwrap(),
            status
        );

        // Older `mxtp status --json` payloads without `board_remote_actions` default to `false`.
        let legacy: MachineStatus = serde_json::from_str(
            r#"{"paired":true,"led":"synced","headline":"Synced","hub_url":null,"hub_host":null,"machine_name":"laptop","applied_update":1,"last_ok_at":null,"last_change_at":null}"#,
        )
        .unwrap();
        assert!(!legacy.board_remote_actions);
    }
}
