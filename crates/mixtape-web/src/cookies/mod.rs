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
//! metadata only. Source capture requires two keys: the owner's role for the machine here
//! and its own local consent (`[cookies] source = true`). Sinks are hub-controlled while
//! Cookie Sync is enabled. In Allowlist mode, non-allowlisted domains are never recorded in
//! `seen` or kept in state. The hub's own host and its session cookie (`auth::COOKIE`) are
//! refused whatever the policy says.
//!
//! - `store`: the operations (push, answer, keep, revoke, …), with no axum types.
//! - `pages`: `/cookies` and its forms. `api`: the machines' `/api/cookies/*`.
//!   `admin`: the CLI's `/api/admin/cookies*`.

pub(crate) mod admin;
pub(crate) mod api;
pub(crate) mod pages;
pub(crate) mod seal;
pub(crate) mod store;
pub(crate) mod wire;

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use mixtape_core::cookies::{
    Browser, Consent, CookieMeta, Policy, PolicyAnswer, Role, SinkStatus, SourceStatus, Tombstone,
};
use mixtape_keystore::{Keystore, Vault};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

/// The largest sealed bundle (one domain's cookies).
const VAULT_MAX: usize = 1 << 20;

/// Cookie names refused whatever the policy says: the hub's own session.
pub(crate) const HARD_BLOCK_NAMES: &[&str] = &[crate::auth::COOKIE];

/// What the owner set for one paired client, and what it last said.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct MachineState {
    #[serde(default)]
    pub role: Role,
    /// The browser it reads as a source; None lets mxtp pick.
    #[serde(default)]
    pub browser: Option<Browser>,
    #[serde(default)]
    pub consent: Consent,
    /// Browsers with a profile on it, as it last said.
    #[serde(default)]
    pub browsers: Vec<Browser>,
    #[serde(default)]
    pub last_push: Option<i64>,
    #[serde(default)]
    pub last_sync: Option<i64>,
    /// The generation it last applied as a sink.
    #[serde(default)]
    pub applied: u64,
    #[serde(default)]
    pub sink: Option<SinkStatus>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source: Option<SourceStatus>,
}

/// One domain in the vault.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct DomainEntry {
    /// Every cookie sealed for it, sorted by key. Metadata only.
    pub cookies: Vec<CookieMeta>,
    /// The client whose browser it came from.
    pub source: String,
    /// When it last changed (Unix seconds).
    pub updated: i64,
    /// The generation it last changed in.
    pub generation: u64,
}

/// A domain sources have cookies for, and how many each has.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Seen {
    #[serde(default)]
    pub by: BTreeMap<String, u32>,
    #[serde(default)]
    pub first: i64,
    #[serde(default)]
    pub last: i64,
    /// The owner kept or revoked it since it was first seen.
    #[serde(default)]
    pub reviewed: bool,
}

/// A removal sinks still need to hear of.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Stone {
    pub generation: u64,
    pub at: i64,
    pub what: Tombstone,
}

/// `index.json`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Index {
    /// Goes up with every change a sink must hear of.
    #[serde(default)]
    pub generation: u64,
    #[serde(default)]
    pub policy: Policy,
    /// By client id.
    #[serde(default)]
    pub machines: BTreeMap<String, MachineState>,
    #[serde(default)]
    pub domains: BTreeMap<String, DomainEntry>,
    #[serde(default)]
    pub seen: BTreeMap<String, Seen>,
    #[serde(default)]
    pub tombstones: Vec<Stone>,
    /// The newest generation whose tombstones were let go: a sink behind it gets a full
    /// answer.
    #[serde(default)]
    pub floor: u64,
}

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

/// Cookie sync's store: the index in memory, its file, and the vault.
#[derive(Debug)]
pub(crate) struct CookieHub {
    inner: tokio::sync::Mutex<Index>,
    vault: Vault,
    path: PathBuf,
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
        let path = dir.join("index.json");
        let mut index = match std::fs::read(&path) {
            Ok(bytes) => serde_json::from_slice(&bytes)
                .map_err(|_| "the cookie index couldn't be read".to_owned())?,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Index::default(),
            Err(e) => return Err(e.to_string()),
        };
        let hard_block_hosts: Vec<String> = host_of(origin).into_iter().collect();
        let hard_refs: Vec<&str> = hard_block_hosts.iter().map(String::as_str).collect();
        if store::prune_seen_for_policy(&mut index, &hard_refs)
            && let Ok(bytes) = serde_json::to_vec(&index)
        {
            let _ = mixtape_fs::atomic::write_private(&path, &bytes);
        }
        Ok(Self {
            inner: tokio::sync::Mutex::new(index),
            vault,
            path,
            hard_block_hosts,
            ui_events: None,
        })
    }

    pub(crate) fn with_ui_events(mut self, ui_events: crate::ui_events::UiEvents) -> Self {
        self.ui_events = Some(ui_events);
        self
    }

    /// The hosts no cookie may come from: the hub's own.
    pub(crate) fn hard_block_hosts(&self) -> Vec<&str> {
        self.hard_block_hosts.iter().map(String::as_str).collect()
    }

    /// The hub's own host, shown locked on the page.
    pub(crate) fn hub_host(&self) -> &str {
        self.hard_block_hosts.first().map_or("", String::as_str)
    }

    /// A copy of the index, for pages and the CLI's reads.
    pub(crate) async fn read(&self) -> Index {
        self.inner.lock().await.clone()
    }

    /// What `GET /api/cookies/policy` answers `client`.
    pub(crate) fn policy_answer(&self, index: &Index, client: &str, enabled: bool) -> PolicyAnswer {
        let m = index.machines.get(client).cloned().unwrap_or_default();
        PolicyAnswer {
            protocol: mixtape_core::cookies::PROTOCOL,
            enabled,
            role: if enabled { m.role } else { Role::Off },
            browser: m.browser,
            policy: index.policy.clone(),
            hard_block_hosts: self.hard_block_hosts.clone(),
            hard_block_names: HARD_BLOCK_NAMES.iter().map(|s| (*s).to_owned()).collect(),
        }
    }

    /// Runs `op` on a copy of the index off the async runtime (it reads and writes the
    /// vault), then, if it says so, writes `index.json` and only then keeps the copy. A
    /// failed write leaves the index as it was.
    pub(crate) async fn run<T, F>(self: &Arc<Self>, op: F) -> Result<T, store::StoreError>
    where
        T: Send + 'static,
        F: FnOnce(&mut Index, &store::Ctx<'_>) -> Result<(T, bool), store::StoreError>
            + Send
            + 'static,
    {
        self.run_with_notify(move |idx, cx| {
            let (out, persist) = op(idx, cx)?;
            Ok((out, persist, persist))
        })
        .await
    }

    /// Like [`Self::run`], separating `persist` (write `index.json`) from `notify` (bump
    /// live UI streams only when visible cookie/domain/machine state actually changed).
    pub(crate) async fn run_with_notify<T, F>(
        self: &Arc<Self>,
        op: F,
    ) -> Result<T, store::StoreError>
    where
        T: Send + 'static,
        F: FnOnce(&mut Index, &store::Ctx<'_>) -> Result<(T, bool, bool), store::StoreError>
            + Send
            + 'static,
    {
        let hub = Arc::clone(self);
        tokio::task::spawn_blocking(move || {
            let mut guard = hub.inner.blocking_lock();
            let mut next = guard.clone();
            let cx = store::Ctx {
                vault: &hub.vault,
                hard: hub.hard_block_hosts(),
                now: now(),
            };
            let (out, persist, notify) = op(&mut next, &cx)?;
            if persist {
                let bytes = serde_json::to_vec(&next)
                    .map_err(|_| store::StoreError::Failed("the cookie index couldn't be saved"))?;
                mixtape_fs::atomic::write_private(&hub.path, &bytes).map_err(|e| {
                    tracing::warn!("cookie index not saved: {}", e.kind());
                    store::StoreError::Failed("the cookie index couldn't be saved")
                })?;
            }
            *guard = next;
            if notify && let Some(ui) = &hub.ui_events {
                ui.bump();
            }
            Ok(out)
        })
        .await
        .unwrap_or(Err(store::StoreError::Failed(
            "the change stopped unexpectedly",
        )))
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
