//! Hexagonal `BoardStore` port and pure in-memory [`MemoryBoardStore`] fake, mirroring
//! [`crate::cookies::port::CookieStore`] and [`crate::artifacts::port::ArtifactStore`].
//!
//! `mixtape-web` implements [`BoardStore`] for the hub; callers on async runtimes invoke
//! it via `spawn_blocking` or short critical sections, so every method is synchronous.

use std::collections::{BTreeMap, VecDeque};
use std::sync::{Mutex, PoisonError};

use thiserror::Error;

use super::model::{
    BoardActionRequest, BoardActionResult, BoardValidationError, MAX_CLAIMED_ACTIONS_PER_MACHINE,
    MAX_PENDING_ACTIONS_PER_MACHINE, MAX_RECENT_RESULTS, MachineBoardReport, is_valid_machine_id,
    is_valid_t3_id,
};

/// Why a [`BoardStore`] operation was refused or failed.
#[derive(Clone, Debug, PartialEq, Eq, Error)]
pub enum BoardStoreError {
    /// The input failed domain or schema validation.
    #[error("{0}")]
    Invalid(String),
    /// An action with this ID is already pending, claimed, or completed.
    #[error("action `{0}` already exists")]
    Conflict(String),
    /// The target machine's pending action queue is at capacity.
    #[error("action queue for machine `{0}` is full")]
    QueueFull(String),
    /// The action was never claimed by this machine (or was already completed/purged).
    #[error("action `{action_id}` is not claimed by machine `{machine_id}`")]
    NotClaimed {
        action_id: String,
        machine_id: String,
    },
    /// The underlying store failed.
    #[error("{0}")]
    Failed(String),
}

impl From<BoardValidationError> for BoardStoreError {
    fn from(e: BoardValidationError) -> Self {
        Self::Invalid(e.to_string())
    }
}

/// Live Work Board persistence and action-lease port.
pub trait BoardStore: Send + Sync + std::fmt::Debug {
    /// Stores or updates a machine's latest [`MachineBoardReport`].
    ///
    /// Returns `Ok(true)` when the stored board content changed, or `Ok(false)` when the
    /// report was deduplicated (identical content or stale `collected_at`).
    ///
    /// # Errors
    /// [`BoardStoreError::Invalid`] when the report envelope or identifiers fail validation,
    /// or [`BoardStoreError::Failed`] on storage failure.
    fn upsert_report(&self, report: MachineBoardReport) -> Result<bool, BoardStoreError>;

    /// Returns the latest sanitized report stored for `machine_id`, if any.
    fn get_report(&self, machine_id: &str) -> Option<MachineBoardReport>;

    /// Returns all stored machine reports in deterministic `machine_id` order.
    fn list_reports(&self) -> Vec<MachineBoardReport>;

    /// Purges all reports, pending/claimed actions, and recorded results for `machine_id`
    /// (called on machine unpair). Returns `true` if any state existed and was removed.
    fn remove_machine(&self, machine_id: &str) -> bool;

    /// Queues a validated, typed [`BoardActionRequest`] for its target machine.
    ///
    /// Callers must populate `req.created_at` with the current wall-clock Unix timestamp
    /// (seconds). Implementations use `req.created_at` both for TTL validation
    /// (`expires_at > created_at`) and to prune expired pending and claimed leases before
    /// enforcing per-machine capacity limits.
    ///
    /// # Errors
    /// [`BoardStoreError::Invalid`] if validation fails, [`BoardStoreError::Conflict`] on a
    /// duplicate action ID, [`BoardStoreError::QueueFull`] if the machine's queue is full,
    /// or [`BoardStoreError::Failed`] on storage failure.
    fn enqueue_action(&self, req: BoardActionRequest) -> Result<(), BoardStoreError>;

    /// Claims up to [`MAX_CLAIMED_ACTIONS_PER_MACHINE`] unexpired pending actions targeted at
    /// `machine_id` as of Unix timestamp `now`. Expired pending actions and expired claimed
    /// leases (`expires_at <= now`) are pruned without being returned. Claimed actions are
    /// leased once and never returned by subsequent claims; any unexpired pending actions
    /// beyond the active-claim cap remain queued for a later claim.
    fn claim_actions(&self, machine_id: &str, now: u64) -> Vec<BoardActionRequest>;

    /// Records the execution outcome for a previously claimed, unexpired action belonging to
    /// `machine_id`.
    ///
    /// # Errors
    /// [`BoardStoreError::Invalid`] for invalid IDs, [`BoardStoreError::NotClaimed`] if the
    /// action does not belong to `machine_id`, was not actively claimed, or its lease already
    /// expired (`result.finished_at >= expires_at`), or [`BoardStoreError::Failed`] on
    /// storage failure.
    fn record_action_result(
        &self,
        machine_id: &str,
        result: BoardActionResult,
    ) -> Result<(), BoardStoreError>;

    /// Returns up to `limit` most recent sanitized [`BoardActionResult`] records, newest
    /// first.
    fn list_recent_results(&self, limit: usize) -> Vec<BoardActionResult>;
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct ClaimedLease {
    machine_id: String,
    expires_at: u64,
}

#[derive(Debug, Default)]
struct MemoryState {
    reports: BTreeMap<String, MachineBoardReport>,
    pending: BTreeMap<String, Vec<BoardActionRequest>>,
    /// Maps `action_id -> ClaimedLease` for leased actions awaiting a result.
    claimed: BTreeMap<String, ClaimedLease>,
    /// Most recent results (newest at front), tagged with `machine_id` for unpair purge.
    recent_results: VecDeque<(String, BoardActionResult)>,
}

/// Pure, in-memory [`BoardStore`] fake (zero I/O) for unit and contract tests.
#[derive(Debug, Default)]
pub struct MemoryBoardStore {
    inner: Mutex<MemoryState>,
}

impl MemoryBoardStore {
    /// Creates an empty in-memory board store.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }
}

impl BoardStore for MemoryBoardStore {
    fn upsert_report(&self, mut report: MachineBoardReport) -> Result<bool, BoardStoreError> {
        report.validate_envelope()?;
        report.sanitize();
        report.validate()?;

        let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(existing) = state.reports.get_mut(&report.machine_id) {
            if report.collected_at < existing.collected_at {
                return Ok(false);
            }
            if existing.content_eq(&report) {
                existing.collected_at = report.collected_at;
                return Ok(false);
            }
        }
        state.reports.insert(report.machine_id.clone(), report);
        Ok(true)
    }

    fn get_report(&self, machine_id: &str) -> Option<MachineBoardReport> {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state.reports.get(machine_id).cloned()
    }

    fn list_reports(&self) -> Vec<MachineBoardReport> {
        let state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        state.reports.values().cloned().collect()
    }

    fn remove_machine(&self, machine_id: &str) -> bool {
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
        removed
    }

    fn enqueue_action(&self, req: BoardActionRequest) -> Result<(), BoardStoreError> {
        req.validate()?;

        let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        // `req.created_at` represents current wall-clock Unix time: prune expired leases
        // and expired pending actions before checking conflicts and capacity.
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

        let mut state = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        // Scope expired-lease pruning strictly to the calling machine so one machine can
        // never touch or expire another machine's claimed action leases.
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

#[cfg(test)]
mod tests {
    use super::*;
    use crate::board::model::{BOARD_SCHEMA_VERSION, BoardAction, BoardProject};

    fn sample_report(machine_id: &str, collected_at: u64, title: &str) -> MachineBoardReport {
        MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: machine_id.to_owned(),
            machine_name: machine_id.to_owned(),
            environment_id: Some(format!("env-{machine_id}")),
            collected_at,
            projects: vec![BoardProject {
                project_id: "p1".into(),
                title: title.into(),
                repo_name: "mixtape".into(),
                has_board_md: true,
            }],
            ..MachineBoardReport::default()
        }
    }

    fn sample_action(
        id: &str,
        machine_id: &str,
        created_at: u64,
        expires_at: u64,
    ) -> BoardActionRequest {
        BoardActionRequest {
            id: id.to_owned(),
            target_machine_id: machine_id.to_owned(),
            action: BoardAction::ReplyThread {
                thread_id: "thread-1".into(),
                message: "Proceed with Option A".into(),
            },
            created_at,
            expires_at,
        }
    }

    /// Reusable contract check over `&dyn BoardStore`: verifies dedupe, unpair purge,
    /// claim-once lease semantics, TTL expiry, and cross-machine isolation.
    fn assert_board_store_contract(store: &dyn BoardStore) {
        assert_report_dedupe_contract(store);
        assert_action_lease_and_purge_contract(store);
    }

    fn assert_report_dedupe_contract(store: &dyn BoardStore) {
        let r1 = sample_report("laptop", 100, "Mixtape");
        assert!(store.upsert_report(r1.clone()).unwrap());
        assert!(!store.upsert_report(r1).unwrap());

        // Heartbeat with newer `collected_at` and identical content deduplicates (`false`)
        // while freshening `collected_at`.
        let r1_heartbeat = sample_report("laptop", 120, "Mixtape");
        assert!(!store.upsert_report(r1_heartbeat).unwrap());
        assert_eq!(store.get_report("laptop").unwrap().collected_at, 120);

        // Stale out-of-order report is ignored (`false`).
        let r1_stale = sample_report("laptop", 110, "Stale Title");
        assert!(!store.upsert_report(r1_stale).unwrap());
        assert_eq!(
            store.get_report("laptop").unwrap().projects[0].title,
            "Mixtape"
        );

        // Actual content change updates and returns `true`.
        let r1_changed = sample_report("laptop", 130, "Mixtape v2");
        assert!(store.upsert_report(r1_changed).unwrap());
        assert_eq!(
            store.get_report("laptop").unwrap().projects[0].title,
            "Mixtape v2"
        );

        // Second machine reports cleanly; `list_reports` is deterministically sorted.
        assert!(
            store
                .upsert_report(sample_report("desktop", 100, "Docs"))
                .unwrap()
        );
        let ids: Vec<String> = store
            .list_reports()
            .into_iter()
            .map(|r| r.machine_id)
            .collect();
        assert_eq!(ids, vec!["desktop", "laptop"]);
    }

    fn assert_action_lease_and_purge_contract(store: &dyn BoardStore) {
        store
            .enqueue_action(sample_action("act-expired", "laptop", 100, 150))
            .unwrap();
        store
            .enqueue_action(sample_action("act-live", "laptop", 100, 300))
            .unwrap();
        store
            .enqueue_action(sample_action("act-desktop", "desktop", 100, 300))
            .unwrap();

        // Duplicate action ID refused.
        assert!(matches!(
            store.enqueue_action(sample_action("act-live", "laptop", 100, 300)),
            Err(BoardStoreError::Conflict(_))
        ));

        // Claiming at `now = 200` drops `act-expired`, returns only `act-live` for `laptop`.
        let claimed = store.claim_actions("laptop", 200);
        assert_eq!(claimed.len(), 1);
        assert_eq!(claimed[0].id, "act-live");

        // Claim-once: second claim returns empty.
        assert_eq!(
            store.claim_actions("laptop", 201),
            Vec::<BoardActionRequest>::new()
        );

        // Cross-machine isolation: `desktop` cannot record a result for `laptop`'s action.
        assert!(matches!(
            store.record_action_result(
                "desktop",
                BoardActionResult {
                    id: "act-live".into(),
                    ok: true,
                    message: "hijack".into(),
                    finished_at: 205,
                },
            ),
            Err(BoardStoreError::NotClaimed { .. })
        ));

        // `laptop` records result successfully; secrets in message are redacted.
        store
            .record_action_result(
                "laptop",
                BoardActionResult {
                    id: "act-live".into(),
                    ok: true,
                    message: "Done with ghp_1234567890abcdef1234567890abcdef".into(),
                    finished_at: 210,
                },
            )
            .unwrap();
        let results = store.list_recent_results(10);
        assert_eq!(results.len(), 1);
        assert_eq!(results[0].id, "act-live");
        assert!(!results[0].message.contains("ghp_"));

        // Double-recording the same action result is refused.
        assert!(matches!(
            store.record_action_result(
                "laptop",
                BoardActionResult {
                    id: "act-live".into(),
                    ok: true,
                    message: "duplicate".into(),
                    finished_at: 211,
                },
            ),
            Err(BoardStoreError::NotClaimed { .. })
        ));

        // Unpair purge (`remove_machine`) wipes laptop completely while leaving desktop intact.
        store
            .enqueue_action(sample_action("act-pending-purge", "laptop", 220, 400))
            .unwrap();
        assert!(store.remove_machine("laptop"));
        assert!(!store.remove_machine("laptop"));
        assert_eq!(store.get_report("laptop"), None);
        assert_eq!(
            store.claim_actions("laptop", 225),
            Vec::<BoardActionRequest>::new()
        );
        assert_eq!(
            store.list_recent_results(10),
            Vec::<BoardActionResult>::new()
        );

        // Desktop state was completely untouched.
        assert!(store.get_report("desktop").is_some());
        let desktop_claimed = store.claim_actions("desktop", 225);
        assert_eq!(desktop_claimed.len(), 1);
        assert_eq!(desktop_claimed[0].id, "act-desktop");
    }

    #[test]
    fn memory_board_store_satisfies_contract() {
        let store = MemoryBoardStore::new();
        assert_board_store_contract(&store);
    }

    #[test]
    fn memory_board_store_rejects_bad_schema_and_queue_overflow() {
        let store = MemoryBoardStore::new();
        let bad = MachineBoardReport {
            schema_version: 99,
            machine_id: "laptop".into(),
            ..MachineBoardReport::default()
        };
        assert!(matches!(
            store.upsert_report(bad),
            Err(BoardStoreError::Invalid(_))
        ));

        for i in 0..MAX_PENDING_ACTIONS_PER_MACHINE {
            store
                .enqueue_action(sample_action(&format!("a-{i}"), "laptop", 100, 500))
                .unwrap();
        }
        assert!(matches!(
            store.enqueue_action(sample_action("a-overflow", "laptop", 100, 500)),
            Err(BoardStoreError::QueueFull(_))
        ));
    }

    #[test]
    fn memory_board_store_prunes_expired_claimed_leases_and_caps_active_claims() {
        let store = MemoryBoardStore::new();

        // Expired claimed lease is rejected when result arrives at or after `expires_at`.
        store
            .enqueue_action(sample_action("act-exp", "laptop", 100, 200))
            .unwrap();
        let claimed = store.claim_actions("laptop", 150);
        assert_eq!(claimed.len(), 1);
        assert!(matches!(
            store.record_action_result(
                "laptop",
                BoardActionResult {
                    id: "act-exp".into(),
                    ok: true,
                    message: "too late".into(),
                    finished_at: 200,
                },
            ),
            Err(BoardStoreError::NotClaimed { .. })
        ));

        // Fill active claims to `MAX_CLAIMED_ACTIONS_PER_MACHINE`.
        for i in 0..MAX_CLAIMED_ACTIONS_PER_MACHINE {
            store
                .enqueue_action(sample_action(&format!("c-{i}"), "laptop", 250, 400))
                .unwrap();
        }
        let batch = store.claim_actions("laptop", 260);
        assert_eq!(batch.len(), MAX_CLAIMED_ACTIONS_PER_MACHINE);

        // Queue one more live action while active claims are at capacity: claim returns empty
        // and preserves the pending action until leases expire.
        store
            .enqueue_action(sample_action("c-extra", "laptop", 270, 600))
            .unwrap();
        assert_eq!(
            store.claim_actions("laptop", 280),
            Vec::<BoardActionRequest>::new()
        );

        // Once the earlier leases expire (`now = 450`), `claim_actions` prunes them and
        // hands out `c-extra`.
        let after_expiry = store.claim_actions("laptop", 450);
        assert_eq!(after_expiry.len(), 1);
        assert_eq!(after_expiry[0].id, "c-extra");
    }

    #[test]
    fn record_action_result_pruning_is_scoped_strictly_to_calling_machine() {
        let store = MemoryBoardStore::new();
        store
            .enqueue_action(sample_action("act-a", "laptop", 100, 300))
            .unwrap();
        store
            .enqueue_action(sample_action("act-b", "desktop", 100, 300))
            .unwrap();
        assert_eq!(store.claim_actions("laptop", 150).len(), 1);
        assert_eq!(store.claim_actions("desktop", 150).len(), 1);

        // Even if laptop sends a far-future finished_at, desktop's claimed lease must stay intact.
        assert!(matches!(
            store.record_action_result(
                "laptop",
                BoardActionResult {
                    id: "act-a".into(),
                    ok: true,
                    message: "late".into(),
                    finished_at: 9999,
                },
            ),
            Err(BoardStoreError::NotClaimed { .. })
        ));
        store
            .record_action_result(
                "desktop",
                BoardActionResult {
                    id: "act-b".into(),
                    ok: true,
                    message: "ok".into(),
                    finished_at: 200,
                },
            )
            .unwrap();
        assert_eq!(store.list_recent_results(5).len(), 1);
    }

    #[test]
    fn memory_board_store_rejects_oversized_report_cleanly() {
        use crate::board::model::{
            BlockerKind, BoardBlocker, BoardThread, MAX_BLOCKERS_PER_THREAD, MAX_CHOICE_BYTES,
            MAX_CHOICES, MAX_HEADLINE_BYTES, MAX_REPORT_BYTES, MAX_SNIPPET_BYTES,
        };

        let store = MemoryBoardStore::new();
        let big_blocker = BoardBlocker {
            kind: BlockerKind::AssistantQuestion,
            request_id: None,
            headline: "h".repeat(MAX_HEADLINE_BYTES),
            detail: Some("d".repeat(MAX_SNIPPET_BYTES)),
            choices: (0..MAX_CHOICES)
                .map(|_| "c".repeat(MAX_CHOICE_BYTES))
                .collect(),
            can_reply_via_cli: true,
            workflow_run_id: None,
            workflow_wait_name: None,
        };
        let oversized = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: "laptop".into(),
            machine_name: "Laptop".into(),
            collected_at: 100,
            threads: (0..32)
                .map(|i| BoardThread {
                    thread_id: format!("t-{i}"),
                    project_id: "p1".into(),
                    title: "Thread".into(),
                    blockers: vec![big_blocker.clone(); MAX_BLOCKERS_PER_THREAD],
                    ..BoardThread::default()
                })
                .collect(),
            ..MachineBoardReport::default()
        };
        assert!(oversized.estimated_bytes() > MAX_REPORT_BYTES);
        assert!(matches!(
            store.upsert_report(oversized),
            Err(BoardStoreError::Invalid(_))
        ));
        assert_eq!(store.get_report("laptop"), None);
    }
}
