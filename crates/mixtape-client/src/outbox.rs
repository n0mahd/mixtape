//! Proposals waiting to reach the hub (Local Mixtape works offline): one 0600 file each in
//! `~/.local/state/mixtape-client/outbox/`, sent from the page or by the next `mixtaped run`.
//! The hub knows each by the machine's key, so sending one twice makes one proposal.
//!
//! A proposal the hub answers "not now" for (a server error, too many requests) waits
//! its own turn ([`Backoff`]: 1, 5, 15, then 60 minutes) inside `mixtaped daemon`, so one
//! stuck note doesn't hold up the others or cost a request every pass. The waits live in
//! memory only: a manual `mixtaped run`, or the Local Mixtape page, tries every one.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

use mixtape_core::proposal::{NewProposal, Status};
use serde::{Deserialize, Serialize};

use crate::config::Config;
use crate::fsx;
use crate::http::{self, ProposalError};

/// One queued proposal and, when the hub refused it, why.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Queued {
    pub proposal: NewProposal,
    /// Seconds since the Unix epoch.
    pub queued: u64,
    /// The hub refused it for good; it stays here until the person removes it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub refused: Option<String>,
}

/// What a flush came to.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Flushed {
    pub sent: Vec<Status>,
    pub refused: Vec<(String, String)>,
    /// Why the rest are still waiting (the hub unreachable), once.
    pub later: Option<String>,
}

fn file(dir: &Path, key: &str) -> PathBuf {
    dir.join(format!("{key}.json"))
}

/// A proposal's key must be its file name too: 32 lowercase hex digits.
fn plain_key(key: &str) -> bool {
    key.len() == 32
        && key
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

/// Puts a proposal in the queue.
///
/// # Errors
/// Its key isn't plain, or the file couldn't be written.
pub fn queue(dir: &Path, proposal: NewProposal, now: u64) -> Result<(), String> {
    if !plain_key(&proposal.key) {
        return Err("a proposal's key must be 32 lowercase hex digits".to_owned());
    }
    let q = Queued {
        proposal,
        queued: now,
        refused: None,
    };
    let bytes = serde_json::to_vec(&q).map_err(|e| e.to_string())?;
    fsx::write_private(&file(dir, &q.proposal.key), &bytes)
        .map_err(|e| format!("can't keep the proposal: {e}"))
}

/// Everything queued, oldest first.
#[must_use]
pub fn list(dir: &Path) -> Vec<Queued> {
    let mut out: Vec<Queued> = std::fs::read_dir(dir)
        .into_iter()
        .flatten()
        .flatten()
        .filter(|e| {
            e.file_name()
                .to_str()
                .and_then(|n| n.strip_suffix(".json"))
                .is_some_and(plain_key)
        })
        .filter_map(|e| std::fs::read(e.path()).ok())
        .filter_map(|b| serde_json::from_slice(&b).ok())
        .collect();
    out.sort_by_key(|q: &Queued| q.queued);
    out
}

/// Takes a proposal out of the queue.
pub fn remove(dir: &Path, key: &str) {
    if plain_key(key) {
        let _ = std::fs::remove_file(file(dir, key));
    }
}

/// How long a proposal the hub couldn't take waits before it is tried again, by how many
/// times in a row it couldn't: 1, 5, 15, then 60 minutes.
const WAITS: [Duration; 4] = [
    Duration::from_mins(1),
    Duration::from_mins(5),
    Duration::from_mins(15),
    Duration::from_mins(60),
];

/// When each proposal the hub couldn't take may be tried again, kept in memory by
/// `mixtaped daemon` between its passes.
#[derive(Clone, Debug, Default)]
pub struct Backoff {
    /// By proposal key: times in a row the hub couldn't take it, and when it may go next.
    waiting: BTreeMap<String, (u32, Instant)>,
}

impl Backoff {
    /// Whether the proposal `key` waits at `now`.
    #[must_use]
    pub fn waits(&self, key: &str, now: Instant) -> bool {
        self.waiting.get(key).is_some_and(|(_, at)| *at > now)
    }

    /// The hub couldn't take `key` at `now`: it waits longer than last time.
    pub fn failed(&mut self, key: &str, now: Instant) {
        let tries = self.waiting.get(key).map_or(0, |(n, _)| *n);
        let wait = WAITS[usize::try_from(tries)
            .unwrap_or(usize::MAX)
            .min(WAITS.len() - 1)];
        self.waiting
            .insert(key.to_owned(), (tries.saturating_add(1), now + wait));
    }

    /// `key` went (or is gone): it waits no more.
    pub fn done(&mut self, key: &str) {
        self.waiting.remove(key);
    }

    /// The hub is back after it couldn't be reached: every proposal is tried again.
    pub fn hub_back(&mut self) {
        self.waiting.clear();
    }

    /// How many proposals wait.
    #[must_use]
    pub fn len(&self) -> usize {
        self.waiting.len()
    }

    /// Whether none waits.
    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.waiting.is_empty()
    }
}

/// Sends every queued proposal the hub hasn't refused, oldest first; stops at the first
/// that must wait because the hub can't be reached, so the order holds. One the hub
/// answers "not now" for is passed over this time.
#[must_use]
pub fn flush(dir: &Path, config: &Config) -> Flushed {
    flush_with(dir, config, &mut Backoff::default(), Instant::now())
}

/// [`flush`], passing over the proposals `backoff` says still wait at `now`, and making
/// each the hub couldn't take wait longer ([`Backoff`]).
#[must_use]
pub fn flush_with(dir: &Path, config: &Config, backoff: &mut Backoff, now: Instant) -> Flushed {
    let mut out = Flushed::default();
    let queued = list(dir);
    // Forget waits for proposals no longer queued.
    backoff
        .waiting
        .retain(|k, _| queued.iter().any(|q| q.proposal.key == *k));
    for mut q in queued.into_iter().filter(|q| q.refused.is_none()) {
        if backoff.waits(&q.proposal.key, now) {
            continue;
        }
        match http::send_proposal(&config.hub, &config.token, &q.proposal) {
            Ok(status) => {
                backoff.done(&q.proposal.key);
                remove(dir, &q.proposal.key);
                out.sent.push(status);
            }
            Err(ProposalError::Refused(why)) => {
                backoff.done(&q.proposal.key);
                q.refused = Some(why.clone());
                if let Ok(bytes) = serde_json::to_vec(&q) {
                    let _ = fsx::write_private(&file(dir, &q.proposal.key), &bytes);
                }
                out.refused.push((q.proposal.name.clone(), why));
            }
            Err(ProposalError::Busy(why)) => {
                backoff.failed(&q.proposal.key, now);
                out.later.get_or_insert(why);
            }
            Err(ProposalError::Later(why)) => {
                out.later = Some(why);
                break;
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_proposal_the_hub_cannot_take_waits_longer_each_time_then_an_hour() {
        let t0 = Instant::now();
        let mut b = Backoff::default();
        assert!(!b.waits("a", t0));
        let mut at = t0;
        let mut waited = Vec::new();
        for _ in 0..6 {
            b.failed("a", at);
            let free = (1..=120)
                .map(|m| at + Duration::from_mins(m))
                .find(|t| !b.waits("a", *t))
                .unwrap();
            waited.push((free - at).as_secs() / 60);
            assert!(b.waits("a", free.checked_sub(Duration::from_secs(1)).unwrap()));
            at = free;
        }
        assert_eq!(waited, [1, 5, 15, 60, 60, 60]);
        assert!(!b.waits("b", t0), "each proposal waits on its own");
        b.done("a");
        assert!(!b.waits("a", t0), "sent: no more waiting");
        b.failed("a", t0);
        b.failed("b", t0);
        assert_eq!(b.len(), 2);
        b.hub_back();
        assert!(b.is_empty() && !b.waits("a", t0) && !b.waits("b", t0));
    }
}
