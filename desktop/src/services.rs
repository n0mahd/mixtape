//! Whether mxtp's background jobs and local Hub service are set up and running: the
//! every-minute pass, the wake listener that starts one as soon as the hub has a newer
//! update, and the local Hub service (`mixtape-hub.service` on Linux, `dev.mxtp.hub` on
//! macOS). systemd user units on Linux (`deploy/mxtp.timer`, `deploy/mxtp-wake.service`),
//! launchd agents on a Mac (`deploy/mxtp.plist`, `deploy/mxtp-wake.plist`,
//! `dev.mxtp.hub.plist`), with read-only fallback to legacy `mixtaped.*` / `dev.mixtapeai.*`
//! units before a machine re-runs `/install`. Only asked, never changed.

use std::path::{Path, PathBuf};

use serde::Serialize;

use crate::process;

/// Linux systemd user unit for the local Mixtape Hub.
pub const LINUX_HUB_UNIT: &str = "mixtape-hub.service";
/// macOS launchd agent label for the local Mixtape Hub.
pub const MACOS_HUB_LABEL: &str = "dev.mxtp.hub";
/// macOS launchd plist filename under `~/Library/LaunchAgents/`.
pub const MACOS_HUB_PLIST: &str = "dev.mxtp.hub.plist";

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum ServiceState {
    Active,
    /// Set up, but not running now.
    Inactive,
    Failed,
    /// Not set up for this login.
    Missing,
    /// This system has neither systemd nor launchd to ask.
    #[default]
    Unknown,
}

impl ServiceState {
    /// From `systemctl --user is-active`'s one word.
    #[must_use]
    pub fn from_systemctl(word: &str) -> Self {
        match word.trim() {
            "active" | "activating" | "reloading" | "refreshing" => Self::Active,
            "failed" => Self::Failed,
            "inactive" | "deactivating" => Self::Inactive,
            _ => Self::Unknown,
        }
    }

    /// From `launchctl print <domain>/<label>`'s output.
    #[must_use]
    pub fn from_launchctl_print(out: &str) -> Self {
        if out.contains("state = running") {
            Self::Active
        } else {
            Self::Inactive
        }
    }
}

/// The background jobs and optional local Hub service.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
pub struct Services {
    /// The pass every minute (`mxtp.timer` / `dev.mxtp.mxtp`).
    pub timer: ServiceState,
    /// Instant updates (`mxtp-wake.service` / `dev.mxtp.mxtp-wake`).
    pub wake: ServiceState,
    /// Local Mixtape Hub (`mixtape-hub.service` / `dev.mxtp.hub`).
    pub hub: ServiceState,
    /// "systemd" or "launchd", for the window's words.
    pub manager: &'static str,
}

/// Checks whether the local Mixtape Hub service (`mixtape-hub.service` on Linux,
/// `dev.mxtp.hub` on macOS) is installed and running.
#[must_use]
pub fn check_hub(home: &Path) -> ServiceState {
    if cfg!(target_os = "macos") {
        launchd(home, MACOS_HUB_PLIST, MACOS_HUB_LABEL)
    } else if cfg!(target_os = "linux") {
        let units = systemd_units_dir(home);
        systemd(&units, LINUX_HUB_UNIT)
    } else {
        ServiceState::Unknown
    }
}

/// Asks the service manager. A few milliseconds; called only while the window is open.
#[must_use]
pub fn check(home: &Path) -> Services {
    if cfg!(target_os = "macos") {
        Services {
            timer: launchd_or_legacy(
                home,
                "mxtp.plist",
                "dev.mxtp.mxtp",
                "mixtaped.plist",
                "dev.mixtapeai.mixtaped",
            ),
            wake: launchd_or_legacy(
                home,
                "mxtp-wake.plist",
                "dev.mxtp.mxtp-wake",
                "mixtaped-wake.plist",
                "dev.mixtapeai.mixtaped-wake",
            ),
            hub: launchd(home, MACOS_HUB_PLIST, MACOS_HUB_LABEL),
            manager: "launchd",
        }
    } else {
        let units = systemd_units_dir(home);
        Services {
            timer: systemd_or_legacy(&units, "mxtp.timer", "mixtaped.timer"),
            wake: systemd_or_legacy(&units, "mxtp-wake.service", "mixtaped-wake.service"),
            hub: systemd(&units, LINUX_HUB_UNIT),
            manager: "systemd",
        }
    }
}

fn systemd_units_dir(home: &Path) -> PathBuf {
    let config_root = if std::env::var_os("HOME").is_some_and(|h| Path::new(&h) == home) {
        std::env::var_os("XDG_CONFIG_HOME")
            .map(PathBuf::from)
            .filter(|p| p.is_absolute())
            .unwrap_or_else(|| home.join(".config"))
    } else {
        home.join(".config")
    };
    config_root.join("systemd/user")
}

fn systemd_or_legacy(units: &Path, current: &str, legacy: &str) -> ServiceState {
    match systemd(units, current) {
        ServiceState::Missing => systemd(units, legacy),
        state => state,
    }
}

fn launchd_or_legacy(
    home: &Path,
    plist: &str,
    label: &str,
    legacy_plist: &str,
    legacy_label: &str,
) -> ServiceState {
    match launchd(home, plist, label) {
        ServiceState::Missing => launchd(home, legacy_plist, legacy_label),
        state => state,
    }
}

fn systemd(units: &Path, unit: &str) -> ServiceState {
    if !units.join(unit).exists() {
        return ServiceState::Missing;
    }
    match process::output("systemctl", &["--user", "is-active", unit]) {
        Some(out) => ServiceState::from_systemctl(&out),
        None => ServiceState::Unknown,
    }
}

fn launchd(home: &Path, plist: &str, label: &str) -> ServiceState {
    if !home.join("Library/LaunchAgents").join(plist).exists() {
        return ServiceState::Missing;
    }
    let Some(uid) = process::output("id", &["-u"]) else {
        return ServiceState::Unknown;
    };
    let uid = uid.trim();
    for domain in ["gui", "user"] {
        let target = format!("{domain}/{uid}/{label}");
        if let Some(out) = process::output("launchctl", &["print", &target])
            && ServiceState::from_launchctl_print(&out) == ServiceState::Active
        {
            return ServiceState::Active;
        }
    }
    ServiceState::Inactive
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_systemctls_words() {
        assert_eq!(
            ServiceState::from_systemctl("active\n"),
            ServiceState::Active
        );
        assert_eq!(ServiceState::from_systemctl("failed"), ServiceState::Failed);
        assert_eq!(
            ServiceState::from_systemctl("inactive"),
            ServiceState::Inactive
        );
        assert_eq!(ServiceState::from_systemctl("weird"), ServiceState::Unknown);
    }

    #[test]
    fn reads_launchctl_print_output() {
        assert_eq!(
            ServiceState::from_launchctl_print("gui/501/dev.mxtp.hub = {\n\tstate = running\n}"),
            ServiceState::Active
        );
        assert_eq!(
            ServiceState::from_launchctl_print("gui/501/dev.mxtp.hub = {\n\tstate = waiting\n}"),
            ServiceState::Inactive
        );
        assert_eq!(
            ServiceState::from_launchctl_print(""),
            ServiceState::Inactive
        );
    }

    #[test]
    fn a_unit_that_isnt_installed_is_missing() {
        let dir = tempfile::tempdir().unwrap();
        assert_eq!(systemd(dir.path(), "mxtp.timer"), ServiceState::Missing);
        assert_eq!(systemd(dir.path(), LINUX_HUB_UNIT), ServiceState::Missing);
        assert_eq!(
            systemd_or_legacy(dir.path(), "mxtp.timer", "mixtaped.timer"),
            ServiceState::Missing
        );
        assert_eq!(
            launchd(dir.path(), MACOS_HUB_PLIST, MACOS_HUB_LABEL),
            ServiceState::Missing
        );
        assert_eq!(check_hub(dir.path()), ServiceState::Missing);
    }
}
