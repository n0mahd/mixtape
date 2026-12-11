//! Daemon WAL-debounced Live Work Board sync and opt-in remote action executor.
//!
//! Security & reliability invariants:
//! - Strictly read-only collection via [`super::collector::collect_machine_board`]; skips
//!   gracefully with zero faults when T3 Code is not installed on this machine.
//! - Cheaply watches `statev2.sqlite` + `statev2.sqlite-wal` mtime/size with a 2-second
//!   debounce in `mxtp daemon` so rapid T3 writes coalesce into a single upload.
//! - **Opt-in local consent:** ONLY executes queued remote [`BoardActionRequest`]s when
//!   `config.board_remote_actions == true` in `client.toml` (default `false`). Even if a
//!   server returns actions while `board_remote_actions == false`, they are NEVER executed.

use std::path::Path;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use mixtape_core::board::{BoardActionResult, MachineBoardReport, parse_preview_filename};
use mixtape_fs::board::read_attachment_bytes;

use super::actions::{ActionRunnerConfig, execute_board_action};
use super::collector::{BoardCollectorConfig, collect_machine_board};
use super::{attachments_dir, default_t3_userdata_dir};
use crate::config::{Config, Paths};
use crate::http;

/// Debounce delay after a `statev2.sqlite-wal` mtime/size change before collecting & uploading.
pub const WAL_DEBOUNCE: Duration = Duration::from_secs(2);
/// Poll granularity for checking `statev2.sqlite-wal` metadata in `mxtp daemon`.
pub const WAL_CHECK_INTERVAL: Duration = Duration::from_secs(1);
/// Periodic heartbeat interval when board content is unchanged and remote actions are off.
pub const HEARTBEAT_INTERVAL: Duration = Duration::from_secs(60);
/// Faster poll interval when local `board_remote_actions == true` so remote replies execute promptly.
pub const REMOTE_ACTIONS_POLL_INTERVAL: Duration = Duration::from_secs(10);
/// Exponential backoff steps (in seconds) after consecutive board sync errors:
/// `10s -> 30s -> 60s -> 300s` (capped at 300s, reset to 0 on success).
pub const ERROR_BACKOFF_SECS: &[u64] = &[10, 30, 60, 300];

/// Cheap file metadata stamp for `statev2.sqlite` and `statev2.sqlite-wal`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct WalStamp {
    pub db: Option<(u64, Option<SystemTime>)>,
    pub wal: Option<(u64, Option<SystemTime>)>,
}

impl WalStamp {
    /// Reads non-following metadata (length + mtime) for `statev2.sqlite` and
    /// `statev2.sqlite-wal` without opening SQLite or traversing symlinks.
    #[must_use]
    pub fn read(t3_userdata_dir: &Path) -> Self {
        if std::fs::symlink_metadata(t3_userdata_dir)
            .ok()
            .is_none_or(|m| m.file_type().is_symlink() || !m.is_dir())
        {
            return Self::default();
        }
        let meta_of = |p: &Path| {
            std::fs::symlink_metadata(p)
                .ok()
                .filter(std::fs::Metadata::is_file)
                .map(|m| (m.len(), m.modified().ok()))
        };
        Self {
            db: meta_of(&t3_userdata_dir.join("statev2.sqlite")),
            wal: meta_of(&t3_userdata_dir.join("statev2.sqlite-wal")),
        }
    }

    /// True when `statev2.sqlite` exists as a regular file on this machine.
    #[must_use]
    pub const fn has_t3_db(&self) -> bool {
        self.db.is_some()
    }
}

/// In-memory deduplication, debounce, and error-backoff state kept by `mxtp daemon`.
#[derive(Debug, Default)]
pub struct BoardSyncState {
    pub last_report: Option<MachineBoardReport>,
    pub last_uploaded_at: Option<Instant>,
    pub last_wal_stamp: Option<WalStamp>,
    pub last_attempt_at: Option<Instant>,
    pub consecutive_errors: u32,
}

impl BoardSyncState {
    /// Backoff wait duration for the current `consecutive_errors` count
    /// (`0s` when healthy, then `10s -> 30s -> 60s -> 300s` capped at `300s`).
    #[must_use]
    pub fn backoff_duration(&self) -> Duration {
        let Some(step) = self.consecutive_errors.checked_sub(1) else {
            return Duration::ZERO;
        };
        let idx = usize::try_from(step)
            .unwrap_or(usize::MAX)
            .min(ERROR_BACKOFF_SECS.len() - 1);
        Duration::from_secs(ERROR_BACKOFF_SECS[idx])
    }

    /// Records the outcome of a sync attempt, updating `last_attempt_at` and either
    /// resetting `consecutive_errors` to `0` on success or advancing backoff on failure.
    pub fn record_attempt(&mut self, now: Instant, succeeded: bool) {
        self.last_attempt_at = Some(now);
        if succeeded {
            self.consecutive_errors = 0;
        } else {
            self.consecutive_errors = self.consecutive_errors.saturating_add(1);
        }
    }

    /// Returns `true` when the daemon is currently cooling down after a prior sync error.
    #[must_use]
    pub fn in_backoff_at(&self, now: Instant) -> bool {
        let wait = self.backoff_duration();
        if wait.is_zero() {
            return false;
        }
        self.last_attempt_at
            .is_some_and(|t| now.saturating_duration_since(t) < wait)
    }
}

/// Outcome of a single [`sync_once`] pass.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum BoardSyncOutcome {
    /// Machine is not paired or T3 Code is not installed — skipped cleanly with 0 faults.
    Skipped,
    /// Board content was unchanged and heartbeat interval has not elapsed.
    Unchanged,
    /// Uploaded report (and any missing previews) and processed `actions_executed` remote actions.
    Synced {
        changed: bool,
        previews_uploaded: usize,
        actions_executed: usize,
    },
}

/// Runs one Work Board sync pass against the paired hub.
///
/// # Errors
/// Returns an error string if collecting a present T3 DB fails or the hub rejects the upload.
pub fn sync_once(
    paths: &Paths,
    config: &Config,
    state: &mut BoardSyncState,
    force: bool,
) -> Result<BoardSyncOutcome, String> {
    let collector_cfg = BoardCollectorConfig::for_home(&paths.home, &config.machine);
    let runner_cfg = ActionRunnerConfig::for_home(&paths.home);
    sync_once_with(paths, config, state, &collector_cfg, &runner_cfg, force)
}

/// Testable entry point allowing explicit collector and `t3` runner overrides.
///
/// # Errors
/// Returns an error if collection fails or the hub request fails.
pub fn sync_once_with(
    _paths: &Paths,
    config: &Config,
    state: &mut BoardSyncState,
    collector_cfg: &BoardCollectorConfig,
    runner_cfg: &ActionRunnerConfig,
    force: bool,
) -> Result<BoardSyncOutcome, String> {
    let stamp = WalStamp::read(&collector_cfg.t3_userdata_dir);
    if !stamp.has_t3_db() {
        return Ok(BoardSyncOutcome::Skipped);
    }

    let mut report = collect_machine_board(collector_cfg)?;
    report.remote_actions_enabled = config.board_remote_actions;

    let heartbeat = if config.board_remote_actions {
        REMOTE_ACTIONS_POLL_INTERVAL
    } else {
        HEARTBEAT_INTERVAL
    };
    let same_content = state
        .last_report
        .as_ref()
        .is_some_and(|prev| prev.content_eq(&report));
    let due_heartbeat = state
        .last_uploaded_at
        .is_none_or(|t| t.elapsed() >= heartbeat);

    if !force && same_content && !due_heartbeat {
        state.last_wal_stamp = Some(stamp);
        return Ok(BoardSyncOutcome::Unchanged);
    }

    let answer = http::board_report(&config.hub, &config.token, &report)?;
    state.last_report = Some(report);
    state.last_uploaded_at = Some(Instant::now());
    state.last_wal_stamp = Some(stamp);

    let att_dir = attachments_dir(&collector_cfg.t3_userdata_dir);
    let mut previews_uploaded = 0usize;
    for filename in &answer.missing_previews {
        let Some((stem, ext)) = parse_preview_filename(filename) else {
            continue;
        };
        if let Some(bytes) = read_attachment_bytes(&att_dir, stem, ext)
            && http::board_put_preview(&config.hub, &config.token, filename, &bytes).is_ok()
        {
            previews_uploaded += 1;
        }
    }

    // OPT-IN LOCAL CONSENT GATE: Never execute remote actions unless local
    // `config.board_remote_actions == true` (defense in depth even if hub returned actions).
    let mut actions_executed = 0usize;
    if config.board_remote_actions && !answer.actions.is_empty() {
        for req in &answer.actions {
            let result = match execute_board_action(runner_cfg, &req.id, &req.action) {
                Ok(r) => r,
                Err(e) => {
                    let mut failed = BoardActionResult {
                        id: req.id.clone(),
                        ok: false,
                        message: e.to_string(),
                        finished_at: now_unix_secs(),
                    };
                    failed.sanitize();
                    failed
                }
            };
            let _ = http::board_action_result(&config.hub, &config.token, &req.id, &result);
            actions_executed += 1;
        }
        // Re-collect and push an updated report shortly after executing remote actions so
        // the Hub /board reflects the reply promptly.
        if let Ok(mut updated) = collect_machine_board(collector_cfg) {
            updated.remote_actions_enabled = config.board_remote_actions;
            if http::board_report(&config.hub, &config.token, &updated).is_ok() {
                state.last_report = Some(updated);
                state.last_uploaded_at = Some(Instant::now());
            }
        }
    }

    Ok(BoardSyncOutcome::Synced {
        changed: answer.changed,
        previews_uploaded,
        actions_executed,
    })
}

/// Best-effort single board sync run at the end of `mxtp run` (never fails the pass).
pub fn once(paths: &Paths) {
    let Ok(config) = Config::load(&paths.config) else {
        return;
    };
    let mut state = BoardSyncState::default();
    let _ = sync_once(paths, &config, &mut state, true);
}

/// Long-lived WAL-debounced Work Board sync loop spawned by `mxtp daemon`.
///
/// Cheaply polls `statev2.sqlite` + `statev2.sqlite-wal` metadata every [`WAL_CHECK_INTERVAL`],
/// coalesces rapid writes with [`WAL_DEBOUNCE`], backs off exponentially (`10s -> 30s -> 60s ->
/// 300s`) when the Hub is unreachable or returns an error, and sends periodic heartbeats.
/// Checks [`WalStamp::read`] before touching `client.toml` so machines without T3 Code never
/// parse `client.toml` on idle ticks.
pub fn serve(paths: &Paths) {
    let t3_dir = default_t3_userdata_dir(&paths.home);
    let mut state = BoardSyncState::default();
    let mut pending_since: Option<Instant> = None;
    let mut last_seen_stamp = WalStamp::default();
    let mut last_config_stamp: Option<(u64, Option<SystemTime>)> = None;
    let mut cached_config: Option<Config> = None;

    loop {
        // Check cheap WAL/DB metadata FIRST so machines without T3 Code never parse `client.toml`.
        let stamp = WalStamp::read(&t3_dir);
        if stamp.has_t3_db() {
            let cfg_stamp = std::fs::symlink_metadata(&paths.config)
                .ok()
                .filter(std::fs::Metadata::is_file)
                .map(|m| (m.len(), m.modified().ok()));
            if cfg_stamp != last_config_stamp {
                last_config_stamp = cfg_stamp;
                cached_config = cfg_stamp.and_then(|_| Config::load(&paths.config).ok());
            }

            if let Some(config) = cached_config.as_ref() {
                let now = Instant::now();
                let first_run = state.last_uploaded_at.is_none();
                if stamp != last_seen_stamp {
                    last_seen_stamp = stamp;
                    if !first_run {
                        pending_since = Some(now);
                    }
                }
                let debounce_ready = pending_since
                    .is_some_and(|since| now.saturating_duration_since(since) >= WAL_DEBOUNCE);
                let interval = if config.board_remote_actions {
                    REMOTE_ACTIONS_POLL_INTERVAL
                } else {
                    HEARTBEAT_INTERVAL
                };
                let heartbeat_due = state
                    .last_uploaded_at
                    .is_none_or(|t| now.saturating_duration_since(t) >= interval);
                let retry_due = state.consecutive_errors > 0;

                if (first_run || debounce_ready || heartbeat_due || retry_due)
                    && !state.in_backoff_at(now)
                {
                    pending_since = None;
                    let force = first_run || debounce_ready || retry_due;
                    let res = sync_once(paths, config, &mut state, force);
                    state.record_attempt(Instant::now(), res.is_ok());
                }
            }
        } else {
            pending_since = None;
            last_seen_stamp = WalStamp::default();
        }
        std::thread::sleep(WAL_CHECK_INTERVAL);
    }
}

fn now_unix_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn backoff_progresses_10_30_60_300_caps_at_300_and_resets_on_success() {
        let mut state = BoardSyncState::default();
        let t0 = Instant::now();

        assert_eq!(state.consecutive_errors, 0);
        assert_eq!(state.backoff_duration(), Duration::ZERO);
        assert!(!state.in_backoff_at(t0));

        // 1st error -> 10s backoff
        state.record_attempt(t0, false);
        assert_eq!(state.consecutive_errors, 1);
        assert_eq!(state.backoff_duration(), Duration::from_secs(10));
        assert!(state.in_backoff_at(t0 + Duration::from_secs(1)));
        assert!(state.in_backoff_at(t0 + Duration::from_secs(9)));
        assert!(!state.in_backoff_at(t0 + Duration::from_secs(10)));

        // 2nd error -> 30s backoff
        let t1 = t0 + Duration::from_secs(10);
        state.record_attempt(t1, false);
        assert_eq!(state.consecutive_errors, 2);
        assert_eq!(state.backoff_duration(), Duration::from_secs(30));
        assert!(state.in_backoff_at(t1 + Duration::from_secs(29)));
        assert!(!state.in_backoff_at(t1 + Duration::from_secs(30)));

        // 3rd error -> 60s backoff
        let t2 = t1 + Duration::from_secs(30);
        state.record_attempt(t2, false);
        assert_eq!(state.consecutive_errors, 3);
        assert_eq!(state.backoff_duration(), Duration::from_secs(60));
        assert!(state.in_backoff_at(t2 + Duration::from_secs(59)));
        assert!(!state.in_backoff_at(t2 + Duration::from_secs(60)));

        // 4th error -> 300s backoff
        let t3 = t2 + Duration::from_secs(60);
        state.record_attempt(t3, false);
        assert_eq!(state.consecutive_errors, 4);
        assert_eq!(state.backoff_duration(), Duration::from_secs(300));
        assert!(state.in_backoff_at(t3 + Duration::from_secs(299)));
        assert!(!state.in_backoff_at(t3 + Duration::from_secs(300)));

        // 5th & 6th errors -> stay capped at 300s
        let t4 = t3 + Duration::from_secs(300);
        state.record_attempt(t4, false);
        state.record_attempt(t4 + Duration::from_secs(300), false);
        assert_eq!(state.consecutive_errors, 6);
        assert_eq!(state.backoff_duration(), Duration::from_secs(300));

        // Success resets consecutive_errors and clears backoff immediately.
        let t5 = t4 + Duration::from_secs(600);
        state.record_attempt(t5, true);
        assert_eq!(state.consecutive_errors, 0);
        assert_eq!(state.backoff_duration(), Duration::ZERO);
        assert!(!state.in_backoff_at(t5));
    }

    #[cfg(unix)]
    #[test]
    fn wal_stamp_uses_symlink_metadata_and_ignores_symlinks() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let real_db = tmp.path().join("outside.sqlite");
        std::fs::write(&real_db, b"sqlite").unwrap();

        let userdata = tmp.path().join("userdata");
        std::fs::create_dir_all(&userdata).unwrap();
        symlink(&real_db, userdata.join("statev2.sqlite")).unwrap();

        // Symlinked DB must not be followed or treated as a regular DB.
        assert!(!WalStamp::read(&userdata).has_t3_db());

        // Symlinked userdata dir must also be ignored.
        let real_dir = tmp.path().join("real-userdata");
        std::fs::create_dir_all(&real_dir).unwrap();
        std::fs::write(real_dir.join("statev2.sqlite"), b"sqlite").unwrap();
        assert!(WalStamp::read(&real_dir).has_t3_db());

        let linked_dir = tmp.path().join("linked-userdata");
        symlink(&real_dir, &linked_dir).unwrap();
        assert!(!WalStamp::read(&linked_dir).has_t3_db());
    }
}
