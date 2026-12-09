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

    /// Concise `<select>` label paired with the editable `Every N sessions` input on the hub.
    #[must_use]
    pub const fn choice_label(self) -> &'static str {
        match self {
            Self::Both => "Weekly or by session count",
            Self::Daily => "Daily",
            Self::Weekly => "Weekly",
            Self::Sessions => "By session count",
            Self::Manual => "Manual only",
        }
    }

    /// Standalone plain-English summary including the concrete `session_threshold` (for CLI/read-only output).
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
    #[serde(rename = "antigravity")]
    Antigravity,
    #[serde(rename = "gemini")]
    Gemini,
    #[serde(rename = "pi")]
    Pi,
}

impl DreamAgent {
    /// All supported headless dreaming agents in display order.
    pub const ALL: [Self; 6] = [
        Self::ClaudeCode,
        Self::Codex,
        Self::OpenCode,
        Self::Antigravity,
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
            Self::Antigravity => "antigravity",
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
            "antigravity" => Some(Self::Antigravity),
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
            Self::Antigravity => "Antigravity",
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
            Self::Antigravity => HarnessKind::Antigravity,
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

/// Truncates `s` to at most `max_bytes` on a valid UTF-8 char boundary.
fn truncate_utf8(s: &str, max_bytes: usize) -> &str {
    if s.len() <= max_bytes {
        return s;
    }
    let mut end = max_bytes;
    while end > 0 && !s.is_char_boundary(end) {
        end -= 1;
    }
    &s[..end]
}

/// Strips ANSI CSI (`ESC [ ...`) and OSC (`ESC ] ... BEL/ST`) escape sequences and
/// remaining non-tab control characters from a single line.
fn strip_ansi_and_controls(line: &str) -> String {
    let bytes = line.as_bytes();
    let mut out = String::with_capacity(line.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == 0x1b {
            if i + 1 >= bytes.len() {
                break;
            }
            match bytes[i + 1] {
                b'[' => {
                    // CSI: ESC [ <param 0x30..=0x3F>* <inter 0x20..=0x2F>* <final 0x40..=0x7E>
                    i += 2;
                    while i < bytes.len() && (0x20..=0x3F).contains(&bytes[i]) {
                        i += 1;
                    }
                    if i < bytes.len() && (0x40..=0x7E).contains(&bytes[i]) {
                        i += 1;
                    }
                }
                b']' => {
                    // OSC: ESC ] ... (BEL | ESC \)
                    i += 2;
                    while i < bytes.len() {
                        if bytes[i] == 0x07 {
                            i += 1;
                            break;
                        }
                        if bytes[i] == 0x1b && i + 1 < bytes.len() && bytes[i + 1] == b'\\' {
                            i += 2;
                            break;
                        }
                        i += 1;
                    }
                }
                _ => {
                    // Only consume a second byte when it is ASCII so `i` always lands on a
                    // UTF-8 char boundary (e.g. `"\x1b—"` or `"\x1bé"` must never slice mid-char).
                    i += if bytes[i + 1].is_ascii() { 2 } else { 1 };
                }
            }
            continue;
        }
        let Some(ch) = line[i..].chars().next() else {
            break;
        };
        if !ch.is_control() || ch == '\t' {
            out.push(ch);
        }
        i += ch.len_utf8();
    }
    out
}

/// Whether `line` opens a PEM, OpenSSH, or PGP private key block (`-----BEGIN … PRIVATE KEY…-----`).
fn is_private_key_begin(line: &str) -> bool {
    line.match_indices("-----BEGIN ").any(|(i, w)| {
        let rest = &line[i + w.len()..];
        let kind_len = rest
            .find(|c: char| !(c.is_ascii_uppercase() || c == ' '))
            .unwrap_or(rest.len());
        let kind = &rest[..kind_len];
        let after = &rest[kind_len..];
        (kind.ends_with("PRIVATE KEY") || kind.ends_with("PRIVATE KEY BLOCK"))
            && after.starts_with("-----")
    })
}

/// Whether `line` closes a PEM / OpenSSH / PGP armor block (`-----END …-----`).
fn is_armor_end(line: &str) -> bool {
    line.match_indices("-----END ").any(|(i, w)| {
        let rest = &line[i + w.len()..];
        let kind_len = rest
            .find(|c: char| !(c.is_ascii_uppercase() || c == ' '))
            .unwrap_or(rest.len());
        !rest[..kind_len].is_empty() && rest[kind_len..].starts_with("-----")
    })
}

/// Whether `line` looks like a PEM/PGP base64 key body line (no whitespace, `>= 16` base64 chars).
fn is_base64_body_line(line: &str) -> bool {
    let t = line.trim();
    t.len() >= 16
        && t.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'+' | b'/' | b'='))
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum KeyBlock {
    None,
    /// A matching `-----END …-----` footer exists later; redact every line (including mandatory
    /// blank lines in RFC 4880 PGP and RFC 1421 encrypted PEM) until that footer is consumed.
    UntilEnd,
    /// Truncated block with no `-----END …-----` footer; redact until a blank line that is not
    /// immediately followed by a base64-shaped key body line.
    Truncated,
}

/// Sanitizes a dream run summary before sending or persisting:
/// - Strips ANSI CSI/OSC escape sequences and control characters (preserving tabs/newlines).
/// - Redacts entire multi-line PEM, OpenSSH, encrypted PEM, and PGP private key blocks
///   (`-----BEGIN … PRIVATE KEY…-----` through `-----END …-----`, including mandatory header
///   blank lines; or until a non-body blank line when truncated).
/// - Masks inline secret-shaped tokens via [`crate::catalog::secret::mask_secrets`] and checks
///   residuals with 2-line lookahead via [`crate::catalog::secret::secret_line`].
/// - Truncates to at most `max_bytes` on a UTF-8 char boundary.
#[must_use]
pub fn sanitize_summary(raw: &str, max_bytes: usize) -> String {
    use crate::catalog::secret::{HIDDEN, mask_secrets, secret_line};

    let cleaned: Vec<String> = raw.lines().map(strip_ansi_and_controls).collect();
    let mut lines = Vec::with_capacity(cleaned.len());
    let mut key_block = KeyBlock::None;

    for i in 0..cleaned.len() {
        let clean = &cleaned[i];
        match key_block {
            KeyBlock::UntilEnd => {
                if is_armor_end(clean) {
                    key_block = KeyBlock::None;
                }
                continue;
            }
            KeyBlock::Truncated => {
                if clean.trim().is_empty() {
                    let body_follows = cleaned
                        .get(i + 1)
                        .is_some_and(|next| is_base64_body_line(next));
                    if !body_follows {
                        key_block = KeyBlock::None;
                        lines.push(String::new());
                    }
                } else if is_armor_end(clean) {
                    key_block = KeyBlock::None;
                }
                continue;
            }
            KeyBlock::None => {}
        }
        if is_private_key_begin(clean) {
            lines.push("[redacted secret]".to_owned());
            if !is_armor_end(clean) {
                key_block = if cleaned[i + 1..].iter().any(|l| is_armor_end(l)) {
                    KeyBlock::UntilEnd
                } else {
                    KeyBlock::Truncated
                };
            }
            continue;
        }

        let masked = mask_secrets(clean);
        let residual = masked.replace(HIDDEN, "");
        let flagged = match cleaned.get(i + 1) {
            Some(next) => secret_line(&format!("{residual}\n{next}")) == Some(1),
            None => secret_line(&residual).is_some(),
        };
        if flagged {
            lines.push("[redacted secret]".to_owned());
        } else {
            lines.push(masked);
        }
    }

    let joined = lines.join("\n");
    truncate_utf8(joined.trim(), max_bytes).to_owned()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn cadence_choice_labels_omit_numbers_while_summary_labels_include_threshold() {
        assert_eq!(
            DreamCadence::Both.choice_label(),
            "Weekly or by session count"
        );
        assert_eq!(DreamCadence::Daily.choice_label(), "Daily");
        assert_eq!(DreamCadence::Weekly.choice_label(), "Weekly");
        assert_eq!(DreamCadence::Sessions.choice_label(), "By session count");
        assert_eq!(DreamCadence::Manual.choice_label(), "Manual only");
        for cadence in DreamCadence::ALL {
            assert!(
                !cadence.choice_label().chars().any(|c| c.is_ascii_digit()),
                "select option label must not embed a stale number: {}",
                cadence.choice_label()
            );
        }

        assert_eq!(DreamCadence::Both.label(1), "Weekly or every session");
        assert_eq!(DreamCadence::Both.label(15), "Weekly or every 15 sessions");
        assert_eq!(DreamCadence::Sessions.label(1), "Every session");
        assert_eq!(DreamCadence::Sessions.label(13), "Every 13 sessions");
        assert_eq!(DreamCadence::Daily.label(15), "Daily");
        assert_eq!(DreamCadence::Weekly.label(15), "Weekly");
        assert_eq!(DreamCadence::Manual.label(15), "Manual only");
    }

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
        let cases = [
            (
                DreamAgent::ClaudeCode,
                "claude-code",
                "Claude Code",
                HarnessKind::ClaudeCode,
            ),
            (DreamAgent::Codex, "codex", "Codex", HarnessKind::Codex),
            (
                DreamAgent::OpenCode,
                "opencode",
                "OpenCode",
                HarnessKind::OpenCode,
            ),
            (
                DreamAgent::Antigravity,
                "antigravity",
                "Antigravity",
                HarnessKind::Antigravity,
            ),
            (
                DreamAgent::Gemini,
                "gemini",
                "Gemini CLI",
                HarnessKind::Gemini,
            ),
            (DreamAgent::Pi, "pi", "Pi", HarnessKind::Pi),
        ];
        assert_eq!(DreamAgent::ALL.len(), cases.len());
        for (agent, expected, display, kind) in cases {
            assert!(DreamAgent::ALL.contains(&agent));
            assert_eq!(agent.id(), expected);
            assert_eq!(agent.display_name(), display);
            assert_eq!(agent.harness_kind(), kind);
            assert_eq!(DreamAgent::parse(expected), Some(agent));
            let s = serde_json::to_string(&agent).unwrap();
            assert_eq!(s, format!("\"{expected}\""));
            let back: DreamAgent = serde_json::from_str(&s).unwrap();
            assert_eq!(back, agent);
        }
        assert_eq!(DreamAgent::parse("open-code"), None);
        assert_eq!(DreamAgent::parse("agy"), None);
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

    #[test]
    fn sanitize_summary_redacts_multiline_pem_and_strips_ansi() {
        let raw = "\x1b[32mBefore key\x1b[0m\n\
            \x1b]0;Window Title\x07\
            -----BEGIN OPENSSH PRIVATE KEY-----\n\
            b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW\n\
            QyNTUxOQAAACB/aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789+/==\n\
            -----END OPENSSH PRIVATE KEY-----\n\
            After key cleanly preserved.";
        let cleaned = sanitize_summary(raw, MAX_SUMMARY_BYTES);
        assert!(cleaned.contains("Before key"), "{cleaned}");
        assert!(
            cleaned.contains("After key cleanly preserved."),
            "{cleaned}"
        );
        assert!(cleaned.contains("[redacted secret]"), "{cleaned}");
        assert!(!cleaned.contains("[32m"), "ANSI CSI leaked: {cleaned}");
        assert!(
            !cleaned.contains("Window Title"),
            "ANSI OSC leaked: {cleaned}"
        );
        assert!(!cleaned.contains("BEGIN OPENSSH"), "{cleaned}");
        assert!(!cleaned.contains("b3BlbnNzaC1rZXktdjE"), "{cleaned}");
        assert!(!cleaned.contains("aBcDeFgHiJkLmNoPqRsTuVwXyZ"), "{cleaned}");
        assert!(!cleaned.contains("END OPENSSH"), "{cleaned}");

        // PEM block without an END footer still redacts until blank line.
        let truncated_pem =
            "Head\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA/abc+def==\n\nTail";
        let cleaned2 = sanitize_summary(truncated_pem, MAX_SUMMARY_BYTES);
        assert!(cleaned2.contains("Head"), "{cleaned2}");
        assert!(cleaned2.contains("Tail"), "{cleaned2}");
        assert!(!cleaned2.contains("MIIEowIBAAKCAQEA"), "{cleaned2}");

        // ESC followed by multi-byte UTF-8 characters must never panic or corrupt UTF-8.
        let esc_utf8 = "ok \x1b—emdash and \x1béaccent and trailing\x1b";
        let cleaned_utf8 = sanitize_summary(esc_utf8, MAX_SUMMARY_BYTES);
        assert_eq!(cleaned_utf8, "ok —emdash and éaccent and trailing");

        // RFC 4880 PGP private key block with headers and mandatory blank line before base64 body.
        let pgp = "Start\n\
            -----BEGIN PGP PRIVATE KEY BLOCK-----\n\
            Version: GnuPG v2\n\
            \n\
            lQOYBGX1234BCAD/aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789+/==\n\
            =aB3c\n\
            -----END PGP PRIVATE KEY BLOCK-----\n\
            Done";
        let cleaned_pgp = sanitize_summary(pgp, MAX_SUMMARY_BYTES);
        assert!(cleaned_pgp.contains("Start"), "{cleaned_pgp}");
        assert!(cleaned_pgp.contains("Done"), "{cleaned_pgp}");
        assert!(cleaned_pgp.contains("[redacted secret]"), "{cleaned_pgp}");
        assert!(!cleaned_pgp.contains("GnuPG"), "{cleaned_pgp}");
        assert!(!cleaned_pgp.contains("lQOYBGX1234BCAD"), "{cleaned_pgp}");
        assert!(!cleaned_pgp.contains("=aB3c"), "{cleaned_pgp}");

        // RFC 1421 encrypted RSA PEM with headers and mandatory blank line before base64 body.
        let enc_pem = "Before\n\
            -----BEGIN RSA PRIVATE KEY-----\n\
            Proc-Type: 4,ENCRYPTED\n\
            DEK-Info: AES-128-CBC,0123456789ABCDEF0123456789ABCDEF\n\
            \n\
            MIIEowIBAAKCAQEA/encrypted+body/line+1234567890==\n\
            -----END RSA PRIVATE KEY-----\n\
            After";
        let cleaned_enc = sanitize_summary(enc_pem, MAX_SUMMARY_BYTES);
        assert!(cleaned_enc.contains("Before"), "{cleaned_enc}");
        assert!(cleaned_enc.contains("After"), "{cleaned_enc}");
        assert!(cleaned_enc.contains("[redacted secret]"), "{cleaned_enc}");
        assert!(!cleaned_enc.contains("Proc-Type"), "{cleaned_enc}");
        assert!(!cleaned_enc.contains("DEK-Info"), "{cleaned_enc}");
        assert!(!cleaned_enc.contains("encrypted+body"), "{cleaned_enc}");

        // Truncated encrypted PEM (no END footer): still redacts past header blank line into base64 body,
        // then resumes after the post-body blank line.
        let trunc_enc = "Pre\n\
            -----BEGIN RSA PRIVATE KEY-----\n\
            Proc-Type: 4,ENCRYPTED\n\
            \n\
            MIIEowIBAAKCAQEA/truncated+body/line+1234567890==\n\
            \n\
            Post";
        let cleaned_trunc_enc = sanitize_summary(trunc_enc, MAX_SUMMARY_BYTES);
        assert!(cleaned_trunc_enc.contains("Pre"), "{cleaned_trunc_enc}");
        assert!(cleaned_trunc_enc.contains("Post"), "{cleaned_trunc_enc}");
        assert!(
            !cleaned_trunc_enc.contains("truncated+body"),
            "{cleaned_trunc_enc}"
        );
    }
}
