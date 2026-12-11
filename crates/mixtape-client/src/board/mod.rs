//! Mixtape Live Work Board client-side collector and allowlisted local `t3` action runner.
//!
//! - [`t3_sqlite`]: strictly read-only `sqlite3` CLI collector for T3's `statev2.sqlite`
//!   (never loads the multi-GiB database into RAM; enforces `PRAGMA query_only = ON`,
//!   `PRAGMA busy_timeout = 500`, fixed wall-clock timeout, and bounded stdout).
//! - [`collector`]: assembles, secret-redacts, and validates a [`mixtape_core::board::MachineBoardReport`]
//!   combining `statev2.sqlite`, `environment-id`, verified preview attachments, and
//!   `.t3-project/board.md` (honoring `Merged != Done`).
//! - [`actions`]: strictly allowlisted `t3` CLI action runner (zero shell, validated IDs/JSON,
//!   message always piped via `stdin`, fixed timeout, bounded sanitized output).

pub mod actions;
pub mod cli;
pub mod collector;
pub mod sync;
pub mod t3_sqlite;

use std::path::{Path, PathBuf};

pub use actions::{
    ActionError, ActionRunnerConfig, DEFAULT_ACTION_TIMEOUT, execute_board_action, find_t3_binary,
};
pub use collector::{BoardCollectorConfig, collect_machine_board};
pub use sync::{
    BoardSyncOutcome, BoardSyncState, HEARTBEAT_INTERVAL, REMOTE_ACTIONS_POLL_INTERVAL,
    WAL_CHECK_INTERVAL, WAL_DEBOUNCE, WalStamp, once as sync_board_once, serve as serve_board,
    sync_once, sync_once_with,
};
pub use t3_sqlite::{
    DEFAULT_SQLITE_TIMEOUT, MAX_SQLITE_STDOUT_BYTES, T3SqliteSnapshot, find_sqlite3_binary,
    read_t3_snapshot,
};

/// Default T3 Code userdata directory under `home` (`~/.t3/userdata`).
#[must_use]
pub fn default_t3_userdata_dir(home: &Path) -> PathBuf {
    home.join(".t3").join("userdata")
}

/// Default T3 Code attachments directory under `t3_userdata_dir` (`<userdata>/attachments`).
#[must_use]
pub fn attachments_dir(t3_userdata_dir: &Path) -> PathBuf {
    t3_userdata_dir.join("attachments")
}
