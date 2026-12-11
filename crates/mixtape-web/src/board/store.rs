//! Ephemeral disk-backed [`BoardStore`] adapter rooted strictly under `<state_dir>/board/`
//! (`0700` dirs, `0600` files, symlink-refused bounded I/O) — NEVER under `~/Knowledge` or git.

use std::collections::{BTreeMap, BTreeSet, VecDeque};
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};

use mixtape_core::board::{
    BoardActionRequest, BoardActionResult, BoardAdminSnapshot, BoardMachineSummary,
    BoardPreviewRef, BoardStore, BoardStoreError, MAX_CLAIMED_ACTIONS_PER_MACHINE,
    MAX_PENDING_ACTIONS_PER_MACHINE, MAX_RECENT_RESULTS, MachineBoardReport, is_valid_machine_id,
    is_valid_t3_id, parse_preview_filename, validate_board_report,
};
use mixtape_fs::atomic::{private_dir, write_private};
use mixtape_fs::board::{
    MAX_HTML_PREVIEW_BYTES, MAX_IMAGE_PREVIEW_BYTES, read_attachment_bytes, resolve_attachment_path,
};
use mixtape_fs::safe_path::read_bounded_regular;
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use crate::ui_events::UiEvents;

/// Maximum byte size accepted when loading the ephemeral `<state_dir>/board/state.json`.
const MAX_STATE_FILE_BYTES: u64 = 16 * 1024 * 1024;
/// Maximum preview files kept per machine under `<state_dir>/board/previews/<machine_id>/`.
pub(crate) const MAX_PREVIEW_FILES_PER_MACHINE: usize = 64;
/// Maximum total preview bytes kept per machine (32 MiB).
pub(crate) const MAX_PREVIEW_BYTES_PER_MACHINE: u64 = 32 * 1024 * 1024;
/// Ephemeral report expiry window for automatic stale preview pruning (24 hours).
pub(crate) const REPORT_STALE_PRUNE_SECS: u64 = 24 * 3600;

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct StoredReport {
    pub report: MachineBoardReport,
    /// Hub server-clock Unix timestamp when this machine last reported.
    pub received_at: u64,
    /// Whether this machine has opted in locally to executing remote actions.
    #[serde(default)]
    pub remote_actions_enabled: bool,
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct ClaimedLease {
    machine_id: String,
    expires_at: u64,
}

#[derive(Debug, Default, Serialize, Deserialize)]
struct PersistedState {
    #[serde(default)]
    reports: BTreeMap<String, StoredReport>,
    #[serde(default)]
    recent_results: VecDeque<(String, BoardActionResult)>,
}

#[derive(Debug, Default)]
struct InnerState {
    reports: BTreeMap<String, StoredReport>,
    pending: BTreeMap<String, Vec<BoardActionRequest>>,
    claimed: BTreeMap<String, ClaimedLease>,
    recent_results: VecDeque<(String, BoardActionResult)>,
}

/// Ephemeral Hub [`BoardStore`] rooted strictly at `<state_dir>/board/`.
#[derive(Debug)]
pub struct HubBoardStore {
    root: PathBuf,
    inner: Mutex<InnerState>,
    /// Serializes preview directory cap checks, disk writes, missing-preview scans, and
    /// pruning across concurrent uploads/reports/removals. Lock ordering when both locks
    /// are needed is strictly `preview_io` -> `inner`.
    preview_io: Mutex<()>,
    ui_events: Option<UiEvents>,
}

impl HubBoardStore {
    /// Opens (or initializes) the ephemeral board store under `<state_dir>/board/`.
    ///
    /// Corrupt or missing ephemeral state files are ignored gracefully so a bad snapshot
    /// never prevents the hub from starting.
    ///
    /// # Errors
    /// Returns an error if `<state_dir>/board` is a symlink or cannot be created as `0700`.
    pub fn open(state_dir: &Path) -> Result<Self, String> {
        let root = state_dir.join("board");
        ensure_private_non_symlink_dir(&root)?;
        let previews = root.join("previews");
        ensure_private_non_symlink_dir(&previews)?;

        let state_path = root.join("state.json");
        let mut inner = InnerState::default();
        if let Ok(bytes) = read_bounded_regular(&state_path, MAX_STATE_FILE_BYTES)
            && let Ok(persisted) = serde_json::from_slice::<PersistedState>(&bytes)
        {
            for (machine_id, mut stored) in persisted.reports {
                if is_valid_machine_id(&machine_id)
                    && stored.report.machine_id == machine_id
                    && stored.report.validate_envelope().is_ok()
                {
                    stored.report.sanitize();
                    if validate_board_report(&stored.report).is_ok() {
                        inner.reports.insert(machine_id, stored);
                    }
                }
            }
            for (machine_id, mut res) in persisted.recent_results {
                if is_valid_machine_id(&machine_id) && is_valid_t3_id(&res.id) {
                    res.sanitize();
                    inner.recent_results.push_back((machine_id, res));
                    if inner.recent_results.len() >= MAX_RECENT_RESULTS {
                        break;
                    }
                }
            }
        }

        Ok(Self {
            root,
            inner: Mutex::new(inner),
            preview_io: Mutex::new(()),
            ui_events: None,
        })
    }

    /// Attaches [`UiEvents`] so semantic board changes and action transitions push live
    /// refreshes to open owner tabs.
    #[must_use]
    pub fn with_ui_events(mut self, ui_events: UiEvents) -> Self {
        self.ui_events = Some(ui_events);
        self
    }

    fn bump_ui(&self) {
        if let Some(ui) = &self.ui_events {
            ui.bump();
        }
    }

    fn state_path(&self) -> PathBuf {
        self.root.join("state.json")
    }

    fn previews_root(&self) -> PathBuf {
        self.root.join("previews")
    }

    fn machine_previews_dir(&self, machine_id: &str) -> Option<PathBuf> {
        is_valid_machine_id(machine_id).then(|| self.previews_root().join(machine_id))
    }

    fn persist_locked(&self, state: &InnerState) {
        let snapshot = PersistedState {
            reports: state.reports.clone(),
            recent_results: state.recent_results.clone(),
        };
        if let Ok(bytes) = serde_json::to_vec(&snapshot)
            && let Err(e) = ensure_private_non_symlink_dir(&self.root)
                .and_then(|()| write_private(&self.state_path(), &bytes).map_err(|e| e.to_string()))
        {
            tracing::warn!("board state snapshot save failed: {e}");
        }
    }

    /// Stores or updates a machine's report with Hub server-clock `received_at` and explicit
    /// `remote_actions_enabled` flag.
    ///
    /// Returns `(changed, missing_previews)`. Bumps `ui_events` ONLY when semantic board
    /// state changed (`changed == true`).
    ///
    /// # Errors
    /// Returns [`BoardStoreError::Invalid`] if the report fails envelope or full validation.
    pub(crate) fn ingest_report(
        &self,
        mut report: MachineBoardReport,
        received_at: u64,
        remote_actions_enabled: bool,
    ) -> Result<(bool, Vec<String>), BoardStoreError> {
        report.remote_actions_enabled = remote_actions_enabled;
        report.validate_envelope()?;
        report.sanitize();
        validate_board_report(&report)?;

        let machine_id = report.machine_id.clone();
        let referenced = collect_referenced_previews(&report);

        let (changed, missing) = {
            let _preview_guard = self
                .preview_io
                .lock()
                .unwrap_or_else(PoisonError::into_inner);
            let (changed, stale_machines) = {
                let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
                let changed = if let Some(existing) = state.reports.get_mut(&machine_id) {
                    if report.collected_at < existing.report.collected_at {
                        existing.received_at = received_at;
                        false
                    } else if existing.report.content_eq(&report)
                        && existing.remote_actions_enabled == remote_actions_enabled
                    {
                        existing.report.collected_at = report.collected_at;
                        existing.received_at = received_at;
                        false
                    } else {
                        existing.report = report;
                        existing.received_at = received_at;
                        existing.remote_actions_enabled = remote_actions_enabled;
                        true
                    }
                } else {
                    state.reports.insert(
                        machine_id.clone(),
                        StoredReport {
                            report,
                            received_at,
                            remote_actions_enabled,
                        },
                    );
                    true
                };
                // Collect stale machines whose reports are older than TTL so we can prune
                // their preview dirs cleanly under `preview_io` after releasing `inner`.
                let stale_machines: Vec<String> = state
                    .reports
                    .iter()
                    .filter(|(id, sr)| {
                        id.as_str() != machine_id.as_str()
                            && received_at.saturating_sub(sr.received_at) > REPORT_STALE_PRUNE_SECS
                    })
                    .map(|(id, _)| id.clone())
                    .collect();
                if changed {
                    self.persist_locked(&state);
                }
                (changed, stale_machines)
            };

            for stale_id in stale_machines {
                self.prune_machine_previews(&stale_id, &BTreeSet::new());
            }
            let keep_names: BTreeSet<String> = referenced.keys().cloned().collect();
            self.prune_machine_previews(&machine_id, &keep_names);
            let missing = self.compute_missing_previews(&machine_id, &referenced);
            (changed, missing)
        };

        if changed {
            self.bump_ui();
        }
        Ok((changed, missing))
    }

    /// Returns all stored reports with their Hub-side metadata (`received_at`,
    /// `remote_actions_enabled`), ordered deterministically by `machine_id`.
    #[must_use]
    pub(crate) fn list_stored_reports(&self) -> Vec<StoredReport> {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state.reports.values().cloned().collect()
    }

    /// Returns one stored report with metadata by `machine_id`, if present.
    #[must_use]
    pub(crate) fn get_stored_report(&self, machine_id: &str) -> Option<StoredReport> {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state.reports.get(machine_id).cloned()
    }

    /// Builds the aggregate JSON snapshot served by `GET /api/admin/board`.
    #[must_use]
    pub(crate) fn admin_snapshot(&self) -> BoardAdminSnapshot {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        let machines = state
            .reports
            .values()
            .map(|sr| BoardMachineSummary {
                machine_id: sr.report.machine_id.clone(),
                machine_name: sr.report.machine_name.clone(),
                collected_at: sr.report.collected_at,
                received_at: sr.received_at,
                remote_actions_enabled: sr.remote_actions_enabled,
                projects: sr.report.projects.len(),
                threads: sr.report.threads.len(),
                waiting_on_you: sr.report.waiting_on_you.len(),
                workstreams: sr.report.workstreams.len(),
            })
            .collect();
        let reports = state.reports.values().map(|sr| sr.report.clone()).collect();
        let recent_results = state
            .recent_results
            .iter()
            .take(32)
            .map(|(_, r)| r.clone())
            .collect();
        BoardAdminSnapshot {
            machines,
            reports,
            recent_results,
        }
    }

    /// Total count of waiting-on-you items across all machines and the top priority item
    /// headline + context (for the Hub nav badge and `/` overview banner).
    #[must_use]
    pub(crate) fn needs_overview(&self) -> (usize, Option<(String, String, String)>) {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        let mut all_needs = Vec::new();
        for sr in state.reports.values() {
            for need in &sr.report.waiting_on_you {
                all_needs.push(need);
            }
        }
        let count = all_needs.len();
        all_needs.sort_by(|a, b| {
            a.source_priority
                .cmp(&b.source_priority)
                .then_with(|| b.updated_at.cmp(&a.updated_at))
                .then_with(|| a.id.cmp(&b.id))
        });
        let top = all_needs.first().map(|n| {
            (
                n.headline.clone(),
                n.project_title.clone(),
                n.machine_name.clone(),
            )
        });
        (count, top)
    }

    /// Stores a bounded preview file uploaded by `machine_id`, enforcing:
    /// - strict ASCII ID + extension allowlist
    /// - preview must be referenced by `machine_id`'s current report
    /// - optional SHA-256 digest match against the referenced [`BoardPreviewRef`]
    /// - per-file and per-machine size/count caps
    /// - symlink-refused `0700` dir and `0600` atomic write
    ///
    /// # Errors
    /// Returns [`BoardStoreError::Invalid`] or [`BoardStoreError::Failed`].
    pub(crate) fn store_preview(
        &self,
        machine_id: &str,
        file: &str,
        bytes: &[u8],
    ) -> Result<bool, BoardStoreError> {
        if !is_valid_machine_id(machine_id) {
            return Err(BoardStoreError::Invalid("invalid machine_id".to_owned()));
        }
        let Some((_, ext)) = parse_preview_filename(file) else {
            return Err(BoardStoreError::Invalid(
                "invalid preview filename".to_owned(),
            ));
        };
        let max_bytes = preview_max_bytes(ext);
        if bytes.len() as u64 > max_bytes {
            return Err(BoardStoreError::Invalid(format!(
                "preview exceeds {max_bytes}-byte limit"
            )));
        }

        let actual_sha = sha256_hex(bytes);

        // Serialize report lookup + cap checks + disk write under `preview_io` so concurrent
        // uploads cannot bypass `MAX_PREVIEW_FILES_PER_MACHINE` / `MAX_PREVIEW_BYTES_PER_MACHINE`
        // or race with `prune_machine_previews`.
        {
            let _preview_guard = self
                .preview_io
                .lock()
                .unwrap_or_else(PoisonError::into_inner);

            // Verify this machine's stored report actually references this preview file.
            let expected_sha = {
                let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
                let Some(stored) = state.reports.get(machine_id) else {
                    return Err(BoardStoreError::Invalid(
                        "machine has not submitted a board report yet".to_owned(),
                    ));
                };
                let referenced = collect_referenced_previews(&stored.report);
                match referenced.get(file) {
                    Some(sha) => sha.clone(),
                    None => {
                        return Err(BoardStoreError::Invalid(
                            "preview is not referenced by this machine's current board report"
                                .to_owned(),
                        ));
                    }
                }
            };

            if let Some(expected) = expected_sha.as_deref()
                && !expected.eq_ignore_ascii_case(&actual_sha)
            {
                return Err(BoardStoreError::Invalid(
                    "preview SHA-256 does not match board report".to_owned(),
                ));
            }

            ensure_private_non_symlink_dir(&self.root).map_err(BoardStoreError::Failed)?;
            ensure_private_non_symlink_dir(&self.previews_root())
                .map_err(BoardStoreError::Failed)?;
            let Some(machine_dir) = self.machine_previews_dir(machine_id) else {
                return Err(BoardStoreError::Invalid("invalid machine_id".to_owned()));
            };
            ensure_private_non_symlink_dir(&machine_dir).map_err(BoardStoreError::Failed)?;

            // Enforce per-machine count and total byte caps across existing previews.
            let target_path = machine_dir.join(file);
            if let Ok(meta) = fs::symlink_metadata(&target_path)
                && meta.file_type().is_symlink()
            {
                return Err(BoardStoreError::Failed(
                    "refusing to overwrite symlinked preview file".to_owned(),
                ));
            }

            let (file_count, total_bytes, existing_same) =
                inspect_machine_previews(&machine_dir, file, &actual_sha);
            if existing_same {
                return Ok(false);
            }
            if file_count >= MAX_PREVIEW_FILES_PER_MACHINE {
                return Err(BoardStoreError::Invalid(
                    "machine preview file count limit reached".to_owned(),
                ));
            }
            if total_bytes.saturating_add(bytes.len() as u64) > MAX_PREVIEW_BYTES_PER_MACHINE {
                return Err(BoardStoreError::Invalid(
                    "machine preview storage cap exceeded".to_owned(),
                ));
            }

            write_private(&target_path, bytes)
                .map_err(|e| BoardStoreError::Failed(e.to_string()))?;
        }
        self.bump_ui();
        Ok(true)
    }

    /// Reads a stored preview attachment safely (TOCTOU-free, symlink-refused, bounded).
    #[must_use]
    pub(crate) fn read_preview(
        &self,
        machine_id: &str,
        file: &str,
    ) -> Option<(Vec<u8>, &'static str)> {
        if !is_valid_machine_id(machine_id) {
            return None;
        }
        let (stem, ext) = parse_preview_filename(file)?;
        if is_symlink_or_not_dir(&self.root) || is_symlink_or_not_dir(&self.previews_root()) {
            return None;
        }
        let machine_dir = self.machine_previews_dir(machine_id)?;
        let bytes = read_attachment_bytes(&machine_dir, stem, ext)?;
        Some((bytes, preview_content_type(ext)))
    }

    /// Returns `true` when the verified preview file is present on disk for `machine_id`.
    #[must_use]
    pub(crate) fn has_preview(&self, machine_id: &str, file: &str) -> bool {
        if !is_valid_machine_id(machine_id) {
            return false;
        }
        let Some((stem, ext)) = parse_preview_filename(file) else {
            return false;
        };
        if is_symlink_or_not_dir(&self.root) || is_symlink_or_not_dir(&self.previews_root()) {
            return false;
        }
        self.machine_previews_dir(machine_id)
            .is_some_and(|dir| resolve_attachment_path(&dir, stem, ext).is_some())
    }

    /// Counts currently queued + claimed actions for a machine (for status badges).
    #[must_use]
    pub(crate) fn pending_action_count(&self, machine_id: &str) -> usize {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        let queued = state.pending.get(machine_id).map_or(0, Vec::len);
        let claimed = state
            .claimed
            .values()
            .filter(|l| l.machine_id == machine_id)
            .count();
        queued + claimed
    }

    /// Removes all preview files for `machine_id` not in `keep_names`.
    fn prune_machine_previews(&self, machine_id: &str, keep_names: &BTreeSet<String>) {
        let Some(machine_dir) = self.machine_previews_dir(machine_id) else {
            return;
        };
        if is_symlink_or_not_dir(&self.root)
            || is_symlink_or_not_dir(&self.previews_root())
            || is_symlink_or_not_dir(&machine_dir)
        {
            return;
        }
        let Ok(entries) = fs::read_dir(&machine_dir) else {
            return;
        };
        let mut remaining = 0usize;
        for entry in entries.flatten() {
            let name = entry.file_name();
            let Some(name_str) = name.to_str() else {
                continue;
            };
            if keep_names.contains(name_str) {
                remaining += 1;
                continue;
            }
            let path = entry.path();
            if let Ok(meta) = fs::symlink_metadata(&path)
                && (meta.is_file() || meta.file_type().is_symlink())
            {
                let _ = fs::remove_file(&path);
            }
        }
        if remaining == 0 && keep_names.is_empty() {
            let _ = fs::remove_dir(&machine_dir);
        }
    }

    fn compute_missing_previews(
        &self,
        machine_id: &str,
        referenced: &BTreeMap<String, Option<String>>,
    ) -> Vec<String> {
        let Some(machine_dir) = self.machine_previews_dir(machine_id) else {
            return Vec::new();
        };
        let mut missing = Vec::new();
        for (filename, expected_sha) in referenced.iter().take(MAX_PREVIEW_FILES_PER_MACHINE) {
            let Some((stem, ext)) = parse_preview_filename(filename) else {
                continue;
            };
            let present = match read_attachment_bytes(&machine_dir, stem, ext) {
                Some(bytes) => match expected_sha.as_deref() {
                    Some(sha) => sha256_hex(&bytes).eq_ignore_ascii_case(sha),
                    None => true,
                },
                None => false,
            };
            if !present {
                missing.push(filename.clone());
            }
        }
        missing
    }
}

impl BoardStore for HubBoardStore {
    fn upsert_report(&self, report: MachineBoardReport) -> Result<bool, BoardStoreError> {
        let remote_enabled = report.remote_actions_enabled;
        let received_at = crate::clients::now();
        let (changed, _) = self.ingest_report(report, received_at, remote_enabled)?;
        Ok(changed)
    }

    fn get_report(&self, machine_id: &str) -> Option<MachineBoardReport> {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state.reports.get(machine_id).map(|sr| sr.report.clone())
    }

    fn list_reports(&self) -> Vec<MachineBoardReport> {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state.reports.values().map(|sr| sr.report.clone()).collect()
    }

    fn remove_machine(&self, machine_id: &str) -> bool {
        let removed = {
            let _preview_guard = self
                .preview_io
                .lock()
                .unwrap_or_else(PoisonError::into_inner);
            let removed = {
                let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
                let mut removed = state.reports.remove(machine_id).is_some();
                if let Some(queue) = state.pending.remove(machine_id)
                    && !queue.is_empty()
                {
                    removed = true;
                }
                let claimed_before = state.claimed.len();
                state
                    .claimed
                    .retain(|_, lease| lease.machine_id != machine_id);
                if state.claimed.len() != claimed_before {
                    removed = true;
                }
                let results_before = state.recent_results.len();
                state
                    .recent_results
                    .retain(|(owner, _)| owner != machine_id);
                if state.recent_results.len() != results_before {
                    removed = true;
                }
                if removed {
                    self.persist_locked(&state);
                }
                removed
            };
            self.prune_machine_previews(machine_id, &BTreeSet::new());
            removed
        };
        if removed {
            self.bump_ui();
        }
        removed
    }

    fn enqueue_action(&self, req: BoardActionRequest) -> Result<(), BoardStoreError> {
        req.validate()?;

        {
            let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
            state
                .claimed
                .retain(|_, lease| lease.expires_at > req.created_at);
            for q in state.pending.values_mut() {
                q.retain(|existing| existing.expires_at > req.created_at);
            }

            let id_taken = state.claimed.contains_key(&req.id)
                || state
                    .pending
                    .values()
                    .any(|q| q.iter().any(|existing| existing.id == req.id))
                || state.recent_results.iter().any(|(_, res)| res.id == req.id);
            if id_taken {
                return Err(BoardStoreError::Conflict(req.id));
            }

            let queue = state
                .pending
                .entry(req.target_machine_id.clone())
                .or_default();
            if queue.len() >= MAX_PENDING_ACTIONS_PER_MACHINE {
                return Err(BoardStoreError::QueueFull(req.target_machine_id));
            }
            queue.push(req);
        }
        self.bump_ui();
        Ok(())
    }

    fn claim_actions(&self, machine_id: &str, now: u64) -> Vec<BoardActionRequest> {
        let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state.claimed.retain(|_, lease| lease.expires_at > now);

        let Some(queue) = state.pending.remove(machine_id) else {
            return Vec::new();
        };
        let active_claims = state
            .claimed
            .values()
            .filter(|lease| lease.machine_id == machine_id)
            .count();
        let mut remaining_slots = MAX_CLAIMED_ACTIONS_PER_MACHINE.saturating_sub(active_claims);

        let mut live = Vec::new();
        let mut deferred = Vec::new();
        for req in queue {
            if req.expires_at <= now {
                continue;
            }
            if remaining_slots > 0 {
                state.claimed.insert(
                    req.id.clone(),
                    ClaimedLease {
                        machine_id: machine_id.to_owned(),
                        expires_at: req.expires_at,
                    },
                );
                live.push(req);
                remaining_slots -= 1;
            } else {
                deferred.push(req);
            }
        }
        if !deferred.is_empty() {
            state.pending.insert(machine_id.to_owned(), deferred);
        }
        live
    }

    fn record_action_result(
        &self,
        machine_id: &str,
        mut result: BoardActionResult,
    ) -> Result<(), BoardStoreError> {
        if !is_valid_machine_id(machine_id) {
            return Err(BoardStoreError::Invalid("invalid machine_id".to_owned()));
        }
        if !is_valid_t3_id(&result.id) {
            return Err(BoardStoreError::Invalid("invalid action id".to_owned()));
        }

        {
            let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
            // CRITICAL SECURITY INVARIANT (REV-135b): Scope expired-lease pruning strictly
            // to the calling authenticated machine so one machine can never touch or prune
            // another machine's claimed leases.
            state.claimed.retain(|_, lease| {
                lease.machine_id != machine_id || lease.expires_at > result.finished_at
            });

            let owned = state.claimed.get(&result.id).is_some_and(|lease| {
                lease.machine_id == machine_id && lease.expires_at > result.finished_at
            });
            if !owned {
                return Err(BoardStoreError::NotClaimed {
                    action_id: result.id,
                    machine_id: machine_id.to_owned(),
                });
            }
            let _ = state.claimed.remove(&result.id);
            result.sanitize();
            state
                .recent_results
                .push_front((machine_id.to_owned(), result));
            while state.recent_results.len() > MAX_RECENT_RESULTS {
                let _ = state.recent_results.pop_back();
            }
            self.persist_locked(&state);
        }
        self.bump_ui();
        Ok(())
    }

    fn list_recent_results(&self, limit: usize) -> Vec<BoardActionResult> {
        if limit == 0 {
            return Vec::new();
        }
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state
            .recent_results
            .iter()
            .take(limit)
            .map(|(_, res)| res.clone())
            .collect()
    }
}

fn collect_referenced_previews(report: &MachineBoardReport) -> BTreeMap<String, Option<String>> {
    let mut out = BTreeMap::new();
    let mut insert = |p: &BoardPreviewRef| {
        if let Some(filename) = p.filename() {
            out.entry(filename)
                .and_modify(|sha: &mut Option<String>| {
                    if sha.is_none() {
                        sha.clone_from(&p.sha256);
                    }
                })
                .or_insert_with(|| p.sha256.clone());
        }
    };
    for need in &report.waiting_on_you {
        for p in &need.previews {
            insert(p);
        }
    }
    for thread in &report.threads {
        for p in &thread.previews {
            insert(p);
        }
    }
    out
}

fn ensure_private_non_symlink_dir(dir: &Path) -> Result<(), String> {
    if let Ok(meta) = fs::symlink_metadata(dir)
        && (meta.file_type().is_symlink() || !meta.is_dir())
    {
        return Err(format!(
            "refusing non-directory or symlink at {}",
            dir.display()
        ));
    }
    private_dir(dir).map_err(|e| format!("couldn't prepare {}: {e}", dir.display()))
}

fn is_symlink_or_not_dir(dir: &Path) -> bool {
    match fs::symlink_metadata(dir) {
        Ok(meta) => meta.file_type().is_symlink() || !meta.is_dir(),
        Err(_) => true,
    }
}

fn preview_max_bytes(ext: &str) -> u64 {
    if ext == "html" {
        MAX_HTML_PREVIEW_BYTES
    } else {
        MAX_IMAGE_PREVIEW_BYTES
    }
}

pub(crate) fn preview_content_type(ext: &str) -> &'static str {
    match ext {
        "html" => "text/html; charset=utf-8",
        "png" => "image/png",
        "jpg" | "jpeg" => "image/jpeg",
        "webp" => "image/webp",
        _ => "application/octet-stream",
    }
}

fn sha256_hex(bytes: &[u8]) -> String {
    let digest = Sha256::digest(bytes);
    digest.iter().fold(String::with_capacity(64), |mut out, b| {
        use std::fmt::Write as _;
        let _ = write!(out, "{b:02x}");
        out
    })
}

fn inspect_machine_previews(
    dir: &Path,
    incoming_file: &str,
    incoming_sha: &str,
) -> (usize, u64, bool) {
    let Ok(entries) = fs::read_dir(dir) else {
        return (0, 0, false);
    };
    let mut count = 0usize;
    let mut total_bytes = 0u64;
    let mut existing_same = false;
    for entry in entries.flatten() {
        let name = entry.file_name();
        let Some(name_str) = name.to_str() else {
            continue;
        };
        let path = entry.path();
        let Ok(meta) = fs::symlink_metadata(&path) else {
            continue;
        };
        if !meta.is_file() || meta.file_type().is_symlink() {
            continue;
        }
        if name_str == incoming_file {
            if let Some((stem, ext)) = parse_preview_filename(name_str)
                && let Some(existing_bytes) = read_attachment_bytes(dir, stem, ext)
                && sha256_hex(&existing_bytes).eq_ignore_ascii_case(incoming_sha)
            {
                existing_same = true;
            }
            continue;
        }
        count += 1;
        total_bytes = total_bytes.saturating_add(meta.len());
    }
    (count, total_bytes, existing_same)
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::{PermissionsExt as _, symlink};

    use mixtape_core::board::{
        BOARD_SCHEMA_VERSION, BlockerKind, BoardAction, BoardNeedItem, BoardPreviewRef, PreviewKind,
    };

    use super::*;

    fn sample_report(machine: &str, collected_at: u64, headline: &str) -> MachineBoardReport {
        MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: machine.to_owned(),
            machine_name: machine.to_owned(),
            collected_at,
            remote_actions_enabled: true,
            waiting_on_you: vec![BoardNeedItem {
                id: "n-1".into(),
                machine_id: machine.to_owned(),
                machine_name: machine.to_owned(),
                project_title: "mixtape".into(),
                thread_id: "t-1".into(),
                environment_id: None,
                headline: headline.to_owned(),
                context_snippet: "check this".into(),
                kind: BlockerKind::AssistantQuestion,
                choices: vec!["Ship".into()],
                can_reply_via_cli: true,
                workflow_run_id: None,
                workflow_wait_name: None,
                previews: vec![BoardPreviewRef {
                    attachment_id: "att_01".into(),
                    kind: PreviewKind::HtmlRender,
                    title: "Latency chart".into(),
                    mime_type: Some("text/html".into()),
                    height: Some(240),
                    sha256: Some(sha256_hex(b"<h1>Chart</h1>")),
                    size_bytes: Some(14),
                }],
                updated_at: "2026-12-11T12:00:00Z".into(),
                source_priority: 30,
            }],
            ..MachineBoardReport::default()
        }
    }

    #[test]
    fn ephemeral_store_uses_0700_0600_bumps_ui_events_only_on_semantic_change_and_prunes_previews()
    {
        let tmp = tempfile::tempdir().unwrap();
        let ui = UiEvents::new();
        let store = HubBoardStore::open(tmp.path())
            .unwrap()
            .with_ui_events(ui.clone());

        let board_dir = tmp.path().join("board");
        assert_eq!(
            fs::symlink_metadata(&board_dir)
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o700
        );

        let r1 = sample_report("laptop", 100, "Merge PR?");
        let (changed, missing) = store.ingest_report(r1.clone(), 1000, true).unwrap();
        assert!(changed);
        assert_eq!(missing, vec!["att_01.html"]);
        assert_eq!(ui.current(), 1);
        assert_eq!(
            fs::symlink_metadata(board_dir.join("state.json"))
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o600
        );

        // Heartbeat with identical content must NOT bump ui_events!
        let mut r1_hb = r1.clone();
        r1_hb.collected_at = 120;
        let (changed, missing) = store.ingest_report(r1_hb, 1020, true).unwrap();
        assert!(!changed);
        assert_eq!(missing, vec!["att_01.html"]);
        assert_eq!(ui.current(), 1);

        // Wrong SHA-256 preview upload is refused.
        assert!(matches!(
            store.store_preview("laptop", "att_01.html", b"<h1>Wrong</h1>"),
            Err(BoardStoreError::Invalid(_))
        ));

        // Matching SHA-256 preview upload succeeds with 0600 permissions and bumps ui_events.
        assert!(
            store
                .store_preview("laptop", "att_01.html", b"<h1>Chart</h1>")
                .unwrap()
        );
        assert_eq!(ui.current(), 2);
        let preview_file = board_dir.join("previews/laptop/att_01.html");
        assert_eq!(
            fs::symlink_metadata(&preview_file)
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o600
        );
        assert_eq!(
            store.read_preview("laptop", "att_01.html").unwrap(),
            (b"<h1>Chart</h1>".to_vec(), "text/html; charset=utf-8")
        );

        // Subsequent report with same preview sees zero missing previews.
        let mut r1_again = r1;
        r1_again.collected_at = 130;
        let (changed, missing) = store.ingest_report(r1_again, 1030, true).unwrap();
        assert!(!changed);
        assert_eq!(missing, Vec::<String>::new());

        // Report dropping the preview auto-prunes it from disk.
        let r2 = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: "laptop".into(),
            machine_name: "laptop".into(),
            collected_at: 200,
            ..MachineBoardReport::default()
        };
        let (changed, missing) = store.ingest_report(r2, 1100, true).unwrap();
        assert!(changed);
        assert_eq!(missing, Vec::<String>::new());
        assert!(!preview_file.exists());

        // Re-opening from disk restores ephemeral snapshot.
        let reopened = HubBoardStore::open(tmp.path()).unwrap();
        assert_eq!(reopened.list_reports().len(), 1);
    }

    #[test]
    fn refuses_symlinked_board_dir_and_isolates_action_leases_per_machine() {
        let tmp = tempfile::tempdir().unwrap();
        let real = tmp.path().join("real");
        fs::create_dir_all(&real).unwrap();
        symlink(&real, tmp.path().join("board")).unwrap();
        assert!(HubBoardStore::open(tmp.path()).is_err());

        let tmp2 = tempfile::tempdir().unwrap();
        let store = HubBoardStore::open(tmp2.path()).unwrap();
        let req = |id: &str, machine: &str| BoardActionRequest {
            id: id.to_owned(),
            target_machine_id: machine.to_owned(),
            action: BoardAction::ReplyThread {
                thread_id: "t-1".into(),
                message: "Proceed".into(),
            },
            created_at: 100,
            expires_at: 400,
        };
        store.enqueue_action(req("a1", "laptop")).unwrap();
        store.enqueue_action(req("a2", "desktop")).unwrap();
        assert_eq!(store.claim_actions("laptop", 150).len(), 1);
        assert_eq!(store.claim_actions("desktop", 150).len(), 1);

        // Laptop recording a result at t=9999 must NOT prune desktop's lease!
        assert!(matches!(
            store.record_action_result(
                "laptop",
                BoardActionResult {
                    id: "a1".into(),
                    ok: true,
                    message: "late".into(),
                    finished_at: 9999,
                }
            ),
            Err(BoardStoreError::NotClaimed { .. })
        ));
        store
            .record_action_result(
                "desktop",
                BoardActionResult {
                    id: "a2".into(),
                    ok: true,
                    message: "done".into(),
                    finished_at: 200,
                },
            )
            .unwrap();
    }

    #[test]
    fn concurrent_store_preview_never_exceeds_per_machine_file_cap() {
        use std::sync::{Arc, Barrier};

        let tmp = tempfile::tempdir().unwrap();
        let store = Arc::new(HubBoardStore::open(tmp.path()).unwrap());

        // Reference more than MAX_PREVIEW_FILES_PER_MACHINE unique previews across threads
        // (8 previews per thread × 10 threads = 80 unique files > 64 cap).
        let total_files = MAX_PREVIEW_FILES_PER_MACHINE + 16;
        let payload = b"<h1>ok</h1>";
        let sha = sha256_hex(payload);
        let mut threads = Vec::new();
        for chunk in 0..10usize {
            let mut previews = Vec::new();
            for j in 0..8usize {
                let idx = chunk * 8 + j;
                if idx >= total_files {
                    break;
                }
                previews.push(BoardPreviewRef {
                    attachment_id: format!("att_{idx:03}"),
                    kind: PreviewKind::HtmlRender,
                    title: format!("Preview {idx}"),
                    mime_type: Some("text/html".into()),
                    height: Some(200),
                    sha256: Some(sha.clone()),
                    size_bytes: Some(payload.len() as u64),
                });
            }
            threads.push(mixtape_core::board::BoardThread {
                thread_id: format!("t-{chunk}"),
                project_id: "p1".into(),
                title: format!("Thread {chunk}"),
                previews,
                ..mixtape_core::board::BoardThread::default()
            });
        }
        let report = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: "laptop".into(),
            machine_name: "laptop".into(),
            collected_at: 100,
            threads,
            ..MachineBoardReport::default()
        };
        store.ingest_report(report, 1000, false).unwrap();

        let workers = 8usize;
        let barrier = Arc::new(Barrier::new(workers));
        let mut handles = Vec::new();
        for w in 0..workers {
            let s = Arc::clone(&store);
            let b = Arc::clone(&barrier);
            handles.push(std::thread::spawn(move || {
                b.wait();
                let mut ok = 0usize;
                for idx in (w..total_files).step_by(workers) {
                    if s.store_preview("laptop", &format!("att_{idx:03}.html"), payload)
                        .is_ok()
                    {
                        ok += 1;
                    }
                }
                ok
            }));
        }
        let stored: usize = handles.into_iter().map(|h| h.join().unwrap()).sum();
        assert_eq!(stored, MAX_PREVIEW_FILES_PER_MACHINE);

        let on_disk = fs::read_dir(tmp.path().join("board/previews/laptop"))
            .unwrap()
            .filter_map(Result::ok)
            .count();
        assert_eq!(on_disk, MAX_PREVIEW_FILES_PER_MACHINE);
    }
}
