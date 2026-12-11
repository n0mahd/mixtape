//! Pure wire DTOs exchanged between `mxtp` clients, the CLI, and the Mixtape Hub Live Work
//! Board API.

use serde::{Deserialize, Serialize};

use super::model::{BoardAction, BoardActionRequest, BoardActionResult, MachineBoardReport};

/// Answer returned by `POST /api/board/report` to a reporting paired machine.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardReportResponse {
    /// True when the machine's semantic board state changed on the hub.
    #[serde(default)]
    pub changed: bool,
    /// Preview filenames (`<attachment_id>.<ext>`) referenced by the report that the hub
    /// does not yet hold (or whose stored SHA-256 differs from the report).
    #[serde(default)]
    pub missing_previews: Vec<String>,
    /// Claimed pending remote actions for this machine. Always empty when the machine has
    /// not opted into remote actions (`remote_actions_enabled == false`).
    #[serde(default)]
    pub actions: Vec<BoardActionRequest>,
}

/// Request payload for `POST /api/admin/board/action`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardActionEnqueueRequest {
    pub target_machine_id: String,
    pub action: BoardAction,
}

/// Answer returned by `POST /api/admin/board/action` (and JSON `POST /board/action`).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardActionEnqueueResponse {
    pub ok: bool,
    pub id: String,
    pub target_machine_id: String,
    pub expires_at: u64,
}

/// Per-machine summary included in `GET /api/admin/board`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardMachineSummary {
    pub machine_id: String,
    pub machine_name: String,
    pub collected_at: u64,
    pub received_at: u64,
    pub remote_actions_enabled: bool,
    pub projects: usize,
    pub threads: usize,
    pub waiting_on_you: usize,
    pub workstreams: usize,
}

/// Aggregate board snapshot returned by `GET /api/admin/board`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardAdminSnapshot {
    pub machines: Vec<BoardMachineSummary>,
    pub reports: Vec<MachineBoardReport>,
    pub recent_results: Vec<BoardActionResult>,
}
