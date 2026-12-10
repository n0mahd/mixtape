//! Cookie sync on the hub (decision 0110): source machines send the cookies the owner's
//! policy keeps, the hub seals each domain's into its vault, and sink machines get them
//! back to inject into their browser.
//!
//! On disk, in `<state>/cookies/` (0700):
//! - `index.json` (0600): the policy, each machine's role, what each domain holds (its
//!   cookies' metadata, never a value), what sources have seen, and the tombstones sinks
//!   still need. Rewritten whole, atomically, after every change.
//! - `vault/<hash>.age` (0600): one domain's cookies, sealed (`seal`) and encrypted to the
//!   hub's keystore identity. The name is the first 32 hex characters of the domain's
//!   SHA-256, so a file name never says which site it holds.
//!
//! Values are read only in `seal.rs` and `wire.rs` (`tests/expose_sites.rs` in
//! `mixtape-gateway` counts them). Pages, the CLI's JSON, `index.json` and logs see
//! metadata only and talk to the store through `mixtape-core`'s [`CookieStore`] port.
//! Source capture requires two keys: the owner's role for the machine here and its own
//! local consent (`[cookies] source = true`). Sinks are hub-controlled while Cookie Sync
//! is enabled. In Allowlist mode, non-allowlisted domains are never recorded in `seen` or
//! kept in state. The hub's own host and its session cookie (`auth::COOKIE`) are refused
//! whatever the policy says.
//!
//! - `store`: the [`CookieStore`] adapter implementation for [`CookieHub`] plus the
//!   vault-coupled `push`/`answer` operations, with no axum types.
//! - `pages`: `/cookies` and its forms (uses `dyn CookieStore`).
//! - `api`: the machines' `/api/cookies/*` (`policy` via `dyn CookieStore`; `sync` via
//!   [`CookieHub`] for sealed values).
//! - `admin`: the CLI's `/api/admin/cookies*` (uses `dyn CookieStore`).

pub(crate) mod admin;
pub(crate) mod api;
pub(crate) mod pages;
pub(crate) mod seal;
pub(crate) mod store;
pub(crate) mod wire;

use std::path::Path;
use std::sync::{Arc, Mutex, PoisonError};

use mixtape_core::cookies::PolicyAnswer;
pub(crate) use mixtape_core::cookies::port::{
    CookieIndex as Index, CookieStore, CookieTarget, DomainEntry, MachineState, Seen, StoreError,
};
use mixtape_keystore::{Keystore, Vault};
use sha2::{Digest as _, Sha256};

/// The largest sealed bundle (one domain's cookies).
const VAULT_MAX: usize = 1 << 20;

/// Cookie names refused whatever the policy says: the hub's own session.
pub(crate) const HARD_BLOCK_NAMES: &[&str] = &[crate::auth::COOKIE];

/// The vault entry name for `domain`: 32 hex characters of its SHA-256.
pub(crate) fn entry_name(domain: &str) -> String {
    use std::fmt::Write as _;
    let digest = Sha256::digest(domain.as_bytes());
    let mut out = String::with_capacity(32);
    for b in &digest[..16] {
        let _ = write!(out, "{b:02x}");
    }
    out
}

/// The hub's host, from its origin (`https://hub.example.ts.net:7443`).
pub(crate) fn host_of(origin: &str) -> Option<String> {
    let url = mixtape_signer::Url::parse(origin).ok()?;
    let host = url
        .host_str()?
        .trim_start_matches('[')
        .trim_end_matches(']');
    (!host.is_empty()).then(|| host.to_ascii_lowercase())
}

/// Runs a synchronous [`CookieStore`] call off the async runtime.
pub(crate) async fn blocking<T, F>(store: Arc<dyn CookieStore>, f: F) -> Result<T, StoreError>
where
    T: Send + 'static,
    F: FnOnce(&(dyn CookieStore + 'static)) -> Result<T, StoreError> + Send + 'static,
{
    tokio::task::spawn_blocking(move || f(store.as_ref()))
        .await
        .unwrap_or_else(|_| {
            Err(StoreError::Failed(
                "the change stopped unexpectedly".to_owned(),
            ))
        })
}

/// Cookie sync's hub adapter: the metadata index in memory, its atomic `index.json` file,
/// and the encrypted per-domain vault. Implements [`CookieStore`] for metadata/policy
/// operations and exposes [`Self::run_with_notify`] for the value-carrying `/api/cookies/sync`
/// path.
#[derive(Debug)]
pub(crate) struct CookieHub {
    inner: Mutex<Index>,
    vault: Vault,
    file: crate::json_store::JsonFile,
    hard_block_hosts: Vec<String>,
    ui_events: Option<crate::ui_events::UiEvents>,
}

impl CookieHub {
    /// Opens `<state>/cookies/`, made (0700) if missing, for a hub served at `origin`.
    ///
    /// # Errors
    /// If the folders can't be made or `index.json` can't be read.
    pub(crate) fn open(state_dir: &Path, origin: &str) -> Result<Self, String> {
        let dir = state_dir.join("cookies");
        let keystore = Keystore::open(state_dir).map_err(|e| e.to_string())?;
        let vault = keystore
            .vault(&dir.join("vault"), VAULT_MAX)
            .map_err(|e| e.to_string())?;
        // The vault made `dir` too; close it to others as well.
        std::fs::set_permissions(&dir, std::os::unix::fs::PermissionsExt::from_mode(0o700))
            .map_err(|e| e.to_string())?;
        let file = crate::json_store::JsonFile::new(dir.join("index.json"))
            .compact()
            .private_dir();
        let mut index = match file.load_strict::<Index>() {
            Ok(Some(idx)) => idx,
            Ok(None) => Index::default(),
            Err(crate::json_store::LoadError::Json(_)) => {
                return Err("the cookie index couldn't be read".to_owned());
            }
            Err(e) => return Err(e.to_string()),
        };
        let hard_block_hosts: Vec<String> = host_of(origin).into_iter().collect();
        let hard_refs: Vec<&str> = hard_block_hosts.iter().map(String::as_str).collect();
        if index.prune_seen_for_policy(&hard_refs) {
            let _ = file.save(&index);
        }
        Ok(Self {
            inner: Mutex::new(index),
            vault,
            file,
            hard_block_hosts,
            ui_events: None,
        })
    }

    pub(crate) fn with_ui_events(mut self, ui_events: crate::ui_events::UiEvents) -> Self {
        self.ui_events = Some(ui_events);
        self
    }

    /// The hosts no cookie may come from: the hub's own.
    pub(crate) fn hard_block_hosts_refs(&self) -> Vec<&str> {
        self.hard_block_hosts.iter().map(String::as_str).collect()
    }

    /// What `GET /api/cookies/policy` answers `client`, computed from an already-locked index.
    pub(crate) fn policy_answer_for(
        &self,
        index: &Index,
        client: &str,
        enabled: bool,
    ) -> PolicyAnswer {
        let names: Vec<String> = HARD_BLOCK_NAMES.iter().map(|s| (*s).to_owned()).collect();
        index.policy_answer(client, enabled, &self.hard_block_hosts, &names)
    }

    /// Runs `op` synchronously on a copy of the index against the vault, then persists
    /// `index.json` when requested and commits the in-memory copy only if persistence
    /// succeeded.
    pub(super) fn run_sync<T, F>(&self, op: F) -> Result<T, StoreError>
    where
        F: FnOnce(&mut Index, &store::Ctx<'_>) -> Result<(T, bool, bool), StoreError>,
    {
        let (out, notify) = {
            let mut guard = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
            let mut next = guard.clone();
            let cx = store::Ctx {
                vault: &self.vault,
                hard: self.hard_block_hosts_refs(),
                now: now(),
            };
            let (out, persist, notify) = op(&mut next, &cx)?;
            if persist {
                self.file.save(&next).map_err(|e| {
                    tracing::warn!("cookie index not saved: {e}");
                    StoreError::Failed("the cookie index couldn't be saved".to_owned())
                })?;
            }
            *guard = next;
            (out, notify)
        };
        if notify && let Some(ui) = &self.ui_events {
            ui.bump();
        }
        Ok(out)
    }

    /// Runs `op` off the async runtime, separating `persist` (write `index.json`) from
    /// `notify` (bump live UI streams only when visible cookie/domain/machine state
    /// actually changed).
    pub(crate) async fn run_with_notify<T, F>(self: &Arc<Self>, op: F) -> Result<T, StoreError>
    where
        T: Send + 'static,
        F: FnOnce(&mut Index, &store::Ctx<'_>) -> Result<(T, bool, bool), StoreError>
            + Send
            + 'static,
    {
        let hub = Arc::clone(self);
        tokio::task::spawn_blocking(move || hub.run_sync(op))
            .await
            .unwrap_or_else(|_| {
                Err(StoreError::Failed(
                    "the change stopped unexpectedly".to_owned(),
                ))
            })
    }
}

/// Now, in Unix seconds.
pub(crate) fn now() -> i64 {
    i64::try_from(crate::clients::now()).unwrap_or(i64::MAX)
}

#[cfg(test)]
mod tests {
    #[test]
    fn entry_names_are_short_hashes() {
        let n = super::entry_name("github.com");
        assert_eq!(n.len(), 32);
        assert!(
            n.bytes()
                .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
        );
        assert_ne!(n, super::entry_name("gitlab.com"));
        assert!(!n.contains("github"));
    }

    #[test]
    fn the_hub_host_comes_from_its_origin() {
        assert_eq!(
            super::host_of("https://Hub.Example.ts.net:7443").as_deref(),
            Some("hub.example.ts.net")
        );
        assert_eq!(
            super::host_of("http://localhost").as_deref(),
            Some("localhost")
        );
        assert_eq!(super::host_of("not a url"), None);
    }
}
