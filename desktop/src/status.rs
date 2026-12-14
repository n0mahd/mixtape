//! What the window and the tray show about this machine.
//!
//! Queries `mxtp status --json` and deserializes the canonical [`MachineStatus`] DTO from
//! `mixtape-core`, adding only Desktop-owned fields (service manager checks, live syncing
//! flag, Linux Polkit passkey helper readiness, and `mxtp` availability). Falls back
//! gracefully when `mxtp` isn't installed yet or predates `mxtp status --json`.
//!
//! Never exposes the machine's token: [`Status`] has no field that could hold it.

use std::fmt;
use std::path::{Path, PathBuf};
use std::time::Duration;

use serde::{Deserialize, Serialize};

pub use mixtape_core::status::{
    AppThemeStatus, AppThemesStatus, CookiesConsent, Led, MachineStatus, NO_TIMER,
    OverlayServiceStatus, Problem, T3OverlayStatus, compute_led, display_host, headline, is_fault,
    tooltip,
};

use crate::agents::Agent;
use crate::services::{ServiceState, Services};

/// Timeout for querying local `mxtp status --json` (read-only, zero network I/O).
const QUERY_TIMEOUT: Duration = Duration::from_secs(5);

/// Where mxtp keeps `client.toml` for one login (read only, for token redaction, hub
/// origin lookup, and pre-install fallback).
#[derive(Clone, Debug)]
pub struct Files {
    pub config: PathBuf,
}

impl Files {
    #[must_use]
    pub fn new(home: &Path) -> Self {
        Self {
            config: home.join(".config/mixtape/client.toml"),
        }
    }
}

/// The machine's token, kept only to blank it out of anything mxtp prints before the
/// window sees it. No `Serialize`, and `Debug` hides it.
#[derive(Clone, Default, Deserialize)]
pub struct Token(String);

impl Token {
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl fmt::Debug for Token {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Token(<hidden>)")
    }
}

/// Minimal pairing fields read from `client.toml` for token redaction, instant hub URL
/// lookup, and fallback when `mxtp` is missing or predates `mxtp status --json`.
#[derive(Clone, Debug, Deserialize)]
pub struct Pairing {
    pub hub: String,
    #[serde(default)]
    pub client_id: String,
    pub machine: String,
    #[serde(default)]
    pub token: Token,
    #[serde(default)]
    pub board_remote_actions: bool,
}

/// Status of the optional Linux Polkit Fingerprint / Touch ID passkey helper on this
/// machine (present only on Linux when installed or staged for 1-click GUI setup).
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct LinuxPasskeyHelperStatus {
    pub installed: bool,
    pub can_install: bool,
}

/// Read-only status snapshot returned by `mxtp herdr-overlay status --json`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[allow(clippy::struct_excessive_bools)]
pub struct HerdrOverlayStatus {
    pub herdr_detected: bool,
    pub enabled: bool,
    pub mod_installed: bool,
    pub service: OverlayServiceStatus,
    pub service_installed: bool,
    pub listening: bool,
    pub session_present: bool,
    pub port: u16,
    pub url: String,
    pub look_integrated: bool,
}

/// Lightweight status summary for the tray icon and menu.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct TraySummary {
    pub paired: bool,
    pub headline: String,
    pub hub_url: Option<String>,
    pub hub_host: Option<String>,
    pub machine_name: Option<String>,
}

impl TraySummary {
    #[must_use]
    pub fn from_machine(machine: &MachineStatus, syncing: bool) -> Self {
        let hub_url = machine
            .hub_url
            .as_deref()
            .and_then(|u| crate::pairing::hub_origin(u).ok());
        let hub_host = hub_url.as_deref().map(display_host);
        let led = compute_led(
            machine.paired,
            machine.read_error.is_some(),
            &machine.problems,
            machine.applied_update,
            syncing,
        );
        Self {
            paired: machine.paired,
            headline: headline(led, machine.applied_update),
            hub_url,
            hub_host,
            machine_name: machine.machine_name.clone(),
        }
    }
}

/// Everything the window shows. Built only from canonical non-secret DTOs plus
/// Desktop-owned fields: there is deliberately no way to put the token in it.
#[derive(Clone, Debug, Serialize)]
pub struct Status {
    #[serde(flatten)]
    pub machine: MachineStatus,
    pub mxtp_found: bool,
    pub services: Services,
    /// Present when `mxtp herdr-overlay status --json` succeeds on this machine.
    pub herdr_overlay: Option<HerdrOverlayStatus>,
    /// Present only on Linux when the Polkit Fingerprint passkey helper is installed or
    /// staged and ready for 1-click GUI installation.
    pub linux_passkey_helper: Option<LinuxPasskeyHelperStatus>,
}

impl Status {
    /// Builds the full Desktop status from a [`MachineStatus`] (from `mxtp status --json`
    /// or pre-install fallback) plus Desktop-only fields (`mxtp_found`, `syncing`,
    /// `services`, `herdr_overlay`, `linux_passkey_helper`).
    #[must_use]
    pub fn from_machine(
        mut machine: MachineStatus,
        mxtp_found: bool,
        syncing: bool,
        services: Services,
        linux_passkey_helper: Option<LinuxPasskeyHelperStatus>,
    ) -> Self {
        machine.hub_url = machine
            .hub_url
            .as_deref()
            .and_then(|u| crate::pairing::hub_origin(u).ok());
        machine.hub_host = machine.hub_url.as_deref().map(display_host);
        machine.client_id = None;
        if machine.paired && services.timer == ServiceState::Missing {
            machine.problems.push(Problem {
                text: NO_TIMER.to_owned(),
                fault: false,
            });
        }
        machine.led = compute_led(
            machine.paired,
            machine.read_error.is_some(),
            &machine.problems,
            machine.applied_update,
            syncing,
        );
        machine.headline = headline(machine.led, machine.applied_update);
        Self {
            machine,
            mxtp_found,
            services,
            herdr_overlay: None,
            linux_passkey_helper,
        }
    }

    /// Attaches optional read-only Herdr Desktop overlay status from `mxtp herdr-overlay status --json`.
    #[must_use]
    pub fn with_herdr_overlay(mut self, herdr_overlay: Option<HerdrOverlayStatus>) -> Self {
        self.herdr_overlay = herdr_overlay;
        self
    }
}

/// Runs `mxtp status --json` with bounded stdout capture and timeout, returning the
/// canonical [`MachineStatus`] when `mxtp` succeeds and prints valid JSON.
#[must_use]
pub fn query_mxtp(mxtp: &Path) -> Option<MachineStatus> {
    let raw = crate::process::run_stdout(mxtp, &["status", "--json"], QUERY_TIMEOUT)?;
    serde_json::from_str::<MachineStatus>(raw.trim()).ok()
}

/// Runs `mxtp herdr-overlay status --json` read-only with bounded stdout capture and timeout.
/// Returns `None` gracefully when `mxtp` predates `mxtp herdr-overlay`.
#[must_use]
pub fn query_herdr_overlay(mxtp: &Path) -> Option<HerdrOverlayStatus> {
    let raw =
        crate::process::run_stdout(mxtp, &["herdr-overlay", "status", "--json"], QUERY_TIMEOUT)?;
    serde_json::from_str::<HerdrOverlayStatus>(raw.trim()).ok()
}

/// Lightweight read of `client.toml` alone, used for token redaction, instant hub URL
/// lookup, and graceful fallback when `mxtp` isn't installed yet or predates
/// `mxtp status --json`.
#[derive(Clone, Debug, Default)]
pub struct PairingSnapshot {
    pub pairing: Option<Pairing>,
    pub read_error: Option<String>,
}

impl PairingSnapshot {
    /// Reads `client.toml`. A missing file means not paired; a corrupt file sets
    /// `read_error` without exposing its contents.
    #[must_use]
    pub fn read(files: &Files) -> Self {
        let mut out = Self::default();
        match std::fs::read_to_string(&files.config) {
            Ok(text) => match toml::from_str::<Pairing>(&text) {
                Ok(p) => out.pairing = Some(p),
                Err(_) => out.read_error = Some(format!("{} isn't valid", files.config.display())),
            },
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
            Err(e) => out.read_error = Some(format!("can't read {}: {e}", files.config.display())),
        }
        out
    }

    #[must_use]
    pub fn paired(&self) -> bool {
        self.pairing.is_some()
    }

    /// The token, to blank out of mxtp's output.
    #[must_use]
    pub fn token(&self) -> Option<&str> {
        self.pairing
            .as_ref()
            .map(|p| p.token.as_str())
            .filter(|t| !t.is_empty())
    }

    /// This machine's non-secret paired client id on the hub (from `client.toml`), never a token.
    #[must_use]
    pub fn client_id(&self) -> Option<&str> {
        self.pairing
            .as_ref()
            .map(|p| p.client_id.as_str())
            .filter(|id| !id.is_empty())
    }

    #[must_use]
    pub fn hub_url(&self) -> Option<String> {
        self.pairing
            .as_ref()
            .and_then(|p| crate::pairing::hub_origin(&p.hub).ok())
    }

    fn to_machine(&self, agents: Vec<Agent>, mxtp_version: Option<String>) -> MachineStatus {
        let problems = self.read_error.as_ref().map_or_default(|e| {
            vec![Problem {
                text: e.clone(),
                fault: true,
            }]
        });
        MachineStatus {
            paired: self.paired(),
            hub_url: self.hub_url(),
            machine_name: self.pairing.as_ref().map(|p| p.machine.clone()),
            board_remote_actions: self
                .pairing
                .as_ref()
                .is_some_and(|p| p.board_remote_actions),
            problems,
            agents,
            mxtp_version,
            read_error: self.read_error.clone(),
            ..MachineStatus::default()
        }
    }

    #[must_use]
    pub fn tray_summary(&self, syncing: bool) -> TraySummary {
        TraySummary::from_machine(&self.to_machine(Vec::new(), None), syncing)
    }

    /// Fallback [`Status`] when `mxtp` isn't installed yet (fresh install / unpaired) or
    /// is older than `mxtp status --json`.
    #[must_use]
    pub fn fallback_status(
        &self,
        syncing: bool,
        agents: Vec<Agent>,
        mxtp_version: Option<String>,
        mxtp_found: bool,
        services: Services,
        linux_passkey_helper: Option<LinuxPasskeyHelperStatus>,
    ) -> Status {
        Status::from_machine(
            self.to_machine(agents, mxtp_version),
            mxtp_found,
            syncing,
            services,
            linux_passkey_helper,
        )
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::services::Services;

    fn write(path: &Path, text: &str) {
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, text).unwrap();
    }

    const CLIENT: &str = r#"
hub = "https://hub.example.ts.net:7443"
client_id = "c-1"
token = "SECRET-MACHINE-TOKEN-1234567890"
machine = "work-laptop"
project_roots = ["~/Projects"]
"#;

    #[test]
    fn no_client_toml_is_not_paired() {
        let home = tempfile::tempdir().unwrap();
        let snap = PairingSnapshot::read(&Files::new(home.path()));
        let st = snap.fallback_status(false, Vec::new(), None, false, Services::default(), None);
        assert!(!st.machine.paired && !st.mxtp_found);
        assert_eq!(st.machine.led, Led::NotPaired);
        assert_eq!(st.machine.headline, "Not paired");
        assert_eq!(st.machine.problems, Vec::<Problem>::new());
    }

    fn load_capability(root: &Path, name: &str) -> (Vec<String>, Vec<String>, Vec<String>) {
        let cap_json: serde_json::Value = serde_json::from_str(
            &std::fs::read_to_string(root.join("capabilities").join(name)).unwrap(),
        )
        .unwrap();
        let list = |key: &str| -> Vec<String> {
            cap_json
                .get(key)
                .and_then(serde_json::Value::as_array)
                .map_or_default(|arr| {
                    arr.iter()
                        .filter_map(|v| v.as_str().map(str::to_owned))
                        .collect()
                })
        };
        (list("windows"), list("webviews"), list("permissions"))
    }

    #[test]
    fn every_command_is_registered_in_build_rs_and_capabilities() {
        let root = Path::new(env!("CARGO_MANIFEST_DIR"));
        let app_rs = std::fs::read_to_string(root.join("src/app.rs")).unwrap();
        let build_rs = std::fs::read_to_string(root.join("build.rs")).unwrap();

        let (main_wins, main_wvs, main_perms) = load_capability(root, "default.json");
        let (hub_wins, hub_wvs, hub_perms) = load_capability(root, "hub-passkey.json");
        let (prompt_wins, prompt_wvs, prompt_perms) = load_capability(root, "passkey-prompt.json");

        assert!(main_wins.is_empty(), "default.json must omit windows");
        assert_eq!(main_wvs, vec!["main"]);
        assert!(hub_wins.is_empty(), "hub-passkey.json must omit windows");
        assert_eq!(hub_wvs, vec!["hub"]);
        assert_eq!(prompt_wins, vec!["passkey-prompt"]);
        assert_eq!(prompt_wvs, Vec::<String>::new());

        assert_eq!(
            hub_perms,
            vec![
                "allow-passkey-status",
                "allow-passkey-create",
                "allow-passkey-get",
                "allow-install-linux-passkey-helper",
                "allow-get-status",
                "allow-sync-now",
                "allow-cli-status",
                "allow-set-cookie-consent",
                "allow-sync-cookies-now",
                "allow-launch-cookie-browser",
                "allow-set-t3-overlay",
                "allow-set-herdr-overlay",
                "allow-set-board-remote-actions",
                "allow-apply-app-theme",
                "allow-remove-app-theme",
                "allow-connect-local-hub",
                "allow-get-update-status",
                "allow-check-for-updates",
                "allow-install-app-update",
                "allow-restart-to-update",
            ]
        );
        for forbidden in [
            "allow-pair-machine",
            "allow-setup-local-hub",
            "allow-hub-setup-checks",
            "allow-open-hub-first-run",
            "allow-parse-pair-input",
            "allow-take-pending-pair",
            "allow-open-hub",
            "allow-open-hub-path",
        ] {
            assert!(!hub_perms.contains(&forbidden.to_owned()), "{forbidden}");
        }
        assert!(hub_perms.iter().all(|p| !p.starts_with("core:")));
        assert!(main_perms.iter().all(|p| !p.starts_with("allow-passkey-")));
        assert!(
            prompt_perms
                .iter()
                .all(|p| p.starts_with("allow-passkey-prompt-"))
        );

        let all_perms: Vec<&str> = main_perms
            .iter()
            .chain(&hub_perms)
            .chain(&prompt_perms)
            .map(String::as_str)
            .collect();
        let start =
            app_rs.find("tauri::generate_handler![").unwrap() + "tauri::generate_handler![".len();
        let end = app_rs[start..].find("])").unwrap() + start;
        let commands: Vec<&str> = app_rs[start..end]
            .split(',')
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .collect();
        assert_ne!(commands, Vec::<&str>::new());
        for cmd in &commands {
            assert!(
                build_rs.contains(&format!("\"{cmd}\"")),
                "command `{cmd}` missing from desktop/build.rs"
            );
            let perm = format!("allow-{}", cmd.replace('_', "-"));
            assert!(
                all_perms.contains(&perm.as_str()),
                "permission `{perm}` missing from desktop/capabilities/*.json"
            );
        }
    }

    #[test]
    fn token_redaction_and_broken_config_never_leak_secrets() {
        let home = tempfile::tempdir().unwrap();
        let f = Files::new(home.path());
        write(&f.config, CLIENT);
        let s = PairingSnapshot::read(&f);
        assert_eq!(s.token(), Some("SECRET-MACHINE-TOKEN-1234567890"));
        assert_eq!(s.client_id(), Some("c-1"));
        assert!(!format!("{s:?}").contains("SECRET-MACHINE-TOKEN"));
        let json = serde_json::to_string(&s.fallback_status(
            false,
            Vec::new(),
            Some("mxtp 0.1.0".into()),
            true,
            Services::default(),
            None,
        ))
        .unwrap();
        assert!(!json.contains("SECRET-MACHINE-TOKEN") && !json.to_lowercase().contains("token"));
        assert!(json.contains("\"machine_name\":\"work-laptop\""));
        assert!(json.contains("\"hub_url\":\"https://hub.example.ts.net:7443\""));
        assert!(json.contains("\"hub_host\":\"hub.example.ts.net\""));

        write(
            &f.config,
            "token = \"SECRET-MACHINE-TOKEN\"\nnot toml at all [",
        );
        let bad = PairingSnapshot::read(&f);
        let st = bad.fallback_status(false, Vec::new(), None, false, Services::default(), None);
        assert!(!st.machine.paired && st.machine.led == Led::Attention);
        let bad_json = serde_json::to_string(&st).unwrap();
        assert!(bad_json.contains("isn't valid") && !bad_json.contains("SECRET-MACHINE-TOKEN"));
    }

    #[test]
    fn from_machine_merges_desktop_fields_and_preserves_exact_json_keys() {
        let machine = MachineStatus {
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
            agents: vec![Agent {
                id: "claude-code".to_owned(),
                name: "Claude Code".to_owned(),
                marker: ".claude".to_owned(),
                host: false,
            }],
            mxtp_version: Some("mxtp 0.1.0".to_owned()),
            cookies: CookiesConsent {
                source: true,
                sink: false,
                cdp_port: 9333,
                browsers: vec!["chrome".to_owned()],
            },
            t3_overlay: Some(T3OverlayStatus {
                t3_detected: true,
                enabled: true,
                service: OverlayServiceStatus::Active,
                service_installed: true,
                listening: true,
                port: 47391,
                url: "http://127.0.0.1:47391".to_owned(),
                fingerprint: Some("abcd 1234".to_owned()),
                desktop_configured: true,
            }),
            app_themes: Some(AppThemesStatus::default()),
            ..MachineStatus::default()
        };
        let services = Services {
            timer: ServiceState::Missing,
            ..Services::default()
        };
        let helper = Some(LinuxPasskeyHelperStatus {
            installed: false,
            can_install: true,
        });

        let synced = Status::from_machine(machine.clone(), true, false, services, helper);
        assert_eq!(synced.machine.led, Led::Synced);
        assert_eq!(
            synced.machine.problems,
            vec![Problem {
                text: NO_TIMER.to_owned(),
                fault: false
            }]
        );
        let obj = serde_json::to_value(&synced).unwrap();
        let keys: std::collections::BTreeSet<&str> = obj
            .as_object()
            .unwrap()
            .keys()
            .map(String::as_str)
            .collect();
        let expected: std::collections::BTreeSet<&str> = [
            "paired",
            "led",
            "headline",
            "hub_url",
            "hub_host",
            "machine_name",
            "applied_update",
            "last_ok_at",
            "last_change_at",
            "problems",
            "agents",
            "mxtp_version",
            "mxtp_found",
            "services",
            "cookies",
            "board_remote_actions",
            "t3_overlay",
            "herdr_overlay",
            "app_themes",
            "linux_passkey_helper",
            "read_error",
        ]
        .into_iter()
        .collect();
        assert_eq!(keys, expected);

        let syncing = Status::from_machine(machine.clone(), true, true, Services::default(), None);
        assert_eq!(syncing.machine.led, Led::Syncing);
        assert_eq!(syncing.machine.headline, "Syncing · Update 14");
        assert_eq!(
            TraySummary::from_machine(&machine, true).headline,
            "Syncing · Update 14"
        );
    }

    #[cfg(unix)]
    #[test]
    fn query_mxtp_parses_stdout_ignoring_stderr_warnings() {
        use std::os::unix::fs::PermissionsExt;

        let dir = tempfile::tempdir().unwrap();
        let script = dir.path().join("fake-mxtp");
        let payload = serde_json::to_string(&MachineStatus {
            led: Led::NotPaired,
            headline: "Not paired".to_owned(),
            mxtp_version: Some("mxtp 0.1.0".to_owned()),
            ..MachineStatus::default()
        })
        .unwrap();
        std::fs::write(
            &script,
            format!("#!/bin/sh\necho 'warn' >&2\nprintf '%s\\n' '{payload}'\n"),
        )
        .unwrap();
        std::fs::set_permissions(&script, std::fs::Permissions::from_mode(0o755)).unwrap();

        let parsed = query_mxtp(&script).expect("parsed MachineStatus");
        assert!(!parsed.paired && parsed.led == Led::NotPaired);
        assert_eq!(parsed.mxtp_version.as_deref(), Some("mxtp 0.1.0"));
    }
}
