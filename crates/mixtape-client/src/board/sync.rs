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

/// Cheap file metadata stamp for `statev2.sqlite` and `statev2.sqlite-wal`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct WalStamp {
    pub db: Option<(u64, Option<SystemTime>)>,
    pub wal: Option<(u64, Option<SystemTime>)>,
}

impl WalStamp {
    /// Reads metadata (length + mtime) for `statev2.sqlite` and `statev2.sqlite-wal` without
    /// opening SQLite.
    #[must_use]
    pub fn read(t3_userdata_dir: &Path) -> Self {
        let meta_of = |p: &Path| {
            std::fs::metadata(p)
                .ok()
                .map(|m| (m.len(), m.modified().ok()))
        };
        Self {
            db: meta_of(&t3_userdata_dir.join("statev2.sqlite")),
            wal: meta_of(&t3_userdata_dir.join("statev2.sqlite-wal")),
        }
    }

    /// True when `statev2.sqlite` exists on this machine.
    #[must_use]
    pub const fn has_t3_db(&self) -> bool {
        self.db.is_some()
    }
}

/// In-memory deduplication & debounce state kept by `mxtp daemon`.
#[derive(Debug, Default)]
pub struct BoardSyncState {
    pub last_report: Option<MachineBoardReport>,
    pub last_uploaded_at: Option<Instant>,
    pub last_wal_stamp: Option<WalStamp>,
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
/// coalesces rapid writes with [`WAL_DEBOUNCE`], and sends periodic heartbeats. Skips silently
/// when unpaired or when T3 Code is not installed.
pub fn serve(paths: &Paths) {
    let t3_dir = default_t3_userdata_dir(&paths.home);
    let mut state = BoardSyncState::default();
    let mut pending_since: Option<Instant> = None;
    let mut last_seen_stamp = WalStamp::default();

    loop {
        if let Ok(config) = Config::load(&paths.config) {
            let stamp = WalStamp::read(&t3_dir);
            if stamp.has_t3_db() {
                let first_run = state.last_uploaded_at.is_none();
                if stamp != last_seen_stamp {
                    last_seen_stamp = stamp;
                    if !first_run {
                        pending_since = Some(Instant::now());
                    }
                }
                let debounce_ready =
                    pending_since.is_some_and(|since| since.elapsed() >= WAL_DEBOUNCE);
                let interval = if config.board_remote_actions {
                    REMOTE_ACTIONS_POLL_INTERVAL
                } else {
                    HEARTBEAT_INTERVAL
                };
                let heartbeat_due = state
                    .last_uploaded_at
                    .is_none_or(|t| t.elapsed() >= interval);

                if first_run || debounce_ready || heartbeat_due {
                    pending_since = None;
                    let _ = sync_once(paths, &config, &mut state, first_run || debounce_ready);
                }
            } else {
                pending_since = None;
            }
        }
        std::thread::sleep(WAL_CHECK_INTERVAL);
    }
}

fn now_unix_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}
