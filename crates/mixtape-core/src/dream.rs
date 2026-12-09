//! Memory dreaming policy (`mixtape/dream.toml`) and client run report wire types.
//!
//! Pure domain types and scheduling rules — no I/O, no arbitrary shell commands. Every
//! [`DreamAgent`] variant maps to a hardcoded allowlisted CLI in `mixtape-client`.

use std::fmt;

use serde::{Deserialize, Serialize};

use crate::kernel::HarnessKind;

/// Path of the dreaming policy file inside the Knowledge repository.
pub const DREAM_FILE: &str = "mixtape/dream.toml";

/// Default number of agent sessions between automatic dreaming passes.
pub const DEFAULT_SESSION_THRESHOLD: u32 = 15;

/// Default interval (in days) between Deep dreaming audits.
pub const DEFAULT_DEEP_INTERVAL_DAYS: u32 = 30;

/// Minimum allowed `session_threshold`.
pub const MIN_SESSION_THRESHOLD: u32 = 1;

/// Maximum allowed `session_threshold`.
pub const MAX_SESSION_THRESHOLD: u32 = 500;

/// Minimum allowed `deep_interval_days`.
pub const MIN_DEEP_INTERVAL_DAYS: u32 = 1;

/// Maximum allowed `deep_interval_days`.
pub const MAX_DEEP_INTERVAL_DAYS: u32 = 365;

/// Maximum UTF-8 byte length kept for a run report's summary.
pub const MAX_SUMMARY_BYTES: usize = 4096;

/// Maximum character count for a paired machine name.
pub const MAX_MACHINE_LEN: usize = 64;

const DAY_SECS: u64 = 86_400;
const WEEK_SECS: u64 = 7 * DAY_SECS;

const fn default_session_threshold() -> u32 {
    DEFAULT_SESSION_THRESHOLD
}

const fn default_deep_interval_days() -> u32 {
    DEFAULT_DEEP_INTERVAL_DAYS
}

/// How often scheduled background dreaming should run.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum DreamCadence {
    /// Weekly or every N sessions, whichever comes first.
    #[default]
    Both,
    /// Once a day (every 24 hours).
    Daily,
    /// Once a week (every 7 days).
    Weekly,
    /// Every N sessions.
    Sessions,
    /// Never automatically; manual runs only.
    Manual,
}

impl DreamCadence {
    /// All cadence choices in display order.
    pub const ALL: [Self; 5] = [
        Self::Both,
        Self::Daily,
        Self::Weekly,
        Self::Sessions,
        Self::Manual,
    ];

    /// Stable identifier used in TOML, forms, and API JSON.
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::Both => "both",
            Self::Daily => "daily",
            Self::Weekly => "weekly",
            Self::Sessions => "sessions",
            Self::Manual => "manual",
        }
    }

    /// Parses a cadence identifier (`"both"`, `"daily"`, `"weekly"`, `"sessions"`, `"manual"`).
    #[must_use]
    pub fn parse(s: &str) -> Option<Self> {
        match s.trim() {
            "both" => Some(Self::Both),
            "daily" => Some(Self::Daily),
            "weekly" => Some(Self::Weekly),
            "sessions" => Some(Self::Sessions),
            "manual" => Some(Self::Manual),
            _ => None,
        }
    }

    /// Whether this cadence evaluates `session_threshold`.
    #[must_use]
    pub const fn uses_sessions(self) -> bool {
        matches!(self, Self::Both | Self::Sessions)
    }

    /// Plain-English label for the hub UI.
    #[must_use]
    pub fn label(self, session_threshold: u32) -> String {
        match self {
            Self::Both => {
                if session_threshold == 1 {
                    "Weekly or every session".to_owned()
                } else {
                    format!("Weekly or every {session_threshold} sessions")
                }
            }
            Self::Daily => "Daily".to_owned(),
            Self::Weekly => "Weekly".to_owned(),
            Self::Sessions => {
                if session_threshold == 1 {
                    "Every session".to_owned()
                } else {
                    format!("Every {session_threshold} sessions")
                }
            }
            Self::Manual => "Manual only".to_owned(),
        }
    }
}

impl fmt::Display for DreamCadence {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.id())
    }
}

/// Allowlisted headless CLI harness that may run a dreaming pass on the chosen machine.
///
/// Never carries arbitrary shell commands: each variant maps to a fixed CLI invocation in
/// `mixtape-client`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
pub enum DreamAgent {
    #[serde(rename = "claude-code")]
    ClaudeCode,
    #[serde(rename = "codex")]
    Codex,
    #[serde(rename = "opencode")]
    OpenCode,
    #[serde(rename = "gemini")]
    Gemini,
    #[serde(rename = "pi")]
    Pi,
}

impl DreamAgent {
    /// All supported headless dreaming agents in display order.
    pub const ALL: [Self; 5] = [
        Self::ClaudeCode,
        Self::Codex,
        Self::OpenCode,
        Self::Gemini,
        Self::Pi,
    ];

    /// Stable identifier used in TOML, forms, and API JSON.
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::ClaudeCode => "claude-code",
            Self::Codex => "codex",
            Self::OpenCode => "opencode",
            Self::Gemini => "gemini",
            Self::Pi => "pi",
        }
    }

    /// Parses an agent identifier.
    #[must_use]
    pub fn parse(s: &str) -> Option<Self> {
        match s.trim() {
            "claude-code" => Some(Self::ClaudeCode),
            "codex" => Some(Self::Codex),
            "opencode" => Some(Self::OpenCode),
            "gemini" => Some(Self::Gemini),
            "pi" => Some(Self::Pi),
            _ => None,
        }
    }

    /// Human-readable agent name for UI labels.
    #[must_use]
    pub const fn display_name(self) -> &'static str {
        match self {
            Self::ClaudeCode => "Claude Code",
            Self::Codex => "Codex",
            Self::OpenCode => "OpenCode",
            Self::Gemini => "Gemini CLI",
            Self::Pi => "Pi",
        }
    }

    /// Corresponding [`HarnessKind`] used in machine reports.
    #[must_use]
    pub const fn harness_kind(self) -> HarnessKind {
        match self {
            Self::ClaudeCode => HarnessKind::ClaudeCode,
            Self::Codex => HarnessKind::Codex,
            Self::OpenCode => HarnessKind::OpenCode,
            Self::Gemini => HarnessKind::Gemini,
            Self::Pi => HarnessKind::Pi,
        }
    }
}

impl fmt::Display for DreamAgent {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.id())
    }
}

/// Depth of a dreaming pass.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum DreamMode {
    Light,
    Deep,
}

impl DreamMode {
    /// Stable identifier (`"light"` or `"deep"`).
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::Light => "light",
            Self::Deep => "deep",
        }
    }

    /// Display label (`"Light"` or `"Deep"`).
    #[must_use]
    pub const fn display_name(self) -> &'static str {
        match self {
            Self::Light => "Light",
            Self::Deep => "Deep",
        }
    }
}

impl fmt::Display for DreamMode {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.id())
    }
}

/// Stored policy in `mixtape/dream.toml`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DreamConfig {
    /// Master switch (default `false`).
    #[serde(default)]
    pub enabled: bool,
    /// Automatic run cadence (default [`DreamCadence::Both`]).
    #[serde(default)]
    pub cadence: DreamCadence,
    /// Session count threshold for [`DreamCadence::Both`] / [`DreamCadence::Sessions`] (`1..=500`).
    #[serde(default = "default_session_threshold")]
    pub session_threshold: u32,
    /// Interval in days between Deep audits (`1..=365`).
    #[serde(default = "default_deep_interval_days")]
    pub deep_interval_days: u32,
    /// Paired machine name assigned to run scheduled background dreams; `None` means manual/unassigned.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub machine: Option<String>,
    /// Allowlisted headless CLI harness to run on the chosen machine.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent: Option<DreamAgent>,
}

impl Default for DreamConfig {
    fn default() -> Self {
        Self {
            enabled: false,
            cadence: DreamCadence::Both,
            session_threshold: DEFAULT_SESSION_THRESHOLD,
            deep_interval_days: DEFAULT_DEEP_INTERVAL_DAYS,
            machine: None,
            agent: None,
        }
    }
}

/// Validates a paired machine name (non-empty, trimmed, bounded, no control chars).
fn validate_machine_name(machine: &str) -> Result<(), String> {
    if machine.is_empty() || machine != machine.trim() {
        return Err("Machine name can't be empty or have leading/trailing spaces.".to_owned());
    }
    if machine.chars().count() > MAX_MACHINE_LEN {
        return Err(format!(
            "Machine name must be at most {MAX_MACHINE_LEN} characters."
        ));
    }
    if machine.chars().any(char::is_control) {
        return Err("Machine name can't contain control characters.".to_owned());
    }
    Ok(())
}

impl DreamConfig {
    /// Checks all bounds and field invariants.
    ///
    /// # Errors
    /// Returns a plain-English error when any field is out of range or malformed.
    pub fn validate(&self) -> Result<(), String> {
        if !(MIN_SESSION_THRESHOLD..=MAX_SESSION_THRESHOLD).contains(&self.session_threshold) {
            return Err(format!(
                "Session threshold must be between {MIN_SESSION_THRESHOLD} and {MAX_SESSION_THRESHOLD}."
            ));
        }
        if !(MIN_DEEP_INTERVAL_DAYS..=MAX_DEEP_INTERVAL_DAYS).contains(&self.deep_interval_days) {
            return Err(format!(
                "Deep audit interval must be between {MIN_DEEP_INTERVAL_DAYS} and {MAX_DEEP_INTERVAL_DAYS} days."
            ));
        }
        if let Some(machine) = &self.machine {
            validate_machine_name(machine)?;
        }
        Ok(())
    }

    /// Whether a scheduled background dreaming pass is currently due.
    ///
    /// - Disabled or [`DreamCadence::Manual`] -> always `false`.
    /// - [`DreamCadence::Daily`] -> due if never dreamed or `>= 24h` since `last_dream_at`.
    /// - [`DreamCadence::Weekly`] -> due if never dreamed or `>= 7d` since `last_dream_at`.
    /// - [`DreamCadence::Sessions`] -> due if `sessions_since_last >= session_threshold`.
    /// - [`DreamCadence::Both`] -> due if Weekly OR Sessions condition holds.
    #[must_use]
    pub fn is_due(&self, now: u64, last_dream_at: Option<u64>, sessions_since_last: u32) -> bool {
        if !self.enabled {
            return false;
        }
        let sessions_due =
            self.session_threshold > 0 && sessions_since_last >= self.session_threshold;
        match self.cadence {
            DreamCadence::Manual => false,
            DreamCadence::Daily => {
                last_dream_at.is_none_or(|last| now.saturating_sub(last) >= DAY_SECS)
            }
            DreamCadence::Weekly => {
                last_dream_at.is_none_or(|last| now.saturating_sub(last) >= WEEK_SECS)
            }
            DreamCadence::Sessions => sessions_due,
            DreamCadence::Both => {
                let time_due =
                    last_dream_at.is_none_or(|last| now.saturating_sub(last) >= WEEK_SECS);
                time_due || sessions_due
            }
        }
    }

    /// Recommended mode for the next pass: [`DreamMode::Deep`] if no Deep pass has
    /// succeeded yet or at least `deep_interval_days` have elapsed since `last_deep_at`,
    /// otherwise [`DreamMode::Light`].
    #[must_use]
    pub fn recommended_mode(&self, now: u64, last_deep_at: Option<u64>) -> DreamMode {
        let interval = u64::from(self.deep_interval_days.max(MIN_DEEP_INTERVAL_DAYS)) * DAY_SECS;
        match last_deep_at {
            None => DreamMode::Deep,
            Some(last) if now.saturating_sub(last) >= interval => DreamMode::Deep,
            Some(_) => DreamMode::Light,
        }
    }
}

/// Wire report sent by a paired client to `POST /api/dream/report` after a dreaming pass.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DreamRunReport {
    /// Unix timestamp (seconds) when the run finished.
    pub at: u64,
    /// Paired machine name that ran the pass.
    pub machine: String,
    /// Allowlisted agent CLI that executed the pass.
    pub agent: DreamAgent,
    /// Light or Deep consolidation mode.
    pub mode: DreamMode,
    /// Whether the pass succeeded.
    pub ok: bool,
    /// Bounded terse summary (`<= 4096` bytes; secret-masked by the hub before saving).
    pub summary: String,
    /// Number of agent sessions scanned during the pass.
    pub sessions_scanned: u32,
    /// Optional memory note count before the pass.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub notes_before: Option<u32>,
    /// Optional memory note count after the pass.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub notes_after: Option<u32>,
}

impl DreamRunReport {
    /// Validates report bounds before persisting.
    ///
    /// # Errors
    /// Returns a plain-English error when `machine` is invalid or `summary` exceeds
    /// [`MAX_SUMMARY_BYTES`].
    pub fn validate(&self) -> Result<(), String> {
        validate_machine_name(&self.machine)?;
        if self.summary.len() > MAX_SUMMARY_BYTES {
            return Err(format!(
                "Summary must be at most {MAX_SUMMARY_BYTES} bytes."
            ));
        }
        Ok(())
    }
}

/// Fleet-wide dreaming status returned by `GET /api/dream/status`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DreamStatus {
    pub enabled: bool,
    pub cadence: DreamCadence,
    pub session_threshold: u32,
    pub deep_interval_days: u32,
    pub machine: Option<String>,
    pub agent: Option<DreamAgent>,
    pub last_run: Option<DreamRunReport>,
    pub last_deep_at: Option<u64>,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn defaults_are_safe_and_valid() {
        let cfg = DreamConfig::default();
        assert!(!cfg.enabled);
        assert_eq!(cfg.cadence, DreamCadence::Both);
        assert_eq!(cfg.session_threshold, DEFAULT_SESSION_THRESHOLD);
        assert_eq!(cfg.deep_interval_days, DEFAULT_DEEP_INTERVAL_DAYS);
        assert_eq!(cfg.machine, None);
        assert_eq!(cfg.agent, None);
        assert!(cfg.validate().is_ok());
    }

    #[test]
    fn serde_round_trip_and_strict_unknown_fields() {
        let cfg = DreamConfig {
            enabled: true,
            cadence: DreamCadence::Weekly,
            session_threshold: 25,
            deep_interval_days: 45,
            machine: Some("laptop".to_owned()),
            agent: Some(DreamAgent::OpenCode),
        };
        let json = serde_json::to_string(&cfg).unwrap();
        assert!(json.contains("\"opencode\""), "exact wire name: {json}");
        let parsed: DreamConfig = serde_json::from_str(&json).unwrap();
        assert_eq!(parsed, cfg);

        // Unknown fields (e.g. arbitrary shell command) must be rejected.
        let bad = r#"{"enabled":true,"command":"rm -rf /"}"#;
        assert!(serde_json::from_str::<DreamConfig>(bad).is_err());

        // Unknown agent name must be rejected.
        let bad_agent = r#"{"enabled":true,"agent":"bash"}"#;
        assert!(serde_json::from_str::<DreamConfig>(bad_agent).is_err());

        // Unknown fields on DreamRunReport must be rejected.
        let bad_report = r#"{"at":1,"machine":"m","agent":"pi","mode":"light","ok":true,"summary":"","sessions_scanned":0,"extra":1}"#;
        assert!(serde_json::from_str::<DreamRunReport>(bad_report).is_err());
    }

    #[test]
    fn agent_wire_names_match_spec() {
        for (agent, expected) in [
            (DreamAgent::ClaudeCode, "claude-code"),
            (DreamAgent::Codex, "codex"),
            (DreamAgent::OpenCode, "opencode"),
            (DreamAgent::Gemini, "gemini"),
            (DreamAgent::Pi, "pi"),
        ] {
            assert_eq!(agent.id(), expected);
            assert_eq!(DreamAgent::parse(expected), Some(agent));
            let s = serde_json::to_string(&agent).unwrap();
            assert_eq!(s, format!("\"{expected}\""));
            let back: DreamAgent = serde_json::from_str(&s).unwrap();
            assert_eq!(back, agent);
        }
        assert_eq!(DreamAgent::parse("open-code"), None);
        assert_eq!(DreamAgent::parse("bash"), None);
    }

    #[test]
    fn validation_enforces_bounds() {
        let mut cfg = DreamConfig {
            session_threshold: 0,
            ..Default::default()
        };
        assert!(cfg.validate().is_err());
        cfg.session_threshold = 501;
        assert!(cfg.validate().is_err());
        cfg.session_threshold = 1;
        assert!(cfg.validate().is_ok());
        cfg.session_threshold = 500;
        assert!(cfg.validate().is_ok());

        cfg.deep_interval_days = 0;
        assert!(cfg.validate().is_err());
        cfg.deep_interval_days = 366;
        assert!(cfg.validate().is_err());
        cfg.deep_interval_days = 1;
        assert!(cfg.validate().is_ok());
        cfg.deep_interval_days = 365;
        assert!(cfg.validate().is_ok());

        cfg.machine = Some(String::new());
        assert!(cfg.validate().is_err());
        cfg.machine = Some(" laptop ".to_owned());
        assert!(cfg.validate().is_err());
        cfg.machine = Some("bad\nname".to_owned());
        assert!(cfg.validate().is_err());
        cfg.machine = Some("a".repeat(65));
        assert!(cfg.validate().is_err());
        cfg.machine = Some("workstation-1".to_owned());
        assert!(cfg.validate().is_ok());
    }

    #[test]
    fn is_due_handles_all_cadences() {
        let now = 1_700_000_000;

        // Disabled is never due.
        let disabled = DreamConfig {
            enabled: false,
            cadence: DreamCadence::Daily,
            ..Default::default()
        };
        assert!(!disabled.is_due(now, None, 100));

        // Manual is never auto-due.
        let manual = DreamConfig {
            enabled: true,
            cadence: DreamCadence::Manual,
            ..Default::default()
        };
        assert!(!manual.is_due(now, None, 100));

        // Daily.
        let daily = DreamConfig {
            enabled: true,
            cadence: DreamCadence::Daily,
            ..Default::default()
        };
        assert!(daily.is_due(now, None, 0));
        assert!(!daily.is_due(now, Some(now - DAY_SECS + 1), 100));
        assert!(daily.is_due(now, Some(now - DAY_SECS), 0));
        // Future clock skew does not panic or trigger spuriously.
        assert!(!daily.is_due(now, Some(now + 600), 100));

        // Weekly.
        let weekly = DreamConfig {
            enabled: true,
            cadence: DreamCadence::Weekly,
            ..Default::default()
        };
        assert!(weekly.is_due(now, None, 0));
        assert!(!weekly.is_due(now, Some(now - WEEK_SECS + 1), 100));
        assert!(weekly.is_due(now, Some(now - WEEK_SECS), 0));

        // Sessions.
        let sessions = DreamConfig {
            enabled: true,
            cadence: DreamCadence::Sessions,
            session_threshold: 10,
            ..Default::default()
        };
        assert!(!sessions.is_due(now, None, 9));
        assert!(sessions.is_due(now, None, 10));
        assert!(sessions.is_due(now, Some(now - 60), 15));

        // Both: weekly OR N sessions.
        let both = DreamConfig {
            enabled: true,
            cadence: DreamCadence::Both,
            session_threshold: 15,
            ..Default::default()
        };
        assert!(both.is_due(now, None, 0));
        assert!(!both.is_due(now, Some(now - DAY_SECS), 14));
        assert!(both.is_due(now, Some(now - DAY_SECS), 15));
        assert!(both.is_due(now, Some(now - WEEK_SECS), 0));
    }

    #[test]
    fn recommended_mode_switches_at_deep_interval() {
        let now = 1_700_000_000;
        let cfg = DreamConfig {
            enabled: true,
            deep_interval_days: 30,
            ..Default::default()
        };
        assert_eq!(cfg.recommended_mode(now, None), DreamMode::Deep);
        assert_eq!(
            cfg.recommended_mode(now, Some(now - 30 * DAY_SECS + 1)),
            DreamMode::Light
        );
        assert_eq!(
            cfg.recommended_mode(now, Some(now - 30 * DAY_SECS)),
            DreamMode::Deep
        );
        // Clock skew in the future stays Light.
        assert_eq!(
            cfg.recommended_mode(now, Some(now + 3600)),
            DreamMode::Light
        );
    }

    #[test]
    fn report_validation_checks_bounds() {
        let mut r = DreamRunReport {
            at: 1_700_000_000,
            machine: "laptop".to_owned(),
            agent: DreamAgent::ClaudeCode,
            mode: DreamMode::Light,
            ok: true,
            summary: "Merged 2 notes.".to_owned(),
            sessions_scanned: 12,
            notes_before: Some(20),
            notes_after: Some(18),
        };
        assert!(r.validate().is_ok());
        r.summary = "x".repeat(MAX_SUMMARY_BYTES + 1);
        assert!(r.validate().is_err());
        r.summary = "ok".to_owned();
        r.machine = String::new();
        assert!(r.validate().is_err());
    }
}
