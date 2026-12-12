//! Hub side of Dreaming: reads/writes `mixtape/dream.toml` in Knowledge, stores bounded
//! recent run reports in `<state_dir>/dream-runs.json` (mode `0600`, secret-masked), and
//! serves `/settings/dream`, `/memory/dream`, `/api/dream/report`, and `/api/dream/status`.

use std::path::{Path, PathBuf};

use axum::Json;
use axum::body::Bytes;
use axum::extract::{Form, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::dream::{
    DREAM_FILE, DreamAgent, DreamCadence, DreamConfig, DreamMode, DreamRunReport, DreamScopeMode,
    DreamScopes, DreamStatus, MAX_SUMMARY_BYTES,
};
use serde::Deserialize;

use crate::change::{self, Actor, ChangeError, Outcome, Owner, RepoChange, csrf_field};
use crate::edit::{forbidden, wants_json, writer};
use crate::json_store::{JsonFile, JsonStore};
use crate::{AppError, AppState};

/// Sensitive-action confirmation id for enabling or changing Dreaming policy.
pub(crate) const CONFIRM_DREAM: &str = "dream_config";

/// Maximum recent dream run reports kept in `<state_dir>/dream-runs.json`.
pub(crate) const MAX_RUNS: usize = 10;

/// Maximum future clock skew (seconds) tolerated on a client-reported dream timestamp.
const MAX_FUTURE_SKEW_SECS: u64 = 300;

/// File name under `<state_dir>` holding recent dream run reports.
const RUNS_FILE: &str = "dream-runs.json";

/// Bounded persistent store for recent dream runs (`<state_dir>/dream-runs.json`, mode `0600`).
#[derive(Debug)]
pub struct DreamRuns {
    store: JsonStore<Vec<DreamRunReport>>,
}

impl DreamRuns {
    /// Opens the store from `state_dir`, defaulting to an empty list when absent or unreadable.
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let file = JsonFile::new(state_dir.join(RUNS_FILE));
        let mut runs: Vec<DreamRunReport> = file.load_or_default();
        runs.truncate(MAX_RUNS);
        Self {
            store: JsonStore::with_value(file, runs),
        }
    }

    /// Validates, bounds timestamp, secret-masks, and records a run report, keeping at
    /// most [`MAX_RUNS`] newest entries and writing atomically with mode `0600` before
    /// updating in-memory state.
    ///
    /// # Errors
    /// Returns an error if validation fails, `report.at` is zero or too far in the future,
    /// or the state file cannot be written.
    pub fn record(&self, report: DreamRunReport) -> Result<(), String> {
        self.record_at(report, crate::clients::now())
    }

    pub(crate) fn record_at(&self, mut report: DreamRunReport, now: u64) -> Result<(), String> {
        report.validate()?;
        if report.at == 0 {
            return Err("Run timestamp is required.".to_owned());
        }
        if report.at > now.saturating_add(MAX_FUTURE_SKEW_SECS) {
            return Err("Run timestamp is too far in the future.".to_owned());
        }
        report.summary = sanitize_summary(&report.summary);
        self.store.update(|candidate| {
            candidate.insert(0, report);
            candidate.sort_by_key(|a| std::cmp::Reverse(a.at));
            candidate.truncate(MAX_RUNS);
            Ok(((), true))
        })
    }

    /// All stored recent runs, newest first.
    #[must_use]
    pub fn list(&self) -> Vec<DreamRunReport> {
        self.store.get()
    }

    /// Most recent recorded run, if any.
    #[must_use]
    pub fn last_run(&self) -> Option<DreamRunReport> {
        self.store.lock().first().cloned()
    }

    /// Timestamp of the most recent successful Deep run, if any.
    #[must_use]
    pub fn last_deep_at(&self) -> Option<u64> {
        self.store
            .lock()
            .iter()
            .find(|r| r.ok && r.mode == DreamMode::Deep)
            .map(|r| r.at)
    }
}

/// Masks secret-shaped tokens, redacts multi-line private key blocks, strips ANSI/control
/// sequences, and bounds length before saving.
#[must_use]
pub(crate) fn sanitize_summary(raw: &str) -> String {
    mixtape_core::dream::sanitize_summary(raw, MAX_SUMMARY_BYTES)
}

/// Reads `mixtape/dream.toml` from Knowledge, defaulting to [`DreamConfig::default`] when
/// absent, unreadable, or invalid.
#[must_use]
pub(crate) fn read_config(knowledge: &Path) -> DreamConfig {
    std::fs::read_to_string(knowledge.join(DREAM_FILE))
        .ok()
        .and_then(|text| toml::from_str::<DreamConfig>(&text).ok())
        .filter(|cfg| cfg.validate().is_ok())
        .unwrap_or_default()
}

/// Commits `mixtape/dream.toml` to Knowledge through Mixtape's single commit pipeline.
pub(crate) async fn save_config(
    s: &AppState,
    actor: Actor<'_>,
    cfg: DreamConfig,
    previous_enabled: bool,
) -> Result<Outcome, ChangeError> {
    cfg.validate().map_err(ChangeError::Refused)?;
    let root = s.sources.knowledge.clone();
    let message = match (previous_enabled, cfg.enabled) {
        (_, false) => "Turn Dreaming off",
        (false, true) => "Turn Dreaming on",
        (true, true) => "Update Dreaming policy",
    };
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(DREAM_FILE)],
        message: message.to_owned(),
    }];
    let apply: change::Apply = Box::new(move || {
        let dir = root.join("mixtape");
        match std::fs::symlink_metadata(&dir) {
            Ok(m) if !m.is_dir() => return Err("mixtape/ isn't a folder.".to_owned()),
            Ok(_) => {}
            Err(_) => std::fs::create_dir_all(&dir).map_err(|e| e.to_string())?,
        }
        let text = toml::to_string(&cfg).map_err(|e| e.to_string())?;
        mixtape_fs::atomic::write_atomic(&root.join(DREAM_FILE), text.as_bytes(), Some(0o644))
            .map_err(|e| e.to_string())
    });
    change::commit_as(s, actor, repos, apply).await
}

#[derive(Deserialize)]
pub(crate) struct DreamForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    grant: String,
    #[serde(default)]
    enabled: String,
    /// Set to `"1"` by the settings form so clearing `machine` / `agent` resets them to `None`.
    #[serde(default)]
    update: String,
    #[serde(default)]
    cadence: String,
    #[serde(default)]
    session_threshold: String,
    #[serde(default)]
    deep_interval_days: String,
    #[serde(default)]
    machine: String,
    #[serde(default)]
    agent: String,
    #[serde(default)]
    scope_memory: String,
    #[serde(default)]
    scope_instructions: String,
    #[serde(default)]
    scope_skills: String,
}

csrf_field!(DreamForm);

/// Pure patch structure shared by `/api/admin/dream` (CLI) without axum types.
#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct DreamScopesPatch {
    #[serde(default)]
    pub memory: Option<String>,
    #[serde(default)]
    pub instructions: Option<String>,
    #[serde(default)]
    pub skills: Option<String>,
}

/// Three-state patch field distinguishing omitted (`Keep`), explicit `null` (`Clear`),
/// and a string value (`Set`).
#[derive(Debug, Default)]
pub(crate) enum PatchString {
    #[default]
    Keep,
    Clear,
    Set(String),
}

fn deserialize_patch_string<'de, D>(deserializer: D) -> Result<PatchString, D::Error>
where
    D: serde::Deserializer<'de>,
{
    Ok(match Option::<String>::deserialize(deserializer)? {
        Some(v) => PatchString::Set(v),
        None => PatchString::Clear,
    })
}

/// Pure patch payload for `PATCH /api/admin/dream`.
#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct DreamAdminPatch {
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub cadence: Option<String>,
    #[serde(default)]
    pub session_threshold: Option<u32>,
    #[serde(default)]
    pub deep_interval_days: Option<u32>,
    #[serde(default, deserialize_with = "deserialize_patch_string")]
    pub machine: PatchString,
    #[serde(default, deserialize_with = "deserialize_patch_string")]
    pub agent: PatchString,
    #[serde(default)]
    pub scopes: Option<DreamScopesPatch>,
    #[serde(default)]
    pub memory: Option<String>,
    #[serde(default)]
    pub instructions: Option<String>,
    #[serde(default)]
    pub skills: Option<String>,
}

fn parse_scope_field(
    raw: &str,
    current: DreamScopeMode,
    label: &str,
) -> Result<DreamScopeMode, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Ok(current);
    }
    DreamScopeMode::parse(trimmed)
        .ok_or_else(|| format!("{label} mode must be Off, Suggest, or On."))
}

/// Applies an admin JSON patch onto `current`, validating paired machines, agents, and scopes.
/// Pure business logic (no axum or `AppState` types).
pub(crate) fn apply_admin_patch(
    current: &DreamConfig,
    patch: &DreamAdminPatch,
    paired: &[crate::clients::Client],
) -> Result<DreamConfig, String> {
    let enabled = patch.enabled.unwrap_or(current.enabled);
    let cadence = match patch.cadence.as_deref() {
        Some(raw) => DreamCadence::parse(raw).ok_or_else(|| {
            "Pick a valid Dreaming schedule (both, daily, weekly, sessions, manual).".to_owned()
        })?,
        None => current.cadence,
    };
    let session_threshold = patch.session_threshold.unwrap_or(current.session_threshold);
    let deep_interval_days = patch
        .deep_interval_days
        .unwrap_or(current.deep_interval_days);

    let find_paired = |name: &str| {
        paired
            .iter()
            .find(|c| c.machine.eq_ignore_ascii_case(name))
            .map(|c| c.machine.clone())
    };
    let machine = match &patch.machine {
        PatchString::Keep => current.machine.clone(),
        PatchString::Clear => None,
        PatchString::Set(raw) => {
            let trimmed = raw.trim();
            if trimmed.is_empty() || trimmed == "__none__" || trimmed.eq_ignore_ascii_case("none") {
                None
            } else {
                Some(
                    find_paired(trimmed)
                        .ok_or_else(|| "Pick a paired machine for Dreaming.".to_owned())?,
                )
            }
        }
    };
    let agent = match &patch.agent {
        PatchString::Keep => current.agent,
        PatchString::Clear => None,
        PatchString::Set(raw) => {
            let trimmed = raw.trim();
            if trimmed.is_empty() || trimmed == "__none__" || trimmed.eq_ignore_ascii_case("none") {
                None
            } else {
                Some(
                    DreamAgent::parse(trimmed)
                        .ok_or_else(|| "Pick a supported Dreaming agent.".to_owned())?,
                )
            }
        }
    };

    let mem_raw = patch
        .memory
        .as_deref()
        .or_else(|| patch.scopes.as_ref().and_then(|s| s.memory.as_deref()));
    let inst_raw = patch.instructions.as_deref().or_else(|| {
        patch
            .scopes
            .as_ref()
            .and_then(|s| s.instructions.as_deref())
    });
    let skills_raw = patch
        .skills
        .as_deref()
        .or_else(|| patch.scopes.as_ref().and_then(|s| s.skills.as_deref()));

    let scopes = DreamScopes {
        memory: match mem_raw {
            Some(v) => parse_scope_field(v, current.scopes.memory, "Memory")?,
            None => current.scopes.memory,
        },
        instructions: match inst_raw {
            Some(v) => parse_scope_field(v, current.scopes.instructions, "Instructions")?,
            None => current.scopes.instructions,
        },
        skills: match skills_raw {
            Some(v) => parse_scope_field(v, current.scopes.skills, "Skills")?,
            None => current.scopes.skills,
        },
    };

    let next = DreamConfig {
        enabled,
        cadence,
        session_threshold,
        deep_interval_days,
        machine,
        agent,
        scopes,
    };
    next.validate()?;
    Ok(next)
}

fn parse_bool_field(raw: &str) -> Option<bool> {
    match raw.trim() {
        "1" | "on" | "true" => Some(true),
        "0" | "off" | "false" => Some(false),
        _ => None,
    }
}

fn unverified_response(headers: &HeaderMap) -> Response {
    const MSG: &str = "Confirm with your passkey to turn on or change Dreaming.";
    if wants_json(headers) {
        change::json_error(StatusCode::FORBIDDEN, MSG)
    } else {
        forbidden("Confirm with your passkey to turn on or change Dreaming.\n")
    }
}

fn parse_enabled_config(
    f: &DreamForm,
    current: &DreamConfig,
    paired: &[crate::clients::Client],
) -> Result<DreamConfig, String> {
    let cadence = if f.cadence.trim().is_empty() {
        current.cadence
    } else {
        DreamCadence::parse(&f.cadence)
            .ok_or_else(|| "Pick a valid Dreaming schedule.".to_owned())?
    };

    let session_threshold = if f.session_threshold.trim().is_empty() {
        current.session_threshold
    } else {
        f.session_threshold
            .trim()
            .parse::<u32>()
            .map_err(|_| "Session count must be a whole number.".to_owned())?
    };

    let deep_interval_days = if f.deep_interval_days.trim().is_empty() {
        current.deep_interval_days
    } else {
        f.deep_interval_days
            .trim()
            .parse::<u32>()
            .map_err(|_| "Deep audit interval must be a whole number of days.".to_owned())?
    };

    let find_paired = |name: &str| {
        paired
            .iter()
            .find(|c| c.machine.eq_ignore_ascii_case(name))
            .map(|c| c.machine.clone())
    };
    let is_full_update = f.update == "1";
    let machine = {
        let trimmed = f.machine.trim();
        if trimmed == "__none__" || (is_full_update && trimmed.is_empty()) {
            None
        } else if trimmed.is_empty() {
            // Quick toggle-on: preserve previously saved machine only if still paired.
            current.machine.as_deref().and_then(find_paired)
        } else {
            Some(
                find_paired(trimmed)
                    .ok_or_else(|| "Pick a paired machine for Dreaming.".to_owned())?,
            )
        }
    };

    let agent = {
        let trimmed = f.agent.trim();
        if trimmed == "__none__" || (is_full_update && trimmed.is_empty()) {
            None
        } else if trimmed.is_empty() {
            current.agent
        } else {
            Some(
                DreamAgent::parse(trimmed)
                    .ok_or_else(|| "Pick a supported Dreaming agent.".to_owned())?,
            )
        }
    };

    let scopes = DreamScopes {
        memory: parse_scope_field(&f.scope_memory, current.scopes.memory, "Memory")?,
        instructions: parse_scope_field(
            &f.scope_instructions,
            current.scopes.instructions,
            "Instructions",
        )?,
        skills: parse_scope_field(&f.scope_skills, current.scopes.skills, "Skills")?,
    };

    Ok(DreamConfig {
        enabled: true,
        cadence,
        session_threshold,
        deep_interval_days,
        machine,
        agent,
        scopes,
    })
}

/// `POST /settings/dream`: primary Dreaming configuration route under Settings → Dreaming.
pub(crate) async fn save_settings(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<DreamForm>>,
) -> Result<Response, AppError> {
    save_with_next(s, headers, owner, "/settings#dreaming").await
}

/// `POST /memory/dream`: backwards-compatible Dreaming configuration route.
pub(crate) async fn save_memory(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<DreamForm>>,
) -> Result<Response, AppError> {
    save_with_next(s, headers, owner, "/memory#dreaming").await
}

async fn save_with_next(
    s: AppState,
    headers: HeaderMap,
    owner: Owner<Form<DreamForm>>,
    default_next: &str,
) -> Result<Response, AppError> {
    let f = &owner.body.0;
    let Some(want_enabled) = parse_bool_field(&f.enabled) else {
        return Ok(change::form_error(
            &headers,
            AppError::Bad("Dreaming must be on or off.".to_owned()),
        ));
    };

    let current = read_config(&s.sources.knowledge);
    let next = if want_enabled {
        let verified = owner
            .session_key(&headers)
            .is_some_and(|k| owner.w.auth.is_verified(&k))
            || owner.use_grant(&headers, &f.grant, CONFIRM_DREAM);
        if !verified {
            return Ok(unverified_response(&headers));
        }
        let paired = owner.w.clients.list();
        match parse_enabled_config(f, &current, &paired) {
            Ok(cfg) => cfg,
            Err(msg) => return Ok(change::form_error(&headers, AppError::Bad(msg))),
        }
    } else {
        // Stopping is always 1-click without passkey re-verification; keep saved choices.
        DreamConfig {
            enabled: false,
            ..current.clone()
        }
    };

    if let Err(msg) = next.validate() {
        return Ok(change::form_error(&headers, AppError::Bad(msg)));
    }

    let res = save_config(
        &s,
        Actor::Owner {
            headers: &headers,
            csrf: &f.csrf,
        },
        next,
        current.enabled,
    )
    .await;
    Ok(match res {
        Ok(outcome) => change::respond(&s, &headers, &outcome, default_next).await,
        Err(e) => e.into_response(&headers),
    })
}

/// `POST /api/dream/report`: records a finished dreaming pass reported by a paired machine.
///
/// Authenticates the paired machine bearer token *before* parsing the JSON body so
/// unauthenticated callers always receive `401 Unauthorized` without schema leakage.
pub(crate) async fn api_report(
    State(s): State<AppState>,
    headers: HeaderMap,
    body: Bytes,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let Some(client) = w.clients.authenticate(&headers) else {
        return Ok((StatusCode::UNAUTHORIZED, "Unknown client token.\n").into_response());
    };
    let mut report: DreamRunReport = serde_json::from_slice(&body)
        .map_err(|_| AppError::Bad("Invalid dream report JSON.".to_owned()))?;
    if !report.machine.eq_ignore_ascii_case(&client.machine) {
        return Ok((
            StatusCode::FORBIDDEN,
            "Report machine does not match the authenticated client.\n",
        )
            .into_response());
    }
    report.machine = client.machine;
    w.dream_runs.record(report).map_err(AppError::Bad)?;
    s.ui_events.bump();
    Ok(StatusCode::NO_CONTENT.into_response())
}

/// `GET /api/dream/status`: fleet-wide dreaming policy and latest run timestamps, for
/// paired machines (preventing duplicate runs) and signed-in hub sessions.
pub(crate) async fn api_status(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let authed = w.clients.authenticate(&headers).is_some() || w.auth.session(&headers).is_some();
    if !authed {
        return Ok((StatusCode::UNAUTHORIZED, "Authentication required.\n").into_response());
    }
    let cfg = read_config(&s.sources.knowledge);
    let status = DreamStatus {
        enabled: cfg.enabled,
        cadence: cfg.cadence,
        session_threshold: cfg.session_threshold,
        deep_interval_days: cfg.deep_interval_days,
        machine: cfg.machine,
        agent: cfg.agent,
        scopes: cfg.scopes,
        last_run: w.dream_runs.last_run(),
        last_deep_at: w.dream_runs.last_deep_at(),
    };
    Ok(Json(status).into_response())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sanitize_summary_masks_secrets_and_bounds_length() {
        let raw = "Merged 3 notes. Saw API_KEY=supersecretvalue123456 and Bearer tok_abc123456789012345678901\nhttps://hooks.slack.com/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX\nClean line.";
        let cleaned = sanitize_summary(raw);
        assert!(cleaned.contains("Merged 3 notes."), "{cleaned}");
        assert!(cleaned.contains("Clean line."), "{cleaned}");
        assert!(!cleaned.contains("supersecretvalue123456"), "{cleaned}");
        assert!(
            !cleaned.contains("tok_abc123456789012345678901"),
            "{cleaned}"
        );
        assert!(!cleaned.contains("hooks.slack.com/services"), "{cleaned}");

        let long = "é".repeat(3000);
        let bounded = sanitize_summary(&long);
        assert!(bounded.len() <= MAX_SUMMARY_BYTES);

        let pem = "Intro\n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcw/ggSjAgEAAoIBAQC\nsecond/line+with/slashes==\n-----END PRIVATE KEY-----\nOutro";
        let pem_clean = sanitize_summary(pem);
        assert!(pem_clean.contains("Intro"), "{pem_clean}");
        assert!(pem_clean.contains("Outro"), "{pem_clean}");
        assert!(pem_clean.contains("[redacted secret]"), "{pem_clean}");
        assert!(!pem_clean.contains("MIIEvQIBADAN"), "{pem_clean}");
        assert!(
            !pem_clean.contains("second/line+with/slashes"),
            "{pem_clean}"
        );
    }

    #[test]
    fn dream_runs_caps_history_and_tracks_last_deep() {
        let tmp = tempfile::tempdir().unwrap();
        let store = DreamRuns::open(tmp.path());
        let now = 1_700_010_000u64;
        for i in 1..=12u64 {
            let report = DreamRunReport {
                at: 1_700_000_000 + i * 100,
                machine: "laptop".to_owned(),
                agent: DreamAgent::ClaudeCode,
                mode: if i == 5 {
                    DreamMode::Deep
                } else {
                    DreamMode::Light
                },
                ok: true,
                summary: format!("Pass {i}"),
                sessions_scanned: 4,
                notes_before: Some(10),
                notes_after: Some(9),
            };
            store.record_at(report, now).unwrap();
        }
        assert_eq!(store.list().len(), MAX_RUNS);
        assert_eq!(store.last_run().unwrap().summary, "Pass 12");
        assert_eq!(store.last_deep_at(), Some(1_700_000_500));

        // Zero and far-future timestamps are refused without mutating history.
        let bad_zero = DreamRunReport {
            at: 0,
            machine: "laptop".to_owned(),
            agent: DreamAgent::ClaudeCode,
            mode: DreamMode::Deep,
            ok: true,
            summary: "Bad zero".to_owned(),
            sessions_scanned: 1,
            notes_before: None,
            notes_after: None,
        };
        assert!(store.record_at(bad_zero, now).is_err());

        let bad_future = DreamRunReport {
            at: u64::MAX,
            machine: "laptop".to_owned(),
            agent: DreamAgent::ClaudeCode,
            mode: DreamMode::Deep,
            ok: true,
            summary: "Bad future".to_owned(),
            sessions_scanned: 1,
            notes_before: None,
            notes_after: None,
        };
        assert!(store.record_at(bad_future, now).is_err());
        assert_eq!(store.last_run().unwrap().summary, "Pass 12");

        // Failed Deep run does not overwrite last_deep_at.
        store
            .record_at(
                DreamRunReport {
                    at: 1_700_002_000,
                    machine: "laptop".to_owned(),
                    agent: DreamAgent::ClaudeCode,
                    mode: DreamMode::Deep,
                    ok: false,
                    summary: "Timed out".to_owned(),
                    sessions_scanned: 0,
                    notes_before: None,
                    notes_after: None,
                },
                now,
            )
            .unwrap();
        assert_eq!(store.last_deep_at(), Some(1_700_000_500));

        // Persists across reloads.
        let reloaded = DreamRuns::open(tmp.path());
        assert_eq!(reloaded.list().len(), MAX_RUNS);
        assert_eq!(reloaded.last_run().unwrap().summary, "Timed out");
        assert_eq!(reloaded.last_deep_at(), Some(1_700_000_500));
    }

    #[test]
    fn dream_runs_write_failure_leaves_memory_unchanged() {
        // Putting a regular file where state_dir should be forces atomic write to fail.
        let tmp = tempfile::tempdir().unwrap();
        let blocker = tmp.path().join("not-a-dir");
        std::fs::write(&blocker, b"x").unwrap();
        let store = DreamRuns::open(&blocker);
        let report = DreamRunReport {
            at: 1_700_000_000,
            machine: "laptop".to_owned(),
            agent: DreamAgent::ClaudeCode,
            mode: DreamMode::Light,
            ok: true,
            summary: "Should not stick".to_owned(),
            sessions_scanned: 1,
            notes_before: None,
            notes_after: None,
        };
        assert!(store.record_at(report, 1_700_000_100).is_err());
        assert_eq!(store.list().len(), 0);
        assert!(store.last_run().is_none());
    }

    #[test]
    fn legacy_dream_toml_without_scopes_deserializes_and_round_trips() {
        use mixtape_core::dream::{DreamScopeMode, DreamScopes};

        let legacy_toml = r#"
enabled = true
cadence = "both"
session_threshold = 20
deep_interval_days = 45
machine = "workstation"
agent = "claude-code"
"#;
        let parsed: DreamConfig = toml::from_str(legacy_toml).unwrap();
        assert!(parsed.enabled);
        assert_eq!(parsed.scopes, DreamScopes::default());

        let aliased_toml = r#"
enabled = true
[scopes]
memory = "auto"
instructions = "propose"
skills = "off"
"#;
        let aliased: DreamConfig = toml::from_str(aliased_toml).unwrap();
        assert_eq!(aliased.scopes.memory, DreamScopeMode::On);
        assert_eq!(aliased.scopes.instructions, DreamScopeMode::Suggest);
        assert_eq!(aliased.scopes.skills, DreamScopeMode::Off);

        let rendered = toml::to_string(&aliased).unwrap();
        assert!(rendered.contains("memory = \"on\""), "{rendered}");
        assert!(
            rendered.contains("instructions = \"suggest\""),
            "{rendered}"
        );
        assert!(rendered.contains("skills = \"off\""), "{rendered}");
        let reparsed: DreamConfig = toml::from_str(&rendered).unwrap();
        assert_eq!(reparsed, aliased);
    }
}
