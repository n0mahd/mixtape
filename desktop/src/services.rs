//! Whether mxtp's background jobs are set up and running: the every-minute pass and
//! the wake listener that starts one as soon as the hub has a newer update. systemd user
//! units on Linux (`deploy/mxtp.timer`, `deploy/mxtp-wake.service`), launchd agents
//! on a Mac (`deploy/mxtp.plist`, `deploy/mxtp-wake.plist`), with read-only fallback to
//! legacy `mixtaped.*` / `dev.mixtapeai.*` units before a machine re-runs `/install`. Only
//! asked, never changed.

use std::path::Path;

use serde::Serialize;

use crate::process;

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
}

/// The two background jobs.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
pub struct Services {
    /// The pass every minute (`mxtp.timer` / `dev.mxtp.mxtp`).
    pub timer: ServiceState,
    /// Instant updates (`mxtp-wake.service` / `dev.mxtp.mxtp-wake`).
    pub wake: ServiceState,
    /// "systemd" or "launchd", for the window's words.
    pub manager: &'static str,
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
            manager: "launchd",
        }
    } else {
        let units = std::env::var_os("XDG_CONFIG_HOME")
            .map(std::path::PathBuf::from)
            .filter(|p| p.is_absolute())
            .unwrap_or_else(|| home.join(".config"))
            .join("systemd/user");
        Services {
            timer: systemd_or_legacy(&units, "mxtp.timer", "mixtaped.timer"),
            wake: systemd_or_legacy(&units, "mxtp-wake.service", "mixtaped-wake.service"),
            manager: "systemd",
        }
    }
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
    let target = format!("gui/{}/{label}", uid.trim());
    match process::output("launchctl", &["print", &target]) {
        Some(out) if out.contains("state = running") => ServiceState::Active,
        Some(_) | None => ServiceState::Inactive,
    }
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
    fn a_unit_that_isnt_installed_is_missing() {
        let dir = tempfile::tempdir().unwrap();
        assert_eq!(systemd(dir.path(), "mxtp.timer"), ServiceState::Missing);
        assert_eq!(
            systemd_or_legacy(dir.path(), "mxtp.timer", "mixtaped.timer"),
            ServiceState::Missing
        );
    }
}
