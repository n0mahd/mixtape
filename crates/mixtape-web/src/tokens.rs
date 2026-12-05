//! Passkey-issued admin tokens for the remote CLI (`mixtaped auth` / `mixtaped machines`).
//!
//! Each token is kept on disk only as a SHA-256 hash (mode 0600), separated from paired
//! client tokens so an ordinary `mixtaped` sync login cannot add or remove other machines.

use std::path::{Path, PathBuf};
use std::sync::Mutex;

use axum::http::{HeaderMap, header};
use mixtape_fs::read_cache::{PathKey, ReadCache};
use serde::{Deserialize, Serialize};

/// Seconds between writes of a token's last use.
const LAST_USED_EVERY: u64 = 60;

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CliToken {
    pub id: String,
    pub name: String,
    token_hash: String,
    /// Seconds since the Unix epoch.
    pub created: u64,
    pub last_used: Option<u64>,
}

/// Proof that a request carried an active CLI token. Only [`CliTokens::check`] makes one
/// (the private field keeps every other module from building it), so a change made with
/// it (`crate::change::Actor::Cli`) can't be had without the owner's token.
#[derive(Clone, Debug)]
#[allow(clippy::manual_non_exhaustive)] // `#[non_exhaustive]` wouldn't stop this crate's modules
pub struct CliAuth {
    /// The token's id, never the token.
    pub id: String,
    pub name: String,
    _proof: (),
}

/// The list as last read, with the file's stat then: the file is read again only when its
/// stat changes, or while it was new enough to have changed unseen in the same clock tick.
#[derive(Debug, Default)]
struct Held {
    list: Vec<CliToken>,
    read: Option<(PathKey, i128)>,
}

/// The CLI tokens. `mixtape-hub token <name>` adds one from another process while the hub
/// runs, so every change is made under a lock on `cli-tokens.lock` (held across processes)
/// on the file as it is then, and a check reads the file again whenever its stat moved: a
/// token revoked anywhere stops working at the very next request.
#[derive(Debug)]
pub struct CliTokens {
    path: PathBuf,
    held: Mutex<Held>,
}

fn clean_name(text: &str) -> String {
    text.chars()
        .filter(|c| !c.is_control())
        .take(60)
        .collect::<String>()
        .trim()
        .to_owned()
}

impl CliTokens {
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let tokens = Self {
            path: state_dir.join("cli-tokens.json"),
            held: Mutex::new(Held::default()),
        };
        drop(tokens.lock());
        tokens
    }

    /// The list, read again first if the file changed since it was last read.
    fn lock(&self) -> std::sync::MutexGuard<'_, Held> {
        let mut held = self
            .held
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let key = PathKey::read(&self.path);
        let unchanged = matches!(
            (&held.read, &key),
            (Some((was, seen)), Some(now)) if was == now && now.settled_at(*seen)
        );
        if !unchanged {
            self.reload(&mut held, key);
        }
        held
    }

    /// Reads the file into `held`. A file that is missing or doesn't parse leaves the list
    /// as it was.
    fn reload(&self, held: &mut Held, key: Option<PathKey>) {
        let seen = ReadCache::now();
        if let Ok(bytes) = std::fs::read(&self.path)
            && let Ok(disk) = serde_json::from_slice(&bytes)
        {
            held.list = disk;
        }
        held.read = key.map(|k| (k, seen));
    }

    /// Runs `change` on the list as it is on disk now, under the lock other processes take
    /// too, and saves it when `change` says so.
    fn change<T>(&self, change: impl FnOnce(&mut Vec<CliToken>) -> (T, bool)) -> Result<T, String> {
        let mut held = self
            .held
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let _across = self.lock_file()?;
        self.reload(&mut held, PathKey::read(&self.path));
        let (answer, save) = change(&mut held.list);
        if save {
            self.save(&held.list)?;
            held.read = PathKey::read(&self.path).map(|k| (k, ReadCache::now()));
        }
        Ok(answer)
    }

    /// An exclusive lock on `cli-tokens.lock`, released when dropped.
    fn lock_file(&self) -> Result<std::fs::File, String> {
        use std::os::unix::fs::OpenOptionsExt as _;
        if let Some(dir) = self.path.parent() {
            std::fs::create_dir_all(dir).map_err(|e| e.to_string())?;
        }
        let f = std::fs::OpenOptions::new()
            .read(true)
            .write(true)
            .create(true)
            .truncate(false)
            .mode(0o600)
            .open(self.path.with_extension("lock"))
            .map_err(|e| e.to_string())?;
        f.lock().map_err(|e| e.to_string())?;
        Ok(f)
    }

    fn save(&self, list: &[CliToken]) -> Result<(), String> {
        use std::io::Write as _;
        use std::os::unix::fs::OpenOptionsExt as _;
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

    /// Creates a new revocable CLI token and returns the stored metadata plus the raw
    /// bearer token (shown once to the owner).
    ///
    /// # Errors
    /// If the name is empty or the token list can't be saved.
    pub fn create(&self, name: &str) -> Result<(CliToken, String), String> {
        let name = clean_name(name);
        if name.is_empty() {
            return Err("Name the token first, such as laptop.".to_owned());
        }
        let raw = crate::auth::token();
        let id = crate::auth::token()[..16].to_owned();
        let record = CliToken {
            id,
            name,
            token_hash: mixtape_fs::edit::content_hash(&raw),
            created: crate::clients::now(),
            last_used: None,
        };
        self.change(|list| {
            list.push(record.clone());
            ((), true)
        })?;
        Ok((record, raw))
    }

    /// Checks a request's `Authorization: Bearer` header against active CLI tokens.
    #[must_use]
    pub fn authenticate(&self, headers: &HeaderMap) -> Option<CliToken> {
        let token = headers
            .get(header::AUTHORIZATION)?
            .to_str()
            .ok()?
            .strip_prefix("Bearer ")?
            .trim();
        if token.len() != 64 || !token.bytes().all(|b| b.is_ascii_hexdigit()) {
            return None;
        }
        let hash = mixtape_fs::edit::content_hash(token);
        let matches = |t: &CliToken| crate::auth::same_secret(&t.token_hash, &hash);
        let found = self.lock().list.iter().find(|t| matches(t)).cloned()?;
        // Recorded on use, at most once a minute per token, so a busy CLI doesn't
        // rewrite the file on every call.
        let now = crate::clients::now();
        if found
            .last_used
            .is_none_or(|t| now.saturating_sub(t) >= LAST_USED_EVERY)
        {
            let stamped = CliToken {
                last_used: Some(now),
                ..found
            };
            // On the list as it is now: revoked meanwhile, it isn't put back.
            return self
                .change(|list| match list.iter_mut().find(|t| matches(t)) {
                    Some(t) => {
                        t.last_used = Some(now);
                        (Some(t.clone()), true)
                    }
                    None => (None, false),
                })
                .unwrap_or(Some(stamped));
        }
        Some(found)
    }

    /// [`CliTokens::authenticate`], as the proof a change needs.
    #[must_use]
    pub fn check(&self, headers: &HeaderMap) -> Option<CliAuth> {
        self.authenticate(headers).map(|t| CliAuth {
            id: t.id,
            name: t.name,
            _proof: (),
        })
    }

    /// Revokes a CLI token by id.
    ///
    /// # Errors
    /// If the updated list can't be saved.
    pub fn remove(&self, id: &str) -> Result<bool, String> {
        self.change(|list| {
            let before = list.len();
            list.retain(|t| t.id != id);
            let removed = list.len() != before;
            (removed, removed)
        })
    }

    #[must_use]
    pub fn list(&self) -> Vec<CliToken> {
        self.lock().list.clone()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::HeaderValue;

    #[test]
    fn tokens_stay_hashed_authenticate_and_revoke() {
        let tmp = tempfile::tempdir().unwrap();
        let tokens = CliTokens::open(tmp.path());
        assert!(tokens.create("   ").is_err());

        let (rec, raw) = tokens.create("workstation").unwrap();
        let on_disk = std::fs::read_to_string(tmp.path().join("cli-tokens.json")).unwrap();
        assert!(!on_disk.contains(&raw));

        let mut h = HeaderMap::new();
        h.insert(
            header::AUTHORIZATION,
            HeaderValue::from_str(&format!("Bearer {raw}")).unwrap(),
        );
        let authed = tokens.authenticate(&h).unwrap();
        assert_eq!(authed.id, rec.id);
        assert!(authed.last_used.is_some());

        // Reload from disk preserves it.
        let reloaded = CliTokens::open(tmp.path());
        assert!(reloaded.authenticate(&h).is_some());

        // Revoking invalidates it.
        assert!(reloaded.remove(&rec.id).unwrap());
        assert!(!reloaded.remove(&rec.id).unwrap());
        assert!(reloaded.authenticate(&h).is_none());
    }

    fn bearer(raw: &str) -> HeaderMap {
        let mut h = HeaderMap::new();
        h.insert(
            header::AUTHORIZATION,
            HeaderValue::from_str(&format!("Bearer {raw}")).unwrap(),
        );
        h
    }

    /// A token revoked by another process (`mixtape-hub`, here a second `CliTokens` on the
    /// same folder) stops working at the hub's very next request, though the hub read the
    /// file a moment before and its stat may not have settled.
    #[test]
    fn a_revoke_from_another_process_takes_effect_on_the_next_request() {
        let tmp = tempfile::tempdir().unwrap();
        let hub = CliTokens::open(tmp.path());
        let (rec, raw) = hub.create("laptop").unwrap();
        assert!(hub.authenticate(&bearer(&raw)).is_some());
        assert!(
            hub.authenticate(&bearer(&raw)).is_some(),
            "served from memory"
        );
        let other = CliTokens::open(tmp.path());
        assert!(other.remove(&rec.id).unwrap());
        assert!(hub.authenticate(&bearer(&raw)).is_none());
        assert!(hub.list().is_empty());
    }

    /// Tokens made at once by the hub and another process are all kept: each change is
    /// made on the file as it is, under a lock both take.
    #[test]
    fn changes_from_two_processes_at_once_are_never_lost() {
        let tmp = tempfile::tempdir().unwrap();
        let made: Vec<String> = std::thread::scope(|s| {
            let workers: Vec<_> = (0..4)
                .map(|w| {
                    let dir = tmp.path();
                    s.spawn(move || {
                        let tokens = CliTokens::open(dir);
                        (0..10)
                            .map(|i| tokens.create(&format!("t{w}-{i}")).unwrap().0.id)
                            .collect::<Vec<_>>()
                    })
                })
                .collect();
            workers
                .into_iter()
                .flat_map(|w| w.join().unwrap())
                .collect()
        });
        let kept: std::collections::BTreeSet<String> = CliTokens::open(tmp.path())
            .list()
            .into_iter()
            .map(|t| t.id)
            .collect();
        assert_eq!(kept.len(), 40);
        assert!(made.iter().all(|id| kept.contains(id)));
    }
}
