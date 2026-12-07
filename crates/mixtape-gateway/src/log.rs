//! The gateway's use log: which machine called which tool on which server, when, and
//! whether it was let through. Never arguments, results or keys. Kept in
//! `<state>/gateway-log.jsonl` (0600), at most [`KEEP`] entries.
//!
//! A use is in memory (and on the MCP page) at once; a background writer puts it on disk
//! behind the request, so a call never waits on the file. While the writer is behind,
//! repeats of one refusal are folded into one entry (`times`), and past [`MAX_QUEUE`]
//! waiting entries a use isn't queued but counted: the next write adds an entry that says
//! how many uses went unwritten. Nothing is dropped unsaid. What is waiting is written
//! when the gateway goes ([`UseLog::flush`]).

use std::collections::VecDeque;
use std::io::Write as _;
use std::os::unix::fs::OpenOptionsExt as _;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

use serde::{Deserialize, Serialize};

/// Entries kept; the file is cut back to this many once it holds twice as many.
pub const KEEP: usize = 500;

/// Entries waiting for the writer at most; past it uses are only counted.
pub const MAX_QUEUE: usize = 2 * KEEP;

/// Crockford base32 alphabet (no ambiguous i/l/o/u) for short `call_...` references.
const CALL_REF_ALPHABET: &[u8; 32] = b"0123456789abcdefghjkmnpqrstvwxyz";

/// Generates a short unique call reference such as `call_9f2a7k3m1x4p8q`.
#[must_use]
pub fn new_call_ref() -> String {
    let raw = *uuid::Uuid::new_v4().as_bytes();
    let mut out = String::with_capacity(5 + 14);
    out.push_str("call_");
    for b in &raw[..14] {
        out.push(char::from(CALL_REF_ALPHABET[usize::from(b & 31)]));
    }
    out
}

/// Whether `text` looks like an exact `call_...` reference.
#[must_use]
pub fn is_call_ref(text: &str) -> bool {
    let Some(rest) = text.trim().strip_prefix("call_") else {
        return false;
    };
    rest.len() == 14 && rest.bytes().all(|b| CALL_REF_ALPHABET.contains(&b))
}

/// Structured outcome for one gateway activity entry.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Verdict {
    #[default]
    Allowed,
    Denied,
    ApprovalPending,
    Approved,
    Declined,
    Error,
}

impl Verdict {
    #[must_use]
    pub const fn slug(self) -> &'static str {
        match self {
            Self::Allowed => "allowed",
            Self::Denied => "denied",
            Self::ApprovalPending => "approval_pending",
            Self::Approved => "approved",
            Self::Declined => "declined",
            Self::Error => "error",
        }
    }

    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Allowed => "Allowed",
            Self::Denied => "Denied",
            Self::ApprovalPending => "Needs approval",
            Self::Approved => "Approved",
            Self::Declined => "Declined",
            Self::Error => "Error",
        }
    }

    #[must_use]
    pub fn from_slug(s: &str) -> Option<Self> {
        match s {
            "allowed" => Some(Self::Allowed),
            "denied" => Some(Self::Denied),
            "approval_pending" => Some(Self::ApprovalPending),
            "approved" => Some(Self::Approved),
            "declined" => Some(Self::Declined),
            "error" => Some(Self::Error),
            _ => None,
        }
    }
}

/// Filter parameters for [`UseLog::query`].
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct LogFilter {
    /// Substring query or exact `call_...` reference (exact ref ignores other filters).
    pub q: Option<String>,
    pub server: Option<String>,
    pub machine: Option<String>,
    pub verdict: Option<Verdict>,
    pub limit: usize,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Entry {
    /// Unix seconds.
    pub at: u64,
    pub machine: String,
    pub server: String,
    /// The tool called, or what was asked for when there is no tool (`tools/list`).
    pub tool: String,
    pub allowed: bool,
    /// Why it was refused, in a few words; empty when allowed.
    pub reason: String,
    /// The same refusal this many times in a row, folded while the writer was behind;
    /// `at` is the last.
    #[serde(default = "one", skip_serializing_if = "is_one")]
    pub times: u32,
    /// Short call reference (`call_...`) returned on failures and approvals.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub call_ref: String,
    /// Structured verdict (`allowed`, `denied`, `approval_pending`, `approved`, `declined`, `error`).
    #[serde(default)]
    pub verdict: Option<Verdict>,
    /// Upstream round-trip duration in milliseconds, when measured.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub duration_ms: Option<u64>,
    /// Upstream HTTP status code, when applicable.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub http_status: Option<u16>,
}

impl Entry {
    /// Effective verdict, falling back cleanly for entries written before `verdict` existed.
    #[must_use]
    pub fn effective_verdict(&self) -> Verdict {
        self.verdict.unwrap_or(if self.allowed {
            Verdict::Allowed
        } else {
            Verdict::Denied
        })
    }
}

const fn one() -> u32 {
    1
}

#[allow(clippy::trivially_copy_pass_by_ref)] // serde's skip_serializing_if passes a reference
const fn is_one(n: &u32) -> bool {
    *n == 1
}

impl Entry {
    /// The same refusal as `other`: one entry may stand for both.
    fn repeats(&self, other: &Self) -> bool {
        !self.allowed
            && !other.allowed
            && self.machine == other.machine
            && self.server == other.server
            && self.tool == other.tool
            && self.reason == other.reason
    }
}

#[derive(Debug)]
pub struct UseLog {
    inner: Arc<Inner>,
}

#[derive(Debug)]
struct Inner {
    path: PathBuf,
    state: Mutex<State>,
    /// Held across each write of the file.
    writing: Mutex<()>,
}

#[derive(Debug, Default)]
struct State {
    /// The newest [`KEEP`] entries, for the page.
    entries: VecDeque<Entry>,
    /// Lines in the file.
    on_disk: usize,
    /// Entries not yet written, oldest first.
    queue: Vec<Entry>,
    /// Uses neither queued nor written since the last write said so.
    unwritten: u64,
    /// A background write is due.
    scheduled: bool,
}

impl State {
    fn remember(&mut self, entry: Entry) {
        self.entries.push_back(entry);
        while self.entries.len() > KEEP {
            self.entries.pop_front();
        }
    }
}

/// Text from a request, made safe to store: no control characters, bounded length.
#[must_use]
pub fn clean(text: &str, max: usize) -> String {
    text.chars()
        .filter(|c| {
            !c.is_control()
                && !matches!(c, '\u{061C}' | '\u{200B}'..='\u{200F}' | '\u{202A}'..='\u{202E}' | '\u{2060}'..='\u{2069}' | '\u{FEFF}')
        })
        .take(max)
        .collect()
}

impl UseLog {
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let path = state_dir.join("gateway-log.jsonl");
        let lines: Vec<Entry> = std::fs::read_to_string(&path)
            .unwrap_or_default()
            .lines()
            .filter_map(|l| serde_json::from_str(l).ok())
            .collect();
        let on_disk = lines.len();
        let skip = lines.len().saturating_sub(KEEP);
        Self {
            inner: Arc::new(Inner {
                path,
                state: Mutex::new(State {
                    entries: lines.into_iter().skip(skip).collect(),
                    on_disk,
                    ..State::default()
                }),
                writing: Mutex::new(()),
            }),
        }
    }

    /// Records one use: in memory at once, on disk behind it.
    pub fn record(&self, entry: Entry) {
        let start = {
            let mut guard = self.inner.state();
            let st = &mut *guard;
            let folded = match (st.queue.last_mut(), st.entries.back_mut()) {
                // Only an entry not yet written is folded into, so the file and the page agree.
                (Some(last), Some(shown)) if last.repeats(&entry) && *shown == *last => {
                    last.times = last.times.saturating_add(1);
                    last.at = entry.at;
                    *shown = last.clone();
                    true
                }
                _ => false,
            };
            if !folded {
                if st.queue.len() < MAX_QUEUE {
                    st.queue.push(entry.clone());
                } else {
                    st.unwritten += 1;
                }
                st.remember(entry);
            }
            !std::mem::replace(&mut st.scheduled, true)
        };
        if start {
            let inner = Arc::clone(&self.inner);
            match tokio::runtime::Handle::try_current() {
                Ok(rt) => drop(rt.spawn_blocking(move || inner.flush())),
                Err(_) => inner.flush(),
            }
        }
    }

    /// Writes whatever is waiting, now. The gateway calls it as it goes.
    pub fn flush(&self) {
        self.inner.flush();
    }

    /// The newest `n` entries, newest first.
    #[must_use]
    pub fn recent(&self, n: usize) -> Vec<Entry> {
        self.inner
            .state()
            .entries
            .iter()
            .rev()
            .take(n)
            .cloned()
            .collect()
    }

    /// Queries entries newest first. An exact `call_...` reference ignores all other filters.
    #[must_use]
    pub fn query(&self, filter: &LogFilter) -> Vec<Entry> {
        let limit = if filter.limit == 0 {
            100
        } else {
            filter.limit.min(KEEP)
        };
        let q = filter.q.as_deref().map(str::trim).filter(|s| !s.is_empty());
        let state = self.inner.state();
        if let Some(exact) = q.filter(|s| is_call_ref(s)) {
            return state
                .entries
                .iter()
                .rev()
                .filter(|e| e.call_ref.eq_ignore_ascii_case(exact))
                .take(limit)
                .cloned()
                .collect();
        }
        let q_lower = q.map(str::to_ascii_lowercase);
        state
            .entries
            .iter()
            .rev()
            .filter(|e| {
                if let Some(sv) = filter.server.as_deref().filter(|s| !s.is_empty())
                    && !e.server.eq_ignore_ascii_case(sv)
                {
                    return false;
                }
                if let Some(mc) = filter.machine.as_deref().filter(|s| !s.is_empty())
                    && !e.machine.eq_ignore_ascii_case(mc)
                {
                    return false;
                }
                if let Some(v) = filter.verdict
                    && e.effective_verdict() != v
                {
                    return false;
                }
                if let Some(needle) = &q_lower {
                    let hay = [
                        e.call_ref.as_str(),
                        e.server.as_str(),
                        e.tool.as_str(),
                        e.machine.as_str(),
                        e.reason.as_str(),
                    ];
                    if !hay.iter().any(|h| h.to_ascii_lowercase().contains(needle)) {
                        return false;
                    }
                }
                true
            })
            .take(limit)
            .cloned()
            .collect()
    }
}

impl Drop for UseLog {
    fn drop(&mut self) {
        self.flush();
    }
}

impl Inner {
    fn state(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Writes the queue until it is empty, one batch at a time, then marks no write due.
    fn flush(&self) {
        let _writing = self.writing.lock().unwrap_or_else(PoisonError::into_inner);
        loop {
            let (batch, all) = {
                let mut st = self.state();
                if st.queue.is_empty() && st.unwritten == 0 {
                    st.scheduled = false;
                    return;
                }
                let mut batch = std::mem::take(&mut st.queue);
                let unwritten = std::mem::take(&mut st.unwritten);
                if unwritten > 0 {
                    tracing::warn!("the gateway log fell behind: {unwritten} uses not written");
                    let note = Entry {
                        at: crate::tokens::now(),
                        machine: String::new(),
                        server: String::new(),
                        tool: String::new(),
                        allowed: false,
                        reason: format!("{unwritten} uses not logged: the log fell behind"),
                        times: 1,
                        call_ref: String::new(),
                        verdict: Some(Verdict::Error),
                        duration_ms: None,
                        http_status: None,
                    };
                    batch.push(note.clone());
                    st.remember(note);
                }
                // Past twice KEEP lines the file is rewritten from memory, which holds
                // everything in the batch too.
                let all = (st.on_disk + batch.len() >= 2 * KEEP).then(|| st.entries.clone());
                (batch, all)
            };
            let written = match &all {
                Some(all) => self.rewrite(all).map(|()| all.len()),
                None => self.append(&batch).map(|()| batch.len()),
            };
            let mut st = self.state();
            match written {
                Ok(n) if all.is_some() => st.on_disk = n,
                Ok(n) => st.on_disk += n,
                Err(e) => {
                    tracing::warn!("couldn't write the gateway log: {e}");
                    st.unwritten += u64::try_from(batch.len()).unwrap_or(u64::MAX);
                    st.scheduled = false;
                    return;
                }
            }
        }
    }

    fn open_append(&self) -> std::io::Result<std::fs::File> {
        if let Some(dir) = self.path.parent() {
            std::fs::create_dir_all(dir)?;
        }
        std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .mode(0o600)
            .open(&self.path)
    }

    fn lines<'a>(entries: impl IntoIterator<Item = &'a Entry>) -> std::io::Result<Vec<u8>> {
        let mut out = Vec::new();
        for e in entries {
            out.extend(serde_json::to_vec(e).map_err(std::io::Error::other)?);
            out.push(b'\n');
        }
        Ok(out)
    }

    fn append(&self, batch: &[Entry]) -> std::io::Result<()> {
        self.open_append()?.write_all(&Self::lines(batch)?)
    }

    fn rewrite(&self, entries: &VecDeque<Entry>) -> std::io::Result<()> {
        mixtape_fs::atomic::write_private(&self.path, &Self::lines(entries)?)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn entry(i: usize) -> Entry {
        Entry {
            at: i as u64,
            machine: "laptop".into(),
            server: "search".into(),
            tool: format!("t{i}"),
            allowed: true,
            reason: String::new(),
            times: 1,
            call_ref: String::new(),
            verdict: Some(Verdict::Allowed),
            duration_ms: None,
            http_status: None,
        }
    }

    #[test]
    fn the_log_is_bounded_and_survives_a_restart() {
        let tmp = tempfile::tempdir().unwrap();
        let log = UseLog::open(tmp.path());
        for i in 0..(3 * KEEP) {
            log.record(entry(i));
        }
        let recent = log.recent(3);
        assert_eq!(recent[0].tool, format!("t{}", 3 * KEEP - 1));
        let lines = std::fs::read_to_string(tmp.path().join("gateway-log.jsonl"))
            .unwrap()
            .lines()
            .count();
        assert!(lines < 2 * KEEP, "{lines} lines on disk");
        let again = UseLog::open(tmp.path());
        assert_eq!(again.recent(KEEP + 10).len(), KEEP);
        assert_eq!(again.recent(1), log.recent(1));
    }

    fn lines_on_disk(dir: &Path) -> Vec<Entry> {
        std::fs::read_to_string(dir.join("gateway-log.jsonl"))
            .unwrap()
            .lines()
            .map(|l| serde_json::from_str(l).unwrap())
            .collect()
    }

    /// While the writer is behind (here: held), repeats of a refusal fold into one entry,
    /// past the queue's bound uses are counted, and the next write says how many went
    /// unwritten. Nothing waits on the file, and nothing goes unsaid.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_flood_while_the_writer_is_behind_is_folded_and_counted() {
        let tmp = tempfile::tempdir().unwrap();
        let log = UseLog::open(tmp.path());
        let held = log.inner.writing.lock().unwrap();
        let refused = |i: u64| Entry {
            at: i,
            allowed: false,
            reason: "unknown or revoked token".into(),
            machine: "unknown".into(),
            ..entry(0)
        };
        for i in 0..5000 {
            log.record(refused(i));
        }
        assert_eq!(log.recent(2).len(), 1, "one entry for the repeats");
        assert_eq!(log.recent(1)[0].times, 5000);
        drop(held);
        settle(&log).await;
        let disk = lines_on_disk(tmp.path());
        assert_eq!(disk.len(), 1);
        assert_eq!((disk[0].times, disk[0].at), (5000, 4999));

        let held = log.inner.writing.lock().unwrap();
        for i in 0..(MAX_QUEUE + 8) {
            log.record(entry(i));
        }
        drop(held);
        settle(&log).await;
        let disk = lines_on_disk(tmp.path());
        let note = disk.last().unwrap();
        assert_eq!(
            note.reason, "8 uses not logged: the log fell behind",
            "{note:?}"
        );
        assert_eq!(log.recent(1)[0], *note);
        assert_eq!(disk.len(), KEEP, "and the file is still cut back");
    }

    async fn settle(log: &UseLog) {
        for _ in 0..200 {
            let done = {
                let st = log.inner.state();
                st.queue.is_empty() && !st.scheduled
            };
            if done {
                return;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
        panic!("the writer never caught up");
    }

    #[test]
    fn what_is_waiting_is_written_when_the_log_goes() {
        let tmp = tempfile::tempdir().unwrap();
        let log = UseLog::open(tmp.path());
        log.inner.state().scheduled = true; // as if a write were due, but none runs
        log.record(entry(1));
        assert!(!tmp.path().join("gateway-log.jsonl").exists());
        drop(log);
        assert_eq!(lines_on_disk(tmp.path()), [entry(1)]);
    }

    #[test]
    fn stored_text_is_cleaned() {
        assert_eq!(clean("a\nb\x1b[31mc", 5), "ab[31");
        assert_eq!(clean("ab\u{202E}cd", 10), "abcd");
    }
}
