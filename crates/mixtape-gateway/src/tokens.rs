//! Gateway tokens: one per paired client (mixtaped on a machine and account), separate
//! from its mixtaped token, kept only as a SHA-256 hash in `<state>/gateway-tokens.json`
//! (0600). An agent sends it as `Authorization: Bearer atg_…`.
//!
//! Revoking keeps the record, marked revoked, so the machine can't simply ask for a new
//! one: it gets one again only after it is paired again (a new client).
//!
//! Issuing, revoking and unpairing are saved (and synced) before they return. A token's
//! `last_used` stamp, which changes on use, is kept in memory at once and written behind
//! the request ([`GatewayTokens::flush`]), so checking a token never waits on the disk.
//! Every write takes one lock first and copies the list under it, so a later write never
//! puts back what an earlier one changed.

use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

/// Every gateway token starts with this, so it is recognisable in a config or a scanner.
pub const PREFIX: &str = "atg_";

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct Record {
    /// The paired client's id.
    pub client: String,
    pub machine: String,
    pub user: String,
    /// None once revoked.
    token_hash: Option<String>,
    /// Unix seconds.
    pub issued: u64,
    pub last_used: Option<u64>,
    pub revoked: Option<u64>,
}

impl Record {
    #[must_use]
    pub fn active(&self) -> bool {
        self.token_hash.is_some() && self.revoked.is_none()
    }
}

/// What the hub holds for one client's gateway token, as mixtaped is told it (the hash
/// only, which is all the hub keeps and opens nothing).
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Held {
    /// A live token whose SHA-256 (hex) is this.
    Active(String),
    /// The owner revoked it; the client gets no other until it is paired again.
    Revoked,
    /// No record: never issued, or lost with the hub's state.
    Nothing,
}

impl Held {
    /// The `X-Mixtape-Gateway` header's value.
    #[must_use]
    pub fn header(&self) -> String {
        match self {
            Self::Active(hash) => format!("sha256:{hash}"),
            Self::Revoked => "revoked".to_owned(),
            Self::Nothing => "none".to_owned(),
        }
    }
}

/// SHA-256 (hex) of a gateway token, as the hub keeps it.
#[must_use]
pub fn token_hash(token: &str) -> String {
    hash(token)
}

/// Why a token wasn't issued.
#[derive(Debug, PartialEq, Eq)]
pub enum IssueError {
    /// The owner revoked this client's token; pair the machine again to get one.
    Revoked,
    Save(String),
}

#[derive(Debug)]
pub struct GatewayTokens {
    inner: Arc<Inner>,
    /// The file is there but can't be read: every token is refused and none is issued,
    /// rather than starting from an empty list.
    unreadable: bool,
}

#[derive(Debug)]
struct Inner {
    path: PathBuf,
    list: Mutex<Vec<Record>>,
    /// Held across each write of the file, taken before `list`.
    writing: Mutex<()>,
    /// A `last_used` stamp changed and isn't on disk yet.
    dirty: AtomicBool,
}

const LAST_USED_EVERY: u64 = 60;

#[must_use]
pub fn now() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn hash(token: &str) -> String {
    Sha256::digest(token.as_bytes())
        .iter()
        .fold(String::with_capacity(64), |mut s, b| {
            use std::fmt::Write as _;
            let _ = write!(s, "{b:02x}");
            s
        })
}

/// Compares without stopping at the first difference.
fn same(a: &str, b: &str) -> bool {
    a.len() == b.len()
        && a.bytes()
            .zip(b.bytes())
            .fold(0u8, |acc, (x, y)| acc | (x ^ y))
            == 0
}

fn fresh_token() -> String {
    format!(
        "{PREFIX}{}{}",
        uuid::Uuid::new_v4().simple(),
        uuid::Uuid::new_v4().simple()
    )
}

impl GatewayTokens {
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let path = state_dir.join("gateway-tokens.json");
        let (list, unreadable) = match std::fs::read(&path) {
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => (Vec::new(), false),
            Err(_) => (Vec::new(), true),
            Ok(b) => match serde_json::from_slice(&b) {
                Ok(list) => (list, false),
                Err(_) => (Vec::new(), true),
            },
        };
        if unreadable {
            tracing::warn!(
                "gateway-tokens.json can't be read, so the gateway refuses every token until it is fixed"
            );
        }
        Self {
            inner: Arc::new(Inner {
                path,
                list: Mutex::new(list),
                writing: Mutex::new(()),
                dirty: AtomicBool::new(false),
            }),
            unreadable,
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Vec<Record>> {
        self.inner.lock()
    }

    /// Writes a changed `last_used` stamp, if any. Called behind requests, and when the
    /// gateway goes; a no-op when nothing changed.
    ///
    /// # Errors
    /// If the list can't be saved (the stamp is tried again on the next flush).
    pub fn flush(&self) -> Result<(), String> {
        self.inner.flush()
    }

    /// Runs `change` on the list and saves it before returning, under the write lock.
    fn change<T>(&self, change: impl FnOnce(&mut Vec<Record>) -> (T, bool)) -> Result<T, String> {
        let _writing = self.inner.writing();
        let mut list = self.lock();
        let (answer, save) = change(&mut list);
        if save {
            // This write carries every stamp too.
            self.inner.dirty.store(false, Ordering::SeqCst);
            if let Err(e) = self.inner.save(&list) {
                self.inner.dirty.store(true, Ordering::SeqCst);
                return Err(e);
            }
        }
        Ok(answer)
    }
}

impl Inner {
    fn lock(&self) -> std::sync::MutexGuard<'_, Vec<Record>> {
        self.list
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn writing(&self) -> std::sync::MutexGuard<'_, ()> {
        self.writing
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn flush(&self) -> Result<(), String> {
        let _writing = self.writing();
        if !self.dirty.swap(false, Ordering::SeqCst) {
            return Ok(());
        }
        let list = self.lock().clone();
        self.save(&list).inspect_err(|_| {
            self.dirty.store(true, Ordering::SeqCst);
        })
    }

    fn save(&self, list: &[Record]) -> Result<(), String> {
        use std::io::Write as _;
        use std::os::unix::fs::OpenOptionsExt as _;
        if let Some(dir) = self.path.parent() {
            std::fs::create_dir_all(dir).map_err(|e| e.to_string())?;
        }
        let bytes = serde_json::to_vec_pretty(list).map_err(|e| e.to_string())?;
        let tmp = self.path.with_extension("json.tmp");
        let mut f = std::fs::OpenOptions::new()
            .write(true)
            .create(true)
            .truncate(true)
            .mode(0o600)
            .open(&tmp)
            .map_err(|e| e.to_string())?;
        f.write_all(&bytes)
            .and_then(|()| f.sync_all())
            .map_err(|e| e.to_string())?;
        std::fs::rename(&tmp, &self.path).map_err(|e| e.to_string())
    }
}

impl GatewayTokens {
    /// A new token for `client`, replacing any earlier one (which stops working). Returns
    /// the raw token, which is never stored.
    ///
    /// # Errors
    /// [`IssueError::Revoked`] if the owner revoked this client's token.
    pub fn issue(&self, client: &str, machine: &str, user: &str) -> Result<String, IssueError> {
        if self.unreadable {
            return Err(IssueError::Save(
                "gateway-tokens.json can't be read".to_owned(),
            ));
        }
        let token = fresh_token();
        let issued = self
            .change(|list| {
                if let Some(r) = list.iter_mut().find(|r| r.client == client) {
                    if r.revoked.is_some() {
                        return (Err(IssueError::Revoked), false);
                    }
                    r.token_hash = Some(hash(&token));
                    r.issued = now();
                } else {
                    list.push(Record {
                        client: client.to_owned(),
                        machine: machine.to_owned(),
                        user: user.to_owned(),
                        token_hash: Some(hash(&token)),
                        issued: now(),
                        last_used: None,
                        revoked: None,
                    });
                }
                (Ok(()), true)
            })
            .map_err(IssueError::Save)?;
        issued.map(|()| token)
    }

    /// The live record behind a raw token.
    #[must_use]
    pub fn authenticate(&self, token: &str) -> Option<Record> {
        if self.unreadable {
            return None;
        }
        let body = token.strip_prefix(PREFIX)?;
        if body.len() != 64 || !body.bytes().all(|b| b.is_ascii_hexdigit()) {
            return None;
        }
        let h = hash(token);
        let mut list = self.lock();
        let found = list.iter_mut().find(|r| {
            r.revoked.is_none() && r.token_hash.as_deref().is_some_and(|t| same(t, &h))
        })?;
        let t = now();
        if found
            .last_used
            .is_none_or(|u| t.saturating_sub(u) >= LAST_USED_EVERY)
        {
            found.last_used = Some(t);
            let record = found.clone();
            drop(list);
            self.flush_behind();
            return Some(record);
        }
        Some(found.clone())
    }

    /// Marks a stamp to write, and starts a write in the background unless one is due.
    /// Outside a runtime it writes at once.
    fn flush_behind(&self) {
        if self.inner.dirty.swap(true, Ordering::SeqCst) {
            return;
        }
        let inner = Arc::clone(&self.inner);
        let write = move || {
            if let Err(e) = inner.flush() {
                tracing::warn!("couldn't save when gateway tokens were last used: {e}");
            }
        };
        match tokio::runtime::Handle::try_current() {
            Ok(rt) => drop(rt.spawn_blocking(write)),
            Err(_) => write(),
        }
    }

    /// Revokes `client`'s token at once. Returns whether there was a live one.
    ///
    /// # Errors
    /// If the list can't be saved.
    pub fn revoke(&self, client: &str) -> Result<bool, String> {
        self.change(|list| {
            let Some(r) = list.iter_mut().find(|r| r.client == client && r.active()) else {
                return (false, false);
            };
            r.token_hash = None;
            r.revoked = Some(now());
            (true, true)
        })
    }

    /// Drops every record whose client is not in `paired` (unpaired or removed machines),
    /// so their tokens stop working. Returns how many went.
    ///
    /// # Errors
    /// If the list can't be saved.
    pub fn keep_only(&self, paired: &[String]) -> Result<usize, String> {
        self.change(|list| {
            let before = list.len();
            list.retain(|r| paired.contains(&r.client));
            let gone = before - list.len();
            (gone, gone > 0)
        })
    }

    #[must_use]
    pub fn list(&self) -> Vec<Record> {
        self.lock().clone()
    }

    /// What the hub holds for `client`'s token; None when the file can't be read, so
    /// nothing is said rather than something wrong.
    #[must_use]
    pub fn held(&self, client: &str) -> Option<Held> {
        if self.unreadable {
            return None;
        }
        let list = self.lock();
        Some(match list.iter().find(|r| r.client == client) {
            None => Held::Nothing,
            Some(r) if r.revoked.is_some() => Held::Revoked,
            Some(r) => r.token_hash.clone().map_or(Held::Nothing, Held::Active),
        })
    }
}

impl Drop for GatewayTokens {
    /// The last stamps go to disk with the gateway.
    fn drop(&mut self) {
        if let Err(e) = self.flush() {
            tracing::warn!("couldn't save when gateway tokens were last used: {e}");
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn on_disk(dir: &Path) -> Vec<Record> {
        serde_json::from_slice(&std::fs::read(dir.join("gateway-tokens.json")).unwrap()).unwrap()
    }

    /// A use is stamped in memory at once and on disk behind the request; a revoke made
    /// meanwhile is never undone by that later write.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn last_used_is_written_behind_and_never_undoes_a_revoke() {
        let tmp = tempfile::tempdir().unwrap();
        let t = GatewayTokens::open(tmp.path());
        let a = t.issue("c1", "laptop", "me").unwrap();
        t.issue("c2", "desk", "me").unwrap();
        assert!(on_disk(tmp.path()).iter().all(|r| r.last_used.is_none()));
        assert!(t.authenticate(&a).unwrap().last_used.is_some());
        // Revoked while the stamp may still be on its way: revoked on disk at once.
        assert!(t.revoke("c1").unwrap());
        assert!(on_disk(tmp.path())[0].revoked.is_some());
        for _ in 0..100 {
            if on_disk(tmp.path())[0].last_used.is_some() {
                break;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
        let disk = on_disk(tmp.path());
        assert!(disk[0].last_used.is_some(), "the stamp reached the disk");
        assert!(
            disk[0].revoked.is_some() && !disk[0].active(),
            "and the revoke stayed"
        );
        assert!(t.authenticate(&a).is_none());
    }

    #[test]
    fn a_stamp_not_yet_written_is_written_when_the_gateway_goes() {
        let tmp = tempfile::tempdir().unwrap();
        let t = GatewayTokens::open(tmp.path());
        let a = t.issue("c1", "laptop", "me").unwrap();
        // Outside a runtime the stamp is written at once; mark one pending by hand.
        t.authenticate(&a).unwrap();
        t.lock()[0].last_used = Some(42);
        t.inner.dirty.store(true, Ordering::SeqCst);
        drop(t);
        assert_eq!(on_disk(tmp.path())[0].last_used, Some(42));
    }

    #[test]
    fn tokens_are_hashed_rotate_and_stay_revoked() {
        let tmp = tempfile::tempdir().unwrap();
        let t = GatewayTokens::open(tmp.path());
        let first = t.issue("c1", "laptop", "me").unwrap();
        assert!(first.starts_with(PREFIX));
        let disk = std::fs::read_to_string(tmp.path().join("gateway-tokens.json")).unwrap();
        assert!(!disk.contains(&first[PREFIX.len()..]));
        assert_eq!(t.authenticate(&first).unwrap().machine, "laptop");

        let second = t.issue("c1", "laptop", "me").unwrap();
        assert!(t.authenticate(&first).is_none(), "the old token stops");
        assert!(t.authenticate(&second).is_some());

        assert!(t.revoke("c1").unwrap());
        assert!(t.authenticate(&second).is_none());
        assert_eq!(t.issue("c1", "laptop", "me"), Err(IssueError::Revoked));
        // Survives a restart.
        let again = GatewayTokens::open(tmp.path());
        assert_eq!(again.issue("c1", "laptop", "me"), Err(IssueError::Revoked));

        // Unpairing removes the record; a new pairing (new client) gets a token.
        assert_eq!(again.keep_only(&["c2".to_owned()]).unwrap(), 1);
        assert!(again.issue("c2", "laptop", "me").is_ok());
        assert!(again.authenticate("atg_nope").is_none());
    }

    #[test]
    fn what_is_held_tells_a_live_token_from_a_revoked_or_missing_one() {
        let tmp = tempfile::tempdir().unwrap();
        let t = GatewayTokens::open(tmp.path());
        assert_eq!(t.held("c1"), Some(Held::Nothing));
        let first = t.issue("c1", "laptop", "me").unwrap();
        assert_eq!(t.held("c1"), Some(Held::Active(token_hash(&first))));
        assert_eq!(
            t.held("c1").unwrap().header(),
            format!("sha256:{}", token_hash(&first))
        );
        assert!(
            !t.held("c1")
                .unwrap()
                .header()
                .contains(&first[PREFIX.len()..])
        );
        let second = t.issue("c1", "laptop", "me").unwrap();
        assert_ne!(t.held("c1"), Some(Held::Active(token_hash(&first))));
        assert_eq!(t.held("c1"), Some(Held::Active(token_hash(&second))));
        t.revoke("c1").unwrap();
        assert_eq!(t.held("c1"), Some(Held::Revoked));
        assert_eq!(Held::Revoked.header(), "revoked");
        assert_eq!(Held::Nothing.header(), "none");
        std::fs::write(tmp.path().join("gateway-tokens.json"), "{not json").unwrap();
        assert_eq!(GatewayTokens::open(tmp.path()).held("c1"), None);
    }

    #[test]
    fn an_unreadable_token_file_refuses_everything() {
        let tmp = tempfile::tempdir().unwrap();
        let t = GatewayTokens::open(tmp.path());
        let token = t.issue("c1", "laptop", "me").unwrap();
        std::fs::write(tmp.path().join("gateway-tokens.json"), "{not json").unwrap();
        let broken = GatewayTokens::open(tmp.path());
        assert!(broken.authenticate(&token).is_none());
        assert!(broken.issue("c2", "desk", "me").is_err());
    }
}
