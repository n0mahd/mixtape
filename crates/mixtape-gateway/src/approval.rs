//! Passkey-backed human approval workflow for sensitive MCP tool calls.
//!
//! When a gateway tool call hits a server's `approve_tools` or `approve_destructive` rule,
//! the invocation pauses in memory (15-minute TTL, never written to disk) and returns an
//! `apr_...` request ID plus an approval URL on the hub (`/mcp/approve/<id>`). Once the
//! signed-in owner approves it in the hub browser, the originating machine can execute the
//! exact saved call once via `resume`.

use std::collections::BTreeMap;
use std::sync::{Mutex, PoisonError};

use serde::{Deserialize, Serialize};
use serde_json::Value;

/// Pending approvals expire after 15 minutes.
pub const APPROVAL_TTL_SECS: u64 = 15 * 60;

/// Cap pending approvals in memory so a rogue caller can't exhaust RAM.
const MAX_PENDING: usize = 256;

const ALPHABET: &[u8; 32] = b"0123456789abcdefghjkmnpqrstvwxyz";

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ApprovalState {
    Pending,
    Approved,
    Declined,
    Consumed,
}

impl ApprovalState {
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Pending => "Waiting for review",
            Self::Approved => "Approved",
            Self::Declined => "Declined",
            Self::Consumed => "Completed",
        }
    }
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct PendingApproval {
    pub id: String,
    pub call_ref: String,
    pub machine: String,
    pub server: String,
    pub tool: String,
    pub arguments: Value,
    pub created_at: u64,
    pub expires_at: u64,
    pub state: ApprovalState,
    pub decided_at: Option<u64>,
}

#[derive(Debug, PartialEq, Eq, thiserror::Error)]
pub enum ResumeError {
    #[error("No approval request with that ID (it may have expired).")]
    NotFound,
    #[error("That approval request belongs to another machine.")]
    WrongMachine,
    #[error("That approval request expired before it was resumed.")]
    Expired,
    #[error("That tool call is still waiting for owner approval on the hub.")]
    StillPending,
    #[error("The owner declined that tool call.")]
    Declined,
    #[error("That approval was already used.")]
    AlreadyConsumed,
}

#[derive(Debug, Default)]
pub struct ApprovalStore {
    items: Mutex<BTreeMap<String, PendingApproval>>,
}

impl ApprovalStore {
    fn new_id() -> String {
        let raw = *uuid::Uuid::new_v4().as_bytes();
        let mut out = String::with_capacity(4 + 16);
        out.push_str("apr_");
        for b in raw {
            out.push(char::from(ALPHABET[usize::from(b & 31)]));
        }
        out
    }

    fn prune_locked(map: &mut BTreeMap<String, PendingApproval>, now: u64) {
        map.retain(|_, v| v.expires_at > now);
        while map.len() >= MAX_PENDING {
            if let Some(oldest) = map
                .iter()
                .min_by_key(|(_, v)| v.created_at)
                .map(|(k, _)| k.clone())
            {
                map.remove(&oldest);
            } else {
                break;
            }
        }
    }

    pub fn create(
        &self,
        call_ref: String,
        machine: &str,
        server: &str,
        tool: &str,
        arguments: Value,
    ) -> PendingApproval {
        let now = crate::tokens::now();
        let item = PendingApproval {
            id: Self::new_id(),
            call_ref,
            machine: crate::log::clean(machine, 64),
            server: crate::log::clean(server, 64),
            tool: crate::log::clean(tool, 128),
            arguments,
            created_at: now,
            expires_at: now + APPROVAL_TTL_SECS,
            state: ApprovalState::Pending,
            decided_at: None,
        };
        let mut map = self.items.lock().unwrap_or_else(PoisonError::into_inner);
        Self::prune_locked(&mut map, now);
        map.insert(item.id.clone(), item.clone());
        item
    }

    #[must_use]
    pub fn get(&self, id: &str) -> Option<PendingApproval> {
        let now = crate::tokens::now();
        let mut map = self.items.lock().unwrap_or_else(PoisonError::into_inner);
        Self::prune_locked(&mut map, now);
        map.get(id).cloned()
    }

    #[must_use]
    pub fn list_pending(&self) -> Vec<PendingApproval> {
        let now = crate::tokens::now();
        let mut map = self.items.lock().unwrap_or_else(PoisonError::into_inner);
        Self::prune_locked(&mut map, now);
        let mut out: Vec<_> = map
            .values()
            .filter(|v| v.state == ApprovalState::Pending)
            .cloned()
            .collect();
        out.sort_by_key(|a| std::cmp::Reverse(a.created_at));
        out
    }

    /// Marks a pending approval as Approved or Declined.
    ///
    /// # Errors
    /// If the request doesn't exist, expired, or was already decided.
    pub fn decide(&self, id: &str, approve: bool) -> Result<PendingApproval, &'static str> {
        let now = crate::tokens::now();
        let mut map = self.items.lock().unwrap_or_else(PoisonError::into_inner);
        Self::prune_locked(&mut map, now);
        let Some(item) = map.get_mut(id) else {
            return Err("That approval request wasn't found or has expired.");
        };
        if item.state != ApprovalState::Pending {
            return Err("That approval request was already answered.");
        }
        item.state = if approve {
            ApprovalState::Approved
        } else {
            ApprovalState::Declined
        };
        item.decided_at = Some(now);
        Ok(item.clone())
    }

    /// Atomically consumes an Approved request for the originating machine.
    ///
    /// # Errors
    /// Returns the reason the request cannot be resumed.
    pub fn consume_for_machine(
        &self,
        id: &str,
        machine: &str,
    ) -> Result<PendingApproval, ResumeError> {
        let now = crate::tokens::now();
        let mut map = self.items.lock().unwrap_or_else(PoisonError::into_inner);
        let Some(item) = map.get_mut(id) else {
            return Err(ResumeError::NotFound);
        };
        if item.machine != machine {
            return Err(ResumeError::WrongMachine);
        }
        if item.expires_at <= now {
            map.remove(id);
            return Err(ResumeError::Expired);
        }
        match item.state {
            ApprovalState::Pending => Err(ResumeError::StillPending),
            ApprovalState::Declined => Err(ResumeError::Declined),
            ApprovalState::Consumed => Err(ResumeError::AlreadyConsumed),
            ApprovalState::Approved => {
                item.state = ApprovalState::Consumed;
                Ok(item.clone())
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn approval_is_single_use_and_bound_to_requesting_machine() {
        let store = ApprovalStore::default();
        let req = store.create(
            "call_0123456789abcd".into(),
            "laptop",
            "github",
            "delete_repo",
            serde_json::json!({ "repo": "demo" }),
        );
        assert!(req.id.starts_with("apr_"));
        assert_eq!(store.list_pending().len(), 1);
        assert_eq!(
            store.consume_for_machine(&req.id, "laptop").unwrap_err(),
            ResumeError::StillPending
        );
        assert_eq!(
            store.consume_for_machine(&req.id, "other").unwrap_err(),
            ResumeError::WrongMachine
        );

        let approved = store.decide(&req.id, true).unwrap();
        assert_eq!(approved.state, ApprovalState::Approved);
        assert!(store.list_pending().is_empty());

        let consumed = store.consume_for_machine(&req.id, "laptop").unwrap();
        assert_eq!(consumed.tool, "delete_repo");
        assert_eq!(
            store.consume_for_machine(&req.id, "laptop").unwrap_err(),
            ResumeError::AlreadyConsumed
        );
    }

    #[test]
    fn declined_approval_cannot_be_resumed() {
        let store = ApprovalStore::default();
        let req = store.create(
            "call_0123456789abcd".into(),
            "laptop",
            "mail",
            "send",
            Value::Null,
        );
        store.decide(&req.id, false).unwrap();
        assert_eq!(
            store.consume_for_machine(&req.id, "laptop").unwrap_err(),
            ResumeError::Declined
        );
    }
}
