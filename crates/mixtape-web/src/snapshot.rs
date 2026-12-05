//! The hub's reads of the store, shared between requests and cut into slices, so a page
//! pays only for what it shows (decision "Parallel content scanner, sliced snapshot cache,
//! and non-blocking gateway I/O"):
//!
//! - **catalog**: everything in the store ([`mixtape_fs::load_catalog_with`]): the built-in
//!   MCP server reads only this;
//! - **projects**: the projects for the scope picker, which the page frame needs;
//! - **machine**: this machine's agent folders and its count of skills outside Mixtape,
//!   for the Machines page (polled every 10 seconds);
//! - **full**: the [`Snapshot`] the other pages read: the catalog slice, the agent
//!   folders, the library index and everything outside Mixtape.
//!
//! Each slice is read at most once at a time: requests that arrive meanwhile wait for that
//! read rather than start their own, and nothing holds a lock while it reads. A slice is
//! kept for [`TTL`]. Saves through Mixtape call [`Slices::invalidate`], which only bumps a
//! generation number: a slice read before the bump is never served after it, and a read
//! that began before it never replaces one begun after, so a save followed by a page shows
//! the save. A slice past its TTL but of the current generation is served as it is while a
//! fresh read runs in the background. The watcher ([`Slices::watch`]) bumps the generation
//! when anything the slices read changes on disk, checking every [`WATCH_EVERY`], so a
//! change made outside Mixtape shows within about that long.
//!
//! None of this feeds what is sent or signed: building an update, the check before sending
//! and delegation scope read pinned commits from git (`mixtape_fs::review`).

use std::future::Future;
use std::pin::Pin;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, OnceLock, PoisonError, RwLock};
use std::time::{Duration, Instant};

use mixtape_core::catalog::Catalog;
use mixtape_core::distribution::{HarnessView, ProjectView};
use mixtape_fs::Sources;
use mixtape_fs::read_cache::ReadCache;

use crate::views::Snapshot;

/// How long one read of a slice serves requests before a fresh one is started.
pub(crate) const TTL: Duration = Duration::from_secs(3);

/// How often the watcher looks for changes on disk.
pub(crate) const WATCH_EVERY: Duration = Duration::from_secs(2);

/// A slice as read, with the generation it was read at.
struct Entry<T> {
    generation: u64,
    at: Instant,
    value: Arc<T>,
}

impl<T> Clone for Entry<T> {
    fn clone(&self) -> Self {
        Self {
            generation: self.generation,
            at: self.at,
            value: Arc::clone(&self.value),
        }
    }
}

/// How a slice is read: a future that reads it, made again for each read. None when the
/// read failed (the request that waited for it fails; nothing is kept).
pub(crate) type Read<T> =
    Arc<dyn Fn() -> Pin<Box<dyn Future<Output = Option<T>> + Send>> + Send + Sync>;

/// One slice: its last read, and the lock a read holds so only one runs at a time. The
/// lock on `current` is held only to clone or replace an `Arc`, never across a read.
pub(crate) struct Slot<T> {
    current: Arc<RwLock<Option<Entry<T>>>>,
    reading: Arc<tokio::sync::Mutex<()>>,
    ttl: Duration,
}

impl<T> std::fmt::Debug for Slot<T> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Slot").finish_non_exhaustive()
    }
}

impl<T> Default for Slot<T> {
    fn default() -> Self {
        Self::with_ttl(TTL)
    }
}

impl<T> Slot<T> {
    fn with_ttl(ttl: Duration) -> Self {
        Self {
            current: Arc::new(RwLock::new(None)),
            reading: Arc::new(tokio::sync::Mutex::new(())),
            ttl,
        }
    }

    fn entry(&self) -> Option<Entry<T>> {
        self.current
            .read()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    /// The last read, whatever its generation or age.
    pub(crate) fn peek(&self) -> Option<Arc<T>> {
        self.entry().map(|e| e.value)
    }
}

/// Keeps `value`, read at `generation`, unless a read begun at a later generation is
/// already kept.
fn keep<T>(current: &RwLock<Option<Entry<T>>>, generation: u64, value: Arc<T>) {
    let mut current = current.write().unwrap_or_else(PoisonError::into_inner);
    if current.as_ref().is_none_or(|c| c.generation <= generation) {
        *current = Some(Entry {
            generation,
            at: Instant::now(),
            value,
        });
    }
}

impl<T: Send + Sync + 'static> Slot<T> {
    /// The slice, read with `read` when none of the current generation is kept. Past its
    /// TTL it is served while a fresh read runs in the background.
    pub(crate) async fn get(&self, generation: &Arc<AtomicU64>, read: Read<T>) -> Option<Arc<T>> {
        let asked_at = generation.load(Ordering::SeqCst);
        if let Some(e) = self.entry()
            && e.generation == asked_at
        {
            if e.at.elapsed() >= self.ttl {
                self.refresh_behind(generation, read);
            }
            return Some(e.value);
        }
        let _reading = self.reading.lock().await;
        // Another request may have read it while this one waited.
        if let Some(e) = self.entry()
            && e.generation >= asked_at
        {
            return Some(e.value);
        }
        let read_at = generation.load(Ordering::SeqCst);
        let value = Arc::new(read().await?);
        keep(&self.current, read_at, Arc::clone(&value));
        Some(value)
    }

    /// Reads the slice again in the background, unless a read of it is already running.
    fn refresh_behind(&self, generation: &Arc<AtomicU64>, read: Read<T>) {
        let Ok(reading) = Arc::clone(&self.reading).try_lock_owned() else {
            return;
        };
        let current = Arc::clone(&self.current);
        let generation = Arc::clone(generation);
        tokio::spawn(async move {
            let _reading = reading;
            let read_at = generation.load(Ordering::SeqCst);
            if let Some(value) = read().await {
                keep(&current, read_at, Arc::new(value));
            }
        });
    }
}

/// A page's frame: what the header needs of the store.
#[derive(Clone, Debug, Default)]
pub(crate) struct Frame {
    pub projects: Arc<Vec<ProjectView>>,
    /// Problems in the last catalog read, if there has been one (the dot by the hub's name).
    pub problems: usize,
}

/// What the Machines page shows of this machine.
#[derive(Debug, Default)]
pub(crate) struct MachineFacts {
    pub harnesses: Vec<HarnessView>,
    /// Skills outside Mixtape the owner hasn't chosen to keep.
    pub outside_skills: usize,
}

/// The full snapshot, and the Instructions pages' facts, read on first use with it and
/// dropped with it.
#[derive(Debug)]
pub(crate) struct Full {
    pub snap: Arc<Snapshot>,
    pub instructions: crate::instructions_manage::FactsSlot,
}

/// Every slice, the generation, and what the reads remember between them.
#[derive(Debug, Default)]
pub(crate) struct Slices {
    pub(crate) generation: Arc<AtomicU64>,
    /// Scanner answers and folder fingerprints, kept across reads ([`ReadCache`]).
    pub(crate) cache: Arc<ReadCache>,
    pub(crate) catalog: Slot<Catalog>,
    pub(crate) projects: Slot<Vec<ProjectView>>,
    pub(crate) machine: Slot<MachineFacts>,
    pub(crate) full: Slot<Full>,
    /// Page answers that cost git runs, kept while their key holds ([`Memo`]).
    pub(crate) waiting: Memo<Option<crate::distribute::Waiting>>,
    pub(crate) unsent: Memo<Option<crate::distribute::Waiting>>,
    watching: OnceLock<()>,
}

impl Slices {
    pub(crate) fn generation(&self) -> u64 {
        self.generation.load(Ordering::SeqCst)
    }

    /// Marks every slice out of date at once, without waiting for anything: the next
    /// request reads afresh, and a read already running can't put back what it read.
    pub(crate) fn invalidate(&self) {
        self.generation.fetch_add(1, Ordering::SeqCst);
    }

    /// Starts the watcher once (the first read does): every [`WATCH_EVERY`] it takes a
    /// fingerprint of what the slices read ([`mixtape_fs::read_cache::store_fingerprint`],
    /// with `extra` paths) and bumps the generation when it changes. It holds only a weak
    /// reference, so it ends with the hub's state.
    pub(crate) fn watch(self: &Arc<Self>, sources: &Arc<Sources>, extra: Vec<std::path::PathBuf>) {
        if self.watching.set(()).is_err() {
            return;
        }
        let Ok(runtime) = tokio::runtime::Handle::try_current() else {
            return;
        };
        let this = Arc::downgrade(self);
        let sources = Arc::clone(sources);
        let extra = Arc::new(extra);
        runtime.spawn(async move {
            let mut last: Option<u64> = None;
            loop {
                let (s, x) = (Arc::clone(&sources), Arc::clone(&extra));
                let print = tokio::task::spawn_blocking(move || {
                    mixtape_fs::read_cache::store_fingerprint(&s, &x)
                })
                .await
                .ok();
                let Some(slices) = this.upgrade() else {
                    return;
                };
                if let Some(print) = print {
                    if last.is_some_and(|l| l != print) {
                        slices.invalidate();
                    }
                    last = Some(print);
                }
                drop(slices);
                tokio::time::sleep(WATCH_EVERY).await;
            }
        });
    }
}

/// One answer kept for as long as its key holds: the generation, and whatever else it
/// depends on that a save doesn't bump (the releases folder's stat, say). It is also
/// dropped after [`Memo::MAX_AGE`], in case something it reads changed out of sight.
#[derive(Debug)]
pub(crate) struct Memo<T> {
    kept: std::sync::Mutex<Option<(MemoKey, Instant, T)>>,
}

impl<T> Default for Memo<T> {
    fn default() -> Self {
        Self {
            kept: std::sync::Mutex::new(None),
        }
    }
}

/// What a [`Memo`]'s answer depends on.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct MemoKey {
    pub generation: u64,
    pub releases: Option<mixtape_fs::read_cache::PathKey>,
    /// The repos' refs ([`mixtape_fs::read_cache::git_fingerprint`]).
    pub repos: u64,
}

impl<T: Clone> Memo<T> {
    pub(crate) const MAX_AGE: Duration = Duration::from_secs(60);

    pub(crate) fn get(&self, key: &MemoKey) -> Option<T> {
        let kept = self.kept.lock().unwrap_or_else(PoisonError::into_inner);
        kept.as_ref()
            .filter(|(k, at, _)| k == key && at.elapsed() < Self::MAX_AGE)
            .map(|(_, _, v)| v.clone())
    }

    pub(crate) fn keep(&self, key: MemoKey, value: T) {
        *self.kept.lock().unwrap_or_else(PoisonError::into_inner) =
            Some((key, Instant::now(), value));
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::AtomicUsize;

    use super::*;

    /// A read that takes `pause` and answers how many reads came before it.
    fn counting(reads: &Arc<AtomicUsize>, pause: Duration) -> Read<usize> {
        let reads = Arc::clone(reads);
        Arc::new(move || {
            let reads = Arc::clone(&reads);
            Box::pin(async move {
                tokio::time::sleep(pause).await;
                Some(reads.fetch_add(1, Ordering::SeqCst))
            })
        })
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn requests_that_arrive_during_a_read_share_it() {
        let slot: Arc<Slot<usize>> = Arc::new(Slot::default());
        let generation = Arc::new(AtomicU64::new(0));
        let reads = Arc::new(AtomicUsize::new(0));
        let read = counting(&reads, Duration::from_millis(100));
        let waiting: Vec<_> = (0..10)
            .map(|_| {
                let (slot, generation, read) = (
                    Arc::clone(&slot),
                    Arc::clone(&generation),
                    Arc::clone(&read),
                );
                tokio::spawn(async move { *slot.get(&generation, read).await.unwrap() })
            })
            .collect();
        for w in waiting {
            assert_eq!(w.await.unwrap(), 0);
        }
        assert_eq!(reads.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn a_save_is_seen_by_the_very_next_request() {
        let slot: Slot<usize> = Slot::default();
        let generation = Arc::new(AtomicU64::new(0));
        let reads = Arc::new(AtomicUsize::new(0));
        let read = counting(&reads, Duration::ZERO);
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 0);
        // Within the TTL the read is shared…
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 0);
        // …but not across a save.
        generation.fetch_add(1, Ordering::SeqCst);
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 1);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn a_read_begun_before_a_save_never_answers_after_it() {
        let slot: Arc<Slot<usize>> = Arc::new(Slot::default());
        let generation = Arc::new(AtomicU64::new(0));
        let reads = Arc::new(AtomicUsize::new(0));
        let read = counting(&reads, Duration::from_millis(150));
        let early = {
            let (slot, generation, read) = (
                Arc::clone(&slot),
                Arc::clone(&generation),
                Arc::clone(&read),
            );
            tokio::spawn(async move { *slot.get(&generation, read).await.unwrap() })
        };
        tokio::time::sleep(Duration::from_millis(30)).await;
        // A save lands while the first read runs.
        generation.fetch_add(1, Ordering::SeqCst);
        assert_eq!(early.await.unwrap(), 0);
        // The read from before the save isn't served after it.
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 1);
        // And an older read finishing late can't replace a newer one.
        keep(&slot.current, 0, Arc::new(99));
        assert_eq!(*slot.peek().unwrap(), 1);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn past_its_ttl_a_slice_is_served_while_it_is_read_again() {
        let slot: Slot<usize> = Slot::with_ttl(Duration::from_millis(50));
        let generation = Arc::new(AtomicU64::new(0));
        let reads = Arc::new(AtomicUsize::new(0));
        let read = counting(&reads, Duration::from_millis(100));
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 0);
        tokio::time::sleep(Duration::from_millis(80)).await;
        // Expired: answered at once with what is kept, and read again behind.
        let t = Instant::now();
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 0);
        assert!(t.elapsed() < Duration::from_millis(50));
        // Only one read behind, however many requests see it expired.
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 0);
        tokio::time::sleep(Duration::from_millis(200)).await;
        assert_eq!(*slot.get(&generation, Arc::clone(&read)).await.unwrap(), 1);
        assert_eq!(reads.load(Ordering::SeqCst), 2);
    }

    /// The brief's rule: Settings, Machines and its polled list show nothing of the store
    /// but the header, so they never read the catalog, the library or anything outside
    /// Mixtape; the next full page does, and sees a save made in between.
    #[tokio::test]
    async fn the_light_pages_never_read_the_catalog() {
        use crate::distribute::tests::{SendHub, call};
        let hub = SendHub::new();
        for path in ["/settings", "/machines", "/machines/list"] {
            let (status, body) = call(&hub.app, hub.get(path)).await;
            assert_eq!(status, axum::http::StatusCode::OK, "{path}: {body}");
        }
        let slices = &hub.state.slices;
        assert!(slices.catalog.peek().is_none(), "the catalog was read");
        assert!(slices.full.peek().is_none(), "the full snapshot was read");
        assert!(slices.machine.peek().is_some() && slices.projects.peek().is_some());

        let (_, before) = call(&hub.app, hub.get("/memory")).await;
        assert!(!before.contains("fresh-note"), "{before}");
        std::fs::create_dir_all(hub.knowledge.join("memory")).unwrap();
        std::fs::write(
            hub.knowledge.join("memory/fresh-note.md"),
            "---\nname: fresh-note\ndescription: Saved just now\nmetadata:\n  type: project\n---\nBody\n",
        )
        .unwrap();
        hub.state.invalidate().await;
        let (_, after) = call(&hub.app, hub.get("/memory")).await;
        assert!(after.contains("fresh-note"), "{after}");
    }

    #[test]
    fn a_memo_holds_only_for_its_key() {
        let m: Memo<u32> = Memo::default();
        let key = MemoKey {
            generation: 3,
            releases: None,
            repos: 1,
        };
        assert_eq!(m.get(&key), None);
        m.keep(key.clone(), 7);
        assert_eq!(m.get(&key), Some(7));
        let later = MemoKey {
            generation: 4,
            releases: None,
            repos: 1,
        };
        assert_eq!(m.get(&later), None);
        let moved = MemoKey { repos: 2, ..key };
        assert_eq!(m.get(&moved), None);
    }
}
